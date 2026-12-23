// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strconv"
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

		// Shared address space (carrier NAT, Tailscale): internal.
		{"100.64.0.1", false, true},
		{"100.127.255.254", false, true},
		{"100.64.0.1", true, false},
		{"100.63.255.255", false, false},
		{"100.128.0.1", false, false},
		// Metadata and credential endpoints: never, opt-in or not.
		{"100.100.100.200", false, true},
		{"100.100.100.200", true, true},
		{"169.254.170.2", true, true},
		{"169.254.170.23", true, true},
		{"168.63.129.16", true, true},
		{"192.0.0.192", true, true},
		{"fd00:ec2::254", false, true},
		{"fd00:ec2::254", true, true},
		{"fd00:ec2::23", true, true},
		{"fd20:ce::254", true, true},
		{"::ffff:169.254.169.254", true, true}, // IPv4 mapped into IPv6
		{"64:ff9b::a9fe:a9fe", true, true},     // 169.254.169.254 through NAT64
		{"64:ff9b::808:808", false, false},     // 8.8.8.8 through NAT64
		// Other link-local and IPv6 internal ranges follow the opt-in.
		{"169.254.10.20", true, false},
		{"fd12:3456::1", false, true},
		{"fd12:3456::1", true, false},
		{"fe80::1", false, true},
		{"::", false, true},
		{"2001:4860:4860::8888", false, false},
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
	dialled := stubNotifyNetwork(t, nil)
	target := NotifyTarget{Kind: NotifyKindWebhook, URL: "http://169.254.169.254/latest/meta-data/iam/", AllowInternal: true}
	err := store.Send(target, NotifyEventOffline, "hi")
	if err == nil {
		t.Fatal("Send to metadata IP should error")
	}
	if !strings.Contains(err.Error(), "metadata") {
		t.Fatalf("Send error = %q, want a cloud-metadata refusal", err)
	}
	if got := dialled(); len(got) != 0 {
		t.Fatalf("a refused target was dialled: %v", got)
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

// stubNotifyNetwork answers host lookups from hosts (each call to a name takes
// its next answer, the last one repeating) and refuses every dial after
// recording it, so no test reaches a real address. dialled returns the
// addresses dialled so far.
func stubNotifyNetwork(t *testing.T, hosts map[string][]string) (dialled func() []string) {
	t.Helper()
	origLookup, origDial := notifyLookupIP, notifyDial
	t.Cleanup(func() { notifyLookupIP, notifyDial = origLookup, origDial })
	var mu sync.Mutex
	var dials []string
	calls := map[string]int{}
	notifyLookupIP = func(host string) ([]net.IP, error) {
		mu.Lock()
		defer mu.Unlock()
		answers := hosts[host]
		if len(answers) == 0 {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		answer := answers[min(calls[host], len(answers)-1)]
		calls[host]++
		var ips []net.IP
		for _, s := range strings.Split(answer, ",") {
			ips = append(ips, net.ParseIP(s))
		}
		return ips, nil
	}
	notifyDial = func(_ context.Context, _, addr string) (net.Conn, error) {
		mu.Lock()
		defer mu.Unlock()
		dials = append(dials, addr)
		return nil, errNotifyTestDial
	}
	return func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(dials) }
}

var errNotifyTestDial = errors.New("dial refused by the test")

// TestSendGuardsResolvedHosts: only literal addresses were tested (FND-0793).
// A name is refused when any address it resolves to is blocked.
func TestSendGuardsResolvedHosts(t *testing.T) {
	dialled := stubNotifyNetwork(t, map[string][]string{
		"internal.example": {"10.0.0.5"},
		"mixed.example":    {"203.0.113.9,192.168.1.4"},
		"ula.example":      {"fd12:3456::7"},
		"meta6.example":    {"fd00:ec2::254"},
		"cgnat.example":    {"100.64.3.4"},
		"public.example":   {"203.0.113.9"},
		"public6.example":  {"2001:db8::9"},
	})
	store := NewNotifyStore(t.TempDir())
	send := func(host string, allow bool) error {
		return store.Send(NotifyTarget{Kind: NotifyKindWebhook, URL: "http://" + host + ":8080/hook", AllowInternal: allow}, NotifyEventOffline, "x")
	}
	for _, host := range []string{"internal.example", "mixed.example", "ula.example", "meta6.example", "cgnat.example"} {
		var blocked *notifyBlockedError
		if err := send(host, false); !errors.As(err, &blocked) {
			t.Fatalf("%s: err = %v, want a refusal", host, err)
		}
	}
	if err := send("meta6.example", true); err == nil || !strings.Contains(err.Error(), "metadata") {
		t.Fatalf("metadata name with allow-internal: %v", err)
	}
	if got := dialled(); len(got) != 0 {
		t.Fatalf("refused hosts were dialled: %v", got)
	}
	for _, c := range []struct {
		host, want string
		allow      bool
	}{{"public.example", "203.0.113.9:8080", false}, {"public6.example", "[2001:db8::9]:8080", false}, {"internal.example", "10.0.0.5:8080", true}} {
		if err := send(c.host, c.allow); !errors.Is(err, errNotifyTestDial) {
			t.Fatalf("%s: err = %v, want it dialled", c.host, err)
		}
		if got := dialled(); got[len(got)-1] != c.want {
			t.Fatalf("%s dialled %v, want %s", c.host, got, c.want)
		}
	}
}

// TestSendIsPinnedAgainstRebinding: the name answers with a public address for
// the check and an internal one afterwards; the connection must go to the
// address that was checked, also when the target redirects to another host.
func TestSendIsPinnedAgainstRebinding(t *testing.T) {
	dialled := stubNotifyNetwork(t, map[string][]string{"rebind.example": {"203.0.113.9", "169.254.169.254"}})
	store := NewNotifyStore(t.TempDir())
	target := NotifyTarget{Kind: NotifyKindWebhook, URL: "http://rebind.example/hook"}
	if err := store.Send(target, NotifyEventOffline, "x"); !errors.Is(err, errNotifyTestDial) {
		t.Fatalf("Send = %v", err)
	}
	if got := dialled(); len(got) != 1 || got[0] != "203.0.113.9:80" {
		t.Fatalf("dialled %v, want only the checked address", got)
	}

	// A redirect to the metadata address: every dial still goes to the pinned
	// address, which here is the redirecting server itself.
	var hosts []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hosts = append(hosts, r.Host)
		first := len(hosts) == 1
		mu.Unlock()
		if first {
			_, port, _ := net.SplitHostPort(r.Host)
			http.Redirect(w, r, "http://169.254.169.254:"+port+"/latest/", http.StatusTemporaryRedirect)
		}
	}))
	defer srv.Close()
	var dials []string
	notifyDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		dials = append(dials, addr)
		mu.Unlock()
		if !strings.HasPrefix(addr, "127.0.0.1:") {
			return nil, errNotifyTestDial
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	_ = store.Send(NotifyTarget{Kind: NotifyKindWebhook, URL: srv.URL, AllowInternal: true}, NotifyEventOffline, "x")
	mu.Lock()
	defer mu.Unlock()
	if len(dials) == 0 {
		t.Fatal("nothing was dialled")
	}
	for _, addr := range dials {
		if !strings.HasPrefix(addr, "127.0.0.1:") {
			t.Fatalf("a redirect left the checked address: %v", dials)
		}
	}
}

// TestSendSignsWithTheTargetSecret: a receiver could not tell a real event from
// a forged or replayed one (FND-0475). Signing is per target and optional.
func TestSendSignsWithTheTargetSecret(t *testing.T) {
	var header http.Header
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header = r.Header.Clone()
		body, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()
	const secret = "correct horse battery staple"
	dir := t.TempDir()
	store := NewNotifyStore(dir)
	target := NotifyTarget{Kind: NotifyKindWebhook, URL: srv.URL + "/hook", AllowInternal: true, Events: []string{NotifyEventOffline}}
	if err := store.Send(target, NotifyEventOffline, "x"); err != nil {
		t.Fatal(err)
	}
	if header.Get(NotifySignatureHeader) != "" || header.Get(NotifyTimestampHeader) != "" {
		t.Fatalf("a target without a secret was signed: %v", header)
	}

	target.Secret = secret
	if err := store.Add(target); err != nil {
		t.Fatal(err)
	}
	if err := store.Fire(NotifyEventOffline, "web-01 is offline"); err != nil {
		t.Fatal(err)
	}
	// Verified the way a receiver would, from the documented scheme.
	stamp := header.Get(NotifyTimestampHeader)
	sent, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || time.Since(time.Unix(sent, 0)).Abs() > time.Minute {
		t.Fatalf("timestamp header = %q", stamp)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%s.%s", stamp, body)
	if want := "sha256=" + hex.EncodeToString(mac.Sum(nil)); header.Get(NotifySignatureHeader) != want {
		t.Fatalf("signature = %q, want %q", header.Get(NotifySignatureHeader), want)
	}
	if signNotification(secret, stamp, body) == signNotification(secret, stamp+"1", body) ||
		signNotification(secret, stamp, body) == signNotification(secret, stamp, append(body, ' ')) {
		t.Fatal("the signature does not cover both the timestamp and the body")
	}

	// The secret is kept in the owner-only file, survives a change of events,
	// and is not in the error of a failed delivery.
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(NotifyPath(dir)); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("notify.json mode = %v, %v", info.Mode(), err)
		}
	}
	target.Secret, target.Events = "", []string{NotifyEventAlert}
	if err := store.Add(target); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.List(); len(got) != 1 || got[0].Secret != secret || !got[0].Subscribed(NotifyEventAlert) {
		t.Fatal("re-adding the target without a secret dropped it")
	}
	srv.Close()
	if err := store.Fire(NotifyEventAlert, "x"); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("failed delivery error = %v", err)
	}

	for name, bad := range map[string]NotifyTarget{
		"short": {Kind: NotifyKindWebhook, URL: "https://example.com", Events: target.Events, Secret: "short"},
		"slack": {Kind: NotifyKindSlack, URL: "https://example.com", Events: target.Events, Secret: secret},
	} {
		if err := store.Add(bad); err == nil || strings.Contains(err.Error(), bad.Secret+" ") {
			t.Fatalf("%s: Add = %v, want a refusal that does not show the secret", name, err)
		}
	}
}

// TestSendLeavesNoIdleConnection: every delivery left a keep-alive connection
// and its goroutines behind for 90 seconds (FND-0477).
func TestSendLeavesNoIdleConnection(t *testing.T) {
	closed := make(chan struct{}, 8)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	srv.Start()
	defer srv.Close()
	store := NewNotifyStore(t.TempDir())
	for i := 0; i < 3; i++ {
		if err := store.Send(NotifyTarget{Kind: NotifyKindWebhook, URL: srv.URL, AllowInternal: true}, NotifyEventOffline, "x"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatal("the connection stayed open after the delivery")
		}
	}
}
