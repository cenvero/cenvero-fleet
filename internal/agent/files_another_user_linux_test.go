// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build linux

package agent

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/cenvero/fleet/pkg/proto"
)

// The tests here have a real second user of the server, so they need root. See
// "Root-only tests of file operations" in .github/workflows/ci.yml.

// secondUser is somebody who has a folder on the server and nothing else.
type secondUser struct {
	t                       *testing.T
	folder, file, notTheirs string
}

const secondUID = 65534

func newSecondUser(t *testing.T) *secondUser {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root to act for two users")
	}
	noFileRoots(t)
	base := realTempDir(t)
	u := &secondUser{t: t, folder: filepath.Join(base, "theirs"), notTheirs: filepath.Join(base, "not-theirs")}
	u.file = filepath.Join(u.folder, "app.conf")
	err := errors.Join(os.Chmod(filepath.Dir(base), 0o755), os.Chmod(base, 0o755), os.Mkdir(u.folder, 0o755), os.Chown(u.folder, secondUID, secondUID))
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, u.notTheirs, "not theirs", 0o600)
	return u
}

func (u *secondUser) command(script string) *exec.Cmd {
	cmd := exec.Command("/bin/sh", "-c", script) // #nosec G204 -- a script of this test
	cmd.Dir = u.folder
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: &syscall.Credential{Uid: secondUID, Gid: secondUID}}
	return cmd
}

// does runs a script as the other user.
func (u *secondUser) does(script string) string {
	u.t.Helper()
	out, err := u.command(script).CombinedOutput()
	if err != nil {
		u.t.Fatalf("%s: %v %s", script, err, out)
	}
	return string(out)
}

// keepsDoing runs a script again and again until the test calls what it returns.
func (u *secondUser) keepsDoing(script string) (stop func()) {
	u.t.Helper()
	cmd := u.command("while :; do " + script + "; done 2>/dev/null")
	if err := cmd.Start(); err != nil {
		u.t.Fatal(err)
	}
	stop = func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() }
	u.t.Cleanup(stop)
	return stop
}

func (u *secondUser) hasNot(what string) {
	u.t.Helper()
	info, err := os.Lstat(u.notTheirs)
	if err != nil {
		u.t.Fatal(err)
	}
	if st := info.Sys().(*syscall.Stat_t); st.Uid != 0 || st.Gid != 0 || info.Mode() != 0o600 || readTestFile(u.t, u.notTheirs) != "not theirs" {
		u.t.Fatalf("%s: the file that is not theirs is %v of %d:%d with %q", what, info.Mode(), st.Uid, st.Gid, readTestFile(u.t, u.notTheirs))
	}
}

// ownerIs checks whose a file is and its mode.
func (u *secondUser) ownerIs(path string, uid uint32, mode uint32) {
	u.t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		u.t.Fatal(err)
	}
	if st := info.Sys().(*syscall.Stat_t); st.Uid != uid || unixModeBits(info.Mode()) != mode {
		u.t.Errorf("%s belongs to %d with mode %04o; want %d, %04o", path, st.Uid, unixModeBits(info.Mode()), uid, mode)
	}
}

const swapForALink = `[ -f app.conf ] && [ ! -L app.conf ] && ln -sfn ../not-theirs .swap && mv -f .swap app.conf`

func TestSettingAnOwnerWhileAnotherUserSwapsAsRoot(t *testing.T) {
	u := newSecondUser(t)
	stop := u.keepsDoing(swapForALink)
	seen := filepath.Join(u.folder, "seen")
	stopReading := u.keepsDoing(`cat ./*.part ./.fleet-* >> seen`)
	done := 0
	for i := range 300 {
		_ = os.Remove(u.file)
		create := editGive(u.file, "for the other user", "65534", "65534", 0o666)
		create.Create = true
		if _, err := runEdit(create); err == nil {
			done++
		}
		if _, err := runEdit(editGive(u.file, fmt.Sprint("again ", i), "65534", "65534", 0o666)); err == nil {
			done++
		}
		u.hasNot("setting an owner")
		// What is for root alone is never theirs to read, not even on its way.
		_ = os.Remove(u.file)
		create = editGive(u.file, "TOP-SECRET", "root", "root", 0o600)
		create.Create = true
		if _, err := runEdit(create); err == nil {
			done++
		}
	}
	stop()
	stopReading()
	if done == 0 {
		t.Error("not one edit was made")
	}
	if data, _ := os.ReadFile(seen); strings.Contains(string(data), "TOP-SECRET") {
		t.Error("the other user read what is for root")
	}
	t.Logf("%d edits were made", done)
}

// What the former owner has prepared does not outlive them.
func TestANewOwnerIsTheOnlyOwnerAsRoot(t *testing.T) {
	u := newSecondUser(t)
	u.does("echo old > app.conf; chmod 4755 app.conf")
	if _, err := runEdit(editGive(u.file, "a program of root", "root", "", 0)); err != nil {
		t.Fatal(err)
	}
	u.ownerIs(u.file, 0, 0o755)

	// An ACL of the file, and one the folder gives to every new file.
	grants := acl(6, 6, 4, 6, 4)
	binary.LittleEndian.PutUint32(grants[aclHeaderLen+aclEntryLen+4:], secondUID) // whom the second entry names
	u.does("rm -f app.conf; echo old > app.conf; chmod 644 app.conf")
	setACL(t, u.file, aclAccessXattr, grants)
	if _, err := runEdit(editGive(u.file, "TOP-SECRET", "root", "root", 0o640)); err != nil {
		t.Fatal(err)
	}
	if out := u.does("cat app.conf 2>&1 || true"); strings.Contains(out, "TOP-SECRET") || readACL(u.file) != "" {
		t.Errorf("the former owner reads %q, the ACL is %q", out, readACL(u.file))
	}
	setACL(t, u.folder, "system.posix_acl_default", grants)
	if err := os.Remove(u.file); err != nil {
		t.Fatal(err)
	}
	create := editGive(u.file, "TOP-SECRET", "root", "root", 0o640)
	create.Create = true
	if _, err := runEdit(create); err != nil {
		t.Fatal(err)
	}
	if out := u.does("cat app.conf 2>&1 || true"); strings.Contains(out, "TOP-SECRET") || readACL(u.file) != "" {
		t.Errorf("the owner of the folder reads %q, the ACL is %q", out, readACL(u.file))
	}
	if err := unix.Removexattr(u.folder, "system.posix_acl_default"); err != nil {
		t.Fatal(err)
	}

	// Somebody's link leads nowhere, and theirs in a folder of root is one too.
	u.does("rm -f app.conf; ln -s ../not-theirs app.conf")
	if _, err := runEdit(editGive(u.file, "x", "65534", "", 0o666)); err == nil || !strings.Contains(err.Error(), "owned by another user") {
		t.Errorf("a link of theirs: %v", err)
	}
	// One that root has made in their folder can be put in another's place.
	if err := errors.Join(os.Remove(u.file), os.Symlink("../not-theirs", u.file)); err != nil {
		t.Fatal(err)
	}
	if _, err := runEdit(editGive(u.file, "x", "65534", "", 0o666)); err == nil || !strings.Contains(err.Error(), "another user can change") {
		t.Errorf("a link of root in their folder: %v", err)
	}
	u.hasNot("links")
}

func TestTheUndoWhileAnotherUserSwapsAsRoot(t *testing.T) {
	u := newSecondUser(t)
	r := &undoRig{t: t, kept: filepath.Join(filepath.Dir(u.folder), "state"), file: u.file}
	r.files = NewFileManagerKeeping(r.kept).(*fileManager)
	saved := undoPause
	undoPause = time.Millisecond
	t.Cleanup(func() { undoPause = saved })

	// A file that is not theirs in a folder of theirs: they can move it out of
	// the way, and put one of their own there, but not read it.
	writeTestFile(t, u.file, "TOP-SECRET", 0o600)
	command := r.replace("secret", "as captured")
	u.does("mv app.conf away; echo mine > app.conf; chmod 666 app.conf")
	r.want(command, "back as it was")
	u.ownerIs(u.file, 0, 0o600)
	if out := u.does("cat app.conf away 2>&1 || true"); strings.Contains(out, "TOP-SECRET") {
		t.Errorf("they read %q", out)
	}
	u.does("rm -f app.conf away")

	// They swap the file, and the folder above it, all the time.
	stop := u.keepsDoing(swapForALink + `; rm -f app.conf; echo evil > app.conf`)
	stopFolder := u.keepsDoing(`mkdir -p conf; rm -rf conf; ln -sfn .. conf; rm -f conf`)
	made, undone := 0, 0
	for i := range 300 {
		path := u.file
		if i%2 == 1 {
			path = filepath.Join(u.folder, "conf", "not-theirs")
		}
		p := proto.FileEditPayload{Path: path, Replace: true, Content: []byte("as captured"), ContentSHA256: sha256Hex([]byte("as captured")), UndoID: fmt.Sprint("edit-", i), Create: i%4 > 1}
		if res, err := r.edit(p); err == nil {
			made++
			if _, err := r.undo(res.Undo); err == nil {
				undone++
			}
		}
		u.hasNot("the undo")
	}
	stop()
	stopFolder()
	if made == 0 {
		t.Error("not one edit was made")
	}
	t.Logf("%d edits were made and %d taken back", made, undone)
	entries, err := os.ReadDir(filepath.Dir(u.folder))
	if err != nil || len(entries) != 3 {
		t.Errorf("beside their folder there are now %v (%v)", entries, err)
	}
}

func TestLookWhileAnotherUserSwapsAsRoot(t *testing.T) {
	u := newSecondUser(t)
	u.does("echo theirs > app.conf; mkdir conf; echo theirs > conf/not-theirs")
	stop := u.keepsDoing(swapForALink + `; rm -f app.conf; echo theirs > app.conf`)
	stopFolder := u.keepsDoing(`mv conf was; ln -s .. conf; rm -f conf; mv was conf`)
	seen, links := 0, 0
	for range 2000 {
		for _, path := range []string{u.file, filepath.Join(u.folder, "conf", "not-theirs")} {
			res, err := look(path)
			if strings.Contains(string(res.Content), "not theirs") {
				t.Fatalf("%s: the file that is not theirs was read: %+v", path, res)
			}
			if err == nil && res.Link == "" {
				seen++
			} else if err == nil {
				links++
			}
		}
	}
	stop()
	stopFolder()
	if seen == 0 {
		t.Error("the file was never seen")
	}
	t.Logf("the file was seen %d times and a link %d times", seen, links)
	u.does("rm -rf app.conf; ln -s ../not-theirs app.conf")
	if res, err := look(u.file); err != nil || res.Link != "../not-theirs" || res.NotFollowedCode != proto.LookUnsafePath || len(res.Content) != 0 {
		t.Errorf("%+v, %v", res, err)
	}
}
