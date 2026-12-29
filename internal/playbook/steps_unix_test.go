// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package playbook

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/cenvero/fleet/internal/runs"
	"github.com/cenvero/fleet/pkg/proto"
)

const bad = "- {name: bad, apply: exit 1}\n"

func TestFile(t *testing.T) {
	f := newFixture(t)
	target := filepath.Join(f.box, "shop.conf")
	f.write("files/shop.conf", "port {{port}}\n")
	text := `inputs: {port: {default: "80"}}
on_fail: rollback
steps:
- name: conf
  file: {to: "` + target + `", from: files/shop.conf, values: true, mode: "0640"}
`
	trial := f.run(text, Request{Check: true}, runs.StateSucceeded)
	expect(t, trial, "web-01", "changed Would make the file")
	if r := result(t, trial, "web-01", 1); !strings.Contains(r.Diff, "+port 80") {
		t.Errorf("diff %q", r.Diff)
	}
	if f.got("shop.conf") != "" {
		t.Fatal("a trial made the file")
	}
	expect(t, f.run(text+bad, Request{}, runs.StateFailed), "web-01", "changed Made the file / undone Deleted the new file again")
	if _, err := os.Stat(target); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("it is still there: %v", err)
	}
	expect(t, f.run(text, Request{}, runs.StateSucceeded), "web-01", "changed Made the file")
	perm := func(want fs.FileMode) {
		t.Helper()
		if info, err := os.Stat(target); err != nil || info.Mode().Perm() != want {
			t.Errorf("%v, %v; want %v", info.Mode(), err, want)
		}
	}
	perm(0o640)
	expect(t, f.run(text, Request{}, runs.StateSucceeded), "web-01", "ok Already as it should be")

	if err := os.Chmod(target, 0o644); err != nil { // #nosec G302 -- what the test is about
		t.Fatal(err)
	}
	d := f.run(text+bad, Request{Inputs: map[string]string{"port": "81"}}, runs.StateFailed)
	expect(t, d, "web-01", "changed Replaced the file and changed its permissions from 0644 to 0640 / undone Brought the former file back")
	if r := result(t, d, "web-01", 1); !strings.Contains(r.Diff, "-port 80") || !strings.Contains(r.Diff, "+port 81") {
		t.Errorf("diff %q", r.Diff)
	}
	if f.got("shop.conf") != "port 80" {
		t.Errorf("%q", f.got("shop.conf"))
	}
	perm(0o644)
	if left, _ := filepath.Glob(filepath.Join(f.engine.Runs.Dir, "*", "former")); len(left) != 0 {
		t.Errorf("former files are left: %v", left)
	}

	// What somebody else changed since is left alone.
	d = f.run(text+"- {name: meddle, apply: 'echo mine > \"$BOX/shop.conf\"; exit 1'}\n", Request{Inputs: map[string]string{"port": "82"}}, runs.StateFailed)
	if r := result(t, d, "web-01", 1); r.Undo == nil || r.Undo.Status != runs.UndoFailed || !strings.Contains(r.Undo.Message, "changed by something else since") || f.got("shop.conf") != "mine" {
		t.Errorf("%+v, %q", r.Undo, f.got("shop.conf"))
	}

	for to, want := range map[string]string{
		filepath.Join(f.box, "no", "folder"): "failed There is no folder for ",
		f.box:                                "failed There is something at this place that is not a file",
	} {
		d := f.run("- {name: a, file: {to: \""+to+"\", text: x}}\n", Request{}, runs.StateFailed)
		if r := result(t, d, "web-01", 1); !strings.HasPrefix(r.Status+" "+r.Message, want) {
			t.Errorf("%s: %+v", to, r)
		}
	}
}

// secondGroup is a group of the user of the tests besides their first, which a
// file can be given to without being root. -1 is none.
func secondGroup() int {
	groups, _ := os.Getgroups()
	i := slices.IndexFunc(groups, func(g int) bool { return g != os.Getegid() })
	if i < 0 {
		return -1
	}
	return groups[i]
}

func statOf(t *testing.T, path string) *syscall.Stat_t {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t)
}

func TestFileOwner(t *testing.T) {
	f := newFixture(t)
	target := filepath.Join(f.box, "shop.conf")
	step := func(fields string) string {
		return "on_fail: rollback\nsteps:\n- {name: own, file: {to: " + strconv.Quote(target) + ", text: \"x\\n\", " + fields + "}}\n"
	}
	f.put("shop.conf", "former")
	me, group := strconv.Itoa(os.Getuid()), int(statOf(t, target).Gid)

	// One that does not exist is found out before anything is written, and a
	// trial does not mind: a step before this one may be there to make it.
	for fields, want := range map[string]string{
		"owner: nobody-there":                    "failed There is no user nobody-there on the server",
		"owner: '" + me + "', group: nobodies-x": "failed There is no group nobodies-x on the server",
	} {
		expect(t, f.run(step(fields), Request{}, runs.StateFailed), "web-01", want)
		if r := result(t, f.run(step(fields), Request{Check: true}, runs.StateSucceeded), "web-01", 1); !strings.Contains(r.Message, "Would replace the file and give it to ") {
			t.Errorf("%s: a trial says %q", fields, r.Message)
		}
	}
	if os.Getuid() != 0 {
		expect(t, f.run(step("owner: root"), Request{}, runs.StateFailed), "web-01", "failed The agent may not give a file to root")
	}
	if f.got("shop.conf") != "former" {
		t.Errorf("a step that failed left %q", f.got("shop.conf"))
	}

	// The numbers of the owner and the group mean the same as their names.
	f.put("shop.conf", "x")
	expect(t, f.run(step(fmt.Sprintf("owner: '%s', group: '%d'", me, group)), Request{}, runs.StateSucceeded), "web-01", "ok Already as it should be")

	if other := secondGroup(); other >= 0 {
		f.put("shop.conf", "former")
		fields := fmt.Sprintf("group: '%d', mode: \"0640\"", other)
		is := func(text string, group, mode int) {
			t.Helper()
			if st := statOf(t, target); f.got("shop.conf") != text || int(st.Gid) != group || int(st.Mode)&0o7777 != mode {
				t.Errorf("%q, group %d, mode %04o; want %q, %d, %04o", f.got("shop.conf"), st.Gid, st.Mode&0o7777, text, group, mode)
			}
		}
		done := fmt.Sprintf("changed Replaced the file, changed its permissions from 0600 to 0640 and gave it to the group %d", other)
		expect(t, f.run(step(fields)+bad, Request{}, runs.StateFailed), "web-01", done+" / undone Brought the former file back")
		is("former", group, 0o600)
		expect(t, f.run(step(fields), Request{}, runs.StateSucceeded), "web-01", done)
		is("x", other, 0o640)
		expect(t, f.run(step(fields), Request{}, runs.StateSucceeded), "web-01", "ok Already as it should be")
		// Only who may read it changes.
		expect(t, f.run(step(fmt.Sprintf("group: '%d'", group))+bad, Request{}, runs.StateFailed), "web-01", fmt.Sprintf("changed Gave it to the group %d / undone Brought the former file back", group))
		is("x", other, 0o640)
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		expect(t, f.run(step(fmt.Sprintf("group: '%d', mode: \"2750\"", other)), Request{}, runs.StateSucceeded), "web-01", fmt.Sprintf("changed Made the file and gave it to the group %d", other))
		is("x", other, 0o2750)
	}
	if f.got("did") != "" {
		t.Errorf("a program was run on the file's name: %s", f.got("did"))
	}
}

// An agent that cannot set them itself is not helped out with commands, which
// work on whatever has the file's name by then.
func TestFileOwnerNeedsANewAgent(t *testing.T) {
	f := newFixture(t)
	f.old = []string{proto.CapabilityFileEditAttributes}
	f.program("chmod", `echo "chmod $*" >> "$BOX/did"; exec /bin/chmod "$@"`)
	target := filepath.Join(f.box, "shop.conf")
	step := func(fields string) string {
		return "on_fail: rollback\nsteps:\n- {name: own, file: {to: " + strconv.Quote(target) + ", text: \"x\\n\"" + fields + "}}\n"
	}
	const refused = "failed Needs a newer agent: this one cannot set the owner or the permissions of a file safely"
	for _, there := range []bool{false, true} {
		for _, fields := range []string{", owner: root", ", group: daemon", ", mode: \"4755\""} {
			expect(t, f.run(step(fields), Request{}, runs.StateFailed), "web-01", refused)
			expect(t, f.run(step(fields), Request{Check: true}, runs.StateFailed), "web-01", refused)
		}
		if there && f.got("shop.conf") != "former" || !there && f.got("shop.conf") != "" {
			t.Errorf("it wrote %q", f.got("shop.conf"))
		}
		f.put("shop.conf", "former")
	}
	// What needs neither goes on as before.
	expect(t, f.run(step("")+bad, Request{}, runs.StateFailed), "web-01", "changed Replaced the file / undone Brought the former file back")
	expect(t, f.run(step(", mode: \"0600\""), Request{}, runs.StateSucceeded), "web-01", "changed Replaced the file")
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	expect(t, f.run(step(", mode: \"0640\""), Request{}, runs.StateSucceeded), "web-01", "changed Made the file")
	if st := statOf(t, target); st.Mode&0o7777 != 0o640 {
		t.Errorf("mode %04o", st.Mode&0o7777)
	}
	if f.got("did") != "" {
		t.Errorf("a program was run on the file's name: %s", f.got("did"))
	}
}

// A link in a folder that others can write to is no way to set an owner by. The
// content alone goes through one of the agent's own, as with any other edit, and
// so does taking that back.
func TestFileBehindALink(t *testing.T) {
	f := newFixture(t)
	shared, link := filepath.Join(f.box, "shared"), filepath.Join(f.box, "shared", "link")
	if err := errors.Join(os.Mkdir(shared, 0o700), os.Chmod(shared, 0o777), os.Symlink(filepath.Join(f.box, "shop.conf"), link)); err != nil { // #nosec G302 -- what the test is about
		t.Fatal(err)
	}
	f.put("shop.conf", "former")
	step := func(fields string) string {
		return "on_fail: rollback\nsteps:\n- {name: own, file: {to: " + strconv.Quote(link) + ", text: \"x\\n\"" + fields + "}}\n"
	}
	expect(t, f.run(step("")+bad, Request{}, runs.StateFailed), "web-01", "changed Replaced the file / undone Brought the former file back")
	expect(t, f.run(step(", mode: \"0644\""), Request{}, runs.StateFailed), "web-01", "failed The path leads through a link that another user can change, so name the real path instead")
	if st := statOf(t, filepath.Join(f.box, "shop.conf")); f.got("shop.conf") != "former" || st.Mode&0o7777 != 0o600 {
		t.Errorf("%q, mode %04o", f.got("shop.conf"), st.Mode&0o7777)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("the link is %v (%v)", info, err)
	}
}

// Whoever may write to the folder a file is put in puts a link in its place as
// soon as it is there. The file the link leads to stays as it is.
func TestAnOwnerIsOnlySetOnTheFileOfTheStep(t *testing.T) {
	f := newFixture(t)
	f.program("chown", `exec /usr/bin/env -i PATH=/usr/bin:/bin:/usr/sbin:/sbin chown "$@"`)
	home, elsewhere := filepath.Join(f.box, "home"), filepath.Join(f.box, "elsewhere")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	f.put("elsewhere", "not theirs")
	target := filepath.Join(home, "app.conf")
	// Any chown moves the time of the last change, even one that changes nothing.
	changed := func() string { info, _ := os.Lstat(elsewhere); return fmt.Sprintf("%+v", info.Sys()) }
	before := changed()
	for range 20 {
		_ = os.Remove(target)
		stop, ended := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(ended)
			for {
				select {
				case <-stop:
					return
				default:
				}
				if info, err := os.Lstat(target); err == nil && info.Mode().IsRegular() {
					link := filepath.Join(home, "swap")
					_ = os.Symlink(elsewhere, link)
					_ = os.Rename(link, target)
					return
				}
			}
		}()
		text := fmt.Sprintf("steps:\n- name: conf\n  file: {to: %q, text: \"x\\n\", owner: \"%d\", group: \"%d\"}\n", target, os.Getuid(), max(secondGroup(), os.Getgid()))
		f.start(f.plan(text, Request{}), nil).Wait()
		close(stop)
		<-ended
	}
	if now := changed(); now != before {
		t.Errorf("the file the link leads to was changed:\n%s\n%s", before, now)
	}
}

func TestFilesStayInTheFolder(t *testing.T) {
	f := newFixture(t)
	outside := filepath.Join(filepath.Dir(f.dir), "outside")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"files/abs": outside, "files/rel": "../../outside", "files/dir": filepath.Dir(f.dir), "files/inside": "shop"} {
		if err := os.Symlink(target, filepath.Join(f.dir, filepath.FromSlash(link))); err != nil {
			t.Fatal(err)
		}
	}
	f.write("files/shop", "x")
	try := func(from string) error {
		_, err := f.tryPlan("- {name: a, file: {to: /x, from: '"+from+"'}}\n", Request{})
		return err
	}
	for _, from := range []string{"files/abs", "files/rel", "files/dir/outside", "../outside", "files/../../outside", "files", "/etc/passwd"} {
		if err := try(from); err == nil {
			t.Errorf("%s was read", from)
		}
	}
	if err := try("files/inside"); err != nil {
		t.Errorf("a link inside: %v", err)
	}
	// A playbook in the controller's own folder does not hand out its keys.
	path := filepath.Join(f.app.ConfigDir, "x.yaml")
	if err := os.WriteFile(path, []byte("name: x\nsteps: [{name: a, file: {to: /x, from: keys/id_ed25519}}]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Plan(Request{Playbook: path, Servers: []string{"web-01"}}); err == nil || !strings.Contains(err.Error(), "belongs to Fleet itself") {
		t.Errorf("the controller's key: %v", err)
	}
}

func TestPackage(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the agent says which system it runs on, and packages are for Linux")
	}
	f := newFixture(t)
	f.put("pkg-curl", "8.1")
	install := "on_fail: rollback\nsteps:\n- {name: soft, package: {name: [nginx, curl]}}\n"
	expect(t, f.run(install, Request{Check: true}, runs.StateSucceeded), "web-01", "changed Would install nginx")
	if f.got("did") != "" {
		t.Fatalf("a trial did %q", f.got("did"))
	}
	d := f.run(install+bad, Request{}, runs.StateFailed)
	expect(t, d, "web-01", "changed Installed nginx 2.0 / undone Removed nginx again; packages it brought along may still be there")
	if f.got("pkg-nginx") != "" || f.got("pkg-curl") != "8.1" {
		t.Errorf("nginx %q, curl %q", f.got("pkg-nginx"), f.got("pkg-curl"))
	}
	expect(t, f.run(install, Request{}, runs.StateSucceeded), "web-01", "changed Installed nginx 2.0")
	expect(t, f.run(install, Request{}, runs.StateSucceeded), "web-01", "ok Already there: nginx 2.0 and curl 8.1")
	latest := "on_fail: rollback\nsteps:\n- {name: soft, package: {name: [nginx, curl], state: latest}}\n"
	d = f.run(latest+bad, Request{}, runs.StateFailed)
	expect(t, d, "web-01", "changed Updated curl 2.0 / none The version before cannot be brought back")
	expect(t, f.run(latest, Request{}, runs.StateSucceeded), "web-01", "ok Up to date: nginx 2.0 and curl 2.0")
	remove := "- {name: soft, package: {name: nginx, state: removed}}\n"
	expect(t, f.run(remove, Request{Check: true}, runs.StateSucceeded), "web-01", "changed Would remove nginx")
	expect(t, f.run(remove, Request{}, runs.StateSucceeded), "web-01", "changed Removed nginx")
	expect(t, f.run(remove, Request{}, runs.StateSucceeded), "web-01", "ok Not installed, so there is nothing to remove")
	f.put("apt-fails", "x")
	expect(t, f.run(install, Request{}, runs.StateFailed), "web-01", "failed There is no package of this name")
	if !strings.Contains(f.got("did"), "--force-confold") {
		t.Errorf("the administrator's configuration files are not kept: %s", f.got("did"))
	}
}

func TestService(t *testing.T) {
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		t.Skip("the commands look whether the system runs systemd")
	}
	f := newFixture(t)
	step := func(fields string) string {
		return "on_fail: rollback\nsteps:\n- {name: s, service: {name: nginx, " + fields + "}}\n"
	}
	expect(t, f.run(step("state: running"), Request{}, runs.StateFailed), "web-01", "failed There is no service nginx")
	f.put("svc-nginx", "inactive")
	expect(t, f.run(step("state: running, at_boot: true"), Request{Check: true}, runs.StateSucceeded), "web-01", "changed Would start nginx and let nginx start with the server")
	if f.got("did") != "" {
		t.Fatalf("a trial did %q", f.got("did"))
	}
	d := f.run(step("state: running, at_boot: true")+bad, Request{}, runs.StateFailed)
	expect(t, d, "web-01", "changed nginx was started and set to start with the server / undone nginx does not run any more and does not start with the server any more")
	if f.got("svc-nginx") != "inactive" {
		t.Errorf("it is %s", f.got("svc-nginx"))
	}
	expect(t, f.run(step("state: stopped"), Request{}, runs.StateSucceeded), "web-01", "ok nginx does not run already")
	expect(t, f.run(step("state: running, at_boot: true"), Request{}, runs.StateSucceeded), "web-01", "changed nginx was started and set to start with the server")
	expect(t, f.run(step("state: running, at_boot: true"), Request{}, runs.StateSucceeded), "web-01", "ok nginx runs already")
	expect(t, f.run(step("at_boot: true"), Request{}, runs.StateSucceeded), "web-01", "ok It is so already")
	expect(t, f.run(step("state: stopped")+bad, Request{}, runs.StateFailed), "web-01", "changed nginx was stopped / undone nginx runs again")

	// A service that read new settings reads the former ones again once they
	// are back: that is done last.
	f.put("did", "")
	f.put("conf", "old")
	d = f.run(`on_fail: rollback
steps:
- {name: conf, file: {to: "`+f.box+`/conf", text: "new\n"}}
- {name: s, service: {name: nginx, state: reloaded}, if_changed: conf}
`+bad, Request{}, runs.StateFailed)
	expect(t, d, "web-01", "changed Replaced the file / undone Brought the former file back", "changed nginx was told to read its settings again / undone nginx read its settings once more")
	if f.got("did") != "reload nginx\nreload nginx" || f.got("conf") != "old" {
		t.Errorf("did %q, conf %q", f.got("did"), f.got("conf"))
	}
	// One that the undo has stopped is not told anything any more.
	f.put("svc-nginx", "inactive")
	d = f.run("on_fail: rollback\nsteps:\n- {name: r, service: {name: nginx, state: running}}\n- {name: s, service: {name: nginx, state: reloaded}}\n"+bad, Request{}, runs.StateFailed)
	expect(t, d, "web-01", "changed nginx was started / undone nginx does not run any more", "changed nginx was told to read its settings again / undone nginx does not run any more")
	f.put("svc-nginx", "active")
	f.put("svc-fails", "x")
	d = f.run(step("state: restarted"), Request{}, runs.StateFailed)
	if r := result(t, d, "web-01", 1); !strings.HasPrefix(r.Message, "nginx: ") {
		t.Errorf("%+v", r)
	}
}

func TestUpdatesGoOnWhenTheRunIsStopped(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the commands are those for Linux")
	}
	f := newFixture(t)
	f.slowUpdates()
	text := "- {name: u, updates: all}\n- {name: r, restart: if_needed}\n"
	expect(t, f.run(text, Request{Check: true}, runs.StateSucceeded), "web-01", "changed Would install 2 updates", "ok Not needed now, but the steps before this one may change that")
	active := f.start(f.plan(text, Request{}), nil)
	f.await("begun")
	other := f.run("- {name: u, updates: all}\n", Request{}, runs.StateFailed)
	expect(t, other, "web-01", "failed Updates are being installed there already")
	if _, err := f.engine.Cancel(active.ID); err != nil {
		t.Fatal(err)
	}
	d := f.wait(active, runs.StateCanceled)
	expect(t, d, "web-01", "failed Fleet does not wait any longer, but the updates go on being installed there", "skipped Not done, because the run was stopped")
	f.put("go", "x")
	f.await("installed")
	f.waitForJobs()
	expect(t, f.run(text, Request{}, runs.StateSucceeded), "web-01", "ok Already up to date", "ok Not needed")
	if n := len(f.lines("begun")); n != 2 {
		t.Errorf("installed %d times", n)
	}
}

func TestRestart(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the commands are those for Linux")
	}
	f := newFixture(t)
	d := f.runQuiet("- {name: r, restart: always}\n- {name: after, apply: 'cat /x/boot_id'}\n", Request{}, runs.StateSucceeded)
	if r := result(t, d, "web-01", 1); r.Status != runs.StatusChanged || !strings.HasPrefix(r.Message, "Back after ") {
		t.Errorf("%+v", r)
	}
	if r := result(t, d, "web-01", 2); r.Stdout != "boot-1\n" {
		t.Errorf("the next step ran before the restart: %+v", r)
	}
	expect(t, f.run("- {name: r, restart: always}\n", Request{Check: true}, runs.StateSucceeded), "web-01", "changed Would restart the server")
	if len(f.lines("did")) != 1 {
		t.Errorf("a trial did %v", f.lines("did"))
	}
	f.put("hangs", "x")
	f.engine.times.RestartLimit = f.engine.times.RestartPoll
	expect(t, f.runQuiet("- {name: r, restart: always}\n", Request{}, runs.StateFailed), "web-01", "failed It did not restart")
}

func TestWait(t *testing.T) {
	f := newFixture(t)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(503)
		}
	}))
	defer web.Close()
	port := web.Listener.Addr().(*net.TCPAddr).Port
	if runtime.GOOS == "linux" {
		d := f.run(fmt.Sprintf("- {name: p, wait: {port: %d}}\n", port), Request{}, runs.StateSucceeded)
		expect(t, d, "web-01", fmt.Sprintf("ok Port %d is in use", port))
		d = f.run("- {name: p, wait: {port: 1, for: 50ms}}\n", Request{}, runs.StateFailed)
		if r := result(t, d, "web-01", 1); !strings.HasSuffix(r.Message, "but no program uses port 1") {
			t.Errorf("%+v", r)
		}
	}
	_, noCurl := exec.LookPath("curl")
	if _, noWget := exec.LookPath("wget"); noCurl == nil || noWget == nil {
		d := f.run(strings.ReplaceAll("- {name: u, wait: {url: 'URL/health'}}\n- {name: s, wait: {url: 'URL/x', status: 503}}\n- {name: w, wait: {url: 'URL/x', for: 50ms}}\n", "URL", web.URL), Request{}, runs.StateFailed)
		if r := result(t, d, "web-01", 3); result(t, d, "web-01", 2).Status != runs.StatusOK || !strings.HasSuffix(r.Message, "but it answers with the status 503") {
			t.Errorf("%s", table(d))
		}
	}
	d := f.run("- {name: c, wait: {command: 'echo x >> \"$BOX/looks\"; test \"$(wc -l < \"$BOX/looks\")\" -ge 3', for: 2m}}\n", Request{}, runs.StateSucceeded)
	if r := result(t, d, "web-01", 1); !strings.HasPrefix(r.Message, "The command succeeded, after ") {
		t.Errorf("%+v", r)
	}
	f.put("looks", "")
	d = f.run("- {name: c, wait: {command: 'echo x >> \"$BOX/looks\"'}}\n", Request{Check: true}, runs.StateSucceeded)
	expect(t, d, "web-01", "skipped Would wait until the command succeeds")
	if f.got("looks") != "" {
		t.Error("a trial ran the command")
	}
}
