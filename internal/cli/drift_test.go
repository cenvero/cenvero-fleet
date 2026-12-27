// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/drift"
	"github.com/cenvero/fleet/pkg/proto"
)

// setupDrift has one server, web, whose agent runs commands in /bin/sh here
// and returns their output as a real one does: cut at 16 MiB and with each
// byte that is not UTF-8 as U+FFFD. down, when set, makes it unreachable.
// notified counts the drift notifications sent.
func setupDrift(t *testing.T) (dir string, down *atomic.Bool, notified *atomic.Int32) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sh")
	}
	down, notified = new(atomic.Bool), new(atomic.Int32)
	dir, _ = setupExecFanout(t, map[string]fakeExecBehavior{"web": {}}, nil)
	openAppHook = func(a *core.App) {
		a.ReverseRPCContext = func(ctx context.Context, _ string, env proto.Envelope) (proto.Envelope, error) {
			if down.Load() {
				return proto.Envelope{}, errors.New("agent is not connected")
			}
			if env.Action != "shell.exec" { // as every agent up to v2.7
				return proto.Envelope{Error: &proto.Error{Code: "unsupported_action", Message: env.Action}}, nil
			}
			p, err := proto.DecodePayload[proto.ExecPayload](env.Payload)
			if err != nil {
				return proto.Envelope{}, err
			}
			var stdout, stderr bytes.Buffer
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", p.Command)
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			res := proto.ExecResult{}
			if err := cmd.Run(); err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) {
					return proto.Envelope{}, err
				}
				res.ExitCode = exit.ExitCode()
			}
			text := stdout.Bytes()
			cut := ""
			if len(text) > drift.MaxText {
				text, cut = text[:drift.MaxText], "\n"+drift.CutText
			}
			res.Stdout, res.Stderr = string([]rune(string(text)))+cut, stderr.String()
			return proto.Envelope{Payload: res}, nil
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { notified.Add(1) }))
	t.Cleanup(srv.Close)
	if err := core.NewNotifyStore(dir).Add(core.NotifyTarget{Kind: core.NotifyKindWebhook, URL: srv.URL, Events: []string{core.NotifyEventDrift}, AllowInternal: true}); err != nil {
		t.Fatal(err)
	}
	return dir, down, notified
}

func captureDrift(t *testing.T, dir string, paths ...string) {
	t.Helper()
	if r := runExecFleet(t, dir, "drift", "capture", "web", "--paths", strings.Join(paths, ",")); r.err != nil {
		t.Fatalf("capture: %v\n%s", r.err, r.combined)
	}
}

// FND-0603: a server that cannot be reached is not drift.
func TestDriftOnAnUnreachableServerIsNotDrift(t *testing.T) {
	dir, down, notified := setupDrift(t)
	files := t.TempDir()
	a, b := filepath.Join(files, "a.conf"), filepath.Join(files, "b.conf")
	mustWrite(t, a, "one\n", 0o600)
	mustWrite(t, b, "two\n", 0o600)
	captureDrift(t, dir, a, b)

	down.Store(true)
	r := runExecFleet(t, dir, "drift", "web")
	if r.err == nil || r.exitCode != 2 || errors.Is(r.err, errDrift) {
		t.Fatalf("exit %d, err %v; want exit 2", r.exitCode, r.err)
	}
	if strings.Contains(r.combined, "missing") || strings.Contains(r.combined, "drift detected") || !strings.Contains(r.stderr, "agent is not connected") {
		t.Fatalf("output:\n%s", r.combined)
	}
	if n := notified.Load(); n != 0 {
		t.Fatalf("%d drift notifications for a server that is down", n)
	}

	down.Store(false)
	if r := runExecFleet(t, dir, "drift", "web"); r.err != nil || r.exitCode != -1 {
		t.Fatalf("no drift: exit %d, %v\n%s", r.exitCode, r.err, r.combined)
	}
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, b, "2\x1b[2J\n", 0o600)
	r = runExecFleet(t, dir, "drift", "web")
	if !errors.Is(r.err, errDrift) || r.exitCode != -1 {
		t.Fatalf("exit %d, err %v; want drift with cobra's exit 1", r.exitCode, r.err)
	}
	if !strings.Contains(r.stdout, "missing  "+a) || !strings.Contains(r.stdout, "CHANGED  "+b) || !strings.Contains(r.stdout, "- two") {
		t.Fatalf("output:\n%s", r.stdout)
	}
	if n := notified.Load(); n != 1 {
		t.Fatalf("%d drift notifications, want 1", n)
	}

	// Without a baseline there is nothing to compare: trouble, not drift.
	if r := runExecFleet(t, dir, "drift", "other"); r.exitCode != 2 {
		t.Fatalf("no baseline: exit %d, %v", r.exitCode, r.err)
	}
}

// FND-0604: a change that the received text cannot show is still drift.
func TestDriftSeesChangesTheReceivedTextHides(t *testing.T) {
	dir, _, _ := setupDrift(t)
	files := t.TempDir()
	latin, big := filepath.Join(files, "it's latin1.conf"), filepath.Join(files, "big.bin")
	mustWrite(t, latin, "name=caf\xe9\n", 0o600)
	body := bytes.Repeat([]byte("0123456789abcde\n"), (drift.MaxText+4096)/16)
	mustWrite(t, big, string(body), 0o600)
	captureDrift(t, dir, latin, big)
	if r := runExecFleet(t, dir, "drift", "web"); r.err != nil {
		t.Fatalf("nothing changed: %v\n%.2000s", r.err, r.combined)
	}

	mustWrite(t, latin, "name=caf\xe8\n", 0o600)
	body[len(body)-2] = 'X'
	mustWrite(t, big, string(body), 0o600)
	r := runExecFleet(t, dir, "drift", "web")
	if !errors.Is(r.err, errDrift) || !strings.Contains(r.stdout, "CHANGED  "+latin) || !strings.Contains(r.stdout, "CHANGED  "+big) {
		t.Fatalf("err = %v\n%.2000s", r.err, r.stdout)
	}
	if !strings.Contains(r.stdout, "sha256 differs") {
		t.Fatalf("a change with no diff to show is not explained:\n%.2000s", r.stdout)
	}
}

// Baselines of an older fleet hold the hash of the received text. They still
// work, and say so where they cannot see the whole file.
func TestDriftReadsOlderBaselines(t *testing.T) {
	dir, _, _ := setupDrift(t)
	files := t.TempDir()
	text, latin := filepath.Join(files, "a.conf"), filepath.Join(files, "b.conf")
	mustWrite(t, text, "one\n", 0o600)
	mustWrite(t, latin, "caf\xe9\n", 0o600)
	old := core.Baseline{Server: "web", Paths: map[string]core.BaselineEntry{}}
	for path, content := range map[string]string{text: "one\n", latin: "caf\uFFFD\n"} {
		old.Paths[path] = core.BaselineEntry{SHA256: core.HashContent(content), Content: content}
	}
	if err := core.NewBaselineStore(dir).Save(old); err != nil {
		t.Fatal(err)
	}
	r := runExecFleet(t, dir, "drift", "web")
	if r.err != nil || !strings.Contains(r.stdout, "unchanged  "+text+"\n") || !strings.Contains(r.stdout, "unchanged  "+latin+" (as far as this baseline can tell") {
		t.Fatalf("err = %v\n%s", r.err, r.stdout)
	}
	mustWrite(t, latin, "tea\xe9\n", 0o600)
	if r := runExecFleet(t, dir, "drift", "web"); !errors.Is(r.err, errDrift) || !strings.Contains(r.stdout, "CHANGED  "+latin) {
		t.Fatalf("err = %v\n%s", r.err, r.stdout)
	}
}

// Whose a file is and who may do what with it counts, and what Fleet could be led
// to is not looked at, which is no drift.
func TestDriftSaysWhatElseIsDifferent(t *testing.T) {
	dir, _, notified := setupDrift(t)
	files := t.TempDir()
	a, shared := filepath.Join(files, "a.conf"), filepath.Join(files, "shared")
	b := filepath.Join(shared, "b.conf")
	mustWrite(t, a, "one\n", 0o600)
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, b, "two\n", 0o600)
	r := runExecFleet(t, dir, "drift", "capture", "web", "--paths", a+","+b)
	if r.err != nil || !strings.Contains(r.stdout, "captured "+a+" (4 bytes, 0600, ") {
		t.Fatalf("%v\n%s", r.err, r.combined)
	}
	if err := os.Chmod(shared, 0o777); err != nil { // #nosec G302 -- what the test is about
		t.Fatal(err)
	}
	r = runExecFleet(t, dir, "drift", "web")
	if r.exitCode != 2 || errors.Is(r.err, errDrift) || !strings.Contains(r.stdout, "unchanged  "+a) || !strings.Contains(r.stdout, "unknown  "+b+" (") || !strings.Contains(r.stdout, "another user can change") || notified.Load() != 0 {
		t.Fatalf("exit %d, %v, %d notifications\n%s", r.exitCode, r.err, notified.Load(), r.combined)
	}
	if r := runExecFleet(t, dir, "drift", "capture", "web", "--paths", b); r.err == nil || !strings.Contains(r.err.Error(), "another user can change") {
		t.Errorf("%v", r.err)
	}
	if err := os.Chmod(a, 0o666); err != nil { // #nosec G302 -- what the test is about
		t.Fatal(err)
	}
	r = runExecFleet(t, dir, "drift", "web")
	if !errors.Is(r.err, errDrift) || !strings.Contains(r.stdout, "CHANGED  "+a+"\n  everybody may read it and write to it now\n  its group may read it and write to it now (0666, before 0600)\n") || strings.Contains(r.stdout, "sha256") {
		t.Fatalf("%v\n%s", r.err, r.stdout)
	}
	// An older baseline does not say, and that is said.
	old := core.Baseline{Server: "web", Paths: map[string]core.BaselineEntry{a: {Content: "one\n", SHA256: core.HashContent("one\n")}}}
	if err := core.NewBaselineStore(dir).Save(old); err != nil {
		t.Fatal(err)
	}
	if r := runExecFleet(t, dir, "drift", "web"); r.err != nil || !strings.Contains(r.stdout, "captured without owner and permissions, which are not compared then: 1;") {
		t.Errorf("%v\n%s", r.err, r.stdout)
	}
}
