// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/appsock"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/webui"
)

// runEndpoint runs the endpoint of app as the daemon would. stop ends it and
// waits.
func runEndpoint(t *testing.T, app *core.App, build func(context.Context, *core.App) (*API, func(), error)) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); Endpoint{Build: build}.Run(ctx, app) }()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	return stop
}

func buildPlain(t *testing.T, built *atomic.Int32) func(context.Context, *core.App) (*API, func(), error) {
	return func(ctx context.Context, daemon *core.App) (*API, func(), error) {
		built.Add(1)
		view, err := daemon.LocalView(core.AppAuditSource)
		if err != nil {
			return nil, nil, err
		}
		web, err := webui.New(view)
		if err != nil {
			t.Error(err)
		}
		return New(ctx, Options{App: view, Web: web}), func() { _ = view.Close() }, nil
	}
}

// awaitInfo waits until the endpoint recorded what ok accepts.
func awaitInfo(t *testing.T, configDir string, ok func(appsock.Info) bool) appsock.Info {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		info, err := appsock.ReadInfo(configDir)
		if err == nil && info.PID == os.Getpid() && ok(info) {
			return info
		}
		if time.Now().After(deadline) {
			t.Fatalf("the endpoint recorded %+v, %v", info, err)
		}
	}
}

func serving1(info appsock.Info) bool { return info.Socket != "" }

func hello(t *testing.T, socket string) int {
	t.Helper()
	resp, err := appsock.Client(socket).Get("http://fleet/api/app/hello")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func TestEndpointIsBuiltOnTheFirstRequest(t *testing.T) {
	t.Parallel()
	app := newController(t)
	var built atomic.Int32
	stop := runEndpoint(t, app, buildPlain(t, &built))
	info := awaitInfo(t, app.ConfigDir, serving1)
	if built.Load() != 0 {
		t.Error("the API was built although nobody asked for it")
	}
	for range 2 {
		if code := hello(t, info.Socket); code != http.StatusOK {
			t.Fatalf("hello: %d", code)
		}
	}
	if built.Load() != 1 {
		t.Errorf("the API was built %d times", built.Load())
	}

	// An open event stream does not hold the daemon up when it stops.
	resp, err := appsock.Client(info.Socket).Get("http://fleet/api/app/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	began := time.Now()
	stop()
	if took := time.Since(began); took > endpointRequestGrace {
		t.Errorf("stopping took %s", took)
	}
	for _, path := range []string{info.Socket, appsock.InfoPath(app.ConfigDir)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is left: %v", path, err)
		}
	}
}

func TestEndpointFollowsTheSetting(t *testing.T) {
	t.Parallel()
	app := newController(t)
	set := func(on bool) {
		t.Helper()
		if _, err := core.ModifyConfig(app.ConfigDir, func(cfg *core.Config) error { cfg.App.Enabled = &on; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	var built atomic.Int32
	runEndpoint(t, app, buildPlain(t, &built))
	info := awaitInfo(t, app.ConfigDir, serving1)
	set(false)
	awaitInfo(t, app.ConfigDir, func(i appsock.Info) bool { return i.Socket == "" && i.Error == "" })
	if _, err := os.Lstat(info.Socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the socket is left: %v", err)
	}
	set(true)
	info = awaitInfo(t, app.ConfigDir, serving1)
	if code := hello(t, info.Socket); code != http.StatusOK {
		t.Errorf("hello after it was turned on again: %d", code)
	}

	// A cleaner of old files may take the socket away.
	if err := os.Remove(info.Socket); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if conn, err := appsock.Dial(t.Context(), info.Socket); err == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the socket did not come back")
		}
	}
}

func TestEndpointThatCannotServeSaysWhy(t *testing.T) {
	t.Parallel()
	app := newController(t)
	fails := func(context.Context, *core.App) (*API, func(), error) { return nil, nil, errors.New("broken") }
	runEndpoint(t, app, fails)
	info := awaitInfo(t, app.ConfigDir, serving1)
	if code := hello(t, info.Socket); code != http.StatusInternalServerError {
		t.Errorf("hello: %d", code)
	}

	scoped := newController(t)
	scoped.SetActingOperator("token:ci")
	runEndpoint(t, scoped, fails)
	info = awaitInfo(t, scoped.ConfigDir, func(i appsock.Info) bool { return i.Error != "" })
	if info.Socket != "" || !strings.Contains(info.Error, "token") {
		t.Errorf("a daemon with a token recorded %+v", info)
	}
}
