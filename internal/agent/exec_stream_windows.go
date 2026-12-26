// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package agent

import (
	"errors"
	"fmt"
	"io"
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
	cmd.Stdout, cmd.Stderr = channel, channel.Stderr()
	cmd.WaitDelay = execWaitDelay
	if err := cmd.Start(); err != nil {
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
	code := cmd.ProcessState.ExitCode()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) && !errors.Is(err, exec.ErrWaitDelay) && code == 0 {
			code = 255 // the output could not all be delivered
		}
	}
	sendExecStatus(channel, code)
	_ = channel.CloseWrite()
	return nil
}

// sendExecStatus tells the client the command's exit code.
func sendExecStatus(channel ssh.Channel, code int) {
	status := uint32(255)
	if code >= 0 {
		status = uint32(code) // #nosec G115 -- not negative, and an exit code
	}
	_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
}
