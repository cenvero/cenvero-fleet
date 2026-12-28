// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// testPublicKey generates a fresh ed25519 SSH public key for host-key tests.
func testPublicKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("ssh.NewPublicKey: %v", err)
	}
	return sshPub
}

var testRemoteAddr = &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2222}

// keyToken returns the base64 key body that knownhosts.Line writes into the
// file (e.g. "AAAAC3NzaC1l..."). The file stores the marshaled public key, not
// its SHA256 fingerprint, so tests must match on this token.
func keyToken(t *testing.T, key ssh.PublicKey) string {
	t.Helper()
	fields := strings.Fields(string(ssh.MarshalAuthorizedKey(key)))
	if len(fields) < 2 {
		t.Fatalf("unexpected marshaled key %q", fields)
	}
	return fields[1]
}

// TestTOFUFirstUsePins verifies that the first connection to an unknown host
// pins its key (TOFU) and records the "pinned" outcome.
func TestTOFUFirstUsePins(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	key := testPublicKey(t)

	var state HostKeyState
	cb, err := NewTOFUHostKeyCallback(path, false, &state)
	if err != nil {
		t.Fatalf("NewTOFUHostKeyCallback: %v", err)
	}
	if err := cb("host.example:2222", testRemoteAddr, key); err != nil {
		t.Fatalf("first-use callback should pin, got error: %v", err)
	}
	if state.Outcome != "pinned" {
		t.Fatalf("outcome = %q, want pinned", state.Outcome)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "host.example") {
		t.Fatalf("known_hosts should contain the pinned host, got %q", string(data))
	}
}

// TestTOFUMismatchRejected is the core security check: once a host is pinned, a
// DIFFERENT presented key must be rejected (possible MITM) and must NOT silently
// overwrite the stored pin when forceReplace is false.
func TestTOFUMismatchRejected(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	host := "host.example:2222"
	pinned := testPublicKey(t)
	attacker := testPublicKey(t)

	// First use pins the legitimate key.
	cb, err := NewTOFUHostKeyCallback(path, false, nil)
	if err != nil {
		t.Fatalf("NewTOFUHostKeyCallback: %v", err)
	}
	if err := cb(host, testRemoteAddr, pinned); err != nil {
		t.Fatalf("pinning legitimate key: %v", err)
	}
	before, _ := os.ReadFile(path)

	// A fresh callback (re-reads the file) now sees a different key: reject.
	var state HostKeyState
	cb2, err := NewTOFUHostKeyCallback(path, false, &state)
	if err != nil {
		t.Fatalf("NewTOFUHostKeyCallback: %v", err)
	}
	err = cb2(host, testRemoteAddr, attacker)
	if err == nil {
		t.Fatal("mismatched host key must be rejected, got nil error")
	}
	msg := err.Error()
	for _, want := range []string{"host key changed", "possible MITM", "Remove the pin"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q should mention %q", msg, want)
		}
	}
	if state.Outcome != "rejected" {
		t.Fatalf("outcome = %q, want rejected", state.Outcome)
	}

	// The pin on disk must be unchanged — no silent replace.
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatalf("known_hosts was modified on mismatch:\nbefore=%q\nafter=%q", before, after)
	}
	if strings.Contains(string(after), keyToken(t, attacker)) {
		t.Fatal("attacker key must not be written to known_hosts")
	}
}

// TestTOFUForceReplace verifies that the explicit, operator-authorized re-pin
// path (forceReplace=true) does replace a changed key — this is the only way a
// mismatch is accepted.
func TestTOFUForceReplace(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	host := "host.example:2222"
	oldKey := testPublicKey(t)
	newKey := testPublicKey(t)

	cb, err := NewTOFUHostKeyCallback(path, false, nil)
	if err != nil {
		t.Fatalf("NewTOFUHostKeyCallback: %v", err)
	}
	if err := cb(host, testRemoteAddr, oldKey); err != nil {
		t.Fatalf("pinning old key: %v", err)
	}

	var state HostKeyState
	cb2, err := NewTOFUHostKeyCallback(path, true, &state)
	if err != nil {
		t.Fatalf("NewTOFUHostKeyCallback: %v", err)
	}
	if err := cb2(host, testRemoteAddr, newKey); err != nil {
		t.Fatalf("forceReplace should accept the new key, got: %v", err)
	}
	if state.Outcome != "replaced" {
		t.Fatalf("outcome = %q, want replaced", state.Outcome)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), keyToken(t, newKey)) {
		t.Fatal("new key should be present after force-replace")
	}
	if strings.Contains(string(data), keyToken(t, oldKey)) {
		t.Fatal("old key should be gone after force-replace")
	}
}

// TestConcurrentPinNoDoublePin has many goroutines pin the same new host with
// the SAME key concurrently: exactly one entry must be written, never
// duplicates, and the file stays parseable. It does not cover racing different
// keys; TestConcurrentPinDistinctKeysOneWins does.
func TestConcurrentPinNoDoublePin(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	host := "race.example:2222"
	key := testPublicKey(t)
	wantToken := keyToken(t, key)

	const goroutines = 32
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	start := make(chan struct{})
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each goroutine builds its own callback (fresh in-memory view of the
			// file), mirroring how independent dials race in production.
			cb, err := NewTOFUHostKeyCallback(path, false, nil)
			if err != nil {
				errs <- err
				return
			}
			<-start
			if err := cb(host, testRemoteAddr, key); err != nil {
				errs <- err
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent pin returned error: %v", err)
	}

	data, _ := os.ReadFile(path)
	count := strings.Count(string(data), wantToken)
	if count != 1 {
		t.Fatalf("host key written %d times, want exactly 1\nfile:\n%s", count, data)
	}
}

// TestConcurrentDistinctHostsPin pins many DIFFERENT hosts concurrently to make
// sure the shared lock serializes appends without dropping any entry.
func TestConcurrentDistinctHostsPin(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")

	const hosts = 24
	keys := make([]ssh.PublicKey, hosts)
	for i := range keys {
		keys[i] = testPublicKey(t)
	}

	var wg sync.WaitGroup
	errs := make(chan error, hosts)
	start := make(chan struct{})
	for i := 0; i < hosts; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			cb, err := NewTOFUHostKeyCallback(path, false, nil)
			if err != nil {
				errs <- err
				return
			}
			<-start
			host := fmt.Sprintf("h%d.example:2222", idx)
			if err := cb(host, testRemoteAddr, keys[idx]); err != nil {
				errs <- err
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent distinct-host pin error: %v", err)
	}

	data, _ := os.ReadFile(path)
	for i := 0; i < hosts; i++ {
		token := keyToken(t, keys[i])
		if c := strings.Count(string(data), token); c != 1 {
			t.Fatalf("host h%d pinned %d times, want 1", i, c)
		}
	}
}

// entryLine is a known_hosts line naming hosts (written as-is) for key.
func entryLine(hosts string, key ssh.PublicKey) string {
	return hosts + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

// lookupHostKey asks the knownhosts library (not the code under test) what the
// file says about host and key: "known", "unknown" or "mismatch".
func lookupHostKey(t *testing.T, path, host string, key ssh.PublicKey) string {
	t.Helper()
	cb, err := knownhosts.New(path)
	if err != nil {
		t.Fatalf("knownhosts.New(%s): %v", path, err)
	}
	err = cb(host, testRemoteAddr, key)
	if err == nil {
		return "known"
	}
	var keyErr *knownhosts.KeyError
	if !errors.As(err, &keyErr) {
		t.Fatalf("lookup %s: %v", host, err)
	}
	if len(keyErr.Want) == 0 {
		return "unknown"
	}
	return "mismatch"
}

func writeKnownHosts(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestTOFUStaleCallbackRejectsDifferentKey: a callback built before another
// dial pinned the host (a stale view of the file) must compare against the
// pin on disk, not accept any key because "an entry exists" (FND-0075). The
// same holds for a rekey on the connection that made the pin.
func TestTOFUStaleCallbackRejectsDifferentKey(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	host := "stale.example:2222"
	k1, k2 := testPublicKey(t), testPublicKey(t)

	cbA, err := NewTOFUHostKeyCallback(path, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	var stateB HostKeyState
	cbB, err := NewTOFUHostKeyCallback(path, false, &stateB)
	if err != nil {
		t.Fatal(err)
	}
	if err := cbA(host, testRemoteAddr, k1); err != nil {
		t.Fatalf("first-use pin: %v", err)
	}
	err = cbB(host, testRemoteAddr, k2)
	if err == nil || !strings.Contains(err.Error(), "possible MITM") {
		t.Fatalf("stale callback accepted a different key: err=%v outcome=%q", err, stateB.Outcome)
	}
	if err := cbA(host, testRemoteAddr, k2); err == nil {
		t.Fatal("rekey presenting a different key was accepted")
	}
	if got := lookupHostKey(t, path, host, k1); got != "known" {
		t.Fatalf("pinned key lookup = %s, want known", got)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), keyToken(t, k2)) {
		t.Fatal("rejected key was written to known_hosts")
	}
}

// TestConcurrentPinDistinctKeysOneWins races first-use pins of one host with
// DIFFERENT keys, each from a callback built before any pin exists. Exactly
// one may be accepted, and it must be the key on disk (FND-0075, FND-0661).
func TestConcurrentPinDistinctKeysOneWins(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	host := "race-distinct.example:2222"
	const racers = 16
	keys := make([]ssh.PublicKey, racers)
	cbs := make([]ssh.HostKeyCallback, racers)
	for i := range keys {
		keys[i] = testPublicKey(t)
		cb, err := NewTOFUHostKeyCallback(path, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		cbs[i] = cb
	}
	results := make([]error, racers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range cbs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i] = cbs[i](host, testRemoteAddr, keys[i])
		}(i)
	}
	close(start)
	wg.Wait()

	winner := -1
	for i, err := range results {
		if err == nil {
			if winner >= 0 {
				t.Fatalf("keys %d and %d were both accepted for %s", winner, i, host)
			}
			winner = i
		}
	}
	if winner < 0 {
		t.Fatalf("no racer was accepted: %v", results)
	}
	if got := lookupHostKey(t, path, host, keys[winner]); got != "known" {
		t.Fatalf("accepted key lookup = %s, want known", got)
	}
}

// TestTOFUUnparsableEntryFailsClosed: a line naming the host that the
// knownhosts parser skips must not make the host look pinned (accepting any
// key) or unpinned (pinning any key); the dial is refused (FND-0088).
func TestTOFUUnparsableEntryFailsClosed(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	writeKnownHosts(t, path,
		entryLine("other.example", testPublicKey(t)),
		"[bad.example]:2222 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGarbage!!",
	)
	before, _ := os.ReadFile(path)

	var state HostKeyState
	cb, err := NewTOFUHostKeyCallback(path, false, &state)
	if err != nil {
		t.Fatal(err)
	}
	if err := cb("bad.example:2222", testRemoteAddr, testPublicKey(t)); err == nil {
		t.Fatalf("host with an unparsable entry accepted a key (outcome %q)", state.Outcome)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatalf("known_hosts changed on refusal:\nbefore=%q\nafter=%q", before, after)
	}
}

// TestTOFUPinAfterFileWithoutTrailingNewline: a first-use pin appended to a
// file whose last line has no newline must start a new line instead of
// corrupting that entry (FND-0088).
func TestTOFUPinAfterFileWithoutTrailingNewline(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	k1, k2 := testPublicKey(t), testPublicKey(t)
	if err := os.WriteFile(path, []byte(entryLine("[a.example]:2222", k1)), 0o600); err != nil {
		t.Fatal(err)
	}
	cb, err := NewTOFUHostKeyCallback(path, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := cb("b.example:2222", testRemoteAddr, k2); err != nil {
		t.Fatalf("pin b: %v", err)
	}
	if got := lookupHostKey(t, path, "a.example:2222", k1); got != "known" {
		t.Fatalf("existing pin lookup = %s, want known", got)
	}
	if got := lookupHostKey(t, path, "b.example:2222", k2); got != "known" {
		t.Fatalf("new pin lookup = %s, want known", got)
	}
}

// TestRemoveKnownHostDropsEveryForm: removing a host must leave no line that
// still vouches for a key for it, whatever form names it (FND-0090), and must
// keep other hosts pinned.
func TestRemoveKnownHostDropsEveryForm(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	kHashed, kShared, kWild, kPort22 := testPublicKey(t), testPublicKey(t), testPublicKey(t), testPublicKey(t)
	writeKnownHosts(t, path,
		"# managed by hand",
		entryLine(knownhosts.HashHostname("[t.example]:2222"), kHashed),
		entryLine("[o.example]:2222,[t.example]:2222", kShared),
		entryLine("[*.example]:2222", kWild),
		"[t.example]:2222 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGarbage!!",
		entryLine("[p.example]:22", kPort22),
	)
	if err := RemoveKnownHost(path, "t.example:2222"); err != nil {
		t.Fatalf("RemoveKnownHost: %v", err)
	}
	if err := RemoveKnownHost(path, "p.example:22"); err != nil {
		t.Fatalf("RemoveKnownHost: %v", err)
	}
	for name, key := range map[string]ssh.PublicKey{"hashed": kHashed, "comma list": kShared, "wildcard": kWild} {
		if got := lookupHostKey(t, path, "t.example:2222", key); got != "unknown" {
			t.Errorf("after remove, %s entry still answers for t.example: %s", name, got)
		}
	}
	if got := lookupHostKey(t, path, "p.example:22", kPort22); got != "unknown" {
		t.Errorf("after remove, [p.example]:22 entry still answers for p.example: %s", got)
	}
	if got := lookupHostKey(t, path, "o.example:2222", kShared); got != "known" {
		t.Errorf("comma-list sibling o.example lost its pin: %s", got)
	}
	if got := lookupHostKey(t, path, "s.example:2222", kWild); got != "known" {
		t.Errorf("wildcard sibling s.example lost its pin: %s", got)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "Garbage") {
		t.Errorf("unparsable entry for the host was kept:\n%s", data)
	}
	if !strings.Contains(string(data), "# managed by hand") {
		t.Errorf("comment was dropped:\n%s", data)
	}
}

// TestTOFUForceReplaceDropsHashedEntry: after an operator re-pin, an old key
// held in a hashed entry must no longer authenticate the host (FND-0090).
func TestTOFUForceReplaceDropsHashedEntry(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	host := "t.example:2222"
	oldKey, newKey := testPublicKey(t), testPublicKey(t)
	writeKnownHosts(t, path, entryLine(knownhosts.HashHostname("[t.example]:2222"), oldKey))

	cb, err := NewTOFUHostKeyCallback(path, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := cb(host, testRemoteAddr, newKey); err != nil {
		t.Fatalf("force re-pin: %v", err)
	}
	if got := lookupHostKey(t, path, host, newKey); got != "known" {
		t.Fatalf("new key lookup = %s, want known", got)
	}
	if got := lookupHostKey(t, path, host, oldKey); got == "known" {
		t.Fatal("old hashed key still authenticates the host after re-pin")
	}
}

// TestRemoveKnownHostIPv6 removes a pin given the "%s:%d" address the
// controller builds for an IPv6 server (FND-0091).
func TestRemoveKnownHostIPv6(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	cb, err := NewTOFUHostKeyCallback(path, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ ip, port string }{{"2001:db8::1", "2222"}, {"2001:db8::2", "22"}}
	keys := make([]ssh.PublicKey, len(cases))
	for i, c := range cases {
		keys[i] = testPublicKey(t)
		if err := cb(net.JoinHostPort(c.ip, c.port), testRemoteAddr, keys[i]); err != nil {
			t.Fatalf("pin %s: %v", c.ip, err)
		}
	}
	for i, c := range cases {
		if err := RemoveKnownHost(path, fmt.Sprintf("%s:%s", c.ip, c.port)); err != nil {
			t.Fatalf("RemoveKnownHost(%s): %v", c.ip, err)
		}
		if got := lookupHostKey(t, path, net.JoinHostPort(c.ip, c.port), keys[i]); got != "unknown" {
			t.Errorf("pin for %s port %s survived removal: %s", c.ip, c.port, got)
		}
	}
}

// TestKnownHostsRewriteKeepsSymlink: removal and re-pin rewrite the file a
// symlinked known_hosts points to, and keep the link (FND-0092).
func TestKnownHostsRewriteKeepsSymlink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "shared", "known_hosts")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "keys", "known_hosts")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	isLink := func(step string) {
		t.Helper()
		info, err := os.Lstat(link)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("after %s, %s is no longer a symlink (err %v)", step, link, err)
		}
	}
	host := "l.example:2222"
	k1, k2 := testPublicKey(t), testPublicKey(t)
	pin, err := NewTOFUHostKeyCallback(link, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pin(host, testRemoteAddr, k1); err != nil {
		t.Fatal(err)
	}
	repin, err := NewTOFUHostKeyCallback(link, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := repin(host, testRemoteAddr, k2); err != nil {
		t.Fatal(err)
	}
	isLink("re-pin")
	if got := lookupHostKey(t, target, host, k2); got != "known" {
		t.Fatalf("re-pin did not reach the link target: %s", got)
	}
	if err := RemoveKnownHost(link, host); err != nil {
		t.Fatal(err)
	}
	isLink("remove")
	if got := lookupHostKey(t, target, host, k2); got != "unknown" {
		t.Fatalf("remove did not reach the link target: %s", got)
	}
}

// TestRemoveKnownHostTakesPinLock: removal must serialize with pinning instead
// of rewriting the file while a pin is in progress (FND-0089). This test holds
// the in-process lock; TestKnownHostsLockExcludesOtherProcesses covers the
// cross-process one.
func TestRemoveKnownHostTakesPinLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	writeKnownHosts(t, path, entryLine("[r.example]:2222", testPublicKey(t)))
	pinMu.Lock()
	done := make(chan error, 1)
	go func() { done <- RemoveKnownHost(path, "r.example:2222") }()
	select {
	case err := <-done:
		pinMu.Unlock()
		t.Fatalf("RemoveKnownHost rewrote known_hosts without the pin lock (err %v)", err)
	case <-time.After(150 * time.Millisecond):
	}
	pinMu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCopyKnownHost(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	mine, stale, other := testPublicKey(t), testPublicKey(t), testPublicKey(t)
	writeKnownHosts(t, path, entryLine("[a.example]:2222", mine), entryLine("[b.example]:2222", stale), entryLine("[c.example]:2222", other))
	if err := CopyKnownHost(path, "a.example:2222", "b.example:2222"); err != nil {
		t.Fatal(err)
	}
	// Nothing is known of this one, so what is pinned stays.
	if err := CopyKnownHost(path, "nobody.example:2222", "c.example:2222"); err != nil {
		t.Fatal(err)
	}
	if err := CopyKnownHost(path, "a.example:2222", "[2001:db8::1]:22"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		host string
		key  ssh.PublicKey
		want string
	}{{"a.example:2222", mine, "known"}, {"b.example:2222", mine, "known"}, {"b.example:2222", stale, "mismatch"}, {"c.example:2222", other, "known"}, {"[2001:db8::1]:22", mine, "known"}} {
		if got := lookupHostKey(t, path, c.host, c.key); got != c.want {
			t.Errorf("%s: %s, want %s", c.host, got, c.want)
		}
	}
	// What cannot be read is not taken for "not pinned".
	writeKnownHosts(t, path, "[a.example]:2222 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGarbage!!")
	if err := CopyKnownHost(path, "a.example:2222", "b.example:2222"); err == nil {
		t.Error("a broken line was copied")
	}
}
