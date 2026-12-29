// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package agent

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// More than every buffer between a shell and its client.
const muchOutput = 10 << 20

// numbered is output in which every eight bytes say where they are.
func numbered(size int) []byte {
	out := make([]byte, 0, size)
	for i := 0; len(out) < size; i += 8 {
		out = binary.BigEndian.AppendUint64(out, uint64(i)) // #nosec G115 -- small
	}
	return out
}

// endedShell is a session whose shell has exited with 7. What it wrote is still on
// its way: the rest of output waits until somebody reads the terminal. It returns
// once nothing more happens without a client.
func endedShell(t *testing.T, id string, output []byte, change ...func(*persistentSession)) *persistentSession {
	t.Helper()
	ptm, terminal, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = terminal.Close(); _ = ptm.Close() })
	session, _, err := globalStore.getOrCreate(id, func() (*persistentSession, error) {
		cmd := exec.Command("/bin/sh", "-c", "exit 7")
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		s := &persistentSession{ptm: ptm, cmd: cmd, replay: &replayBuffer{}, done: make(chan struct{}), exited: make(chan struct{})}
		for _, c := range change {
			c(s)
		}
		return s, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-session.exited:
	case <-time.After(shellTestWait):
		t.Fatal("the shell did not exit")
	}
	written := make(chan struct{})
	go func() {
		defer close(written)
		_, _ = terminal.Write(output)
		_ = terminal.Close()
	}()
	waitUntil(t, "the output to stop", func() bool {
		select {
		case <-written:
			return true
		default:
			return len(session.replay.snapshot()) >= replayBufCap
		}
	})
	return session
}

func (c *shellTestChannel) output() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.out.Bytes())
}

// A shell writes a lot and exits at once, before its client is there. However late
// and slowly that reads, it gets every byte before the exit status.
func TestAClientGetsAllOutputOfAShellThatHasExited(t *testing.T) {
	readsAnEndedShell(t, func(*shellTestChannel) {})
}

// The same when something is typed meanwhile, which the shell does not take any
// more.
func TestTypingToAShellThatHasExitedLosesNoOutput(t *testing.T) {
	readsAnEndedShell(t, func(ch *shellTestChannel) { ch.typeLine(t, "too late") })
}

func readsAnEndedShell(t *testing.T, meanwhile func(*shellTestChannel)) {
	t.Helper()
	want := numbered(muchOutput)
	id := newTestSessionID(t)
	endedShell(t, id, want)
	ch := newShellTestChannel(t)
	ch.gate = make(chan struct{})
	_, returned := startTestShell(t, ch, newRequests(t), id)
	meanwhile(ch)
	select {
	case <-ch.status:
		t.Fatal("the exit status came before the output")
	case <-returned:
		t.Fatal("the client was given up")
	case <-time.After(3 * shellDrainWait):
	}
	close(ch.gate)
	if status := ch.waitStatus(t, "slow client"); status != 7 {
		t.Errorf("exit status %d, want 7", status)
	}
	if got := ch.output(); !bytes.Equal(got, want) {
		t.Fatalf("the client got %d bytes, want all %d", len(got), len(want))
	}
	<-returned
	if storedSession(id) != nil {
		t.Error("the session is still there")
	}
}

// brokenTestChannel loses its connection after limit bytes. The client does not
// confirm anything any more.
type brokenTestChannel struct {
	*shellTestChannel
	limit int
}

func (c *brokenTestChannel) Write(p []byte) (int, error) {
	if len(c.output())+len(p) > c.limit {
		_ = c.inW.Close()
		return 0, io.ErrClosedPipe
	}
	return c.shellTestChannel.Write(p)
}

func (c *brokenTestChannel) SendRequest(string, bool, []byte) (bool, error) {
	return false, io.EOF
}

// The connection breaks while the last output of an ended shell is sent. The
// client that comes back gets the rest, and the exit status.
func TestAClientThatComesBackGetsTheRest(t *testing.T) {
	want := numbered(muchOutput)
	for name, limit := range map[string]int{"at once": 0, "in the middle": 1 << 20} {
		t.Run(name, func(t *testing.T) {
			id := newTestSessionID(t)
			endedShell(t, id, want)
			first := &brokenTestChannel{newShellTestChannel(t), limit}
			_, returned := startTestShell(t, first, newRequests(t), id)
			select {
			case <-returned:
			case <-time.After(shellTestWait):
				t.Fatal("the lost connection was not noticed")
			}
			time.Sleep(3 * shellDrainWait) // away for a while
			second := newShellTestChannel(t)
			_, _ = startTestShell(t, second, newRequests(t), id)
			if status := second.waitStatus(t, "the client that came back"); status != 7 {
				t.Errorf("exit status %d, want 7", status)
			}
			before, after := first.output(), second.output()
			// It may see again what it had not confirmed.
			if from := len(want) - len(after); from < 0 || from > len(before) || !bytes.Equal(after, want[from:]) || !bytes.Equal(before, want[:len(before)]) {
				t.Fatalf("got %d bytes, and then %d of %d", len(before), len(after), len(want))
			}
		})
	}
}

// Nobody keeps an ended shell for ever: neither a client that never reads, nor one
// that never comes back.
func TestAnEndedShellIsNotKeptForEver(t *testing.T) {
	t.Run("never reads", func(t *testing.T) {
		id := newTestSessionID(t)
		endedShell(t, id, numbered(muchOutput), func(s *persistentSession) { s.slowWait = 50 * time.Millisecond })
		ch := newBlockingTestChannel(t)
		_, returned := startTestShell(t, ch, newRequests(t), id)
		select {
		case <-returned:
		case <-time.After(shellTestWait):
			t.Fatal("still waiting for the client")
		}
		// The channel is closed a moment after the session has ended.
		waitUntil(t, "the session and its channel to be gone", func() bool { return storedSession(id) == nil && ch.wasClosed() })
	})
	t.Run("never confirms", func(t *testing.T) {
		id := newTestSessionID(t)
		endedShell(t, id, []byte("bye"), func(s *persistentSession) { s.slowWait = 50 * time.Millisecond })
		ch := &silentTestChannel{newShellTestChannel(t), make(chan struct{})}
		t.Cleanup(func() { close(ch.release) })
		_, _ = startTestShell(t, ch, newRequests(t), id)
		if status := ch.waitStatus(t, "a client that does not confirm"); status != 7 || string(ch.output()) != "bye" {
			t.Errorf("status %d, output %q", status, ch.output())
		}
	})
	t.Run("never comes back", func(t *testing.T) {
		id := newTestSessionID(t)
		session := endedShell(t, id, numbered(muchOutput), func(s *persistentSession) { s.grace = 50 * time.Millisecond })
		_, returned := startTestShell(t, &brokenTestChannel{newShellTestChannel(t), 0}, newRequests(t), id)
		<-returned
		waitUntil(t, "the session to end", func() bool { return storedSession(id) == nil })
		select {
		case <-session.done: // and its reader with it
		case <-time.After(shellTestWait):
			t.Error("its terminal is still read")
		}
	})
}

// floodedShell is a session whose program prints output from now on, and closes
// printed when it is through. The shell exits with 7 when end is called.
func floodedShell(t *testing.T, id string) (session *persistentSession, flood func(output []byte) (printed <-chan struct{}), end func()) {
	t.Helper()
	ptm, terminal, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stay, leave := io.Pipe()
	t.Cleanup(func() { _ = leave.Close(); _ = terminal.Close(); _ = ptm.Close() })
	session, _, err = globalStore.getOrCreate(id, func() (*persistentSession, error) {
		cmd := exec.Command("/bin/sh", "-c", "read line; exit 7")
		cmd.Stdin = stay
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return &persistentSession{ptm: ptm, cmd: cmd, replay: &replayBuffer{}, done: make(chan struct{}), exited: make(chan struct{})}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	flood = func(output []byte) <-chan struct{} {
		printed := make(chan struct{})
		go func() {
			defer close(printed)
			_, _ = terminal.Write(output)
		}()
		return printed
	}
	return session, flood, func() {
		_ = terminal.Close()
		_ = leave.Close()
	}
}

func waitClosed(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(shellTestWait):
		t.Fatalf("waited too long for %s", what)
	}
}

// placeIn returns where in numbered output got is, and requires that nothing is
// missing inside it.
func placeIn(t *testing.T, got, all []byte) int {
	t.Helper()
	for skip := range 8 {
		if len(got) < skip+8 {
			break
		}
		at := binary.BigEndian.Uint64(got[skip:])
		if at%8 != 0 || at > uint64(len(all)) {
			continue
		}
		from := int(at) - skip // #nosec G115 -- checked above
		if from >= 0 && from+len(got) <= len(all) && bytes.Equal(got, all[from:from+len(got)]) {
			return from
		}
	}
	t.Fatalf("%d bytes are not one piece of the output", len(got))
	return 0
}

// While nobody is there a program goes on, however much it prints. Who comes back
// gets the newest part of it.
func TestAProgramGoesOnWhileItsClientIsAway(t *testing.T) {
	id := newTestSessionID(t)
	session, flood, end := floodedShell(t, id)
	first := newShellTestChannel(t)
	_, returned := startTestShell(t, first, newRequests(t), id)
	_ = first.inW.Close() // the connection is lost
	waitClosed(t, "the lost connection to be noticed", returned)

	want := numbered(3 * replayBufCap)
	waitClosed(t, "the program to go on", flood(want))
	waitUntil(t, "the output to be read", func() bool {
		session.replay.mu.Lock()
		defer session.replay.mu.Unlock()
		return session.replay.end == uint64(len(want))
	})
	second := newShellTestChannel(t)
	_, _ = startTestShell(t, second, newRequests(t), id)
	end()
	if status := second.waitStatus(t, "the client that came back"); status != 7 {
		t.Errorf("exit status %d, want 7", status)
	}
	got := second.output()
	if from := placeIn(t, got, want); from+len(got) != len(want) || len(got) != replayBufCap {
		t.Errorf("got bytes %d to %d of %d, want the last %d", from, from+len(got), len(want), replayBufCap)
	}
}

// A client that stops reading holds a program up only as long as it is there: also
// when its connection ends while the shell does not take what was typed.
func TestAProgramGoesOnOnceASilentClientIsGone(t *testing.T) {
	for name, drop := range map[string]func(ch *shellTestChannel, requests chan *ssh.Request){
		"its input ends":  func(ch *shellTestChannel, _ chan *ssh.Request) { _ = ch.inW.Close() },
		"its requests do": func(_ *shellTestChannel, requests chan *ssh.Request) { close(requests) },
	} {
		t.Run(name, func(t *testing.T) {
			id := newTestSessionID(t)
			session, flood, _ := floodedShell(t, id)
			ch := newShellTestChannel(t)
			ch.gate = make(chan struct{})
			t.Cleanup(func() { close(ch.gate) })
			requests := make(chan *ssh.Request)
			_, _ = startTestShell(t, ch, requests, id)
			printed := flood(numbered(3 * replayBufCap))
			waitUntil(t, "the program to wait", func() bool { return len(session.replay.snapshot()) >= replayBufCap })
			select {
			case <-printed:
				t.Fatal("the program did not wait for its client")
			case <-time.After(100 * time.Millisecond):
			}
			drop(ch, requests)
			waitClosed(t, "the program to go on", printed)
		})
	}
}

// Clients come and go while a program prints. Each gets one piece without a gap,
// and the last one everything from there to the end.
func TestClientsThatComeAndGoDuringAFlood(t *testing.T) {
	id := newTestSessionID(t)
	_, flood, end := floodedShell(t, id)
	want := numbered(12 * replayBufCap)
	var printed <-chan struct{}
	began := 0
	for i := range 12 {
		ch := &brokenTestChannel{newShellTestChannel(t), (i%4 + 1) << 19}
		_, returned := startTestShell(t, ch, newRequests(t), id)
		if printed == nil {
			printed = flood(want)
		}
		waitClosed(t, "the connection to break", returned)
		got := ch.output()
		if len(got) == 0 {
			continue
		}
		from := placeIn(t, got, want)
		if from < began {
			t.Errorf("client %d began before the one before it", i)
		}
		began = from
	}
	last := newShellTestChannel(t)
	_, _ = startTestShell(t, last, newRequests(t), id)
	waitClosed(t, "the program to end", printed)
	end()
	if status := last.waitStatus(t, "the last client"); status != 7 {
		t.Errorf("exit status %d, want 7", status)
	}
	if got := last.output(); placeIn(t, got, want)+len(got) != len(want) {
		t.Errorf("the end is missing")
	}
}

// silentTestChannel takes the output, but answers no request.
type silentTestChannel struct {
	*shellTestChannel
	release chan struct{}
}

func (c *silentTestChannel) SendRequest(name string, reply bool, payload []byte) (bool, error) {
	if reply {
		<-c.release
	}
	return c.shellTestChannel.SendRequest(name, reply, payload)
}

// The same with a real shell on a real terminal.
func TestARealShellThatPrintsALotAndExits(t *testing.T) {
	ch := newShellTestChannel(t)
	ch.gate = make(chan struct{})
	_, _ = startTestShell(t, ch, newRequests(t), newTestSessionID(t))
	ch.typeLine(t, `head -c 6000000 /dev/zero | tr '\0' '#'; echo the-"end"; exit 5`)
	time.Sleep(time.Second)
	close(ch.gate)
	if status := ch.waitStatus(t, "slow client"); status != 5 {
		t.Errorf("exit status %d, want 5", status)
	}
	got := string(ch.output())
	if n := strings.Count(got, "#"); n < 6000000 || !strings.Contains(got, "the-end") {
		t.Fatalf("%d of 6000000 characters came, the last line: %v", n, strings.Contains(got, "the-end"))
	}
}

// A streamed command, with and without a terminal, loses nothing either.
func TestAStreamedCommandLosesNothingToASlowClient(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		ch := newShellTestChannel(t)
		ch.gate = make(chan struct{})
		requests := make(chan *ssh.Request)
		defer close(requests)
		// Something it leaves behind holds its output open.
		cmd := exec.Command("/bin/sh", "-c", `head -c 3000000 /dev/zero | tr '\0' '#'; sleep 60 & echo "job-$!-end"; exit 6`)
		ran := make(chan error, 1)
		go func() {
			if terminal {
				ran <- runWithPTY(ch, requests, cmd, 80, 24)
			} else {
				ran <- runPiped(ch, requests, cmd)
			}
		}()
		time.Sleep(3 * shellDrainWait)
		close(ch.gate)
		status := ch.waitStatus(t, "slow client")
		job := ch.waitOutput(t, regexp.MustCompile(`job-(\d+)-end`))[1]
		_ = exec.Command("kill", job).Run()
		if n := bytes.Count(ch.output(), []byte("#")); n != 3000000 || status != 6 {
			t.Errorf("terminal %v: %d of 3000000 characters, status %d", terminal, n, status)
		}
		if err := <-ran; err != nil {
			t.Error(err)
		}
	}
}
