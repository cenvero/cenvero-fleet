// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// TestHostKeyMismatchErrorIsTyped: a changed host key is reported as a
// *HostKeyMismatchError wrapping the *knownhosts.KeyError, so callers need not
// match on message text (FND-0093). The message keeps its wording.
func TestHostKeyMismatchErrorIsTyped(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	host := "typed.example:2222"
	pinned, presented := testPublicKey(t), testPublicKey(t)
	writeKnownHosts(t, path, entryLine("[typed.example]:2222", pinned))

	cb, err := NewTOFUHostKeyCallback(path, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = cb(host, testRemoteAddr, presented)
	var mismatch *HostKeyMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("error %v (%T) is not a *HostKeyMismatchError", err, err)
	}
	if mismatch.Host != "[typed.example]:2222" || mismatch.Presented != ssh.FingerprintSHA256(presented) ||
		len(mismatch.Pinned) != 1 || mismatch.Pinned[0] != ssh.FingerprintSHA256(pinned) {
		t.Fatalf("mismatch fields = %+v", mismatch)
	}
	var keyErr *knownhosts.KeyError
	if !errors.As(err, &keyErr) || len(keyErr.Want) != 1 {
		t.Fatalf("error does not wrap the knownhosts.KeyError: %v", err)
	}
	if !strings.Contains(err.Error(), "possible MITM") {
		t.Fatalf("message lost its wording: %v", err)
	}

	// The interactive callback's refusal is typed as well.
	icb, err := NewInteractiveHostKeyCallback(path, func(string, string, string) bool { return false }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := icb(host, testRemoteAddr, presented); !errors.As(err, &mismatch) {
		t.Fatalf("interactive refusal %v is not a *HostKeyMismatchError", err)
	}
}

// TestUnparsableEntryIsTypedMismatch: an unparsable entry for the host is
// refused as a *HostKeyMismatchError naming the line (FND-0088), and an
// explicit re-pin replaces it.
func TestUnparsableEntryIsTypedMismatch(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	writeKnownHosts(t, path,
		entryLine("other.example", testPublicKey(t)),
		"[bad.example]:2222 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGarbage!!",
	)
	cb, err := NewTOFUHostKeyCallback(path, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	key := testPublicKey(t)
	err = cb("bad.example:2222", testRemoteAddr, key)
	var mismatch *HostKeyMismatchError
	if !errors.As(err, &mismatch) || mismatch.UnparsableLine != 2 {
		t.Fatalf("error = %v, want *HostKeyMismatchError for line 2", err)
	}
	var keyErr *knownhosts.KeyError
	if errors.As(err, &keyErr) {
		t.Fatal("unparsable-entry refusal must not look like an unknown-host KeyError")
	}

	var state HostKeyState
	repin, err := NewTOFUHostKeyCallback(path, true, &state)
	if err != nil {
		t.Fatal(err)
	}
	if err := repin("bad.example:2222", testRemoteAddr, key); err != nil || state.Outcome != "replaced" {
		t.Fatalf("re-pin over unparsable entry: err=%v outcome=%q", err, state.Outcome)
	}
	if got := lookupHostKey(t, path, "bad.example:2222", key); got != "known" {
		t.Fatalf("re-pinned key lookup = %s", got)
	}
}

// TestDeferredPinWritesOnlyOnCommit: DialContext's pinner leaves the file
// alone during key exchange and writes the pin on commit (FND-0081).
func TestDeferredPinWritesOnlyOnCommit(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	host := "deferred.example:2222"
	key := testPublicKey(t)
	var state HostKeyState
	p, err := newHostKeyPinner(path, false, "", &state)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.verifyDeferred(host, testRemoteAddr, key); err != nil {
		t.Fatal(err)
	}
	if got := lookupHostKey(t, path, host, key); got != "unknown" {
		t.Fatalf("pin written before commit: %s", got)
	}
	if err := p.commit(); err != nil {
		t.Fatal(err)
	}
	if got := lookupHostKey(t, path, host, key); got != "known" || state.Outcome != "pinned" {
		t.Fatalf("after commit lookup=%s outcome=%q", got, state.Outcome)
	}
}

// TestDeferredPinRejectsRekeyKeyChange: a rekey on a deferred connection must
// present the key the connection was accepted with (FND-0075).
func TestDeferredPinRejectsRekeyKeyChange(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	host := "rekey.example:2222"
	p, err := newHostKeyPinner(path, false, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	k1, k2 := testPublicKey(t), testPublicKey(t)
	if err := p.verifyDeferred(host, testRemoteAddr, k1); err != nil {
		t.Fatal(err)
	}
	if err := p.verifyDeferred(host, testRemoteAddr, k1); err != nil {
		t.Fatalf("rekey with the same key refused: %v", err)
	}
	var mismatch *HostKeyMismatchError
	if err := p.verifyDeferred(host, testRemoteAddr, k2); !errors.As(err, &mismatch) {
		t.Fatalf("rekey with a different key: err = %v, want *HostKeyMismatchError", err)
	}
}

// TestDeferredCommitRefusesConcurrentDifferentPin: if another dial pins a
// different key between verification and commit, the commit fails instead of
// overwriting or ignoring that pin (FND-0075).
func TestDeferredCommitRefusesConcurrentDifferentPin(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	host := "commit-race.example:2222"
	mine, theirs := testPublicKey(t), testPublicKey(t)
	p, err := newHostKeyPinner(path, false, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.verifyDeferred(host, testRemoteAddr, mine); err != nil {
		t.Fatal(err)
	}
	other, err := NewTOFUHostKeyCallback(path, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := other(host, testRemoteAddr, theirs); err != nil {
		t.Fatal(err)
	}
	var mismatch *HostKeyMismatchError
	if err := p.commit(); !errors.As(err, &mismatch) {
		t.Fatalf("commit after a concurrent different pin: err = %v, want *HostKeyMismatchError", err)
	}
	if got := lookupHostKey(t, path, host, theirs); got != "known" {
		t.Fatalf("concurrent pin was disturbed: %s", got)
	}
}

// TestExpectedFingerprintGatesRepin: with an expected fingerprint, a forced
// re-pin (or a first-use pin) only accepts the key with that fingerprint
// (FND-0082).
func TestExpectedFingerprintGatesRepin(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	host := "expect.example:2222"
	old, verified, interceptor := testPublicKey(t), testPublicKey(t), testPublicKey(t)
	writeKnownHosts(t, path, entryLine("[expect.example]:2222", old))
	before, _ := os.ReadFile(path)

	p, err := newHostKeyPinner(path, true, ssh.FingerprintSHA256(verified), nil)
	if err != nil {
		t.Fatal(err)
	}
	var mismatch *HostKeyMismatchError
	if err := p.pinNow(host, testRemoteAddr, interceptor); !errors.As(err, &mismatch) {
		t.Fatalf("re-pin of an unexpected key: err = %v, want *HostKeyMismatchError", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("known_hosts changed on a refused re-pin")
	}
	if err := p.pinNow(host, testRemoteAddr, verified); err != nil {
		t.Fatalf("re-pin of the verified key: %v", err)
	}
	if got := lookupHostKey(t, path, host, verified); got != "known" {
		t.Fatalf("verified key lookup = %s", got)
	}

	first, err := newHostKeyPinner(path, false, ssh.FingerprintSHA256(verified), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.pinNow("new.example:2222", testRemoteAddr, interceptor); !errors.As(err, &mismatch) {
		t.Fatalf("first-use pin of an unexpected key: err = %v", err)
	}
}

// TestKnownHostsLockHelperProcess holds the known_hosts lock until stdin
// closes. It is run only by TestKnownHostsLockExcludesOtherProcesses.
func TestKnownHostsLockHelperProcess(t *testing.T) {
	path := os.Getenv("FLEET_KNOWN_HOSTS_LOCK_HELPER")
	if path == "" {
		return
	}
	if err := withKnownHostsLock(path, func() error {
		if _, err := os.Stdout.WriteString("KNOWN_HOSTS_LOCKED\n"); err != nil {
			return err
		}
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		return nil
	}); err != nil {
		t.Fatalf("hold known_hosts lock: %v", err)
	}
}

// TestKnownHostsLockExcludesOtherProcesses: while another process holds the
// known_hosts lock, removal (and so any rewrite) waits for it (FND-0089).
func TestKnownHostsLockExcludesOtherProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	writeKnownHosts(t, path, entryLine("[x.example]:2222", testPublicKey(t)))

	cmd := exec.Command(os.Args[0], "-test.run=^TestKnownHostsLockHelperProcess$") // #nosec G204 -- re-runs this test binary
	cmd.Env = append(os.Environ(), "FLEET_KNOWN_HOSTS_LOCK_HELPER="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	locked := make(chan bool, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			if sc.Text() == "KNOWN_HOSTS_LOCKED" {
				locked <- true
				return
			}
		}
		locked <- false
	}()
	select {
	case ok := <-locked:
		if !ok {
			t.Fatal("lock helper exited without taking the lock")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("lock helper did not take the lock")
	}

	done := make(chan error, 1)
	go func() { done <- RemoveKnownHost(path, "x.example:2222") }()
	select {
	case err := <-done:
		t.Fatalf("RemoveKnownHost ran while another process held the lock (err %v)", err)
	case <-time.After(200 * time.Millisecond):
	}
	_ = stdin.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(knownHostsLockTimeout):
		t.Fatal("RemoveKnownHost did not proceed after the lock was released")
	}
}
