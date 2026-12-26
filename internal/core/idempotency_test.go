// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/testutil"
)

// newIdemStore opens a store that releases its keys when the test ends (a
// Get that missed holds its key until Put, or Close).
func newIdemStore(t *testing.T, dir string) *IdempotencyStore {
	t.Helper()
	store := NewIdempotencyStore(dir)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestIdempotencyPutGet(t *testing.T) {
	store := newIdemStore(t, t.TempDir())

	if _, ok := store.Get("missing"); ok {
		t.Fatalf("expected miss for unknown key")
	}

	if err := store.Put("k1", "result-1", time.Hour); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, ok := store.Get("k1")
	if !ok {
		t.Fatalf("expected hit for k1")
	}
	if got != "result-1" {
		t.Fatalf("got %q, want %q", got, "result-1")
	}
}

func TestIdempotencyOverwrite(t *testing.T) {
	store := newIdemStore(t, t.TempDir())
	if err := store.Put("k", "first", time.Hour); err != nil {
		t.Fatalf("Put first: %v", err)
	}
	if err := store.Put("k", "second", time.Hour); err != nil {
		t.Fatalf("Put second: %v", err)
	}
	got, ok := store.Get("k")
	if !ok || got != "second" {
		t.Fatalf("got %q ok=%v, want second", got, ok)
	}
}

func TestIdempotencyExpiry(t *testing.T) {
	dir := t.TempDir()
	store := newIdemStore(t, dir)
	if err := store.Put("k", "value", time.Hour); err != nil {
		t.Fatalf("Put: %v", err)
	}

	// Rewrite the on-disk entry so it is already expired, then confirm Get
	// treats it as a miss and prunes it.
	expirePast(t, IdempotencyPath(dir), "k")

	if _, ok := store.Get("k"); ok {
		t.Fatalf("expected miss for expired key")
	}

	// The expired entry is pruned from disk on the missed Get, under the
	// cross-process lock (see TestIdempotencyGetPrunesOnlyUnderTheLock).
	doc := readDoc(t, IdempotencyPath(dir))
	if _, present := doc.Entries["k"]; present {
		t.Fatalf("expected expired entry to be pruned")
	}
}

// Get dropped an expired entry by writing back the document it had read
// without the cross-process lock, so it could put back a document from
// before another process's Put and lose that entry. It now waits for the
// lock: while another process holds it, Get does not finish.
func TestIdempotencyGetPrunesOnlyUnderTheLock(t *testing.T) {
	dir := t.TempDir()
	store := newIdemStore(t, dir)
	if err := store.Put("k", "value", time.Hour); err != nil {
		t.Fatal(err)
	}
	expirePast(t, IdempotencyPath(dir), "k")

	locked, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		_ = withAdvisoryFileLock(IdempotencyPath(dir)+".lock", func() error {
			close(locked)
			<-release
			// Another process's Put, made while it holds the lock.
			doc := readDoc(t, IdempotencyPath(dir))
			doc.Entries["other"] = idempotencyEntry{Result: "theirs", ExpiresAt: time.Now().Add(time.Hour)}
			data, _ := json.Marshal(doc)
			return os.WriteFile(IdempotencyPath(dir), data, 0o600)
		})
	}()
	<-locked
	go func() {
		defer close(finished)
		if _, ok := store.Get("k"); ok {
			t.Error("expired key hit")
		}
	}()
	select {
	case <-finished:
		close(release)
		t.Fatal("Get rewrote the cache without the cross-process lock")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	<-finished
	doc := readDoc(t, IdempotencyPath(dir))
	if _, present := doc.Entries["k"]; present {
		t.Fatal("expired entry not pruned")
	}
	if doc.Entries["other"].Result != "theirs" {
		t.Fatalf("another process's entry was lost: %+v", doc.Entries)
	}
}

// A retry that arrived while the first run was still going missed the cache
// and ran the command a second time. The key is now in flight from the Get
// that missed it to the Put that stores its result: another process's Get
// waits, then returns that result.
func TestIdempotencyRetryWaitsForTheRunInFlight(t *testing.T) {
	var said bytes.Buffer
	oldLog, oldPoll := idempotencyWaitLog, idempotencyWaitPoll
	idempotencyWaitLog, idempotencyWaitPoll = &said, 10*time.Millisecond
	t.Cleanup(func() { idempotencyWaitLog, idempotencyWaitPoll = oldLog, oldPoll })

	dir := t.TempDir()
	first, retry := newIdemStore(t, dir), newIdemStore(t, dir) // two processes
	if _, ok := first.Get("k"); ok {
		t.Fatal("hit on an empty cache")
	}
	type got struct {
		result string
		ok     bool
	}
	done := make(chan got, 1)
	go func() {
		r, ok := retry.Get("k")
		done <- got{r, ok}
	}()
	select {
	case g := <-done:
		t.Fatalf("the retry did not wait for the run in flight: %+v", g)
	case <-time.After(300 * time.Millisecond):
	}
	if err := first.Put("k", "result", time.Hour); err != nil {
		t.Fatal(err)
	}
	select {
	case g := <-done:
		if !g.ok || g.result != "result" {
			t.Fatalf("the retry got %+v, want the first run's result", g)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the retry still waits after the result was stored")
	}
	if !strings.Contains(said.String(), "waiting for its result") || strings.Count(said.String(), "\n") != 1 {
		t.Fatalf("wait notice = %q", said.String())
	}
	// No lock files are left behind.
	if entries, err := os.ReadDir(filepath.Join(dir, "data", "idempotency-running")); err != nil || len(entries) != 0 {
		t.Fatalf("lock files left: %v %v", entries, err)
	}
}

// A run that ends without a result (a dry run, or a process that died) lets
// the key go: the next Get misses instead of waiting for ever.
func TestIdempotencyKeyIsReleasedWithoutAResult(t *testing.T) {
	oldLog := idempotencyWaitLog
	idempotencyWaitLog = io.Discard
	t.Cleanup(func() { idempotencyWaitLog = oldLog })
	dir := t.TempDir()
	first := newIdemStore(t, dir)
	if _, ok := first.Get("k"); ok {
		t.Fatal("hit on an empty cache")
	}
	// The same store asking again does not wait for itself.
	if _, ok := first.Get("k"); ok {
		t.Fatal("hit on an empty cache")
	}
	_ = first.Close()
	done := make(chan bool, 1)
	go func() {
		_, ok := newIdemStore(t, dir).Get("k")
		done <- ok
	}()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("hit without a result")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a released key is still waited for")
	}
}

// A cache that cannot be read is reported by Lookup, not passed off as a
// miss (Get keeps reporting a miss).
func TestIdempotencyLookupReportsACorruptCache(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(IdempotencyPath(dir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(IdempotencyPath(dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := newIdemStore(t, dir)
	if _, ok, err := store.Lookup("k"); ok || err == nil {
		t.Fatalf("Lookup on a corrupt cache: ok=%v err=%v", ok, err)
	}
	if _, ok := store.Get("k"); ok {
		t.Fatal("Get hit on a corrupt cache")
	}
}

func TestIdempotencyPutRejectsBadInput(t *testing.T) {
	store := newIdemStore(t, t.TempDir())
	if err := store.Put("", "x", time.Hour); err == nil {
		t.Fatalf("expected error for empty key")
	}
	if err := store.Put("k", "x", 0); err == nil {
		t.Fatalf("expected error for non-positive ttl")
	}
	if err := store.Put("k", "x", -time.Second); err == nil {
		t.Fatalf("expected error for negative ttl")
	}
}

func TestIdempotencyGetEmptyKey(t *testing.T) {
	store := newIdemStore(t, t.TempDir())
	if _, ok := store.Get(""); ok {
		t.Fatalf("expected miss for empty key")
	}
}

func TestIdempotencyPersistsAcrossStores(t *testing.T) {
	dir := t.TempDir()
	if err := newIdemStore(t, dir).Put("k", "persisted", time.Hour); err != nil {
		t.Fatalf("Put: %v", err)
	}
	// A fresh store over the same dir reads the persisted file.
	got, ok := newIdemStore(t, dir).Get("k")
	if !ok || got != "persisted" {
		t.Fatalf("got %q ok=%v, want persisted", got, ok)
	}
}

func TestIdempotencyPutPrunesOtherExpired(t *testing.T) {
	dir := t.TempDir()
	store := newIdemStore(t, dir)
	if err := store.Put("stale", "old", time.Hour); err != nil {
		t.Fatalf("Put stale: %v", err)
	}
	expirePast(t, IdempotencyPath(dir), "stale")

	if err := store.Put("fresh", "new", time.Hour); err != nil {
		t.Fatalf("Put fresh: %v", err)
	}
	doc := readDoc(t, IdempotencyPath(dir))
	if _, present := doc.Entries["stale"]; present {
		t.Fatalf("expected stale entry pruned on Put")
	}
	if _, present := doc.Entries["fresh"]; !present {
		t.Fatalf("expected fresh entry retained")
	}
}

func TestIdempotencyFilePermissions(t *testing.T) {
	dir := t.TempDir()
	store := newIdemStore(t, dir)
	if err := store.Put("k", "v", time.Hour); err != nil {
		t.Fatalf("Put: %v", err)
	}
	info, err := os.Stat(IdempotencyPath(dir))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !testutil.PermIs(info, 0o600) {
		t.Fatalf("got perm %o, want 0600", info.Mode().Perm())
	}
}

// expirePast rewrites the entry for key on disk so its ExpiresAt is in the past.
func expirePast(t *testing.T, path, key string) {
	t.Helper()
	doc := readDoc(t, path)
	entry := doc.Entries[key]
	entry.ExpiresAt = time.Now().UTC().Add(-time.Hour)
	doc.Entries[key] = entry
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func readDoc(t *testing.T, path string) idempotencyDocument {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Base(path), err)
	}
	var doc idempotencyDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if doc.Entries == nil {
		doc.Entries = map[string]idempotencyEntry{}
	}
	return doc
}
