// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"bytes"
	"context"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// blockingCollector is a metrics.collect handler that runs until its context
// ends (or, when ignoreContext is set, until the test releases it).
type blockingCollector struct {
	started       chan struct{}
	stopped       chan struct{} // closed when Collect saw its context end
	release       chan struct{}
	ignoreContext bool
	once          sync.Once
}

func newBlockingCollector(ignoreContext bool) *blockingCollector {
	return &blockingCollector{started: make(chan struct{}), stopped: make(chan struct{}), release: make(chan struct{}), ignoreContext: ignoreContext}
}

func (c *blockingCollector) Collect(ctx context.Context) (proto.MetricsSnapshot, error) {
	c.once.Do(func() { close(c.started) })
	if c.ignoreContext {
		<-c.release
		return proto.MetricsSnapshot{}, nil
	}
	select {
	case <-ctx.Done():
		close(c.stopped)
		return proto.MetricsSnapshot{}, ctx.Err()
	case <-c.release:
		return proto.MetricsSnapshot{}, nil
	}
}

func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// FND-0223: request.cancel reaches a handler that is still running. Handlers
// used to run inline in the read loop with context.Background(), so the
// cancel was not even read until the handler returned by itself.
func TestRequestCancelStopsARunningHandler(t *testing.T) {
	collector := newBlockingCollector(false)
	controller, agent := newPipeRPCChannelPair()
	done := make(chan struct{})
	go func() {
		defer close(done)
		Server{MetricsCollector: collector}.serveRPC(agent)
	}()
	defer func() {
		close(collector.release) // first, so a handler the cancel missed returns
		_ = controller.Close()
		<-done
	}()

	if err := proto.Encode(controller, proto.Envelope{Type: proto.EnvelopeTypeRequest, RequestID: "collect-1", Action: "metrics.collect"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, collector.started, "the handler to start")
	if err := proto.Encode(controller, proto.Envelope{Type: proto.EnvelopeTypeEvent, Action: proto.ActionRequestCancel, Payload: proto.CancelRequestPayload{RequestID: "collect-1"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, collector.stopped, "request.cancel to reach the running handler")

	replies := make(chan proto.Envelope, 1)
	go func() {
		if reply, err := proto.Decode(controller); err == nil {
			replies <- reply
		}
	}()
	select {
	case reply := <-replies:
		if reply.RequestID != "collect-1" || reply.Error == nil {
			t.Fatalf("reply = %+v, want an error for collect-1", reply)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no reply to the cancelled request")
	}
}

// FND-0223: the channel closing (the controller gave up, the connection died)
// cancels the handler that is running on it.
func TestChannelCloseCancelsARunningHandler(t *testing.T) {
	collector := newBlockingCollector(false)
	defer close(collector.release)
	controller, agent := newPipeRPCChannelPair()
	done := make(chan struct{})
	go func() {
		defer close(done)
		Server{MetricsCollector: collector}.serveRPC(agent)
	}()

	if err := proto.Encode(controller, proto.Envelope{Type: proto.EnvelopeTypeRequest, RequestID: "collect-2", Action: "metrics.collect"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, collector.started, "the handler to start")
	_ = controller.Close()
	waitFor(t, collector.stopped, "the channel close to cancel the running handler")
	waitFor(t, done, "serveRPC to return")
}

// FND-0224: the controller's deadline is a time on the controller's clock.
// The agent applies the time it grants (deadline minus the envelope's
// timestamp, both on that clock) from the moment the request arrived, so an
// agent clock that is an hour ahead neither shortens nor expires it.
func TestRequestDeadlineIgnoresClockSkew(t *testing.T) {
	controllerNow := time.Now().Add(-time.Hour) // the agent runs an hour ahead
	request := proto.Envelope{
		Type:              proto.EnvelopeTypeRequest,
		Action:            "shell.exec",
		DeadlineUnixMilli: proto.DeadlineMillis(controllerNow.Add(30 * time.Second)),
	}
	// The timestamp travels on the wire.
	var wire bytes.Buffer
	request.Timestamp = controllerNow.UTC()
	if err := proto.Encode(&wire, request); err != nil {
		t.Fatal(err)
	}
	decoded, err := proto.Decode(&wire)
	if err != nil {
		t.Fatal(err)
	}
	if !decoded.Timestamp.Equal(request.Timestamp) {
		t.Fatalf("decoded timestamp %v, sent %v", decoded.Timestamp, request.Timestamp)
	}

	ctx, cancel := requestDeadlineContext(context.Background(), decoded)
	defer cancel()
	if err := ctx.Err(); err != nil {
		t.Fatalf("a 30s request from a controller an hour behind expired on arrival: %v", err)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("no deadline")
	}
	if remaining := time.Until(deadline); remaining < 28*time.Second || remaining > 31*time.Second {
		t.Fatalf("remaining time = %v, want about 30s", remaining)
	}

	// Without a timestamp the absolute deadline is kept.
	legacy := proto.Envelope{DeadlineUnixMilli: proto.DeadlineMillis(time.Now().Add(10 * time.Second))}
	ctx2, cancel2 := requestDeadlineContext(context.Background(), legacy)
	defer cancel2()
	if d, ok := ctx2.Deadline(); !ok || time.Until(d) > 11*time.Second || time.Until(d) < 8*time.Second {
		t.Fatalf("legacy deadline = %v, %v", d, ok)
	}
}

// FND-0194: a reverse session ends when its SSH connection dies, even while
// a handler that ignores cancellation is still running on its channel. It
// used to wait for that handler for ever, leaving the agent disconnected.
func TestReverseSessionEndsWhenConnectionDiesUnderAStuckHandler(t *testing.T) {
	dir := t.TempDir()
	hostKey := newTestHostSigner(t)
	agentConn, controllerConn := testutil.NewBufferedConnPair("127.0.0.1:55556", "127.0.0.1:9444")
	controllerReady := startFakeController(controllerConn, hostKey)
	opts := ReverseOptions{
		ControllerAddress:     "127.0.0.1:9444",
		ControllerFingerprint: ssh.FingerprintSHA256(hostKey.PublicKey()),
		ServerName:            "rev",
		KnownHostsPath:        filepath.Join(dir, "known_hosts"),
		NetworkDialContext: func(context.Context, string, string) (net.Conn, error) {
			return agentConn, nil
		},
	}
	collector := newBlockingCollector(true)
	defer close(collector.release)
	server := Server{Mode: transport.ModeReverse, HostKeyPath: filepath.Join(dir, "agent_key"), MetricsCollector: collector}

	ended := make(chan error, 1)
	go func() {
		_, err := runReverseSession(context.Background(), opts, server, nil, nil)
		ended <- err
	}()
	controller := <-controllerReady
	if controller == nil {
		t.Fatal("controller handshake failed")
	}
	var newChannel ssh.NewChannel
	select {
	case newChannel = <-controller.chans:
	case <-time.After(5 * time.Second):
		t.Fatal("the agent did not open its fleet-rpc channel")
	}
	ch, chReqs, err := newChannel.Accept()
	if err != nil {
		t.Fatal(err)
	}
	go ssh.DiscardRequests(chReqs)
	if err := proto.Encode(ch, proto.Envelope{Type: proto.EnvelopeTypeRequest, RequestID: "stuck", Action: "metrics.collect"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, collector.started, "the stuck handler to start")
	_ = controller.conn.Close()

	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("runReverseSession did not return after its connection died")
	}
}
