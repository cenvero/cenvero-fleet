// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"context"
	"io"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

type refusingConn struct{ ssh.Conn }

func (refusingConn) OpenChannel(string, []byte) (ssh.Channel, <-chan *ssh.Request, error) {
	return nil, nil, &ssh.OpenChannelError{Reason: ssh.Prohibited, Message: "\x1b[2J" + strings.Repeat("x", 200<<10)}
}

// The words of a refusal are the agent's: they drive no terminal and are bounded.
func TestARefusalIsQuotedSafely(t *testing.T) {
	_, err := RunExecStream(context.Background(), refusingConn{}, ExecStreamSpec{Command: "true"}, ExecStdio{Stdout: io.Discard, Stderr: io.Discard})
	if err == nil || strings.ContainsRune(err.Error(), 0x1b) || len(err.Error()) > 64<<10 {
		t.Fatalf("refusal of %d bytes with a raw escape = %v", len(err.Error()), strings.ContainsRune(err.Error(), 0x1b))
	}
}
