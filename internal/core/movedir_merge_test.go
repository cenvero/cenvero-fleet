// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

func readOrEmpty(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

// A folder moved onto an existing folder of the same server merges into it,
// as it does between servers: same-named files are replaced, the rest stays,
// and the source is gone.
func TestMoveDirSameServerMergesIntoAnExistingFolder(t *testing.T) {
	t.Parallel()
	rig := newTransferRig(t)
	base := t.TempDir()
	src, dst := filepath.Join(base, "a", "conf"), filepath.Join(base, "b", "conf")
	syncWrite(t, filepath.Join(src, "new.txt"), "new")
	syncWrite(t, filepath.Join(src, "same.txt"), "from source")
	syncWrite(t, filepath.Join(src, ".hidden"), "dot")
	syncWrite(t, filepath.Join(src, "sub", "deep.txt"), "deep")
	syncWrite(t, filepath.Join(src, "only-src", "x.txt"), "x")
	syncWrite(t, filepath.Join(dst, "same.txt"), "from destination")
	syncWrite(t, filepath.Join(dst, "kept.txt"), "kept")
	syncWrite(t, filepath.Join(dst, "sub", "kept.txt"), "kept too")

	if _, err := rig.app.MoveDir("loopback", src, "loopback", dst, FileTransferOptions{}, nil); err != nil {
		t.Fatalf("MoveDir onto an existing folder: %v", err)
	}
	for rel, want := range map[string]string{
		"new.txt": "new", "same.txt": "from source", ".hidden": "dot", "kept.txt": "kept",
		filepath.Join("sub", "deep.txt"): "deep", filepath.Join("sub", "kept.txt"): "kept too",
		filepath.Join("only-src", "x.txt"): "x",
	} {
		if got := readOrEmpty(t, filepath.Join(dst, rel)); got != want {
			t.Errorf("%s = %q, want %q", rel, got, want)
		}
	}
	if _, err := os.Lstat(src); !os.IsNotExist(err) {
		t.Errorf("the source folder is still there: %v", err)
	}
}

// A merge that cannot be done completely is refused before anything moves.
func TestMoveDirSameServerRefusesBeforeMovingAnything(t *testing.T) {
	t.Parallel()
	rig := newTransferRig(t)
	for name, tc := range map[string]struct {
		setup func(t *testing.T, base string) (src, dst string)
		want  string
	}{
		"file where the other side has a folder": {func(t *testing.T, base string) (string, string) {
			src, dst := filepath.Join(base, "src"), filepath.Join(base, "dst")
			syncWrite(t, filepath.Join(src, "a.txt"), "a")
			syncWrite(t, filepath.Join(src, "z"), "a file")
			syncWrite(t, filepath.Join(dst, "z", "inner.txt"), "in a folder")
			return src, dst
		}, "folder on one side only"},
		"into its own parent": {func(t *testing.T, base string) (string, string) {
			dst := filepath.Join(base, "x")
			src := filepath.Join(dst, "x")
			syncWrite(t, filepath.Join(src, "a.txt"), "a")
			syncWrite(t, filepath.Join(dst, "b.txt"), "b")
			return src, dst
		}, "inside it"},
		"into its own parent through a link": {func(t *testing.T, base string) (string, string) {
			if runtime.GOOS == "windows" {
				t.Skip("needs symlinks")
			}
			real := filepath.Join(base, "real")
			src := filepath.Join(real, "x", "x")
			syncWrite(t, filepath.Join(src, "a.txt"), "a")
			syncWrite(t, filepath.Join(real, "x", "b.txt"), "b")
			if err := os.Symlink(real, filepath.Join(base, "alias")); err != nil {
				t.Fatal(err)
			}
			return src, filepath.Join(base, "alias", "x")
		}, "inside it"},
	} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			src, dst := tc.setup(t, base)
			before := treeOf(t, base)
			_, err := rig.app.MoveDir("loopback", src, "loopback", dst, FileTransferOptions{}, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "nothing was moved") {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if after := treeOf(t, base); after != before {
				t.Fatalf("something moved:\nbefore\n%s\nafter\n%s", before, after)
			}
		})
	}
}

// Only an existing folder is merged into; any other failed rename is reported
// as it is.
func TestMoveDirSameServerKeepsTheRenameError(t *testing.T) {
	t.Parallel()
	rig := newTransferRig(t)
	base := t.TempDir()
	src, dst := filepath.Join(base, "src"), filepath.Join(base, "taken")
	syncWrite(t, filepath.Join(src, "a.txt"), "a")
	syncWrite(t, dst, "a file")
	_, err := rig.app.MoveDir("loopback", src, "loopback", dst, FileTransferOptions{}, nil)
	if remoteErrorCode(err) != errCodeRenameFailed {
		t.Fatalf("err = %v, want the agent's rename error", err)
	}
	if readOrEmpty(t, filepath.Join(src, "a.txt")) != "a" || readOrEmpty(t, dst) != "a file" {
		t.Fatal("the failed move changed files")
	}
}

// A rename on Windows replaces a file with a folder, so the controller refuses
// that for a Windows server before it asks for the rename.
func TestRenameOfAFolderOverAFileIsRefusedForWindows(t *testing.T) {
	app := newDashboardTestApp(t)
	isDir := map[string]bool{`C:\src`: true, `C:\file`: false, `C:\other`: false, `C:\dir`: true}
	var renames []string
	app.ReverseRPCContext = func(_ context.Context, _ string, env proto.Envelope) (proto.Envelope, error) {
		switch p := env.Payload.(type) {
		case proto.FileStatPayload:
			dir, ok := isDir[p.Path]
			if !ok {
				return proto.Envelope{Error: &proto.Error{Code: "stat_failed", Message: "not there"}}, nil
			}
			return proto.Envelope{Payload: proto.FileStatResult{Entry: proto.FileEntry{Path: p.Path, IsDir: dir}}}, nil
		case proto.FileRenamePayload:
			renames = append(renames, p.To)
		}
		return proto.Envelope{Payload: proto.FileOpResult{}}, nil
	}
	mustAddServer(t, app, ServerRecord{Name: "win", Mode: transport.ModeReverse, Observed: ServerObservation{OS: "windows"}})
	if err := app.RemoteRename("win", `C:\src`, `C:\file`); remoteErrorCode(err) != errCodeRenameFailed || len(renames) != 0 {
		t.Fatalf("folder over a file: %v, renamed %q; want it refused", err, renames)
	}
	for _, mv := range [][2]string{{`C:\other`, `C:\file`}, {`C:\src`, `C:\new`}, {`C:\src`, `C:\dir`}} {
		renames = nil
		if err := app.RemoteRename("win", mv[0], mv[1]); err != nil || len(renames) != 1 {
			t.Errorf("rename %s to %s: %v, sent %q; want it left to the agent", mv[0], mv[1], err, renames)
		}
	}
}

// treeOf lists every path and file content below base.
func treeOf(t *testing.T, base string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		b.WriteString(path)
		if d.Type().IsRegular() {
			b.WriteString(" " + readOrEmpty(t, path))
		}
		b.WriteString("\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}
