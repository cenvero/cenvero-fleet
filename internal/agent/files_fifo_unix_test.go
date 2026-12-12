// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

// mkfifo makes a FIFO at path.
func mkfifo(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o666); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
}

// answerWithin runs call and fails the test if it has not returned within a
// few seconds: it is blocked on the FIFO at fifo, which is then opened for
// writing (and closed) to set it free.
func answerWithin(t *testing.T, fifo string, call func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- call() }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
		<-done
		t.Fatalf("the call blocked on the FIFO %s", fifo)
		return nil
	}
}

// FND-0135: file.read, file.probe and file.copy refuse a FIFO instead of
// blocking in open(2) until a writer appears.
func TestReadProbeCopyRefuseFIFO(t *testing.T) {
	noFileRoots(t)
	dir := realTempDir(t)
	fifo := filepath.Join(dir, "pipe")
	mkfifo(t, fifo)
	m := NewFileManager()
	ctx := context.Background()

	err := answerWithin(t, fifo, func() error {
		_, err := m.Read(ctx, proto.FileReadPayload{Path: fifo, Length: 16})
		return err
	})
	if code := rpcCode(err); code != "not_regular" {
		t.Fatalf("read of a FIFO: err = %v, want not_regular", err)
	}

	// With Stat the FIFO is described, as before, and nothing is read.
	var res proto.FileReadResult
	err = answerWithin(t, fifo, func() error {
		var err error
		res, err = m.Read(ctx, proto.FileReadPayload{Path: fifo, Length: 16, Stat: true})
		return err
	})
	if err != nil || res.Entry == nil || res.Entry.Type != proto.FileEntryTypeOther || !res.EOF || len(res.Data) != 0 {
		t.Fatalf("read with stat of a FIFO = %+v, %v; want an 'other' entry and EOF", res, err)
	}

	err = answerWithin(t, fifo, func() error {
		_, err := m.Probe(ctx, proto.FileProbePayload{Path: fifo, Ranges: []proto.FileRange{{Offset: 0, Length: 1}}})
		return err
	})
	if code := rpcCode(err); code != "not_regular" {
		t.Fatalf("probe of a FIFO: err = %v, want not_regular", err)
	}

	err = answerWithin(t, fifo, func() error {
		_, err := m.Copy(ctx, proto.FileCopyPayload{From: fifo, To: filepath.Join(dir, "copy")})
		return err
	})
	if code := rpcCode(err); code != "not_regular" {
		t.Fatalf("copy of a FIFO: err = %v, want not_regular", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "copy")); !os.IsNotExist(err) {
		t.Fatalf("copy of a FIFO created its destination: %v", err)
	}

	// file.stat only describes it.
	var st proto.FileStatResult
	err = answerWithin(t, fifo, func() error {
		var err error
		st, err = m.Stat(ctx, proto.FileStatPayload{Path: fifo})
		return err
	})
	if err != nil || st.Entry.Type != proto.FileEntryTypeOther {
		t.Fatalf("stat of a FIFO = %+v, %v", st, err)
	}
}

// FND-0135: a FIFO swapped in for a regular file after the caller's stat (for
// example between the chunks of a download, which each look the path up
// again) does not block the open, and the descriptor is refused.
func TestOpenNonBlockingRefusesFIFOBehindAStaleStat(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	stale, err := os.Lstat(file) // what the caller saw before the swap
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	mkfifo(t, file)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	err = answerWithin(t, file, func() error {
		f, _, err := openNonBlocking(root, "file", stale, false)
		if err == nil {
			_ = f.Close()
		}
		return err
	})
	if err == nil {
		t.Fatal("a FIFO behind a regular file's stat was opened")
	}
}

// FND-0145: file.list of a FIFO fails at once instead of blocking.
func TestListRefusesFIFO(t *testing.T) {
	noFileRoots(t)
	dir := realTempDir(t)
	fifo := filepath.Join(dir, "pipe")
	mkfifo(t, fifo)
	m := NewFileManager()
	err := answerWithin(t, fifo, func() error {
		_, err := m.List(context.Background(), proto.FileListPayload{Path: fifo})
		return err
	})
	if code := rpcCode(err); code != "list_failed" {
		t.Fatalf("list of a FIFO: err = %v, want list_failed", err)
	}
	// A FIFO inside a listed directory is just an entry.
	res, err := m.List(context.Background(), proto.FileListPayload{Path: dir})
	if err != nil || len(res.Entries) != 1 || res.Entries[0].Type != proto.FileEntryTypeOther {
		t.Fatalf("list of the FIFO's directory = %+v, %v", res, err)
	}
}

// FND-0145: file.tree opens each subdirectory it walks without blocking and
// only if it is still the directory it listed. A subdirectory swapped for a
// FIFO, or for a symlink to another directory, after it was listed is refused
// instead of hanging the channel or walking (and reporting) that directory.
func TestTreeRefusesSubdirectorySwappedAfterListing(t *testing.T) {
	noFileRoots(t)
	for _, swap := range []string{"fifo", "symlink"} {
		t.Run(swap, func(t *testing.T) {
			base := realTempDir(t)
			top := filepath.Join(base, "top")
			sub := filepath.Join(top, "sub")
			elsewhere := filepath.Join(base, "elsewhere")
			for _, d := range []string{sub, elsewhere} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(elsewhere, "secret"), []byte("s"), 0o600); err != nil {
				t.Fatal(err)
			}
			testHookBeforeTreeOpen = func(abs string) {
				if abs != sub {
					return
				}
				if err := os.Rename(sub, filepath.Join(top, "moved")); err != nil {
					t.Error(err)
				}
				var err error
				if swap == "fifo" {
					err = syscall.Mkfifo(sub, 0o666)
				} else {
					// Relative: os.Root follows it (it refuses
					// absolute links on its own).
					err = os.Symlink(filepath.Join("..", "elsewhere"), sub)
				}
				if err != nil {
					t.Error(err)
				}
			}
			t.Cleanup(func() { testHookBeforeTreeOpen = nil })
			m := NewFileManager()
			var res proto.FileTreeResult
			err := answerWithin(t, sub, func() error {
				var err error
				res, err = m.Tree(context.Background(), proto.FileTreePayload{Path: top})
				return err
			})
			if code := rpcCode(err); code != "list_failed" {
				t.Fatalf("tree with %s swapped in: %+v, err = %v; want list_failed", swap, res, err)
			}
		})
	}
}

// FND-0188: log.read refuses a FIFO (and other special files) instead of
// blocking in open(2) or streaming the pipe with no bound.
func TestLogReadRefusesFIFO(t *testing.T) {
	noFileRoots(t)
	dir := realTempDir(t)
	fifo := filepath.Join(dir, "app.log")
	mkfifo(t, fifo)
	err := answerWithin(t, fifo, func() error {
		_, err := defaultLogReader().Read(context.Background(), proto.LogReadPayload{Path: fifo})
		return err
	})
	if code := rpcCode(err); code != "not_regular" {
		t.Fatalf("log.read of a FIFO: err = %v, want not_regular", err)
	}

	// Also while a writer holds the FIFO open (the scan used to wait for it
	// to close).
	r, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if _, err := w.WriteString("line\n"); err != nil {
		t.Fatal(err)
	}
	err = answerWithin(t, fifo, func() error {
		_, err := defaultLogReader().Read(context.Background(), proto.LogReadPayload{Path: fifo})
		return err
	})
	if code := rpcCode(err); code != "not_regular" {
		t.Fatalf("log.read of a FIFO with a writer: err = %v, want not_regular", err)
	}
}
