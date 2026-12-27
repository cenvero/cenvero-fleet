// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// breakingConn takes nothing any more once it is broken. A little later its other
// side is gone too.
type breakingConn struct {
	net.Conn
	broken atomic.Bool
	end    func()
}

func (c *breakingConn) Write(p []byte) (int, error) {
	if c.broken.Load() {
		time.AfterFunc(100*time.Millisecond, c.end)
		return 0, errors.New("broken pipe")
	}
	return c.Conn.Write(p)
}

// gatedWriter is a reader of the output that begins once begin is closed. It does
// not embed the buffer: io.Copy would fill that itself.
type gatedWriter struct {
	got   bytes.Buffer
	begin chan struct{}
}

func (w *gatedWriter) Write(p []byte) (int, error) {
	<-w.begin
	return w.got.Write(p)
}

// All output of a command and its exit code have arrived when the connection
// breaks. Whoever has not read it yet still gets all of it.
func TestOutputThatHasArrivedOutlivesTheConnection(t *testing.T) {
	const size = 1500 << 10 // less than the window, so that all of it arrives
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	arrived := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		config := &ssh.ServerConfig{NoClientAuth: true}
		config.AddHostKey(signer)
		_, channels, requests, err := ssh.NewServerConn(conn, config)
		if err != nil {
			return
		}
		go ssh.DiscardRequests(requests)
		for opened := range channels {
			channel, requests, err := opened.Accept()
			if err != nil {
				return
			}
			go ssh.DiscardRequests(requests)
			_, _ = channel.Write(bytes.Repeat([]byte("x"), size))
			_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{4}))
			if _, err := channel.SendRequest("anything", true, nil); err == nil { // the answer comes after all that
				close(arrived)
			}
		}
	}()
	tcp, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn := &breakingConn{Conn: tcp, end: func() { _ = tcp.Close() }}
	client, channels, requests, err := ssh.NewClientConn(conn, "test", &ssh.ClientConfig{HostKeyCallback: ssh.FixedHostKey(signer.PublicKey()), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	go ssh.DiscardRequests(requests)
	go func() {
		for range channels {
			continue
		}
	}()
	out := &gatedWriter{begin: make(chan struct{})}
	go func() {
		select {
		case <-arrived:
		case <-time.After(20 * time.Second):
		}
		conn.broken.Store(true)
		close(out.begin)
	}()
	code, err := RunExecStream(t.Context(), client, ExecStreamSpec{Command: "x"}, ExecStdio{Stdout: out, Stderr: &bytes.Buffer{}})
	if err != nil || code != 4 {
		t.Errorf("exit code %d, %v", code, err)
	}
	if out.got.Len() != size {
		t.Errorf("%d of %d bytes", out.got.Len(), size)
	}
}
