// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package agent

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"sync/atomic"
	"syscall"

	"github.com/cenvero/fleet/internal/transport"
	"golang.org/x/crypto/ssh"
)

// execStreamCommand is a streamed command that is ready to start.
type execStreamCommand struct {
	cmd  *exec.Cmd
	spec transport.ExecStreamSpec
}

// prepareExecStream sets up what an SSH server would run for spec: the command
// in the user's login shell, in the user's home directory, with a clean
// environment.
func (s Server) prepareExecStream(spec transport.ExecStreamSpec) (*execStreamCommand, error) {
	account, err := user.Current()
	if err != nil {
		return nil, fmt.Errorf("find out which user the agent runs as: %w", err)
	}
	var credential *syscall.Credential
	if spec.User != "" && spec.User != account.Username {
		if account, credential, err = otherUser(spec.User, account); err != nil {
			return nil, err
		}
	}
	shell, home := loginShellOf(account), account.HomeDir
	if s.SessionShell != "" {
		shell = s.SessionShell
	}
	if s.SessionHome != "" {
		home = s.SessionHome
	}
	cmd := exec.Command(shell, "-c", spec.Command) // #nosec G204 -- an authenticated exec request runs the operator's command
	cmd.Env = append([]string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"SHELL=" + shell,
		"USER=" + account.Username,
		"LOGNAME=" + account.Username,
		"HOME=" + home,
	}, streamLocale()...)
	if spec.PTY {
		term := spec.Term
		if term == "" {
			term = "dumb"
		}
		cmd.Env = append(cmd.Env, "TERM="+term)
	}
	cmd.Dir = "/"
	if info, err := os.Stat(home); err == nil && info.IsDir() && filepath.IsAbs(home) {
		cmd.Dir = home
	}
	if credential != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: credential}
	}
	return &execStreamCommand{cmd: cmd, spec: spec}, nil
}

// otherUser looks up the user a command is to run as. Only root can become
// somebody else.
func otherUser(name string, current *user.User) (*user.User, *syscall.Credential, error) {
	if os.Geteuid() != 0 {
		return nil, nil, fmt.Errorf("the agent runs as %s, not as root, so it cannot run commands as %s", current.Username, name)
	}
	account, err := user.Lookup(name)
	if err != nil {
		return nil, nil, fmt.Errorf("the server has no user %s", name)
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return nil, nil, fmt.Errorf("user %s: %w", name, err)
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return nil, nil, fmt.Errorf("user %s: %w", name, err)
	}
	credential := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
	groups, err := account.GroupIds()
	if err != nil {
		return nil, nil, fmt.Errorf("groups of user %s: %w", name, err)
	}
	for _, group := range groups {
		if id, err := strconv.ParseUint(group, 10, 32); err == nil {
			credential.Groups = append(credential.Groups, uint32(id))
		}
	}
	return account, credential, nil
}

// loginShellOf is execLoginShell for any user.
func loginShellOf(account *user.User) string {
	shell := shellFromPasswd(account.Username)
	switch filepath.Base(shell) {
	case "nologin", "false", "true", "sync", ".":
		return "/bin/sh"
	}
	return shell
}

// streamLocale is the agent's own locale, or a UTF-8 one that needs nothing
// installed: a locale the system does not have makes every shell print a
// warning into the command's output.
func streamLocale() []string {
	var env []string
	for _, name := range []string{"LANG", "LC_ALL", "LC_CTYPE"} {
		if value := os.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	switch {
	case len(env) > 0:
		return env
	case runtime.GOOS == "darwin":
		return []string{"LANG=en_US.UTF-8"}
	}
	return []string{"LANG=C.UTF-8"}
}

func (c *execStreamCommand) run(channel ssh.Channel, requests <-chan *ssh.Request) error {
	if c.spec.PTY {
		return runWithPTY(channel, requests, c.cmd, c.spec.Columns, c.spec.Rows)
	}
	return runPiped(channel, requests, c.cmd)
}

// runPiped runs cmd with the channel as its input, output and error output.
// Like runWithPTY it sends nothing when the command could not be started, and
// ends the command when the client goes away.
//
// The pipes are its own rather than the ones os/exec makes: those would either
// be waited for as long as anything the command left behind holds them open, or
// be closed while a slow client is still being sent the last output.
func runPiped(channel ssh.Channel, requests <-chan *ssh.Request, cmd *exec.Cmd) error {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	defer outR.Close()
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		_ = outW.Close()
		return err
	}
	defer errR.Close()
	cmd.Stdout, cmd.Stderr = outW, errW
	attr := &syscall.SysProcAttr{Setpgid: true}
	if cmd.SysProcAttr != nil {
		attr.Credential = cmd.SysProcAttr.Credential
	}
	cmd.SysProcAttr = attr
	err = cmd.Start()
	_ = outW.Close()
	_ = errW.Close()
	if err != nil {
		return err
	}
	go func() {
		_, _ = io.Copy(stdin, channel)
		_ = stdin.Close()
	}()
	exited := make(chan struct{})
	go func() {
		for req := range requests {
			replyReq(req, false)
		}
		hangUpCommand(cmd.Process, exited, nil)
	}()
	stdout := forwardOutput(channel, outR)
	stderr := forwardOutput(channel.Stderr(), errR)

	_ = cmd.Wait()
	close(exited)
	for _, stream := range []*forwardedOutput{stdout, stderr} {
		if !waitDrained(stream.done, &stream.reads, shellDrainWait) {
			_ = stream.from.Close() // held open by something the command left behind
			<-stream.done
		}
	}
	sendExitStatus(channel, exitStatusOf(cmd.ProcessState))
	_ = channel.CloseWrite()
	return nil
}

// forwardedOutput is one of a command's output streams on its way to the client.
type forwardedOutput struct {
	from  *os.File
	reads atomic.Uint64 // see waitDrained
	done  chan struct{}
}

// forwardOutput copies from to w until its end. After a failed write it keeps
// reading, so a command that is being ended is not stuck writing.
func forwardOutput(w io.Writer, from *os.File) *forwardedOutput {
	f := &forwardedOutput{from: from, done: make(chan struct{})}
	go func() {
		defer close(f.done)
		buf := make([]byte, 64*1024)
		failed := false
		for {
			f.reads.Add(1)
			n, err := from.Read(buf)
			f.reads.Add(1)
			if n > 0 && !failed {
				_, werr := w.Write(buf[:n])
				failed = werr != nil
			}
			if err != nil {
				return
			}
		}
	}()
	return f
}
