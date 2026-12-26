// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/appsock"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/webui"
	"github.com/cenvero/fleet/pkg/proto"
)

func TestMain(m *testing.M) {
	_, cleanup, err := testutil.IsolateUserEnvironment()
	if err != nil {
		fmt.Fprintln(os.Stderr, "isolate the test environment:", err)
		os.Exit(1)
	}
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// shortDir is a folder whose path leaves room for a socket.
func shortDir(t *testing.T) string {
	t.Helper()
	base := ""
	if runtime.GOOS != "windows" {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "fp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func newController(t *testing.T) *core.App {
	t.Helper()
	dir := filepath.Join(shortDir(t), "c")
	if _, err := core.Initialize(core.InitOptions{
		ConfigDir: dir, Alias: "fleet", DefaultMode: transport.ModeReverse,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatal(err)
	}
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	app.Notifier = nil
	return app
}

// harness is the API of a controller in a temporary folder, behind a real
// socket. Servers are played by agent.
type harness struct {
	*API
	client *http.Client
	stop   context.CancelFunc
	daemon *core.App

	mu       sync.Mutex
	agent    func(server string, env proto.Envelope) (proto.Envelope, error)
	policy   func(command string) error
	commands [][]string // what was asked of Options.Command
}

func newHarness(t *testing.T, change ...func(*Options)) *harness {
	t.Helper()
	return newHarnessOn(t, newController(t), change...)
}

// newHarnessOn is a daemon that is started on a controller; one that ran on it
// before must have been ended with shutDown.
func newHarnessOn(t *testing.T, daemon *core.App, change ...func(*Options)) *harness {
	t.Helper()
	h := &harness{daemon: daemon}
	daemon.ReverseRPCContext = func(_ context.Context, server string, env proto.Envelope) (proto.Envelope, error) {
		h.mu.Lock()
		agent := h.agent
		h.mu.Unlock()
		if agent == nil {
			return proto.Envelope{}, errors.New("connection refused")
		}
		return agent(server, env)
	}
	view, err := daemon.LocalView(core.AppAuditSource)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = view.Close() })
	web, err := webui.New(view)
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{
		App: view, Web: web, StartedAt: time.Now(),
		Command: func(_ context.Context, args []string) (*exec.Cmd, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.commands = append(h.commands, args)
			return nil, errors.New("no commands in this test")
		},
		Policy: func(_, command string) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.policy == nil {
				return nil
			}
			return h.policy(command)
		},
		Journal: func(context.Context, *core.App, string, string, string, int, io.Writer) error {
			return errors.New("no journal in this test")
		},
	}
	for _, c := range change {
		c(&opts)
	}
	ctx, stop := context.WithCancel(t.Context())
	h.stop = stop
	h.API = New(ctx, opts)
	t.Cleanup(func() { stop(); h.Close(10 * time.Second) })
	listener, err := appsock.Listen(shortDir(t))
	if err != nil {
		t.Fatal(err)
	}
	s := serve(ctx, listener, h.Handler())
	t.Cleanup(func() { s.stop(0) })
	h.client = appsock.Client(listener.Path())
	return h
}

// shutDown ends the daemon as `fleet stop` does.
func (h *harness) shutDown() {
	h.stop()
	h.Close(10 * time.Second)
}

func (h *harness) addServer(t *testing.T, record core.ServerRecord) {
	t.Helper()
	if record.Mode == "" {
		record.Mode = transport.ModeReverse
	}
	if err := h.app.SaveServer(record); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) do(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = strings.NewReader(string(data))
	}
	req, err := http.NewRequestWithContext(t.Context(), method, "http://fleet"+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, data
}

// want sends a request, requires 200 and decodes the answer.
func want[T any](t *testing.T, h *harness, method, path string, body any) T {
	t.Helper()
	var out T
	code, data := h.do(t, method, path, body)
	if code != http.StatusOK {
		t.Fatalf("%s %s: %d %s", method, path, code, data)
	}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("%s %s: %v in %s", method, path, err, data)
	}
	return out
}

// refused sends a request and requires an error with that status and code.
func (h *harness) refused(t *testing.T, method, path string, body any, status int, code string) {
	t.Helper()
	got, data := h.do(t, method, path, body)
	var answer struct {
		Error webui.AppError `json:"error"`
	}
	if err := json.Unmarshal(data, &answer); err != nil || got != status || answer.Error.Code != code || answer.Error.Message == "" {
		t.Errorf("%s %s: %d %s; want %d %s", method, path, got, data, status, code)
	}
}

type sseEvent struct{ name, id, data string }

// stream opens an event stream. next returns its next event, and false once it
// has ended.
func (h *harness) stream(t *testing.T, path string) (next func() (sseEvent, bool)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://fleet"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s: %d %s", path, resp.StatusCode, body)
	}
	reader := bufio.NewReader(resp.Body)
	return func() (sseEvent, bool) {
		var e sseEvent
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				if ctx.Err() != nil {
					t.Fatal("the stream did not go on")
				}
				return e, false
			}
			name, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ": ")
			switch name {
			case "event":
				e.name = value
			case "id":
				e.id = value
			case "data":
				e.data = value
			case "":
				if e != (sseEvent{}) && value == "" {
					return e, true
				}
			}
		}
	}
}
