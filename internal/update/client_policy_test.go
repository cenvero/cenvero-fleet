// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aead.dev/minisign"
)

// getOnce runs one download through getHTTPBodyWithRetry against client,
// without waiting between attempts.
func getOnce(client *http.Client, rawURL string, limit int64) ([]byte, error) {
	policy := httpGetRetryPolicy{attempts: 3, wait: func(context.Context, time.Duration) error { return nil }}
	return getHTTPBodyWithRetry(context.Background(), rawURL, func() *http.Client { return client }, limit, "artifact", policy)
}

// FND-0097: a request may only be redirected to the hosts it was made for.
func TestUpdateRedirectsStayOnApprovedHosts(t *testing.T) {
	t.Parallel()
	hosts := updateHostsFor("https://fleet.example/manifest.json", "https://GitHub.com./o/r/fleet.tar.gz", "", "::bad")
	for host, want := range map[string]bool{
		"fleet.example":                        true,
		"FLEET.example.":                       true,
		"github.com":                           true,
		"release-assets.githubusercontent.com": true,
		"objects.githubusercontent.com":        true,
		"githubusercontent.com":                false,
		"evilgithubusercontent.com":            false,
		"github.com.evil.example":              false,
		"sub.fleet.example":                    false,
		"evil.example":                         false,
		"":                                     false,
	} {
		if got := hosts.allows(host); got != want {
			t.Errorf("allows(%q) = %t, want %t", host, got, want)
		}
	}
	if updateHostsFor("https://fleet.example/x").allows("objects.githubusercontent.com") {
		t.Error("GitHub's asset hosts are allowed without github.com")
	}
	if (updateHosts{}).allows("fleet.example") || updateHosts(nil).allows("fleet.example") {
		t.Error("an empty host set allows a host")
	}

	// The client used in production enforces it on every hop.
	contacted := map[string]int{}
	client := newUpdateHTTPClient(time.Minute, hosts)
	client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		contacted[req.URL.Hostname()]++
		header := http.Header{"Location": []string{"https://evil.example/fleet.tar.gz?token=secret"}}
		return &http.Response{StatusCode: http.StatusFound, Header: header, Body: http.NoBody, Request: req}, nil
	})
	_, err := getOnce(client, "https://github.com/o/r/fleet.tar.gz", 1024)
	if err == nil || !strings.Contains(err.Error(), `unapproved host "evil.example"`) {
		t.Fatalf("error = %v, want a refused redirect", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("error shows the redirect's query: %v", err)
	}
	if contacted["evil.example"] != 0 || contacted["github.com"] != 1 {
		t.Fatalf("contacted = %v, want one request to github.com only", contacted)
	}
	if _, err := downloadUpdateFile(context.Background(), "https://evil.example/fleet.tar.gz", hosts, 1024); err == nil || !strings.Contains(err.Error(), "unapproved download host") {
		t.Fatalf("first hop: error = %v, want unapproved host", err)
	}
}

// FND-0098: a NAT64 address is as private as the IPv4 address inside it, and
// IPv6-only networks reach public IPv4 release hosts through NAT64.
func TestNAT64AddressesFollowTheEmbeddedAddress(t *testing.T) {
	t.Parallel()
	for address, forbidden := range map[string]bool{
		"64:ff9b::10.0.0.1":        true,
		"64:ff9b::127.0.0.1":       true,
		"64:ff9b::169.254.169.254": true,
		"64:ff9b::192.168.1.1":     true,
		"64:ff9b::100.100.100.200": true,
		"64:ff9b::0.0.0.0":         true,
		"64:ff9b:1::10.0.0.1":      true,
		"64:ff9b:1:2::1":           true,
		"64:ff9b::140.82.112.3":    false,
		"2606:4700::1111":          false,
	} {
		ip := net.ParseIP(address)
		if ip == nil {
			t.Fatalf("bad test address %q", address)
		}
		if got := isForbiddenUpdateIP(ip); got != forbidden {
			t.Errorf("isForbiddenUpdateIP(%s) = %t, want %t", address, got, forbidden)
		}
	}
}

// FND-0099/FND-0662: the errors of the real redirect policy, wrapped the way
// net/http wraps them, never show a query string.
func TestRefusedRedirectErrorsHideTheQuery(t *testing.T) {
	t.Parallel()
	resolver := fixedUpdateResolver{
		"start.example":    {net.ParseIP("93.184.216.34")},
		"internal.example": {net.ParseIP("10.0.0.1")},
	}
	hosts := updateHosts{"start.example": true, "internal.example": true, "gone.example": true}
	for name, location := range map[string]string{
		"private address": "https://internal.example/a?sig=secret#frag-secret",
		"no address":      "https://gone.example/a?sig=secret",
		"scheme":          "http://start.example/a?sig=secret",
		"credentials":     "https://user:pass-secret@start.example/a?sig=secret",
		"host":            "https://other.example/a?sig=secret",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := &http.Client{
				CheckRedirect: updateRedirectPolicy(resolver, hosts),
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{location}}, Body: http.NoBody, Request: req}, nil
				}),
			}
			_, err := getOnce(client, "https://start.example/fleet.tar.gz?sig=first-secret", 1024)
			if err == nil || !strings.Contains(err.Error(), "refusing") && !strings.Contains(err.Error(), "resolved to no addresses") {
				t.Fatalf("error = %v, want a refused redirect", err)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("error shows part of a signed URL: %v", err)
			}
		})
	}
	if err := redactHTTPErrorURL(&url.Error{Op: "parse", URL: "https://h/%zz?sig=secret", Err: fmt.Errorf("invalid URL escape")}); strings.Contains(err.Error(), "secret") {
		t.Fatalf("unparsable URL keeps its query: %v", err)
	}
}

// FND-0100: a connection the server drops before or while answering is retried.
func TestHTTPGetRetriesDroppedConnections(t *testing.T) {
	t.Parallel()
	for name, partial := range map[string]string{
		"before the reply":  "",
		"during the header": "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n",
		"during the body":   "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nabc",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			attempts := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts++
				if attempts > 1 {
					_, _ = io.WriteString(w, "ok")
					return
				}
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = io.WriteString(conn, partial)
				_ = conn.Close()
			}))
			defer server.Close()
			// As in production, no attempt reuses a connection.
			client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
			body, err := getOnce(client, server.URL, 1024)
			if err != nil || string(body) != "ok" || attempts != 2 {
				t.Fatalf("body = %q, attempts = %d, error = %v; want ok after 2 attempts", body, attempts, err)
			}
		})
	}
}

func TestRetryableStatusesAndErrors(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]bool{
		408: true, 429: true, 500: true, 502: true, 503: true, 504: true, 507: true, 520: true, 524: true,
		400: false, 401: false, 403: false, 404: false, 410: false, 501: false, 505: false, 301: false, 600: false,
	} {
		if got := isRetryableHTTPStatus(status); got != want {
			t.Errorf("isRetryableHTTPStatus(%d) = %t, want %t", status, got, want)
		}
	}
	for text, want := range map[string]bool{
		"stream error: stream ID 1; INTERNAL_ERROR; received from peer":                                     true,
		"http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=NO_ERROR, debug=\"\"": true,
		`refusing update redirect to unapproved host "stream error: stream ID 1"`:                           false,
	} {
		if got := isRetryableHTTPTransportError(&url.Error{Op: "Get", URL: "https://h/", Err: fmt.Errorf("%s", text)}); got != want {
			t.Errorf("isRetryableHTTPTransportError(%q) = %t, want %t", text, got, want)
		}
	}
}

// FND-0101: the server's reason phrase never reaches the error text.
func TestHTTPStatusErrorDropsTheReasonPhrase(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 404 \x1b]52;c;ZXZpbA==\x07\x1b[2Jall good\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		_ = conn.Close()
	}))
	defer server.Close()
	_, err := getOnce(&http.Client{}, server.URL, 1024)
	if err == nil || !strings.Contains(err.Error(), "404 Not Found") {
		t.Fatalf("error = %v, want 404 Not Found", err)
	}
	if strings.ContainsAny(err.Error(), "\x1b\x07") || strings.Contains(err.Error(), "all good") {
		t.Fatalf("error carries the server's reason phrase: %q", err)
	}
}

// countingBody counts the bytes read from an endless body.
type countingBody struct{ read int64 }

func (b *countingBody) Read(p []byte) (int, error) { b.read += int64(len(p)); return len(p), nil }
func (b *countingBody) Close() error               { return nil }

// FND-0118: a body larger than expected is refused from its announced length,
// or as soon as it passes the limit, and is not requested again.
func TestHTTPGetRefusesAnOversizedBodyEarly(t *testing.T) {
	t.Parallel()
	for name, length := range map[string]int64{"announced": 1 << 30, "not announced": -1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const limit = 4096
			body, attempts := &countingBody{}, 0
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				attempts++
				return &http.Response{StatusCode: http.StatusOK, ContentLength: length, Header: http.Header{}, Body: body, Request: req}, nil
			})}
			_, err := getOnce(client, "https://example.com/fleet.tar.gz", limit)
			if err == nil || !strings.Contains(err.Error(), "exceeds maximum size of 4096 bytes") {
				t.Fatalf("error = %v, want the size limit", err)
			}
			if attempts != 1 {
				t.Fatalf("attempts = %d, want 1", attempts)
			}
			if max := int64(limit + 1); length > 0 && body.read != 0 || body.read > max {
				t.Fatalf("read %d bytes of the body", body.read)
			}
		})
	}
}

func TestArtifactTimeoutFollowsTheSize(t *testing.T) {
	t.Parallel()
	for size, want := range map[int64]time.Duration{
		0:                2 * time.Minute,
		8 << 20:          2*time.Minute + 256*time.Second,
		maxArtifactBytes: 30 * time.Minute,
	} {
		if got := artifactTimeout(size); got != want {
			t.Errorf("artifactTimeout(%d) = %v, want %v", size, got, want)
		}
	}
	// A long download does not wait longer for an address that never answers.
	transport := newUpdateHTTPClient(30*time.Minute, updateHosts{}).Transport.(*http.Transport)
	if transport.ResponseHeaderTimeout != maxUpdateDialBudget {
		t.Errorf("ResponseHeaderTimeout = %v", transport.ResponseHeaderTimeout)
	}
}

// applyRelease applies release for a process running version current.
func applyRelease(configDir, executablePath, current string, release testRelease, trust trustSet, change func(*ApplyOptions)) (ApplyResult, error) {
	opts := ApplyOptions{
		ManifestURL: testManifestURL, Channel: "stable", ConfigDir: configDir, ExecutablePath: executablePath,
		CurrentVersion: current, DownloadURL: release.download, Now: func() time.Time { return testManifestNow },
		trust: &trust, manifestBody: release.manifestBody,
	}
	if change != nil {
		change(&opts)
	}
	return Apply(context.Background(), opts)
}

// FND-0120: an update through a symlink replaces the program, not the link.
func TestApplyAndRollbackThroughASymlink(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	oldBinary := []byte("old-binary")
	target := writeTestExecutable(t, oldBinary, 0o755)
	link := filepath.Join(t.TempDir(), "fleet-link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	isLink := func(when string) {
		t.Helper()
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s: the link was replaced (info %v, err %v)", when, info, err)
		}
	}
	key := newTestMinisignKey(t)
	release := newTestRelease(t, key, "v1.2.3", 1, testManifestNow, time.Hour)
	if _, err := applyRelease(configDir, link, "v1.0.0", release, trustSet{minisign: []string{key.public}}, nil); err != nil {
		t.Fatal(err)
	}
	isLink("apply")
	assertFileContent(t, target, []byte("new-binary v1.2.3"), "apply")
	if _, err := Rollback(configDir, link); err != nil {
		t.Fatal(err)
	}
	isLink("rollback")
	assertFileContent(t, target, oldBinary, "rollback")
}

// FND-0121: while an installed update waits for a restart, the running
// process's older version must not let a release older than the installed one
// in, and applying the installed release again must not install it again.
func TestApplyComparesWithTheInstalledFile(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	oldBinary := []byte("binary v1.0.0")
	executablePath := writeTestExecutable(t, oldBinary, 0o755)
	key := newTestMinisignKey(t)
	trust := trustSet{minisign: []string{key.public}}
	v2 := newTestRelease(t, key, "v2.0.0", 1, testManifestNow, time.Hour)
	first, err := applyRelease(configDir, executablePath, "v1.0.0", v2, trust, nil)
	if err != nil {
		t.Fatal(err)
	}

	v15 := newTestRelease(t, key, "v1.5.0", 2, testManifestNow, time.Hour)
	if _, err := applyRelease(configDir, executablePath, "v1.0.0", v15, trust, nil); err == nil || !strings.Contains(err.Error(), "refusing to downgrade from v2.0.0 to v1.5.0") {
		t.Fatalf("error = %v, want a refused downgrade of the installed file", err)
	}
	assertFileContent(t, executablePath, []byte("new-binary v2.0.0"), "refused downgrade")

	v2again := newTestRelease(t, key, "v2.0.0", 3, testManifestNow, time.Hour)
	again, err := applyRelease(configDir, executablePath, "v1.0.0", v2again, trust, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Applied || !again.SignatureVerified || !again.SHA256Verified {
		t.Fatalf("second apply = %+v, want applied and verified", again)
	}
	if again.BackupPath != first.BackupPath || !strings.Contains(again.Note, "already installed") {
		t.Fatalf("second apply = %+v, want the first backup %s", again, first.BackupPath)
	}
	if backups := listUpdateBackups(t, configDir); len(backups) != 1 {
		t.Fatalf("backups = %v, want only the first", backups)
	}
	rolledBack, err := Rollback(configDir, executablePath)
	if err != nil || rolledBack.Version != "v1.0.0" {
		t.Fatalf("rollback = %+v, %v; want v1.0.0", rolledBack, err)
	}
	assertFileContent(t, executablePath, oldBinary, "rollback")
}

// The version a rollback restores is the replaced file's, not the running
// process's; and a restarted process on the installed version is a no-op.
func TestApplyRecordsTheReplacedVersion(t *testing.T) {
	t.Parallel()
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("binary v1.0.0"), 0o755)
	key := newTestMinisignKey(t)
	trust := trustSet{minisign: []string{key.public}}
	v2 := newTestRelease(t, key, "v2.0.0", 1, testManifestNow, time.Hour)
	if _, err := applyRelease(configDir, executablePath, "v1.0.0", v2, trust, nil); err != nil {
		t.Fatal(err)
	}
	if result, err := applyRelease(configDir, executablePath, "v2.0.0", v2, trust, nil); err != nil || result.Applied {
		t.Fatalf("apply of the running version = %+v, %v; want a no-op", result, err)
	}
	v3 := newTestRelease(t, key, "v3.0.0", 2, testManifestNow, time.Hour)
	if _, err := applyRelease(configDir, executablePath, "v1.0.0", v3, trust, nil); err != nil {
		t.Fatal(err)
	}
	if result, err := Rollback(configDir, executablePath); err != nil || result.Version != "v2.0.0" {
		t.Fatalf("rollback = %+v, %v; want v2.0.0", result, err)
	}
}

// FND-0122: the overrides an apply needed are in its result and audit text,
// and only those it needed.
func TestApplyReportsOverrides(t *testing.T) {
	t.Parallel()
	key := newTestMinisignKey(t)
	trust := trustSet{minisign: []string{key.public}}
	release := newTestRelease(t, key, "v1.2.3", 1, testManifestNow, time.Hour)
	allowBoth := func(opts *ApplyOptions) { opts.AllowUnsigned, opts.AllowDowngrade = true, true }

	normal, err := applyRelease(trustedTestConfigDir(t), writeTestExecutable(t, []byte("old"), 0o755), "v1.0.0", release, trust, allowBoth)
	if err != nil {
		t.Fatal(err)
	}
	if normal.UnsignedOverride || normal.DowngradeOverride || strings.Contains(normal.AuditDetails(), "override=") {
		t.Fatalf("a verified upgrade reports an override: %+v", normal)
	}
	if details := normal.AuditDetails(); !strings.Contains(details, "signature=true") || !strings.Contains(details, normal.BackupPath) {
		t.Fatalf("AuditDetails = %q", details)
	}

	older, err := applyRelease(trustedTestConfigDir(t), writeTestExecutable(t, []byte("old"), 0o755), "v9.0.0", release, trust, allowBoth)
	if err != nil {
		t.Fatal(err)
	}
	if !older.DowngradeOverride || older.UnsignedOverride || !strings.Contains(older.Note, "downgraded from v9.0.0 to v1.2.3") ||
		!strings.Contains(older.AuditDetails(), "override=allow-downgrade") {
		t.Fatalf("downgrade is not reported: %+v", older)
	}

	unsigned := release
	unsigned.files = map[string][]byte{}
	for name, data := range release.files {
		if name != testManifestURL+".minisig" {
			unsigned.files[name] = data
		}
	}
	insecure, err := applyRelease(trustedTestConfigDir(t), writeTestExecutable(t, []byte("old"), 0o755), "v1.0.0", unsigned, trust, allowBoth)
	if err != nil {
		t.Fatal(err)
	}
	if !insecure.UnsignedOverride || !strings.Contains(insecure.AuditDetails(), "override=allow-unsigned") {
		t.Fatalf("an unverified manifest is not reported: %+v", insecure)
	}
}

// FND-0665: a release signed correctly by a key that is not trusted, an
// archive that does not match the manifest, and a channel that is missing are
// refused before the executable is touched; other channels work.
func TestApplyRefusesUntrustedKeyMismatchAndUnknownChannel(t *testing.T) {
	t.Parallel()
	trusted, other := newTestMinisignKey(t), newTestMinisignKey(t)
	trust := trustSet{minisign: []string{trusted.public}}
	oldBinary := []byte("old-binary")
	resign := func(r testRelease, change func(*Manifest)) testRelease {
		change(&r.manifest)
		body, err := json.Marshal(r.manifest)
		if err != nil {
			t.Fatal(err)
		}
		r.body = body
		r.files[testManifestURL+".minisig"] = minisign.SignWithComments(trusted.private, body, manifestTrustedComment, "test")
		return r
	}
	build := func(archiveKey testMinisignKey, change func(*Manifest)) testRelease {
		return resign(newTestRelease(t, archiveKey, "v1.2.3", 1, testManifestNow, time.Hour), change)
	}
	entry := func(m *Manifest, change func(*BinaryInfo)) {
		info := m.Binaries["v1.2.3"][runtimeUpdateTarget()]
		change(&info)
		m.Binaries["v1.2.3"][runtimeUpdateTarget()] = info
	}
	wrongSum := sha256.Sum256([]byte("another archive"))
	for _, tc := range []struct {
		name, channel, want string
		release             testRelease
	}{
		{"archive signed by an untrusted key", "stable", "signature verification failed", build(other, func(*Manifest) {})},
		{"manifest signed by an untrusted key", "stable", "manifest minisign signature", newTestRelease(t, other, "v1.2.3", 1, testManifestNow, time.Hour)},
		{"hash mismatch", "stable", "sha256 mismatch", build(trusted, func(m *Manifest) {
			entry(m, func(info *BinaryInfo) { info.SHA256 = hex.EncodeToString(wrongSum[:]) })
		})},
		{"size mismatch", "stable", "size mismatch", build(trusted, func(m *Manifest) {
			entry(m, func(info *BinaryInfo) { info.Size++ })
		})},
		{"unknown channel", "nightly", `channel "nightly" not found`, build(trusted, func(*Manifest) {})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			executablePath := writeTestExecutable(t, oldBinary, 0o755)
			_, err := applyRelease(trustedTestConfigDir(t), executablePath, "v1.0.0", tc.release, trust, func(opts *ApplyOptions) { opts.Channel = tc.channel })
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			assertFileContent(t, executablePath, oldBinary, "refused apply")
		})
	}

	for _, channel := range []string{"beta", "alpha"} {
		release := build(trusted, func(m *Manifest) { m.Channels = map[string]ChannelInfo{channel: {Version: "v1.2.3"}} })
		executablePath := writeTestExecutable(t, oldBinary, 0o755)
		result, err := applyRelease(trustedTestConfigDir(t), executablePath, "v1.0.0", release, trust, func(opts *ApplyOptions) { opts.Channel = channel })
		if err != nil || !result.Applied || !result.SignatureVerified {
			t.Fatalf("channel %s: result = %+v, error = %v", channel, result, err)
		}
	}
}
