// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

func TestEditResultCacheBoundsEntriesAndOriginals(t *testing.T) {
	t.Parallel()
	now := time.Now()
	c := newEditResultCache(3, 10, time.Minute)
	c.put("a", "/f", proto.FileEditResult{NewSHA256: "1", Original: []byte("123456")}, now)
	c.put("b", "/f", proto.FileEditResult{NewSHA256: "2", Original: []byte("123456")}, now)
	// Over the 10-byte budget: a's original is dropped, its result is kept.
	a, ok := c.get("a", "/f", now)
	if !ok || a.NewSHA256 != "1" || a.Original != nil {
		t.Fatalf("a = %+v, %v", a, ok)
	}
	if b, _ := c.get("b", "/f", now); string(b.Original) != "123456" {
		t.Fatalf("b lost its original: %+v", b)
	}
	c.put("big", "/f", proto.FileEditResult{Original: make([]byte, 11)}, now)
	if big, _ := c.get("big", "/f", now); big.Original != nil {
		t.Fatal("an original over the whole budget must not be kept")
	}
	c.put("d", "/f", proto.FileEditResult{}, now)
	if _, ok := c.get("a", "/f", now); ok {
		t.Fatal("the oldest entry should be evicted past 3 entries")
	}
	if _, ok := c.get("b", "/other", now); ok {
		t.Fatal("an id must only match the path it was used with")
	}
	if _, ok := c.get("b", "/f", now.Add(2*time.Minute)); ok {
		t.Fatal("entries must expire")
	}
	if c.origBytes < 0 || c.origBytes > 10 {
		t.Fatalf("origBytes = %d", c.origBytes)
	}
}

// FND-0154: a retry of an edit (same EditID) that arrives while the first
// attempt is still running waits for it and gets its result. It used to miss
// the cache, wait on the file's lock and then apply the insert a second time.
func TestEditRetryDuringFirstAttemptGetsItsResult(t *testing.T) {
	if err := SetAllowedFileRoots(nil); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "app.conf")
	if err := os.WriteFile(path, []byte("a\nb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := NewFileManager().(*fileManager)
	p := proto.FileEditPayload{
		Path:   path,
		EditID: "edit-retry-" + filepath.Base(dir),
		Ops:    []proto.FileEditOp{{Kind: proto.FileEditOpInsert, Line: 1, Text: "inserted"}},
	}
	release := make(chan struct{})
	entered := make(chan struct{})
	testHookBeforeEditInstall = func() {
		close(entered)
		<-release
	}
	t.Cleanup(func() { testHookBeforeEditInstall = nil })

	type outcome struct {
		res proto.FileEditResult
		err error
	}
	first, retry := make(chan outcome, 1), make(chan outcome, 1)
	go func() {
		res, err := m.Edit(context.Background(), p)
		first <- outcome{res, err}
	}()
	<-entered
	testHookBeforeEditInstall = nil // the retry must not block in the hook
	go func() {
		res, err := m.Edit(context.Background(), p)
		retry <- outcome{res, err}
	}()
	// Wait until the retry is queued on the file's edit lock.
	deadline := time.Now().Add(5 * time.Second)
	for {
		editLocks.mu.Lock()
		l := editLocks.m[path]
		queued := l != nil && l.refs == 2
		editLocks.mu.Unlock()
		if queued {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the retry never reached the edit lock")
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	a, b := <-first, <-retry
	if a.err != nil || b.err != nil {
		t.Fatalf("first: %v; retry: %v", a.err, b.err)
	}
	if b.res.NewSHA256 != a.res.NewSHA256 || b.res.OldSHA256 != a.res.OldSHA256 {
		t.Fatalf("retry result %+v differs from the first %+v", b.res, a.res)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "a\ninserted\nb\n" {
		t.Fatalf("file = %q, want the insert applied once", got)
	}
}
