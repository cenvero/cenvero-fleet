// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/safetext"
	"golang.org/x/crypto/ssh"
)

// ExecChannelType is the channel that runs one command with streamed input
// and output.
//
//   - The channel-open data is an ExecStreamSpec as JSON. An agent that will
//     not run it (an unknown user, say) refuses the channel and says why.
//   - The client then sends ExecStartRequest. Only that starts the command, so
//     a client that never learned that the channel was accepted has run
//     nothing and may try again.
//   - Data on the channel is the command's input and output, extended data its
//     error output. The client's end of data is the end of the input.
//   - The agent ends with an "exit-status" request (128+N for a command killed
//     by signal N), or ExecErrorRequest if the command could not be started.
//   - A client that closes the channel first ends the command.
//
// Agents up to v2.7.0 refuse the channel type; see RunLegacyExecStream.
const ExecChannelType = "fleet-exec"

// ExecStartRequest and ExecErrorRequest are the requests on a fleet-exec
// channel; see ExecChannelType. ExecErrorRequest carries an ExecStreamError.
const (
	ExecStartRequest = "fleet-exec-start"
	ExecErrorRequest = "fleet-exec-error"
)

// ExecStreamError is the payload of an ExecErrorRequest.
type ExecStreamError struct{ Message string }

// MaxExecStreamSpecBytes bounds the channel-open data. A single argument of a
// Linux process, which is what the command becomes, is at most 128 KiB.
const MaxExecStreamSpecBytes = 192 << 10

// ExecStreamSpec says what to run on a fleet-exec channel.
type ExecStreamSpec struct {
	// Command is run by the user's login shell, as an SSH server does.
	Command string `json:"command"`
	// User to run it as; empty means the agent's own user. Another one needs
	// an agent that runs as root.
	User string `json:"user,omitempty"`
	// PTY gives the command a terminal, of Columns by Rows.
	PTY     bool   `json:"pty,omitempty"`
	Term    string `json:"term,omitempty"`
	Columns uint32 `json:"columns,omitempty"`
	Rows    uint32 `json:"rows,omitempty"`
}

// ExecStdio is the local end of a streamed command.
type ExecStdio struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// Started, when set, is called once the agent has accepted the command.
	Started func()
}

// ErrExecStreamUnsupported: the agent does not know the fleet-exec channel.
var ErrExecStreamUnsupported = errors.New("the agent does not support streamed commands")

// ErrExecStreamLost: the connection ended before the command's result came.
var ErrExecStreamLost = errors.New("the connection to the server was lost while the command was running")

// ExecRefusedError is the agent's reason for not running a command.
type ExecRefusedError struct{ Message string }

func (e *ExecRefusedError) Error() string { return e.Message }

// RequestNotSent reports that the command did not run.
func (e *ExecRefusedError) RequestNotSent() bool { return true }

// execCloseGrace is how long an abandoned command's channel is waited for.
const execCloseGrace = 5 * time.Second

// RunExecStream runs spec on the agent at the other end of conn and returns the
// command's exit code. The command is ended when ctx ends.
func RunExecStream(ctx context.Context, conn ssh.Conn, spec ExecStreamSpec, stdio ExecStdio) (int, error) {
	extra, err := json.Marshal(spec)
	if err != nil {
		return 0, NotSent(err)
	}
	if len(extra) > MaxExecStreamSpecBytes {
		return 0, &ExecRefusedError{Message: fmt.Sprintf("the command is too long (%d bytes)", len(spec.Command))}
	}
	channel, requests, err := OpenChannelTimeout(ctx, conn, ExecChannelType, extra, 0)
	if err != nil {
		var rejected *ssh.OpenChannelError
		if !errors.As(err, &rejected) {
			return 0, NotSent(err) // the command starts only on the request below
		}
		if rejected.Reason == ssh.UnknownChannelType {
			return 0, ErrExecStreamUnsupported
		}
		return 0, refusedExec(rejected.Message)
	}
	if _, err := channel.SendRequest(ExecStartRequest, false, nil); err != nil {
		_ = channel.Close()
		return 0, ErrExecStreamLost
	}
	return pumpExec(ctx, channel, &execInput{channel: channel}, requests, stdio, nil)
}

// execInput is the sending side of a channel. ssh.Channel does not allow a
// Write and a CloseWrite at the same time.
type execInput struct {
	mu      sync.Mutex
	channel ssh.Channel
	endless bool // never report the end of the input
}

func (in *execInput) Write(p []byte) (int, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.channel.Write(p)
}

func (in *execInput) end() {
	if in.endless {
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	_ = in.channel.CloseWrite()
}

// ChannelOutput reads an SSH channel, or its Stderr, to the end of what has
// arrived. The channel's own Read returns an error along with data as soon as the
// connection has broken, as it cannot ask for more any longer, and io.Copy stops
// there: up to 2 MiB that a slow reader had not got to were lost.
func ChannelOutput(r io.Reader) io.Reader { return channelOutput{r} }

type channelOutput struct{ from io.Reader }

func (c channelOutput) Read(p []byte) (int, error) {
	n, err := c.from.Read(p)
	if n > 0 {
		return n, nil // without any more data the error comes again
	}
	return n, err
}

// pumpExec connects stdio to a channel whose command has been started, and
// returns the command's exit code. interrupt, when set, is called before the
// channel is closed because ctx ended.
func pumpExec(ctx context.Context, channel ssh.Channel, input *execInput, requests <-chan *ssh.Request, stdio ExecStdio, interrupt func()) (int, error) {
	defer channel.Close()
	if stdio.Started != nil {
		stdio.Started()
	}
	var (
		code    int
		known   bool
		refused error
		output  sync.WaitGroup
	)
	result := make(chan struct{}, 1) // an exit code or a refusal has come
	closed := make(chan struct{})    // by the agent
	output.Add(2)
	go func() {
		defer close(closed)
		for req := range requests {
			switch req.Type {
			case "exit-status":
				var status struct{ Status uint32 }
				if ssh.Unmarshal(req.Payload, &status) == nil {
					code, known = int(status.Status), true
				}
			case ExecErrorRequest:
				var failure ExecStreamError
				_ = ssh.Unmarshal(req.Payload, &failure)
				refused = refusedExec(failure.Message)
			}
			if known || refused != nil {
				select {
				case result <- struct{}{}:
				default:
				}
			}
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}()
	// A copy whose writer failed goes on reading, or the agent, blocked on a
	// full window, could not send the exit status.
	drain := func(w io.Writer, r io.Reader) {
		defer output.Done()
		_, _ = io.Copy(w, ChannelOutput(r))
		_, _ = io.Copy(io.Discard, r)
	}
	go drain(stdio.Stdout, channel)
	go drain(stdio.Stderr, channel.Stderr())
	if stdio.Stdin != nil {
		// Not waited for: it may sit in a read that nothing ends.
		go func() {
			_, _ = io.Copy(input, stdio.Stdin)
			input.end()
		}()
	} else {
		input.end()
	}

	done := make(chan struct{})
	go func() {
		output.Wait()
		// Agents up to v2.7.0 wait for the client to close the channel first.
		select {
		case <-result:
		case <-closed:
		case <-time.After(execCloseGrace):
		}
		_ = channel.Close()
		<-closed
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		if interrupt != nil {
			interrupt()
		}
		_ = channel.Close()
		timer := time.NewTimer(execCloseGrace)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
		}
		return 0, ctx.Err()
	}
	switch {
	case refused != nil:
		return 0, refused
	case !known:
		return 0, ErrExecStreamLost
	}
	return code, nil
}

// RunLegacyExecStream runs spec through the shell channel of an agent up to
// v2.7.0, which has no fleet-exec channel. Such an agent
//
//   - runs everything as its own user, so any other is refused;
//   - reports a command killed by a signal as exit code 255;
//   - reports the end of a command without a terminal only once the command's
//     input has ended as well, and drops the last output of a command with a
//     terminal that it has not sent yet. So the command is wrapped: it says
//     itself, with a marker in its output, when it is done, and with a terminal
//     it then waits until the marker has arrived;
//   - does not end a command when the client goes away. One with a terminal is
//     sent a Ctrl-C.
//
// The channel does not exist on reverse-mode connections or Windows servers;
// the error is ErrExecStreamUnsupported there.
func RunLegacyExecStream(ctx context.Context, conn ssh.Conn, spec ExecStreamSpec, stdio ExecStdio) (int, error) {
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return 0, NotSent(err)
	}
	id := hex.EncodeToString(random)
	channel, requests, err := OpenChannelTimeout(ctx, conn, ShellChannelType, ssh.Marshal(struct{ ResumeID string }{id}), 0)
	if err != nil {
		var rejected *ssh.OpenChannelError
		switch {
		case !errors.As(err, &rejected):
			return 0, NotSent(err)
		case rejected.Reason == ssh.UnknownChannelType:
			return 0, ErrExecStreamUnsupported
		}
		return 0, refusedExec(rejected.Message)
	}
	refuse := func(err error) (int, error) {
		go ssh.DiscardRequests(requests)
		_ = channel.Close()
		return 0, err
	}
	if spec.PTY {
		ok, err := channel.SendRequest("pty-req", true, ssh.Marshal(struct {
			Term                         string
			Columns, Rows, Width, Height uint32
			Modes                        string
		}{Term: spec.Term, Columns: spec.Columns, Rows: spec.Rows}))
		if err != nil {
			return refuse(NotSent(err))
		}
		if !ok {
			return refuse(ErrExecStreamUnsupported)
		}
	}
	marker := "fleet-exec-end-" + id
	ok, err := channel.SendRequest("exec", true, ssh.Marshal(struct{ Command string }{legacyExecCommand(spec, marker)}))
	if err != nil {
		return refuse(ErrExecStreamLost)
	}
	if !ok {
		return refuse(ErrExecStreamUnsupported)
	}
	input := &execInput{channel: channel, endless: spec.PTY} // the marker is sent back later
	filter := &markerFilter{marker: []byte(marker)}
	defer filter.flush()
	var interrupt func()
	if spec.PTY {
		filter.w, filter.last = stdio.Stdout, true
		filter.found = func() { go func() { _, _ = io.WriteString(input, marker+"\n") }() }
		stdio.Stdout = filter
		interrupt = func() {
			go func() { _, _ = input.Write([]byte{3}) }()
			time.Sleep(100 * time.Millisecond) // the agent drops what it has not read when the channel closes
		}
	} else {
		filter.w, filter.found = stdio.Stderr, input.end
		stdio.Stderr = filter
	}
	return pumpExec(ctx, channel, input, requests, stdio, interrupt)
}

// legacyExecCommand wraps a command for RunLegacyExecStream: it runs only for
// the right user, and writes marker when it has ended.
func legacyExecCommand(spec ExecStreamSpec, marker string) string {
	var script strings.Builder
	if spec.PTY {
		// A Ctrl-C ends everything the command has started.
		script.WriteString(`trap 'trap - TERM; kill 0' INT; `)
	}
	if spec.User != "" {
		script.WriteString(`if [ "$(id -un)" != "$2" ]; then echo "the agent on this server is too old to run commands as another user than $(id -un), and $2 was asked for; update it with fleet update apply" >&2; s=255; else `)
	}
	script.WriteString(`(eval "$1"); s=$?; `)
	if spec.User != "" {
		script.WriteString(`fi; `)
	}
	if spec.PTY {
		script.WriteString(`printf %s "$3"; while read -r x; do [ "$x" = "$3" ] && break; done; `)
	} else {
		script.WriteString(`printf %s "$3" >&2; `)
	}
	script.WriteString(`exit $s`)
	words := []string{"/bin/sh", "-c", script.String(), "sh", spec.Command, spec.User, marker}
	for i, word := range words {
		if i != 0 {
			words[i] = "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
		}
	}
	return strings.Join(words, " ")
}

// markerFilter passes writes on without marker, and calls found when it has
// gone by.
type markerFilter struct {
	w      io.Writer
	marker []byte
	found  func()
	last   bool // nothing after marker belongs to the output
	mu     sync.Mutex
	held   []byte // the end of the output so far, which may begin marker
	seen   bool
}

func (f *markerFilter) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.seen {
		if f.last {
			return len(p), nil
		}
		return f.w.Write(p)
	}
	data := append(f.held, p...)
	f.held = nil
	if i := bytes.Index(data, f.marker); i >= 0 {
		f.seen = true
		rest := data[i+len(f.marker):]
		if f.last {
			rest = nil
		}
		data = append(data[:i:i], rest...)
		defer f.found()
	} else {
		keep := min(len(data), len(f.marker)-1)
		for keep > 0 && !bytes.HasPrefix(f.marker, data[len(data)-keep:]) {
			keep--
		}
		f.held = bytes.Clone(data[len(data)-keep:])
		data = data[:len(data)-keep]
	}
	if len(data) > 0 {
		if _, err := f.w.Write(data); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// flush writes what is still held back.
func (f *markerFilter) flush() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.held) > 0 {
		_, _ = f.w.Write(f.held)
		f.held = nil
	}
}

// maxRefusalText bounds what an agent says about a refusal.
const maxRefusalText = 2048

// refusedExec is an agent's refusal. Its words are the server's: nothing of them
// drives a terminal, and they do not go on for ever.
func refusedExec(message string) *ExecRefusedError {
	return &ExecRefusedError{Message: safetext.Bound(safetext.Terminal(safetext.Bound(message, maxRefusalText), true), maxRefusalText)}
}
