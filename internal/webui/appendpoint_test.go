// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/appsock"
	"github.com/cenvero/fleet/internal/core"
)

// serveApp serves s's AppHandler on a real socket and returns a client for it.
func serveApp(t *testing.T, s *Server) *http.Client {
	t.Helper()
	base := ""
	if runtime.GOOS != "windows" {
		base = "/tmp" // t.TempDir() is too long for a socket on macOS
	}
	dir, err := os.MkdirTemp(base, "fw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	l, err := appsock.Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: s.AppHandler(nil), ConnContext: AppConnContext, ReadHeaderTimeout: time.Minute}
	go func() { _ = server.Serve(l) }()
	t.Cleanup(func() { _ = server.Close() })
	return appsock.Client(l.Path())
}

func appDo(t *testing.T, client *http.Client, method, path string, header http.Header, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "http://fleet"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range header {
		req.Header[name] = values
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(data)
}

func appError(t *testing.T, body string) AppError {
	t.Helper()
	var answer struct {
		Error AppError `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil || answer.Error.Code == "" || answer.Error.Message == "" {
		t.Fatalf("not an error in the app's form (%v): %s", err, body)
	}
	return answer.Error
}

func TestTheAppNeedsNoToken(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	client := serveApp(t, s)
	if code, body := appDo(t, client, "GET", "/api/servers", nil, ""); code != http.StatusOK || !strings.Contains(body, `"local"`) {
		t.Fatalf("GET: %d %s", code, body)
	}
	dir := t.TempDir()
	q := url.Values{"dir": {dir}, "name": {"new"}}
	if code, body := appDo(t, client, "POST", "/api/mkdir?"+q.Encode(), nil, ""); code != http.StatusOK {
		t.Fatalf("POST: %d %s", code, body)
	}
	if info, err := os.Stat(filepath.Join(dir, "new")); err != nil || !info.IsDir() {
		t.Fatalf("no folder was made: %v", err)
	}
}

// The mark that lets a request skip the token comes from the type of its
// connection. This tries to get it over TCP in every way a client, or a
// mistake in the wiring, could.
func TestATCPRequestCannotPassForTheApp(t *testing.T) {
	t.Parallel()
	s, console := newTestServer(t)
	forged := http.Header{
		"X-Fleet-App": {"1"}, "X-Forwarded-For": {"unix"}, "Forwarded": {"proto=unix"}, "Host": {"fleet"},
		"Origin": {console.URL}, "Sec-Fetch-Site": {"same-origin"},
	}
	for _, path := range []string{"/api/servers", "/api/list", "/api/overview", "/api/runs", "/api/term"} {
		if code, body := appDo(t, tcpClient(console.URL), "GET", path, forged, ""); code != http.StatusUnauthorized && code != http.StatusForbidden {
			t.Errorf("the console answered GET %s without a token: %d %s", path, code, body)
		}
	}
	if s.httpServer().ConnContext != nil {
		t.Error("the console's server marks connections")
	}

	// The console's routes and the app's handler, each on a TCP listener whose
	// server has the app endpoint's ConnContext.
	for name, handler := range map[string]http.Handler{"console routes": s.routes(), "app handler": s.AppHandler(nil)} {
		wrong := httptest.NewUnstartedServer(handler)
		wrong.Config.ConnContext = AppConnContext
		wrong.Start()
		t.Cleanup(wrong.Close)
		for _, header := range []http.Header{nil, forged} {
			if code, body := appDo(t, tcpClient(wrong.URL), "GET", "/api/servers", header, ""); code != http.StatusUnauthorized && code != http.StatusForbidden {
				t.Errorf("%s over TCP answered: %d %s", name, code, body)
			}
		}
	}
	// Not even with the token: the app's handler is for the socket alone.
	app := httptest.NewUnstartedServer(s.AppHandler(nil))
	app.Config.ConnContext = AppConnContext
	app.Start()
	t.Cleanup(app.Close)
	if code, _ := appDo(t, tcpClient(app.URL), "GET", "/api/servers", http.Header{"X-Fleet-Token": {s.Token()}}, ""); code != http.StatusForbidden {
		t.Errorf("the app's handler over TCP with the token: %d", code)
	}
	// A Unix connection that appsock did not accept is not marked either.
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if ctx := AppConnContext(t.Context(), a); ctx.Value(appConnKey{}) != nil {
		t.Error("a pipe was marked")
	}
	if ctx := AppConnContext(t.Context(), &net.UnixConn{}); ctx.Value(appConnKey{}) != nil {
		t.Error("a plain Unix connection was marked")
	}
}

// tcpClient sends every request to base, whatever host its URL names.
func tcpClient(base string) *http.Client {
	u, _ := url.Parse(base)
	return &http.Client{Transport: rewriteHost{u.Host}}
}

type rewriteHost struct{ host string }

func (h rewriteHost) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Host, r.Host = h.host, h.host
	return http.DefaultTransport.RoundTrip(r)
}

func TestTheAppEndpointRefusesBrowsers(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	client := serveApp(t, s)
	for _, header := range []http.Header{
		{"Origin": {"http://localhost"}}, {"Origin": {"null"}}, {"Origin": {""}}, {"Sec-Fetch-Site": {"none"}},
	} {
		code, body := appDo(t, client, "GET", "/api/servers", header, "")
		if code != http.StatusForbidden || appError(t, body).Code != "forbidden" {
			t.Errorf("%v: %d %s", header, code, body)
		}
	}
	for _, path := range []string{"/", "/app.js", "/api/ticket?path=/api/download", "/api/launch-code", "/api/shutdown"} {
		if code, _ := appDo(t, client, "POST", path, nil, ""); code != http.StatusNotFound {
			t.Errorf("%s is served to the app: %d", path, code)
		}
	}
}

func TestTheAppGetsErrorsInOneForm(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	client := serveApp(t, s)
	taken := t.TempDir()
	if err := os.WriteFile(filepath.Join(taken, "a"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taken, "b"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, method, path string
		status             int
		code               string
	}{
		{"plain text", "GET", "/api/read", 400, "bad-request"},
		{"JSON text", "GET", "/api/read?path=" + url.QueryEscape(filepath.Join(taken, "none")), 502, "failed"},
		{"with a code", "POST", "/api/mv?" + url.Values{"from": {filepath.Join(taken, "a")}, "name": {"b"}}.Encode(), 409, "exists"},
		{"protected", "GET", "/api/list?path=" + url.QueryEscape(s.app.ConfigDir), 403, "forbidden"},
		{"method", "GET", "/api/mkdir", 405, "method-not-allowed"},
		{"no such path", "GET", "/api/nothing", 404, "not-found"},
	} {
		code, body := appDo(t, client, c.method, c.path, nil, "")
		if code != c.status || appError(t, body).Code != c.code {
			t.Errorf("%s: %d %s; want %d %s", c.name, code, body, c.status, c.code)
		}
	}
	// An error of a compressed answer is readable too.
	if code, body := appDo(t, client, "GET", "/api/list?path=relative", nil, ""); code < 400 || appError(t, body).Message == "" {
		t.Errorf("list: %d %s", code, body)
	}
}

func TestStreamsReachTheApp(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	client := serveApp(t, s)
	id, err := s.hub.startMeta(transferMeta{Kind: "copy", Label: "x"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Get("http://fleet/api/transfers/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || !strings.Contains(line, id) || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("first event %q, %v", line, err)
	}
}

func TestTheAuditLogNamesTheApp(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	view, err := s.app.LocalView(core.AppAuditSource)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = view.Close() })
	web, err := New(view)
	if err != nil {
		t.Fatal(err)
	}
	topics := make(chan string, 16)
	web.ForApp(t.Context(), func(topic string) { topics <- topic })
	client := serveApp(t, web)
	dir := t.TempDir()
	q := url.Values{"dir": {dir}, "name": {"made-by-the-app"}}
	if code, body := appDo(t, client, "POST", "/api/mkdir?"+q.Encode(), nil, ""); code != http.StatusOK {
		t.Fatalf("mkdir: %d %s", code, body)
	}
	entries, err := s.app.AuditEntries()
	if err != nil {
		t.Fatal(err)
	}
	last := entries[len(entries)-1]
	if last.Action != "file.mkdir" || !strings.HasSuffix(last.Operator, " (app)") || strings.Contains(last.Details, "web UI") {
		t.Fatalf("audit entry %+v", last)
	}
	if s.app.Operator()+" (app)" != last.Operator {
		t.Errorf("operator %q, and the daemon's is %q", last.Operator, s.app.Operator())
	}

	id, err := web.hub.startMeta(transferMeta{Kind: "copy"})
	if err != nil {
		t.Fatal(err)
	}
	if b := web.Busy(); b.Transfers != 1 {
		t.Errorf("busy = %+v with a transfer running", b)
	}
	web.hub.finish(id, nil)
	if b := web.Busy(); b.Transfers != 0 {
		t.Errorf("busy = %+v after it ended", b)
	}
	for range 2 {
		if topic := <-topics; topic != TopicTransfers {
			t.Errorf("topic %q", topic)
		}
	}
}
