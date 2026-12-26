// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tasks

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/testutil"
)

// box is a pretended server: scripts run in a real shell that finds only the
// programs put there.
type box struct {
	t    *testing.T
	bin  string
	home string
}

func newBox(t *testing.T) *box {
	t.Helper()
	testutil.NeedPOSIXShell(t)
	b := &box{t: t, bin: t.TempDir(), home: t.TempDir()}
	for _, name := range []string{"sh", "awk", "cat", "chmod", "date", "du", "find", "grep", "head", "id", "ln", "ls", "mkdir", "mktemp", "nice", "readlink", "rm", "sed", "sleep", "sort", "tail", "uname", "df"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(b.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

// program puts a stand-in there. It writes down how it was called.
func (b *box) program(name, script string) {
	b.t.Helper()
	path := filepath.Join(b.bin, name)
	_ = os.Remove(path)
	text := "#!/bin/sh\nprintf '%s\\n' \"" + name + " $*\" >>\"$BOX/calls\"\n" + script + "\n"
	if err := os.WriteFile(path, []byte(text), 0o700); err != nil { // #nosec G306 -- a program
		b.t.Fatal(err)
	}
}

// root makes the scripts believe that they run as root.
func (b *box) root() { b.program("id", "echo 0") }

func (b *box) file(name, text string) {
	b.t.Helper()
	if err := os.WriteFile(filepath.Join(b.home, name), []byte(text), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

func (b *box) calls() string {
	data, _ := os.ReadFile(filepath.Join(b.home, "calls"))
	return string(data)
}

func (b *box) run(task, goos string, params map[string]string) Result {
	b.t.Helper()
	command, err := Command(task, goos, params)
	if err != nil {
		b.t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("/bin/sh", "-c", command) // #nosec G204 -- fleet's own script
	cmd.Env = []string{"PATH=" + b.bin, "BOX=" + b.home, "LANG=de_DE.UTF-8", "LC_ALL=de_DE.UTF-8"}
	cmd.Dir = b.home
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		b.t.Fatal(err)
	}
	b.t.Logf("%s:\n%s%s", task, stdout.String(), stderr.String())
	return Read(task, goos, params, Output{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: cmd.ProcessState.ExitCode()})
}

func (b *box) want(r Result, state, summary string) {
	b.t.Helper()
	if r.State != state || r.Summary != summary {
		b.t.Errorf("%s, %q; want %s, %q\ndetails: %s", r.State, r.Summary, state, summary, r.Details)
	}
}

// apt is a stand-in that speaks German unless it is told not to, and that has
// fewer updates once it installed them.
func (b *box) apt() {
	b.file("list", aptList)
	b.file("after", aptNone)
	b.program("dpkg-query", "exit 0")
	b.program("dpkg", "exit 0")
	b.program("apt-get", `[ "$LC_ALL" = C ] || { echo "Paketlisten werden gelesen..."; exit 0; }
case " $* " in
*" update "*) echo "Reading package lists..." ;;
*" -s "*) if [ -e "$BOX/installed" ]; then cat "$BOX/after"; else cat "$BOX/list"; fi ;;
*" upgrade "*) read -r x && exit 9; echo "$DEBIAN_FRONTEND $UCF_FORCE_CONFFOLD" >"$BOX/installed"; exit $(cat "$BOX/exit" 2>/dev/null || echo 0) ;;
esac`)
}

func TestAptAsRoot(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.root()
	b.apt()
	b.want(b.run(CheckUpdates, "linux", nil), Done, "3 updates, 2 for security")
	if calls := b.calls(); strings.Contains(calls, "Dir::") || strings.Contains(calls, "-y") {
		t.Errorf("as root it works on the system's own lists, and changes nothing:\n%s", calls)
	}
	b.want(b.run(InstallUpdates, "linux", nil), Done, "3 updates installed")
	how, err := os.ReadFile(filepath.Join(b.home, "installed"))
	if err != nil || strings.TrimSpace(string(how)) != "noninteractive 1" {
		t.Errorf("the frontend and ucf: %q, %v", how, err)
	}
	for _, want := range []string{
		"dpkg --force-confdef --force-confold --configure -a",
		"-o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold --with-new-pkgs upgrade",
	} {
		if !strings.Contains(b.calls(), want) {
			t.Errorf("missing %q in\n%s", want, b.calls())
		}
	}
}

func TestAptFailsHalfWay(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.root()
	b.apt()
	b.file("after", without(aptList, "openssl"))
	b.file("exit", "100")
	b.want(b.run(InstallUpdates, "linux", nil), Failed, "Stopped by an error after 1 of 3 updates")
}

// A package whose service cannot be restarted while systemd is being replaced
// is set up by dpkg afterwards.
func TestAptFinishesWhatFailed(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.root()
	b.apt()
	b.program("sleep", "exit 0")
	b.program("dpkg", `case " $* " in
*" --audit "*) if [ -e "$BOX/installed" ] && [ ! -e "$BOX/finished" ]; then echo "php8.5-fpm is only half configured"; fi ;;
*" --configure "*) if [ -e "$BOX/installed" ]; then : >"$BOX/finished"; echo 0 >"$BOX/exit"; fi ;;
esac`)
	b.file("exit", "100")
	b.want(b.run(InstallUpdates, "linux", nil), Done, "3 updates installed")
}

// Until it is, it counts as something that is left to install.
func TestAptNamesWhatIsHalfDone(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.root()
	b.apt()
	b.file("list", aptNone+"1 not fully installed or removed.\nConf php8.5-fpm (8.5.4-0ubuntu1.9 Ubuntu:26.04/resolute-updates [amd64])\n")
	r := b.run(CheckUpdates, "linux", nil)
	b.want(r, Done, "1 update")
	if names := r.Value.(Updates).Names; len(names) != 1 || names[0] != "php8.5-fpm" {
		t.Errorf("names %q", names)
	}
}

func TestAptWithoutRoot(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.program("id", "echo 1000")
	b.apt()
	b.want(b.run(CheckUpdates, "linux", nil), Done, "3 updates, 2 for security")
	_, copied, ok := strings.Cut(b.calls(), "Dir::State::Lists=")
	if !ok {
		t.Fatalf("it did not work on a copy of the lists:\n%s", b.calls())
	}
	dir, _, _ := strings.Cut(copied, "/lists")
	if _, err := os.Stat(dir); !os.IsNotExist(err) || !strings.HasPrefix(dir, "/tmp/fleet-updates.") {
		t.Errorf("the copy %s is left: %v", dir, err)
	}
	b.want(b.run(InstallUpdates, "linux", nil), Refused, NeedsRoot)
	if strings.Contains(b.calls(), "-y") {
		t.Errorf("it tried to install:\n%s", b.calls())
	}
}

func TestOtherPackageManagers(t *testing.T) {
	t.Parallel()
	installs := `touch() { : >"$1"; }; `
	for _, c := range []struct {
		manager, script       string
		check, install, wants string
	}{
		{"dnf", `case "$*" in
*check-update*--security*) echo "kernel.x86_64 5.14.0-570.12.1.el9_6 baseos"; exit 100 ;;
*check-update*) [ -e "$BOX/installed" ] && exit 0; cat "$BOX/list"; exit 100 ;;
*updateinfo*) echo "RHSA-2026:1 Important/Sec. kernel-5.14.0-570.12.1.el9_6.x86_64" ;;
*upgrade*) touch "$BOX/installed" ;;
esac`, "3 updates, 1 for security", "3 updates installed", "dnf -y upgrade"},
		{"yum", `case "$*" in
*makecache*fast) echo "Error: unknown option"; exit 1 ;;
*check-update*) [ -e "$BOX/installed" ] && exit 0; cat "$BOX/list"; exit 100 ;;
*update) touch "$BOX/installed" ;;
esac`, "3 updates", "3 updates installed", "yum -y update"},
		{"zypper", `case "$*" in
*list-updates) if [ -e "$BOX/installed" ]; then echo "No updates found."; else cat "$BOX/list"; fi ;;
*list-patches) cat "$BOX/patches" ;;
*needs-rebooting) exit 102 ;;
*update|*dist-upgrade) if [ -e "$BOX/self" ]; then touch "$BOX/installed"; exit 102; fi; touch "$BOX/self"; exit 103 ;;
esac`, "2 updates, 1 for security, restart needed", "2 updates installed, restart needed", "zypper --non-interactive"},
		{"pacman", `case "$1" in
-Sy) ;;
-Qu) [ -e "$BOX/installed" ] && exit 1; cat "$BOX/list" ;;
-Syu) touch "$BOX/installed" ;;
esac`, "2 updates", "2 updates installed", "pacman -Syu --noconfirm"},
		{"apk", `case "$*" in
"version -l <") if [ -e "$BOX/installed" ]; then echo "Installed: Available:"; else cat "$BOX/list"; fi ;;
*upgrade) touch "$BOX/installed" ;;
esac`, "2 updates", "2 updates installed", "apk --no-progress upgrade"},
	} {
		t.Run(c.manager, func(t *testing.T) {
			t.Parallel()
			b := newBox(t)
			b.root()
			b.file("list", map[string]string{"dnf": dnfList, "yum": yumList, "zypper": zypperList, "pacman": pacmanList, "apk": apkList}[c.manager])
			b.file("patches", zypperPatches)
			b.program("uname", "echo no-such-kernel-but-no-modules")
			b.program("ls", "exit 1") // no kernel modules, so no restart is due
			b.program(c.manager, installs+c.script)
			b.want(b.run(CheckUpdates, "linux", nil), Done, c.check)
			if _, err := os.Stat(filepath.Join(b.home, "installed")); err == nil {
				t.Fatal("looking for updates installed them")
			}
			b.want(b.run(InstallUpdates, "linux", nil), Done, c.install)
			if !strings.Contains(b.calls(), c.wants) {
				t.Errorf("missing %q in\n%s", c.wants, b.calls())
			}
		})
	}
}

func TestNoPackageManager(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.root()
	b.want(b.run(CheckUpdates, "linux", nil), Failed, "No package manager that fleet knows")
	b.want(b.run(InstallUpdates, "linux", nil), Failed, "No package manager that fleet knows")
	// An apt that does not manage this system.
	b.program("apt-get", "exit 9")
	b.program("dpkg-query", "exit 1")
	b.want(b.run(CheckUpdates, "linux", nil), Failed, "No package manager that fleet knows")
}

func TestSoftwareUpdate(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.root()
	b.file("list", macList)
	b.file("after", macNone)
	b.program("softwareupdate", `case "$1" in
-l) if [ -e "$BOX/installed" ]; then cat "$BOX/after"; else cat "$BOX/list"; fi ;;
-i) : >"$BOX/installed" ;;
esac`)
	b.want(b.run(CheckUpdates, "darwin", nil), Done, "2 updates")
	b.want(b.run(InstallUpdates, "darwin", nil), Done, "2 updates installed")
}

func TestRestart(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.program("shutdown", "exit 0")
	b.program("id", "echo 1000")
	b.want(b.run(Restart, "linux", nil), Refused, NeedsRoot)
	if strings.Contains(b.calls(), "shutdown") {
		t.Fatal("it was restarted without root")
	}
	b.root()
	b.want(b.run(Restart, "darwin", nil), Done, "")
	if !strings.Contains(b.calls(), "shutdown -r now") {
		t.Fatalf("calls:\n%s", b.calls())
	}
	b.program("shutdown", "echo 'Failed to talk to init daemon.' >&2; exit 1")
	b.program("systemctl", "exit 1")
	b.program("reboot", "exit 1")
	b.want(b.run(Restart, "darwin", nil), Failed, "It could not be restarted")

	if _, err := os.Stat("/proc/self/comm"); err != nil {
		return
	}
	// While something is being installed, a server is left alone.
	b.program("shutdown", ": >\"$BOX/went\"")
	apt := filepath.Join(b.home, "apt")
	sleep, err := os.ReadFile("/bin/sleep")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(apt, sleep, 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	cmd := exec.Command(apt, "60") // #nosec G204 -- a copy of sleep
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		comm, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "comm"))
		if strings.TrimSpace(string(comm)) == "apt" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the pretended apt did not start")
		}
	}
	b.want(b.run(Restart, "linux", nil), Refused, "Something is being installed there right now")
	if _, err := os.Stat(filepath.Join(b.home, "went")); err == nil {
		t.Fatal("it was restarted in the middle of an installation")
	}
}

func TestComparePrograms(t *testing.T) {
	t.Parallel()
	what := func(name string) map[string]string { return map[string]string{"what": "package", "name": name} }
	b := newBox(t)
	if runtime.GOOS != "darwin" { // a Mac may have Homebrew, which counts as one
		b.want(b.run(Compare, "linux", what("nginx")), Failed, "No package manager that fleet knows")
	}
	b.program("dpkg-query", `case "$*" in
"-W dpkg") exit 0 ;;
*nginx) printf 'installed 1.26.3-3\n' ;;
*removed) printf 'config-files 1.0\n' ;;
*) echo "dpkg-query: no packages found" >&2; exit 1 ;;
esac`)
	b.want(b.run(Compare, "linux", what("nginx")), Done, "1.26.3-3")
	b.want(b.run(Compare, "linux", what("removed")), Done, "Not installed")
	b.want(b.run(Compare, "linux", what("other")), Done, "Not installed")

	b = newBox(t)
	b.program("rpm", `case "$*" in *kernel) printf '5.14.0-1\n5.14.0-2\n' ;; *) echo "package x is not installed"; exit 1 ;; esac`)
	b.want(b.run(Compare, "linux", what("kernel")), Done, "5.14.0-2")
	b.want(b.run(Compare, "linux", what("x")), Done, "Not installed")

	b = newBox(t)
	b.program("apk", `[ "$3" = nginx ] && echo "nginx-1.28.0-r3 x86_64 {nginx} (BSD-2-Clause) [installed]"; exit 0`)
	b.want(b.run(Compare, "linux", what("nginx")), Done, "1.28.0-r3")
	b.want(b.run(Compare, "linux", what("x")), Done, "Not installed")

	b = newBox(t)
	b.program("sw_vers", "echo 26.2")
	b.want(b.run(Compare, "darwin", map[string]string{"what": "system"}), Done, "macOS 26.2")
	for _, w := range []string{"kernel", "timezone"} {
		if r := b.run(Compare, "linux", map[string]string{"what": w}); r.State != Done || r.Summary == "" {
			t.Errorf("%s of this machine: %+v", w, r)
		}
	}
}

func TestDiskSpaceOfAFolderWithAnAwkwardName(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	root := filepath.Join(b.home, `it's "$(touch pwned)" & a`)
	for path, size := range map[string]int{"big/file": 3 << 20, "small/file": 1 << 20, "large file": 2 << 20, "note": 10} {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := b.run(DiskSpace, "linux", map[string]string{"path": root})
	v, ok := r.Value.(Sizes)
	if r.State != Done || !ok || v.Path != root || len(v.Items) != 3 || v.Total < 6<<20 {
		t.Fatalf("%+v", r)
	}
	for i, want := range []struct {
		name   string
		folder bool
	}{{"big", true}, {"large file", false}, {"small", true}} {
		if got := v.Items[i]; got.Path != filepath.Join(root, want.name) || got.Folder != want.folder || got.Bytes < 1<<20 {
			t.Errorf("item %d: %+v, want %s", i, got, want.name)
		}
	}
	if _, err := os.Stat(filepath.Join(b.home, "pwned")); err == nil {
		t.Fatal("the shell read the name")
	}
	b.want(b.run(DiskSpace, "linux", map[string]string{"path": filepath.Join(root, "none")}), Failed, "There is no such folder")
}

func TestDiskSpacePicksTheFullestDisk(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.program("du", `for p; do :; done; printf '10\t%ssub\n20\t%s\n' "$p" "$p"`)
	b.program("find", "exit 0")
	big := filepath.Join(b.home, "big disk")
	if err := os.Mkdir(big, 0o700); err != nil {
		t.Fatal(err)
	}
	b.program("df", `cat <<E
Filesystem     1024-blocks     Used Available Capacity Mounted on
udev               4013240        0   4013240       0% /dev
tmpfs               808160   808160         0     100% /run
/dev/sda1         81106868 32442747  44520000      43% /
/dev/loop3           65536    65536         0     100% /snap/core20/2434
/dev/sda15          126678   120000      6678      95% /boot/efi
/dev/sdb1        103081248 92773123  10308125      90% $BOX/big disk
//nas/share      103081248 10277312  10308125      10% /mnt
E`)
	r := b.run(DiskSpace, "linux", nil)
	if v, ok := r.Value.(Sizes); !ok || v.Path != big || v.Total != 20<<10 {
		t.Errorf("%+v", r)
	}
}

func TestCommandsForWindows(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		task   string
		params map[string]string
	}{
		{CheckUpdates, nil}, {InstallUpdates, nil}, {Restart, nil}, {DiskSpace, map[string]string{"path": `C:\100% ‘sure’ it's`}},
		{Compare, map[string]string{"what": "system"}}, {Compare, map[string]string{"what": "package", "name": "Mozilla Firefox (x64 en-US)"}},
	} {
		command, err := Command(c.task, "windows", c.params)
		if err != nil {
			t.Fatal(err)
		}
		checkWindows(t, c.task, command)
	}
	checkWindows(t, "state", WindowsUpdateState())
	checkWindows(t, "boot", BootID("windows"))
	if got := psQuote(`a'b’c%d"e`); got != `('a''b’’c'+[char]37+'d'+[char]34+'e')` {
		t.Errorf("psQuote: %s", got)
	}
	var impossible *NotPossibleError
	if _, err := Command(Service, "windows", nil); !errors.As(err, &impossible) || err.Error() != "Not possible on Windows" {
		t.Errorf("a service on Windows: %v", err)
	}
}

// checkWindows requires what cmd.exe needs: one line of at most 8191
// characters with nothing it would read inside the quotes.
func checkWindows(t *testing.T, what, command string) {
	t.Helper()
	body, begins := strings.CutPrefix(command, psBegin)
	body, ends := strings.CutSuffix(body, `"`)
	if !begins || !ends || strings.ContainsAny(body, "\"%\n\r") {
		t.Errorf("%s: cmd.exe would change this: %s", what, command)
	}
	if len(command) > 8000 {
		t.Errorf("%s has %d characters", what, len(command))
	}
	if strings.Count(body, "{") != strings.Count(body, "}") || strings.Count(body, "(") != strings.Count(body, ")") || strings.Count(body, "'")%2 != 0 {
		t.Errorf("%s: something is not closed: %s", what, body)
	}
}

func TestIdentify(t *testing.T) {
	t.Parallel()
	for _, task := range Catalog() {
		for _, goos := range task.Systems {
			for _, params := range []map[string]string{
				{"what": "system"}, {"what": "kernel"}, {"what": "timezone"}, {"what": "package", "name": "Firefox (x64)"},
				{"what": "system", "path": ""}, {"what": "system", "path": `/it's a "50%" ‘x’`},
			} {
				command, err := Command(task.ID, goos, params)
				if err != nil {
					continue
				}
				if id, ok := Identify(command); !ok || id != task.ID {
					t.Errorf("%s on %s with %v: %q, %v", task.ID, goos, params, id, ok)
				}
				for _, other := range []string{command + "; id", "id; " + command, strings.Replace(command, "fleet:", "fleet :", 1)} {
					if id, ok := Identify(other); ok {
						t.Errorf("a changed command passes for %s", id)
					}
				}
			}
		}
	}
	for _, command := range []string{"", "id", "p='x'; rm -rf /\necho fleet:", "p=''$(rm -rf /)''\n" + shPrelude + shDiskSpace} {
		if id, ok := Identify(command); ok {
			t.Errorf("%q passes for %s", command, id)
		}
	}
}
