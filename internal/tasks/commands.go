// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tasks

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf16"
)

// The commands. Each is one text without anything a server would have to be
// prepared with, so the command policy sees all of what runs. A script says what
// it found in lines that begin with "fleet:" (see report.go); everything else it
// prints is the output of the programs it runs, in English whatever the server's
// language is.

// notRoot is the exit status of a command that needs an administrator.
const notRoot = 77

// shPrelude begins every shell script.
const shPrelude = `PATH="$PATH:/usr/local/sbin:/usr/sbin:/sbin"; export PATH
LC_ALL=C; LANGUAGE=C; export LC_ALL LANGUAGE
has() { command -v "$1" >/dev/null 2>&1; }
say() { printf 'fleet:%s\n' "$1"; }
root=0; if [ "$(id -u)" = 0 ]; then root=1; fi
say "root=$root"
`

const shNeedsRoot = `if [ "$root" = 0 ]; then say error=root; exit 77; fi
`

// linuxManager finds the package manager.
const linuxManager = `m=
if has apt-get && has dpkg-query && dpkg-query -W apt >/dev/null 2>&1; then m=apt
elif has zypper; then m=zypper
elif has dnf; then m=dnf
elif has yum; then m=yum
elif has pacman; then m=pacman
elif has apk; then m=apk
fi
say "manager=$m"
if [ -z "$m" ]; then exit 1; fi
`

// linuxUpdates defines how it is asked. Without root, apt and pacman work on a
// copy of their lists; the others can't look for new updates then.
const linuxUpdates = linuxManager + `o=
copy() {
  d=$(mktemp -d /tmp/fleet-updates.XXXXXX) || return 1
  trap 'rm -rf "$d"' 0
  trap 'exit 1' 1 2 13 15
}
refresh() {
  case $m in
  apt)
    if [ "$root" = 0 ]; then
      copy && mkdir -p "$d/lists/partial" "$d/cache/archives/partial" || return 1
      o="-o Dir::State::Lists=$d/lists -o Dir::Cache=$d/cache -o Acquire::Languages=none"
    fi
    apt-get -q $o -o DPkg::Lock::Timeout=120 update ;;
  zypper) if [ "$root" = 0 ]; then return 77; fi; zypper --non-interactive refresh ;;
  dnf|yum)
    # Without root they keep their lists in the home folder.
    if [ "$root" = 0 ] && [ ! -w "${HOME:-/}" ]; then copy && HOME=$d && export HOME || return 1; fi
    if [ $m = dnf ]; then dnf -q makecache --refresh; else yum -q makecache fast || yum -q makecache; fi ;;
  pacman)
    # pacman may download as a user of its own; there is nothing private in it.
    copy && chmod 755 "$d" && ln -s /var/lib/pacman/local "$d/local" || return 1
    if [ "$root" = 1 ]; then pacman -Sy --noprogressbar --dbpath "$d" --logfile /dev/null
    elif has fakeroot; then fakeroot -- pacman -Sy --noprogressbar --dbpath "$d" --logfile /dev/null
    else return 77; fi ;;
  apk) if [ "$root" = 0 ]; then return 77; fi; apk --no-progress update ;;
  esac
}
list() {
  case $m in
  apt) apt-get -s -q $o --with-new-pkgs upgrade ;;
  zypper) zypper --non-interactive --no-refresh list-updates ;;
  dnf|yum) $m -q check-update; c=$?; if [ $c = 100 ]; then c=0; fi; return $c ;;
  pacman) pacman -Qu --dbpath "$d"; c=$?; if [ $c = 1 ]; then c=0; fi; return $c ;;
  apk) apk version -l '<' ;;
  esac
}
security() {
  case $m in
  dnf|yum)
    if [ -n "$($m -q -C updateinfo list 2>/dev/null | head -n 1)" ]; then
      say advisories=1
      $m -q -C check-update --security
    fi ;;
  zypper) zypper --non-interactive --no-refresh list-patches ;;
  esac
}
restart() {
  r=0
  case $m in
  apt)
    if [ -e /var/run/reboot-required ]; then r=1; fi
    if [ -e "/boot/vmlinuz-$(uname -r)" ]; then
      k=$(ls /boot/vmlinuz-* | sort -V | tail -n 1)
      if [ "$k" != "/boot/vmlinuz-$(uname -r)" ]; then r=1; fi
    fi ;;
  dnf|yum) if { needs-restarting -r || dnf -q needs-restarting -r; } 2>/dev/null | grep -q 'Reboot is required'; then r=1; fi ;;
  zypper) zypper needs-rebooting >/dev/null 2>&1; if [ $? = 102 ]; then r=1; fi ;;
  pacman|apk) if [ -n "$(ls /lib/modules 2>/dev/null)" ] && [ ! -d "/lib/modules/$(uname -r)" ]; then r=1; fi ;;
  esac
  say "restart=$r"
}
`

const macUpdates = `say manager=softwareupdate
refresh() { :; }
list() { softwareupdate -l; }
security() { :; }
restart() { say restart=0; }
`

const lookForUpdates = `say refresh
refresh 2>&1; say "refreshed=$?"
say list
list 2>&1; say "listed=$?"
say security
security 2>/dev/null
say end
`

// linuxInstall answers no question of a package manager with anything but its
// default, and never lets one replace a configuration file: dpkg and ucf keep
// the administrator's; rpm, pacman and apk do so by themselves.
const linuxInstall = `install() {
  case $m in
  apt)
    DEBIAN_FRONTEND=noninteractive; APT_LISTCHANGES_FRONTEND=none; UCF_FORCE_CONFFOLD=1
    export DEBIAN_FRONTEND APT_LISTCHANGES_FRONTEND UCF_FORCE_CONFFOLD
    # What was begun is finished first. When systemd itself is updated, it does not
    # answer for a moment, and a package that restarts its service then fails:
    # dpkg's own advice is to let it finish, so that is done once.
    finish() { dpkg --force-confdef --force-confold --configure -a; }
    upgrade() { apt-get -q -y -o DPkg::Lock::Timeout=600 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold --with-new-pkgs upgrade; }
    finish; upgrade; c=$?
    if [ $c != 0 ] && [ -n "$(dpkg --audit)" ]; then sleep 15; finish; upgrade; c=$?; fi
    return $c ;;
  zypper)
    u=update; if grep -qi tumbleweed /etc/os-release; then u=dist-upgrade; fi
    zypper --non-interactive $u; c=$?
    if [ $c = 103 ]; then zypper --non-interactive $u; c=$?; fi
    case $c in 100|101|102|103) c=0 ;; esac
    return $c ;;
  dnf) dnf -y upgrade ;;
  yum) yum -y update ;;
  pacman) pacman -Syu --noconfirm --noprogressbar ;;
  apk) apk --no-progress upgrade ;;
  esac
}
`

const macInstall = `install() { softwareupdate -i -a; }
`

const installTheUpdates = `say install
install 2>&1; c=$?; say "installed=$c"
say after
list 2>&1; say "listed=$?"
say end
restart
exit $c
`

// linuxRestart leaves a server alone on which something is being installed: a
// restart in the middle can leave it unable to start.
const linuxRestart = `for f in /proc/[0-9]*/comm; do
  read -r p 2>/dev/null <"$f" || continue
  case $p in apt|apt-get|dpkg|dnf|dnf5|yum|rpm|zypper|pacman|apk) say "busy=$p"; exit 1 ;; esac
done
`

const shRestart = `shutdown -r now || { has systemctl && systemctl reboot; } || reboot
`

const shSystem = `if has sw_vers; then say "mac=$(sw_vers -productVersion)"; exit 0; fi
say "debian=$(head -n 1 /etc/debian_version 2>/dev/null)"
cat /etc/os-release 2>/dev/null || cat /usr/lib/os-release
`

const shTimezone = `t=$(readlink -f /etc/localtime 2>/dev/null) || t=$(readlink /etc/localtime)
case $t in
*/zoneinfo/*) t=${t##*/zoneinfo/} ;;
*) t=$(head -n 1 /etc/timezone 2>/dev/null); if [ -z "$t" ]; then t=$(date +%Z); fi ;;
esac
say "text=$t"
`

// shPackage begins with p='NAME'.
const shPackage = `v=
if has dpkg-query && dpkg-query -W dpkg >/dev/null 2>&1; then
  v=$(dpkg-query -W -f '${db:Status-Status} ${Version}\n' "$p" 2>/dev/null | sed -n 's/^installed //p' | head -n 1)
elif has rpm; then v=$(rpm -q --qf '%{VERSION}-%{RELEASE}\n' "$p" 2>/dev/null) || v=
elif has pacman; then v=$(pacman -Q "$p" 2>/dev/null); v=${v#"$p "}
elif has apk; then v=$(apk list --installed "$p" 2>/dev/null | head -n 1); v=${v%% *}; v=${v#"$p-"}
elif [ -d /opt/homebrew/Cellar ] || [ -d /usr/local/Cellar ]; then
  v=$(ls -t "/opt/homebrew/Cellar/$p" "/usr/local/Cellar/$p" 2>/dev/null | grep '^[0-9]' | head -n 1)
else say error=manager; exit 1
fi
say "text=$(printf '%s\n' "$v" | tail -n 1)"
`

// shDiskSpace begins with p='PATH'. An empty one becomes the root of the
// fullest disk. du prints each folder once it is counted, so what a time limit
// cuts off still shows the ones before.
const shDiskSpace = `if [ -z "$p" ]; then
  p=$( (df -Pkl 2>/dev/null || df -Pk) | awk 'NR > 1 {
    m = $6; for (i = 7; i <= NF; i++) m = m " " $i
    if (m != "/" && ($1 ~ /^(tmpfs|devtmpfs|udev|none|shm|overlay|efivarfs|devfs|map)$/ || $1 ~ /^\/dev\/(loop|sr)/ ||
        m ~ /^\/(boot|snap|run|dev|sys|proc)(\/|$)/ || (m ~ /^\/System\/Volumes\// && m != "/System/Volumes/Data"))) next
    u = $5; sub(/%/, "", u)
    if (best == "" || u + 0 > full) { best = m; full = u + 0 }
  } END { print best }')
fi
if [ -z "$p" ]; then p=/; fi
say "path=$p"
if [ ! -d "$p" ]; then say error=folder; exit 1; fi
find "$p/" -xdev -mindepth 1 -maxdepth 1 ! -type d -size +2047 -exec du -k {} + 2>/dev/null | sed 's/^/f/'
nice du -xk -d 1 "$p/"
say end
`

// Windows runs commands through cmd.exe, so a script is one line without a
// double quote and without a percent sign, both of which cmd.exe would read.
const (
	psBegin   = `powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "`
	psPrelude = `$ErrorActionPreference='Stop'; $ProgressPreference='SilentlyContinue'; [Console]::OutputEncoding=[Text.Encoding]::UTF8; ` +
		`function say($l){[Console]::Out.WriteLine('fleet:'+$l)}; ` +
		`$root=([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator); ` +
		`say ('root='+[int]$root); `
	psNeedsRoot = `if(-not $root){say 'error=root'; exit 77}; `

	// psSearch lists the updates that are ready as "KIND title", KIND being
	// s for security.
	psSearch = `$s=New-Object -ComObject Microsoft.Update.Session; ` +
		`$found=$s.CreateUpdateSearcher().Search('IsInstalled=0 and IsHidden=0'); ` +
		`function show($u){$k='-'; foreach($c in $u.Categories){if($c.CategoryID -eq '0fa1201d-4330-4fa8-8ae9-b877473b6441'){$k='s'}}; 'update='+$k+' '+$u.Title}; `
	psRestartNeeded = `say ('restart='+[int](New-Object -ComObject Microsoft.Update.SystemInfo).RebootRequired); `

	psCheck = `try{` + psSearch + `say 'manager=windows'; foreach($u in $found.Updates){say (show $u)}; say 'listed=0'; ` + psRestartNeeded + `}` +
		`catch{[Console]::Out.WriteLine($_.Exception.Message); say 'listed=1'; exit 1}`

	// WindowsUpdateJob is the scheduled task that installs updates. It runs as
	// the system, so nothing that happens to fleet or its agent ends it, and
	// Windows starts it only once at a time.
	WindowsUpdateJob = "CenveroFleetInstallUpdates"
	// The result is kept where only administrators can write.
	psResultFile = `$d=$env:SystemRoot+'\CenveroFleet'; $f=$d+'\updates.txt'; `

	psWorker = `$ErrorActionPreference='Stop'; ` + psResultFile +
		`function say($l){[IO.File]::AppendAllText($f,'fleet:'+$l+[Environment]::NewLine)}; ` +
		`try{` + psSearch + `say 'manager=windows'; ` +
		`$todo=New-Object -ComObject Microsoft.Update.UpdateColl; ` +
		`foreach($u in $found.Updates){say (show $u); if(-not $u.InstallationBehavior.CanRequestUserInput){if(-not $u.EulaAccepted){$u.AcceptEula()}; [void]$todo.Add($u)}}; ` +
		`say 'listed=0'; say 'install'; ` +
		`if($todo.Count -gt 0){$l=$s.CreateUpdateDownloader(); $l.Updates=$todo; [void]$l.Download(); ` +
		`$i=$s.CreateUpdateInstaller(); $i.Updates=$todo; $r=$i.Install(); ` +
		`for($n=0; $n -lt $todo.Count; $n++){if((2,3) -contains $r.GetUpdateResult($n).ResultCode){say ('done='+$todo.Item($n).Title)}}}; ` +
		psRestartNeeded + `say 'installed=0'}` +
		`catch{[IO.File]::AppendAllText($f,$_.Exception.Message+[Environment]::NewLine); say 'installed=1'}`

	psRestart = `shutdown.exe /r /t 3; exit $LASTEXITCODE`
)

func psInstall() string {
	return psNeedsRoot + psResultFile +
		`$t=Get-ScheduledTask -TaskName '` + WindowsUpdateJob + `' -ErrorAction SilentlyContinue; ` +
		`if($t -and 'Running','Queued' -contains $t.State){say 'busy=fleet'; exit 1}; ` +
		`[void][IO.Directory]::CreateDirectory($d); [IO.File]::WriteAllText($f,''); ` +
		`$w=` + psQuote(psWorker) + `; ` +
		`$a=New-ScheduledTaskAction -Execute 'powershell.exe' -Argument ('-NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand '+[Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($w))); ` +
		`$o=New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -MultipleInstances IgnoreNew -ExecutionTimeLimit (New-TimeSpan -Hours 12); ` +
		`[void](Register-ScheduledTask -Force -TaskName '` + WindowsUpdateJob + `' -Action $a -Settings $o -User 'SYSTEM' -RunLevel Highest); ` +
		`Start-ScheduledTask -TaskName '` + WindowsUpdateJob + `'; say 'started=1'`
}

// PowerShell is the command that runs a script on a Windows server, whatever
// characters are in it.
func PowerShell(script string) string {
	units := utf16.Encode([]rune("$ProgressPreference='SilentlyContinue'; " + script))
	raw := make([]byte, 0, 2*len(units))
	for _, u := range units {
		raw = binary.LittleEndian.AppendUint16(raw, u)
	}
	return "powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand " + base64.StdEncoding.EncodeToString(raw)
}

// WindowsUpdateState is the command that says how far installing has come: the
// lines of the result, and whether it still runs.
func WindowsUpdateState() string {
	return psBegin + psPrelude + psResultFile +
		`$t=Get-ScheduledTask -TaskName '` + WindowsUpdateJob + `' -ErrorAction SilentlyContinue; ` +
		`say ('running='+[int]($t -and 'Running','Queued' -contains $t.State)); ` +
		`if($t){say ('age='+[int64]((Get-Date)-(Get-ScheduledTaskInfo -TaskName '` + WindowsUpdateJob + `').LastRunTime).TotalSeconds)}; ` +
		`if(Test-Path -LiteralPath $f){[Console]::Out.WriteLine([IO.File]::ReadAllText($f))}"`
}

const psPackage = `$i=Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\*','HKLM:\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall\*' -ErrorAction SilentlyContinue | ` +
	`Where-Object {$_.DisplayName -eq $p -or $_.DisplayName -like ($p+' *')} | Select-Object -First 1; say ('text='+$i.DisplayVersion)`

// psDiskSpace has robocopy add up the folders: it only lists them (/L), leaves
// out links (/XJ), and is many times faster than PowerShell. Its summary is
// translated, so the third line with six numbers is taken, which is the bytes.
const psDiskSpace = `function size($f){$r=@(robocopy.exe $f ($env:SystemRoot+'\CenveroFleet\none') /L /S /XJ /R:0 /W:0 /BYTES /NFL /NDL /NJH | ` +
	`ForEach-Object {if($_ -match ':\s+(\d+)(\s+\d+){5}\s*$'){$matches[1]}}); if($r.Count -ge 3){return [int64]$r[2]}; ` +
	`(Get-ChildItem -LiteralPath $f -Recurse -Force -File -ErrorAction SilentlyContinue | Measure-Object Length -Sum).Sum}; ` +
	`if($p -eq ''){$v=Get-CimInstance Win32_LogicalDisk -Filter 'DriveType=3' | Where-Object {$_.Size -gt 0} | Sort-Object {$_.FreeSpace/$_.Size} | Select-Object -First 1; $p=$v.DeviceID+'\'}; ` +
	`say ('path='+$p); if(-not (Test-Path -LiteralPath $p -PathType Container)){say 'error=folder'; exit 1}; $all=0; ` +
	`foreach($e in Get-ChildItem -LiteralPath $p -Force -ErrorAction SilentlyContinue){` +
	`if($e.Attributes -band [IO.FileAttributes]::ReparsePoint){continue}; ` +
	`if($e.PSIsContainer){$k='d'; $n=size $e.FullName}else{$k='f'; $n=$e.Length}; ` +
	`$all+=$n; say ('size='+$k+' '+[int64]$n+' '+$e.FullName)}; say ('total='+[int64]$all); say 'end'`

// psQuote writes s as a PowerShell string that means exactly s. PowerShell
// takes typographic quotes for quotes too.
func psQuote(s string) string {
	s = strings.NewReplacer("'", "''", "‘", "‘‘", "’", "’’", "‚", "‚‚", "‛", "‛‛", `"`, "'+[char]34+'", "%", "'+[char]37+'").Replace(s)
	return "('" + s + "')"
}

// shQuote writes s as one word of a shell command.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// NotPossibleError says that a task does not exist on a system.
type NotPossibleError struct{ System string }

func (e *NotPossibleError) Error() string { return "Not possible on " + SystemTitle(e.System) }

// Command returns the command line that does a task on a server with that
// system. params are as CheckParams returned them. Tasks that fleet has a
// request of its own for have no command: service, open-port, close-port, and
// compare of the agent.
func Command(task, goos string, params map[string]string) (string, error) {
	if t, ok := Find(task); !ok || !t.On(goos) {
		return "", &NotPossibleError{System: goos}
	}
	windows, mac := goos == "windows", goos == "darwin"
	ps := func(body string) string { return psBegin + psPrelude + body + `"` }
	pick := func(onMac, onLinux string) string {
		if mac {
			return onMac
		}
		return onLinux
	}
	switch task {
	case CheckUpdates:
		if windows {
			return ps(psCheck), nil
		}
		return shPrelude + pick(macUpdates, linuxUpdates) + lookForUpdates + "restart\n", nil
	case InstallUpdates:
		if windows {
			return ps(psInstall()), nil
		}
		return shPrelude + shNeedsRoot + pick(macUpdates+macInstall, linuxUpdates+linuxInstall) + lookForUpdates + installTheUpdates, nil
	case Restart:
		if windows {
			return ps(psNeedsRoot + psRestart), nil
		}
		return shPrelude + shNeedsRoot + pick("", linuxRestart) + shRestart, nil
	case Compare:
		return compareCommand(params["what"], params["name"], windows, ps)
	case DiskSpace:
		if windows {
			return ps(`$p=` + psQuote(params["path"]) + `; ` + psDiskSpace), nil
		}
		return "p=" + shQuote(params["path"]) + "\n" + shPrelude + shDiskSpace, nil
	}
	return "", fmt.Errorf("%s has no command", task)
}

func compareCommand(what, name string, windows bool, ps func(string) string) (string, error) {
	var sh, power string
	switch what {
	case "system":
		sh, power = shPrelude+shSystem, `say ('windows='+(Get-CimInstance Win32_OperatingSystem).Caption)`
	case "kernel":
		sh, power = shPrelude+"say \"text=$(uname -r)\"\n", `say ('text='+[Environment]::OSVersion.Version)`
	case "timezone":
		sh, power = shPrelude+shTimezone, `say ('text='+[TimeZoneInfo]::Local.Id)`
	case "package":
		sh, power = "p="+shQuote(name)+"\n"+shPrelude+shPackage, `$p=`+psQuote(name)+`; `+psPackage
	default:
		return "", fmt.Errorf("compare has no command for %q", what)
	}
	if windows {
		return ps(power), nil
	}
	return sh, nil
}

// BootID is the command that prints what identifies the present start of the
// system; ReadBootID reads its output.
func BootID(goos string) string {
	if goos == "windows" {
		return psBegin + psPrelude + `say ('boot='+[int64]((Get-CimInstance Win32_OperatingSystem).LastBootUpTime.ToUniversalTime()-[datetime]'1970-01-01').TotalSeconds)"`
	}
	return `b=$(cat /proc/sys/kernel/random/boot_id 2>/dev/null || sysctl -n kern.bootsessionuuid 2>/dev/null || sysctl -n kern.boottime); printf 'fleet:boot=%s\n' "$b"`
}

// Identify names the task whose command this is, exactly as Command would
// return it. So neither a user nor an agent can pass something else off as a
// task, and a command keeps its name wherever it is run from.
func Identify(command string) (string, bool) {
	if !strings.Contains(command, "fleet:") {
		return "", false
	}
	param := map[string]string{}
	if line, _, ok := strings.Cut(command, "\n"); ok && strings.HasPrefix(line, "p='") {
		param["value"] = shUnquote(strings.TrimPrefix(line, "p="))
	} else if rest, ok := strings.CutPrefix(command, psBegin+psPrelude+"$p=('"); ok {
		value, _, _ := strings.Cut(rest, "'); ")
		param["value"] = psUnquote(value)
	}
	for _, t := range catalog {
		for _, goos := range t.Systems {
			switch t.ID {
			case Service, OpenPort, ClosePort:
			case Compare:
				for _, what := range t.Params[0].Choices {
					if c, err := Command(t.ID, goos, map[string]string{"what": what.ID, "name": param["value"]}); err == nil && c == command {
						return t.ID, true
					}
				}
			default:
				if c, err := Command(t.ID, goos, map[string]string{"path": param["value"]}); err == nil && c == command {
					return t.ID, true
				}
			}
		}
	}
	return "", false
}

func shUnquote(s string) string {
	s = strings.ReplaceAll(s, `'\''`, "\x00")
	return strings.ReplaceAll(strings.Trim(s, "'"), "\x00", "'")
}

func psUnquote(s string) string {
	return strings.NewReplacer("'+[char]34+'", `"`, "'+[char]37+'", "%", "''", "'", "‘‘", "‘", "’’", "’", "‚‚", "‚", "‛‛", "‛").Replace(s)
}
