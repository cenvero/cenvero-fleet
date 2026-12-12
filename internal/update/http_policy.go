// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const maxUpdateRedirects = 5

type updateIPResolver interface {
	LookupIPAddr(context.Context, string) ([]net.IPAddr, error)
}

func newUpdateHTTPClient(timeout time.Duration) *http.Client {
	return newUpdateHTTPClientForHosts(timeout, nil)
}

func newUpdateHTTPClientForHosts(timeout time.Duration, approvedHosts map[string]bool) *http.Client {
	resolver := updateIPResolver(net.DefaultResolver)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// A proxy would resolve and contact the destination outside the pinned dialer.
	// Updates fail closed instead of delegating SSRF policy to proxy configuration.
	transport.Proxy = nil
	transport.DialContext = updateDialContext(resolver, (&net.Dialer{}).DialContext, perAttemptDialTimeout(timeout))
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if err := checkUpdateRedirectWithResolver(req.Context(), resolver, req, via); err != nil {
				return err
			}
			if len(approvedHosts) > 0 && !approvedHosts[strings.ToLower(strings.TrimSuffix(req.URL.Hostname(), "."))] {
				return fmt.Errorf("refusing update redirect to unapproved host %q", req.URL.Hostname())
			}
			return nil
		},
		Transport: transport,
	}
}

func checkUpdateRedirect(req *http.Request, via []*http.Request) error {
	return checkUpdateRedirectWithResolver(req.Context(), net.DefaultResolver, req, via)
}

func checkUpdateRedirectWithResolver(ctx context.Context, resolver updateIPResolver, req *http.Request, via []*http.Request) error {
	if len(via) > maxUpdateRedirects {
		return fmt.Errorf("refusing update redirect: maximum of %d redirects exceeded", maxUpdateRedirects)
	}
	if err := validateUpdateDestination(ctx, resolver, req.URL); err != nil {
		return fmt.Errorf("refusing update redirect to %s: %w", req.URL.Redacted(), err)
	}
	if len(via) > 0 {
		previous := via[len(via)-1].URL
		if !strings.EqualFold(previous.Scheme, req.URL.Scheme) {
			return fmt.Errorf("refusing update redirect scheme change from %s to %s", previous.Redacted(), req.URL.Redacted())
		}
	}
	return nil
}

func validateUpdateDestination(ctx context.Context, resolver updateIPResolver, parsed *url.URL) error {
	if parsed == nil {
		return fmt.Errorf("download URL is missing")
	}
	if err := validateDownloadScheme(parsed.String()); err != nil {
		return err
	}
	_, err := resolvePublicUpdateIPs(ctx, resolver, parsed.Hostname())
	return err
}

func resolvePublicUpdateIPs(ctx context.Context, resolver updateIPResolver, host string) ([]net.IP, error) {
	host = strings.TrimSuffix(strings.TrimSpace(host), ".")
	if host == "" {
		return nil, fmt.Errorf("download host is empty")
	}
	if literal := net.ParseIP(host); literal != nil {
		if isForbiddenUpdateIP(literal) {
			return nil, fmt.Errorf("refusing private/internal update destination %q", host)
		}
		return []net.IP{literal}, nil
	}
	addresses, err := resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve update host %q: %w", host, err)
	}
	if len(addresses) == 0 {
		return nil, fmt.Errorf("update host %q resolved to no addresses", host)
	}
	ips := make([]net.IP, 0, len(addresses))
	for _, address := range addresses {
		if address.IP == nil || isForbiddenUpdateIP(address.IP) {
			return nil, fmt.Errorf("refusing update host %q resolving to private/internal address %q", host, address.IP)
		}
		ips = append(ips, address.IP)
	}
	return ips, nil
}

// happyEyeballsStagger is how long one connection attempt runs alone before
// the next resolved address is tried in parallel (RFC 8305 recommends 250ms).
const happyEyeballsStagger = 250 * time.Millisecond

// minDialAttemptTimeout is the shortest per-address connect timeout.
const minDialAttemptTimeout = 2 * time.Second

// perAttemptDialTimeout bounds one connection attempt to a third of the
// request timeout (at least minDialAttemptTimeout, at most the request
// timeout), so one address that silently drops packets cannot use the whole
// budget before the next address is tried.
func perAttemptDialTimeout(requestTimeout time.Duration) time.Duration {
	attempt := requestTimeout / 3
	if attempt < minDialAttemptTimeout {
		attempt = minDialAttemptTimeout
	}
	if requestTimeout > 0 && attempt > requestTimeout {
		attempt = requestTimeout
	}
	return attempt
}

type updateDialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// updateDialContext dials only the public addresses the destination resolves
// to (DNS pinning: the address checked is the address dialled). The addresses
// are raced Happy Eyeballs style: families interleaved, a new attempt every
// happyEyeballsStagger or as soon as one fails, each bounded by perAttempt,
// and the first connection wins.
func updateDialContext(resolver updateIPResolver, dial updateDialFunc, perAttempt time.Duration) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("parse update destination %q: %w", address, err)
		}
		ips, err := resolvePublicUpdateIPs(ctx, resolver, host)
		if err != nil {
			return nil, err
		}
		ips = dialOrder(network, ips)
		if len(ips) == 0 {
			return nil, fmt.Errorf("dial update host %q: no %s address", host, network)
		}
		conn, err := dialHappyEyeballs(ctx, network, port, ips, dial, perAttempt, happyEyeballsStagger)
		if err != nil {
			return nil, fmt.Errorf("dial update host %q: %w", host, err)
		}
		return conn, nil
	}
}

// dialOrder keeps the addresses network can reach and interleaves the two
// address families, starting with the family of the first address.
func dialOrder(network string, ips []net.IP) []net.IP {
	var first, second []net.IP
	firstIsV4 := false
	for _, ip := range ips {
		isV4 := ip.To4() != nil
		if (network == "tcp4" && !isV4) || (network == "tcp6" && isV4) {
			continue
		}
		if len(first) == 0 {
			firstIsV4 = isV4
		}
		if isV4 == firstIsV4 {
			first = append(first, ip)
		} else {
			second = append(second, ip)
		}
	}
	ordered := make([]net.IP, 0, len(first)+len(second))
	for i := 0; i < len(first) || i < len(second); i++ {
		if i < len(first) {
			ordered = append(ordered, first[i])
		}
		if i < len(second) {
			ordered = append(ordered, second[i])
		}
	}
	return ordered
}

// dialHappyEyeballs starts one attempt per address, the next one after stagger
// or as soon as a running attempt fails, and returns the first connection.
// Attempts still running when one succeeds are cancelled, and any connection
// they still make is closed.
func dialHappyEyeballs(ctx context.Context, network, port string, ips []net.IP, dial updateDialFunc, perAttempt, stagger time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type attempt struct {
		conn net.Conn
		err  error
	}
	results := make(chan attempt, len(ips))
	next, running := 0, 0
	start := func() {
		ip := ips[next]
		next++
		running++
		go func() {
			attemptCtx, attemptCancel := context.WithTimeout(ctx, perAttempt)
			defer attemptCancel()
			conn, err := dial(attemptCtx, network, net.JoinHostPort(ip.String(), port))
			if err != nil {
				err = fmt.Errorf("%s: %w", ip, err)
			}
			results <- attempt{conn: conn, err: err}
		}()
	}
	closeLate := func(n int) {
		go func() {
			for i := 0; i < n; i++ {
				if late := <-results; late.conn != nil {
					_ = late.conn.Close()
				}
			}
		}()
	}

	start()
	timer := time.NewTimer(stagger)
	defer timer.Stop()
	var errs []error
	for running > 0 {
		select {
		case result := <-results:
			running--
			if result.err == nil {
				closeLate(running)
				return result.conn, nil
			}
			errs = append(errs, result.err)
			if next < len(ips) {
				start()
				timer.Reset(stagger)
			}
		case <-timer.C:
			if next < len(ips) {
				start()
				timer.Reset(stagger)
			}
		case <-ctx.Done():
			closeLate(running)
			return nil, ctx.Err()
		}
	}
	return nil, errors.Join(errs...)
}

func isForbiddenUpdateIP(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	// Cloud metadata and shared/address-transition ranges are never legitimate
	// release endpoints, even on platforms where net.IP does not call them private.
	for _, prefix := range forbiddenUpdatePrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

var forbiddenUpdatePrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("100.100.100.200/32"),
	netip.MustParsePrefix("fd00:ec2::254/128"),
}
