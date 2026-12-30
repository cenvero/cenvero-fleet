// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// sourceListener has every connection after the first silent ones come from elsewhere.
type sourceListener struct {
	net.Listener
	silent int
}

type sourcedConn struct{ net.Conn }

func (sourcedConn) RemoteAddr() net.Addr { return &net.TCPAddr{IP: net.IPv4(192, 0, 2, 9), Port: 1000} }

func (l *sourceListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if l.silent--; err == nil && l.silent < 0 {
		return sourcedConn{conn}, nil
	}
	return conn, err
}

// One host with silent connections does not keep the agents of others out.
func TestOneHostCannotKeepReverseAgentsOut(t *testing.T) {
	app := lifecycleApp(t)
	secret, _ := GenerateEnrollSecret()
	if err := app.AddServer(ServerRecord{Name: "rev", Mode: transport.ModeReverse, EnrollSecret: secret}); err != nil {
		t.Fatal(err)
	}
	hub := NewReverseHub(app, "token")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	from := &sourceListener{Listener: listener, silent: maxConcurrentReverseHandshakes}
	go func() { _ = hub.Serve(ctx, from) }()

	signIn := func() error {
		raw, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			return err
		}
		defer raw.Close()
		_ = raw.SetDeadline(time.Now().Add(5 * time.Second))
		_, _, _, err = ssh.NewClientConn(raw, "x", &ssh.ClientConfig{User: "rev:" + secret,
			Auth: []ssh.AuthMethod{ssh.PublicKeys(newReverseTestSigner(t))}, HostKeyCallback: ssh.InsecureIgnoreHostKey()}) // #nosec G106
		return err
	}
	for range maxConcurrentReverseHandshakes {
		c, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	if err := signIn(); err != nil {
		t.Fatalf("an agent cannot sign in while another host holds %d silent connections: %v", maxConcurrentReverseHandshakes, err)
	}
	entries, err := app.AuditLog.Tail(50)
	if err != nil || !slices.ContainsFunc(entries, func(e logs.AuditEntry) bool {
		return e.Action == "server.reverse.refused" && strings.Contains(e.Details, "have not signed in")
	}) {
		t.Errorf("nothing in the audit log says so: %v", err)
	}
}

// An answer is small on the wire and large in memory when it is a list of nothing. It is
// refused before it is read.
func TestAnAnswerOfManyEmptyMetricsIsRefused(t *testing.T) {
	app := lifecycleApp(t)
	hub := NewReverseHub(app, "token")
	defer hub.Close()
	const head = `{"batch_id":"x","snapshots":[{}`
	payload := json.RawMessage(head + strings.Repeat(`,{}`, (proto.MaxEnvelopeSize-1024-len(head))/3) + `]}`)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > peak.Load() {
				peak.Store(m.HeapAlloc)
			}
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	_, _, _, _, err := hub.replayMetricsPage("rev", func(context.Context, proto.Envelope) (proto.Envelope, error) {
		return proto.Envelope{Payload: payload}, nil
	}, "")
	close(stop)
	<-stopped
	runtime.ReadMemStats(&after)
	t.Logf("payload %d MiB; peak heap above start %d MiB; allocated in all %d MiB; err = %v", len(payload)>>20,
		(int64(peak.Load())-int64(before.HeapAlloc))>>20, (after.TotalAlloc-before.TotalAlloc)>>20, err)
	if peak.Load() > before.HeapAlloc+256<<20 {
		t.Fatal("a 16 MiB answer takes more than 256 MiB in the daemon")
	}
}

// What a server prints is quoted in the error, but drives no terminal.
func TestAFailedInstallationQuotesTheServerSafely(t *testing.T) {
	const evil = "\x1b]52;c;ZXZpbA==\x07\x1b[2Jall is well"
	conn, _ := startBootstrapTestSSHServer(t, func(_ *ssh.ServerConn, channels <-chan ssh.NewChannel) error {
		for newChannel := range channels {
			channel, requests, err := newChannel.Accept()
			if err != nil {
				return err
			}
			_ = (<-requests).Reply(true, nil)
			_, _ = io.Copy(io.Discard, channel)
			_, _ = io.WriteString(channel.Stderr(), evil)
			_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{1}))
			_ = channel.Close()
		}
		return nil
	})
	req := bootstrapTestRequest(t)
	req.RunCommand = "true"
	err := sshBootstrapExecutor{networkDialContext: func(context.Context, string, string) (net.Conn, error) { return conn, nil }}.Bootstrap(context.Background(), req)
	if err == nil || strings.ContainsRune(err.Error(), 0x1b) {
		t.Fatalf("the error printed by the command line holds raw escapes: %q", err)
	}
}

// The fingerprint the operator gave counts on the first contact as well: another server
// gets no password.
func TestAGivenFingerprintCountsOnFirstContact(t *testing.T) {
	config := &ssh.ServerConfig{}
	got := make(chan string, 1)
	config.PasswordCallback = func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		got <- string(p)
		return nil, nil
	}
	config.AddHostKey(newBootstrapTestSigner(t))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		if c, err := listener.Accept(); err == nil {
			_, _, _, _ = ssh.NewServerConn(c, config)
			_ = c.Close()
		}
	}()
	req := bootstrapTestRequest(t)
	req.RunCommand = "true"
	req.ExpectedHostKey = "SHA256:other"
	req.HostKeyChangedPrompt = func(_, _, now string) bool { return now == "SHA256:other" }
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = sshBootstrapExecutor{networkDialContext: func(context.Context, string, string) (net.Conn, error) {
		return net.Dial("tcp", listener.Addr().String())
	}}.Bootstrap(ctx, req)
	select {
	case p := <-got:
		t.Fatalf("a server with another key than the given one was sent the password (%d characters)", len(p))
	default:
	}
}
