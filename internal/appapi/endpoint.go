// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/appsock"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/internal/webui"
)

const (
	// endpointCheckInterval is how often the endpoint looks whether it is
	// still switched on and its socket still there.
	endpointCheckInterval = 2 * time.Second
	// endpointRetryInterval is how long it waits after it could not open the
	// socket.
	endpointRetryInterval = 30 * time.Second
	// The daemon waits 5 seconds in all for its services to end.
	endpointRequestGrace = 1500 * time.Millisecond
	endpointStopGrace    = 3 * time.Second
)

// Endpoint serves the API for as long as the daemon runs, as one of the
// daemon's services (core.App.DaemonServices). Whatever goes wrong here is
// logged and recorded for `fleet app connect`; the daemon goes on.
type Endpoint struct {
	// Build makes the API, on the first request. release runs after it was
	// closed.
	Build func(ctx context.Context, daemon *core.App) (api *API, release func(), err error)
	// Wanted, when set, reports whether something has to go on before an app
	// connects: then the API is made at once.
	Wanted func(configDir string) bool
}

// Run serves until ctx ends.
func (e Endpoint) Run(ctx context.Context, daemon *core.App) {
	configDir := daemon.ConfigDir
	info := appsock.Info{PID: os.Getpid(), Version: version.Version, StartedAt: time.Now().UTC()}
	defer func() {
		if recorded, err := appsock.ReadInfo(configDir); err == nil && recorded.PID == info.PID {
			_ = os.Remove(appsock.InfoPath(configDir))
		}
	}()
	record := func(socket, problem string) {
		if problem != "" && problem != info.Error {
			logEndpoint("the apps cannot connect: %s", problem)
		}
		info.Socket, info.Error = socket, problem
		if err := appsock.WriteInfo(configDir, info); err != nil {
			logEndpoint("%v", err)
		}
	}
	if daemon.ActsForToken() {
		record("", "the fleet daemon was started with a token (--token or FLEET_TOKEN), and then it does not serve the apps")
		<-ctx.Done()
		return
	}

	api := &lazyAPI{ctx: ctx, daemon: daemon, build: e.Build, startedAt: info.StartedAt}
	defer api.close(endpointStopGrace)
	if e.Wanted != nil && endpointEnabled(configDir) && e.Wanted(configDir) {
		if _, err := api.get(); err != nil {
			logEndpoint("what goes on without an app could not be started: %v", err)
		}
	}
	var open *serving
	defer func() { open.stop(endpointRequestGrace) }()
	var retryAt time.Time
	tick := time.NewTicker(endpointCheckInterval)
	defer tick.Stop()
	for {
		enabled := endpointEnabled(configDir)
		switch {
		case open != nil && (!enabled || !open.healthy()):
			open.stop(0)
			open = nil
			record("", "")
			continue
		case open == nil && enabled && !time.Now().Before(retryAt):
			listener, err := appsock.Listen(configDir)
			if err != nil {
				record("", err.Error())
				retryAt = time.Now().Add(endpointRetryInterval)
				break
			}
			open = serve(ctx, listener, api)
			record(listener.Path(), "")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func logEndpoint(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "%s fleet daemon: app endpoint: "+format+"\n", append([]any{time.Now().UTC().Format(time.RFC3339)}, args...)...)
}

// endpointEnabled reads app.enabled as it is now. A config that cannot be read
// changes nothing about a daemon that runs: it counts as on.
func endpointEnabled(configDir string) bool {
	cfg, err := core.LoadConfigShared(core.ConfigPath(configDir))
	return err != nil || cfg.App.EndpointEnabled()
}

// serving is an open socket with its HTTP server.
type serving struct {
	listener *appsock.Listener
	server   *http.Server
	failed   chan struct{} // closed when the server gave up
}

func serve(ctx context.Context, listener *appsock.Listener, handler http.Handler) *serving {
	s := &serving{listener: listener, failed: make(chan struct{}), server: &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ConnContext:       webui.AppConnContext,
		// Requests end with the daemon, event streams first of all.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}}
	go func() {
		defer close(s.failed)
		if err := s.server.Serve(listener); !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			logEndpoint("stopped accepting connections: %v", err)
		}
	}()
	return s
}

func (s *serving) healthy() bool {
	select {
	case <-s.failed:
		return false
	default:
		return s.listener.InPlace()
	}
}

// stop closes the socket and gives requests in progress up to grace.
func (s *serving) stop(grace time.Duration) {
	if s == nil {
		return
	}
	_ = s.listener.Close()
	if grace > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), grace)
		defer cancel()
		_ = s.server.Shutdown(ctx)
	}
	_ = s.server.Close()
	<-s.failed
}

// lazyAPI builds the API on the first request.
type lazyAPI struct {
	ctx       context.Context
	daemon    *core.App
	build     func(ctx context.Context, daemon *core.App) (*API, func(), error)
	startedAt time.Time

	mu      sync.Mutex
	api     *API
	release func()
}

func (l *lazyAPI) get() (*API, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.api != nil {
		return l.api, nil
	}
	if err := l.ctx.Err(); err != nil {
		return nil, err
	}
	api, release, err := l.build(l.ctx, l.daemon)
	if err != nil {
		return nil, err
	}
	api.opts.StartedAt = l.startedAt
	l.api, l.release = api, release
	return api, nil
}

func (l *lazyAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	api, err := l.get()
	if err != nil {
		logEndpoint("cannot serve a request: %v", err)
		WriteError(w, http.StatusInternalServerError, "internal", "the fleet daemon cannot serve this: "+err.Error(), "")
		return
	}
	api.Handler().ServeHTTP(w, r)
}

func (l *lazyAPI) close(grace time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.api == nil {
		return
	}
	l.api.Close(grace)
	if l.release != nil {
		l.release()
	}
}
