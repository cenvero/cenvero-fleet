// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
)

// localDuplicateName and targetDuplicateName are the first name
// freeLocalDuplicateName / freeTargetDuplicateName try. Production only uses
// the free* helpers (FND-0050); these spellings remain for the naming tests.
func localDuplicateName(p string) string {
	return freeLocalDuplicateName(p, func(string) bool { return false })
}

func targetDuplicateName(style core.TargetPathStyle, p string) string {
	return freeTargetDuplicateName(style, p, func(string) bool { return false })
}

// sendAPI sends an authenticated request (token in the header) with a body
// and a same-origin Origin, and returns the status and body.
func sendAPI(t *testing.T, s *Server, base, method, endpoint string, params url.Values, body io.Reader) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, base+endpoint+"?"+params.Encode(), body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Fleet-Token", s.Token())
	req.Header.Set("Origin", base)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func shaOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// waitFor polls cond for up to 10 seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// FND-0041: a Local checksum refuses a file over the cap and stops when the
// request ends.
func TestLocalChecksumHasSizeCapAndStopsWithRequest(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	p := filepath.Join(t.TempDir(), "data.bin")
	content := strings.Repeat("x", 100)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, err := s.localSHA256(context.Background(), p, 100)
	if err != nil || sum != shaOf(content) {
		t.Fatalf("at the cap: %q, %v", sum, err)
	}
	if _, err := s.localSHA256(context.Background(), p, 99); !errors.Is(err, errChecksumTooLarge) {
		t.Fatalf("over the cap: %v, want errChecksumTooLarge", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.localSHA256(ctx, p, 100); !errors.Is(err, context.Canceled) {
		t.Fatalf("ended request: %v, want context.Canceled", err)
	}
	if maxChecksumBytes <= 0 || maxChecksumBytes > int64(8)<<40 {
		t.Fatalf("maxChecksumBytes = %d", maxChecksumBytes)
	}
}

// FND-0042: idle keep-alive connections are closed; there is no whole-request
// timeout that would cut off large uploads or the event streams.
func TestHTTPServerClosesIdleConnections(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	srv := s.httpServer()
	if srv.IdleTimeout <= 0 || srv.IdleTimeout > 10*time.Minute {
		t.Fatalf("IdleTimeout = %v, want a bound of a few minutes", srv.IdleTimeout)
	}
	if srv.ReadHeaderTimeout <= 0 {
		t.Fatalf("ReadHeaderTimeout = %v", srv.ReadHeaderTimeout)
	}
	if srv.ReadTimeout != 0 || srv.WriteTimeout != 0 {
		t.Fatalf("ReadTimeout %v / WriteTimeout %v would cut off uploads and streams", srv.ReadTimeout, srv.WriteTimeout)
	}
}

// FND-0043: the server list needs the "server" permission the overview
// needs; without it only Local is described.
func TestServersNeedServerPermission(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	if err := s.app.AddServer(core.ServerRecord{Name: "web", Address: "127.0.0.1", Mode: transport.ModeDirect, Port: 2222}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	deny := true
	s.SetCommandAuthorizer(func(command string) error {
		mu.Lock()
		defer mu.Unlock()
		if deny && command == "server" {
			return errors.New("denied: this token may not read the server list")
		}
		return nil
	})
	type reply struct {
		Local struct {
			InitialRoot string `json:"initial_root"`
		} `json:"local"`
		Servers []struct {
			Name string `json:"name"`
		} `json:"servers"`
		ServersDenied string `json:"servers_denied"`
	}
	get := func() reply {
		code, body := sendAPI(t, s, ts.URL, http.MethodGet, "/api/servers", url.Values{}, nil)
		if code != http.StatusOK {
			t.Fatalf("GET /api/servers: %d %s", code, body)
		}
		var r reply
		if err := json.Unmarshal([]byte(body), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := get()
	if len(r.Servers) != 0 || !strings.Contains(r.ServersDenied, "denied") || r.Local.InitialRoot == "" {
		t.Fatalf("denied token: %+v", r)
	}
	mu.Lock()
	deny = false
	mu.Unlock()
	r = get()
	if len(r.Servers) != 1 || r.Servers[0].Name != "web" || r.ServersDenied != "" {
		t.Fatalf("allowed token: %+v", r)
	}
}

// FND-0044: a Local save honours ?base= and keeps the file's mode.
func TestLocalSaveHonoursBaseAndKeepsMode(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(p, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o640); err != nil {
		t.Fatal(err)
	}
	write := func(path, base, body string) (int, string) {
		q := url.Values{"path": {path}}
		if base != "" {
			q.Set("base", base)
		}
		return sendAPI(t, s, ts.URL, http.MethodPost, "/api/write", q, strings.NewReader(body))
	}
	if code, body := write(p, shaOf("something else"), "two"); code != http.StatusConflict {
		t.Fatalf("stale base: %d %s, want 409", code, body)
	}
	if got, _ := os.ReadFile(p); string(got) != "one" {
		t.Fatalf("a refused save changed the file: %q", got)
	}
	code, body := write(p, shaOf("one"), "two")
	if code != http.StatusOK || !strings.Contains(body, shaOf("two")) {
		t.Fatalf("matching base: %d %s", code, body)
	}
	if got, _ := os.ReadFile(p); string(got) != "two" {
		t.Fatalf("saved content %q", got)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o640 {
			t.Fatalf("mode after save = %o, want 640", info.Mode().Perm())
		}
	}
	// The new sha256 is the next base.
	if code, body := write(p, shaOf("two"), "three"); code != http.StatusOK {
		t.Fatalf("second save: %d %s", code, body)
	}
	// A file removed since it was opened is a conflict too.
	gone := filepath.Join(dir, "gone.txt")
	if code, body := write(gone, shaOf("x"), "y"); code != http.StatusConflict {
		t.Fatalf("missing file with base: %d %s, want 409", code, body)
	}
	if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused save created the file: %v", err)
	}
	// Without a base a new file is created 0600.
	fresh := filepath.Join(dir, "fresh.txt")
	if code, body := write(fresh, "", "new"); code != http.StatusOK {
		t.Fatalf("new file: %d %s", code, body)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(fresh); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("new file mode: %v %v", info, err)
		}
	}
}

// auditActions returns "action target" for every audit entry whose target
// mentions local.
func auditActions(t *testing.T, s *Server) []string {
	t.Helper()
	entries, err := s.app.AuditLog.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.Contains(e.Target, "local") {
			out = append(out, e.Action+" "+e.Target+" "+e.Details)
		}
	}
	return out
}

func hasAudit(lines []string, prefix, detail string) bool {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix+" ") && strings.Contains(l, detail) {
			return true
		}
	}
	return false
}

// FND-0045: every Local mutation the web UI performs itself is audited,
// failures included.
func TestLocalMutationsAreAudited(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	dir := t.TempDir()
	post := func(endpoint string, q url.Values, body string) {
		t.Helper()
		if code, out := sendAPI(t, s, ts.URL, http.MethodPost, endpoint, q, strings.NewReader(body)); code != http.StatusOK {
			t.Fatalf("POST %s: %d %s", endpoint, code, out)
		}
	}
	post("/api/mkdir", url.Values{"dir": {dir}, "name": {"sub"}}, "")
	if code, _ := sendAPI(t, s, ts.URL, http.MethodPost, "/api/mkdir", url.Values{"dir": {dir}, "name": {"sub"}}, nil); code == http.StatusOK {
		t.Fatal("a second mkdir of the same name succeeded")
	}
	post("/api/touch", url.Values{"dir": {dir}, "name": {"empty.txt"}}, "")
	post("/api/write", url.Values{"path": {filepath.Join(dir, "empty.txt")}}, "text")
	post("/api/upload", url.Values{"dir": {dir}, "name": {"up.txt"}}, "payload")
	post("/api/mv", url.Values{"from": {filepath.Join(dir, "up.txt")}, "name": {"renamed.txt"}}, "")
	post("/api/duplicate", url.Values{"path": {filepath.Join(dir, "renamed.txt")}}, "")
	post("/api/copy", url.Values{"srcPath": {filepath.Join(dir, "renamed.txt")}, "dstPath": {filepath.Join(dir, "sub", "copied.txt")}}, "")
	post("/api/move", url.Values{"srcPath": {filepath.Join(dir, "renamed copy.txt")}, "dstPath": {filepath.Join(dir, "sub", "moved.txt")}}, "")
	waitFor(t, "the background copy and move to be audited", func() bool {
		lines := auditActions(t, s)
		return hasAudit(lines, "file.copy local -> local", "copied.txt") && hasAudit(lines, "file.move local -> local", "moved.txt")
	})
	post("/api/rm", url.Values{"path": {filepath.Join(dir, "sub")}, "recursive": {"true"}}, "")

	lines := auditActions(t, s)
	for _, want := range []struct{ prefix, detail string }{
		{"file.mkdir local", filepath.Join(dir, "sub")},
		{"file.mkdir.failed local", "error="},
		{"file.edit local", "empty.txt create=true"},
		{"file.edit local", "empty.txt sha256="},
		{"file.upload local", "up.txt (7 bytes)"},
		{"file.rename local", "renamed.txt"},
		{"file.copy local", "renamed copy.txt duplicate=true"},
		{"file.delete local", "recursive=true"},
	} {
		if !hasAudit(lines, want.prefix, want.detail) {
			t.Fatalf("no %q entry mentioning %q in:\n%s", want.prefix, want.detail, strings.Join(lines, "\n"))
		}
	}
}

// FND-0478: a destructive web console action notifies the destructive
// event's subscribers, like the CLI command it stands for; a harmless one
// does not.
func TestDestructiveWebActionsNotify(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var bodies []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
	}))
	defer hook.Close()
	s, ts := newTestServer(t)
	if err := core.NewNotifyStore(s.app.ConfigDir).Add(core.NotifyTarget{Kind: core.NotifyKindWebhook, URL: hook.URL, Events: []string{core.NotifyEventDestructive}, AllowInternal: true}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := sendAPI(t, s, ts.URL, http.MethodPost, "/api/mkdir", url.Values{"dir": {dir}, "name": {"harmless"}}, nil); code != http.StatusOK {
		t.Fatalf("mkdir: %d %s", code, body)
	}
	if code, body := sendAPI(t, s, ts.URL, http.MethodPost, "/api/rm", url.Values{"path": {victim}}, nil); code != http.StatusOK {
		t.Fatalf("rm: %d %s", code, body)
	}
	waitFor(t, "the destructive notification", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(bodies) > 0
	})
	// Serve waits for background work when it stops; here, give a stray
	// mkdir notification the same chance to show up before counting.
	s.bg.stop(5 * time.Second)
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 || !strings.Contains(bodies[0], "destructive operation: fleet file rm on local by ") || !strings.Contains(bodies[0], "(web console)") {
		t.Fatalf("deliveries: %q", bodies)
	}
	if strings.Contains(bodies[0], victim) {
		t.Fatalf("the notification names the path: %q", bodies[0])
	}
}

// FND-0046: a Local-to-Local move refuses to replace an existing destination,
// like /api/mv.
func TestLocalToLocalMoveRefusesExistingDestination(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a.txt"), filepath.Join(dir, "b.txt")
	for p, c := range map[string]string{src: "A", dst: "B"} {
		if err := os.WriteFile(p, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	code, body := sendAPI(t, s, ts.URL, http.MethodPost, "/api/move", url.Values{"srcPath": {src}, "dstPath": {dst}}, nil)
	if code != http.StatusConflict || !strings.Contains(body, `"code":"exists"`) {
		t.Fatalf("move onto an existing file: %d %s, want 409 exists", code, body)
	}
	// The background leg checks again (the destination can appear later).
	if err := s.transferLocalToLocal(src, dst, true); err == nil {
		t.Fatal("transferLocalToLocal replaced an existing destination")
	}
	for p, c := range map[string]string{src: "A", dst: "B"} {
		if got, _ := os.ReadFile(p); string(got) != c {
			t.Fatalf("%s = %q, want %q", p, got, c)
		}
	}
	// A free destination still works.
	free := filepath.Join(dir, "c.txt")
	if code, body := sendAPI(t, s, ts.URL, http.MethodPost, "/api/move", url.Values{"srcPath": {src}, "dstPath": {free}}, nil); code != http.StatusOK {
		t.Fatalf("move to a free name: %d %s", code, body)
	}
	waitFor(t, "the move", func() bool {
		got, err := os.ReadFile(free)
		return err == nil && string(got) == "A"
	})
}

// FND-0048: a missing embedded asset is reported when the routes are built,
// and every registered asset has content.
func TestStaticAssetsAreEmbedded(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("staticAsset accepted an asset that is not embedded")
			}
		}()
		s.staticAsset("no-such-asset.js", "text/javascript")
	}()
	for _, p := range []string{"/app.js", "/app.css", "/theme.js", "/favicon.svg", "/vendor/xterm.js", "/vendor/xterm-addon-fit.js", "/vendor/xterm-addon-webgl.js", "/vendor/xterm.css"} {
		res := doReq(t, http.MethodGet, ts.URL+p, nil)
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK || len(b) == 0 {
			t.Fatalf("GET %s: %d, %d bytes", p, res.StatusCode, len(b))
		}
	}
}

// FND-0051: /api/progress is GET-only like the other read routes (it is not in
// newEndpoints because a valid GET of an unknown id waits 20 seconds).
func TestProgressRejectsOtherMethods(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		res := doReq(t, m, withQuery(ts.URL, "/api/progress", url.Values{"id": {"x"}}, s.Token()), map[string]string{"Origin": ts.URL})
		if res.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s /api/progress: %d, want 405", m, res.StatusCode)
		}
	}
}

// mintTicket asks for a ticket for path and returns the status and ticket.
func mintTicket(t *testing.T, s *Server, base, path string, headers map[string]string) (int, string) {
	t.Helper()
	res := doReq(t, http.MethodPost, base+ticketPath+"?"+url.Values{"path": {path}}.Encode(), headers)
	var out struct {
		Ticket string `json:"ticket"`
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out.Ticket
}

// FND-0281 (server side): a ticket opens one GET of the endpoint it names,
// once, within its lifetime, and only while the token it stands for is live.
func TestTicketsOpenOneLoadOnce(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	p := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(p, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	auth := map[string]string{"X-Fleet-Token": s.Token(), "Origin": ts.URL}
	download := func(ticket string) (int, string) {
		res := doReq(t, http.MethodGet, ts.URL+"/api/download?"+url.Values{"path": {p}, "ticket": {ticket}}.Encode(), nil)
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}

	code, tk := mintTicket(t, s, ts.URL, "/api/download", auth)
	if code != http.StatusOK || len(tk) != 64 {
		t.Fatalf("mint: %d %q", code, tk)
	}
	if code, body := download(tk); code != http.StatusOK || body != "hello" {
		t.Fatalf("first use: %d %q", code, body)
	}
	if code, _ := download(tk); code != http.StatusUnauthorized {
		t.Fatalf("second use: %d, want 401", code)
	}

	// Bound to its endpoint: used elsewhere it fails, and is spent.
	_, tk = mintTicket(t, s, ts.URL, "/api/download", auth)
	res := doReq(t, http.MethodGet, ts.URL+"/api/preview?"+url.Values{"path": {p}, "ticket": {tk}}.Encode(), nil)
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ticket on another endpoint: %d, want 401", res.StatusCode)
	}
	if code, _ := download(tk); code != http.StatusUnauthorized {
		t.Fatalf("ticket after a misuse: %d, want 401", code)
	}

	// Expired.
	old, err := s.tickets.issue("/api/download", s.Token(), time.Now().Add(-2*ticketTTL))
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := download(old); code != http.StatusUnauthorized {
		t.Fatalf("expired ticket: %d, want 401", code)
	}

	// Only for the loads that need one, only with the token, only same-origin,
	// only by POST.
	if code, _ := mintTicket(t, s, ts.URL, "/api/list", auth); code != http.StatusBadRequest {
		t.Fatalf("ticket for /api/list: %d, want 400", code)
	}
	if code, _ := mintTicket(t, s, ts.URL, "/api/download", map[string]string{"Origin": ts.URL}); code != http.StatusUnauthorized {
		t.Fatalf("mint without the token: %d, want 401", code)
	}
	if code, _ := mintTicket(t, s, ts.URL, "/api/download", map[string]string{"X-Fleet-Token": s.Token(), "Origin": "http://127.0.0.1:1"}); code != http.StatusForbidden {
		t.Fatalf("mint from another origin: %d, want 403", code)
	}
	if res := doReq(t, http.MethodGet, ts.URL+ticketPath+"?path=/api/download", auth); res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET %s: %d, want 405", ticketPath, res.StatusCode)
	}

	// Minting is not use: it must not keep a background console alive.
	s.activity.last.Store(1)
	if code, _ := mintTicket(t, s, ts.URL, "/api/download", auth); code != http.StatusOK {
		t.Fatalf("mint: %d", code)
	}
	if got := s.activity.last.Load(); got != 1 {
		t.Fatalf("minting a ticket counted as use (last=%d)", got)
	}

	// A ticket issued under a token that was replaced no longer works.
	_, tk = mintTicket(t, s, ts.URL, "/api/download", auth)
	s.rotateToken()
	if code, _ := download(tk); code != http.StatusUnauthorized {
		t.Fatalf("ticket after the token was replaced: %d, want 401", code)
	}
}

// FND-0281: a GET of an API endpoint refuses the token in the URL, where a
// browser would keep it; the header still works.
func TestTokenInURLIsRefusedOnAPIGets(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	p := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(p, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	q := url.Values{"path": {p}, "kind": {"text"}, "id": {"nope"}, "t": {s.Token()}}.Encode()
	endpoints := []string{"/api/servers", "/api/list", "/api/read", "/api/runs", "/api/term"}
	for endpoint := range ticketPaths {
		endpoints = append(endpoints, endpoint)
	}
	for _, endpoint := range endpoints {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			if res := doReq(t, method, ts.URL+endpoint+"?"+q, nil); res.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s %s with the token in the URL: %d, want 401", method, endpoint, res.StatusCode)
			}
		}
	}
	if res := doReq(t, http.MethodGet, ts.URL+"/api/download?"+q, map[string]string{"X-Fleet-Token": s.Token()}); res.StatusCode != http.StatusOK {
		t.Errorf("download with the header: %d", res.StatusCode)
	}
}

// app.js offers to replace an archive when the refusal ends with these words,
// and then asks again with overwrite=1.
func TestCompressReplacesAnArchiveOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	dir := t.TempDir()
	for name, content := range map[string]string{"a.txt": "a", "out.tar": "not an archive"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	q := url.Values{"server": {""}, "dir": {dir}, "archive": {"out.tar"}, "format": {"tar"}, "name": {"a.txt"}}
	code, body := sendAPI(t, s, ts.URL, http.MethodPost, "/api/compress", q, nil)
	var refusal struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal([]byte(body), &refusal)
	const words = " already exists; choose another archive name"
	if code == http.StatusOK || !strings.HasSuffix(refusal.Error, words) || !strings.Contains(appJSSource(t), words+"$/") {
		t.Fatalf("taken archive name: %d %s", code, body)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "out.tar")); string(b) != "not an archive" {
		t.Fatal("the refused archive replaced the file")
	}
	q.Set("overwrite", "1")
	if code, body := sendAPI(t, s, ts.URL, http.MethodPost, "/api/compress", q, nil); code != http.StatusOK {
		t.Fatalf("with overwrite=1: %d %s", code, body)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "out.tar")); string(b) == "not an archive" {
		t.Fatal("overwrite=1 replaced nothing")
	}
}

// A stream opened with a ticket is ended when the token it stands for is
// replaced, like one opened with the token itself.
func TestTicketStreamEndsWhenTokenIsReplaced(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	_, tk := mintTicket(t, s, ts.URL, "/api/transfers/stream", map[string]string{"X-Fleet-Token": s.Token(), "Origin": ts.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/transfers/stream?ticket="+tk, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("stream with a ticket: %d", res.StatusCode)
	}
	buf := make([]byte, 4096)
	if n, err := res.Body.Read(buf); n == 0 || !strings.HasPrefix(string(buf[:n]), "data: ") {
		t.Fatalf("first event %q, %v", buf[:n], err)
	}
	s.rotateToken()
	if _, err := io.Copy(io.Discard, res.Body); ctx.Err() != nil {
		t.Fatalf("the stream kept running after the token was replaced (%v)", err)
	}
}

// FND-0651: the request-size limits hold. An oversized upload leaves no file
// or spool part behind; an oversized editor save changes nothing; an
// oversized run request starts nothing.
func TestRequestSizeLimits(t *testing.T) {
	t.Parallel()
	s, base, seen := newConsoleServer(t)
	s.uploadLimit = 8
	dir := t.TempDir()

	code, body := sendAPI(t, s, base, http.MethodPost, "/api/upload", url.Values{"dir": {dir}, "name": {"big.bin"}}, strings.NewReader("123456789"))
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("upload over the limit: %d %s, want 413", code, body)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("a refused upload left %v", ents)
	}
	if code, body := sendAPI(t, s, base, http.MethodPost, "/api/upload", url.Values{"dir": {dir}, "name": {"ok.bin"}}, strings.NewReader("12345678")); code != http.StatusOK {
		t.Fatalf("upload at the limit: %d %s", code, body)
	}

	p := filepath.Join(dir, "ok.bin")
	code, body = sendAPI(t, s, base, http.MethodPost, "/api/write", url.Values{"path": {p}}, bytes.NewReader(make([]byte, maxEditBytes+1)))
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("save over the limit: %d %s, want 413", code, body)
	}
	if got, _ := os.ReadFile(p); string(got) != "12345678" {
		t.Fatalf("a refused save changed the file: %d bytes", len(got))
	}

	run, _ := json.Marshal(runRequest{Path: []string{"echo"}, Args: []string{strings.Repeat("a", maxRunRequestBytes)}})
	code, body = sendAPI(t, s, base, http.MethodPost, "/api/runs", url.Values{}, bytes.NewReader(run))
	if code != http.StatusBadRequest {
		t.Fatalf("run request over the limit: %d %s, want 400", code, body)
	}
	if len(*seen) != 0 {
		t.Fatalf("an oversized run request started %v", *seen)
	}
}
