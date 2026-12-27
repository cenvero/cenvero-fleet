// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The archive tool works in the folder that was opened, not in what has been
// given its name since.
func TestCompressLocalFolderStaysInTheOpenedFolder(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no path for an open folder here")
	}
	app := newArchiveTestApp(t)
	top := t.TempDir()
	dir := filepath.Join(top, "dir")
	for d, content := range map[string]string{dir: "real", dir + ".decoy": "DECOY"} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir+".decoy", dir); err != nil {
		t.Fatal(err)
	}
	if err := app.CompressLocalFolder(root, dir, []string{"a.txt"}, "a.tar", "tar", CompressOptions{}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir+".old", "a.tar"))
	if err != nil || !strings.Contains(string(b), "real") || strings.Contains(string(b), "DECOY") {
		t.Fatalf("archive in the opened folder: %d bytes, %v", len(b), err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("the other folder was written to: %v %v", entries, err)
	}
}

// Every format extracts from an opened archive into an opened folder.
func TestExtractLocalArchiveUsesTheOpenedFolder(t *testing.T) {
	app := newArchiveTestApp(t)
	for _, format := range []string{"zip", "tar", "tar.gz", "tar.bz2", "tar.xz"} {
		t.Run(format, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "dir")
			if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o700); err != nil {
				t.Fatal(err)
			}
			member := filepath.Join(dir, "sub", "a.txt")
			if err := os.WriteFile(member, []byte("member"), 0o600); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(dir, "a."+format)
			if err := app.CompressPaths("", dir, []string{"sub"}, "a."+format, format); err != nil {
				t.Skipf("cannot build a %s archive here: %v", format, err)
			}
			if err := os.RemoveAll(filepath.Join(dir, "sub")); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(archive)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if err := app.ExtractLocalArchive(f, archive, root); err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(member); err != nil || string(b) != "member" {
				t.Fatalf("extracted member: %q %v", b, err)
			}
		})
	}
}

func TestCopyLocalTreeInRefusesItself(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "a", "dst"), 0o700); err != nil {
		t.Fatal(err)
	}
	from, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := os.OpenRoot(filepath.Join(src, "a", "dst"))
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	if err := CopyLocalTreeIn(from, to, nil, nil); err == nil || !strings.Contains(err.Error(), "into itself") {
		t.Fatalf("copy into a subfolder: %v, want a refusal", err)
	}
}

// recordingAccess opens the local side of a transfer below one folder and
// refuses every source once deny is set.
type recordingAccess struct {
	opened []string
	deny   error
}

func (r *recordingAccess) OpenParent(path string) (*os.Root, error) {
	r.opened = append(r.opened, path)
	return os.OpenRoot(filepath.Dir(path))
}

func (r *recordingAccess) OpenTree(path string, _ os.FileMode, _ bool) (*os.Root, error) {
	r.opened = append(r.opened, path)
	return os.OpenRoot(path)
}

func (r *recordingAccess) CheckSource(string, os.FileInfo) error { return r.deny }

func TestTransfersUseTheGivenLocalAccess(t *testing.T) {
	rig := quietRig(t)
	remote, local := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(remote, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one.txt", filepath.Join("sub", "two.txt")} {
		if err := os.WriteFile(filepath.Join(remote, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	access := &recordingAccess{}
	opts := FileTransferOptions{Local: access}
	single := filepath.Join(local, "single.txt")
	if _, err := rig.app.DownloadFile("loopback", filepath.Join(remote, "one.txt"), single, opts, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.app.DownloadDir("loopback", remote, local, opts, nil); err != nil {
		t.Fatal(err)
	}
	if len(access.opened) != 2 || access.opened[0] != single || access.opened[1] != local {
		t.Fatalf("opened %v, want the file and the folder", access.opened)
	}
	for name, want := range map[string]string{"single.txt": "one.txt", "one.txt": "one.txt", filepath.Join("sub", "two.txt"): filepath.Join("sub", "two.txt")} {
		if b, err := os.ReadFile(filepath.Join(local, name)); err != nil || string(b) != want {
			t.Fatalf("%s = %q %v, want %q", name, b, err, want)
		}
	}
	access.deny = errors.New("denied")
	target := filepath.Join(remote, "up.txt")
	if _, err := rig.app.UploadFile("loopback", single, target, opts, nil); !errors.Is(err, access.deny) {
		t.Fatalf("upload: %v, want the refusal", err)
	}
	if _, err := os.Lstat(target); err == nil {
		t.Fatal("a refused source was uploaded")
	}
}

// elsewhere opens one folder, whatever it is asked for.
type elsewhere struct {
	recordingAccess
	folder string
}

func (e *elsewhere) OpenTree(string, os.FileMode, bool) (*os.Root, error) {
	return os.OpenRoot(e.folder)
}

// A sync only changes the local folder that was opened for it, and sends no
// file that is refused.
func TestSyncUsesTheGivenLocalAccess(t *testing.T) {
	rig := quietRig(t)
	run := func(local, remote string, opts SyncOptions) (problems []error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		opts.Interval = 10 * time.Millisecond
		err := rig.app.SyncDir(ctx, "loopback", local, remote, opts, func(e SyncEvent) {
			if e.Kind == SyncError {
				problems = append(problems, e.Err)
			}
			if e.Kind == SyncReady || e.Kind == SyncError {
				cancel()
			}
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		return problems
	}
	remote, named, opened := t.TempDir(), t.TempDir(), t.TempDir()
	syncWrite(t, filepath.Join(remote, "a.txt"), "alpha")
	syncWrite(t, filepath.Join(remote, "sub", "b.txt"), "beta")
	syncWrite(t, filepath.Join(opened, "a.txt"), "alpha")
	syncWrite(t, filepath.Join(opened, "stale.txt"), "old")
	syncWrite(t, filepath.Join(named, "left.txt"), "alone")
	if problems := run(named, remote, SyncOptions{From: SyncFromRemote, Local: &elsewhere{folder: opened}}); problems != nil {
		t.Fatal(problems)
	}
	syncAssertFile(t, filepath.Join(opened, "a.txt"), "alpha")
	syncAssertFile(t, filepath.Join(opened, "sub", "b.txt"), "beta")
	if _, err := os.Lstat(filepath.Join(opened, "stale.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("what the server does not have was kept: %v", err)
	}
	if entries, err := os.ReadDir(named); err != nil || len(entries) != 1 {
		t.Errorf("the folder of that name was changed: %v, %v", entries, err)
	}

	deny := errors.New("denied")
	for name, there := range map[string]string{"new": "", "the same size": "XXXXX"} {
		target := t.TempDir()
		if there != "" {
			syncWrite(t, filepath.Join(target, "left.txt"), there)
		}
		access := &recordingAccess{deny: deny}
		if problems := run(named, target, SyncOptions{Local: access}); len(problems) == 0 || !errors.Is(problems[0], deny) {
			t.Errorf("%s: %v", name, problems)
		}
		if len(access.opened) == 0 {
			t.Errorf("%s: the folder was listed by its name", name)
		}
		if data, _ := os.ReadFile(filepath.Join(target, "left.txt")); string(data) != there {
			t.Errorf("%s: %q was sent", name, data)
		}
	}
}
