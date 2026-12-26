// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package execwire

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func serve(t *testing.T, run func(context.Context, Stdio) (int, error)) (client net.Conn, served <-chan error) {
	t.Helper()
	client, server := net.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := Serve(context.Background(), server, server, run)
		_ = server.Close()
		done <- err
	}()
	t.Cleanup(func() { _ = client.Close() })
	return client, done
}

func TestRoundTrip(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 5<<20/16) // more than the window
	client, _ := serve(t, func(_ context.Context, stdio Stdio) (int, error) {
		stdio.Started()
		_, _ = io.Copy(stdio.Stdout, stdio.Stdin)
		_, _ = io.WriteString(stdio.Stderr, "note")
		return 42, nil
	})
	var out, errOut bytes.Buffer
	started := false
	code, err := Run(client, client, Stdio{Stdin: bytes.NewReader(data), Stdout: &out, Stderr: &errOut, Started: func() { started = true }})
	if err != nil || code != 42 || !started || !bytes.Equal(out.Bytes(), data) || errOut.String() != "note" {
		t.Fatalf("code %d, err %v, started %v, %d bytes, %q", code, err, started, out.Len(), errOut.String())
	}
}

func TestErrors(t *testing.T) {
	client, _ := serve(t, func(context.Context, Stdio) (int, error) { return 0, &Error{Code: CodeRefused, Message: "no"} })
	_, err := Run(client, client, Stdio{Stdout: io.Discard, Stderr: io.Discard})
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != CodeRefused || !failure.RequestNotSent() || failure.Error() != "no" {
		t.Fatalf("%v", err)
	}
	client, server := net.Pipe()
	_ = server.Close()
	if _, err := Run(client, client, Stdio{Stdout: io.Discard, Stderr: io.Discard}); !errors.As(err, &failure) || failure.Code != CodeLost || failure.RequestNotSent() {
		t.Fatalf("a peer that went away: %v", err)
	}
}

// The serving side notices that its peer has gone even while the command does
// not read the input that is waiting for it.
func TestPeerGoneWhileInputWaits(t *testing.T) {
	begun, stopped := make(chan struct{}), make(chan struct{})
	client, _ := serve(t, func(ctx context.Context, _ Stdio) (int, error) {
		close(begun)
		<-ctx.Done()
		close(stopped)
		return 0, ctx.Err()
	})
	go func() {
		_, _ = Run(client, client, Stdio{Stdin: strings.NewReader(strings.Repeat("x", 4<<20)), Stdout: io.Discard, Stderr: io.Discard})
	}()
	<-begun
	time.Sleep(50 * time.Millisecond)
	_ = client.Close()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the command was not stopped")
	}
}

func TestOversizedMessage(t *testing.T) {
	r := receiver{r: bytes.NewReader([]byte{byte(kindStdout), 0xff, 0, 0, 0})}
	if _, _, err := r.next(); err == nil {
		t.Fatal("a message of 4 GiB was accepted")
	}
	// A peer that sends more than it was given credit for is cut off.
	in := newInput(func(uint32) {})
	if !in.add(make([]byte, inputWindow)) || in.add([]byte{1}) {
		t.Fatal("the input window is not enforced")
	}
}
