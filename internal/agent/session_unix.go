// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package agent

import (
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/crypto/ssh"
)

const (
	// replayBufCap is the amount of recent PTY output kept in memory so the
	// user sees context when they reconnect after a network drop.
	replayBufCap = 64 * 1024 // 64 KB

	// sessionIdleTimeout is how long a disconnected session is kept alive.
	// After this with no reconnect, the shell receives SIGHUP and is cleaned up.
	sessionIdleTimeout = 10 * time.Minute

	// sessionKillEscalation is how long an ended session's shell has to exit
	// after SIGHUP before it is sent SIGKILL. A shell can ignore or trap SIGHUP.
	sessionKillEscalation = 3 * time.Second
)

// shellDrainWait is how long the terminal of a session whose shell has exited
// must sit with nothing to read before the session ends anyway. A job the
// shell left running (`cmd &`, then `exit`) keeps the terminal open; the
// client still gets the shell's exit status. Output still being delivered to
// a slow client is never cut off.
const shellDrainWait = 500 * time.Millisecond

// globalStore is the single in-process session store.
// Each fleet-agent process has exactly one store; sessions are keyed by the
// controller key fingerprint plus the client's random resume identity.
var globalStore = &sessionStore{sessions: make(map[string]*persistentSession)}

// ────────────────────────────────────────────────────────────────────────────
// replayBuffer — a size-capped byte ring used as PTY scrollback.
// ────────────────────────────────────────────────────────────────────────────

type replayBuffer struct {
	mu   sync.Mutex
	data []byte
}

func (r *replayBuffer) write(p []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.data = append(r.data, p...)
	if len(r.data) > replayBufCap {
		r.data = r.data[len(r.data)-replayBufCap:]
	}
}

func (r *replayBuffer) snapshot() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]byte, len(r.data))
	copy(out, r.data)
	return out
}

// snapshotAndClear returns the current scrollback and atomically empties the
// buffer. attach uses this so the missed-output replay is served to a
// reconnecting client exactly once: a subsequent, possibly unrelated channel
// from the same key fingerprint (sessionID == key_fp) then sees only output
// produced after this point, not the whole prior session's scrollback. This
// preserves resume-after-drop (the reconnecting client still gets what it
// missed) while removing the cross-connection scrollback auto-replay.
func (r *replayBuffer) snapshotAndClear() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.data
	r.data = nil
	return out
}

// ────────────────────────────────────────────────────────────────────────────
// shellAttachment — one client channel attached to a persistent session.
// ────────────────────────────────────────────────────────────────────────────

// shellAttachment is one client channel wired to a session. Output reaches it
// through out, written by its own goroutine, so a channel whose peer has gone
// silent (its window used up) holds up only its own writer and not the shell.
type shellAttachment struct {
	ch   ssh.Channel
	out  chan shellOutput
	gone chan struct{} // closed once this attachment has ended
	once sync.Once
}

// shellOutput is one item for an attachment's writer: output to send, or a
// flush marker whose ack is closed once everything queued before it is sent.
type shellOutput struct {
	data []byte
	ack  chan struct{}
}

func newShellAttachment(ch ssh.Channel) *shellAttachment {
	return &shellAttachment{ch: ch, out: make(chan shellOutput, 16), gone: make(chan struct{})}
}

// end marks the attachment finished. It is safe to call more than once.
func (a *shellAttachment) end() {
	a.once.Do(func() { close(a.gone) })
}

// pump writes the scrollback and then the session's output to the channel
// until the attachment ends. After a failed write it keeps taking output, and
// drops it, so the session never waits on a channel that is gone.
func (a *shellAttachment) pump(scrollback []byte) {
	failed := false
	if len(scrollback) > 0 {
		_, err := a.ch.Write(scrollback)
		failed = err != nil
	}
	for {
		select {
		case item := <-a.out:
			if item.ack != nil {
				close(item.ack)
				continue
			}
			if !failed {
				if _, err := a.ch.Write(item.data); err != nil {
					failed = true
				}
			}
		case <-a.gone:
			return
		}
	}
}

// flush waits until the output queued so far has been written to the
// channel (or the attachment has ended), so an exit status is never sent
// ahead of the shell's last output, however slowly the client reads.
func (a *shellAttachment) flush() {
	ack := make(chan struct{})
	select {
	case a.out <- shellOutput{ack: ack}:
	case <-a.gone:
		return
	}
	select {
	case <-ack:
	case <-a.gone:
	}
}

// ────────────────────────────────────────────────────────────────────────────
// persistentSession — one live shell kept alive across network drops.
// ────────────────────────────────────────────────────────────────────────────

type persistentSession struct {
	ptm *os.File
	// ptmMu orders resizes against closing ptm: pty.Setsize uses the raw
	// descriptor, which must not be closed (and reused) under it.
	ptmMu     sync.Mutex
	ptmClosed bool
	cmd       *exec.Cmd
	replay    *replayBuffer
	// done is closed when the session is over: the terminal closed, or the
	// shell exited and shellDrainWait passed. finishOnce guards it.
	done       chan struct{}
	finishOnce sync.Once
	// exited is closed once the shell has been reaped; exitCode is valid
	// after that.
	exited   chan struct{}
	exitCode int
	// reads counts the terminal reads outputLoop has completed and inRead is
	// set while it waits in one: reap uses them to tell a terminal with
	// nothing left to read from output still being delivered.
	reads  atomic.Uint64
	inRead atomic.Bool
	// drainWait overrides shellDrainWait when set (tests).
	drainWait time.Duration

	mu        sync.Mutex
	active    *shellAttachment // nil when no client is connected
	idleTimer *time.Timer
	// ended is set once the session has been ended (shell exit, idle expiry
	// or an end-session request), so a later detach arms no idle timer.
	ended bool
	// grace is how long this session is kept alive after a disconnect before the
	// shell is SIGHUP'd. 0 means "use sessionIdleTimeout" (the 10-minute default).
	// It is set from the controller's configured reconnect grace, sent per-session
	// as the FLEET_SESSION_GRACE env var when the shell is opened.
	grace time.Duration
}

// idleGrace returns the keep-alive window for this session: the per-session grace
// when set, otherwise the package default.
func (s *persistentSession) idleGrace() time.Duration {
	if s.grace > 0 {
		return s.grace
	}
	return sessionIdleTimeout
}

// attach wires a new SSH channel to this session and returns its attachment;
// the attachment's gone channel closes when the channel disconnects or is
// replaced.
//
// A channel that is still attached is replaced: the newer client wins. The
// agent may not yet have noticed that the older channel's connection died
// (a silent drop has no keepalive on this side), and the client reconnecting
// within seconds must not be refused. Taking over still needs the controller
// key and the client's 256-bit random resume identity, which only that
// `fleet ssh` process holds.
func (s *persistentSession) attach(channel ssh.Channel, cols, rows uint32, store *sessionStore, id string) *shellAttachment {
	a := newShellAttachment(channel)
	s.mu.Lock()
	old := s.active
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.active = a
	// Drain the scrollback and clear it so it is replayed at most once. A later
	// channel from the same key fingerprint (the sessionID is just key_fp, so any
	// new connection from the same controller key resumes this session) must NOT
	// auto-receive the entire prior session's scrollback — only output produced
	// after it attaches. Resume-after-drop is preserved: a reconnecting client
	// still gets exactly the output it missed while disconnected.
	snapshot := s.replay.snapshotAndClear()
	s.mu.Unlock()

	if old != nil {
		// A local Close does not unblock the old channel's pending Read or
		// Write, so its attachment is ended explicitly as well.
		old.end()
		_ = old.ch.Close()
	}

	// Resize PTY to the new terminal dimensions.
	s.resize(rows, cols)

	// Scrollback first, so the user sees what happened while disconnected,
	// then live output in order.
	go a.pump(snapshot)

	// Proxy stdin: channel → PTY master, only while this attachment is the
	// active one, so a replaced channel can no longer type into the shell.
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := channel.Read(buf)
			if n > 0 {
				if !s.isActive(a) {
					return
				}
				if _, werr := s.ptm.Write(buf[:n]); werr != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		s.detach(a, store, id)
	}()
	return a
}

// resize sets the terminal size, unless the terminal has been closed.
func (s *persistentSession) resize(rows, cols uint32) {
	s.ptmMu.Lock()
	defer s.ptmMu.Unlock()
	if !s.ptmClosed {
		_ = pty.Setsize(s.ptm, ptyWinsize(rows, cols))
	}
}

// closePTM closes the terminal's master side once.
func (s *persistentSession) closePTM() {
	s.ptmMu.Lock()
	defer s.ptmMu.Unlock()
	if !s.ptmClosed {
		s.ptmClosed = true
		_ = s.ptm.Close()
	}
}

// isActive reports whether a is the session's current attachment.
func (s *persistentSession) isActive(a *shellAttachment) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active == a
}

// detach is called when the channel closes (user disconnected / network drop).
// The shell keeps running; an idle timer is started.
func (s *persistentSession) detach(a *shellAttachment, store *sessionStore, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a.end()
	if s.active != a {
		return // already replaced by a newer connection
	}
	s.active = nil
	if s.ended {
		return // nothing left to keep alive
	}

	// Start idle countdown. If nobody reconnects within the grace window,
	// send SIGHUP to the shell and remove the session.
	s.idleTimer = time.AfterFunc(s.idleGrace(), func() {
		store.kill(id)
	})
}

// shellExitStatusWait bounds how long an exit-status reply waits for the
// shell to be reaped after its terminal has closed.
const shellExitStatusWait = 2 * time.Second

// exitStatus returns the shell's exit code, waiting up to wait for it to be
// reaped. It reports 0, as the agent always used to, when that is unknown.
func (s *persistentSession) exitStatus(wait time.Duration) int {
	if s.exited == nil {
		return 0
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-s.exited:
		return s.exitCode
	case <-timer.C:
		return 0
	}
}

// reap waits for the shell, keeps its exit code for the exit-status reply and
// ends the session. The terminal normally closes with the shell, and then
// outputLoop ends the session with all output read. A job the shell left
// running can hold the terminal open indefinitely, so the session ends anyway
// once the terminal has had nothing to read for shellDrainWait.
func (s *persistentSession) reap(store *sessionStore, id string) {
	code := 0
	if err := s.cmd.Wait(); err != nil {
		code = -1
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		}
	}
	s.exitCode = code
	close(s.exited)

	drain := shellDrainWait
	if s.drainWait > 0 {
		drain = s.drainWait
	}
	last := s.reads.Load()
	for {
		timer := time.NewTimer(drain)
		select {
		case <-s.done:
			timer.Stop()
			return
		case <-timer.C:
		}
		// Idle: waiting in a read, and no read finished in the whole period.
		// Otherwise output is still flowing (or being delivered); wait on.
		now := s.reads.Load()
		if now == last && s.inRead.Load() {
			s.closePTM()
			s.finish(store, id)
			return
		}
		last = now
	}
}

// finish ends the session once: it is removed from the store, no idle timer
// is armed for it again, and done is closed.
func (s *persistentSession) finish(store *sessionStore, id string) {
	s.finishOnce.Do(func() {
		s.mu.Lock()
		s.ended = true
		if s.idleTimer != nil {
			s.idleTimer.Stop()
			s.idleTimer = nil
		}
		s.mu.Unlock()
		store.removeSession(id, s)
		close(s.done)
	})
}

// outputLoop runs for the lifetime of the session. It reads PTY output and:
//   - hands it to the active attachment when one is connected, AND
//   - always writes it to the replay buffer (for scrollback on reconnect).
//
// When the terminal closes, the session is finished and removed from the
// store.
func (s *persistentSession) outputLoop(store *sessionStore, id string) {
	buf := make([]byte, 32*1024)
	for {
		s.inRead.Store(true)
		n, err := s.ptm.Read(buf)
		s.inRead.Store(false)
		s.reads.Add(1)
		if n > 0 {
			data := make([]byte, n)
			copy(data, buf[:n])
			// Record and pick the receiver under one lock, so output is either
			// in a new attachment's scrollback or sent to it, never both.
			s.mu.Lock()
			s.replay.write(data)
			a := s.active
			s.mu.Unlock()
			if a != nil {
				select {
				case a.out <- shellOutput{data: data}:
				case <-a.gone:
				}
			}
		}
		if err != nil {
			break
		}
	}
	s.closePTM()
	s.finish(store, id)
}

// signalShell delivers an RFC 4254 "signal" request (a signal name without
// the SIG prefix) to the shell. It reports whether the signal was sent.
func (s *persistentSession) signalShell(name string) bool {
	return signalProcess(s.cmd.Process, name)
}

// sshSignals are the signal names RFC 4254 §6.10 defines.
var sshSignals = map[string]syscall.Signal{
	"ABRT": syscall.SIGABRT, "ALRM": syscall.SIGALRM, "FPE": syscall.SIGFPE,
	"HUP": syscall.SIGHUP, "ILL": syscall.SIGILL, "INT": syscall.SIGINT,
	"KILL": syscall.SIGKILL, "PIPE": syscall.SIGPIPE, "QUIT": syscall.SIGQUIT,
	"SEGV": syscall.SIGSEGV, "TERM": syscall.SIGTERM, "USR1": syscall.SIGUSR1,
	"USR2": syscall.SIGUSR2,
}

// signalProcess sends the named RFC 4254 signal to p. os.Process refuses a
// process that has already been waited for, so a reused PID is never hit.
func signalProcess(p *os.Process, name string) bool {
	sig, ok := sshSignals[name]
	if !ok || p == nil {
		return false
	}
	return p.Signal(sig) == nil
}

// ────────────────────────────────────────────────────────────────────────────
// sessionStore — the in-process registry of live sessions.
// ────────────────────────────────────────────────────────────────────────────

type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]*persistentSession
}

// getOrCreate returns an existing live session or creates a new one.
// newFn is called (without the lock held) only when no session exists.
func (st *sessionStore) getOrCreate(id string, newFn func() (*persistentSession, error)) (*persistentSession, bool, error) {
	st.mu.Lock()
	if s, ok := st.sessions[id]; ok {
		st.mu.Unlock()
		return s, false, nil // false = existing session
	}
	st.mu.Unlock()

	s, err := newFn()
	if err != nil {
		return nil, false, err
	}

	st.mu.Lock()
	// Double-check: another goroutine may have created it while we were in newFn.
	if existing, ok := st.sessions[id]; ok {
		st.mu.Unlock()
		// Discard the one we just made — kill its shell.
		if s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
			go func() { _ = s.cmd.Wait() }() // reap it
		}
		s.closePTM()
		return existing, false, nil
	}
	st.sessions[id] = s
	st.mu.Unlock()

	go s.outputLoop(st, id)
	go s.reap(st, id)
	return s, true, nil // true = newly created
}

// removeSession deletes the entry for id only while it is still s, so an
// ending session never removes a newer one stored under the same id.
func (st *sessionStore) removeSession(id string, s *persistentSession) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.sessions[id] == s {
		delete(st.sessions, id)
	}
}

// kill ends the session: the shell is sent SIGHUP (and SIGKILL if it is still
// running sessionKillEscalation later) and the session is removed. It is the
// idle-timeout path and the end-session request. It reports whether a session
// was found.
func (st *sessionStore) kill(id string) bool {
	st.mu.Lock()
	s, ok := st.sessions[id]
	if ok {
		delete(st.sessions, id)
	}
	st.mu.Unlock()
	if !ok {
		return false
	}
	s.mu.Lock()
	s.ended = true
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.mu.Unlock()
	if p := s.cmd.Process; p != nil {
		_ = p.Signal(syscall.SIGHUP)
		if s.exited != nil {
			go func() {
				timer := time.NewTimer(sessionKillEscalation)
				defer timer.Stop()
				select {
				case <-s.exited:
				case <-timer.C:
					// os.Process will not signal a process already waited for.
					_ = p.Kill()
				}
			}()
		}
	}
	s.closePTM()
	return true
}
