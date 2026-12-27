// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tasks

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/testutil"
)

func num(n int) *int { return &n }

// Outputs of the package managers, as they print them without a terminal.
const (
	aptUpdated = "Hit:1 http://deb.debian.org/debian trixie InRelease\nGet:2 http://security.debian.org/debian-security trixie-security InRelease [43.4 kB]\nFetched 43.4 kB in 1s (60.1 kB/s)\nReading package lists...\n"
	aptList    = `NOTE: This is only a simulation!
      apt-get needs root privileges for real execution.
Reading package lists...
Building dependency tree...
Reading state information...
Calculating upgrade...
The following NEW packages will be installed:
  linux-image-6.12.122+deb13-amd64
The following upgrades have been deferred due to phasing:
  libglib2.0-0t64
The following packages will be upgraded:
  linux-image-amd64 openssl zstd
3 upgraded, 1 newly installed, 0 to remove and 1 not upgraded.
Inst linux-image-6.12.122+deb13-amd64 (6.12.122-1 Debian-Security:13/stable-security [amd64])
Inst linux-image-amd64 [6.12.120-1] (6.12.122-1 Debian-Security:13/stable-security [amd64])
Inst openssl [3.5.9-1~deb13u1] (3.5.10-1~deb13u1 Ubuntu:26.04/resolute-updates, Ubuntu:26.04/resolute-security [amd64])
Inst zstd [1.5.7+dfsg-1] (1.5.7+dfsg-1+deb13u1 Debian:13.8/stable [amd64])
Conf openssl (3.5.10-1~deb13u1 Debian-Security:13/stable-security [amd64])
`
	aptNone  = "Reading package lists...\nBuilding dependency tree...\nCalculating upgrade...\n0 upgraded, 0 newly installed, 0 to remove and 0 not upgraded.\n"
	dnfNoise = "Updating Subscription Management repositories.\nUnable to read consumer identity\n\nThis system is not registered with an entitlement server. You can use subscription-manager to register.\n\n"
	dnfList  = dnfNoise + `
NetworkManager.x86_64                1:1.52.0-7.el9_6          baseos
kernel.x86_64                        5.14.0-570.12.1.el9_6     baseos
openssl-libs.x86_64                  1:3.2.2-6.el9_5.1         baseos
openssl-libs.i686                    1:3.2.2-6.el9_5.1         baseos
Obsoleting Packages
grub2-tools.x86_64                   1:2.06-104.el9_6          baseos
    grub2-tools.x86_64               1:2.06-92.el9             @baseos
`
	dnfSecurity = "kernel.x86_64                        5.14.0-570.12.1.el9_6     baseos\n"
	// yum of CentOS 7 breaks lines that are too long.
	yumList = `
NetworkManager-config-server.noarch    1:1.18.8-2.el7_9         updates
java-1.8.0-openjdk-headless.x86_64     1:1.8.0.402.b06-1.el7_9  updates
python-perf-with-a-very-long-name-indeed.x86_64
                                       3.10.0-1160.108.1.el7    updates
`
	zypperList = `Loading repository data...
Reading installed packages...
S | Repository | Name | Current Version | Available Version | Arch
--+------------+------+-----------------+-------------------+-------
v | Update repository with updates from SUSE Linux Enterprise 15 | libopenssl1_1 | 1.1.1l-150500.17.25.1 | 1.1.1l-150500.17.28.2 | x86_64
v | Main Update Repository | vim | 9.0.2103-150500.20.6.1 | 9.1.0111-150500.20.9.1 | x86_64
`
	zypperPatches = `Repository | Name | Category | Severity | Interactive | Status | Since | Summary
-----------+------+----------+----------+-------------+--------+-------+--------
repo-sle-update | openSUSE-SLE-15.5-2026-549 | security | important | --- | needed | - | Security update for openssl-1_1
repo-update | openSUSE-2026-70 | recommended | moderate | --- | needed | - | Recommended update for vim
`
	pacmanList = "linux 6.17.1.arch1-1 -> 6.17.2.arch1-1\nopenssl 3.6.0-1 -> 3.6.1-1\npostgresql 17.6-1 -> 18.0-1 [ignored]\n"
	apkList    = "Installed:                                Available:\nmusl-1.2.5-r0                           < 1.2.5-r1 \nssl_client-1.36.1-r28                   < 1.36.1-r29 \n"
	macList    = "Software Update Tool\n\nFinding available software\nSoftware Update found the following new or updated software:\n* Label: macOS Tahoe 26.2-25C56\n\tTitle: macOS Tahoe 26.2, Version: 26.2, Size: 3310016KiB, Recommended: YES, Action: restart, \n* Label: Safari26.2TahoeAuto-26.2\n\tTitle: Safari, Version: 26.2, Size: 210112KiB, Recommended: YES, \n"
	macOldList = "Software Update Tool\n\nFinding available software\nSoftware Update found the following new or updated software:\n   * Security Update 2020-005-10.14.6\n\tSecurity Update 2020-005 (10.14.6), 1629238K [recommended] [restart]\n"
	macNone    = "Software Update Tool\n\nFinding available software\nNo new software available.\n"
)

func updatesOutput(manager, refresh, refreshed, list, listed, security, restart string) string {
	return "fleet:root=1\nfleet:manager=" + manager + "\nfleet:refresh\n" + refresh + "fleet:refreshed=" + refreshed + "\nfleet:list\n" + list +
		"fleet:listed=" + listed + "\nfleet:security\n" + security + "fleet:end\nfleet:restart=" + restart + "\n"
}

func updates(count int, security *int, restart bool, names []string) Updates {
	return Updates{Count: count, Security: security, RestartNeeded: restart, Names: names}
}

func TestReadCheckUpdates(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		goos, stdout, stderr string
		exit                 int
		timedOut             bool
		state, summary       string
		value                any
	}{
		"apt": {stdout: updatesOutput("apt", aptUpdated, "0", aptList, "0", "", "1"), state: Done,
			summary: "3 updates, 2 for security, restart needed", value: updates(3, num(2), true, []string{"linux-image-amd64", "openssl", "zstd"})},
		"apt, nothing": {stdout: updatesOutput("apt", aptUpdated, "0", aptNone, "0", "", "0"), state: Done,
			summary: "Up to date", value: updates(0, num(0), false, []string{})},
		"apt, held back": {stdout: updatesOutput("apt", aptUpdated, "0", strings.Replace(aptNone, "and 0 not", "and 2 not", 1), "0", "", "0"), state: Done,
			summary: "Up to date, 2 updates held back", value: updates(0, num(0), false, []string{})},
		"apt, a source is down": {stdout: updatesOutput("apt", "W: Failed to fetch http://ppa/InRelease  Could not connect\nW: Some index files failed to download. They have been ignored, or old ones used instead.\n", "0", aptNone, "0", "", "0"),
			state: Failed, summary: "No updates found, but not all update servers answered"},
		"apt, no network": {stdout: updatesOutput("apt", "E: Failed to fetch http://deb.debian.org/debian/dists/trixie/InRelease  Temporary failure resolving 'deb.debian.org'\n", "100", aptNone, "0", "", "0"),
			state: Failed, summary: "The update servers could not be reached"},
		"apt, no network, but some known": {stdout: updatesOutput("apt", "E: Failed to fetch x  Temporary failure resolving 'y'\n", "100", aptList, "0", "", "0"),
			state: Done, summary: "At least 3 updates, 2 for security", value: updates(3, num(2), false, []string{"linux-image-amd64", "openssl", "zstd"})},
		"apt, locked": {stdout: updatesOutput("apt", "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 991 (apt-get)\n", "100", aptNone, "0", "", "0"),
			state: Failed, summary: "Something is being installed there right now"},
		"dnf": {stdout: updatesOutput("dnf", "", "0", dnfList, "0", "fleet:advisories=1\n"+dnfNoise+dnfSecurity, "0"), state: Done,
			summary: "3 updates, 1 for security", value: updates(3, num(1), false, []string{"NetworkManager", "kernel", "openssl-libs"})},
		"dnf without advisories": {stdout: updatesOutput("dnf", "", "0", dnfList, "0", "", "0"), state: Done,
			summary: "3 updates", value: updates(3, nil, false, []string{"NetworkManager", "kernel", "openssl-libs"})},
		"yum": {stdout: updatesOutput("yum", "", "0", yumList, "0", "", "0"), state: Done,
			summary: "3 updates", value: updates(3, nil, false, []string{"NetworkManager-config-server", "java-1.8.0-openjdk-headless", "python-perf-with-a-very-long-name-indeed"})},
		"dnf fails": {stdout: updatesOutput("dnf", "Error: Failed to download metadata for repo 'baseos': Cannot download repomd.xml\n", "1", "Error: Failed to download metadata for repo 'baseos'\n", "1", "", "0"),
			state: Failed, summary: "The update servers could not be reached"},
		"zypper": {stdout: updatesOutput("zypper", "", "0", zypperList, "0", zypperPatches, "0"), state: Done,
			summary: "2 updates, 1 for security", value: updates(2, num(1), false, []string{"libopenssl1_1", "vim"})},
		"zypper, nothing": {stdout: updatesOutput("zypper", "", "0", "Loading repository data...\nReading installed packages...\nNo updates found.\n", "0", "No updates found.\n", "0"), state: Done,
			summary: "Up to date", value: updates(0, num(0), false, []string{})},
		"zypper without root": {stdout: updatesOutput("zypper", "", "77", "No updates found.\n", "0", "", "0"), state: Refused, summary: NeedsRoot},
		"pacman": {stdout: updatesOutput("pacman", "", "0", pacmanList, "0", "", "0"), state: Done,
			summary: "2 updates", value: updates(2, nil, false, []string{"linux", "openssl"})},
		"apk": {stdout: updatesOutput("apk", "", "0", apkList, "0", "", "0"), state: Done,
			summary: "2 updates", value: updates(2, nil, false, []string{"musl", "ssl_client"})},
		"apk without root": {stdout: updatesOutput("apk", "", "77", apkList, "0", "", "0"), state: Done,
			summary: "At least 2 updates", value: updates(2, nil, false, []string{"musl", "ssl_client"})},
		"macOS": {goos: "darwin", stdout: updatesOutput("softwareupdate", "", "0", macList, "0", "", "0"), state: Done,
			summary: "2 updates", value: updates(2, nil, false, []string{"macOS Tahoe 26.2", "Safari"})},
		"old macOS": {goos: "darwin", stdout: updatesOutput("softwareupdate", "", "0", macOldList, "0", "", "0"), state: Done,
			summary: "1 update", value: updates(1, nil, false, []string{"Security Update 2020-005"})},
		"macOS, nothing": {goos: "darwin", stdout: updatesOutput("softwareupdate", "", "0", macNone, "0", "", "0"), state: Done,
			summary: "Up to date", value: updates(0, num(0), false, []string{})},
		"Windows": {goos: "windows", stdout: "fleet:root=1\r\nfleet:manager=windows\r\nfleet:update=s 2026-12 Cumulative Update for Windows Server 2025 (KB5072033)\r\nfleet:update=- Update for Microsoft Defender Antivirus\r\nfleet:listed=0\r\nfleet:restart=0\r\n", state: Done,
			summary: "2 updates, 1 for security", value: updates(2, num(1), false, []string{"2026-12 Cumulative Update for Windows Server 2025 (KB5072033)", "Update for Microsoft Defender Antivirus"})},
		"Windows fails": {goos: "windows", stdout: "fleet:root=0\r\nException from HRESULT: 0x8024402C\r\nfleet:listed=1\r\n", exit: 1, state: Failed, summary: "The updates could not be listed"},
		"no manager":    {stdout: "fleet:root=1\nfleet:manager=\n", exit: 1, state: Failed, summary: "No package manager that fleet knows"},
		"too slow":      {stdout: "fleet:root=1\nfleet:manager=apt\nfleet:refresh\n", timedOut: true, state: Failed, summary: TookTooLong},
		"yum, no root":  {stdout: "fleet:root=0\nfleet:manager=yum\nfleet:refresh\nError making cache directory: [Errno 13] Permission denied\nfleet:refreshed=1\nfleet:list\nfleet:listed=1\n", exit: 1, state: Refused, summary: NeedsRoot},
		"no output":     {exit: 127, stderr: "sh: not found", state: Failed, summary: "The updates could not be listed"},
	} {
		got := Read(CheckUpdates, c.goos, nil, Output{Stdout: c.stdout, Stderr: c.stderr, ExitCode: c.exit, TimedOut: c.timedOut})
		if u, ok := got.Value.(Updates); ok {
			if len(u.Packages) != len(u.Names) || len(u.Names) > 0 && u.Packages[0].Name != u.Names[0] {
				t.Errorf("%s: the packages are %v, and the names %v", name, u.Packages, u.Names)
			}
			u.Packages = nil // see TestTheVersionsOfUpdates
			got.Value = u
		}
		if got.State != c.state || got.Summary != c.summary || !reflect.DeepEqual(got.Value, c.value) {
			t.Errorf("%s: %s, %q, %+v; want %s, %q, %+v", name, got.State, got.Summary, got.Value, c.state, c.summary, c.value)
		}
		if strings.Contains(got.Details, "fleet:") {
			t.Errorf("%s: the details show the markers: %s", name, got.Details)
		}
	}
}

func installOutput(list, install, installed, after string) string {
	return updatesOutput("apt", aptUpdated, "0", list, "0", "", "0") + "fleet:install\n" + install + "fleet:installed=" + installed + "\nfleet:after\n" + after + "fleet:listed=0\nfleet:end\nfleet:restart=0\n"
}

func TestReadInstallUpdates(t *testing.T) {
	t.Parallel()
	half := without(aptList, "openssl")
	for name, c := range map[string]struct {
		goos, stdout   string
		exit           int
		state, summary string
		count          int
		security       *int
	}{
		"all":            {stdout: installOutput(aptList, "Setting up openssl ...\n", "0", aptNone), state: Done, summary: "3 updates installed", count: 3, security: num(2)},
		"nothing to do":  {stdout: installOutput(aptNone, "", "0", aptNone), state: Done, summary: "Already up to date", security: num(0)},
		"some are left":  {stdout: installOutput(aptList, "", "0", without(aptList, "zstd")), state: Done, summary: "1 update installed, 2 left", count: 1},
		"broke off":      {stdout: installOutput(aptList, "dpkg: error processing package\n", "100", half), exit: 100, state: Failed, summary: "Stopped by an error after 1 of 3 updates", count: 1},
		"disk full":      {stdout: installOutput(aptList, "E: You don't have enough free space in /var/cache/apt/archives/.\n", "100", aptList), exit: 100, state: Failed, summary: "The disk is full", security: num(0)},
		"none installed": {stdout: installOutput(aptList, "", "0", aptList), state: Failed, summary: "None of the 3 updates could be installed", security: num(0)},
		"cut off":        {stdout: strings.TrimSuffix(installOutput(aptList, "", "0", ""), "fleet:listed=0\nfleet:end\nfleet:restart=0\n"), exit: 1, state: Failed, summary: "The updates could not be installed", security: num(0)},
		"Windows": {goos: "windows", stdout: "fleet:running=0\r\nfleet:age=90\r\nfleet:manager=windows\r\nfleet:update=s A\r\nfleet:update=- B\r\nfleet:listed=0\r\nfleet:install\r\nfleet:done=A\r\nfleet:restart=1\r\nfleet:installed=0\r\n",
			state: Done, summary: "1 update installed, 1 left, restart needed", count: 1},
		"Windows fails": {goos: "windows", stdout: "fleet:running=0\r\nfleet:manager=windows\r\nfleet:update=s A\r\nfleet:listed=0\r\nfleet:install\r\nException from HRESULT\r\nfleet:installed=1\r\n",
			state: Failed, summary: "The updates could not be installed", security: num(0)},
	} {
		got := Read(InstallUpdates, c.goos, nil, Output{Stdout: c.stdout, ExitCode: c.exit})
		value, ok := got.Value.(Updates)
		if got.State != c.state || got.Summary != c.summary || !ok || value.Count != c.count || !reflect.DeepEqual(value.Security, c.security) {
			t.Errorf("%s: %s, %q, %+v; want %s, %q, %d", name, got.State, got.Summary, got.Value, c.state, c.summary, c.count)
		}
	}
	got := Read(InstallUpdates, "linux", nil, Output{Stdout: "fleet:root=0\nfleet:error=root\n", ExitCode: 77})
	if got.State != Refused || got.Summary != NeedsRoot || got.Value != nil {
		t.Errorf("without root: %+v", got)
	}
	got = Read(InstallUpdates, "linux", nil, Output{Stdout: strings.Replace(installOutput(aptNone, "", "0", aptNone), "refreshed=0", "refreshed=100", 1)})
	if got.State != Failed || got.Summary != noSources {
		t.Errorf("nothing found, but nobody answered: %+v", got)
	}
	for output, want := range map[string]bool{
		"fleet:running=0\nfleet:age=30\n":    false,
		"fleet:running=0\nfleet:age=86400\n": true,
		"fleet:running=0\n":                  false,
	} {
		if got := OlderInstall(output, 20*time.Second); got != want {
			t.Errorf("OlderInstall(%q) = %v", output, got)
		}
	}
	if n, ok := Installing("linux", installOutput(aptList, "", "0", "")); !ok || n != 3 {
		t.Errorf("while it installs: %d, %v", n, ok)
	}
	if _, ok := Installing("linux", updatesOutput("apt", aptUpdated, "0", "", "0", "", "0")); ok {
		t.Error("it installs before it has begun to")
	}
}

func TestReadCompareAndSizes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		what, stdout, state, want string
	}{
		{"system", "fleet:root=0\nfleet:debian=13.2\nPRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nNAME=\"Debian GNU/Linux\"\nVERSION_ID=\"13\"\nID=debian\n", Done, "Debian 13.2"},
		{"system", "fleet:mac=26.2\n", Done, "macOS 26.2"},
		{"system", "fleet:windows=Microsoft Windows Server 2025 Standard\r\n", Done, "Windows Server 2025"},
		{"system", "fleet:debian=\n", Failed, "It could not be found out"},
		{"kernel", "fleet:text=6.12.122+deb13-amd64\n", Done, "6.12.122+deb13-amd64"},
		{"package", "fleet:text=\n", Done, "Not installed"},
		{"timezone", "fleet:text=\n", Failed, "It could not be found out"},
	} {
		got := Read(Compare, "linux", map[string]string{"what": c.what}, Output{Stdout: c.stdout})
		if got.State != c.state || got.Summary != c.want || (c.state == Done) != reflect.DeepEqual(got.Value, Text{Text: c.want}) {
			t.Errorf("%s: %+v, want %q", c.what, got, c.want)
		}
	}
	du := "fleet:path=/var\nf2048\t/var/swap file\n4\t/var/empty\n1000\t/var//log\n4000\t/var/lib\n7052\t/var/\nfleet:end\n"
	got := Read(DiskSpace, "linux", nil, Output{Stdout: du})
	want := Sizes{Path: "/var", Total: 7052 << 10, Items: []Size{{"/var/lib", 4000 << 10, true}, {"/var/swap file", 2048 << 10, false}, {"/var/log", 1000 << 10, true}, {"/var/empty", 4 << 10, true}}}
	if got.State != Done || got.Summary != "7.2 MB in /var" || !reflect.DeepEqual(got.Value, want) {
		t.Errorf("sizes: %+v", got)
	}
	got = Read(DiskSpace, "linux", nil, Output{Stdout: strings.Split(du, "7052")[0], TimedOut: true})
	if got.State != Done || got.Summary != "More than 7.2 MB in /var, it took too long to count all" {
		t.Errorf("cut off by the time limit: %+v", got)
	}
	got = Read(DiskSpace, "linux", nil, Output{Stdout: "fleet:path=/nope\nfleet:error=folder\n", ExitCode: 1})
	if got.State != Failed || got.Summary != "There is no such folder" {
		t.Errorf("no folder: %+v", got)
	}
	got = Read(DiskSpace, "windows", nil, Output{Stdout: "fleet:path=C:\\\r\nfleet:size=d 1000 C:\\Users\r\nfleet:size=f 5000 C:\\page file.sys\r\nfleet:total=6000\r\nfleet:end\r\n"})
	if w := (Sizes{Path: `C:\`, Total: 6000, Items: []Size{{`C:\page file.sys`, 5000, false}, {`C:\Users`, 1000, true}}}); !reflect.DeepEqual(got.Value, w) {
		t.Errorf("Windows: %+v", got)
	}
}

func TestDetailsAreBounded(t *testing.T) {
	t.Parallel()
	got := Details("first\n" + strings.Repeat("ä", maxDetails) + "\nlast")
	if len(got) > maxDetails+8 || !strings.HasPrefix(got, "first") || !strings.HasSuffix(got, "last") || strings.Contains(got, "�") {
		t.Errorf("%d bytes: %.20q", len(got), got)
	}
}

func TestReasons(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"error: failed to init transaction (unable to lock database)": "Something is being installed there right now",
		"ERROR: You need to be root to run this script":               NeedsRoot,
		"Failed to restart nginx.service: Access denied":              NeedsRoot,
		"write /var/cache: No space left on device":                   "The disk is full",
		"The following packages have unmet dependencies:":             "The updates do not fit together; someone has to look at it",
		"something else": "otherwise",
	} {
		if got := Reason(text, "otherwise"); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

func TestSameBoot(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"8a3f", "8a3f", true}, {"8a3f", "9b40", false},
		{"1798200000", "1798200003", true}, {"1798200000", "1798200300", false},
	} {
		if got := SameBoot(c.a, c.b); got != c.want {
			t.Errorf("%s, %s: %v", c.a, c.b, got)
		}
	}
}

func TestCatalog(t *testing.T) {
	t.Parallel()
	var ids []string
	for _, task := range Catalog() {
		ids = append(ids, task.ID)
		if task.Title == "" || task.About == "" || len(task.Systems) == 0 || task.Params == nil {
			t.Errorf("%s is incomplete: %+v", task.ID, task)
		}
	}
	if want := []string{CheckUpdates, InstallUpdates, Restart, Service, Compare, DiskSpace, OpenPort, ClosePort}; !slices.Equal(ids, want) {
		t.Errorf("order: %v", ids)
	}
}

func TestCheckParams(t *testing.T) {
	t.Parallel()
	type m = map[string]string
	for _, c := range []struct {
		task     string
		in, want m
		mustFail bool
	}{
		{task: CheckUpdates, in: nil, want: m{}},
		{task: CheckUpdates, in: m{"unit": "x"}, mustFail: true},
		{task: Service, in: m{"unit": "nginx.service", "action": "restart"}, want: m{"unit": "nginx.service", "action": "restart"}},
		{task: Service, in: m{"unit": "nginx.service"}, mustFail: true},
		{task: Service, in: m{"unit": "nginx.service", "action": "mask"}, mustFail: true},
		{task: Service, in: m{"unit": "a; rm -rf /", "action": "stop"}, mustFail: true},
		{task: Service, in: m{"unit": "--now", "action": "stop"}, mustFail: true},
		{task: Compare, in: m{"what": "kernel", "name": "left over"}, want: m{"what": "kernel"}},
		{task: Compare, in: m{"what": "package"}, mustFail: true},
		{task: Compare, in: m{"what": "package", "name": "libstdc++6"}, want: m{"what": "package", "name": "libstdc++6"}},
		{task: Compare, in: m{"what": "package", "name": "*"}, mustFail: true},
		{task: Compare, in: m{"what": "package", "name": "$(id)"}, mustFail: true},
		{task: Compare, in: m{"what": "package", "name": "../etc"}, mustFail: true},
		{task: DiskSpace, in: m{"path": ""}, want: m{}},
		{task: DiskSpace, in: m{"path": "/var//log/../lib/"}, want: m{"path": "/var/lib"}},
		{task: DiskSpace, in: m{"path": "C:/Users/"}, want: m{"path": `C:\Users`}},
		{task: DiskSpace, in: m{"path": `c:\`}, want: m{"path": `c:\`}},
		{task: DiskSpace, in: m{"path": "var"}, mustFail: true},
		{task: DiskSpace, in: m{"path": "/a\nb"}, mustFail: true},
		{task: DiskSpace, in: m{"path": `C:\a"b`}, mustFail: true},
		{task: OpenPort, in: m{"port": "443"}, want: m{"port": "443/tcp"}},
		{task: OpenPort, in: m{"port": " 53/UDP "}, want: m{"port": "53/udp"}},
		{task: OpenPort, in: m{"port": "0"}, mustFail: true},
		{task: OpenPort, in: m{"port": "65536"}, mustFail: true},
		{task: ClosePort, in: m{"port": "22/icmp"}, mustFail: true},
		{task: ClosePort, in: m{"port": "22;id"}, mustFail: true},
	} {
		task, _ := Find(c.task)
		got, err := task.CheckParams(c.in)
		if (err != nil) != c.mustFail || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s %v: %v, %v; want %v", c.task, c.in, got, err, c.want)
		}
	}
}

// without is apt's list after name has been updated.
func without(list, name string) string {
	return strings.NewReplacer("Inst "+name+" ", "Skip "+name+" ", "Conf "+name+" ", "Skip "+name+" ").Replace(list)
}

func TestTheVersionsOfUpdates(t *testing.T) {
	t.Parallel()
	for manager, c := range map[string]struct {
		goos, list string
		want       []Package
	}{
		"apt": {list: aptList, want: []Package{{"linux-image-amd64", "6.12.122-1"}, {"openssl", "3.5.10-1~deb13u1"}, {"zstd", "1.5.7+dfsg-1+deb13u1"}}},
		"dnf": {list: dnfList, want: []Package{{"NetworkManager", "1:1.52.0-7.el9_6"}, {"kernel", "5.14.0-570.12.1.el9_6"}, {"openssl-libs", "1:3.2.2-6.el9_5.1"}}},
		"yum": {list: yumList, want: []Package{{"NetworkManager-config-server", "1:1.18.8-2.el7_9"}, {"java-1.8.0-openjdk-headless", "1:1.8.0.402.b06-1.el7_9"},
			{"python-perf-with-a-very-long-name-indeed", "3.10.0-1160.108.1.el7"}}},
		"zypper":         {list: zypperList, want: []Package{{"libopenssl1_1", "1.1.1l-150500.17.28.2"}, {"vim", "9.1.0111-150500.20.9.1"}}},
		"pacman":         {list: pacmanList, want: []Package{{"linux", "6.17.2.arch1-1"}, {"openssl", "3.6.1-1"}}},
		"apk":            {list: apkList, want: []Package{{"musl", "1.2.5-r1"}, {"ssl_client", "1.36.1-r29"}}},
		"softwareupdate": {goos: "darwin", list: macList, want: []Package{{"macOS Tahoe 26.2", "26.2"}, {"Safari", "26.2"}}},
	} {
		got := Read(CheckUpdates, c.goos, nil, Output{Stdout: updatesOutput(manager, "", "0", c.list, "0", "", "0")}).Value.(Updates)
		if !reflect.DeepEqual(got.Packages, c.want) {
			t.Errorf("%s: %v, want %v", manager, got.Packages, c.want)
		}
	}
	// One without a version leaves it out.
	old := Read(CheckUpdates, "darwin", nil, Output{Stdout: updatesOutput("softwareupdate", "", "0", macOldList, "0", "", "0")}).Value.(Updates)
	if data, _ := json.Marshal(old.Packages); string(data) != `[{"name":"Security Update 2020-005"}]` {
		t.Errorf("%s", data)
	}
	// What was installed has none.
	if got := Read(InstallUpdates, "linux", nil, Output{Stdout: installOutput(aptList, "", "0", aptNone)}).Value.(Updates); got.Packages != nil {
		t.Errorf("%v", got.Packages)
	}
}

func TestHowFarAnInstallationIs(t *testing.T) {
	t.Parallel()
	begin := "fleet:list\n" + aptList + "fleet:listed=0\nfleet:install\n"
	apt := begin + "Reading package lists...\n3 upgraded, 1 newly installed, 0 to remove and 1 not upgraded.\nGet:1 http://x zstd\n"
	for name, c := range map[string]struct {
		output string
		want   float64
		ok     bool
	}{
		"only looked so far": {output: "fleet:list\n" + aptList},
		"apt, downloading":   {output: apt, ok: true},
		"apt, unpacked two":  {output: apt + "Unpacking zstd (1.5.7) over (1.5.6) ...\nUnpacking openssl (3) over (2) ...\n", want: 0.25, ok: true},
		"apt, sets up":       {output: apt + strings.Repeat("Unpacking x (1) ...\n", 4) + "Setting up x (1) ...\nSetting up y (1) ...\n", want: 0.75, ok: true},
		"apt, tried twice":   {output: apt + strings.Repeat("Setting up x (1) ...\n", 30), want: 1, ok: true},
		"dnf4":               {output: "fleet:list\nfleet:install\nRunning transaction\n  Upgrading        : openssl-1:3.0.7-1.el9.x86_64          3/20 \n  Cleanup          : openssl-1:3.0.7-0.el9.x86_64          5/20 \n", want: 0.25, ok: true},
		"dnf4, verifies":     {output: "fleet:list\nfleet:install\n  Upgrading        : openssl-1.x86_64   20/20 \n  Verifying        : openssl-1.x86_64     1/20 \n", want: 1, ok: true},
		"dnf5, downloads":    {output: "fleet:list\nfleet:install\n[1/4] openssl-libs 100% | 2.3 MiB/s\n"},
		"dnf5":               {output: "fleet:list\nfleet:install\n[4/4] Total 100%\nRunning transaction\n[ 2/ 8] Prepare transaction 100%\n[ 4/ 8] Upgrading openssl 100%\n", want: 0.5, ok: true},
		"zypper":             {output: "fleet:list\nfleet:install\nRetrieving: vim (1/2)\n(1/2) Installing: vim-9.1.x86_64 [......done]\n", want: 0.5, ok: true},
		"pacman":             {output: "fleet:list\nfleet:install\n(4/4) checking keys in keyring\n(1/4) upgrading linux\n", want: 0.25, ok: true},
		"apk":                {output: "fleet:list\nfleet:install\n(3/4) Upgrading musl (1.2.5-r0 -> 1.2.5-r1)\n", want: 0.75, ok: true},
		"macOS":              {output: "fleet:list\nfleet:install\nDownloading Safari\n"},
		"a count of nothing": {output: "fleet:list\nfleet:install\n(0/0) Upgrading\n"},
		"the start was cut":  {output: "ing up a (1) ...\n(3/4) Upgrading musl (1 -> 2)\n", want: 0.75, ok: true},
		"it was only listed": {output: "fleet:install\nnothing to do\n"},
	} {
		if got, ok := InstallProgress(c.output); got != c.want || ok != c.ok {
			t.Errorf("%s: %v, %v; want %v, %v", name, got, ok, c.want, c.ok)
		}
	}
}

func TestFailedServices(t *testing.T) {
	t.Parallel()
	units, ok := ReadFailedServices("fleet:root=1\nfleet:failed=nginx.service\nfleet:failed=a b;c\nfleet:services=1\n")
	if !ok || !reflect.DeepEqual(units, []string{"nginx.service"}) {
		t.Errorf("%v, %v", units, ok)
	}
	if units, ok := ReadFailedServices("fleet:root=1\n"); ok || units != nil {
		t.Errorf("without systemd: %v, %v", units, ok)
	}
	if got := NewlyFailed([]string{"old.service"}, []string{"old.service", "new.service"}); !reflect.DeepEqual(got, []string{"new.service"}) {
		t.Errorf("%v", got)
	}
}

// A server decides what it answers. However many packages it names, reading that
// does not take the daemon's time.
func TestAHugeReportIsReadInTime(t *testing.T) {
	const n = 200_000
	lines := func(format string) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, format+"\n", i)
		}
		return b.String()
	}
	table := func(format string) string { return "S | Name | Available Version\n" + lines(format) }
	testutil.Within(t, 60*time.Second, func() {
		for manager, list := range map[string]string{"apt": lines("Inst p%d [1] (2 x)") + lines("Conf q%d (2 x)"), "dnf": lines("p%d.noarch 2 updates"), "zypper": table("v | p%d | 2")} {
			got := Read(CheckUpdates, "linux", nil, Output{Stdout: updatesOutput(manager, "", "0", list, "0", "", "0")})
			if value, ok := got.Value.(Updates); !ok || value.Count < n {
				t.Errorf("%s: %s %.200q", manager, got.State, got.Summary)
			}
		}
		units := strings.Split(lines("u%d.service"), "\n")
		if left := NewlyFailed(units, units); len(left) != 0 {
			t.Errorf("%d units", len(left))
		}
	})
}
