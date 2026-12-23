// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package webui

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// FND-0022 / FND-0040 / FND-0052 / FND-0035: a FIFO in a Local folder must be
// refused at once by preview, edit, download, checksum and extract. A plain
// read-only open of a FIFO waits for a writer, which used to strand the
// request (and keep a background console from ever idling out).
func TestLocalReadsDoNotBlockOnAFIFO(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	work := t.TempDir()
	fifo := filepath.Join(work, "pipe.zip")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	// Beside the config dir an extract goes through the private staging copy.
	staged := filepath.Join(filepath.Dir(s.app.ConfigDir), "pipe2.zip")
	if err := syscall.Mkfifo(staged, 0o600); err != nil {
		t.Fatal(err)
	}
	// If a handler does block in open, a writer releases it so the test
	// server can shut down (and the test fails instead of hanging).
	t.Cleanup(func() {
		for range 20 {
			for _, p := range []string{fifo, staged} {
				if f, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					_ = f.Close()
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
	})

	client := &http.Client{Timeout: 5 * time.Second}
	do := func(method, endpoint string, q url.Values) int {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+endpoint+"?"+q.Encode(), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Fleet-Token", s.Token())
		if method == http.MethodPost {
			req.Header.Set("Origin", ts.URL)
		}
		start := time.Now()
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s on a FIFO: %v (after %v)", method, endpoint, err, time.Since(start))
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return res.StatusCode
	}
	for _, ep := range localReadEndpoints {
		if code := do(http.MethodGet, ep.endpoint, readQuery(fifo, ep.extra)); code == http.StatusOK {
			t.Fatalf("%s of a FIFO: 200", ep.endpoint)
		}
	}
	png := filepath.Join(work, "pipe.png")
	if err := syscall.Mkfifo(png, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if f, err := os.OpenFile(png, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = f.Close()
		}
	})
	if code := do(http.MethodGet, "/api/preview", url.Values{"path": {png}, "kind": {"image"}}); code == http.StatusOK {
		t.Fatal("image preview of a FIFO: 200")
	}
	for _, p := range []string{fifo, staged} {
		if code := do(http.MethodPost, "/api/extract", url.Values{"path": {p}}); code == http.StatusOK {
			t.Fatalf("extract of a FIFO %s: 200", p)
		}
	}
	expectNoStaging(t, s.app.ConfigDir)
	if s.activity.inFlight.Load() != 0 {
		t.Fatalf("requests still in flight: %d", s.activity.inFlight.Load())
	}
}
