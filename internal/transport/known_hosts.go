// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" // #nosec G505 -- OpenSSH hashed known_hosts names are HMAC-SHA1 by format; used only to match them
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/cenvero/fleet/internal/fsx"
)

// pinMu serializes, within this process, every read-decide-write of a
// known_hosts file: first-use pins, replacements and removals. Other processes
// (the CLI and the daemon, or two CLIs) are excluded by an advisory lock on a
// sidecar file next to known_hosts, taken while pinMu is held; see
// withKnownHostsLock. Every check re-reads the file under both locks, so a
// decision is never made from a snapshot another dial has since changed.
var pinMu sync.Mutex

const (
	knownHostsLockRetry = 5 * time.Millisecond
	// knownHostsLockTimeout stays well under the 10s SSH handshake bound: the
	// lock is held only for a read and a small write.
	knownHostsLockTimeout = 5 * time.Second
)

type HostKeyState struct {
	Fingerprint string
	StoredAs    string
	Outcome     string
}

// HostKeyMismatchError is returned when the key a host presents cannot be
// accepted against known_hosts: a different key is pinned for it (a possible
// man-in-the-middle), an entry for it cannot be parsed, or the key differs
// from the fingerprint the operator said to expect. Callers recognise it with
// errors.As; when a pinned key exists, errors.As also finds the underlying
// *knownhosts.KeyError.
type HostKeyMismatchError struct {
	// Host is the host as known_hosts stores it (e.g. "[10.0.0.5]:2222").
	Host string
	// Presented is the SHA256 fingerprint of the key the host presented.
	Presented string
	// Pinned lists the fingerprints known_hosts holds for the host, if any.
	Pinned []string
	// UnparsableLine is the 1-based line of an entry for the host that could
	// not be parsed, or 0.
	UnparsableLine int
	// KeyErr is the knownhosts lookup result when a pinned key was found.
	KeyErr *knownhosts.KeyError

	msg string
}

func (e *HostKeyMismatchError) Error() string { return e.msg }

func (e *HostKeyMismatchError) Unwrap() error {
	if e.KeyErr == nil {
		return nil
	}
	return e.KeyErr
}

func pinnedFingerprints(keyErr *knownhosts.KeyError) []string {
	if keyErr == nil {
		return nil
	}
	out := make([]string, 0, len(keyErr.Want))
	for _, want := range keyErr.Want {
		out = append(out, ssh.FingerprintSHA256(want.Key))
	}
	return out
}

func changedHostKeyError(normalized string, keyErr *knownhosts.KeyError, key ssh.PublicKey) error {
	oldFP := ssh.FingerprintSHA256(keyErr.Want[0].Key)
	newFP := ssh.FingerprintSHA256(key)
	return &HostKeyMismatchError{
		Host:      normalized,
		Presented: newFP,
		Pinned:    pinnedFingerprints(keyErr),
		KeyErr:    keyErr,
		msg: fmt.Sprintf(
			"host key changed for %s: possible MITM; pinned %s but server presented %s. "+
				"Remove the pin to re-trust (e.g. `fleet server reconnect --accept-new-host-key` "+
				"after verifying the new key out of band)",
			normalized, oldFP, newFP),
	}
}

// hostKeyVerdict is how a presented key relates to what known_hosts holds.
type hostKeyVerdict int

const (
	hostKeyUnknown hostKeyVerdict = iota
	hostKeyMatches
	hostKeyDiffers
)

// checkKnownHost reads path afresh and reports how key relates to the entries
// for hostname. The caller holds the known_hosts lock. An entry for the host
// that the knownhosts parser skipped (a corrupt line, a truncated write, two
// lines joined by a missing newline) is reported as a *HostKeyMismatchError
// rather than as hostKeyUnknown: treating it as "not pinned yet" would let any
// key be pinned or, worse, accepted.
func checkKnownHost(path, hostname string, remote net.Addr, key ssh.PublicKey) (hostKeyVerdict, *knownhosts.KeyError, error) {
	base, err := fsx.Patiently(func() (ssh.HostKeyCallback, error) { return knownhosts.New(path) })
	if err != nil {
		return 0, nil, fmt.Errorf("load known_hosts %s: %w", path, err)
	}
	err = base(hostname, remote, key)
	if err == nil {
		return hostKeyMatches, nil, nil
	}
	var keyErr *knownhosts.KeyError
	if !errors.As(err, &keyErr) {
		return 0, nil, err
	}
	if len(keyErr.Want) > 0 {
		return hostKeyDiffers, keyErr, nil
	}
	// knownhosts checks the hostname when one is given, else the remote address.
	lookup := hostname
	if lookup == "" && remote != nil {
		lookup = remote.String()
	}
	data, err := fsx.ReadFile(path) // path is the controller-configured known_hosts file
	if err != nil {
		return 0, nil, fmt.Errorf("read known_hosts: %w", err)
	}
	host, port := splitKnownHostsAddress(lookup)
	if line := firstEntryFor(data, host, port); line > 0 {
		normalized := knownhosts.Normalize(lookup)
		return 0, nil, &HostKeyMismatchError{
			Host:           normalized,
			Presented:      ssh.FingerprintSHA256(key),
			UnparsableLine: line,
			msg: fmt.Sprintf(
				"host key for %s cannot be verified: line %d of %s names this host but cannot be parsed. "+
					"Fix or remove that line, or re-pin the host explicitly after verifying its key out of band",
				normalized, line, path),
		}
	}
	return hostKeyUnknown, nil, nil
}

// hostKeyPinner verifies a presented host key against known_hosts and pins it
// on first use, or replaces it on an explicit operator re-pin. Each check runs
// under the known_hosts lock against a fresh read of the file.
type hostKeyPinner struct {
	path         string
	forceReplace bool
	// expectedFingerprint, when set, is the only key that may be newly pinned
	// or replace an existing pin.
	expectedFingerprint string
	state               *HostKeyState

	// Deferred mode (DialContext): the key accepted during the first key
	// exchange and the write it still needs, committed once the connection
	// has proved to be a fleet agent.
	mu       sync.Mutex
	seen     ssh.PublicKey
	hostname string
	remote   net.Addr
	pending  pinAction
}

type pinAction int

const (
	pinNone pinAction = iota
	pinAppend
	pinReplace
)

func newHostKeyPinner(path string, forceReplace bool, expectedFingerprint string, state *HostKeyState) (*hostKeyPinner, error) {
	if err := ensureKnownHostsFile(path); err != nil {
		return nil, err
	}
	// Fail early on a file that cannot be loaded at all.
	if _, err := fsx.Patiently(func() (ssh.HostKeyCallback, error) { return knownhosts.New(path) }); err != nil {
		return nil, fmt.Errorf("load known_hosts %s: %w", path, err)
	}
	return &hostKeyPinner{
		path:                path,
		forceReplace:        forceReplace,
		expectedFingerprint: strings.TrimSpace(expectedFingerprint),
		state:               state,
	}, nil
}

func (p *hostKeyPinner) record(normalized string, key ssh.PublicKey) {
	if p.state != nil {
		p.state.Fingerprint = ssh.FingerprintSHA256(key)
		p.state.StoredAs = normalized
	}
}

func (p *hostKeyPinner) setOutcome(outcome string) {
	if p.state != nil {
		p.state.Outcome = outcome
	}
}

// checkExpected refuses a new pin whose key is not the fingerprint the
// operator verified out of band.
func (p *hostKeyPinner) checkExpected(normalized string, key ssh.PublicKey, keyErr *knownhosts.KeyError) error {
	if p.expectedFingerprint == "" {
		return nil
	}
	presented := ssh.FingerprintSHA256(key)
	if presented == p.expectedFingerprint {
		return nil
	}
	return &HostKeyMismatchError{
		Host:      normalized,
		Presented: presented,
		Pinned:    pinnedFingerprints(keyErr),
		KeyErr:    keyErr,
		msg: fmt.Sprintf("host key for %s is %s, not the expected %s; refusing to pin it (possible MITM)",
			normalized, presented, p.expectedFingerprint),
	}
}

// decide works out what accepting key for hostname needs. The caller holds the
// known_hosts lock.
func (p *hostKeyPinner) decide(hostname string, remote net.Addr, key ssh.PublicKey) (pinAction, error) {
	normalized := knownhosts.Normalize(hostname)
	verdict, keyErr, err := checkKnownHost(p.path, hostname, remote, key)
	if err != nil {
		var mismatch *HostKeyMismatchError
		if errors.As(err, &mismatch) {
			// An unparsable entry is replaced only on an explicit re-pin.
			if p.forceReplace {
				if err := p.checkExpected(normalized, key, nil); err != nil {
					p.setOutcome("rejected")
					return pinNone, err
				}
				return pinReplace, nil
			}
			p.setOutcome("rejected")
		}
		return pinNone, err
	}
	switch verdict {
	case hostKeyMatches:
		return pinNone, nil
	case hostKeyUnknown:
		if err := p.checkExpected(normalized, key, nil); err != nil {
			p.setOutcome("rejected")
			return pinNone, err
		}
		return pinAppend, nil
	default:
		// A pin exists and the presented key does not match it: possible MITM.
		// Refuse by default and tell the operator exactly how to recover.
		if !p.forceReplace {
			p.setOutcome("rejected")
			return pinNone, changedHostKeyError(normalized, keyErr, key)
		}
		// Explicit, operator-authorized re-pin after out-of-band verification.
		if err := p.checkExpected(normalized, key, keyErr); err != nil {
			p.setOutcome("rejected")
			return pinNone, err
		}
		return pinReplace, nil
	}
}

// apply performs action for hostname (the "host:port" being dialled) and
// records its outcome. The caller holds the known_hosts lock.
func (p *hostKeyPinner) apply(action pinAction, hostname string, key ssh.PublicKey) error {
	switch action {
	case pinAppend:
		if err := appendKnownHostLocked(p.path, knownhosts.Normalize(hostname), key); err != nil {
			return err
		}
		p.setOutcome("pinned")
	case pinReplace:
		if err := replaceKnownHostLocked(p.path, hostname, key); err != nil {
			return err
		}
		p.setOutcome("replaced")
	default:
		p.setOutcome("known")
	}
	return nil
}

// pinNow verifies key and writes any pin straight away, inside the host-key
// callback. It re-checks the file on every call, including rekeys.
func (p *hostKeyPinner) pinNow(hostname string, remote net.Addr, key ssh.PublicKey) error {
	// knownhosts.check() looks up by hostname (the address argument to
	// ssh.Dial), not by the remote IP. Store and replace using the same
	// hostname-based key so lookups always match what we wrote.
	normalized := knownhosts.Normalize(hostname)
	p.record(normalized, key)
	return withKnownHostsLock(p.path, func() error {
		action, err := p.decide(hostname, remote, key)
		if err != nil {
			return err
		}
		return p.apply(action, hostname, key)
	})
}

// verifyDeferred is the host-key callback for a dial that pins only once the
// connection is proven (see commit). It verifies the first key exchange's key
// against the file and remembers it; a rekey must present the same key.
func (p *hostKeyPinner) verifyDeferred(hostname string, remote net.Addr, key ssh.PublicKey) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	normalized := knownhosts.Normalize(hostname)
	if p.seen != nil {
		if bytes.Equal(p.seen.Marshal(), key.Marshal()) {
			return nil
		}
		p.setOutcome("rejected")
		return &HostKeyMismatchError{
			Host:      normalized,
			Presented: ssh.FingerprintSHA256(key),
			Pinned:    []string{ssh.FingerprintSHA256(p.seen)},
			msg: fmt.Sprintf("host key for %s changed during the connection: accepted %s, now presented %s (possible MITM)",
				normalized, ssh.FingerprintSHA256(p.seen), ssh.FingerprintSHA256(key)),
		}
	}
	p.record(normalized, key)
	var action pinAction
	err := withKnownHostsLock(p.path, func() error {
		var err error
		action, err = p.decide(hostname, remote, key)
		return err
	})
	if err != nil {
		return err
	}
	p.seen, p.hostname, p.remote, p.pending = key, hostname, remote, action
	if action == pinNone {
		p.setOutcome("known")
	}
	return nil
}

// commit writes the pin a deferred verification left pending. It re-checks the
// file first, so a different key pinned for the host in the meantime (by a
// concurrent dial or another process) makes it fail instead of being
// overwritten or ignored.
func (p *hostKeyPinner) commit() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.seen == nil {
		return errors.New("no host key was verified for this connection")
	}
	if p.pending == pinNone {
		return nil
	}
	return withKnownHostsLock(p.path, func() error {
		action, err := p.decide(p.hostname, p.remote, p.seen)
		if err != nil {
			return err
		}
		return p.apply(action, p.hostname, p.seen)
	})
}

// snapshot returns the recorded fingerprint and outcome under the pinner's
// lock, since a rekey may run the callback concurrently.
func (p *hostKeyPinner) snapshot() HostKeyState {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == nil {
		return HostKeyState{}
	}
	return *p.state
}

// NewTOFUHostKeyCallback returns a host-key callback that pins a host's key on
// first use (TOFU) and thereafter verifies it against the pinned value.
//
// SECURITY: a host-key MISMATCH (a pinned key exists but the presented key
// differs) is the exact signal host-key pinning is meant to catch — it means
// either the server's key legitimately rotated or an attacker is performing a
// man-in-the-middle attack. By default this callback REJECTS the connection on
// mismatch with a *HostKeyMismatchError; it never silently overwrites a pinned
// key. An entry for the host that cannot be parsed is refused the same way.
// Re-trusting a changed key is a deliberate operator action: either delete the
// pin (RemoveKnownHost / `fleet server reconnect --accept-new-host-key`) after
// out-of-band verification, or pass forceReplace=true.
//
// forceReplace must ONLY be set true on an explicit, operator-initiated re-pin
// after the new fingerprint has been verified out of band. It must NEVER be
// wired to a default-on flag or to any automated/unattended path, because that
// reintroduces the silent-replace MITM hole. First-use pinning (no existing
// pin) always happens regardless of forceReplace.
//
// The pin is written inside the callback, during key exchange. Connector.
// DialContext instead commits it only after the agent has accepted the
// controller key and opened the fleet RPC channel.
func NewTOFUHostKeyCallback(path string, forceReplace bool, state *HostKeyState) (ssh.HostKeyCallback, error) {
	p, err := newHostKeyPinner(path, forceReplace, "", state)
	if err != nil {
		return nil, err
	}
	return p.pinNow, nil
}

// NewInteractiveHostKeyCallback creates a host key callback that:
//   - Accepts and pins new hosts (TOFU)
//   - Shows the fingerprint when pinning a new host
//   - Prompts via promptFn when an existing host key changes; returns error if rejected
func NewInteractiveHostKeyCallback(path string, promptFn func(hostname, oldFP, newFP string) bool, state *HostKeyState) (ssh.HostKeyCallback, error) {
	return NewExpectingHostKeyCallback(path, promptFn, "", state)
}

// NewExpectingHostKeyCallback is NewInteractiveHostKeyCallback for a host whose
// fingerprint the operator has verified and given: nothing else is pinned for one that
// was never seen, either, and no password is sent to it.
func NewExpectingHostKeyCallback(path string, promptFn func(hostname, oldFP, newFP string) bool, expected string, state *HostKeyState) (ssh.HostKeyCallback, error) {
	p, err := newHostKeyPinner(path, false, expected, state)
	if err != nil {
		return nil, err
	}
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		normalized := knownhosts.Normalize(hostname)
		fp := ssh.FingerprintSHA256(key)
		p.record(normalized, key)
		var changed *knownhosts.KeyError
		err := withKnownHostsLock(path, func() error {
			verdict, keyErr, err := checkKnownHost(path, hostname, remote, key)
			if err != nil {
				return err
			}
			switch verdict {
			case hostKeyMatches:
				return p.apply(pinNone, hostname, key)
			case hostKeyUnknown:
				// New host — TOFU pin, unless another key was expected
				if err := p.checkExpected(normalized, key, nil); err != nil {
					p.setOutcome("rejected")
					return err
				}
				return p.apply(pinAppend, hostname, key)
			default:
				changed = keyErr
				return nil
			}
		})
		if err != nil || changed == nil {
			return err
		}
		// Host key changed. The prompt runs without the lock held; the file is
		// checked again before anything is replaced.
		oldFP := ssh.FingerprintSHA256(changed.Want[0].Key)
		if promptFn == nil || !promptFn(normalized, oldFP, fp) {
			p.setOutcome("rejected")
			return &HostKeyMismatchError{
				Host:      normalized,
				Presented: fp,
				Pinned:    pinnedFingerprints(changed),
				KeyErr:    changed,
				msg:       fmt.Sprintf("host key for %s has changed and was rejected", normalized),
			}
		}
		return withKnownHostsLock(path, func() error {
			verdict, keyErr, err := checkKnownHost(path, hostname, remote, key)
			if err != nil {
				return err
			}
			switch verdict {
			case hostKeyMatches:
				return p.apply(pinNone, hostname, key)
			case hostKeyUnknown:
				return p.apply(pinAppend, hostname, key)
			default:
				if now := ssh.FingerprintSHA256(keyErr.Want[0].Key); now != oldFP {
					return fmt.Errorf("pinned host key for %s changed to %s while waiting for confirmation; try again", normalized, now)
				}
				return p.apply(pinReplace, hostname, key)
			}
		})
	}, nil
}

// ReadLine reads a single line from a bufio.Reader, used for interactive prompts.
func ReadLine(r *bufio.Reader) string {
	line, _ := r.ReadString('\n')
	return strings.TrimSpace(line)
}

func ensureKnownHostsFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create known_hosts directory: %w", err)
	}
	// O_CREATE without O_TRUNC: create the file only if it is absent, and NEVER
	// truncate an existing one. The previous Stat-then-WriteFile(nil) was a TOCTOU
	// race — two callbacks created concurrently could BOTH observe "absent" and the
	// second's WriteFile would wipe a pin the first had already appended (lost
	// host-key pin under concurrent first-connections).
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304 -- controller-owned known_hosts path
	if err != nil {
		return fmt.Errorf("create known_hosts file: %w", err)
	}
	return f.Close()
}

// withKnownHostsLock runs fn holding pinMu and an advisory lock (flock on Unix,
// LockFileEx on Windows) on path+".lock", so pins, replacements and removals
// from different processes cannot interleave. The kernel drops the lock if the
// holder dies. The sidecar is never removed: unlinking it would let a new
// process lock a different inode while an existing holder still owns the old
// one. Acquisition is bounded and fails closed.
func withKnownHostsLock(path string, fn func() error) (retErr error) {
	pinMu.Lock()
	defer pinMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create known_hosts directory: %w", err)
	}
	lockPath := path + ".lock"
	file, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- fixed sidecar next to the known_hosts file
	if err != nil {
		return fmt.Errorf("open known_hosts lock: %w", err)
	}
	defer func() {
		if closeErr := fsx.Unlock(file); retErr == nil && closeErr != nil {
			retErr = fmt.Errorf("release known_hosts lock: %w", closeErr)
		}
	}()
	deadline := time.Now().Add(knownHostsLockTimeout)
	for {
		acquired, lockErr := fsx.TryLock(file)
		if lockErr != nil {
			return fmt.Errorf("acquire known_hosts lock: %w", lockErr)
		}
		if acquired {
			return fn()
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("acquire known_hosts lock: timed out waiting for %s", lockPath)
		}
		time.Sleep(knownHostsLockRetry)
	}
}

// splitKnownHostsAddress splits a "host:port" address the way knownhosts
// matches it. An address without a port means port 22. It also accepts an
// unbracketed IPv6 host followed by ":port" (e.g. "2001:db8::1:2222", which
// fmt.Sprintf("%s:%d") produces), taking the last colon as the separator.
func splitKnownHostsAddress(address string) (host, port string) {
	if h, p, err := net.SplitHostPort(address); err == nil {
		return h, p
	}
	if i := strings.LastIndex(address, ":"); i > 0 {
		h, p := address[:i], address[i+1:]
		if ip := net.ParseIP(h); ip != nil && ip.To4() == nil {
			if n, err := strconv.Atoi(p); err == nil && n > 0 && n <= 65535 {
				return h, p
			}
		}
	}
	return strings.TrimSuffix(strings.TrimPrefix(address, "["), "]"), "22"
}

// knownHostsEntry splits a known_hosts line into its marker and host field.
// ok is false for blank lines, comments and @revoked lines, which pin nothing.
func knownHostsEntry(line string) (marker, hosts string, ok bool) {
	fields := strings.Fields(line)
	if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
		return "", "", false
	}
	if strings.HasPrefix(fields[0], "@") {
		if fields[0] != "@cert-authority" || len(fields) < 2 {
			return "", "", false
		}
		return fields[0], fields[1], true
	}
	return "", fields[0], true
}

// firstEntryFor returns the 1-based line number of the first entry whose host
// field matches host:port, whether or not the rest of the line parses, or 0.
func firstEntryFor(data []byte, host, port string) int {
	for i, line := range strings.Split(string(data), "\n") {
		if _, hosts, ok := knownHostsEntry(line); ok && hostFieldMatches(hosts, host, port) {
			return i + 1
		}
	}
	return 0
}

// hostFieldMatches reports whether a known_hosts host field (a comma list of
// names with optional wildcards and "!" negations, or one hashed name) matches
// host:port, with the semantics of golang.org/x/crypto/ssh/knownhosts.
func hostFieldMatches(field, host, port string) bool {
	if strings.HasPrefix(field, "|") {
		return hashedHostMatches(field, host, port)
	}
	matched := false
	for _, pattern := range strings.Split(field, ",") {
		negate := strings.HasPrefix(pattern, "!")
		pattern = strings.TrimPrefix(pattern, "!")
		if pattern == "" || !hostPatternMatches(pattern, host, port) {
			continue
		}
		if negate {
			return false
		}
		matched = true
	}
	return matched
}

func hostPatternMatches(pattern, host, port string) bool {
	h, p, err := net.SplitHostPort(pattern)
	if err != nil {
		if strings.HasPrefix(pattern, "[") {
			return false
		}
		h, p = pattern, "22"
	}
	return p == port && wildcardMatch(h, host)
}

// wildcardMatch mirrors knownhosts: '*' matches any run (separators included)
// and '?' any single byte.
func wildcardMatch(pat, str string) bool {
	for {
		if pat == "" {
			return str == ""
		}
		if str == "" {
			return false
		}
		if pat[0] == '*' {
			if len(pat) == 1 {
				return true
			}
			for j := range str {
				if wildcardMatch(pat[1:], str[j:]) {
					return true
				}
			}
			return false
		}
		if pat[0] != '?' && pat[0] != str[0] {
			return false
		}
		pat, str = pat[1:], str[1:]
	}
}

func hashedHostMatches(field, host, port string) bool {
	parts := strings.Split(strings.TrimPrefix(field, "|"), "|")
	if len(parts) != 3 || parts[0] != "1" {
		return false
	}
	salt, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	want, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	mac := hmac.New(sha1.New, salt)
	_, _ = mac.Write([]byte(knownhosts.Normalize(net.JoinHostPort(host, port))))
	return hmac.Equal(mac.Sum(nil), want)
}

func isWildcardPattern(pattern string) bool {
	return strings.ContainsAny(pattern, "*?")
}

// linesWithoutHost returns the lines of a known_hosts file with every entry for
// host:port taken out, so nothing left in the file still vouches for a key for
// it. A line naming only that host is dropped (plain, "[h]:22", hashed, or one
// that does not parse). From a comma list only the matching names are
// removed. A matching wildcard is kept for the other hosts it covers and gets
// a "!host" exception. Blank lines are dropped; comments and other entries are
// kept as they are.
func linesWithoutHost(data []byte, host, port string) []string {
	exception := "!" + knownhosts.Normalize(net.JoinHostPort(host, port))
	lines := strings.Split(string(data), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		marker, hosts, ok := knownHostsEntry(trimmed)
		if !ok || !hostFieldMatches(hosts, host, port) {
			kept = append(kept, line)
			continue
		}
		if strings.HasPrefix(hosts, "|") {
			continue
		}
		var names []string
		positive, wildcard := false, false
		for _, pattern := range strings.Split(hosts, ",") {
			if pattern == "" {
				continue
			}
			if !strings.HasPrefix(pattern, "!") && hostPatternMatches(pattern, host, port) {
				if !isWildcardPattern(pattern) {
					continue
				}
				wildcard = true
			}
			if !strings.HasPrefix(pattern, "!") {
				positive = true
			}
			names = append(names, pattern)
		}
		if !positive {
			continue
		}
		if wildcard {
			names = append(names, exception)
		}
		// Rebuild the line with the new host field and the rest unchanged.
		rest := trimmed
		prefix := ""
		if marker != "" {
			prefix = marker + " "
			rest = strings.TrimSpace(strings.TrimPrefix(rest, marker))
		}
		rest = strings.TrimSpace(strings.TrimPrefix(rest, hosts))
		kept = append(kept, prefix+strings.Join(names, ",")+" "+rest)
	}
	return kept
}

// RemoveKnownHost removes all known_hosts entries for the given address, in
// every form knownhosts would match (see linesWithoutHost). address should be
// in "host:port" form; an unbracketed IPv6 host followed by ":port" is
// accepted too. No-ops silently if the file does not exist or the address
// isn't present.
func RemoveKnownHost(path, address string) error {
	host, port := splitKnownHostsAddress(address)
	return withKnownHostsLock(path, func() error {
		data, err := fsx.ReadFile(path) // path is the controller-configured known_hosts file; host entries are separately validated
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read known_hosts: %w", err)
		}
		return atomicWriteKnownHosts(path, joinKnownHostsLines(linesWithoutHost(data, host, port)))
	})
}

// CopyKnownHost pins for the address to what is pinned for from, instead of what
// was pinned there before. Both are in "host:port" form. Without a pin for from
// nothing changes.
func CopyKnownHost(path, from, to string) error {
	if err := ensureKnownHostsFile(path); err != nil {
		return err
	}
	return withKnownHostsLock(path, func() error {
		// The lookup names the keys it would have accepted instead of this one.
		public, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		nobody, err := ssh.NewPublicKey(public)
		if err != nil {
			return err
		}
		verdict, pinned, err := checkKnownHost(path, from, &net.TCPAddr{}, nobody)
		if err != nil {
			return err
		}
		if verdict != hostKeyDiffers {
			return nil
		}
		data, err := fsx.ReadFile(path) // path is the controller-configured known_hosts file; host entries are separately validated
		if err != nil {
			return fmt.Errorf("read known_hosts: %w", err)
		}
		host, port := splitKnownHostsAddress(to)
		lines := linesWithoutHost(data, host, port)
		for _, known := range pinned.Want {
			lines = append(lines, knownhosts.Line([]string{knownhosts.Normalize(to)}, known.Key))
		}
		return atomicWriteKnownHosts(path, joinKnownHostsLines(lines))
	})
}

func joinKnownHostsLines(lines []string) []byte {
	content := strings.Join(lines, "\n")
	if content != "" {
		content += "\n"
	}
	return []byte(content)
}

// atomicWriteKnownHosts replaces path's contents atomically: it writes and
// fsyncs a temp file in the same directory and rename()s it over path. A
// rename within a directory is atomic on POSIX and replace-on-Windows, so a
// crash mid-write can never leave a truncated known_hosts (which would silently
// drop every pin and reopen the whole fleet to first-use MITM on the next
// reconnect). When path is a symlink, the file it points to is replaced and
// the link is kept. Mirrors the temp+publish pattern used by
// EnsureEd25519Signer. The caller holds the known_hosts lock.
func atomicWriteKnownHosts(path string, data []byte) error {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		if _, lerr := os.Lstat(path); !os.IsNotExist(lerr) {
			return fmt.Errorf("resolve known_hosts %s: %w", path, err)
		}
		target = path
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".known_hosts-*")
	if err != nil {
		return fmt.Errorf("create known_hosts temp: %w", err)
	}
	tmpPath := tmp.Name()
	// Best-effort cleanup if we bail before the rename; a no-op once renamed.
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod known_hosts temp: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write known_hosts temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync known_hosts temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("flush known_hosts temp: %w", err)
	}
	if err := fsx.Replace(tmpPath, target); err != nil {
		return fmt.Errorf("rename known_hosts into place: %w", err)
	}
	return nil
}

// appendKnownHostLocked appends a pin for address. The caller holds the
// known_hosts lock and has just checked that the file holds no entry for it.
// The append goes through the file (and any symlink) in place, starting a new
// line first if the file does not end with one, so the pin can never be glued
// onto the previous entry.
func appendKnownHostLocked(path, address string, key ssh.PublicKey) error {
	data, err := fsx.ReadFile(path) // path is the controller-configured known_hosts file; host entries are separately validated
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read known_hosts: %w", err)
	}
	line := knownhosts.Line([]string{address}, key) + "\n"
	if len(data) > 0 && data[len(data)-1] != '\n' {
		line = "\n" + line
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) // #nosec G304 -- path is the controller-configured known_hosts file; host entries are separately validated
	if err != nil {
		return fmt.Errorf("open known_hosts for append: %w", err)
	}
	if _, err := f.WriteString(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("append known_hosts entry: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync known_hosts: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("append known_hosts entry: %w", err)
	}
	return nil
}

// replaceKnownHostLocked drops every entry for hostname, the "host:port"
// being dialled (see linesWithoutHost), and pins key in their place. The
// caller holds the known_hosts lock.
func replaceKnownHostLocked(path, hostname string, key ssh.PublicKey) error {
	data, err := fsx.ReadFile(path) // path is the controller-configured known_hosts file; host entries are separately validated
	if err != nil {
		return fmt.Errorf("read known_hosts for replacement: %w", err)
	}
	host, port := splitKnownHostsAddress(hostname)
	lines := append(linesWithoutHost(data, host, port), knownhosts.Line([]string{hostname}, key))
	if err := atomicWriteKnownHosts(path, joinKnownHostsLines(lines)); err != nil {
		return fmt.Errorf("rewrite known_hosts: %w", err)
	}
	return nil
}
