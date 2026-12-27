// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

// undoRig is an agent that keeps files in a folder of the test, and a folder of
// a user of the server with a file, beside one that is not theirs.
type undoRig struct {
	t                    *testing.T
	files                *fileManager
	kept, home, file     string
	elsewhere, notTheirs string
	mine                 string // the group files have here
}

func newUndoRig(t *testing.T) *undoRig {
	t.Helper()
	noFileRoots(t)
	base := realTempDir(t)
	r := &undoRig{t: t, kept: filepath.Join(base, "state", "replaced"), home: filepath.Join(base, "home"), elsewhere: filepath.Join(base, "elsewhere")}
	r.files = NewFileManagerKeeping(r.kept).(*fileManager)
	r.file, r.notTheirs = filepath.Join(r.home, "app.conf"), filepath.Join(r.elsewhere, "app.conf")
	for _, dir := range []string{r.home, r.elsewhere} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, r.notTheirs, "not theirs", 0o600)
	info, err := os.Stat(r.notTheirs)
	if err != nil {
		t.Fatal(err)
	}
	r.mine = fmt.Sprint(info.Sys().(*syscall.Stat_t).Gid)
	saved := undoPause
	undoPause = time.Millisecond
	t.Cleanup(func() { undoPause = saved })
	return r
}

func (r *undoRig) edit(p proto.FileEditPayload) (proto.FileEditResult, error) {
	return r.files.Edit(context.Background(), p)
}

// replace edits the file and returns the command that takes that back.
func (r *undoRig) replace(id, body string) []string {
	r.t.Helper()
	res, err := r.edit(proto.FileEditPayload{Path: r.file, Replace: true, Content: []byte(body), ContentSHA256: sha256Hex([]byte(body)), UndoID: id})
	if err != nil {
		r.t.Fatal(err)
	}
	return res.Undo
}

func (r *undoRig) create(id, body string) []string {
	r.t.Helper()
	p := editCreatePayload(r.file, body)
	p.UndoID = id
	res, err := r.edit(p)
	if err != nil {
		r.t.Fatal(err)
	}
	return res.Undo
}

// undo runs the command as the timer does.
func (r *undoRig) undo(command []string) (string, error) {
	r.t.Helper()
	var out bytes.Buffer
	root := NewRootCommand()
	root.SetArgs(command[1:])
	root.SetOut(&out)
	root.SetErr(&out)
	err := root.Execute()
	return strings.TrimSpace(out.String()), err
}

func (r *undoRig) want(command []string, says string) {
	r.t.Helper()
	if out, err := r.undo(command); err != nil || !strings.Contains(out, says) {
		r.t.Errorf("the undo says %q, %v; want %q", out, err, says)
	}
}

func (r *undoRig) refused(command []string, says string) {
	r.t.Helper()
	if _, err := r.undo(command); err == nil || !strings.Contains(err.Error(), says) {
		r.t.Errorf("the undo: %v; want %q", err, says)
	}
	if fileIs(r.t, r.notTheirs, "not theirs", r.mine, 0o600); r.t.Failed() {
		r.t.FailNow()
	}
}

func TestAnEditIsTakenBack(t *testing.T) {
	r := newUndoRig(t)
	writeTestFile(t, r.file, "before", 0o640)
	if err := os.Chmod(r.file, 0o640|os.ModeSetuid); err != nil {
		t.Fatal(err)
	}
	// A dry run says what the command will be. Without an edit it does nothing.
	dry := proto.FileEditPayload{Path: r.file, Replace: true, Content: []byte("after"), ContentSHA256: sha256Hex([]byte("after")), UndoID: "one", DryRun: true}
	res, err := r.edit(dry)
	if err != nil {
		t.Fatal(err)
	}
	program, _ := os.Executable()
	if want := []string{program, "undo-edit", "--kept", r.kept, "one"}; !slices.Equal(res.Undo, want) {
		t.Fatalf("the command is %q, want %q", res.Undo, want)
	}
	r.want(res.Undo, "nothing to take back")

	command := r.replace("one", "after")
	if !slices.Equal(command, res.Undo) {
		t.Errorf("the command became %q", command)
	}
	fileIs(t, r.file, "after", r.mine, 0o4640)
	for name, mode := range map[string]os.FileMode{r.kept: 0o700, filepath.Join(r.kept, "one"): 0o700, filepath.Join(r.kept, "one", keptRecord): 0o600} {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v, %v", name, info, err)
		}
	}
	// Somebody goes on working with it: that is kept too, and the permissions
	// are those from before.
	writeTestFile(t, r.file, "somebody's change", 0o666)
	r.want(command, "back as it was")
	fileIs(t, r.file, "before", r.mine, 0o4640)
	if got := readTestFile(t, filepath.Join(r.kept, "one", keptLater)); got != "somebody's change" {
		t.Errorf("what was there last is %q", got)
	}
	// It is done once.
	writeTestFile(t, r.file, "newer", 0o600)
	r.want(command, "already")
	fileIs(t, r.file, "newer", r.mine, 0o600)
	assertNoTempFiles(t, r.home)

	// A name is for one edit.
	again := dry
	again.DryRun = false
	if _, err := r.edit(again); err == nil || editErrCode(t, err) != "cannot_keep" {
		t.Errorf("the same name again: %v", err)
	}
	fileIs(t, r.file, "newer", r.mine, 0o600)
	if _, err := os.Stat(filepath.Join(r.kept, "one", keptBefore)); err != nil {
		t.Errorf("what is kept for the first edit: %v", err)
	}
	for name, p := range map[string]proto.FileEditPayload{
		"a part":     {Path: r.file, Ops: []proto.FileEditOp{{Kind: proto.FileEditOpReplace, Old: "n", New: "m"}}, UndoID: "x"},
		"in place":   {Path: r.file, Replace: true, InPlace: true, ContentSHA256: sha256Hex(nil), UndoID: "x"},
		"a bad name": {Path: r.file, Replace: true, ContentSHA256: sha256Hex(nil), UndoID: "../x"},
	} {
		if _, err := r.edit(p); err == nil || editErrCode(t, err) != "invalid_edit" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestANewFileIsTakenAway(t *testing.T) {
	r := newUndoRig(t)
	command := r.create("one", "new")
	writeTestFile(t, r.file, "somebody's change", 0o600)
	r.want(command, "away again")
	if _, err := os.Lstat(r.file); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("it is still there: %v", err)
	}
	if got := readTestFile(t, filepath.Join(r.kept, "one", keptLater)); got != "somebody's change" {
		t.Errorf("what was there last is %q", got)
	}
	command = r.create("two", "new")
	if err := os.Remove(r.file); err != nil {
		t.Fatal(err)
	}
	r.want(command, "gone already")
	command = r.create("three", "new")
	if err := os.RemoveAll(r.home); err != nil {
		t.Fatal(err)
	}
	r.want(command, "gone already")
}

// What has the name when the time is over may be anything that whoever owns the
// folder has put there. Nothing beyond that folder is written, read or removed.
func TestTheUndoLeavesTheFolderByNoLink(t *testing.T) {
	r := newUndoRig(t)
	conf := filepath.Join(r.home, "conf")
	r.file = filepath.Join(conf, "app.conf")
	missing := filepath.Join(r.elsewhere, "missing")
	pwned := func(what string) {
		t.Helper()
		if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: a file was made elsewhere (%v)", what, err)
		}
		fileIs(t, r.notTheirs, "not theirs", r.mine, 0o600)
	}
	n := 0
	for _, swap := range []struct {
		what, says string
		do         func()
	}{
		{"a link to a file", "something else than a file", func() { _ = os.Remove(r.file); mustSymlink(t, r.notTheirs, r.file) }},
		{"a link to nothing yet", "something else than a file", func() { _ = os.Remove(r.file); mustSymlink(t, missing, r.file) }},
		{"a link for the folder", "became a symlink", func() { _ = os.RemoveAll(conf); mustSymlink(t, r.elsewhere, conf) }},
		{"a link for the folder above it", "became a symlink", func() {
			_ = os.RemoveAll(r.home)
			_ = os.Mkdir(filepath.Join(r.elsewhere, "conf"), 0o755)
			mustSymlink(t, r.elsewhere, r.home)
		}},
		{"a folder", "something else than a file", func() { _ = os.Remove(r.file); _ = os.Mkdir(r.file, 0o755) }},
		{"a pipe", "something else than a file", func() { _ = os.Remove(r.file); _ = syscall.Mkfifo(r.file, 0o600) }},
	} {
		for _, created := range []bool{false, true} {
			_ = os.RemoveAll(r.home)
			if err := os.MkdirAll(conf, 0o755); err != nil {
				t.Fatal(err)
			}
			n++
			id := fmt.Sprintf("edit-%d", n)
			var command []string
			if created {
				command = r.create(id, "new")
			} else {
				writeTestFile(t, r.file, "* * * * * root evil", 0o644)
				command = r.replace(id, "as captured")
			}
			swap.do()
			r.refused(command, swap.says)
			pwned(swap.what)
		}
	}

	// Another name of a file elsewhere is only a name: it is replaced, or taken
	// away, and the file stays.
	for _, created := range []bool{false, true} {
		_ = os.RemoveAll(r.home)
		if err := os.MkdirAll(conf, 0o755); err != nil {
			t.Fatal(err)
		}
		var command []string
		if created {
			command = r.create("name-new", "new")
		} else {
			writeTestFile(t, r.file, "theirs", 0o644)
			command = r.replace("name", "as captured")
		}
		_ = os.Remove(r.file)
		if err := os.Link(r.notTheirs, r.file); err != nil {
			t.Fatal(err)
		}
		if out, err := r.undo(command); err != nil {
			t.Errorf("%s, %v", out, err)
		}
		pwned("a hard link")
		if !created {
			fileIs(t, r.file, "theirs", r.mine, 0o644)
		}
	}
}

// The content goes back with the owner and the permissions it had, never into a
// file somebody else has put there.
func TestTheUndoHandsNothingOut(t *testing.T) {
	r := newUndoRig(t)
	writeTestFile(t, r.file, "only for the owner", 0o600)
	command := r.replace("one", "as captured")
	if err := os.Remove(r.file); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, r.file, "", 0o666)
	theirs, err := os.Open(r.file)
	if err != nil {
		t.Fatal(err)
	}
	defer theirs.Close()
	r.want(command, "back as it was")
	fileIs(t, r.file, "only for the owner", r.mine, 0o600)
	now, err := os.Stat(r.file)
	old, err2 := theirs.Stat()
	if err != nil || err2 != nil || os.SameFile(now, old) || old.Size() != 0 {
		t.Errorf("their own file was written: %d bytes, %v %v", old.Size(), err, err2)
	}

	// Nor is a file kept that somebody's link leads to.
	if err := os.Remove(r.file); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, r.notTheirs, r.file)
	linksOwnedByAnotherUser(t)
	for _, dry := range []bool{true, false} {
		p := proto.FileEditPayload{Path: r.file, Replace: true, Content: []byte("x"), ContentSHA256: sha256Hex([]byte("x")), UndoID: "two", DryRun: dry}
		if _, err := r.edit(p); err == nil || !strings.Contains(err.Error(), "owned by another user") {
			t.Errorf("a file behind somebody's link: %v", err)
		}
	}
	if _, err := os.Lstat(filepath.Join(r.kept, "two")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("something was kept: %v", err)
	}
	fileIs(t, r.notTheirs, "not theirs", r.mine, 0o600)
}

// A swap at the last moment changes nothing for the worse either: the undo looks
// again, a few times.
func TestTheUndoLooksAgain(t *testing.T) {
	r := newUndoRig(t)
	t.Cleanup(func() { testHookBeforeEditInstall, testHookBeforeUndoRemove = nil, nil })
	writeTestFile(t, r.file, "before", 0o640)
	command := r.replace("one", "after")
	times := 0
	testHookBeforeEditInstall = func() {
		if times++; times < 3 {
			writeTestFile(t, r.file, fmt.Sprint("change ", times), 0o600)
		}
	}
	r.want(command, "back as it was")
	if fileIs(t, r.file, "before", r.mine, 0o640); times != 3 || readTestFile(t, filepath.Join(r.kept, "one", keptLater)) != "change 2" {
		t.Errorf("after %d attempts; kept is %q", times, readTestFile(t, filepath.Join(r.kept, "one", keptLater)))
	}
	testHookBeforeEditInstall = nil
	command = r.replace("two", "after")
	testHookBeforeEditInstall = func() { _ = os.Remove(r.file); mustSymlink(t, r.notTheirs, r.file) }
	r.refused(command, "something else than a file")
	testHookBeforeEditInstall = nil
	_ = os.Remove(r.file)

	command = r.create("three", "new")
	times = 0
	testHookBeforeUndoRemove = func() { times++; writeTestFile(t, r.file, fmt.Sprint("change ", times), 0o600) }
	r.refused(command, "all the time")
	if times != undoAttempts || readTestFile(t, r.file) != fmt.Sprint("change ", times) {
		t.Errorf("%d attempts; the file is %q", times, readTestFile(t, r.file))
	}
	assertNoTempFiles(t, r.home)
}

func TestTheUndoOfWhatIsNotThere(t *testing.T) {
	r := newUndoRig(t)
	writeTestFile(t, r.file, "before", 0o640)
	command := r.replace("one", "after")
	if err := os.Remove(r.file); err != nil {
		t.Fatal(err)
	}
	r.want(command, "back as it was")
	fileIs(t, r.file, "before", r.mine, 0o640)
	assertNoTempFiles(t, r.home)

	command = r.replace("two", "after")
	if err := os.RemoveAll(r.home); err != nil {
		t.Fatal(err)
	}
	r.refused(command, "the folder of "+r.file+" is gone")

	// An edit that was refused has kept nothing.
	if err := os.Mkdir(r.home, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, r.file, "before", 0o640)
	testHookBeforeEditInstall = func() { writeTestFile(t, r.file, "changed", 0o640) }
	p := proto.FileEditPayload{Path: r.file, Replace: true, Content: []byte("after"), ContentSHA256: sha256Hex([]byte("after")), UndoID: "three"}
	_, err := r.edit(p)
	testHookBeforeEditInstall = nil
	if err == nil || editErrCode(t, err) != "edit_conflict" {
		t.Errorf("%v", err)
	}
	command[len(command)-1] = "three"
	r.want(command, "nothing to take back")
	fileIs(t, r.file, "changed", r.mine, 0o640)
}

// What is kept is relied on only as long as nobody else can have changed it.
func TestWhatIsKeptIsOnlyTheAgents(t *testing.T) {
	r := newUndoRig(t)
	writeTestFile(t, r.file, "before", 0o640)
	command := r.replace("one", "after")
	if err := os.Chmod(r.kept, 0o777); err != nil { // #nosec G302 -- what the test is about
		t.Fatal(err)
	}
	r.refused(command, "other users can change the folder")
	p := proto.FileEditPayload{Path: r.file, Replace: true, ContentSHA256: sha256Hex(nil), UndoID: "two", DryRun: true}
	if _, err := r.edit(p); err == nil || editErrCode(t, err) != "cannot_keep" {
		t.Errorf("a folder others can change: %v", err)
	}
	if err := os.Chmod(r.kept, 0o700); err != nil { // #nosec G302 -- a folder
		t.Fatal(err)
	}
	before := filepath.Join(r.kept, "one", keptBefore)
	if err := os.WriteFile(before, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.refused(command, "damaged")
	fileIs(t, r.file, "after", r.mine, 0o640)
	command[len(command)-1] = "../one"
	r.refused(command, "not the name of an edit")

	// It stays for two days, and is deleted when the next edit keeps something.
	old := time.Now().Add(-keptFor - time.Hour)
	if err := os.Chtimes(filepath.Join(r.kept, "one"), old, old); err != nil {
		t.Fatal(err)
	}
	r.replace("two", "again")
	entries, err := os.ReadDir(r.kept)
	if err != nil || len(entries) != 1 || entries[0].Name() != "two" {
		t.Errorf("kept: %v, %v", entries, err)
	}
}

// The folders an agent is confined to hold for its undo, which is a process
// without its options.
func TestTheUndoStaysInTheFileRoots(t *testing.T) {
	r := newUndoRig(t)
	writeTestFile(t, r.file, "before", 0o640)
	if err := SetAllowedFileRoots([]string{r.home}); err != nil {
		t.Fatal(err)
	}
	command := r.replace("one", "after")
	record := filepath.Join(r.kept, "one", keptRecord)
	text := readTestFile(t, record)
	if err := SetAllowedFileRoots(nil); err != nil {
		t.Fatal(err)
	}
	moved := strings.Replace(text, `"path":"`, `"path":"L2V0Yy9wYXNzd2QiLCJ`, 1) // not base64 any more
	if err := os.WriteFile(record, []byte(moved), 0o600); err != nil {
		t.Fatal(err)
	}
	r.refused(command, "read what was kept")
	other, err := json.Marshal(keptEdit{Path: []byte(r.notTheirs), Roots: [][]byte{[]byte(r.home)}, Created: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, other, 0o600); err != nil {
		t.Fatal(err)
	}
	r.refused(command, "outside the agent's allowed file roots")
	if err := os.WriteFile(record, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	r.want(command, "back as it was")
	fileIs(t, r.file, "before", r.mine, 0o640)
}
