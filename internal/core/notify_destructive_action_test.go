// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// NotifyDestructiveAction fires the destructive event for a destructive
// command outside the CLI (FND-0478), with the CLI's message shape and no
// paths, and stays quiet for a read or an uninitialised controller.
func TestNotifyDestructiveActionFiresForDestructiveCommandsOnly(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
	}))
	defer srv.Close()

	configDir := filepath.Join(t.TempDir(), "fleet")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := NotifyDestructiveAction(configDir, "file", "rm", "web", "token:ci", "web console"); err != nil {
		t.Fatalf("uninitialised controller: %v", err)
	}
	if err := os.WriteFile(ConfigPath(configDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NewNotifyStore(configDir).Add(NotifyTarget{Kind: NotifyKindWebhook, URL: srv.URL, Events: []string{NotifyEventDestructive}, AllowInternal: true}); err != nil {
		t.Fatal(err)
	}
	if err := NotifyDestructiveAction(configDir, "file", "ls", "web", "token:ci", "web console"); err != nil {
		t.Fatalf("read command: %v", err)
	}
	mu.Lock()
	if len(bodies) != 0 {
		mu.Unlock()
		t.Fatalf("a read or an uninitialised controller notified: %q", bodies)
	}
	mu.Unlock()
	for _, sub := range []string{"rm", "mv", "move", "upload", "extract", "compress"} {
		if !IsDestructiveOperation("file", sub, nil) {
			t.Fatalf("file %s is not classified destructive without arguments", sub)
		}
	}
	if err := NotifyDestructiveAction(configDir, "file", "rm", "web", "token:ci", "web console"); err != nil {
		t.Fatalf("NotifyDestructiveAction: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("got %d deliveries, want 1: %q", len(bodies), bodies)
	}
	want := "destructive operation: fleet file rm on web by token:ci (web console)"
	if !strings.Contains(bodies[0], want) {
		t.Fatalf("delivery %q does not carry %q", bodies[0], want)
	}
}
