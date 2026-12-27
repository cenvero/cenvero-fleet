// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cenvero/fleet/pkg/proto"
)

func look(path string) (proto.FileLookResult, error) {
	return NewFileManager().(fileLooker).Look(context.Background(), proto.FileLookPayload{Path: path})
}

func lookRefused(t *testing.T, path, code, says string) {
	t.Helper()
	res, err := look(path)
	if err == nil || editErrCode(t, err) != code || !strings.Contains(err.Error(), says) {
		t.Errorf("%s: %+v, %v; want %s %q", path, res, err, code, says)
	}
}

func TestLookTellsAllAboutAFile(t *testing.T) {
	noFileRoots(t)
	dir := realTempDir(t)
	path := filepath.Join(dir, "app.conf")
	writeTestFile(t, path, "caf\xe9\n", 0o640)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	var is proto.FileEditResult
	describeFile(&is, info)
	res, err := look(path)
	if err != nil || res.Path != path || string(res.Content) != "caf\xe9\n" || res.SHA256 != sha256Hex([]byte("caf\xe9\n")) || res.Size != 5 || res.Cut || res.Link != "" ||
		res.Mode != 0o640 || res.Owner != is.Owner || res.Group != is.Group || res.Owner == "" {
		t.Errorf("%+v, %v", res, err)
	}
	// Of a large file only the beginning is sent, and the hash is of all of it.
	big := bytes.Repeat([]byte("0123456789abcde\n"), 1000)
	writeTestFile(t, path, string(big), 0o600)
	res, err = NewFileManager().(fileLooker).Look(context.Background(), proto.FileLookPayload{Path: path, MaxBytes: 100})
	if err != nil || !res.Cut || !bytes.Equal(res.Content, big[:100]) || res.Size != int64(len(big)) || res.SHA256 != sha256Hex(big) {
		t.Errorf("%d of %d bytes, cut %v, %s, %v", len(res.Content), res.Size, res.Cut, res.SHA256, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewFileManager().(fileLooker).Look(ctx, proto.FileLookPayload{Path: path, MaxBytes: 100}); err == nil || editErrCode(t, err) != "canceled" {
		t.Errorf("a look that is not wanted any more: %v", err)
	}

	lookRefused(t, filepath.Join(dir, "none"), proto.LookNotFound, "there is no ")
	lookRefused(t, filepath.Join(dir, "none", "at", "all"), proto.LookNotFound, "there is no ")
	lookRefused(t, dir, "not_regular", "is a folder")
	lookRefused(t, "app.conf", "invalid_path", "")
	lookRefused(t, dir+"/x/../app.conf", "invalid_path", "")
	lookRefused(t, "/proc/self/mem", proto.LookOutside, "")
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	lookRefused(t, filepath.Join(dir, "pipe"), "not_regular", "something else")
	if os.Geteuid() != 0 {
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		lookRefused(t, path, "permission_denied", "may not read")
	}
	if err := SetAllowedFileRoots([]string{filepath.Join(dir, "other")}); err != nil {
		t.Fatal(err)
	}
	lookRefused(t, path, proto.LookOutside, "")
}

// A link is followed when nobody else can have made it or can change it. What
// another one leads to is not read, and it is said where that would be.
func TestLookFollowsOnlySafeLinks(t *testing.T) {
	noFileRoots(t)
	base := realTempDir(t)
	mine, shared, other := filepath.Join(base, "mine"), filepath.Join(base, "shared"), filepath.Join(base, "other")
	for dir, mode := range map[string]os.FileMode{mine: 0o755, shared: 0o777, other: 0o755} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, mode); err != nil { // not subject to the umask
			t.Fatal(err)
		}
	}
	file := filepath.Join(other, "app.conf")
	writeTestFile(t, file, "secret", 0o600)
	for _, dir := range []string{mine, shared} {
		mustSymlink(t, "../other/app.conf", filepath.Join(dir, "app.conf"))
		mustSymlink(t, other, filepath.Join(dir, "conf"))
	}
	res, err := look(filepath.Join(mine, "app.conf"))
	if err != nil || res.Link != "../other/app.conf" || string(res.Content) != "secret" || res.Path != file || res.NotFollowed != "" || res.Mode != 0o600 {
		t.Errorf("%+v, %v", res, err)
	}
	if res, err = look(filepath.Join(mine, "conf", "app.conf")); err != nil || res.Link != "" || string(res.Content) != "secret" || res.Path != file {
		t.Errorf("%+v, %v", res, err)
	}
	notFollowed := func(path, link, code, says string) {
		t.Helper()
		res, err := look(path)
		if err != nil || res.Link != link || res.NotFollowedCode != code || !strings.Contains(res.NotFollowed, says) || len(res.Content) != 0 || res.SHA256 != "" || res.Mode != 0 {
			t.Errorf("%s: %+v, %v; want %q, %s, %q", path, res, err, link, code, says)
		}
	}
	notFollowed(filepath.Join(shared, "app.conf"), "../other/app.conf", proto.LookUnsafePath, "it is a symlink in a folder that another user can change")
	lookRefused(t, filepath.Join(shared, "conf", "app.conf"), proto.LookUnsafePath, "in a folder that another user can change")
	// One that is safe itself, but leads on through one that is not.
	mustSymlink(t, filepath.Join(shared, "app.conf"), filepath.Join(mine, "on"))
	notFollowed(filepath.Join(mine, "on"), filepath.Join(shared, "app.conf"), proto.LookUnsafePath, "in a folder that another user can change")
	mustSymlink(t, "nowhere", filepath.Join(mine, "dangling"))
	notFollowed(filepath.Join(mine, "dangling"), "nowhere", proto.LookNotFound, "there is no "+filepath.Join(mine, "nowhere"))
	notFollowed(filepath.Join(mine, "conf"), other, "not_regular", "is a folder")
	mustSymlink(t, "x\xff", filepath.Join(mine, "bytes"))
	notFollowed(filepath.Join(mine, "bytes"), `"x\xff"`, proto.LookNotFound, "")

	linksOwnedByAnotherUser(t)
	notFollowed(filepath.Join(mine, "app.conf"), "../other/app.conf", proto.LookUnsafePath, "it is a symlink owned by another user")
	lookRefused(t, filepath.Join(mine, "conf", "app.conf"), proto.LookUnsafePath, "is a symlink owned by another user")
}

func TestLookReadsNothingThatIsSwappedIn(t *testing.T) {
	noFileRoots(t)
	base := realTempDir(t)
	home, other := filepath.Join(base, "home"), filepath.Join(base, "other")
	for _, dir := range []string{home, other} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, filepath.Join(other, "app.conf"), "secret", 0o600)
	path := filepath.Join(home, "app.conf")
	t.Cleanup(func() { testHookBeforeLookOpen = nil })
	for what, swap := range map[string]func(){
		"the folder": func() { _ = os.RemoveAll(home); mustSymlink(t, other, home) },
		"the file":   func() { _ = os.Remove(path); mustSymlink(t, "../other/app.conf", path) },
	} {
		_ = os.RemoveAll(home)
		if err := os.Mkdir(home, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, "theirs", 0o644)
		done := false
		testHookBeforeLookOpen = func() {
			if !done {
				done = true
				swap()
			}
		}
		linkOwner := agentEUID
		agentEUID = func() int { return os.Geteuid() + 1 } // whoever swaps is somebody else
		res, err := look(path)
		agentEUID = linkOwner
		if strings.Contains(fmt.Sprintf("%+v", res), "secret") || string(res.Content) != "" || err == nil && res.NotFollowedCode != proto.LookUnsafePath {
			t.Errorf("%s: %+v, %v", what, res, err)
		}
	}
}
