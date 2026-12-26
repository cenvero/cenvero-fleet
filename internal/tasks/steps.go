// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tasks

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The commands of the steps of Fleet's own playbooks (internal/playbook). They
// are made as those of the tasks are. What they are given has been checked:
// ValidPackage, ValidUnit, ValidPath.

var packagePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_-]{0,127}(:[a-z0-9]{1,16})?$`)

// ValidPackage accepts the names packages have on Linux.
func ValidPackage(name string) bool { return packagePattern.MatchString(name) }

// ValidPath accepts the whole path of a file, written without detours.
func ValidPath(p string) bool {
	tidy := p
	if p == "" || checkPath(&tidy) != nil {
		return false
	}
	return tidy == p || windowsPath(p) && tidy == strings.ReplaceAll(p, "/", `\`)
}

// A package whose triggers wait for another one is installed as well.
const shVersion = `version() {
  case $m in
  apt) dpkg-query -W -f '${db:Status-Status} ${Version}\n' "$1" 2>/dev/null | sed -n -e 's/^installed //p' -e 's/^triggers-[a-z]* //p' | head -n 1 ;;
  zypper|dnf|yum) v=$(rpm -q --qf '%{VERSION}-%{RELEASE}\n' "$1" 2>/dev/null) || v=; printf '%s\n' "$v" | tail -n 1 ;;
  pacman) v=$(pacman -Q "$1" 2>/dev/null); printf '%s\n' "${v#"$1 "}" ;;
  apk) v=$(apk list --installed "$1" 2>/dev/null | head -n 1); v=${v%% *}; printf '%s\n' "${v#"$1-"}" ;;
  esac
}
`

const shListPackages = `for p in $names; do
  v=$(version "$p")
  say "package=$p $v"
done
`

// shSettle gives the package manager a moment to write down what it has just
// installed, and shows what it knows of a package that is still not there.
const shSettle = `[ $c != 0 ] || for p in $names; do
  for t in 1 2 3; do
    if [ -n "$(version "$p")" ]; then continue 2; fi
    sleep 1
  done
  if [ $m = apt ]; then dpkg-query -s "$p" 2>&1 | head -n 3; dpkg-query -W -f '${db:Status-Status} ${Version} ${Status}\n' "$p" 2>&1 | head -n 3; fi
done
`

// aptKeeps lets dpkg ask nothing and keep the administrator's configuration
// files, as in linuxInstall.
const aptKeeps = `apt() {
    DEBIAN_FRONTEND=noninteractive APT_LISTCHANGES_FRONTEND=none UCF_FORCE_CONFFOLD=1 \
      apt-get -q -y -o DPkg::Lock::Timeout=600 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold "$@"
}
`

var packageChanges = map[string]string{
	"installed": `case $m in
apt) apt update; apt install $names ;;
zypper) zypper --non-interactive install $names ;;
dnf|yum) $m -y install $names ;;
pacman) pacman -S --needed --noconfirm --noprogressbar $names || pacman -Sy --needed --noconfirm --noprogressbar $names ;;
apk) apk --no-progress update; apk --no-progress add $names ;;
esac 2>&1
`,
	"latest": `case $m in
apt) apt update; apt install $names ;;
zypper) zypper --non-interactive refresh; zypper --non-interactive install $names ;;
dnf|yum) $m -y install $names && $m -y upgrade $names ;;
pacman) pacman -Sy --needed --noconfirm --noprogressbar $names ;;
apk) apk --no-progress update; apk --no-progress add --upgrade $names ;;
esac 2>&1
`,
	"removed": `case $m in
apt) apt remove $names ;;
zypper) zypper --non-interactive remove $names ;;
dnf|yum) $m -y remove $names ;;
pacman) pacman -R --noconfirm --noprogressbar $names ;;
apk) apk --no-progress del $names ;;
esac 2>&1
`,
}

func shNames(names []string) string { return "names='" + strings.Join(names, " ") + "'\n" }

// PackageVersions is the command that lists the versions of packages;
// ReadPackages reads it.
func PackageVersions(names []string) string {
	return shNames(names) + shPrelude + linuxManager + shVersion + shListPackages
}

// ChangePackages is the command that brings packages into a state: "installed",
// "latest" or "removed". It lists them afterwards.
func ChangePackages(state string, names []string) string {
	settle := shSettle
	if state == "removed" {
		settle = ""
	}
	return shNames(names) + shPrelude + shNeedsRoot + linuxManager + shVersion + aptKeeps + packageChanges[state] + "c=$?\n" + settle + shListPackages + "exit $c\n"
}

// ReadPackages returns the versions a command listed, "" for what is not
// installed. ok is false when it did not get that far; problem says why it
// failed, if it did.
func ReadPackages(out Output) (versions map[string]string, ok bool, problem string) {
	r := parseReport(out.Stdout)
	versions = map[string]string{}
	for _, line := range r.packages {
		name, version, _ := strings.Cut(line, " ")
		versions[name] = strings.TrimSpace(version)
	}
	switch {
	case r.fields["error"] == "root":
		problem = NeedsRoot
	case r.has("manager") && r.fields["manager"] == "":
		problem = noManager
	case out.TimedOut:
		problem = TookTooLong
	case out.ExitCode != 0:
		problem = Reason(out.Stdout+out.Stderr, "The package manager reported an error")
		if notAPackage.MatchString(out.Stdout + out.Stderr) {
			problem = "There is no package of this name"
		}
	}
	return versions, len(r.packages) > 0, problem
}

var notAPackage = regexp.MustCompile(`Unable to locate package|has no installation candidate|No match for argument|No provider of|target not found|\(no such package\)|No package .* available|not found in package names`)

// ---- services ----

const shService = `if ! has systemctl || [ ! -d /run/systemd/system ]; then say error=services; exit 1; fi
state() { systemctl show -p LoadState -p ActiveState -p SubState -p Type -p UnitFileState -p CanReload -- "$u" | sed 's/^/fleet:/'; }
`

const psService = `function state{$s=Get-Service -Name $u -ErrorAction SilentlyContinue; if(-not $s){say 'LoadState=not-found'; return}; say 'LoadState=loaded'; ` +
	`say ('ActiveState='+@('inactive','active')[[int]($s.Status -eq 'Running')]); ` +
	`$w=Get-CimInstance Win32_Service | Where-Object {$_.Name -eq $s.Name}; say ('UnitFileState='+@('disabled','enabled')[[int]($w.StartMode -eq 'Auto')])}; `

// ServiceState is the command that says how a service is doing; ReadService
// reads it.
func ServiceState(goos, unit string) string {
	if goos == "windows" {
		return psBegin + `$u=` + psQuote(unit) + `; ` + psPrelude + psService + `state"`
	}
	return "u=" + shQuote(unit) + "\n" + shPrelude + shService + "state\n"
}

var psServiceActions = map[string]string{
	"start": `Start-Service -Name $u`, "stop": `Stop-Service -Name $u -Force`, "restart": `Restart-Service -Name $u -Force`,
	"enable": `Set-Service -Name $u -StartupType Automatic`, "disable": `Set-Service -Name $u -StartupType Manual`,
}

// ChangeService is the command that does things to a service, in this order:
// start, stop, restart, reload, enable, disable. It says how the service is
// doing afterwards, once it has had a moment to fail.
func ChangeService(goos, unit string, actions ...string) string {
	if goos == "windows" {
		var b strings.Builder
		b.WriteString(psBegin + `$u=` + psQuote(unit) + `; ` + psPrelude + psNeedsRoot + psService + `try{`)
		for _, action := range actions {
			b.WriteString(psServiceActions[action] + `; `)
		}
		b.WriteString(`Start-Sleep 1}catch{[Console]::Out.WriteLine($_.Exception.Message); state; exit 1}; state"`)
		return b.String()
	}
	var b strings.Builder
	b.WriteString("u=" + shQuote(unit) + "\n" + shPrelude + shNeedsRoot + shService + "c=0\n")
	for _, action := range actions {
		b.WriteString("systemctl --no-ask-password " + action + ` -- "$u" 2>&1 || c=$?` + "\n")
	}
	b.WriteString("sleep 1\nstate\nexit $c\n")
	return b.String()
}

// ServiceStatus is how a service is doing.
type ServiceStatus struct {
	Exists bool
	// Running is also true for one that did its work and ended, as those that
	// only set something up do.
	Running bool
	Failed  bool
	// AtBoot says that it starts with the server. BootFixed: that cannot be
	// changed, because something else starts it.
	AtBoot, BootFixed bool
	CanReload         bool
}

// ReadService reads what ServiceState and ChangeService print. problem says why
// that failed, if it did.
func ReadService(out Output) (s ServiceStatus, problem string) {
	r := parseReport(out.Stdout)
	active, sub, unitFile := r.fields["ActiveState"], r.fields["SubState"], r.fields["UnitFileState"]
	s = ServiceStatus{
		Exists:  r.fields["LoadState"] == "loaded",
		Running: active == "active" || active == "reloading" || active == "activating" && sub != "auto-restart" && r.fields["Type"] == "oneshot",
		Failed:  active == "failed" || sub == "auto-restart",
		AtBoot:  strings.HasPrefix(unitFile, "enabled") || unitFile == "alias", BootFixed: unitFile == "static" || unitFile == "generated" || unitFile == "transient" || unitFile == "indirect",
		CanReload: r.fields["CanReload"] == "yes",
	}
	switch {
	case r.fields["error"] == "root":
		problem = NeedsRoot
	case r.fields["error"] == "services":
		problem = "This server does not run systemd, which Fleet needs for services"
	case r.fields["LoadState"] == "masked":
		problem = "This service is blocked on the server (masked)"
	case out.TimedOut:
		problem = TookTooLong
	case out.ExitCode != 0:
		problem = Reason(out.Stdout+out.Stderr, "The server reported an error")
	case !r.has("LoadState"):
		problem = "The server did not say how the service is doing"
	}
	return s, problem
}

// ---- restart, waiting, owner ----

// NeedsRestart is the command that finds out whether a server needs to be
// restarted; ReadNeedsRestart reads it.
func NeedsRestart(goos string) string {
	switch goos {
	case "windows":
		return psBegin + psPrelude + psRestartNeeded + `"`
	case "darwin":
		return shPrelude + macUpdates + "restart\n"
	}
	return shPrelude + linuxUpdates + "restart\n"
}

// ReadNeedsRestart reads its output. ok is false when it does not say.
func ReadNeedsRestart(out Output) (needed, ok bool) {
	r := parseReport(out.Stdout)
	return r.fields["restart"] == "1", r.has("restart")
}

// PortInUse is a command that succeeds when a program of the server listens on
// a TCP port.
func PortInUse(goos string, port int) string {
	switch goos {
	case "windows":
		return psBegin + psPrelude + fmt.Sprintf(`if(Get-NetTCPConnection -State Listen -LocalPort %d -ErrorAction SilentlyContinue){exit 0}; exit 1"`, port)
	case "darwin":
		return fmt.Sprintf(`netstat -an -p tcp | awk '$NF == "LISTEN" && $4 ~ /[.]%d$/ { f = 1 } END { exit !f }'`, port)
	}
	// Small systems have no awk.
	return fmt.Sprintf(`cat /proc/net/tcp /proc/net/tcp6 2>/dev/null | grep -Eq '^ *[0-9]+: [0-9A-F]+:%04X [0-9A-F]+:[0-9A-F]+ 0A '`, port)
}

// AskURL is the command that asks for a web address from the server;
// ReadStatus reads the status it got.
func AskURL(goos, address string) string {
	if goos == "windows" {
		return psBegin + `$u=` + psQuote(address) + `; ` + psPrelude + `[Net.ServicePointManager]::SecurityProtocol='Tls12'; $a=$null; ` +
			`try{$r=[Net.WebRequest]::Create($u); $r.Timeout=10000; $r.AllowAutoRedirect=$false; $a=$r.GetResponse()}` +
			`catch{$e=$_.Exception; while($e -and -not $e.Response){[Console]::Out.WriteLine($e.Message); $e=$e.InnerException}; if($e){$a=$e.Response}}; ` +
			`if($a){say ('status='+[int]$a.StatusCode)}"`
	}
	return "u=" + shQuote(address) + "\n" + shPrelude + `if has curl; then
  c=$(curl -sS -o /dev/null -m 10 -w '%{http_code}' -- "$u"); if [ "$c" != 000 ]; then say "status=$c"; fi
elif has wget; then
  t=; if wget --help 2>&1 | grep -q -e --tries; then t='-t 1'; fi
  c=$(wget -S -T 10 $t -O /dev/null "$u" 2>&1 | sed -n 's/^ *HTTP\/[0-9.]* \([0-9][0-9]*\).*/\1/p' | head -n 1); if [ -n "$c" ]; then say "status=$c"; fi
else say error=http
fi
`
}

// ReadStatus returns the HTTP status, or 0 when nothing answered, and what
// makes asking impossible.
func ReadStatus(out Output) (status int, problem string) {
	r := parseReport(out.Stdout)
	if r.fields["error"] == "http" {
		return 0, "There is neither curl nor wget on the server to ask with"
	}
	status, _ = strconv.Atoi(r.fields["status"])
	return status, ""
}

// SetOwner is the command that gives a file to a user, a group or both.
func SetOwner(owner, group, path string) string {
	who := owner
	if group != "" {
		who += ":" + group
	}
	return "chown -- " + shQuote(who) + " " + shQuote(path)
}

// OwnerNumbers is the command that prints the numbers of a file's owner and
// group.
func OwnerNumbers(path string) string {
	p := shQuote(path)
	return "stat -L -c '%u %g' -- " + p + " 2>/dev/null || stat -L -f '%u %g' " + p
}
