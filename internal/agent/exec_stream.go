// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"encoding/json"
	"time"

	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/transport"
	"golang.org/x/crypto/ssh"
)

// execStartTimeout is how long an accepted fleet-exec channel waits for the
// request that starts its command.
const execStartTimeout = 30 * time.Second

// serveExecStream serves one fleet-exec channel; see transport.ExecChannelType.
// accepted, when set, is called once the channel has been accepted. With noPTY
// the command runs without a terminal even if it asked for one, as it would
// with an SSH server that allows none.
func (s Server) serveExecStream(newChannel ssh.NewChannel, noPTY bool, accepted func()) {
	var spec transport.ExecStreamSpec
	if extra := newChannel.ExtraData(); len(extra) > transport.MaxExecStreamSpecBytes || json.Unmarshal(extra, &spec) != nil || spec.Command == "" {
		_ = newChannel.Reject(ssh.ConnectionFailed, "malformed exec request")
		return
	}
	spec.PTY = spec.PTY && !noPTY
	command, err := s.prepareExecStream(spec)
	if err != nil {
		_ = newChannel.Reject(ssh.Prohibited, err.Error())
		return
	}
	channel, requests, err := newChannel.Accept()
	if err != nil {
		return
	}
	defer channel.Close()
	if accepted != nil {
		accepted()
	}
	s.activity.add(1)
	defer s.activity.add(-1)

	timer := time.NewTimer(execStartTimeout)
	defer timer.Stop()
	for started := false; !started; {
		select {
		case req, ok := <-requests:
			if !ok {
				return // the client is gone; nothing ran
			}
			started = req.Type == transport.ExecStartRequest
			replyExecRequest(req, started)
		case <-timer.C:
			go ssh.DiscardRequests(requests)
			return
		}
	}
	if err := command.run(channel, requests); err != nil {
		go ssh.DiscardRequests(requests)
		message := safetext.Bound(err.Error(), 4096)
		_, _ = channel.SendRequest(transport.ExecErrorRequest, false, ssh.Marshal(transport.ExecStreamError{Message: message}))
	}
}

func replyExecRequest(req *ssh.Request, ok bool) {
	if req.WantReply {
		_ = req.Reply(ok, nil)
	}
}
