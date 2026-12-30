// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package appfeatures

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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/appsock"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/webui"
	"github.com/cenvero/fleet/pkg/proto"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "undo-edit" { // the test binary stands in for the agent
		if agent.NewRootCommand().Execute() != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	_, cleanup, err := testutil.IsolateUserEnvironment()
	if err != nil {
		fmt.Fprintln(os.Stderr, "isolate the test environment:", err)
		os.Exit(1)
	}
	code := m.Run()
	cleanup()
	os.Exit(code)
}

type m = map[string]any

// daemon is the app's API of a controller in a temporary folder, behind a real
// socket. Its servers are played by answer.
type daemon struct {
	t      *testing.T
	core   *core.App
	api    *appapi.API
	client *http.Client
	stop   func()

	mu     sync.Mutex
	answer func(ctx context.Context, server, command string) (proto.ExecResult, error)
	agent  func(server string, env proto.Envelope) (proto.Envelope, error) // everything but commands
}

func newController(t *testing.T) *core.App {
	t.Helper()
	dir := filepath.Join(shortDir(t), "c")
	if _, err := core.Initialize(core.InitOptions{ConfigDir: dir, Alias: "fleet", DefaultMode: transport.ModeReverse,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly}); err != nil {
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

// shortDir is a folder whose path leaves room for a socket.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ff")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func newDaemon(t *testing.T) *daemon {
	t.Helper()
	return startDaemon(t, newController(t))
}

// startDaemon starts a daemon on a controller; the one before must have ended.
func startDaemon(t *testing.T, app *core.App) *daemon {
	t.Helper()
	d := &daemon{t: t, core: app}
	app.ReverseRPCContext = func(ctx context.Context, server string, env proto.Envelope) (proto.Envelope, error) {
		d.mu.Lock()
		answer, agent := d.answer, d.agent
		d.mu.Unlock()
		if env.Action != "shell.exec" && agent != nil {
			return agent(server, env)
		}
		if env.Action == proto.ActionFileLook && answer != nil { // as an agent of v2.7
			return proto.Envelope{Error: &proto.Error{Code: "unsupported_action", Message: env.Action}}, nil
		}
		if env.Action != "shell.exec" || answer == nil {
			return proto.Envelope{}, transport.NotSent(errors.New("connection refused"))
		}
		p, err := proto.DecodePayload[proto.ExecPayload](env.Payload)
		if err != nil {
			return proto.Envelope{}, err
		}
		result, err := answer(ctx, server, p.Command)
		return proto.Envelope{Payload: result}, err
	}
	view, err := app.LocalView(core.AppAuditSource)
	if err != nil {
		t.Fatal(err)
	}
	web, err := webui.New(view)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.api = appapi.New(ctx, appapi.Options{App: view, Web: web, StartedAt: time.Now(), Extensions: Extensions(func(string) {}),
		Command: func(context.Context, []string) (*exec.Cmd, error) { return nil, errors.New("no commands in this test") },
		Journal: func(context.Context, *core.App, string, string, string, int, io.Writer) error {
			return errors.New("no journal")
		},
		Policy: func(dir, command string) error { return core.CheckCommandPolicy(dir, false, command) }})
	listener, err := appsock.Listen(shortDir(t))
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: d.api.Handler(), ConnContext: webui.AppConnContext, ReadHeaderTimeout: time.Minute}
	go func() { _ = server.Serve(listener) }()
	d.client = appsock.Client(listener.Path())
	d.stop = sync.OnceFunc(func() {
		cancel()
		_ = server.Close()
		d.api.Close(20 * time.Second)
		_ = view.Close()
	})
	t.Cleanup(d.stop)
	return d
}

func (d *daemon) server(name string, change ...func(*core.ServerRecord)) {
	d.t.Helper()
	record := core.ServerRecord{Name: name, Mode: transport.ModeReverse, Observed: core.ServerObservation{OS: "linux"}}
	for _, c := range change {
		c(&record)
	}
	if err := d.core.SaveServer(record); err != nil {
		d.t.Fatal(err)
	}
}

// play sets who answers for the servers.
func (d *daemon) play(answer func(ctx context.Context, server, command string) (proto.ExecResult, error)) {
	d.mu.Lock()
	d.answer = answer
	d.mu.Unlock()
}

// rule sets the command policy: one that deny or ask returns, or none.
func (d *daemon) rule(set func(*core.CmdPolicyStore) error) {
	d.t.Helper()
	store, err := core.NewCmdPolicyStore(d.core.ConfigDir)
	if err == nil {
		err = errors.Join(store.SetDenyPatterns(nil), store.SetConfirmPatterns(nil))
	}
	if err == nil && set != nil {
		err = set(store)
	}
	if err != nil {
		d.t.Fatal(err)
	}
}

func (d *daemon) send(method, path string, body any) (int, m) {
	d.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			d.t.Fatal(err)
		}
		reader = strings.NewReader(string(data))
	}
	req, err := http.NewRequestWithContext(d.t.Context(), method, "http://fleet/api/app/"+path, reader)
	if err != nil {
		d.t.Fatal(err)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		d.t.Fatal(err)
	}
	var out m
	if err := json.Unmarshal(data, &out); err != nil {
		d.t.Fatalf("%s %s: %v in %s", method, path, err, data)
	}
	if strings.Contains(string(data), ":null") {
		d.t.Errorf("%s %s answers null: %s", method, path, data)
	}
	return resp.StatusCode, out
}

func (d *daemon) get(path string) m {
	d.t.Helper()
	code, out := d.send(http.MethodGet, path, nil)
	if code != http.StatusOK {
		d.t.Fatalf("GET %s: %d %v", path, code, out)
	}
	return out
}

func (d *daemon) post(path string, body any) m {
	d.t.Helper()
	code, out := d.send(http.MethodPost, path, body)
	if code != http.StatusOK {
		d.t.Fatalf("POST %s: %d %v", path, code, out)
	}
	return out
}

// refused sends a request, requires an error with that status and code, and
// returns it.
func (d *daemon) refused(method, path string, body any, status int, code string) m {
	d.t.Helper()
	got, out := d.send(method, path, body)
	e, _ := out["error"].(m)
	if got != status || e["code"] != code || e["message"] == "" {
		d.t.Errorf("%s %s: %d %v; want %d %s", method, path, got, out, status, code)
	}
	return e
}

// until reads path until the answer is right.
func (d *daemon) until(path string, right func(m) bool) m {
	d.t.Helper()
	// The race detector on a busy machine takes twenty times as long.
	for end := time.Now().Add(2 * time.Minute); ; time.Sleep(5 * time.Millisecond) {
		out := d.get(path)
		if right(out) {
			return out
		}
		if time.Now().After(end) {
			d.t.Fatalf("%s: %v", path, out)
		}
	}
}

type event struct {
	name string
	data m
}

// stream reads an event stream to its end, or until enough returns true.
func (d *daemon) stream(path string, enough func(event) bool) []event {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(d.t.Context(), time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://fleet/api/app/"+path, nil)
	if err != nil {
		d.t.Fatal(err)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		body, _ := io.ReadAll(resp.Body)
		d.t.Fatalf("%s: %d %s", path, resp.StatusCode, body)
	}
	var out []event
	lines := bufio.NewScanner(resp.Body)
	lines.Buffer(nil, 1<<20)
	name := ""
	for lines.Scan() {
		if text, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
			name = text
		} else if text, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
			e := event{name: name}
			if err := json.Unmarshal([]byte(text), &e.data); err != nil {
				d.t.Fatal(err)
			}
			if out = append(out, e); enough != nil && enough(e) {
				return out
			}
		}
	}
	if ctx.Err() != nil {
		d.t.Fatalf("%s did not end: %v", path, out)
	}
	return out
}

// list returns the objects under key.
func list(answer m, key string) []m {
	raw, _ := answer[key].([]any)
	out := make([]m, len(raw))
	for i, item := range raw {
		out[i], _ = item.(m)
	}
	return out
}

// deny and ask are command policies.
func deny(pattern string) func(*core.CmdPolicyStore) error {
	return func(store *core.CmdPolicyStore) error { return store.SetDenyPatterns([]string{pattern}) }
}

func ask(pattern string) func(*core.CmdPolicyStore) error {
	return func(store *core.CmdPolicyStore) error { return store.SetConfirmPatterns([]string{pattern}) }
}
