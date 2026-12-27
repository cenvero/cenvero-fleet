// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package agent

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

const (
	// replayBufCap is how much output of a session is kept in memory until its
	// client has it. While a client is attached, a program that prints more waits,
	// as it does for any terminal that is read slowly, and so does what an exited
	// shell has left. While none is, the program goes on, and the oldest output
	// gives way: a long build must not stop because a laptop went to sleep.
	replayBufCap = 4 << 20

	// shellChunk is how much output is sent at once.
	shellChunk = 32 * 1024

	// slowClientWait is how long a client may take nothing at all of the output of
	// a shell that has exited before the session ends without it.
	slowClientWait = 10 * time.Minute

	// sessionIdleTimeout is how long a disconnected session is kept alive.
	// After this with no reconnect, the shell receives SIGHUP and is cleaned up.
	sessionIdleTimeout = 10 * time.Minute

	// maxSessionGrace caps the keep-alive a client can ask for.
	maxSessionGrace = 30 * 24 * time.Hour

	// sessionGraceOff is the grace of a session whose client asked for no
	// keep-alive: the shell ends as soon as its client is gone.
	sessionGraceOff = time.Duration(-1)

	// maxSessionsPerKey and maxSessions cap the persistent sessions of one key
	// and of the whole agent. A session outlives its channel and connection, so
	// the limits on those do not bound it, and each one holds a shell and one of
	// the host's terminals.
	maxSessionsPerKey = 64
	maxSessions       = 256

	// sessionKillEscalation is how long an ended session's shell has to exit
	// after SIGHUP before it is sent SIGKILL. A shell can ignore or trap SIGHUP.
	sessionKillEscalation = 3 * time.Second
)

// deliveryCheckInterval is how often, at most, the agent asks an attached
// client whether it has received the output sent so far.
const deliveryCheckInterval = time.Second

// deliveryCheckRequest is the channel request it asks with. SSH delivers a
// channel's data and requests in order, so any answer, a refusal included,
// means everything sent before the request has arrived. Clients do not know the
// name and refuse it.
const deliveryCheckRequest = "fleet-delivery-check"

// globalStore is the single in-process session store.
// Each fleet-agent process has exactly one store; sessions are keyed by the
// controller key fingerprint plus the client's random resume identity.
var globalStore = &sessionStore{sessions: make(map[string]*persistentSession)}

func init() {
	endKeySessions = globalStore.endKey
}

// ────────────────────────────────────────────────────────────────────────────
// replayBuffer — the last output a client may not have received yet.
// ────────────────────────────────────────────────────────────────────────────

type replayBuffer struct {
	mu   sync.Mutex
	data []byte
	end  uint64 // the session's output so far, in bytes; data is the tail of it
	// over: there will be no more output.
	over bool
	// detached: no client is there. Before the first one it is false, as that is
	// on its way. exited: the shell has, so nothing but its output is left. killed:
	// nobody is waited for any more. See waitsLocked.
	detached, exited, killed bool

	changed chan struct{} // closed at the next change; nil while nobody waits
}

// changedLocked returns what is closed at the next change. The caller holds r.mu.
func (r *replayBuffer) changedLocked() <-chan struct{} {
	if r.changed == nil {
		r.changed = make(chan struct{})
	}
	return r.changed
}

func (r *replayBuffer) notifyLocked() {
	if r.changed != nil {
		close(r.changed)
		r.changed = nil
	}
}

// waitsLocked reports whether output waits for room. Otherwise the oldest gives
// way. The caller holds r.mu.
func (r *replayBuffer) waitsLocked() bool { return !r.killed && (!r.detached || r.exited) }

// set changes one of the states that waitsLocked goes by. A write that waits looks
// again at once.
func (r *replayBuffer) set(state *bool, on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	*state = on
	r.notifyLocked()
}

// write appends output and returns the position after it. See waitsLocked for
// when there is no room.
func (r *replayBuffer) write(p []byte) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	for len(r.data) >= replayBufCap && r.waitsLocked() {
		changed := r.changedLocked()
		r.mu.Unlock()
		<-changed
		r.mu.Lock()
	}
	r.data = append(r.data, p...)
	if !r.waitsLocked() && len(r.data) > replayBufCap {
		r.data = r.data[len(r.data)-replayBufCap:]
	}
	r.end += uint64(len(p))
	r.notifyLocked()
	return r.end
}

// next returns some of the output after position pos, or after the oldest that is
// left, and the position behind it. Without any, over says that there will be
// none, and otherwise changed closes when to ask again.
func (r *replayBuffer) next(pos uint64) (data []byte, after uint64, over bool, changed <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	start := r.end - uint64(len(r.data))
	pos = max(pos, start)
	if data = r.data[pos-start:]; len(data) > shellChunk {
		data = data[:shellChunk]
	}
	if len(data) == 0 && !r.over {
		changed = r.changedLocked()
	}
	// What is behind data in the same memory may be written; data itself is not.
	return data[:len(data):len(data)], pos + uint64(len(data)), r.over, changed
}

// delivered drops the output before position upTo: a client has it.
func (r *replayBuffer) delivered(upTo uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	keep := r.end - min(upTo, r.end)
	if keep < uint64(len(r.data)) {
		// Copied, so the dropped output does not stay in memory behind it.
		r.data = append([]byte(nil), r.data[uint64(len(r.data))-keep:]...)
		r.notifyLocked()
	}
}

func (r *replayBuffer) snapshot() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]byte, len(r.data))
	copy(out, r.data)
	return out
}

// ────────────────────────────────────────────────────────────────────────────
// shellAttachment — one client channel attached to a persistent session.
// ────────────────────────────────────────────────────────────────────────────

// shellAttachment is one client channel wired to a session. Its own goroutine
// sends it the output from the session's replay buffer, so a channel whose peer
// has gone silent (its window used up) holds up only that.
type shellAttachment struct {
	ch   ssh.Channel
	gone chan struct{} // closed once this attachment has ended
	once sync.Once
	// finished is closed once the session is over and the client has all of its
	// output.
	finished     chan struct{}
	finishedOnce sync.Once
	// sent is the position in the session's output up to which the channel has
	// been written, and atEnd that nothing follows. written receives after either
	// has changed.
	sent    atomic.Uint64
	atEnd   atomic.Bool
	written chan struct{}
	// progress is counted up whenever the client has taken something.
	progress atomic.Uint64
}

func newShellAttachment(ch ssh.Channel) *shellAttachment {
	return &shellAttachment{ch: ch, gone: make(chan struct{}), finished: make(chan struct{}), written: make(chan struct{}, 1)}
}

// end marks the attachment finished. It is safe to call more than once.
func (a *shellAttachment) end() {
	a.once.Do(func() { close(a.gone) })
}

func (a *shellAttachment) finish() {
	a.finishedOnce.Do(func() { close(a.finished) })
}

func (a *shellAttachment) isGone() bool {
	select {
	case <-a.gone:
		return true
	default:
		return false
	}
}

// pump writes the session's output to the channel, first what the last client did
// not confirm, until the output or the attachment ends or a write fails. What a
// failed write did not deliver stays in the replay buffer.
func (a *shellAttachment) pump(replay *replayBuffer) {
	pos := uint64(0)
	for !a.isGone() {
		data, after, over, changed := replay.next(pos)
		switch {
		case len(data) > 0:
			if _, err := a.ch.Write(data); err != nil {
				return
			}
			pos = after
			a.sent.Store(pos)
		case over:
			a.atEnd.Store(true)
		default:
			select {
			case <-changed:
			case <-a.gone:
			}
			continue
		}
		a.progress.Add(1)
		select {
		case a.written <- struct{}{}:
		default:
		}
		if a.atEnd.Load() {
			return
		}
	}
}

// confirmDelivery drops output from the replay buffer once the client has it,
// until the attachment ends, and ends with finished when there is no more. A
// successful write only means the output was handed to the connection, which may
// already be dead, so the client is asked: after interval, or at once when a lot
// is unconfirmed or nothing follows.
func (a *shellAttachment) confirmDelivery(replay *replayBuffer, interval time.Duration) {
	confirmed := uint64(0)
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-a.written:
		case <-a.gone:
			return
		}
		timer.Reset(interval)
		for waiting := true; waiting && !a.atEnd.Load() && a.sent.Load()-confirmed < replayBufCap/4; {
			select {
			case <-timer.C:
				waiting = false
			case <-a.written:
			case <-a.gone:
				return
			}
		}
		atEnd, sent := a.atEnd.Load(), a.sent.Load() // in this order
		if _, err := a.ch.SendRequest(deliveryCheckRequest, true, nil); err != nil || a.isGone() {
			return
		}
		a.progress.Add(1)
		replay.delivered(sent)
		confirmed = sent
		if atEnd {
			a.finish()
			return
		}
	}
}

// giveUp ends the wait for a client that takes nothing for the whole of wait once
// the shell has exited. One that was sent everything and only does not confirm it
// gets the exit status; without any other it is left to abandon.
func (a *shellAttachment) giveUp(exited <-chan struct{}, wait time.Duration, abandon func()) {
	select {
	case <-exited:
	case <-a.gone:
		return
	}
	ticker := time.NewTicker(wait)
	defer ticker.Stop()
	for {
		before := a.progress.Load()
		select {
		case <-ticker.C:
		case <-a.finished:
			return
		case <-a.gone:
			return
		}
		if a.progress.Load() != before {
			continue
		}
		if a.atEnd.Load() {
			a.finish()
		} else {
			abandon()
		}
		return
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
	// done is closed when there will be no more output: the terminal closed, or
	// the shell exited and shellDrainWait passed. finishOnce guards it. The session
	// stays until a client has the output, or the reconnect grace has passed.
	done       chan struct{}
	finishOnce sync.Once
	// exited is closed once the shell has been reaped; exitCode is valid
	// after that.
	exited   chan struct{}
	exitCode int
	// reads is counted up by outputLoop before and after every terminal read,
	// so it is odd while one waits: reap uses it to tell a terminal with
	// nothing left to read from output still being delivered.
	reads atomic.Uint64
	// received counts the input the shell has been given. inputMu is held
	// while a channel's input is checked, written and counted, so a channel
	// that has been replaced adds nothing once the count has been told.
	inputMu  sync.Mutex
	received uint64
	// drainWait, deliveryCheck and slowWait override shellDrainWait,
	// deliveryCheckInterval and slowClientWait when set (tests).
	drainWait     time.Duration
	deliveryCheck time.Duration
	slowWait      time.Duration

	mu        sync.Mutex
	active    *shellAttachment // nil when no client is connected
	idleTimer *time.Timer
	// ended is set once the session has been ended (its client has all of its
	// output, idle expiry or an end-session request), so a later detach arms no
	// idle timer.
	ended bool
	// killed is set when the session is ended from outside (idle expiry, an
	// end-session request, its key removed): no client can attach any more.
	killed bool
	// grace is how long this session is kept alive after a disconnect before the
	// shell is SIGHUP'd. 0 means "use sessionIdleTimeout" (the 10-minute
	// default), sessionGraceOff not at all.
	// It is set from the controller's configured reconnect grace, sent per-session
	// as the FLEET_SESSION_GRACE env var when the shell is opened.
	grace time.Duration
}

// idleGrace returns the keep-alive window for this session: the per-session grace
// when set, otherwise the package default.
func (s *persistentSession) idleGrace() time.Duration {
	switch {
	case s.grace > 0:
		return s.grace
	case s.grace < 0:
		return 0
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
//
// It returns nil when the session has just been killed: the caller then starts
// a new one.
func (s *persistentSession) attach(channel ssh.Channel, cols, rows uint32, store *sessionStore, id string) *shellAttachment {
	a := newShellAttachment(channel)
	s.mu.Lock()
	if s.killed {
		s.mu.Unlock()
		return nil
	}
	old := s.active
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.active = a
	s.replay.set(&s.replay.detached, false)
	s.mu.Unlock()

	if old != nil {
		// A local Close does not unblock the old channel's pending Read or
		// Write, so its attachment is ended explicitly as well.
		old.end()
		_ = old.ch.Close()
	}

	// Resize PTY to the new terminal dimensions.
	s.resize(rows, cols)

	// First what the client may have missed: the output since the last delivery it
	// confirmed (see confirmDelivery), as far as it is left, so that the user sees what happened while
	// disconnected. The session id holds the client's random resume identity, so
	// this is the client that was here before, and it may see again the little it
	// had not confirmed yet. Then live output in order.
	go a.pump(s.replay)
	go a.confirmDelivery(s.replay, cmp.Or(s.deliveryCheck, deliveryCheckInterval))
	go a.giveUp(s.exited, cmp.Or(s.slowWait, slowClientWait), func() {
		if s.isActive(a) {
			store.killSession(id, s)
		}
		a.end()
		_ = channel.Close()
	})

	// Proxy stdin: channel → PTY master, only while this attachment is the
	// active one, so a replaced channel can no longer type into the shell. A shell
	// that has exited takes no input, but the client still gets its output, so
	// only the end of the channel ends the attachment.
	go func() {
		buf := make([]byte, 32*1024)
		taking := true
		for {
			n, err := channel.Read(buf)
			if n > 0 && taking {
				s.inputMu.Lock()
				if !s.isActive(a) {
					s.inputMu.Unlock()
					return
				}
				taken, werr := s.ptm.Write(buf[:n])
				s.received += uint64(taken) // #nosec G115 -- a write returns 0 to n
				s.inputMu.Unlock()
				taking = werr == nil
			}
			if err != nil {
				break
			}
		}
		s.detach(a, store, id)
	}()
	return a
}

// inputPositionWait bounds how long inputReceived waits for a write to a shell
// that is not reading its input.
const inputPositionWait = 200 * time.Millisecond

// inputReceived returns how much input the shell has been given, for the
// client on a. It reports false when a is no longer attached, or when a write
// is stuck and the number not final: the client then asks again.
func (s *persistentSession) inputReceived(a *shellAttachment) (uint64, bool) {
	for deadline := time.Now().Add(inputPositionWait); !s.inputMu.TryLock(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			return 0, false
		}
	}
	defer s.inputMu.Unlock()
	return s.received, s.isActive(a)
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
// The shell keeps running, also one that waited for the client to read; an idle
// timer is started.
func (s *persistentSession) detach(a *shellAttachment, store *sessionStore, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a.end()
	if s.active != a {
		return // already replaced by a newer connection
	}
	s.active = nil
	s.replay.set(&s.replay.detached, true)
	if s.ended {
		return // nothing left to keep alive
	}

	// Start idle countdown. If nobody reconnects within the grace window,
	// send SIGHUP to the shell and remove the session. The timer acts on this
	// session only, never on a later one with the same id, and not when a
	// client got back just as it fired.
	var timer *time.Timer
	timer = time.AfterFunc(s.idleGrace(), func() {
		s.mu.Lock()
		expired := s.idleTimer == timer
		s.killed = s.killed || expired
		s.mu.Unlock()
		if expired {
			store.killSession(id, s)
		}
	})
	s.idleTimer = timer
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
// ends its output. The terminal normally closes with the shell, and then
// outputLoop does so with everything read. A job the shell left
// running can hold the terminal open indefinitely, so the output ends anyway
// once the terminal has had nothing to read for shellDrainWait.
func (s *persistentSession) reap() {
	code := 0
	if err := s.cmd.Wait(); err != nil {
		code = -1
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		}
	}
	s.exitCode = code
	s.replay.set(&s.replay.exited, true)
	close(s.exited)

	drain := shellDrainWait
	if s.drainWait > 0 {
		drain = s.drainWait
	}
	if !waitDrained(s.done, &s.reads, drain, func() bool { return hasInput(s.ptm) }) {
		// The read that waits then ends, and outputLoop finishes the session. It
		// does not on a system on which closing leaves the read waiting.
		s.closePTM()
		timer := time.NewTimer(drain)
		defer timer.Stop()
		select {
		case <-s.done:
		case <-timer.C:
			s.finish()
		}
	}
}

// finish says once that there will be no more output.
func (s *persistentSession) finish() {
	s.finishOnce.Do(func() {
		s.replay.set(&s.replay.over, true)
		close(s.done)
	})
}

// release removes the session, whose output the client on a has. It reports false
// when a is no longer the one attached: the session is then kept for a client that
// comes back for the exit status.
func (s *persistentSession) release(a *shellAttachment, store *sessionStore, id string) bool {
	s.mu.Lock()
	active := s.active == a
	s.ended = s.ended || active
	s.mu.Unlock()
	if active {
		store.removeSession(id, s)
	}
	return active
}

// outputLoop runs for the lifetime of the session. It puts the terminal's output
// into the replay buffer, from where it goes to the client, until the terminal
// closes.
func (s *persistentSession) outputLoop() {
	buf := make([]byte, shellChunk)
	for {
		s.reads.Add(1)
		n, err := s.ptm.Read(buf)
		s.reads.Add(1)
		if n > 0 {
			s.replay.write(buf[:n])
		}
		if err != nil {
			break
		}
	}
	s.closePTM()
	s.finish()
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
	// starting counts, per key, the sessions being created right now.
	starting map[string]int
}

// sessionKey is the key fingerprint a session id starts with.
func sessionKey(id string) string {
	key, _, _ := strings.Cut(id, "\x00")
	return key
}

// reserveLocked makes room for one more session of id's key, or reports the
// limit that is reached. The caller holds st.mu.
func (st *sessionStore) reserveLocked(id string) error {
	key := sessionKey(id)
	ofKey, total := st.starting[key], len(st.sessions)
	for _, n := range st.starting {
		total += n
	}
	for other := range st.sessions {
		if sessionKey(other) == key {
			ofKey++
		}
	}
	if ofKey >= maxSessionsPerKey || total >= maxSessions {
		return fmt.Errorf("too many shells are open or waiting for a reconnect on this server (at most %d for one controller key, %d in all); close some and try again", maxSessionsPerKey, maxSessions)
	}
	if st.starting == nil {
		st.starting = make(map[string]int)
	}
	st.starting[key]++
	return nil
}

// unreserveLocked undoes reserveLocked. The caller holds st.mu.
func (st *sessionStore) unreserveLocked(id string) {
	key := sessionKey(id)
	if st.starting[key]--; st.starting[key] <= 0 {
		delete(st.starting, key)
	}
}

// getOrCreate returns an existing live session or creates a new one.
// newFn is called (without the lock held) only when no session exists.
func (st *sessionStore) getOrCreate(id string, newFn func() (*persistentSession, error)) (*persistentSession, bool, error) {
	st.mu.Lock()
	if s, ok := st.sessions[id]; ok {
		st.mu.Unlock()
		return s, false, nil // false = existing session
	}
	if err := st.reserveLocked(id); err != nil {
		st.mu.Unlock()
		return nil, false, err
	}
	st.mu.Unlock()

	s, err := newFn()

	st.mu.Lock()
	st.unreserveLocked(id)
	if err != nil {
		st.mu.Unlock()
		return nil, false, err
	}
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

	go s.outputLoop()
	go s.reap()
	return s, true, nil // true = newly created
}

// removeSession deletes the entry for id only while it is still s, so an
// ending session never removes a newer one stored under the same id. It reports
// whether it did.
func (st *sessionStore) removeSession(id string, s *persistentSession) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.sessions[id] != s {
		return false
	}
	delete(st.sessions, id)
	return true
}

// kill ends the session stored under id and reports whether there was one.
func (st *sessionStore) kill(id string) bool {
	st.mu.Lock()
	s, ok := st.sessions[id]
	st.mu.Unlock()
	return ok && st.killSession(id, s)
}

// endKey ends every session of the key with this fingerprint and returns how
// many there were.
func (st *sessionStore) endKey(fingerprint string) int {
	st.mu.Lock()
	ofKey := make(map[string]*persistentSession)
	for id, s := range st.sessions {
		if sessionKey(id) == fingerprint {
			ofKey[id] = s
		}
	}
	st.mu.Unlock()
	ended := 0
	for id, s := range ofKey {
		if st.killSession(id, s) {
			ended++
		}
	}
	return ended
}

// killSession ends s, stored under id: the shell is sent SIGHUP (and SIGKILL if
// it is still running sessionKillEscalation later), its terminal is hung up and
// the session is removed. It is the idle-timeout path, the end-session request
// and the removal of the session's key. It reports false when s had already
// been removed.
func (st *sessionStore) killSession(id string, s *persistentSession) bool {
	s.mu.Lock()
	s.killed = true
	s.mu.Unlock()
	if !st.removeSession(id, s) {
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
	s.replay.set(&s.replay.killed, true)
	s.closePTM()
	return true
}

// hasInput reports whether there is something to read in f.
func hasInput(f *os.File) (ready bool) {
	conn, err := f.SyscallConn()
	if err != nil {
		return false
	}
	_ = conn.Control(func(fd uintptr) {
		poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}} // #nosec G115 -- a descriptor
		n, err := unix.Poll(poll, 0)
		ready = err == nil && n > 0 && poll[0].Revents&unix.POLLIN != 0
	})
	return ready
}

// openPTY opens a terminal of the given size.
func openPTY(rows, cols uint32) (ptm, pts *os.File, err error) {
	ptm, pts, err = pty.Open()
	if err != nil {
		return nil, nil, err
	}
	_ = pty.Setsize(ptm, ptyWinsize(rows, cols))
	if runtime.GOOS == "linux" {
		if master, err := nonBlockingFile(ptm); err == nil {
			_ = ptm.Close()
			ptm = master
		}
	}
	return ptm, pts, nil
}

// nonBlockingFile returns a second handle on f, a terminal's master side, whose
// reads wait in the runtime's poller. The pty package leaves the master in
// blocking mode. Closing it then has no effect while a read is waiting, so a
// process that ignores SIGHUP but holds the terminal kept the master open, the
// terminal was never hung up, and the reading goroutine never ended.
func nonBlockingFile(f *os.File) (*os.File, error) {
	fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return nil, err
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), f.Name()), nil // #nosec G115 -- a descriptor just returned by fcntl
}
