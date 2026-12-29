// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package fsx

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Whoever reads a file while it is replaced again and again always gets one of its
// contents, whole, and never an error.
func TestReadFileWhileItIsReplaced(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.json")
	if err := WritePrivate(path, []byte("content")); err != nil {
		t.Fatal(err)
	}
	stop, failed := make(chan struct{}), make(chan error, 1)
	go func() {
		defer close(failed)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := WritePrivate(path, []byte("content")); err != nil {
				failed <- err
				return
			}
		}
	}()
	reads := 0
	for end := time.Now().Add(1500 * time.Millisecond); time.Now().Before(end); reads++ {
		if got, err := ReadFile(path); err != nil || string(got) != "content" {
			t.Errorf("after %d reads: %q, %v", reads, got, err)
			break
		}
	}
	close(stop)
	if err := <-failed; err != nil {
		t.Errorf("writing failed: %v", err)
	}
}

func TestReadFileReportsOtherErrorsAtOnce(t *testing.T) {
	t.Parallel()
	began := time.Now()
	if _, err := ReadFile(filepath.Join(t.TempDir(), "none")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(began) >= readPatience {
		t.Fatal("a missing file was waited for")
	}
	if _, err := Patiently(func() (int, error) { return 0, os.ErrPermission }); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("err = %v", err)
	}
}
