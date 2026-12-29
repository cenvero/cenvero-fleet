// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
)

// NotifyStore is a small standalone store of notification targets (webhooks and
// Slack incoming webhooks). It is persisted as a single JSON document at
// <configDir>/notify.json (0600). Like TagStore it is kept off *App so it does
// not require touching app.go: open it from a config dir, then read/modify/write.
type NotifyStore struct {
	path string
	mu   sync.Mutex

	// client is the HTTP client used by Send. It is set to a short-timeout
	// default but may be overridden in tests.
	client *http.Client
}

// NotifyKind is the kind of notification target.
type NotifyKind string

const (
	// NotifyKindSlack posts {"text": message} to a Slack incoming webhook URL,
	// with &, < and > escaped as Slack requires.
	NotifyKindSlack NotifyKind = "slack"
	// NotifyKindWebhook posts {event, message, time} to an arbitrary URL.
	NotifyKindWebhook NotifyKind = "webhook"
)

// Notification events that a target may subscribe to.
const (
	NotifyEventOffline     = "offline"
	NotifyEventJobFailed   = "job-failed"
	NotifyEventDestructive = "destructive"
	NotifyEventDrift       = "drift"
	NotifyEventOnline      = "online"
	// NotifyEventAlert is a critical metrics alert (CPU, memory or disk): sent
	// when it opens and, while it stays open and unacknowledged, again after
	// each runtime.alert_notify_cooldown. An unreachable server is "offline".
	NotifyEventAlert = "alert"
)

// NotifyEvents is the canonical, ordered list of known events.
var NotifyEvents = []string{
	NotifyEventOffline,
	NotifyEventJobFailed,
	NotifyEventDestructive,
	NotifyEventDrift,
	NotifyEventOnline,
	NotifyEventAlert,
}

// ValidNotifyEvent reports whether event is one of the known events.
func ValidNotifyEvent(event string) bool {
	for _, e := range NotifyEvents {
		if e == event {
			return true
		}
	}
	return false
}

// NotifyTarget is a single delivery destination plus the set of events it wants.
type NotifyTarget struct {
	// ID names the target for as long as it exists, whatever becomes of its URL.
	// It is random. Targets from before it get one with EnsureIDs.
	ID     string     `json:"id,omitempty"`
	Kind   NotifyKind `json:"kind"`
	URL    string     `json:"url"`
	Events []string   `json:"events"`
	// AllowInternal opts this target out of the SSRF guard that otherwise blocks
	// delivery to loopback/link-local/private addresses. A self-hosted operator
	// may legitimately target an internal endpoint (e.g. an in-cluster webhook),
	// so this is configurable per target. Cloud metadata and credential
	// endpoints (see metadataPrefixes) are ALWAYS blocked regardless of this flag.
	AllowInternal bool `json:"allow_internal,omitempty"`
	// Secret, when set, signs every delivery to a webhook target (see
	// signNotification). It is optional, kept only in notify.json (0600) and
	// must never be printed or logged.
	Secret string `json:"secret,omitempty"`
}

// Headers of a signed webhook delivery.
const (
	NotifyTimestampHeader = "X-Fleet-Timestamp"
	NotifySignatureHeader = "X-Fleet-Signature"
)

// Bounds on a target's signing secret.
const (
	minNotifySecret = 16
	maxNotifySecret = 4096
)

// signNotification returns the NotifySignatureHeader value for a delivery:
// "sha256=" and the hex HMAC-SHA256, keyed with the target's secret, of the
// NotifyTimestampHeader value (Unix seconds when it was sent), a '.' and the
// exact request body. A receiver recomputes it, compares in constant time and
// refuses a timestamp more than a few minutes old, which stops replays.
func signNotification(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte{'.'})
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Subscribed reports whether this target wants the given event.
func (t NotifyTarget) Subscribed(event string) bool {
	for _, e := range t.Events {
		if e == event {
			return true
		}
	}
	return false
}

// notifyDocument is the on-disk JSON shape.
type notifyDocument struct {
	Targets []NotifyTarget `json:"targets"`
}

// NewNotifyStore opens (without reading) a notify store rooted at configDir. If
// configDir is empty the default config dir is used.
func NewNotifyStore(configDir string) *NotifyStore {
	if configDir == "" {
		configDir = DefaultConfigDir("")
	}
	return &NotifyStore{
		path:   NotifyPath(configDir),
		client: &http.Client{Timeout: 8 * time.Second},
	}
}

// NotifyPath returns the on-disk location of the notify document for a config dir.
func NotifyPath(configDir string) string {
	return filepath.Join(configDir, "notify.json")
}

func (s *NotifyStore) withWriteLock(fn func() error) error {
	return withAdvisoryFileLock(s.path+".lock", fn)
}

func (s *NotifyStore) read() (notifyDocument, error) {
	doc := notifyDocument{}
	data, err := fsx.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return doc, nil
		}
		return doc, fmt.Errorf("read notify targets: %w", err)
	}
	if len(data) == 0 {
		return doc, nil
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return doc, fmt.Errorf("decode notify targets: %w", err)
	}
	return doc, nil
}

func (s *NotifyStore) write(doc notifyDocument) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("encode notify targets: %w", err)
	}
	// Atomic write: temp file in the same dir -> chmod 0600 -> rename.
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".notify-*.json")
	if err != nil {
		return fmt.Errorf("write notify targets: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write notify targets: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write notify targets: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write notify targets: %w", err)
	}
	if err := fsx.Replace(tmpPath, s.path); err != nil {
		return fmt.Errorf("write notify targets: %w", err)
	}
	return nil
}

// normalizeTarget validates and cleans a target before it is stored.
func normalizeTarget(t NotifyTarget) (NotifyTarget, error) {
	t.Kind = NotifyKind(strings.ToLower(strings.TrimSpace(string(t.Kind))))
	switch t.Kind {
	case NotifyKindSlack, NotifyKindWebhook:
	default:
		return NotifyTarget{}, fmt.Errorf("invalid kind %q (want %q or %q)", t.Kind, NotifyKindSlack, NotifyKindWebhook)
	}
	t.URL = strings.TrimSpace(t.URL)
	if !strings.HasPrefix(t.URL, "http://") && !strings.HasPrefix(t.URL, "https://") {
		return NotifyTarget{}, fmt.Errorf("invalid url %q (must start with http:// or https://)", t.URL)
	}
	if t.Secret != "" {
		if t.Kind != NotifyKindWebhook {
			return NotifyTarget{}, fmt.Errorf("a signing secret only applies to %q targets", NotifyKindWebhook)
		}
		if n := len(t.Secret); n < minNotifySecret || n > maxNotifySecret {
			return NotifyTarget{}, fmt.Errorf("the signing secret must be %d to %d bytes long (it is %d)", minNotifySecret, maxNotifySecret, n)
		}
	}
	// De-duplicate and validate events, preserving canonical order.
	seen := map[string]bool{}
	var events []string
	for _, e := range t.Events {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if !ValidNotifyEvent(e) {
			return NotifyTarget{}, fmt.Errorf("invalid event %q (want one of %s)", e, strings.Join(NotifyEvents, ", "))
		}
		if !seen[e] {
			seen[e] = true
			events = append(events, e)
		}
	}
	if len(events) == 0 {
		return NotifyTarget{}, fmt.Errorf("at least one event is required (one of %s)", strings.Join(NotifyEvents, ", "))
	}
	sort.SliceStable(events, func(i, j int) bool {
		return notifyEventOrder(events[i]) < notifyEventOrder(events[j])
	})
	t.Events = events
	return t, nil
}

func notifyEventOrder(event string) int {
	for i, e := range NotifyEvents {
		if e == event {
			return i
		}
	}
	return len(NotifyEvents)
}

// Add validates and appends a target. Adding a target whose kind+URL already
// exists replaces its settings instead of creating a duplicate, except that a
// signing secret is kept when the new target has none: changing the events must
// not silently turn signing off. Removing the target drops it.
func (s *NotifyStore) Add(target NotifyTarget) error {
	normalized, err := normalizeTarget(target)
	if err != nil {
		return err
	}
	return s.withWriteLock(func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		doc, err := s.read()
		if err != nil {
			return err
		}
		for i := range doc.Targets {
			if doc.Targets[i].Kind == normalized.Kind && doc.Targets[i].URL == normalized.URL {
				// Re-adding a target replaces its settings, so re-adding
				// with or without --allow-internal takes effect.
				doc.Targets[i].Events = normalized.Events
				doc.Targets[i].AllowInternal = normalized.AllowInternal
				if normalized.Secret != "" {
					doc.Targets[i].Secret = normalized.Secret
				}
				return s.write(doc)
			}
		}
		normalized.ID = newNotifyID()
		doc.Targets = append(doc.Targets, normalized)
		return s.write(doc)
	})
}

func newNotifyID() string { return strings.ToLower(rand.Text()[:12]) }

// EnsureIDs returns all targets, each with an ID.
func (s *NotifyStore) EnsureIDs() ([]NotifyTarget, error) {
	targets, err := s.List()
	if err != nil || !slices.ContainsFunc(targets, func(t NotifyTarget) bool { return t.ID == "" }) {
		return targets, err
	}
	err = s.change(func(doc *notifyDocument) error {
		for i := range doc.Targets {
			if doc.Targets[i].ID == "" {
				doc.Targets[i].ID = newNotifyID()
			}
		}
		targets = slices.Clone(doc.Targets)
		return nil
	})
	return targets, err
}

func (s *NotifyStore) change(do func(doc *notifyDocument) error) error {
	return s.withWriteLock(func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		doc, err := s.read()
		if err == nil {
			err = do(&doc)
		}
		if err != nil {
			return err
		}
		return s.write(doc)
	})
}

var (
	// ErrNoNotifyTarget: there is none with that ID.
	ErrNoNotifyTarget = errors.New("there is no such notification any more")
	// ErrNotifyTargetExists: another target has the same address.
	ErrNotifyTargetExists = errors.New("this address gets notifications already")
)

// Put adds a target without an ID, or replaces the one with its ID. In that case
// an empty URL stays what it is, and so does an empty Secret unless dropSecret.
func (s *NotifyStore) Put(target NotifyTarget, dropSecret bool) (NotifyTarget, error) {
	err := s.change(func(doc *notifyDocument) error {
		at := len(doc.Targets)
		if target.ID != "" {
			if at = slices.IndexFunc(doc.Targets, func(t NotifyTarget) bool { return t.ID == target.ID }); at < 0 {
				return ErrNoNotifyTarget
			}
			old := doc.Targets[at]
			target.Kind, target.URL = old.Kind, cmp.Or(strings.TrimSpace(target.URL), old.URL)
			if target.Secret == "" && !dropSecret {
				target.Secret = old.Secret
			}
		} else {
			target.ID = newNotifyID()
			doc.Targets = append(doc.Targets, NotifyTarget{})
		}
		var err error
		if target, err = normalizeTarget(target); err != nil {
			return err
		}
		if slices.ContainsFunc(doc.Targets, func(t NotifyTarget) bool { return t.ID != target.ID && t.Kind == target.Kind && t.URL == target.URL }) {
			return ErrNotifyTargetExists
		}
		doc.Targets[at] = target
		return nil
	})
	return target, err
}

// RemoveID deletes the target with that ID.
func (s *NotifyStore) RemoveID(id string) (removed NotifyTarget, err error) {
	err = s.change(func(doc *notifyDocument) error {
		i := slices.IndexFunc(doc.Targets, func(t NotifyTarget) bool { return t.ID != "" && t.ID == id })
		if i < 0 {
			return ErrNoNotifyTarget
		}
		removed = doc.Targets[i]
		doc.Targets = slices.Delete(doc.Targets, i, i+1)
		return nil
	})
	return removed, err
}

// List returns a copy of all configured targets.
func (s *NotifyStore) List() ([]NotifyTarget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.read()
	if err != nil {
		return nil, err
	}
	out := make([]NotifyTarget, len(doc.Targets))
	copy(out, doc.Targets)
	return out, nil
}

// Remove deletes a target by zero-based index or by exact URL match. It returns
// the removed target so callers can report what was removed.
func (s *NotifyStore) Remove(indexOrURL string) (NotifyTarget, error) {
	var removed NotifyTarget
	err := s.withWriteLock(func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		doc, err := s.read()
		if err != nil {
			return err
		}
		if len(doc.Targets) == 0 {
			return fmt.Errorf("no notification targets configured")
		}
		idx := -1
		// Try index first.
		if n, convErr := parseIndex(indexOrURL); convErr == nil {
			if n < 0 || n >= len(doc.Targets) {
				return fmt.Errorf("index %d out of range (have %d targets)", n, len(doc.Targets))
			}
			idx = n
		} else {
			// Fall back to URL match.
			want := strings.TrimSpace(indexOrURL)
			for i := range doc.Targets {
				if doc.Targets[i].URL == want {
					idx = i
					break
				}
			}
			if idx == -1 {
				return fmt.Errorf("no target matching %q (use an index from 'fleet notify list' or the exact url)", indexOrURL)
			}
		}
		removed = doc.Targets[idx]
		doc.Targets = append(doc.Targets[:idx], doc.Targets[idx+1:]...)
		if err := s.write(doc); err != nil {
			return err
		}
		return nil
	})
	return removed, err
}

// parseIndex parses a non-negative integer index, rejecting anything that looks
// like a URL so "https://..." doesn't accidentally parse.
func parseIndex(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("not an index")
		}
		n = n*10 + int(r-'0')
	}
	return n, nil
}

// metadataPrefixes are the cloud metadata and credential endpoints. Reaching
// one via a webhook could expose instance credentials, so they are blocked
// ALWAYS, even for allow-internal targets.
var metadataPrefixes = []netip.Prefix{
	netip.MustParsePrefix("169.254.169.0/24"),   // the common metadata address, AWS time and DNS
	netip.MustParsePrefix("169.254.170.0/24"),   // AWS ECS task and EKS pod credentials
	netip.MustParsePrefix("169.254.0.23/32"),    // Tencent Cloud
	netip.MustParsePrefix("169.254.42.42/32"),   // Scaleway
	netip.MustParsePrefix("100.100.100.200/32"), // Alibaba Cloud
	netip.MustParsePrefix("192.0.0.192/32"),     // Oracle Cloud (classic)
	netip.MustParsePrefix("168.63.129.16/32"),   // Azure platform endpoint
	netip.MustParsePrefix("fd00:ec2::/32"),      // AWS over IPv6
	netip.MustParsePrefix("fd20:ce::254/128"),   // Google Cloud over IPv6
	netip.MustParsePrefix("fd00:42::42/128"),    // Scaleway over IPv6
}

// cgnatPrefix is the shared address space (RFC 6598) carriers, some clouds and
// overlay networks such as Tailscale use inside. Go's IsPrivate leaves it out.
var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// nat64Prefix embeds an IPv4 address in its last 32 bits (RFC 6052).
var nat64Prefix = netip.MustParsePrefix("64:ff9b::/96")

// comparableNotifyIP is ip as the prefixes above are written: an IPv4 address
// mapped into IPv6, or reached through NAT64, is that IPv4 address.
func comparableNotifyIP(ip net.IP) (netip.Addr, bool) {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return netip.Addr{}, false
	}
	addr = addr.Unmap()
	if nat64Prefix.Contains(addr) {
		b := addr.As16()
		addr = netip.AddrFrom4([4]byte(b[12:]))
	}
	return addr, true
}

// isMetadataIP reports whether ip is a cloud metadata or credential endpoint.
func isMetadataIP(ip net.IP) bool {
	addr, ok := comparableNotifyIP(ip)
	return ok && slices.ContainsFunc(metadataPrefixes, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// isBlockedSSRFIP reports whether ip must never be reached (true) given the
// target's allow-internal flag. The cloud metadata endpoints are always
// blocked. When allowInternal is false, loopback, link-local, private (RFC1918
// / ULA) and shared (100.64.0.0/10) ranges are also blocked. Public addresses
// are allowed.
func isBlockedSSRFIP(ip net.IP, allowInternal bool) bool {
	addr, ok := comparableNotifyIP(ip)
	if !ok || isMetadataIP(ip) {
		return true
	}
	if allowInternal {
		return false
	}
	return addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsUnspecified() || addr.IsPrivate() || cgnatPrefix.Contains(addr)
}

// notifyLookupIP and notifyDial are how a delivery resolves its host and opens
// its connection. Vars only so tests can answer for a name without DNS and see
// which address is dialled.
var (
	notifyLookupIP = net.LookupIP
	notifyDial     = (&net.Dialer{Timeout: 8 * time.Second}).DialContext
)

// guardSSRF resolves the URL host and refuses delivery to any address the SSRF
// policy blocks (see isBlockedSSRFIP). It resolves the host once here and the
// caller's resolved IP is what the request connects to via a pinned dialer, so a
// DNS-rebind between this check and the dial cannot slip a blocked IP through.
// It returns the single safe IP to dial.
func guardSSRF(rawURL string, allowInternal bool) (net.IP, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse url: %w", withoutURL(err))
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("notification url %q has no host", redactNotifyURL(rawURL))
	}

	// A literal IP host needs no DNS lookup.
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedSSRFIP(ip, allowInternal) {
			return nil, ssrfBlockedErr(host, ip, allowInternal)
		}
		return ip, nil
	}

	ips, err := notifyLookupIP(host)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("resolve %q: no addresses", host)
	}
	// Block if ANY resolved address is blocked: a host that resolves to both a
	// public and a blocked IP must not be reachable via the blocked one.
	for _, ip := range ips {
		if isBlockedSSRFIP(ip, allowInternal) {
			return nil, ssrfBlockedErr(host, ip, allowInternal)
		}
	}
	return ips[0], nil
}

// ssrfPinnedTransport returns an *http.Transport derived from base that dials
// EVERY address to ip (preserving the requested port). It is how Send forces the
// connection to the validated IP, defeating a DNS rebind between guardSSRF and
// the dial. base may be nil, an *http.Transport (cloned), or any other
// RoundTripper (in which case a fresh transport is used so pinning still applies).
func ssrfPinnedTransport(base http.RoundTripper, ip net.IP) *http.Transport {
	t := cloneNotifyTransport(base)
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		// Replace the host with the validated IP; keep the caller's port.
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		return notifyDial(ctx, network, net.JoinHostPort(ip.String(), port))
	}
	return t
}

func ssrfBlockedErr(host string, ip net.IP, allowInternal bool) error {
	if isMetadataIP(ip) {
		return &notifyBlockedError{fmt.Sprintf("refusing to deliver notification to %s (%s): cloud metadata endpoints are always blocked", host, ip)}
	}
	return &notifyBlockedError{fmt.Sprintf("refusing to deliver notification to %s (%s): internal/loopback/private/shared (100.64.0.0/10) address blocked (re-add the target with `fleet notify add ... --allow-internal` to permit this; cloud metadata endpoints stay blocked either way)", host, ip)}
}

// notifyBlockedError is a delivery the SSRF policy refused; retrying cannot
// change the answer.
type notifyBlockedError struct{ msg string }

func (e *notifyBlockedError) Error() string { return e.msg }

// notifyStatusError is a non-2xx answer from a notification target.
type notifyStatusError struct {
	target string // redacted URL
	code   int
	status string
}

func (e *notifyStatusError) Error() string {
	return fmt.Sprintf("post to %s: unexpected status %s", e.target, e.status)
}

// proxiedInternalHosts are names that, resolved by a proxy rather than by the
// controller, would point at the proxy's own machine or its cloud metadata
// endpoint.
var proxiedInternalHosts = []string{"localhost", "metadata.google.internal", "metadata.goog", "metadata",
	"instance-data", "instance-data.ec2.internal", "metadata.tencentyun.com"}

// guardSSRFViaProxy applies the SSRF policy to a delivery that goes through an
// HTTP(S) proxy. The proxy resolves the host and opens the connection, so the
// controller cannot pin the address; it still refuses a literal blocked IP,
// a host that resolves here to a blocked IP, and (unless allowInternal) names
// that mean the proxy's own machine. A host that does not resolve here is
// left to the proxy: proxy-only networks often cannot resolve outside names.
func guardSSRFViaProxy(rawURL string, allowInternal bool) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("parse url: %w", withoutURL(err))
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("notification url %q has no host", redactNotifyURL(rawURL))
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedSSRFIP(ip, allowInternal) {
			return ssrfBlockedErr(host, ip, allowInternal)
		}
		return nil
	}
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	for _, internal := range proxiedInternalHosts {
		if name == internal || strings.HasSuffix(name, "."+internal) {
			if internal != "localhost" || !allowInternal {
				return &notifyBlockedError{fmt.Sprintf("refusing to deliver notification to %s through the proxy: it names an internal endpoint", host)}
			}
		}
	}
	ips, err := notifyLookupIP(host)
	if err != nil {
		return nil
	}
	for _, ip := range ips {
		if isBlockedSSRFIP(ip, allowInternal) {
			return ssrfBlockedErr(host, ip, allowInternal)
		}
	}
	return nil
}

// redactNotifyURL shortens a target URL to its scheme and host for messages
// and logs: the path of a Slack (or most other) webhook URL is its secret.
func redactNotifyURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "<notification target>"
	}
	out := u.Scheme + "://" + u.Host
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" {
		out += "/…"
	}
	return out
}

// escapeSlackText escapes the three characters Slack's mrkdwn treats as
// control characters, so text from a server (an agent's error message, say)
// cannot ping @channel or post a disguised link.
func escapeSlackText(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// Send POSTs a single notification to one target. Slack targets receive
// {"text": message} with &, < and > escaped; webhook targets receive {event,
// message, time}. A non-2xx HTTP status is treated as an error. Errors name
// the target by scheme and host only: a webhook URL's path is a secret.
//
// Before delivery it applies an SSRF guard: the URL host is resolved and the
// request is refused if it would reach a blocked address (always the cloud
// metadata endpoints; also loopback/link-local/private/shared unless the target
// opts in with AllowInternal). A webhook target with a Secret gets a signature
// and a timestamp in headers; see signNotification.
// When an HTTP(S) proxy applies to the URL (HTTPS_PROXY and friends), the
// request goes to the proxy, which resolves the host; see guardSSRFViaProxy.
func (s *NotifyStore) Send(target NotifyTarget, event, message string) error {
	return s.sendAt(target, event, message, time.Now())
}

// sendAt is Send with an explicit event time: queued notifications report when
// the event happened, not when the background dispatcher got to deliver it.
func (s *NotifyStore) sendAt(target NotifyTarget, event, message string, at time.Time) error {
	var body []byte
	var err error
	switch target.Kind {
	case NotifyKindSlack:
		body, err = json.Marshal(map[string]string{"text": escapeSlackText(message)})
	case NotifyKindWebhook:
		body, err = json.Marshal(map[string]string{
			"event":   event,
			"message": message,
			"time":    at.UTC().Format(time.RFC3339),
		})
	default:
		return fmt.Errorf("invalid kind %q", target.Kind)
	}
	if err != nil {
		return fmt.Errorf("encode notification: %w", err)
	}

	shown := redactNotifyURL(target.URL)
	req, err := http.NewRequest(http.MethodPost, target.URL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request for %s: %w", shown, withoutURL(err))
	}
	req.Header.Set("Content-Type", "application/json")
	if target.Secret != "" && target.Kind == NotifyKindWebhook {
		sentAt := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set(NotifyTimestampHeader, sentAt)
		req.Header.Set(NotifySignatureHeader, signNotification(target.Secret, sentAt, body))
	}

	client := s.client
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}
	// We clone the client so the shared/base client is never mutated.
	pinned := *client
	proxy, err := notifyProxyFor(client.Transport, req)
	if err != nil {
		return fmt.Errorf("proxy for %s: %w", shown, err)
	}
	if proxy != nil {
		// The connection goes to the proxy, which resolves the webhook host
		// itself; pinning the dial to the webhook's IP would send it to that
		// IP on the proxy's port instead.
		if err := guardSSRFViaProxy(target.URL, target.AllowInternal); err != nil {
			return err
		}
		pinned.Transport = cloneNotifyTransport(client.Transport)
		// Nothing pins the dial here, so a redirect could send the request on
		// to any host: each hop is checked like the first.
		pinned.CheckRedirect = func(next *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return guardSSRFViaProxy(next.URL.String(), target.AllowInternal)
		}
	} else {
		safeIP, err := guardSSRF(target.URL, target.AllowInternal)
		if err != nil {
			return err
		}
		// Pin every dial for this request to the IP we just validated. This
		// closes the DNS-rebind TOCTOU window: even if the host's DNS now
		// resolves to a blocked address, the connection still goes to the
		// address that passed guardSSRF (the requested port is preserved).
		pinned.Transport = ssrfPinnedTransport(client.Transport, safeIP)
	}
	resp, err := pinned.Do(req)
	if err != nil {
		return fmt.Errorf("post to %s: %w", shown, withoutURL(err))
	}
	defer resp.Body.Close()
	// Read a little of the answer, so the target sees it taken, and discard it.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &notifyStatusError{target: shown, code: resp.StatusCode, status: resp.Status}
	}
	return nil
}

// withoutURL drops the *url.Error wrapper, which repeats the full (secret)
// target URL, keeping what went wrong.
func withoutURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return urlErr.Err
	}
	return err
}

// notifyProxyFor returns the proxy the transport base (or the default one)
// would use for req, or nil for a direct connection.
func notifyProxyFor(base http.RoundTripper, req *http.Request) (*url.URL, error) {
	t := cloneNotifyTransport(base)
	if t.Proxy == nil {
		return nil, nil
	}
	return t.Proxy(req)
}

// cloneNotifyTransport returns a copy of base when it is an *http.Transport,
// else of http.DefaultTransport. The copy serves one delivery, since the
// address it dials is pinned for that delivery, so it keeps no connection
// open: an idle one could never be reused and would hold a socket and its
// goroutines until the idle timeout.
func cloneNotifyTransport(base http.RoundTripper) *http.Transport {
	t := &http.Transport{}
	if bt, ok := base.(*http.Transport); ok && bt != nil {
		t = bt.Clone()
	} else if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		t = dt.Clone()
	}
	t.DisableKeepAlives = true
	return t
}

// retryableNotifyError reports whether a failed delivery may succeed when
// tried again soon: a refused or reset connection, a failed lookup, a 429 or
// a 5xx. A refused target, a 4xx or a bad URL will fail the same way again,
// and a timeout is not retried either: each attempt already waited the
// client's full timeout, and the single delivery worker would stall for
// several of them.
func retryableNotifyError(err error) bool {
	var blocked *notifyBlockedError
	if errors.As(err, &blocked) {
		return false
	}
	var status *notifyStatusError
	if errors.As(err, &status) {
		return status.code == http.StatusTooManyRequests || status.code >= 500
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return false
	}
	var opErr *net.OpError
	var dnsErr *net.DNSError
	return errors.As(err, &opErr) || errors.As(err, &dnsErr) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// notifyRetryDelays are the waits before the second and third delivery
// attempt to a target whose failure looks temporary. They add up to well
// under notifyFlushTimeout, so a short-lived command can still retry before
// it exits. A var only so tests can shorten it.
var notifyRetryDelays = []time.Duration{time.Second, 3 * time.Second}

// sendWithRetry delivers to one target, retrying temporary failures.
func (s *NotifyStore) sendWithRetry(target NotifyTarget, event, message string, at time.Time) error {
	for attempt := 0; ; attempt++ {
		err := s.sendAt(target, event, message, at)
		if err == nil || attempt >= len(notifyRetryDelays) || !retryableNotifyError(err) {
			return err
		}
		time.Sleep(notifyRetryDelays[attempt])
	}
}

// describeNotifyTarget names a target for logs and the audit log without its
// secret path.
func describeNotifyTarget(t NotifyTarget) string {
	return string(t.Kind) + " " + redactNotifyURL(t.URL)
}

// Fire sends message to every target subscribed to event. It attempts all
// matching targets, retrying temporary failures, and returns a combined error
// if any failed. A nil error means every matching target (possibly zero) was
// delivered successfully. Each target that could not be reached is also
// reported on the notification log (stderr), since callers fire and forget.
func (s *NotifyStore) Fire(event, message string) error {
	return s.fireAt(event, message, time.Now(), logNotifyFailure)
}

// fireAt is Fire with the event time and a report hook called once for each
// target that could not be reached (or with a zero target when the targets
// could not be loaded).
func (s *NotifyStore) fireAt(event, message string, at time.Time, report func(event string, target NotifyTarget, err error)) error {
	targets, err := s.List()
	if err != nil {
		if report != nil {
			report(event, NotifyTarget{}, err)
		}
		return err
	}
	var errs []string
	for _, t := range targets {
		if !t.Subscribed(event) {
			continue
		}
		if sendErr := s.sendWithRetry(t, event, message, at); sendErr != nil {
			errs = append(errs, sendErr.Error())
			if report != nil {
				report(event, t, sendErr)
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("notify fire %q: %s", event, strings.Join(errs, "; "))
	}
	return nil
}

// logNotifyFailure reports an undelivered notification on the notification
// log.
func logNotifyFailure(event string, target NotifyTarget, err error) {
	if target.URL == "" {
		fmt.Fprintf(notifyLog, "fleet: could not send the %q notification: %v\n", event, err)
		return
	}
	fmt.Fprintf(notifyLog, "fleet: could not deliver the %q notification to %s: %v\n", event, describeNotifyTarget(target), err)
}
