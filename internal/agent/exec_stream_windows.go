// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package agent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strings"

	"github.com/cenvero/fleet/internal/transport"
	"golang.org/x/crypto/ssh"
)

// execStreamCommand is a streamed command that is ready to start.
type execStreamCommand struct{ cmd *exec.Cmd }

// prepareExecStream sets up spec's command in cmd.exe, which is also what
// OpenSSH on Windows uses by default. There are no terminals, and only the
// agent's own user.
func (s Server) prepareExecStream(spec transport.ExecStreamSpec) (*execStreamCommand, error) {
	if spec.User != "" {
		current, err := user.Current()
		if err != nil {
			return nil, fmt.Errorf("find out which user the agent runs as: %w", err)
		}
		_, name, _ := strings.Cut(current.Username, `\`)
		if !strings.EqualFold(spec.User, current.Username) && !strings.EqualFold(spec.User, name) {
			return nil, fmt.Errorf("the agent runs as %s; it cannot run commands as %s on Windows", current.Username, spec.User)
		}
	}
	return &execStreamCommand{cmd: windowsShellCommand(spec.Command)}, nil
}

func (c *execStreamCommand) run(channel ssh.Channel, requests <-chan *ssh.Request) error {
	cmd := c.cmd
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
	cmd.Stdout, cmd.Stderr = outW, errW // see forwardedOutput
	err = cmd.Start()
	_ = outW.Close()
	_ = errW.Close()
	if err != nil {
		return err
	}
	job, _ := newExecJob(cmd) // nil when unavailable: killExecTree falls back to taskkill
	if job != nil {
		defer job.close()
	}
	go func() {
		_, _ = io.Copy(stdin, channel)
		_ = stdin.Close()
	}()
	stdout := forwardOutput(channel, outR)
	stderr := forwardOutput(channel.Stderr(), errR)
	exited, watched := make(chan struct{}), make(chan struct{})
	go func() {
		for {
			select {
			case req, ok := <-requests:
				if !ok { // the client is gone
					killExecTree(cmd, job)
					close(watched)
					return
				}
				replyExecRequest(req, false)
			case <-exited:
				close(watched)
				go ssh.DiscardRequests(requests)
				return
			}
		}
	}()
	err = cmd.Wait()
	close(exited)
	<-watched // the job must outlive killExecTree
	stdout.drain()
	stderr.drain()
	code := cmd.ProcessState.ExitCode()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) && code == 0 {
			code = 255 // its result is not known
		}
	}
	sendExecStatus(channel, code)
	_ = channel.CloseWrite()
	return nil
}

// hasInput would say whether there is something to read in f. It is not asked for
// here: waitDrained then goes by how long a read lasts alone.
func hasInput(*os.File) bool { return false }

// sendExecStatus tells the client the command's exit code.
func sendExecStatus(channel ssh.Channel, code int) {
	status := uint32(255)
	if code >= 0 {
		status = uint32(code) // #nosec G115 -- not negative, and an exit code
	}
	_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
}
