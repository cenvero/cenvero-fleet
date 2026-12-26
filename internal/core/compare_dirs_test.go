// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestTwoFoldersAreCompared(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	a, b := t.TempDir(), t.TempDir()
	for name, text := range map[string]string{"same.txt": "one", "sub/same.txt": "two", "size.txt": "long text", "content.txt": "aaaa", "gone/x": "12", "gone/deep/y": "345", "empty.txt": "", "kind/file": "x"} {
		syncWrite(t, filepath.Join(a, filepath.FromSlash(name)), text)
	}
	for name, text := range map[string]string{"same.txt": "one", "sub/same.txt": "two", "size.txt": "short", "content.txt": "bbbb", "empty.txt": "", "kind": "a file", "new.txt": "new", ".git/config": "x"} {
		syncWrite(t, filepath.Join(b, filepath.FromSlash(name)), text)
	}
	want := DirComparison{
		OnlyA:     []ComparedEntry{{Path: "gone", Folder: true, Bytes: 5, Files: 2}},
		OnlyB:     []ComparedEntry{{Path: "new.txt", Bytes: 3}},
		Different: []DifferentEntry{{Path: "content.txt", BytesA: 4, BytesB: 4}, {Path: "kind", FolderA: true, BytesB: 6}, {Path: "size.txt", BytesA: 9, BytesB: 5}},
		Same:      []ComparedEntry{{Path: "empty.txt"}, {Path: "same.txt", Bytes: 3}, {Path: "sub/same.txt", Bytes: 3}},
		Unsure:    []ComparedEntry{}, Counts: ComparedCounts{OnlyA: 1, OnlyB: 1, Different: 3, Same: 3}, Skipped: 1,
	}
	// This computer with a server, and a server with a server.
	for _, x := range []Place{{Path: a}, {Server: "loopback", Path: a}} {
		got, err := rig.app.CompareDirs(t.Context(), x, Place{Server: "loopback", Path: b}, 100)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%+v:\n got %+v\nwant %+v", x, got, want)
		}
	}
	// The lists are cut, the numbers are not; what is different comes first.
	got, err := rig.app.CompareDirs(t.Context(), Place{Path: a}, Place{Path: b}, 4)
	if err != nil || !got.More || len(got.Different) != 3 || len(got.OnlyA) != 1 || len(got.OnlyB)+len(got.Same) != 0 || got.Counts.Same != 3 {
		t.Errorf("%+v, %v", got, err)
	}
	if _, err := rig.app.CompareDirs(t.Context(), Place{Path: a}, Place{Server: "loopback", Path: filepath.Join(b, "none")}, 10); err == nil {
		t.Error("a folder that does not exist was compared")
	}
}

// A file that cannot be read is neither the same nor different.
func TestWhatCannotBeComparedIsUnsure(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a file this user may not read")
	}
	rig := quietRig(t)
	a, b := t.TempDir(), t.TempDir()
	syncWrite(t, filepath.Join(a, "secret"), "abcd")
	syncWrite(t, filepath.Join(b, "secret"), "abcd")
	if err := os.Chmod(filepath.Join(b, "secret"), 0); err != nil {
		t.Fatal(err)
	}
	got, err := rig.app.CompareDirs(t.Context(), Place{Path: a}, Place{Server: "loopback", Path: b}, 10)
	if err != nil || len(got.Unsure) != 1 || len(got.Same)+len(got.Different) != 0 {
		t.Errorf("%+v, %v", got, err)
	}
}

// Deletions that were held are made after a yes, once, and only those.
func TestHeldDeletionsAreAllowedOnce(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	from, to := t.TempDir(), t.TempDir()
	syncWrite(t, filepath.Join(to, "old.txt"), "x")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	evs, done := make(chan SyncEvent, 512), make(chan error, 1)
	yes := make(chan bool, 1)
	go func() {
		done <- rig.app.SyncDir(ctx, "loopback", from, to, SyncOptions{Interval: 10 * time.Millisecond, AllowHeld: func() bool {
			select {
			case <-yes:
				return true
			default:
				return false
			}
		}}, func(e SyncEvent) { evs <- e })
	}()
	next := func(kind SyncEventKind) SyncEvent {
		t.Helper()
		for {
			select {
			case e := <-evs:
				if e.Kind == kind {
					return e
				}
			case <-time.After(20 * time.Second):
				t.Fatalf("%s never came", kind)
			}
		}
	}
	if held := next(SyncHeld); held.Count != 1 || !strings.Contains(held.Reason, "empty") {
		t.Fatalf("%+v", held)
	}
	if pass := next(SyncPass); pass.Count != 1 || pass.Files != 0 {
		t.Errorf("%+v", pass)
	}
	syncAssertFile(t, filepath.Join(to, "old.txt"), "x")
	yes <- true
	if gone := next(SyncDelete); gone.Path != "old.txt" {
		t.Errorf("%+v", gone)
	}
	if pass := next(SyncPass); pass.Count != 0 {
		t.Errorf("%+v", pass)
	}
	syncWrite(t, filepath.Join(from, "a.txt"), "a")
	if work := next(SyncWork); work.Count != 1 {
		t.Errorf("%+v", work)
	}
	next(SyncCopy)
	cancel()
	<-done
}
