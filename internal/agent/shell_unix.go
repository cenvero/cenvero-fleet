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
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cenvero/fleet/internal/transport"
	"github.com/creack/pty"
	"golang.org/x/crypto/ssh"
)

// SSH wire-format structs for channel requests (RFC 4254).
type ptyRequestPayload struct {
	Term     string
	Columns  uint32
	Rows     uint32
	Width    uint32
	Height   uint32
	Modelist string
}

type windowChangePayload struct {
	Columns uint32
	Rows    uint32
	Width   uint32
	Height  uint32
}

type exitStatusPayload struct {
	Status uint32
}

// serveShell handles a fleet-shell channel exactly like OpenSSH sshd does:
//
//   - "pty-req"       → allocate PTY, record terminal type and size
//   - "env"           → accept per-session env vars (like AcceptEnv in sshd_config)
//   - "shell"         → start a login shell (argv[0] = "-bash") with SSH_TTY set
//   - "exec"          → run a command through the user's own shell
//   - "window-change" → resize the PTY while the shell is running
//
// shellOverride and homeOverride, when set, replace the user's login shell
// and home directory (Server.SessionShell and Server.SessionHome).
func serveShell(channel ssh.Channel, requests <-chan *ssh.Request, sessionID, shellOverride, homeOverride string) {
	defer channel.Close()

	var (
		termType        = "xterm-256color"
		cols     uint32 = 80
		rows     uint32 = 24
		hasPTY   bool
		extraEnv sessionEnv // from "env" channel requests
	)

	for req := range requests {
		switch req.Type {
		case "pty-req":
			var p ptyRequestPayload
			if err := ssh.Unmarshal(req.Payload, &p); err == nil {
				if p.Term != "" {
					termType = p.Term
				}
				if p.Columns > 0 {
					cols = p.Columns
				}
				if p.Rows > 0 {
					rows = p.Rows
				}
			}
			hasPTY = true
			replyReq(req, true)

		case "window-change":
			// The window changed before the shell was asked for.
			var p windowChangePayload
			ok := ssh.Unmarshal(req.Payload, &p) == nil && p.Columns > 0 && p.Rows > 0
			if ok {
				cols, rows = p.Columns, p.Rows
			}
			replyReq(req, ok)

		case "env":
			// Accept env vars from the client — same as AcceptEnv in sshd_config.
			var p struct{ Name, Value string }
			replyReq(req, ssh.Unmarshal(req.Payload, &p) == nil && extraEnv.add(p.Name, p.Value))

		case "shell", "exec":
			shellPath := userShell()
			if shellOverride != "" {
				shellPath = shellOverride
			}
			grace, cleanedEnv := extractSessionGrace(extraEnv.vars)
			env := buildEnv(termType, shellPath, homeOverride, cleanedEnv)

			if req.Type == "exec" {
				// Non-persistent: exec requests run a one-shot command.
				var execReq struct{ Command string }
				_ = ssh.Unmarshal(req.Payload, &execReq)
				cmd := exec.Command(shellPath, "-c", execReq.Command) // #nosec G204 -- authenticated SSH exec request intentionally invokes the login shell
				cmd.Env = env
				replyReq(req, true)
				if hasPTY {
					if runWithPTY(channel, requests, cmd, cols, rows) != nil {
						sendExitStatus(channel, 1)
					}
				} else {
					runDirect(channel, requests, cmd)
				}
				return
			}

			// Interactive shell — use the persistent session store.
			// If a session already exists (e.g. after a network drop), attach to it.
			// If not, create a new one. The session survives a dropped connection
			// for the reconnect grace (sessionIdleTimeout, 10 min, by default)
			// before the shell is sent SIGHUP; an end-session request ends it at once.
			replyReq(req, true)
			runPersistentShell(channel, requests, shellPath, env, cols, rows, sessionID, grace)
			return

		default:
			replyReq(req, false)
		}
	}
}

// extractSessionGrace pulls FLEET_SESSION_GRACE (whole seconds) out of the
// client env, returning the grace and the env with that variable removed, so it
// never leaks into the user's shell. The grace is 0 (the caller falls back to the
// default) when the variable is absent or not a number, sessionGraceOff when it
// is "0", and at most maxSessionGrace.
func extractSessionGrace(env []string) (time.Duration, []string) {
	var grace time.Duration
	prefix := transport.ShellGraceEnvVar + "="
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			secs, err := strconv.ParseUint(strings.TrimPrefix(kv, prefix), 10, 64)
			switch {
			case err != nil && !errors.Is(err, strconv.ErrRange):
				// Not a number: ignored.
			case secs == 0:
				grace = sessionGraceOff
			case secs > uint64(maxSessionGrace/time.Second):
				grace = maxSessionGrace
			default:
				grace = time.Duration(secs) * time.Second // #nosec G115 -- bounded above
			}
			continue
		}
		out = append(out, kv)
	}
	return grace, out
}

// buildEnv builds the session environment identically to OpenSSH:
// a clean PATH, locale, TERM, SHELL, user identity from /etc/passwd,
// and MAIL. The controller's own environment is never passed through. A
// non-empty home replaces the user's home directory.
func buildEnv(termType, shellPath, home string, extra []string) []string {
	env := []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"LANG=en_US.UTF-8",
		"LC_ALL=en_US.UTF-8",
		"TERM=" + termType,
		"SHELL=" + shellPath,
	}
	if u, err := user.Current(); err == nil {
		if home == "" {
			home = u.HomeDir
		}
		env = append(env,
			"USER="+u.Username,
			"LOGNAME="+u.Username,
			"HOME="+home,
			fmt.Sprintf("MAIL=/var/mail/%s", u.Username),
		)
	} else if home != "" {
		env = append(env, "HOME="+home)
	}
	return append(env, extra...)
}

// runPersistentShell gets or creates a persistent shell session and attaches
// the current channel to it. On network drops the shell keeps running and the
// replay buffer accumulates output. On reconnect the buffer is sent first so
// the user sees what happened while disconnected, also when the shell has
// exited meanwhile.
func runPersistentShell(channel ssh.Channel, requests <-chan *ssh.Request, shellPath string, env []string, cols, rows uint32, sessionID string, grace time.Duration) {
	newSession := func() (*persistentSession, error) {
		ptm, pts, err := openPTY(rows, cols)
		if err != nil {
			return nil, err
		}

		cmd := exec.Command(shellPath)
		cmd.Args = []string{"-" + filepath.Base(shellPath)}
		cmd.Env = append(env, "SSH_TTY="+pts.Name())
		cmd.Stdin = pts
		cmd.Stdout = pts
		cmd.Stderr = pts
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Setsid:  true,
			Setctty: true,
			Ctty:    1,
		}
		if err := cmd.Start(); err != nil {
			_ = pts.Close()
			_ = ptm.Close()
			return nil, err
		}
		_ = pts.Close()

		// getOrCreate starts the goroutines that read its output and reap it.
		return &persistentSession{
			ptm:    ptm,
			cmd:    cmd,
			replay: &replayBuffer{},
			done:   make(chan struct{}),
			exited: make(chan struct{}),
			grace:  grace,
		}, nil
	}

	// Wire the channel to the (new or existing) session. A channel still
	// attached to it (a connection the agent has not yet seen drop) is
	// replaced. The attachment's gone channel closes when this channel's input
	// ends (network drop or clean disconnect) or a newer channel replaces it.
	// Using it avoids a second competing reader on the same channel — which
	// would steal bytes including Ctrl+C.
	var (
		session    *persistentSession
		attachment *shellAttachment
		started    bool // by this connection
	)
	for attachment == nil { // nil: the session was killed just now; start anew
		var err error
		session, started, err = globalStore.getOrCreate(sessionID, newSession)
		if err != nil {
			agentEvents.refusal("could not start a shell: %v", err)
			_, _ = fmt.Fprintf(channel, "fleet-agent: could not start a shell: %v\r\n", err)
			sendExitStatus(channel, 1)
			return
		}
		attachment = session.attach(channel, cols, rows, globalStore, sessionID)
	}
	defer attachment.end()

	// Handle channel requests while this channel is connected.
	// This reads from `requests`, not from `channel`, so no race.
	go func() {
		for req := range requests {
			ok := false
			switch req.Type {
			case "window-change":
				var p windowChangePayload
				if err := ssh.Unmarshal(req.Payload, &p); err == nil && session.isActive(attachment) {
					session.resize(p.Rows, p.Columns)
					ok = true
				}
			case "signal":
				var p signalPayload
				ok = ssh.Unmarshal(req.Payload, &p) == nil && session.isActive(attachment) && session.signalShell(p.Signal)
			case transport.ShellInputRequest:
				// Answered by a request of our own; ok stays false (see
				// ShellInputRequest).
				received, known := session.inputReceived(attachment)
				_, _ = channel.SendRequest(transport.ShellInputRequest, false,
					ssh.Marshal(transport.ShellInputPosition{Received: received, Resumed: !started, Known: known}))
			case transport.ShellEndRequest:
				// The client is leaving on purpose: end the shell now rather
				// than keeping it for a reconnect that will not come.
				ok = session.isActive(attachment) && globalStore.killSession(sessionID, session)
			}
			// Anything else is refused rather than acknowledged and ignored.
			replyReq(req, ok)
		}
		// The requests end with the channel. Its reader may not notice that: it
		// waits while the shell does not take the input.
		session.detach(attachment, globalStore, sessionID)
	}()

	// Block until the session ends or the channel disconnects.
	select {
	case <-attachment.finished:
		// The shell exited (user typed exit / process died) or the session was
		// ended, and the client has all of its output: report the shell's status.
		if session.release(attachment, globalStore, sessionID) {
			sendExitStatus(channel, session.exitStatus(shellExitStatusWait))
			_ = channel.CloseWrite()
		}
	case <-attachment.gone:
		// Channel closed — network drop or deliberate disconnect — or
		// replaced by a newer one. The shell keeps running; the idle timer is
		// started inside detach().
	}
}

// signalPayload is the RFC 4254 §6.9 "signal" channel request.
type signalPayload struct {
	Signal string
}

// runWithPTY allocates a PTY pair, starts the shell with the slave as its
// controlling terminal (new session, Setsid+Setctty), sets SSH_TTY, and
// proxies I/O. Shutdown sequence mirrors OpenSSH sshd:
//
//  1. Shell exits → send what is left in the terminal, then close ptm
//  2. Send exit-status channel request
//  3. CloseWrite (EOF); the caller closes the channel
//
// A client that goes away first hangs the terminal up. An error means that the
// command was not started, and nothing has been sent. With cmd.SysProcAttr set
// to another user, that user gets the terminal.
func runWithPTY(channel ssh.Channel, requests <-chan *ssh.Request, cmd *exec.Cmd, cols, rows uint32) error {
	ptm, pts, err := openPTY(rows, cols)
	if err != nil {
		return fmt.Errorf("open a terminal: %w", err)
	}
	// ptmMu orders resizes against closing ptm: pty.Setsize uses the raw
	// descriptor, which must not be closed (and reused) under it.
	var (
		ptmMu     sync.Mutex
		ptmClosed bool
	)
	closePTM := func() {
		ptmMu.Lock()
		defer ptmMu.Unlock()
		if !ptmClosed {
			ptmClosed = true
			_ = ptm.Close()
		}
	}
	defer closePTM()

	// SSH_TTY = slave PTY device path (e.g. /dev/pts/3).
	// bash, zsh, and tools like script(1) use this to detect a real terminal.
	cmd.Env = append(cmd.Env, "SSH_TTY="+pts.Name())
	cmd.Stdin = pts
	cmd.Stdout = pts
	cmd.Stderr = pts
	// Setsid: new session (detach from agent's controlling terminal)
	// Setctty + Ctty:1: make the slave PTY the controlling terminal
	// Ctty:1 = stdout fd in child — matches what creack/pty uses internally
	attr := &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 1}
	if cmd.SysProcAttr != nil && cmd.SysProcAttr.Credential != nil {
		attr.Credential = cmd.SysProcAttr.Credential
		if err := pts.Chown(int(attr.Credential.Uid), -1); err != nil {
			_ = pts.Close()
			return fmt.Errorf("hand over the terminal: %w", err)
		}
	}
	cmd.SysProcAttr = attr

	if err := cmd.Start(); err != nil {
		_ = pts.Close()
		return err
	}
	_ = pts.Close() // parent closes slave after fork — shell holds its own ref

	// Handle window-change and signal requests while the shell is running.
	exited := make(chan struct{}) // closed once the command has been reaped
	go func() {
		for req := range requests {
			ok := false
			switch req.Type {
			case "window-change":
				var p windowChangePayload
				if err := ssh.Unmarshal(req.Payload, &p); err == nil {
					ptmMu.Lock()
					if !ptmClosed {
						ok = pty.Setsize(ptm, ptyWinsize(p.Rows, p.Columns)) == nil
					}
					ptmMu.Unlock()
				}
			case "signal":
				var p signalPayload
				ok = ssh.Unmarshal(req.Payload, &p) == nil && signalProcess(cmd.Process, p.Signal)
			}
			// Anything else is refused rather than acknowledged and ignored.
			replyReq(req, ok)
		}
		// The requests end with the channel.
		hangUpCommand(cmd.Process, exited, closePTM)
	}()

	// controller → shell stdin. Not waited for: it ends when the channel does.
	go func() { _, _ = io.Copy(ptm, channel) }()

	// shell stdout/stderr → controller. After a failed write it keeps reading,
	// so a command that is being hung up is not stuck writing.
	var (
		reads   atomic.Uint64 // see waitDrained
		outDone = make(chan struct{})
	)
	go func() {
		defer close(outDone)
		buf := make([]byte, 32*1024)
		failed := false
		for {
			reads.Add(1)
			n, err := ptm.Read(buf)
			reads.Add(1)
			if n > 0 && !failed {
				_, werr := channel.Write(buf[:n])
				failed = werr != nil
			}
			if err != nil {
				return
			}
		}
	}()

	_ = cmd.Wait()
	exitCode := exitStatusOf(cmd.ProcessState)

	close(exited)

	// Step 1: the command's last output may still be in the terminal. Send it,
	// then close ptm, which also ends the read when a job the command left
	// behind holds the terminal open.
	waitDrained(outDone, &reads, shellDrainWait, func() bool { return hasInput(ptm) })
	closePTM()
	<-outDone

	// Step 2: send exit-status so the controller knows the exit code.
	sendExitStatus(channel, exitCode)

	// Step 3: CloseWrite signals EOF to the controller's stdout reader.
	_ = channel.CloseWrite()
	return nil
}

// exitStatusOf is a finished command's exit code: 128+N if signal N ended it.
func exitStatusOf(state *os.ProcessState) int {
	if code, _, ok := signalExit(state); ok {
		return code
	}
	return state.ExitCode()
}

// hangUpCommand ends a command whose client went away before it had finished:
// SIGHUP to its process group, and SIGKILL if that has not ended it within
// sessionKillEscalation. closeTerminal, when set, hangs up its terminal. It does
// nothing once exited is closed.
func hangUpCommand(p *os.Process, exited <-chan struct{}, closeTerminal func()) {
	select {
	case <-exited:
		return
	default:
	}
	signalGroup := func(sig syscall.Signal) {
		reaped := errors.Is(p.Signal(syscall.Signal(0)), os.ErrProcessDone)
		signalExecGroup(p.Pid, reaped, sig)
	}
	signalGroup(syscall.SIGHUP)
	if closeTerminal != nil {
		closeTerminal()
	}
	timer := time.NewTimer(sessionKillEscalation)
	defer timer.Stop()
	select {
	case <-exited:
	case <-timer.C:
		signalGroup(syscall.SIGKILL)
	}
}

// runDirect handles sessions without a PTY — non-interactive commands,
// piped scripts, etc. stdin/stdout/stderr connect to the channel. The command is
// ended when its client goes away.
func runDirect(channel ssh.Channel, requests <-chan *ssh.Request, cmd *exec.Cmd) {
	// A pipe rather than cmd.Stdin = channel: Wait would then also wait for the
	// client to send something or close its input after the command has exited.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		sendExitStatus(channel, 1)
		return
	}
	cmd.Stdout = channel
	cmd.Stderr = channel.Stderr()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		sendExitStatus(channel, 1)
		return
	}
	go func() {
		_, _ = io.Copy(stdin, channel)
		_ = stdin.Close()
	}()
	// Refuse any stray channel requests (e.g. env sent after shell start).
	exited := make(chan struct{})
	go func() {
		for req := range requests {
			replyReq(req, false)
		}
		hangUpCommand(cmd.Process, exited, nil)
	}()

	_ = cmd.Wait()
	close(exited)
	sendExitStatus(channel, exitStatusOf(cmd.ProcessState))
	_ = channel.CloseWrite()
}

func sendExitStatus(channel ssh.Channel, code int) {
	payload := ssh.Marshal(exitStatusPayload{Status: sshExitStatusValue(code)})
	_, _ = channel.SendRequest("exit-status", false, payload)
}

func replyReq(req *ssh.Request, ok bool) {
	if req.WantReply {
		_ = req.Reply(ok, nil)
	}
}

// userShell returns the login shell for the current user from /etc/passwd.
// Falls back through bash → zsh → sh if the entry is missing.
func userShell() string {
	if u, err := user.Current(); err == nil {
		if sh := shellFromPasswd(u.Username); sh != "" {
			return sh
		}
	}
	for _, sh := range []string{"/bin/bash", "/bin/zsh", "/bin/sh"} {
		if _, err := os.Stat(sh); err == nil {
			return sh
		}
	}
	return "/bin/sh"
}

// Limits on the env requests of one session, which would otherwise be kept
// without bound until the shell starts.
const (
	maxSessionEnvVars  = 64
	maxSessionEnvBytes = 64 * 1024
)

// sessionEnv collects the environment variables a client sends.
type sessionEnv struct {
	vars []string // NAME=value
	size int
}

// add records a variable and reports whether it was accepted. The name must be
// a plain variable name: one holding '=' would set a different variable than
// the one checked, and bash imports functions from names like BASH_FUNC_x%%.
func (e *sessionEnv) add(name, value string) bool {
	entry := name + "=" + value
	if !validExecEnvName(name) || isDangerousEnvVar(name) || strings.ContainsRune(value, 0) ||
		len(e.vars) >= maxSessionEnvVars || e.size+len(entry) > maxSessionEnvBytes {
		return false
	}
	e.vars = append(e.vars, entry)
	e.size += len(entry)
	return true
}

// isDangerousEnvVar returns true for environment variable names that could be
// exploited to hijack the shell or the dynamic linker even when the connection
// is fully authenticated. These are blocked regardless of the client request.
//
// Blocked categories:
//   - Dynamic-linker preload/path vars  (LD_*, DYLD_*) → code injection via shared library
//   - C library vars (GCONV_PATH, GLIBC_TUNABLES) → code injection and changed hardening
//   - Shell initialisation vars (BASH_ENV, ENV, ZDOTDIR, SHELLOPTS, PS0, IFS, ...)
//     → arbitrary code on shell start or changed parsing
//   - Interpreter startup vars → code injection in Python/Ruby/Node/Java/Perl sessions
//   - HOME / SHELL → would cause wrong .bashrc / wrong shell to load
func isDangerousEnvVar(name string) bool {
	upper := strings.ToUpper(name)
	// Prefix-based blocks
	for _, prefix := range []string{"LD_", "DYLD_", "BASH_FUNC_"} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	// Exact-name blocks
	switch upper {
	case "BASH_ENV", "ENV", "ZDOTDIR",
		"SHELLOPTS", "BASHOPTS", "IFS",
		"PROMPT_COMMAND", "PS0", "PS1", "PS2", "PS4",
		"GCONV_PATH", "GLIBC_TUNABLES",
		"PYTHONSTARTUP", "PYTHONPATH",
		"RUBYOPT", "RUBYLIB",
		"PERL5OPT", "PERL5LIB",
		"NODE_OPTIONS", "NODE_PATH",
		"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS",
		"HOME", "SHELL", "USER", "LOGNAME", "PATH":
		return true
	}
	return false
}

func shellFromPasswd(username string) string {
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return ""
	}
	prefix := username + ":"
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		fields := strings.SplitN(line, ":", 7)
		if len(fields) == 7 {
			if sh := strings.TrimSpace(fields[6]); sh != "" {
				return sh
			}
		}
	}
	return ""
}
