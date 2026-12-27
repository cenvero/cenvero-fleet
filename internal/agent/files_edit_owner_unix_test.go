// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"errors"
	"fmt"
	"math"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/cenvero/fleet/pkg/proto"
)

func editGive(path, body, owner, group string, mode uint32) proto.FileEditPayload {
	return proto.FileEditPayload{Path: path, Replace: true, Content: []byte(body), ContentSHA256: sha256Hex([]byte(body)), Owner: owner, Group: group, Mode: mode, SetMode: mode != 0}
}

// secondGroup returns a group of the test's user besides their first one, which
// they may give a file to.
func secondGroup(t *testing.T) string {
	t.Helper()
	groups, _ := os.Getgroups()
	i := slices.IndexFunc(groups, func(g int) bool { return g != os.Getegid() })
	if i < 0 {
		t.Skip("needs membership of a second group")
	}
	return strconv.Itoa(groups[i])
}

// fileIs compares the content, the group and the mode of a file.
func fileIs(t *testing.T, path, body, group string, mode uint32) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st := info.Sys().(*syscall.Stat_t); readTestFile(t, path) != body || fmt.Sprint(st.Gid) != group || unixModeBits(info.Mode()) != mode {
		t.Fatalf("%s: %q, group %d, mode %04o; want %q, %s, %04o", path, readTestFile(t, path), st.Gid, unixModeBits(info.Mode()), body, group, mode)
	}
}

// The new file belongs to the right one and has its permissions before it has
// its name, and until it belongs to them only the agent may read it.
func TestEditGivesTheFileAwayBeforeItHasItsName(t *testing.T) {
	group, dir := secondGroup(t), realTempDir(t)
	path := filepath.Join(dir, "app.conf")
	saved := chownFile
	t.Cleanup(func() { chownFile, testHookBeforeEditInstall, testHookBeforeCreateLink = saved, nil, nil })
	var atChown []uint32
	chownFile = func(f *os.File, uid, gid int64) error {
		info, err := f.Stat()
		if err != nil {
			return err
		}
		atChown = append(atChown, unixModeBits(info.Mode()))
		return saved(f, uid, gid)
	}
	before := ""
	finished := func(temp string) {
		fileIs(t, temp, "secret", group, 0o2640)
		if now, err := os.ReadFile(path); string(now) != before || err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the name leads to %q already (%v)", now, err)
		}
	}
	testHookBeforeCreateLink = finished
	testHookBeforeEditInstall = func() {
		temps, _ := filepath.Glob(filepath.Join(dir, "*.fleet-*"))
		if len(temps) != 1 {
			t.Fatalf("temp files %v", temps)
		}
		finished(temps[0])
	}
	create := editGive(path, "secret", "", group, 0o2640)
	create.Create = true
	res, err := runEdit(create)
	if err != nil || !res.Attributes || res.Mode != 0o2640 {
		t.Fatalf("%+v, %v", res, err)
	}
	fileIs(t, path, "secret", group, 0o2640)

	writeTestFile(t, path, "public", 0o666)
	if err := os.Chown(path, -1, os.Getegid()); err != nil {
		t.Fatal(err)
	}
	before = "public"
	res, err = runEdit(editGive(path, "secret", "", group, 0o2640))
	if err != nil || !res.Attributes || !res.Changed || !res.OwnerChanged || !res.ModeChanged || res.Mode != 0o2640 {
		t.Fatalf("%+v, %v", res, err)
	}
	fileIs(t, path, "secret", group, 0o2640)
	if fmt.Sprint(atChown) != fmt.Sprint([]uint32{0o600, 0o600}) {
		t.Errorf("the mode was %o when the file was given away", atChown)
	}
	assertNoTempFiles(t, dir)
}

// Only the owner or the permissions can be what changes, and a dry run tells.
func TestEditOfAttributesAlone(t *testing.T) {
	group, path := secondGroup(t), filepath.Join(realTempDir(t), "app.conf")
	writeTestFile(t, path, "same", 0o644)
	if err := os.Chown(path, -1, os.Getegid()); err != nil {
		t.Fatal(err)
	}
	mine := fmt.Sprint(os.Getegid())
	dry := editGive(path, "same", "", group, 0o600)
	dry.DryRun = true
	res, err := runEdit(dry)
	if err != nil || res.Changed || !res.OwnerChanged || !res.ModeChanged || res.Mode != 0o644 {
		t.Fatalf("%+v, %v", res, err)
	}
	fileIs(t, path, "same", mine, 0o644)
	give := editGive(path, "same", "", group, 0o600)
	give.EditID = "attributes-alone"
	if res, err = runEdit(give); err != nil || res.Changed || !res.OwnerChanged || !res.ModeChanged || res.Mode != 0o600 {
		t.Fatalf("%+v, %v", res, err)
	}
	fileIs(t, path, "same", group, 0o600)
	// A request that is sent again gets the first answer.
	if res, err = runEdit(give); err != nil || !res.OwnerChanged {
		t.Fatalf("%+v, %v", res, err)
	}
	give.EditID = ""
	if res, err = runEdit(give); err != nil || res.Applied() || !res.Attributes {
		t.Fatalf("%+v, %v", res, err)
	}
}

// Set-id bits are for the user the file had. Another one gets them only when the
// edit asks for them.
func TestEditDropsSetIDBitsWithTheOwner(t *testing.T) {
	group, path := secondGroup(t), filepath.Join(realTempDir(t), "tool")
	writeTestFile(t, path, "old", 0o755)
	if err := os.Chmod(path, 0o755|os.ModeSetuid); err != nil {
		t.Fatal(err)
	}
	if _, err := runEdit(editGive(path, "new", "", group, 0)); err != nil {
		t.Fatal(err)
	}
	fileIs(t, path, "new", group, 0o755)
	if _, err := runEdit(editGive(path, "new", "", fmt.Sprint(os.Getegid()), 0o4750)); err != nil {
		t.Fatal(err)
	}
	fileIs(t, path, "new", fmt.Sprint(os.Getegid()), 0o4750)
}

// Whom the server does not know is found out before anything is written, and so
// is a chown that is refused or did nothing.
func TestEditRefusesAnOwnerItCannotSet(t *testing.T) {
	dir := realTempDir(t)
	path, fresh := filepath.Join(dir, "app.conf"), filepath.Join(dir, "new.conf")
	writeTestFile(t, path, "old", 0o640)
	mine := fmt.Sprint(os.Getegid())
	someone := fmt.Sprint(os.Getuid() + 1)
	saved := chownFile
	t.Cleanup(func() { chownFile = saved })
	refused := func(owner, group, code string) {
		t.Helper()
		edit := editGive(path, "new", owner, group, 0o644)
		_, err := runEdit(edit)
		if editErrCode(t, err) != code {
			t.Errorf("%q:%q: %v; want %s", owner, group, err, code)
		}
		edit.Path, edit.Create = fresh, true
		if _, err = runEdit(edit); err == nil || editErrCode(t, err) != code {
			t.Errorf("%q:%q, a new file: %v; want %s", owner, group, err, code)
		}
		fileIs(t, path, "old", mine, 0o640)
		if _, err := os.Lstat(fresh); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%q:%q: the new file is there (%v)", owner, group, err)
		}
		assertNoTempFiles(t, dir)
	}
	for _, name := range []string{"nobody-there", "-R", "a:b", "root:root", fmt.Sprint(uint64(math.MaxUint32)), "99999999999999999999"} {
		refused(name, "", "unknown_user")
		refused("", name, "unknown_group")
		edit := editGive(path, "new", name, "", 0)
		edit.DryRun = true
		if res, err := runEdit(edit); err != nil || !res.OwnerChanged {
			t.Errorf("a dry run for %q: %+v, %v", name, res, err)
		}
	}
	if os.Geteuid() != 0 {
		refused("root", "", "cannot_set_owner")
		refused(someone, "", "cannot_set_owner")
	}
	chownFile = func(*os.File, int64, int64) error { return nil }
	edit := editGive(path, "new", someone, "", 0o644)
	if _, err := runEdit(edit); err == nil {
		t.Error("a chown that did nothing was believed")
	}
	fileIs(t, path, "old", mine, 0o640)
	assertNoTempFiles(t, dir)

	for name, edit := range map[string]proto.FileEditPayload{
		"a change of a part": {Path: path, Ops: []proto.FileEditOp{{Kind: proto.FileEditOpReplace, Old: "old", New: "new"}}, Owner: "root"},
		"in place":           {Path: path, Replace: true, InPlace: true, Content: []byte("new"), ContentSHA256: sha256Hex([]byte("new")), SetMode: true, Mode: 0o600},
	} {
		if _, err := runEdit(edit); err == nil || editErrCode(t, err) != "invalid_edit" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := runEdit(editGive(path, "new", "", "", 0o10000)); err == nil || editErrCode(t, err) != "invalid_mode" {
		t.Errorf("mode 10000: %v", err)
	}
}

func TestLookupOfUsersAndGroups(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{me.Username: me.Uid, "root": "0", "0": "0", "4000000000": "4000000000"} {
		if id, rerr := lookupUser(name); rerr != nil || fmt.Sprint(id) != want {
			t.Errorf("user %s is %d (%v), not %s", name, id, rerr, want)
		}
	}
	for name, want := range map[string]string{"daemon": "", "7": "7"} {
		if g, err := user.LookupGroup(name); err == nil {
			want = g.Gid
		}
		if id, rerr := lookupGroup(name); rerr != nil || fmt.Sprint(id) != want {
			t.Errorf("group %s is %d (%v), not %s", name, id, rerr, want)
		}
	}
	// A directory service: the system's own program knows more than the files.
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$1 $2\" in 'passwd ada.l') echo 'ada.l:*:70001:70002:Ada:/home/ada:/bin/sh' ;; 'group crew') echo 'crew:*:70003:ada.l' ;; *) exit 2 ;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "getent"), []byte(script), 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if id, rerr := lookupUser("ada.l"); rerr != nil || id != 70001 {
		t.Errorf("a user of a directory service is %d (%v)", id, rerr)
	}
	if id, rerr := lookupGroup("crew"); rerr != nil || id != 70003 {
		t.Errorf("a group of a directory service is %d (%v)", id, rerr)
	}
	if _, rerr := lookupUser("crew"); rerr == nil || rerr.Code != "unknown_user" {
		t.Errorf("no user: %v", rerr)
	}
}

// Whoever can change the way to the file does not decide which file it is.
func TestEditOfAttributesTrustsOnlySafeLinks(t *testing.T) {
	base := realTempDir(t)
	victim, shared, private := filepath.Join(base, "victim"), filepath.Join(base, "shared"), filepath.Join(base, "private")
	for dir, mode := range map[string]os.FileMode{victim: 0o755, shared: 0o775, private: 0o755} {
		if err := os.Mkdir(dir, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, mode); err != nil { // not subject to the umask
			t.Fatal(err)
		}
	}
	file := filepath.Join(victim, "passwd")
	writeTestFile(t, file, "orig", 0o644)
	for _, dir := range []string{shared, private} {
		mustSymlink(t, victim, filepath.Join(dir, "site"))
		mustSymlink(t, file, filepath.Join(dir, "link"))
	}
	try := func(path, why string) {
		t.Helper()
		for _, roots := range [][]string{nil, {base}} {
			if err := SetAllowedFileRoots(roots); err != nil {
				t.Fatal(err)
			}
			_, err := runEdit(editGive(path, "new", "", "", 0o600))
			if why == "" && err != nil || why != "" && (err == nil || !strings.Contains(err.Error(), why)) {
				t.Errorf("%s with the roots %v: %v; want %q", path, roots, err, why)
			}
			create := editGive(path+".new", "new", "", "", 0o600)
			create.Create = true
			if filepath.Base(path) == "link" { // the last part of a new file's path is none
				continue
			}
			_, err = runEdit(create)
			if why == "" && err != nil || why != "" && (err == nil || !strings.Contains(err.Error(), why)) {
				t.Errorf("a new file, %s with the roots %v: %v; want %q", path, roots, err, why)
			}
			_ = os.Remove(filepath.Join(victim, filepath.Base(path)+".new"))
		}
		if why != "" && readTestFile(t, file) != "orig" {
			t.Fatalf("%s: the file elsewhere was changed", path)
		}
		writeTestFile(t, file, "orig", 0o644)
	}
	noFileRoots(t)
	try(filepath.Join(shared, "link"), "in a folder that another user can change")
	try(filepath.Join(shared, "site", "passwd"), "in a folder that another user can change")
	try(filepath.Join(private, "link"), "")
	try(filepath.Join(private, "site", "passwd"), "")
	if err := os.Chmod(shared, 0o777|os.ModeSticky); err != nil { // as /tmp: nobody can take another's entry away
		t.Fatal(err)
	}
	try(filepath.Join(shared, "link"), "")
	linksOwnedByAnotherUser(t)
	try(filepath.Join(private, "link"), "owned by another user")
	try(filepath.Join(private, "site", "passwd"), "owned by another user")
}

// What was checked is what is opened, also when it is swapped in between.
func TestEditOfAttributesRefusesWhatIsSwappedIn(t *testing.T) {
	base := realTempDir(t)
	victim, home := filepath.Join(base, "victim"), filepath.Join(base, "home")
	for _, dir := range []string{victim, filepath.Join(home, "conf")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file, target := filepath.Join(victim, "app.conf"), filepath.Join(home, "conf", "app.conf")
	for name, swap := range map[string]func(){
		"a link for the file":            func() { _ = os.Remove(target); mustSymlink(t, file, target) },
		"a link for the folder above":    func() { _ = os.RemoveAll(filepath.Dir(target)); mustSymlink(t, victim, filepath.Dir(target)) },
		"another name of the other file": func() { _ = os.Remove(target); _ = os.Link(file, target) },
	} {
		_ = os.RemoveAll(filepath.Dir(target))
		if err := os.Mkdir(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, target, "theirs", 0o644)
		writeTestFile(t, file, "orig", 0o600)
		beforeEditOpen(t, swap)
		_, err := runEdit(editGive(target, "new", "", "", 0o666))
		testHookBeforeEditOpen = nil
		if info, serr := os.Stat(file); err == nil || serr != nil || readTestFile(t, file) != "orig" || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v; the other file is %v (%v)", name, err, info.Mode(), serr)
		}
	}
	// Swapped after it was read, just before the new file takes its place: the
	// name gets the new file or stays, and the other file has nothing of it.
	_ = os.RemoveAll(filepath.Dir(target))
	if err := os.Mkdir(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, file, "orig", 0o600)
	writeTestFile(t, target, "theirs", 0o644)
	testHookBeforeEditInstall = func() { _ = os.Remove(target); mustSymlink(t, file, target) }
	t.Cleanup(func() { testHookBeforeEditInstall = nil })
	_, err := runEdit(editGive(target, "new", "", "", 0o666))
	if info, serr := os.Stat(file); err == nil || editErrCode(t, err) != "edit_conflict" || serr != nil || readTestFile(t, file) != "orig" || info.Mode().Perm() != 0o600 {
		t.Errorf("%v; the other file is %v (%v)", err, info.Mode(), serr)
	}
	assertNoTempFiles(t, filepath.Dir(target))
}
