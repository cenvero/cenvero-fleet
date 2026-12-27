// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package agent

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/transport"
	"golang.org/x/crypto/ssh"
)

// shellTestWait bounds every wait in these tests; reaching it is a failure.
const shellTestWait = 20 * time.Second

// shellTestChannel is the client end of a persistent shell: the test types
// into it and reads the shell's output and exit status from it.
type shellTestChannel struct {
	inR *io.PipeReader
	inW *io.PipeWriter

	mu      sync.Mutex
	out     bytes.Buffer
	changed chan struct{}
	status  chan uint32
	// gate, when set, holds every write until it is closed: a client that
	// is slow to read.
	gate chan struct{}
}

func newShellTestChannel(t *testing.T) *shellTestChannel {
	r, w := io.Pipe()
	c := &shellTestChannel{inR: r, inW: w, changed: make(chan struct{}, 1), status: make(chan uint32, 1)}
	t.Cleanup(func() { _ = w.Close() })
	return c
}

func (c *shellTestChannel) Read(p []byte) (int, error) { return c.inR.Read(p) }
func (c *shellTestChannel) Write(p []byte) (int, error) {
	if c.gate != nil {
		<-c.gate
	}
	c.mu.Lock()
	c.out.Write(p)
	c.mu.Unlock()
	select {
	case c.changed <- struct{}{}:
	default:
	}
	return len(p), nil
}
func (c *shellTestChannel) Close() error      { return c.inR.Close() }
func (c *shellTestChannel) CloseWrite() error { return nil }
func (c *shellTestChannel) SendRequest(name string, _ bool, payload []byte) (bool, error) {
	if name == "exit-status" {
		var p exitStatusPayload
		if err := ssh.Unmarshal(payload, &p); err == nil {
			select {
			case c.status <- p.Status:
			default:
			}
		}
	}
	return true, nil
}
func (c *shellTestChannel) Stderr() io.ReadWriter { return &bytes.Buffer{} }

func (c *shellTestChannel) typeLine(t *testing.T, line string) {
	t.Helper()
	written := make(chan error, 1)
	go func() {
		_, err := c.inW.Write([]byte(line + "\n"))
		written <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatalf("type %q: %v", line, err)
		}
	case <-time.After(shellTestWait):
		t.Fatalf("type %q: nothing reads the channel", line)
	}
}

// waitOutput waits until the shell's output matches re and returns the match.
func (c *shellTestChannel) waitOutput(t *testing.T, re *regexp.Regexp) []string {
	t.Helper()
	deadline := time.After(shellTestWait)
	for {
		c.mu.Lock()
		m := re.FindStringSubmatch(c.out.String())
		all := c.out.String()
		c.mu.Unlock()
		if m != nil {
			return m
		}
		select {
		case <-c.changed:
		case <-deadline:
			t.Fatalf("no output matching %q; got %q", re, all)
		}
	}
}

func (c *shellTestChannel) waitStatus(t *testing.T, what string) uint32 {
	t.Helper()
	select {
	case st := <-c.status:
		return st
	case <-time.After(shellTestWait):
		c.mu.Lock()
		all := c.out.String()
		c.mu.Unlock()
		t.Fatalf("%s: no exit-status; output %q", what, all)
		return 0
	}
}

// startTestShell runs a persistent shell for channel, as serveShell does for
// a "shell" request: /bin/sh with a temporary HOME, never the developer's own
// login shell or home. It returns the session ID, the HOME and a channel
// closed when runPersistentShell returns.
func startTestShell(t *testing.T, channel ssh.Channel, requests chan *ssh.Request, id string) (string, <-chan struct{}) {
	t.Helper()
	home := t.TempDir()
	env := buildEnv("xterm-256color", "/bin/sh", home, nil)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runPersistentShell(channel, requests, "/bin/sh", env, 80, 24, id, 0)
	}()
	// Before home is removed: a shell that ends may write its history there.
	t.Cleanup(func() {
		globalStore.kill(id)
		select {
		case <-returned:
		case <-time.After(shellTestWait):
		}
	})
	return home, returned
}

func newTestSessionID(t *testing.T) string {
	t.Helper()
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	id := "test\x00" + hex.EncodeToString(raw[:])
	t.Cleanup(func() { globalStore.kill(id) })
	return id
}

func newRequests(t *testing.T) chan *ssh.Request {
	reqs := make(chan *ssh.Request, 4)
	t.Cleanup(func() { close(reqs) })
	return reqs
}

// waitProcessGone waits until pid no longer exists (it has exited and been
// reaped).
func waitProcessGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(shellTestWait)
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		if time.Now().After(deadline) {
			t.Fatalf("shell %d is still running", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

var shellPIDPattern = regexp.MustCompile(`shell-pid-(\d+)`)

// shellPID has the shell print its PID and returns it.
func shellPID(t *testing.T, ch *shellTestChannel) int {
	t.Helper()
	ch.typeLine(t, "echo shell-pid-$$")
	pid, err := strconv.Atoi(ch.waitOutput(t, shellPIDPattern)[1])
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// FND-0207: `exit` while a background job still holds the terminal must
// still end the session and report the shell's exit status.
func TestPersistentShellExitWithBackgroundJobReportsStatus(t *testing.T) {
	ch := newShellTestChannel(t)
	home, returned := startTestShell(t, ch, newRequests(t), newTestSessionID(t))
	pidFile := filepath.Join(home, "bg.pid")
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})

	ch.typeLine(t, `sleep 1000 & echo $! > "$HOME/bg.pid"; exit 3`)
	if st := ch.waitStatus(t, "exit with a background job"); st != 3 {
		t.Fatalf("exit-status = %d, want 3", st)
	}
	select {
	case <-returned:
	case <-time.After(shellTestWait):
		t.Fatal("runPersistentShell did not return after the shell exited")
	}
}

// FND-0207, on any Unix: a shell that exits while its terminal stays open
// still ends the session with its exit status. On Linux a job left running
// keeps the pty open (the test above); macOS revokes the terminal when the
// shell exits, so here the "terminal" is a pipe the test keeps open.
func TestPersistentSessionEndsWhenShellExitsWithTerminalHeldOpen(t *testing.T) {
	ptm, held, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close(); _ = ptm.Close() })
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdinW.Close(); _ = stdinR.Close() })

	id := newTestSessionID(t)
	_, _, err = globalStore.getOrCreate(id, func() (*persistentSession, error) {
		cmd := exec.Command("/bin/sh", "-c", "read line; exit 3")
		cmd.Stdin = stdinR
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return &persistentSession{ptm: ptm, cmd: cmd, replay: &replayBuffer{},
			done: make(chan struct{}), exited: make(chan struct{})}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ch := newShellTestChannel(t)
	_, returned := startTestShell(t, ch, newRequests(t), id) // attaches to the session above

	if _, err := stdinW.WriteString("go\n"); err != nil {
		t.Fatal(err)
	}
	if st := ch.waitStatus(t, "shell exit with the terminal held open"); st != 3 {
		t.Fatalf("exit-status = %d, want 3", st)
	}
	select {
	case <-returned:
	case <-time.After(shellTestWait):
		t.Fatal("runPersistentShell did not return after the shell exited")
	}
	globalStore.mu.Lock()
	_, still := globalStore.sessions[id]
	globalStore.mu.Unlock()
	if still {
		t.Fatal("the ended session is still registered")
	}
}

// FND-0210 / D16: an end-session request ends the shell at once instead of
// leaving it for the reconnect grace.
func TestPersistentShellEndSessionRequestEndsShell(t *testing.T) {
	ch := newShellTestChannel(t)
	reqs := newRequests(t)
	_, _ = startTestShell(t, ch, reqs, newTestSessionID(t))
	pid := shellPID(t, ch)

	reqs <- &ssh.Request{Type: transport.ShellEndRequest}
	ch.waitStatus(t, "end-session request")
	waitProcessGone(t, pid)
}

// FND-0210: a "signal" request is delivered to the shell, not acknowledged
// and ignored.
func TestPersistentShellSignalRequestReachesShell(t *testing.T) {
	ch := newShellTestChannel(t)
	reqs := newRequests(t)
	_, _ = startTestShell(t, ch, reqs, newTestSessionID(t))
	pid := shellPID(t, ch)

	reqs <- &ssh.Request{Type: "signal", Payload: ssh.Marshal(signalPayload{Signal: "KILL"})}
	ch.waitStatus(t, "signal KILL")
	waitProcessGone(t, pid)
}

// FND-0208: a reconnect that arrives while the agent still thinks the old
// channel is attached takes the session over, even though the old channel's
// peer is silent and a write to it never returns.
func TestPersistentShellReconnectReplacesStaleChannel(t *testing.T) {
	id := newTestSessionID(t)
	stale := newBlockingTestChannel(t)
	_, staleReturned := startTestShell(t, stale, newRequests(t), id)
	// The shell's first output (its prompt) going to the stale channel shows
	// the session exists and that channel is attached.
	select {
	case <-stale.writing:
	case <-time.After(shellTestWait):
		t.Fatal("the shell wrote nothing to the first channel")
	}

	fresh := newShellTestChannel(t)
	_, _ = startTestShell(t, fresh, newRequests(t), id)
	fresh.typeLine(t, "echo took-over-$((40+2))")
	fresh.waitOutput(t, regexp.MustCompile(`took-over-42`))
	select {
	case st := <-fresh.status:
		t.Fatalf("the reconnect got exit-status %d", st)
	default:
	}
	select {
	case <-staleReturned:
	case <-time.After(shellTestWait):
		t.Fatal("the replaced channel's handler did not return")
	}
	if !stale.wasClosed() {
		t.Fatal("the replaced channel was not closed")
	}

	fresh.typeLine(t, "exit 4")
	if st := fresh.waitStatus(t, "exit after reconnect"); st != 4 {
		t.Fatalf("exit-status = %d, want 4", st)
	}
}

// A client slow to read still gets every byte the shell wrote before its exit
// status: the session does not end while output is still being delivered.
func TestPersistentSessionDeliversAllOutputToSlowClientBeforeExitStatus(t *testing.T) {
	// Long enough that a busy machine does not keep the goroutine that writes
	// the output from running for that time: a pause in the output of such a
	// length is what ends a session.
	const drain = time.Second
	ptm, held, err := os.Pipe() // the terminal; the test holds it open like a job would
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close(); _ = ptm.Close() })
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdinW.Close(); _ = stdinR.Close() })

	id := newTestSessionID(t)
	session, _, err := globalStore.getOrCreate(id, func() (*persistentSession, error) {
		cmd := exec.Command("/bin/sh", "-c", "read line; exit 0")
		cmd.Stdin = stdinR
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return &persistentSession{ptm: ptm, cmd: cmd, replay: &replayBuffer{},
			done: make(chan struct{}), exited: make(chan struct{}), drainWait: drain}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ch := newShellTestChannel(t)
	ch.gate = make(chan struct{})
	gateOpen := false
	t.Cleanup(func() {
		if !gateOpen {
			close(ch.gate)
		}
	})
	_, returned := startTestShell(t, ch, newRequests(t), id) // attaches to the session above

	// Far more output than the attachment queues, so the session's reader is
	// left waiting to hand output on while the shell exits.
	const total = 64 * 32 * 1024
	go func() {
		chunk := bytes.Repeat([]byte("x"), 32*1024)
		for i := 0; i < total/len(chunk); i++ {
			if _, err := held.Write(chunk); err != nil {
				return
			}
		}
	}()
	if _, err := stdinW.WriteString("go\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-session.exited:
	case <-time.After(shellTestWait):
		t.Fatal("the shell did not exit")
	}
	// Let several drain periods pass with the client still not reading. (This
	// only gives a wrong early end the chance to happen; the result below
	// does not depend on it.)
	time.Sleep(3 * drain)
	gateOpen = true
	close(ch.gate)

	ch.waitStatus(t, "slow client")
	ch.mu.Lock()
	got := ch.out.Len()
	ch.mu.Unlock()
	if got != total {
		t.Fatalf("client got %d bytes before the exit status, want all %d", got, total)
	}
	select {
	case <-returned:
	case <-time.After(shellTestWait):
		t.Fatal("runPersistentShell did not return")
	}
}

// #97: a window that changes before the shell is asked for is not forgotten.
func TestShellOpensAtTheLatestWindowSize(t *testing.T) {
	ch := newShellTestChannel(t)
	requests := make(chan *ssh.Request, 3)
	requests <- &ssh.Request{Type: "pty-req", Payload: ssh.Marshal(ptyRequestPayload{Term: "xterm", Columns: 80, Rows: 24})}
	requests <- &ssh.Request{Type: "window-change", Payload: ssh.Marshal(windowChangePayload{Columns: 216, Rows: 60})}
	requests <- &ssh.Request{Type: "exec", Payload: ssh.Marshal(struct{ Command string }{"stty size"})}
	defer close(requests) // only now: it means that the client is gone
	served := make(chan struct{})
	go func() {
		defer close(served)
		serveShell(ch, requests, "", "/bin/sh", t.TempDir())
	}()
	select {
	case <-ch.status:
	case <-time.After(shellTestWait):
		t.Fatal("the command did not end")
	}
	ch.mu.Lock()
	out := ch.out.String()
	ch.mu.Unlock()
	if !strings.Contains(out, "60 216") {
		t.Fatalf("stty size = %q, want 60 216", out)
	}
	_ = ch.inW.Close()
	<-served
}

// A read that has just begun is not an idle terminal: only one that lasts a
// whole period is. With a slow client a read often begins shortly before a
// period ends.
func TestWaitDrainedNeedsAWholeIdlePeriod(t *testing.T) {
	t.Parallel()
	const idle = 60 * time.Millisecond
	var (
		reads  atomic.Uint64 // even: output is being delivered
		unread atomic.Bool
	)
	done, drained := make(chan struct{}), make(chan bool, 1)
	go func() { drained <- waitDrained(done, &reads, idle, unread.Load) }()
	time.Sleep(idle / 2)
	began := time.Now()
	reads.Add(1) // a read begins and never returns
	select {
	case ended := <-drained:
		if waited := time.Since(began); ended || waited < idle {
			t.Fatalf("waitDrained = %v after %s of one read, want false after %s or more", ended, waited, idle)
		}
	case <-time.After(shellTestWait):
		t.Fatal("a read that never returns is not seen as idle")
	}
	// Nor is one that has something to read, which a busy machine has not got
	// round to.
	unread.Store(true)
	go func() { drained <- waitDrained(done, &reads, time.Millisecond, unread.Load) }()
	select {
	case <-drained:
		t.Fatal("output that waits was given up")
	case <-time.After(idle):
	}
	close(done)
	if !<-drained {
		t.Fatal("the end of the output is not reported")
	}
}
