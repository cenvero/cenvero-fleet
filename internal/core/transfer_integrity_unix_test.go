// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package core

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// FND-0241: a FIFO with no writer used to block the upload in open(2) for ever
// (and with a writer, upload whatever its stat size said: nothing).
func TestUploadRefusesAFIFOWithoutBlocking(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	fifo := filepath.Join(t.TempDir(), "stdin")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	remote := filepath.Join(t.TempDir(), "app.conf")
	if err := os.WriteFile(remote, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := rig.app.UploadFile("loopback", fifo, remote, FileTransferOptions{}, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("upload of a FIFO = %v", err)
		}
	case <-time.After(10 * time.Second):
		// Unblock the stuck open so the goroutine can finish.
		if w, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
			_ = w.Close()
		}
		<-done
		t.Fatal("upload of a FIFO blocked in open")
	}
	if got, _ := os.ReadFile(remote); string(got) != "keep me" {
		t.Fatalf("remote file now %q", got)
	}
}

// downloadSidecar is the resumable sidecar name a download of remote into
// local uses.
func downloadSidecar(t *testing.T, remote, local string) string {
	t.Helper()
	st, err := os.Stat(remote)
	if err != nil {
		t.Fatal(err)
	}
	id := transferIDFor("loopback:"+remote, st.Size(), fmt.Sprintf("%d", st.ModTime().UnixNano()))
	return filepath.Join(filepath.Dir(local), "."+filepath.Base(local)+".fleet-"+id+".part")
}

// FND-0440: a hard link planted at the predictable sidecar name (here to
// another of the operator's files, the case a local user can set up where
// links to foreign files are allowed) must not be opened and overwritten.
func TestDownloadDoesNotWriteIntoAPlantedSidecar(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	remote := filepath.Join(t.TempDir(), "secret.bin")
	data := randomBytes(t, 192<<10)
	if err := os.WriteFile(remote, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, plant := range map[string]func(sidecar, victim string) error{
		"hard link": func(sidecar, victim string) error { return os.Link(victim, sidecar) },
		"symlink":   func(sidecar, victim string) error { return os.Symlink(victim, sidecar) },
	} {
		t.Run(name, func(t *testing.T) {
			localDir := t.TempDir()
			local := filepath.Join(localDir, "secret.bin")
			victim := filepath.Join(localDir, "victim.txt")
			if err := os.WriteFile(victim, []byte("the operator's own file"), 0o600); err != nil {
				t.Fatal(err)
			}
			sidecar := downloadSidecar(t, remote, local)
			if err := plant(sidecar, victim); err != nil {
				t.Fatal(err)
			}
			_, err := rig.app.DownloadFile("loopback", remote, local, FileTransferOptions{ChunkSize: 64 << 10}, nil)
			if got, _ := os.ReadFile(victim); string(got) != "the operator's own file" {
				t.Fatal("the planted sidecar's target was overwritten")
			}
			if err != nil {
				t.Fatalf("download next to a planted sidecar: %v", err)
			}
			if got, _ := os.ReadFile(local); !bytes.Equal(got, data) {
				t.Fatal("downloaded content differs")
			}
		})
	}
}

// A sidecar readable by others is not reused either; one this user left
// behind privately is, so resume keeps working.
func TestDownloadResumesOnlyFromAPrivateSidecar(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	remote := filepath.Join(t.TempDir(), "big.bin")
	data := randomBytes(t, 256<<10)
	if err := os.WriteFile(remote, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode   os.FileMode
		resume bool
	}{{0o600, true}, {0o644, false}} {
		localDir := t.TempDir()
		local := filepath.Join(localDir, "big.bin")
		sidecar := downloadSidecar(t, remote, local)
		if err := os.WriteFile(sidecar, data[:128<<10], 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(sidecar, tc.mode); err != nil {
			t.Fatal(err)
		}
		rig.fileMgr.resetCalls()
		if _, err := rig.app.DownloadFile("loopback", remote, local, FileTransferOptions{Parallel: 1, ChunkSize: 64 << 10}, nil); err != nil {
			t.Fatalf("mode %o: %v", tc.mode, err)
		}
		if got, _ := os.ReadFile(local); !bytes.Equal(got, data) {
			t.Fatalf("mode %o: content differs", tc.mode)
		}
		// 4 chunks; the first comes with the stat. A resume probes the second
		// and reads only the last two.
		if resumed := rig.fileMgr.callCount("probe") == 1 && rig.fileMgr.callCount("read") == 3; resumed != tc.resume {
			t.Fatalf("mode %o: probe=%d read=%d, want resume=%v", tc.mode, rig.fileMgr.callCount("probe"), rig.fileMgr.callCount("read"), tc.resume)
		}
		if tc.mode != 0o600 {
			if _, err := os.Stat(sidecar); err != nil {
				t.Fatalf("mode %o: the foreign sidecar was removed: %v", tc.mode, err)
			}
		}
	}
}

func TestOwnedWithOneLink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a := filepath.Join(dir, "a")
	if err := os.WriteFile(a, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(a)
	if !ownedWithOneLink(st) {
		t.Fatal("own single-link file rejected")
	}
	if err := os.Link(a, filepath.Join(dir, "b")); err != nil {
		t.Fatal(err)
	}
	st, _ = os.Stat(a)
	if ownedWithOneLink(st) {
		t.Fatal("hard-linked file accepted")
	}
}
