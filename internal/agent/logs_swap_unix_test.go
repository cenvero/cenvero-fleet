// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/pkg/proto"
)

// FND-0189: a log path checked against --file-root and the block list must
// not be followed elsewhere when one of its folders, or the log itself, is
// swapped for a symlink between the check and the open.
func TestLogReadDoesNotFollowLinkSwappedInAfterTheCheck(t *testing.T) {
	cases := []struct {
		name     string
		fileRoot bool
		swap     func(t *testing.T, logs, outside string)
	}{
		{"folder, with --file-root", true, swapFolderForLink},
		{"folder, without --file-root", false, swapFolderForLink},
		{"log itself, with --file-root", true, swapLogForLink},
		{"log itself, without --file-root", false, swapLogForLink},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := realTempDir(t)
			logs := filepath.Join(base, "logs")
			if err := os.Mkdir(logs, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(logs, "app.log"), []byte("ok\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			outside := realTempDir(t)
			if err := os.WriteFile(filepath.Join(outside, "app.log"), []byte("SECRET\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			roots := []string(nil)
			if tc.fileRoot {
				roots = []string{base}
			}
			if err := SetAllowedFileRoots(roots); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = SetAllowedFileRoots(nil) }()
			testHookBeforeLogOpen = func() { tc.swap(t, logs, outside) }
			defer func() { testHookBeforeLogOpen = nil }()

			res, err := defaultLogReader().Read(context.Background(), proto.LogReadPayload{Path: filepath.Join(logs, "app.log")})
			for _, line := range res.Lines {
				if strings.Contains(line.Text, "SECRET") {
					t.Fatalf("read the file the swapped link points to: %+v", res.Lines)
				}
			}
			if err == nil {
				t.Fatalf("read through a swapped link succeeded: %+v", res)
			}
		})
	}
}

func swapFolderForLink(t *testing.T, logs, outside string) {
	if err := os.Rename(logs, logs+".old"); err != nil {
		t.Error(err)
	}
	if err := os.Symlink(outside, logs); err != nil {
		t.Error(err)
	}
}

func swapLogForLink(t *testing.T, logs, outside string) {
	log := filepath.Join(logs, "app.log")
	if err := os.Remove(log); err != nil {
		t.Error(err)
	}
	if err := os.Symlink(filepath.Join(outside, "app.log"), log); err != nil {
		t.Error(err)
	}
}

// A log reached through a symlink that is there when the path is checked is
// still read (the resolved path is what is checked and opened).
func TestLogReadFollowsLinkPresentAtTheCheck(t *testing.T) {
	noFileRoots(t)
	base := realTempDir(t)
	if err := os.WriteFile(filepath.Join(base, "real.log"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "current.log")
	if err := os.Symlink("real.log", link); err != nil {
		t.Fatal(err)
	}
	res, err := defaultLogReader().Read(context.Background(), proto.LogReadPayload{Path: link})
	if err != nil || len(res.Lines) != 2 || res.Lines[1].Text != "two" {
		t.Fatalf("res %+v, err %v", res, err)
	}
}

// A missing log stays log_open_failed, which a following controller retries,
// also when it would be reached through a folder link (/tmp on macOS, a
// linked log folder) or a dangling one; and a log under a linked folder that
// exists is read.
func TestLogReadMissingFileIsOpenFailed(t *testing.T) {
	noFileRoots(t)
	base := realTempDir(t)
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(base, "linked")
	mustSymlink(t, real, linked)
	dangling := filepath.Join(base, "dangling")
	mustSymlink(t, filepath.Join(base, "nowhere"), dangling)
	for _, path := range []string{
		filepath.Join(base, "gone", "app.log"),
		filepath.Join(linked, "app.log"),
		filepath.Join(dangling, "app.log"),
		filepath.Join(t.TempDir(), "app.log"), // unresolved temp dir
	} {
		_, err := defaultLogReader().Read(context.Background(), proto.LogReadPayload{Path: path})
		if rpcErr, ok := err.(*RPCError); !ok || rpcErr.Code != "log_open_failed" {
			t.Fatalf("%s: err = %v, want log_open_failed", path, err)
		}
	}
	if err := os.WriteFile(filepath.Join(real, "app.log"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := defaultLogReader().Read(context.Background(), proto.LogReadPayload{Path: filepath.Join(linked, "app.log")})
	if err != nil || len(res.Lines) != 1 || res.Lines[0].Text != "hello" {
		t.Fatalf("log under a linked folder: res %+v, err %v", res, err)
	}
}
