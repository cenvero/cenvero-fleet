// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package logs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

// TestServiceStoreConcurrentAppendsDoNotDuplicate: AppendFrom took no lock, so
// two readers of one service log (a `fleet logs --follow` and a second
// `fleet logs`) read the same cursor and both appended the same lines
// (FND-0568).
func TestServiceStoreConcurrentAppendsDoNotDuplicate(t *testing.T) {
	root := filepath.Join(t.TempDir(), "_aggregated")
	lines := make([]proto.LogLine, 200)
	for i := range lines {
		lines[i] = proto.LogLine{Number: i + 1, Text: fmt.Sprintf("line %d", i+1)}
	}
	for round := 0; round < 10; round++ {
		service := fmt.Sprintf("svc-%d", round)
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for w := 0; w < 8; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// A store per writer, as separate processes would have, each
				// caching the same read of the remote log.
				store := NewServiceStore(root, 1<<30, 3, time.Hour)
				for k := 0; k < 3; k++ {
					if err := store.Append("web-01", service, lines); err != nil {
						errs <- err
						return
					}
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		res, err := NewServiceStore(root, 1<<30, 3, time.Hour).Read("web-01", service, "", 1000)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Lines) != len(lines) {
			t.Fatalf("round %d: cached %d lines from %d remote lines (duplicates)", round, len(res.Lines), len(lines))
		}
	}
}

// TestServiceStoreSkipsAStaleRead: of two readers racing on one service log,
// the one that read first may append last. Its read ends before the cursor,
// which looked like a rotation, so every line in it was cached again
// (FND-0568). A read whose lines match the cursor's fingerprints is now
// recognised as stale.
func TestServiceStoreSkipsAStaleRead(t *testing.T) {
	store := NewServiceStore(filepath.Join(t.TempDir(), "_aggregated"), 1<<30, 3, time.Hour)
	lines := make([]proto.LogLine, 200)
	for i := range lines {
		lines[i] = proto.LogLine{Number: i + 1, Text: fmt.Sprintf("line %d", i+1)}
	}
	if err := store.Append("web-01", "nginx", lines); err != nil {
		t.Fatal(err)
	}
	stale := append([]proto.LogLine(nil), lines[149:197]...)
	stale[len(stale)-1].Text = "line 1" // still being written when it was read
	if err := store.Append("web-01", "nginx", stale); err != nil {
		t.Fatal(err)
	}
	res, err := store.Read("web-01", "nginx", "", 1000)
	if err != nil || len(res.Lines) != len(lines) {
		t.Fatalf("after a stale read the cache holds %d lines (%v), want %d", len(res.Lines), err, len(lines))
	}
	// A rotated log whose new lines differ is still cached.
	rotated := []proto.LogLine{{Number: 195, Text: "new 195"}, {Number: 196, Text: "new 196"}}
	if err := store.Append("web-01", "nginx", rotated); err != nil {
		t.Fatal(err)
	}
	if res, _ := store.Read("web-01", "nginx", "", 1000); len(res.Lines) != len(lines)+2 {
		t.Fatalf("a rotated log was not cached: %d lines", len(res.Lines))
	}
}

// TestServiceStoreSurvivesABrokenCursor: the cursor was rewritten in place, so a
// full disk or a crash could leave it empty or partial, and then every read of
// that service's logs failed until the cache expired (FND-0568).
func TestServiceStoreSurvivesABrokenCursor(t *testing.T) {
	for _, content := range []string{"", `{"last_remote_line":1`, "\x00\x00"} {
		root := filepath.Join(t.TempDir(), "_aggregated")
		store := NewServiceStore(root, 1<<20, 3, time.Hour)
		if err := store.Append("web-01", "nginx", []proto.LogLine{{Number: 1, Text: "one"}}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(store.cursorPath("web-01", "nginx"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := store.Append("web-01", "nginx", []proto.LogLine{{Number: 1, Text: "one"}, {Number: 2, Text: "two"}}); err != nil {
			t.Fatalf("Append over cursor %q: %v", content, err)
		}
		res, err := store.Read("web-01", "nginx", "", 10)
		if err != nil || len(res.Lines) == 0 || res.Lines[len(res.Lines)-1].Text != "two" {
			t.Fatalf("Read after cursor %q = %+v, %v", content, res.Lines, err)
		}
		data, err := os.ReadFile(store.cursorPath("web-01", "nginx"))
		if err != nil {
			t.Fatal(err)
		}
		var cursor logCursor
		if err := json.Unmarshal(data, &cursor); err != nil || cursor.LastRemoteLine != 2 {
			t.Fatalf("cursor not rewritten whole: %q (%v)", data, err)
		}
	}
}

// TestServiceStoreCursorWriteLeavesNoTempFiles: the cursor is replaced in one
// step and nothing is left beside it.
func TestServiceStoreCursorWriteLeavesNoTempFiles(t *testing.T) {
	root := filepath.Join(t.TempDir(), "_aggregated")
	store := NewServiceStore(root, 1<<20, 3, time.Hour)
	for i := 1; i <= 3; i++ {
		if err := store.Append("web-01", "nginx", []proto.LogLine{{Number: i, Text: fmt.Sprint(i)}}); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, "web-01"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		switch e.Name() {
		case "nginx.log", "nginx.cursor.json", "nginx.lock":
		default:
			t.Fatalf("unexpected file %s beside the cache", e.Name())
		}
	}
}
