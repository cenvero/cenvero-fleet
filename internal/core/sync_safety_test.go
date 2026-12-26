// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// recordingPlan is a syncPlan that records every replica operation. Copies and
// content checks run concurrently, hence the mutex.
type recordingPlan struct {
	mu        sync.Mutex
	ops       []string
	removeErr map[string]error
	same      map[string]bool
	checked   []string
}

func (r *recordingPlan) plan(caseInsensitive bool) syncPlan {
	ci := caseInsensitive
	return syncPlan{
		remove: func(rel string, _ fileMeta) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			if err, ok := r.removeErr[rel]; ok {
				delete(r.removeErr, rel)
				r.ops = append(r.ops, "remove-failed "+rel)
				return err
			}
			r.ops = append(r.ops, "remove "+rel)
			return nil
		},
		copy: func(rel string, meta fileMeta) (int64, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.ops = append(r.ops, "copy "+rel)
			return meta.size, nil
		},
		same: func(rel string, _ fileMeta) (bool, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.checked = append(r.checked, rel)
			return r.same[rel], nil
		},
		caseInsensitive: &ci,
	}
}

func regularFiles(names ...string) map[string]fileMeta {
	out := make(map[string]fileMeta, len(names))
	for _, n := range names {
		out[n] = fileMeta{kind: fileKindRegular, size: 1, modUnixNano: 1}
	}
	return out
}

func collectKinds(events *[]SyncEvent) func(SyncEvent) {
	return func(e SyncEvent) { *events = append(*events, e) }
}

func countKind(events []SyncEvent, kind SyncEventKind) int {
	n := 0
	for _, e := range events {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// FND-0252: a first pass must not trust an equal size.
func TestSyncReconcileVerifiesSameSizeContentOnFirstPass(t *testing.T) {
	writer := map[string]fileMeta{
		"changed.txt": {kind: fileKindRegular, size: 5, modUnixNano: 2},
		"same.txt":    {kind: fileKindRegular, size: 5, modUnixNano: 2},
		"empty.txt":   {kind: fileKindRegular, size: 0, modUnixNano: 2},
	}
	replica := map[string]fileMeta{
		"changed.txt": {kind: fileKindRegular, size: 5, modUnixNano: 1},
		"same.txt":    {kind: fileKindRegular, size: 5, modUnixNano: 1},
		"empty.txt":   {kind: fileKindRegular, size: 0, modUnixNano: 1},
	}
	rec := &recordingPlan{same: map[string]bool{"same.txt": true}}
	if !syncReconcile(context.Background(), writer, replica, nil, true, SyncOptions{}, rec.plan(false), newSyncPending(), func(SyncEvent) {}) {
		t.Fatal("pass incomplete")
	}
	if strings.Join(rec.ops, "|") != "copy changed.txt" {
		t.Fatalf("operations = %v, want only copy changed.txt", rec.ops)
	}
	slices.Sort(rec.checked)
	if strings.Join(rec.checked, "|") != "changed.txt|same.txt" {
		t.Fatalf("content checked for %v", rec.checked)
	}
}

func runSyncUntilReady(t *testing.T, rig *transferTestRig, localDir, remoteDir string, opts SyncOptions) []SyncEvent {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	evs := make(chan SyncEvent, 512)
	done := make(chan error, 1)
	opts.Interval = 20 * time.Millisecond
	go func() {
		done <- rig.app.SyncDir(ctx, "loopback", localDir, remoteDir, opts, func(e SyncEvent) { evs <- e })
	}()
	var seen []SyncEvent
	deadline := time.After(5 * time.Second)
	for {
		select {
		case e := <-evs:
			if e.Kind == SyncError {
				t.Fatalf("sync error on %q: %v", e.Path, e.Err)
			}
			seen = append(seen, e)
			if e.Kind == SyncReady {
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatalf("SyncDir returned %v", err)
				}
				return seen
			}
		case <-deadline:
			t.Fatalf("timed out waiting for SyncReady; events %v", seen)
		}
	}
}

func copiedPaths(events []SyncEvent) []string {
	var out []string
	for _, e := range events {
		if e.Kind == SyncCopy {
			out = append(out, e.Path)
		}
	}
	slices.Sort(out)
	return out
}

// FND-0252/FND-0728: a same-size change made while sync was stopped is pushed
// on start, and an identical file is not copied again.
func TestSyncDirPushRefreshesSameSizeChangeOnStart(t *testing.T) {
	rig := quietRig(t)
	localDir := t.TempDir()
	remoteDir := t.TempDir()
	syncWrite(t, filepath.Join(localDir, "version.txt"), "1.2.4")
	syncWrite(t, filepath.Join(localDir, "same.txt"), "same")
	syncWrite(t, filepath.Join(remoteDir, "version.txt"), "1.2.3")
	syncWrite(t, filepath.Join(remoteDir, "same.txt"), "same")
	events := runSyncUntilReady(t, rig, localDir, remoteDir, SyncOptions{})
	syncAssertFile(t, filepath.Join(remoteDir, "version.txt"), "1.2.4")
	if got := copiedPaths(events); strings.Join(got, "|") != "version.txt" {
		t.Fatalf("copied %v, want only version.txt", got)
	}
}

func TestSyncDirPullRefreshesSameSizeChangeOnStart(t *testing.T) {
	rig := quietRig(t)
	remoteDir := t.TempDir()
	localDir := t.TempDir()
	syncWrite(t, filepath.Join(remoteDir, "token"), "secret-B")
	syncWrite(t, filepath.Join(remoteDir, "same.txt"), "same")
	syncWrite(t, filepath.Join(localDir, "token"), "secret-A")
	syncWrite(t, filepath.Join(localDir, "same.txt"), "same")
	events := runSyncUntilReady(t, rig, localDir, remoteDir, SyncOptions{From: SyncFromRemote})
	syncAssertFile(t, filepath.Join(localDir, "token"), "secret-B")
	if got := copiedPaths(events); strings.Join(got, "|") != "token" {
		t.Fatalf("copied %v, want only token", got)
	}
}

// FND-0253: an empty writer deletes nothing; the refusal survives later passes
// (prev = writer) and is reported once; when the writer is repopulated the
// leftover deletion goes through.
func TestSyncReconcileHoldsDeletesForEmptyWriter(t *testing.T) {
	prev := regularFiles("a.txt", "b.txt")
	rec := &recordingPlan{}
	pending := newSyncPending()
	var events []SyncEvent
	empty := map[string]fileMeta{}
	if !syncReconcile(context.Background(), empty, nil, prev, false, SyncOptions{}, rec.plan(false), pending, collectKinds(&events)) {
		t.Fatal("a held pass must not count as failed")
	}
	if syncReconcile(context.Background(), map[string]fileMeta{}, nil, empty, false, SyncOptions{}, rec.plan(false), pending, collectKinds(&events)); len(rec.ops) != 0 {
		t.Fatalf("empty writer deleted replica entries: %v", rec.ops)
	}
	if n := countKind(events, SyncHeld); n != 1 {
		t.Fatalf("held reported %d times, want once: %v", n, events)
	}
	if len(pending.held) != 2 || pending.outstanding() {
		t.Fatalf("held=%v outstanding=%v", pending.held, pending.outstanding())
	}
	// a.txt is back; b.txt is a single ordinary deletion now.
	back := regularFiles("a.txt")
	syncReconcile(context.Background(), back, nil, map[string]fileMeta{}, false, SyncOptions{}, rec.plan(false), pending, collectKinds(&events))
	// a.txt is new relative to prev, so it is copied again.
	if strings.Join(rec.ops, "|") != "remove b.txt|copy a.txt" {
		t.Fatalf("operations = %v, want remove b.txt then copy a.txt", rec.ops)
	}
	if len(pending.held) != 0 {
		t.Fatalf("held set not cleared: %v", pending.held)
	}
}

func TestSyncReconcileCapsMassDeletes(t *testing.T) {
	var many []string
	for i := range 150 {
		many = append(many, fmt.Sprintf("f%03d", i))
	}
	prev := regularFiles(append(many, "keep")...)
	writer := regularFiles("keep")

	rec := &recordingPlan{}
	var events []SyncEvent
	syncReconcile(context.Background(), writer, nil, prev, false, SyncOptions{}, rec.plan(false), newSyncPending(), collectKinds(&events))
	if len(rec.ops) != 0 || countKind(events, SyncHeld) != 1 {
		t.Fatalf("150 deletions not held: ops=%d events=%v", len(rec.ops), events)
	}

	rec = &recordingPlan{}
	syncReconcile(context.Background(), writer, nil, prev, false, SyncOptions{AllowMassDelete: true}, rec.plan(false), newSyncPending(), func(SyncEvent) {})
	if len(rec.ops) != 150 {
		t.Fatalf("--allow-mass-delete removed %d entries, want 150", len(rec.ops))
	}

	// More than half of a 20-entry replica is held too.
	half := regularFiles("a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n", "o", "p", "q", "r", "s", "t")
	rec = &recordingPlan{}
	syncReconcile(context.Background(), regularFiles("a", "b", "c", "d", "e", "f", "g", "h"), nil, half, false, SyncOptions{}, rec.plan(false), newSyncPending(), func(SyncEvent) {})
	if len(rec.ops) != 0 {
		t.Fatalf("12 of 20 deleted without --allow-mass-delete: %v", rec.ops)
	}

	// A small edit in a small tree is not a mass deletion.
	rec = &recordingPlan{}
	syncReconcile(context.Background(), regularFiles("a"), nil, regularFiles("a", "b", "c"), false, SyncOptions{}, rec.plan(false), newSyncPending(), func(SyncEvent) {})
	if strings.Join(rec.ops, "|") != "remove b|remove c" {
		t.Fatalf("small deletion = %v", rec.ops)
	}
}

// FND-0253/FND-0728: a push from an empty local directory leaves a populated
// replica alone and does not claim the mirror is ready.
func TestSyncDirEmptyWriterDoesNotWipeReplica(t *testing.T) {
	rig := quietRig(t)
	localDir := t.TempDir()
	remoteDir := t.TempDir()
	syncWrite(t, filepath.Join(remoteDir, "index.html"), "live site")
	syncWrite(t, filepath.Join(remoteDir, "assets", "app.css"), "css")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	evs := make(chan SyncEvent, 512)
	done := make(chan error, 1)
	go func() {
		done <- rig.app.SyncDir(ctx, "loopback", localDir, remoteDir, SyncOptions{Interval: 20 * time.Millisecond}, func(e SyncEvent) { evs <- e })
	}()
	held, passes := 0, 0
	deadline := time.After(5 * time.Second)
	for passes < 3 {
		select {
		case e := <-evs:
			switch e.Kind {
			case SyncHeld:
				held++
			case SyncPass:
				passes++
			case SyncDelete, SyncReady:
				t.Fatalf("empty writer produced %s %q", e.Kind, e.Path)
			}
		case <-deadline:
			t.Fatal("timed out waiting for passes")
		}
	}
	cancel()
	<-done
	if held != 1 {
		t.Fatalf("held reported %d times over %d passes, want 1", held, passes)
	}
	syncAssertFile(t, filepath.Join(remoteDir, "index.html"), "live site")
	syncAssertFile(t, filepath.Join(remoteDir, "assets", "app.css"), "css")
}

// FND-0253: --dry-run reports and changes nothing, including not creating a
// missing replica root.
func TestSyncDirDryRunChangesNothing(t *testing.T) {
	rig := quietRig(t)
	localDir := t.TempDir()
	remoteDir := t.TempDir()
	syncWrite(t, filepath.Join(localDir, "new.txt"), "new")
	syncWrite(t, filepath.Join(localDir, "changed.txt"), "v2")
	syncWrite(t, filepath.Join(remoteDir, "changed.txt"), "v1")
	syncWrite(t, filepath.Join(remoteDir, "stale.txt"), "stale")
	var events []SyncEvent
	if err := rig.app.SyncDir(context.Background(), "loopback", localDir, remoteDir, SyncOptions{DryRun: true}, collectKinds(&events)); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	var lines []string
	for _, e := range events {
		if e.Kind == SyncCopy || e.Kind == SyncDelete {
			if !e.DryRun {
				t.Fatalf("event %v not marked as dry run", e)
			}
			lines = append(lines, string(e.Kind)+" "+e.Path)
		}
	}
	slices.Sort(lines)
	if strings.Join(lines, "|") != "copy changed.txt|copy new.txt|delete stale.txt" {
		t.Fatalf("dry run reported %v", lines)
	}
	syncAssertFile(t, filepath.Join(remoteDir, "changed.txt"), "v1")
	syncAssertFile(t, filepath.Join(remoteDir, "stale.txt"), "stale")
	if _, err := os.Stat(filepath.Join(remoteDir, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("dry run created new.txt: %v", err)
	}

	missingRemote := filepath.Join(t.TempDir(), "absent")
	if err := rig.app.SyncDir(context.Background(), "loopback", localDir, missingRemote, SyncOptions{DryRun: true}, nil); err != nil {
		t.Fatalf("dry run to a missing remote root: %v", err)
	}
	missingLocal := filepath.Join(t.TempDir(), "absent")
	if err := rig.app.SyncDir(context.Background(), "loopback", missingLocal, remoteDir, SyncOptions{DryRun: true, From: SyncFromRemote}, nil); err != nil {
		t.Fatalf("dry run to a missing local root: %v", err)
	}
	for _, p := range []string{missingRemote, missingLocal} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("dry run created %s: %v", p, err)
		}
	}
	entries, err := os.ReadDir(remoteDir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("dry run changed the replica: %v %v", entries, err)
	}
}

// FND-0254: push skips .git on both sides and does not follow or upload
// symlinks; a replica-only .git is never deleted.
func TestSyncDirPushSkipsGitAndSymlinks(t *testing.T) {
	rig := quietRig(t)
	localDir := t.TempDir()
	remoteDir := t.TempDir()
	syncWrite(t, filepath.Join(localDir, "index.html"), "site")
	syncWrite(t, filepath.Join(localDir, ".git", "config"), "[core]")
	syncWrite(t, filepath.Join(localDir, "vendor", "lib", ".git"), "gitdir: elsewhere")
	if err := os.Symlink(filepath.Join(localDir, "index.html"), filepath.Join(localDir, "link.html")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	syncWrite(t, filepath.Join(remoteDir, ".git", "HEAD"), "ref: main")
	syncWrite(t, filepath.Join(remoteDir, "extra.txt"), "extra")

	events := runSyncUntilReady(t, rig, localDir, remoteDir, SyncOptions{})
	syncAssertFile(t, filepath.Join(remoteDir, "index.html"), "site")
	syncAssertFile(t, filepath.Join(remoteDir, ".git", "HEAD"), "ref: main")
	for _, p := range []string{".git/config", "vendor/lib/.git", "link.html", "extra.txt"} {
		if _, err := os.Lstat(filepath.Join(remoteDir, filepath.FromSlash(p))); !os.IsNotExist(err) {
			t.Errorf("%s on the replica: %v", p, err)
		}
	}
	skipped := false
	for _, e := range events {
		if e.Kind == SyncSkip && e.Path == "link.html" {
			skipped = true
		}
	}
	if !skipped {
		t.Fatalf("symlink not reported as skipped: %v", events)
	}
}

// A name that is not valid UTF-8 cannot travel in a request: it would name
// another file. Sync skips it on both sides, says so, and leaves the replica's
// alone; two such names are never taken for one.
func TestSyncDirSkipsNamesThatAreNotUTF8(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows file names are UTF-16: every one of them has a UTF-8 form")
	}
	rig := quietRig(t)
	for _, from := range []SyncDirection{SyncFromLocal, SyncFromRemote} {
		localDir, remoteDir := t.TempDir(), t.TempDir()
		writer, replica := localDir, remoteDir
		if from == SyncFromRemote {
			writer, replica = remoteDir, localDir
		}
		if err := os.WriteFile(filepath.Join(writer, "caf\xe9.txt"), []byte("latin-1"), 0o600); err != nil {
			t.Skipf("this filesystem refuses the name: %v", err)
		}
		syncWrite(t, filepath.Join(writer, "ok.txt"), "ok")
		syncWrite(t, filepath.Join(writer, "d\xff", "inner.txt"), "inner")
		syncWrite(t, filepath.Join(replica, "old\xe9.txt"), "keep")
		syncWrite(t, filepath.Join(replica, "old\ufffd.txt"), "extra")

		events := runSyncUntilReady(t, rig, localDir, remoteDir, SyncOptions{From: from})
		syncAssertFile(t, filepath.Join(replica, "ok.txt"), "ok")
		syncAssertFile(t, filepath.Join(replica, "old\xe9.txt"), "keep")
		if _, err := os.Lstat(filepath.Join(replica, "old\ufffd.txt")); !os.IsNotExist(err) {
			t.Errorf("from %v: the replica's other file was not mirrored away: %v", from, err)
		}
		entries, err := os.ReadDir(replica)
		if err != nil || len(entries) != 2 {
			t.Errorf("from %v: replica holds %v (%v), want ok.txt and its own skipped file", from, entries, err)
		}
		skipped := map[string]int{}
		for _, e := range events {
			if e.Kind == SyncSkip && strings.Contains(e.Message, "UTF-8") {
				skipped[e.Path]++
			}
		}
		for _, name := range []string{"caf\xe9.txt", "d\xff", "old\xe9.txt"} {
			if skipped[name] != 1 {
				t.Errorf("from %v: %q reported %d times, want once (%v)", from, name, skipped[name], skipped)
			}
		}
	}

	// A one-off directory copy refuses instead of leaving files out.
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "caf\xe9.txt"), nil, 0o600); err != nil {
		t.Skip(err)
	}
	if _, err := rig.app.UploadDir("loopback", src, t.TempDir(), FileTransferOptions{}, nil); err == nil || !strings.Contains(err.Error(), "not valid UTF-8") {
		t.Errorf("UploadDir: %v", err)
	}
	if _, err := rig.app.DownloadDir("loopback", src, t.TempDir(), FileTransferOptions{}, nil); err == nil || !strings.Contains(err.Error(), "not valid UTF-8") {
		t.Errorf("DownloadDir: %v", err)
	}
}

func TestInvalidUTF8Prefix(t *testing.T) {
	for in, want := range map[string]string{
		"a\xff":         "a\xff",
		"a/b\xff/c":     "a/b\xff",
		"a/b\xff/c\xfe": "a/b\xff",
		"plain/path":    "plain/path",
	} {
		if got := invalidUTF8Prefix(in); got != want {
			t.Errorf("invalidUTF8Prefix(%q) = %q, want %q", in, got, want)
		}
	}
}

// FND-0254: a pull never deletes the local checkout's .git, and a replica
// directory that holds one is kept (reported once) instead of failing forever.
func TestSyncDirPullKeepsLocalGit(t *testing.T) {
	rig := quietRig(t)
	remoteDir := t.TempDir()
	localDir := t.TempDir()
	syncWrite(t, filepath.Join(remoteDir, "app.py"), "print()")
	syncWrite(t, filepath.Join(localDir, ".git", "HEAD"), "ref: main")
	syncWrite(t, filepath.Join(localDir, "old", ".git", "HEAD"), "ref: old")
	syncWrite(t, filepath.Join(localDir, "old", "file.txt"), "old")

	events := runSyncUntilReady(t, rig, localDir, remoteDir, SyncOptions{From: SyncFromRemote})
	syncAssertFile(t, filepath.Join(localDir, "app.py"), "print()")
	syncAssertFile(t, filepath.Join(localDir, ".git", "HEAD"), "ref: main")
	syncAssertFile(t, filepath.Join(localDir, "old", ".git", "HEAD"), "ref: old")
	if _, err := os.Stat(filepath.Join(localDir, "old", "file.txt")); !os.IsNotExist(err) {
		t.Fatalf("old/file.txt should be mirrored away: %v", err)
	}
	kept := 0
	for _, e := range events {
		if e.Kind == SyncSkip && e.Path == "old" {
			kept++
		}
	}
	if kept != 1 {
		t.Fatalf("kept directory reported %d times: %v", kept, events)
	}
}

// FND-0255: deleting a path that is already gone is a success, on both sides.
func TestSyncPlanRemoveTreatsAbsentAsDone(t *testing.T) {
	rig := quietRig(t)
	localDir := t.TempDir()
	remoteDir := t.TempDir()
	push := rig.app.makeSyncPlan(context.Background(), "loopback", localDir, remoteDir, SyncOptions{}, false, NativePathStyle())
	pull := rig.app.makeSyncPlan(context.Background(), "loopback", localDir, remoteDir, SyncOptions{From: SyncFromRemote}, true, NativePathStyle())
	for name, plan := range map[string]syncPlan{"push": push, "pull": pull} {
		for _, rel := range []string{"never-created.tmp", "missing-dir/file.txt"} {
			if err := plan.remove(rel, fileMeta{}); !errors.Is(err, errSyncAbsent) {
				t.Errorf("%s remove %s = %v, want errSyncAbsent", name, rel, err)
			}
		}
	}
	// A path that exists but cannot be removed is still an error.
	syncWrite(t, filepath.Join(remoteDir, "full", "x"), "x")
	if err := push.remove("full", fileMeta{kind: fileKindDirectory}); err == nil || errors.Is(err, errSyncAbsent) {
		t.Fatalf("non-empty directory remove = %v, want a real error", err)
	}
}

func TestSyncReconcileAbsentDeleteIsNotRetried(t *testing.T) {
	prev := regularFiles("gone.tmp", "keep")
	rec := &recordingPlan{removeErr: map[string]error{"gone.tmp": errSyncAbsent}}
	pending := newSyncPending()
	var events []SyncEvent
	if !syncReconcile(context.Background(), regularFiles("keep"), nil, prev, false, SyncOptions{}, rec.plan(false), pending, collectKinds(&events)) {
		t.Fatal("an already-absent delete made the pass incomplete")
	}
	if pending.outstanding() || countKind(events, SyncError) != 0 {
		t.Fatalf("absent delete left pending=%v events=%v", pending.deletes, events)
	}
}

// FND-0255 root cause: a writer file that vanished before its upload never
// reached the replica, so the next pass must not try to delete it.
func TestSyncReconcileVanishedSourceIsNotDeletedNextPass(t *testing.T) {
	writer := regularFiles("keep", "t.tmp")
	prev := regularFiles("keep")
	var ops []string
	plan := syncPlan{
		copy: func(rel string, _ fileMeta) (int64, error) {
			ops = append(ops, "copy "+rel)
			return 0, fmt.Errorf("open: %w", os.ErrNotExist)
		},
		remove:             func(rel string, _ fileMeta) error { ops = append(ops, "remove "+rel); return nil },
		transientCopyError: func(err error) bool { return errors.Is(err, os.ErrNotExist) },
	}
	pending := newSyncPending()
	syncReconcile(context.Background(), writer, nil, prev, false, SyncOptions{}, plan, pending, func(SyncEvent) {})
	syncReconcile(context.Background(), regularFiles("keep"), nil, writer, false, SyncOptions{}, plan, pending, func(SyncEvent) {})
	if strings.Join(ops, "|") != "copy t.tmp" {
		t.Fatalf("operations = %v, want only the failed copy", ops)
	}
}

// FND-0256: on a case-insensitive replica a pending delete of a.txt blocks the
// copy of A.txt until the delete succeeds, so the retried delete can never
// remove the freshly copied file.
func TestSyncReconcileCaseInsensitivePendingDeleteBlocksCaseVariant(t *testing.T) {
	prev := regularFiles("a.txt", "keep")
	writer := regularFiles("A.txt", "keep")
	rec := &recordingPlan{removeErr: map[string]error{"a.txt": errors.New("sharing violation")}}
	pending := newSyncPending()
	plan := rec.plan(true)
	if syncReconcile(context.Background(), writer, nil, prev, false, SyncOptions{}, plan, pending, func(SyncEvent) {}) {
		t.Fatal("failed delete reported complete")
	}
	syncReconcile(context.Background(), writer, nil, writer, false, SyncOptions{}, plan, pending, func(SyncEvent) {})
	want := "remove-failed a.txt|remove a.txt|copy A.txt"
	if strings.Join(rec.ops, "|") != want {
		t.Fatalf("operations = %v, want %s", rec.ops, want)
	}
}

// FND-0256: a replica directory that differs from a writer file only in case
// is a type conflict on a case-insensitive replica.
func TestSyncReconcileNoDeleteFoldedTypeConflict(t *testing.T) {
	writer := map[string]fileMeta{"docs": {kind: fileKindRegular, size: 1}}
	replica := map[string]fileMeta{"Docs": {kind: fileKindDirectory}, "Docs/keep.dat": {kind: fileKindRegular, size: 1}}
	rec := &recordingPlan{}
	var events []SyncEvent
	syncReconcile(context.Background(), writer, replica, nil, true, SyncOptions{NoDelete: true}, rec.plan(true), newSyncPending(), collectKinds(&events))
	if len(rec.ops) != 0 || countKind(events, SyncSkip) != 1 {
		t.Fatalf("ops=%v events=%v, want no operation and one conflict report", rec.ops, events)
	}
}

// FND-0257: the push replica's case behaviour is probed on the server, not
// guessed from its path style. The loopback agent serves this machine's
// filesystem, so the probe must agree with the local probe of the same place.
func TestRemoteDirCaseInsensitiveProbesTheFilesystem(t *testing.T) {
	rig := quietRig(t)
	dir := t.TempDir()
	want, err := LocalPathCaseInsensitive(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{dir, filepath.Join(dir, "not", "yet")} {
		got, err := rig.app.remoteDirCaseInsensitive("loopback", NativePathStyle(), target)
		if err != nil {
			t.Fatalf("probe %s: %v", target, err)
		}
		if got != want {
			t.Fatalf("remote probe of %s = %v, local probe = %v", target, got, want)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("probe left entries behind: %v %v", entries, err)
	}
}

// FND-0256/FND-0257 end to end, on a case-insensitive filesystem only: a push
// with --no-delete must not drop the writer file "docs" into the replica's
// "Docs" directory.
func TestSyncDirPushNoDeleteCaseInsensitiveConflict(t *testing.T) {
	probeDir := t.TempDir()
	if folds, err := LocalPathCaseInsensitive(probeDir); err != nil || !folds {
		t.Skip("needs a case-insensitive filesystem")
	}
	rig := quietRig(t)
	localDir := t.TempDir()
	remoteDir := t.TempDir()
	syncWrite(t, filepath.Join(localDir, "docs"), "file")
	syncWrite(t, filepath.Join(remoteDir, "Docs", "keep.dat"), "keep")
	events := runSyncUntilReady(t, rig, localDir, remoteDir, SyncOptions{NoDelete: true})
	syncAssertFile(t, filepath.Join(remoteDir, "Docs", "keep.dat"), "keep")
	if _, err := os.Stat(filepath.Join(remoteDir, "Docs", "docs")); !os.IsNotExist(err) {
		t.Fatalf("writer file was uploaded into the replica directory: %v", err)
	}
	if got := copiedPaths(events); len(got) != 0 {
		t.Fatalf("copied %v", got)
	}
	if countKind(events, SyncSkip) != 1 {
		t.Fatalf("conflict not reported: %v", events)
	}
}

// FND-0258: a cancelled context stops a pass between operations.
func TestSyncReconcileStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := &recordingPlan{}
	prev := regularFiles("old1", "old2", "keep")
	writer := regularFiles("keep", "new1", "new2")
	if syncReconcile(ctx, writer, nil, prev, false, SyncOptions{}, rec.plan(false), newSyncPending(), func(SyncEvent) {}) {
		t.Fatal("a cancelled pass reported complete")
	}
	if len(rec.ops) != 0 {
		t.Fatalf("cancelled pass still ran %v", rec.ops)
	}
}
