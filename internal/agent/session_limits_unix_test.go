// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package agent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/transport"
	"golang.org/x/crypto/ssh"
)

// waitUntil waits until ok returns true.
func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(shellTestWait); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func storedSession(id string) *persistentSession {
	globalStore.mu.Lock()
	defer globalStore.mu.Unlock()
	return globalStore.sessions[id]
}

// FND-0209: with a grace of 0 the shell ends as soon as its client is gone.
func TestPersistentShellWithGraceOffEndsOnDisconnect(t *testing.T) {
	ch := newShellTestChannel(t)
	id := newTestSessionID(t)
	go runPersistentShell(ch, newRequests(t), "/bin/sh", buildEnv("xterm", "/bin/sh", t.TempDir(), nil), 80, 24, id, sessionGraceOff)
	pid := shellPID(t, ch)
	_ = ch.inW.Close() // the client is gone
	waitProcessGone(t, pid)
}

// FND-0214: ending a session closes its terminal at once, although a process
// that ignores SIGHUP still holds it, and the goroutine reading it ends.
func TestKilledSessionHangsUpAHeldTerminal(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the terminal's master side is only in non-blocking mode on Linux")
	}
	ch := newShellTestChannel(t)
	id := newTestSessionID(t)
	_, _ = startTestShell(t, ch, newRequests(t), id)
	pid := shellPID(t, ch)
	ch.typeLine(t, "trap '' HUP; sleep 300 & echo job-pid-$!")
	job, err := strconv.Atoi(ch.waitOutput(t, regexp.MustCompile(`job-pid-(\d+)`))[1])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(job, syscall.SIGKILL) })
	session := storedSession(id)
	waitUntil(t, "the session to wait for output", func() bool { return session.reads.Load()%2 == 1 })

	if !globalStore.kill(id) {
		t.Fatal("no session to kill")
	}
	waitUntil(t, "the read of the terminal to end", func() bool { return session.reads.Load()%2 == 0 })
	if err := syscall.Kill(job, 0); err != nil {
		t.Fatalf("the job is gone (%v), so nothing held the terminal", err)
	}
	waitProcessGone(t, pid)
}

// FND-0216: a shell that exits by itself leaves no open terminal behind.
func TestFinishedSessionClosesItsTerminal(t *testing.T) {
	ch := newShellTestChannel(t)
	id := newTestSessionID(t)
	_, returned := startTestShell(t, ch, newRequests(t), id)
	shellPID(t, ch)
	session := storedSession(id)
	ch.typeLine(t, "exit")
	<-returned
	session.ptmMu.Lock()
	closed := session.ptmClosed
	session.ptmMu.Unlock()
	if !closed || storedSession(id) != nil {
		t.Fatalf("terminal closed: %v, session still stored: %v", closed, storedSession(id) != nil)
	}
}

// FND-0215: ending a session never touches a newer one under the same id, and
// a session that has been killed takes no new client.
func TestKillSessionSparesANewerSessionWithTheSameID(t *testing.T) {
	older, newer := &persistentSession{replay: &replayBuffer{}}, &persistentSession{replay: &replayBuffer{}}
	store := &sessionStore{sessions: map[string]*persistentSession{"id": newer}}
	if store.killSession("id", older) {
		t.Fatal("killing the older session reported success")
	}
	if store.sessions["id"] != newer || newer.killed || newer.ended {
		t.Fatal("the newer session was ended")
	}
	if a := older.attach(newShellTestChannel(t), 80, 24, store, "id"); a != nil {
		t.Fatal("a client attached to a killed session")
	}
}

// FND-0217: one key, and all keys together, can hold only so many sessions.
func TestSessionStoreLimits(t *testing.T) {
	started := 0
	stop := errors.New("not started by this test")
	try := func(store *sessionStore, id string) error {
		_, _, err := store.getOrCreate(id, func() (*persistentSession, error) { started++; return nil, stop })
		return err
	}
	store := &sessionStore{sessions: make(map[string]*persistentSession)}
	for i := range maxSessionsPerKey {
		store.sessions[fmt.Sprintf("key-a\x00%d", i)] = &persistentSession{}
	}
	if err := try(store, "key-a\x00new"); err == nil || errors.Is(err, stop) || started != 0 {
		t.Fatalf("a session over the key's limit: err = %v, started %d", err, started)
	}
	if err := try(store, "key-b\x00new"); !errors.Is(err, stop) {
		t.Fatalf("another key: err = %v, want its session started", err)
	}
	delete(store.sessions, "key-a\x000")
	for range 3 { // a failed start must give its place back
		if err := try(store, "key-a\x00new"); !errors.Is(err, stop) {
			t.Fatalf("after one ended: err = %v, want a session started", err)
		}
	}
	for i := len(store.sessions); i < maxSessions; i++ {
		store.sessions[fmt.Sprintf("key-%d\x00x", i)] = &persistentSession{}
	}
	if err := try(store, "key-c\x00new"); err == nil || errors.Is(err, stop) {
		t.Fatalf("a session over the total limit: err = %v", err)
	}
}

// FND-0218: a client that reconnects gets the output it missed, not the output
// it had confirmed before.
func TestReconnectReplaysOnlyUnconfirmedOutput(t *testing.T) {
	ptm, terminal, err := os.Pipe() // stands in for the pty
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.Close()
	s := &persistentSession{ptm: ptm, replay: &replayBuffer{}, done: make(chan struct{}), deliveryCheck: time.Millisecond}
	const id = "resume-id"
	store := &sessionStore{sessions: map[string]*persistentSession{id: s}}
	go s.outputLoop(store, id)
	defer func() {
		_ = terminal.Close()
		<-s.done
	}()

	first := newShellTestChannel(t)
	attachment := s.attach(first, 80, 24, store, id)
	_, _ = terminal.WriteString("seen;")
	first.waitOutput(t, regexp.MustCompile("seen;"))
	waitUntil(t, "the delivery to be confirmed", func() bool { return len(s.replay.snapshot()) == 0 })
	_ = first.inW.Close()
	<-attachment.gone

	_, _ = terminal.WriteString("missed;")
	waitUntil(t, "the missed output to be kept", func() bool { return len(s.replay.snapshot()) > 0 })
	second := newShellTestChannel(t)
	defer s.attach(second, 80, 24, store, id).end()
	_, _ = terminal.WriteString("live;")
	if got := second.waitOutput(t, regexp.MustCompile("^.*live;"))[0]; got != "missed;live;" {
		t.Fatalf("after the reconnect the client got %q, want what it missed and the live output", got)
	}
}

func TestReplayBufferDelivered(t *testing.T) {
	r := &replayBuffer{}
	mid := r.write([]byte("abc"))
	end := r.write([]byte("def"))
	r.delivered(mid)
	if got := string(r.snapshot()); got != "def" {
		t.Fatalf("kept %q, want def", got)
	}
	r.delivered(mid) // again: nothing older is left
	r.delivered(0)
	if got := string(r.snapshot()); got != "def" {
		t.Fatalf("kept %q, want def", got)
	}
	r.delivered(end)
	if got := r.snapshot(); len(got) != 0 {
		t.Fatalf("kept %q, want nothing", got)
	}
	r.write(make([]byte, replayBufCap+10))
	r.delivered(end) // older than what the cap has left
	if got := len(r.snapshot()); got != replayBufCap {
		t.Fatalf("kept %d bytes, want %d", got, replayBufCap)
	}
}

// Shells opened with a key end when the key is removed: nobody can come back to
// them. Shells of a key that is still listed stay.
func TestRemovingAKeyEndsItsShells(t *testing.T) {
	removedSigner, removedLine := testUserKey(t)
	keptSigner, keptLine := testUserKey(t)
	path := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(path, []byte(keptLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	shell := func(signer ssh.Signer) int {
		ch := newShellTestChannel(t)
		id := ssh.FingerprintSHA256(signer.PublicKey()) + "\x00" + newTestSessionID(t)
		t.Cleanup(func() { globalStore.kill(id) })
		_, _ = startTestShell(t, ch, newRequests(t), id)
		return shellPID(t, ch)
	}
	removed, kept := shell(removedSigner), shell(keptSigner)
	endRemovedKeySessions(path, []string{removedLine, keptLine})
	waitProcessGone(t, removed)
	if err := syscall.Kill(kept, 0); err != nil {
		t.Fatalf("the shell of a key that is still listed ended: %v", err)
	}
}

// FND-0213: variables that change how the shell or the loader starts are
// refused, also when hidden in the name, and the rest are bounded.
func TestSessionEnvRefusesDangerousAndUnboundedVariables(t *testing.T) {
	var env sessionEnv
	for _, name := range []string{
		"", "PATH", "PATH=/evil:/usr/bin:", "BASH_ENV=/tmp/x", "BASH_FUNC_ls%%", "BASH_FUNC_ls", "PS0", "SHELLOPTS",
		"BASHOPTS", "GCONV_PATH", "GLIBC_TUNABLES", "IFS", "ld_preload", "A B", "A\x00B",
	} {
		if env.add(name, "x") {
			t.Errorf("accepted %q", name)
		}
	}
	if env.add("OK", "a\x00b") {
		t.Error("accepted a value with a NUL byte")
	}
	if len(env.vars) != 0 {
		t.Fatalf("refused variables were kept: %q", env.vars)
	}
	if !env.add("LC_TIME", "C") || !env.add(transport.ShellGraceEnvVar, "60") {
		t.Fatal("refused a harmless variable")
	}
	if env.add("BIG", strings.Repeat("x", maxSessionEnvBytes)) {
		t.Fatal("accepted more than the size limit")
	}
	for i := range 2 * maxSessionEnvVars {
		env.add(fmt.Sprintf("V%d", i), "x")
	}
	if len(env.vars) != maxSessionEnvVars {
		t.Fatalf("kept %d variables, want at most %d", len(env.vars), maxSessionEnvVars)
	}
}

// execCommand runs command as an exec request would, over ch.
func execCommand(ch *shellTestChannel, requests chan *ssh.Request, command string, withPTY bool) <-chan struct{} {
	returned := make(chan struct{})
	cmd := exec.Command("/bin/sh", "-c", command)
	go func() {
		defer close(returned)
		if withPTY {
			runWithPTY(ch, requests, cmd, 80, 24)
		} else {
			runDirect(ch, requests, cmd)
		}
	}()
	return returned
}

// FND-0211: output still in the terminal when the command exits is sent before
// its exit status, although the client is slow to take it.
func TestExecWithPTYSendsTheLastOutput(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "written")
	ch := newShellTestChannel(t)
	ch.gate = make(chan struct{})
	returned := execCommand(ch, newRequests(t), "printf first; sleep 0.3; printf last; echo x > "+shellQuote(marker), true)
	if waitForFile(marker) == "" {
		t.Fatal("the command did not run")
	}
	time.Sleep(200 * time.Millisecond) // the chance for a wrong early close
	close(ch.gate)
	ch.waitStatus(t, "exec with a pty")
	<-returned
	ch.waitOutput(t, regexp.MustCompile("^firstlast$"))
}

// FND-0212: the exit status does not wait for the client's input to end, and a
// command whose client goes away is ended even when it ignores SIGHUP.
func TestExecReportsStatusWithStdinOpenAndEndsOnDisconnect(t *testing.T) {
	for _, withPTY := range []bool{false, true} {
		t.Run(fmt.Sprintf("pty=%v", withPTY), func(t *testing.T) {
			t.Parallel()
			ch := newShellTestChannel(t)
			returned := execCommand(ch, newRequests(t), "exit 3", withPTY)
			if st := ch.waitStatus(t, "exec with stdin open"); st != 3 {
				t.Fatalf("exit-status = %d, want 3", st)
			}
			<-returned

			pidFile := filepath.Join(t.TempDir(), "pid")
			ch = newShellTestChannel(t)
			requests := make(chan *ssh.Request)
			returned = execCommand(ch, requests, "trap '' HUP; echo $$ > "+shellQuote(pidFile)+"; while :; do sleep 1; done", withPTY)
			pid, err := strconv.Atoi(waitForFile(pidFile))
			if err != nil {
				t.Fatal(err)
			}
			_ = ch.inR.CloseWithError(io.EOF)
			close(requests) // the channel is gone
			waitProcessGone(t, pid)
			select {
			case <-returned:
			case <-time.After(shellTestWait):
				t.Fatal("the handler did not return")
			}
		})
	}
}

// Input still reaches a command without a terminal, and its end does too.
func TestExecWithoutPTYPassesStdin(t *testing.T) {
	ch := newShellTestChannel(t)
	returned := execCommand(ch, newRequests(t), "cat; echo end", false)
	ch.typeLine(t, "hello")
	_ = ch.inW.Close()
	<-returned
	ch.waitOutput(t, regexp.MustCompile("^hello\nend\n$"))
}
