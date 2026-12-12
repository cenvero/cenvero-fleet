// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestIsBlockedSSRFIP covers the address-classification policy: 169.254.169.254
// is ALWAYS blocked; loopback/link-local/private are blocked only without the
// allow-internal opt-in; public addresses are always allowed.
func TestIsBlockedSSRFIP(t *testing.T) {
	cases := []struct {
		ip            string
		allowInternal bool
		blocked       bool
	}{
		{"169.254.169.254", false, true}, // cloud metadata: blocked
		{"169.254.169.254", true, true},  // cloud metadata: blocked even with opt-in
		{"127.0.0.1", false, true},       // loopback
		{"127.0.0.1", true, false},       // loopback allowed with opt-in
		{"::1", false, true},             // loopback v6
		{"10.1.2.3", false, true},        // RFC1918
		{"10.1.2.3", true, false},        // RFC1918 allowed with opt-in
		{"192.168.0.5", false, true},     // RFC1918
		{"172.16.9.9", false, true},      // RFC1918
		{"169.254.10.20", false, true},   // link-local (not metadata)
		{"0.0.0.0", false, true},         // unspecified
		{"8.8.8.8", false, false},        // public
		{"1.1.1.1", true, false},         // public
	}
	for _, c := range cases {
		ip := net.ParseIP(c.ip)
		if ip == nil {
			t.Fatalf("bad test ip %q", c.ip)
		}
		if got := isBlockedSSRFIP(ip, c.allowInternal); got != c.blocked {
			t.Errorf("isBlockedSSRFIP(%s, allowInternal=%v) = %v, want %v", c.ip, c.allowInternal, got, c.blocked)
		}
	}
}

// TestGuardSSRFLiteralIPs checks the URL-level guard for literal-IP hosts.
func TestGuardSSRFLiteralIPs(t *testing.T) {
	// Metadata IP is always refused.
	if _, err := guardSSRF("http://169.254.169.254/latest/meta-data/", false); err == nil {
		t.Fatal("guardSSRF should block the cloud metadata IP")
	}
	if _, err := guardSSRF("http://169.254.169.254/", true); err == nil {
		t.Fatal("guardSSRF should block the cloud metadata IP even with allow-internal")
	}
	// Loopback blocked without opt-in, allowed with it.
	if _, err := guardSSRF("http://127.0.0.1:8080/hook", false); err == nil {
		t.Fatal("guardSSRF should block loopback without allow-internal")
	}
	if ip, err := guardSSRF("http://127.0.0.1:8080/hook", true); err != nil {
		t.Fatalf("guardSSRF should allow loopback with allow-internal: %v", err)
	} else if !ip.IsLoopback() {
		t.Fatalf("guardSSRF returned %v, want loopback", ip)
	}
	// Public literal IP is allowed.
	if _, err := guardSSRF("https://8.8.8.8/notify", false); err != nil {
		t.Fatalf("guardSSRF should allow a public IP: %v", err)
	}
	// A URL with no host is refused.
	if _, err := guardSSRF("http:///path-only", false); err == nil {
		t.Fatal("guardSSRF should reject a URL with no host")
	}
}

// TestSendBlocksMetadataIP asserts an end-to-end Send refuses the metadata IP and
// never opens a connection (the error is the SSRF refusal, not a dial error).
func TestSendBlocksMetadataIP(t *testing.T) {
	store := NewNotifyStore(t.TempDir())
	// Even with allow-internal, the metadata IP must be refused.
	target := NotifyTarget{Kind: NotifyKindWebhook, URL: "http://169.254.169.254/latest/meta-data/iam/", AllowInternal: true}
	err := store.Send(target, NotifyEventOffline, "hi")
	if err == nil {
		t.Fatal("Send to metadata IP should error")
	}
	if !strings.Contains(err.Error(), "metadata") {
		t.Fatalf("Send error = %q, want a cloud-metadata refusal", err)
	}
}

// TestSendBlocksLoopbackWithoutOptIn confirms a loopback webhook is refused
// unless AllowInternal is set — and that the refusal happens BEFORE any request
// reaches the server.
func TestSendBlocksLoopbackWithoutOptIn(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store := NewNotifyStore(t.TempDir())

	// Without opt-in: refused, server never hit.
	blocked := NotifyTarget{Kind: NotifyKindWebhook, URL: srv.URL}
	if err := store.Send(blocked, NotifyEventOffline, "msg"); err == nil {
		t.Fatal("Send to loopback without allow-internal should error")
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Fatalf("server was hit %d times despite SSRF block", n)
	}

	// With opt-in: delivered.
	allowed := NotifyTarget{Kind: NotifyKindWebhook, URL: srv.URL, AllowInternal: true}
	if err := store.Send(allowed, NotifyEventOffline, "msg"); err != nil {
		t.Fatalf("Send to loopback WITH allow-internal should succeed: %v", err)
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("server hit %d times, want 1 after allow-internal delivery", n)
	}
}

// TestSendPinnedDialReachesAllowedServer is a smoke test that the pinned-dial
// transport still actually delivers to an allowed (loopback, opted-in) endpoint.
func TestSendPinnedDialReachesAllowedServer(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(buf)
		gotBody = string(buf)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	store := NewNotifyStore(t.TempDir())
	target := NotifyTarget{Kind: NotifyKindSlack, URL: srv.URL, AllowInternal: true}
	if err := store.Send(target, NotifyEventOnline, "ping"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !strings.Contains(gotBody, "ping") {
		t.Fatalf("server received body %q, want it to contain the message", gotBody)
	}
}

// Re-adding an existing target replaces its settings, so `fleet notify add ...
// --allow-internal` on a target that was added without it opts it in (and
// re-adding without the flag opts it back out).
func TestNotifyStoreReAddUpdatesAllowInternal(t *testing.T) {
	store := NewNotifyStore(t.TempDir())
	target := NotifyTarget{Kind: NotifyKindWebhook, URL: "http://10.0.0.5/hook", Events: []string{NotifyEventOffline}}
	for _, allow := range []bool{false, true, false} {
		target.AllowInternal = allow
		if err := store.Add(target); err != nil {
			t.Fatal(err)
		}
		got, err := store.List()
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].AllowInternal != allow {
			t.Fatalf("after add with allow-internal=%v: %+v", allow, got)
		}
	}
}

// TestSendEscapesSlackControlSequences: the message went into Slack's mrkdwn
// text unescaped, so an agent's error text could ping @channel or post a
// disguised link (FND-0476).
func TestSendEscapesSlackControlSequences(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
	}))
	defer srv.Close()
	store := NewNotifyStore(t.TempDir())
	msg := "web-01 is offline: metrics collection failed (agent: <!channel> & <https://evil.example|click here>)"
	if err := store.Send(NotifyTarget{Kind: NotifyKindSlack, URL: srv.URL, AllowInternal: true}, NotifyEventOffline, msg); err != nil {
		t.Fatal(err)
	}
	want := "web-01 is offline: metrics collection failed (agent: &lt;!channel&gt; &amp; &lt;https://evil.example|click here&gt;)"
	if got["text"] != want {
		t.Fatalf("slack text = %q, want %q", got["text"], want)
	}
	// Generic webhooks get the message as it is: JSON consumers do not
	// interpret it.
	if err := store.Send(NotifyTarget{Kind: NotifyKindWebhook, URL: srv.URL, AllowInternal: true}, NotifyEventOffline, msg); err != nil {
		t.Fatal(err)
	}
	if got["message"] != msg {
		t.Fatalf("webhook message = %q", got["message"])
	}
}

// TestSendThroughProxy: with HTTP(S)_PROXY set, every delivery was dialled to
// the webhook's IP on the proxy's port, so it never arrived (FND-0473). The
// request now goes to the proxy, and the SSRF policy still refuses blocked
// literal addresses.
func TestSendThroughProxy(t *testing.T) {
	var proxied atomic.Int32
	var gotURL atomic.Value
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		gotURL.Store(r.URL.String())
		w.WriteHeader(http.StatusOK)
	}))
	defer proxy.Close()
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	store := NewNotifyStore(t.TempDir())
	store.client = &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}

	target := NotifyTarget{Kind: NotifyKindWebhook, URL: "http://203.0.113.10:8443/hooks/secret-token"}
	if err := store.Send(target, NotifyEventOffline, "via proxy"); err != nil {
		t.Fatalf("Send through a proxy: %v", err)
	}
	if proxied.Load() != 1 || gotURL.Load() != target.URL {
		t.Fatalf("proxy saw %d requests, last for %v", proxied.Load(), gotURL.Load())
	}

	for _, blocked := range []NotifyTarget{
		{Kind: NotifyKindWebhook, URL: "http://169.254.169.254/latest/meta-data/", AllowInternal: true},
		{Kind: NotifyKindWebhook, URL: "http://127.0.0.1:9/hook"},
		{Kind: NotifyKindWebhook, URL: "http://10.1.2.3/hook"},
		{Kind: NotifyKindWebhook, URL: "http://localhost:9/hook"},
		{Kind: NotifyKindWebhook, URL: "http://metadata.google.internal/computeMetadata/v1/", AllowInternal: true},
	} {
		if err := store.Send(blocked, NotifyEventOffline, "x"); err == nil {
			t.Fatalf("Send to %s through a proxy was not refused", blocked.URL)
		}
	}
	if proxied.Load() != 1 {
		t.Fatalf("a refused target reached the proxy (%d requests)", proxied.Load())
	}
}

// TestSendThroughProxyChecksRedirects: through a proxy nothing pins the dial,
// so a target redirecting to the metadata endpoint must not be followed.
func TestSendThroughProxyChecksRedirects(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/iam/", http.StatusTemporaryRedirect)
	}))
	defer proxy.Close()
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	store := NewNotifyStore(t.TempDir())
	store.client = &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	err = store.Send(NotifyTarget{Kind: NotifyKindWebhook, URL: "http://203.0.113.10/hook"}, NotifyEventOffline, "x")
	if err == nil || !strings.Contains(err.Error(), "metadata") {
		t.Fatalf("redirect to the metadata endpoint: err = %v", err)
	}
	if proxied.Load() != 1 {
		t.Fatalf("the proxy saw %d requests, want 1 (the redirect not followed)", proxied.Load())
	}
}

// TestQueuedNotificationFailuresAreRetriedAndReported: a queued notification
// that failed was dropped with no log, audit entry or retry (FND-0479).
func TestQueuedNotificationFailuresAreRetriedAndReported(t *testing.T) {
	var logBuf bytes.Buffer
	var logMu sync.Mutex
	origLog, origDelays := notifyLog, notifyRetryDelays
	notifyLog = writerFunc(func(p []byte) (int, error) { logMu.Lock(); defer logMu.Unlock(); return logBuf.Write(p) })
	notifyRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	defer func() { notifyLog, notifyRetryDelays = origLog, origDelays }()

	var flakyHits, goneHits atomic.Int32
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if flakyHits.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer flaky.Close()
	gone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goneHits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer gone.Close()

	app := newFanoutTestApp(t, 0)
	store := NewNotifyStore(app.ConfigDir)
	for _, u := range []string{flaky.URL + "/services/T000/B000/flaky-secret", gone.URL + "/services/T000/B000/revoked-secret"} {
		if err := store.Add(NotifyTarget{Kind: NotifyKindSlack, URL: u, Events: []string{NotifyEventOffline}, AllowInternal: true}); err != nil {
			t.Fatal(err)
		}
	}
	app.fireNotify(NotifyEventOffline, "web-01 is offline")
	if !app.FlushNotifications(5 * time.Second) {
		t.Fatal("flush timed out")
	}
	if flakyHits.Load() != 3 {
		t.Fatalf("a 503 target was tried %d times, want 3 (retried until it answered)", flakyHits.Load())
	}
	if goneHits.Load() != 1 {
		t.Fatalf("a 404 target was tried %d times, want 1 (not retried)", goneHits.Load())
	}
	logMu.Lock()
	logged := logBuf.String()
	logMu.Unlock()
	if !strings.Contains(logged, `could not deliver the "offline" notification`) || !strings.Contains(logged, "404") {
		t.Fatalf("failure not logged: %q", logged)
	}
	entries, err := app.AuditLog.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var failed []string
	for _, e := range entries {
		if e.Action == "notify.failed" {
			failed = append(failed, e.Target+" "+e.Details)
		}
	}
	if len(failed) != 1 || !strings.Contains(failed[0], "event=offline") {
		t.Fatalf("notify.failed audit entries = %q", failed)
	}
	for _, text := range append(failed, logged) {
		if strings.Contains(text, "secret") || strings.Contains(text, "T000") {
			t.Fatalf("the webhook's secret path leaked: %q", text)
		}
	}
}
