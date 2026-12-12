// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Tests for the installers, the build scripts and the release workflows. They
// read the files from the repository and run the shell installers only against
// temp directories with fake curl, DNS and sudo: nothing is downloaded and no
// system location is touched.

func repoFile(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// scriptBlock returns the lines of text between the begin and end marker lines.
func scriptBlock(t *testing.T, text, begin, end string) string {
	t.Helper()
	start := strings.Index(text, begin+"\n")
	stop := strings.Index(text, end+"\n")
	if start < 0 || stop < start {
		t.Fatalf("markers %q / %q not found", begin, end)
	}
	return text[start+len(begin)+1 : stop]
}

// posixShells are the shells the installers must work in.
func posixShells(t *testing.T) []string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell installers")
	}
	shells := []string{"/bin/sh"}
	for _, extra := range []string{"dash", "busybox"} {
		if path, err := exec.LookPath(extra); err == nil {
			if extra == "busybox" {
				path += " sh"
			}
			shells = append(shells, path)
		}
	}
	return shells
}

func shellCommand(shell string, args ...string) *exec.Cmd {
	fields := strings.Fields(shell)
	return exec.Command(fields[0], append(fields[1:], args...)...) // #nosec G204 -- test shells
}

// FND-0339: the curl|sh wrapper downloads into a fresh owner-only directory,
// never at a guessable name in the shared temp dir, and cleans it up.
func TestInstallWrapperDownloadsIntoAPrivateDirectory(t *testing.T) {
	for _, shell := range posixShells(t) {
		root := t.TempDir()
		tmp := filepath.Join(root, "tmp")
		fake := filepath.Join(root, "fakebin")
		for _, dir := range []string{tmp, fake} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		// What another local user could plant at the names the old wrapper
		// used: a symlink for curl's partial file and one for the installer.
		victim := filepath.Join(root, "victim")
		if err := os.WriteFile(victim, []byte("precious"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"fleet-install.XXXXXX.sh.part", "fleet-install.XXXXXX.sh.headers", "fleet-install.XXXXXX.sh"} {
			if err := os.Symlink(victim, filepath.Join(tmp, name)); err != nil {
				t.Fatal(err)
			}
		}
		curlLog := filepath.Join(root, "curl.log")
		payload := filepath.Join(root, "payload.sh")
		if err := os.WriteFile(payload, []byte("echo \"fake installer ran channel=$FLEET_CHANNEL umask=$(umask)\"\nls -ld \"$(dirname \"$0\")\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		writeExecutable(t, filepath.Join(fake, "getent"), "#!/bin/sh\necho '93.184.215.14 STREAM fleet.cenvero.org'\n")
		writeExecutable(t, filepath.Join(fake, "curl"), `#!/bin/sh
out=""; hdr=""; url=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    -D) hdr="$2"; shift 2 ;;
    -w|--resolve|--proto|--max-redirs|--noproxy) shift 2 ;;
    *) url="$1"; shift ;;
  esac
done
printf '%s %s %s\n' "$url" "$out" "$hdr" >> "$CURL_LOG"
printf 'HTTP/1.1 200 OK\r\n\r\n' > "$hdr"
cat "$FAKE_PAYLOAD" > "$out"
printf 200
`)
		// The installer runs with the caller's umask, not the wrapper's
		// private-directory one.
		cmd := shellCommand(shell, "-c", "umask 022; exec "+shell+" \"$0\"", filepath.Join("..", "..", "public", "install"))
		cmd.Env = []string{"PATH=" + fake + ":/usr/bin:/bin", "HOME=" + root, "TMPDIR=" + tmp, "CURL_LOG=" + curlLog, "FAKE_PAYLOAD=" + payload, "FLEET_CHANNEL=beta"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: wrapper failed: %v\n%s", shell, err, out)
		}
		if !strings.Contains(string(out), "fake installer ran channel=beta umask=0022") || !strings.Contains(string(out), "drwx------") {
			t.Fatalf("%s: installer did not run from an owner-only directory:\n%s", shell, out)
		}
		if data, _ := os.ReadFile(victim); string(data) != "precious" {
			t.Fatalf("%s: the wrapper wrote through a planted symlink: %q", shell, data)
		}
		logged, err := os.ReadFile(curlLog)
		if err != nil {
			t.Fatal(err)
		}
		fields := strings.Fields(string(logged))
		if len(fields) != 3 || fields[0] != "https://fleet.cenvero.org/install.sh" {
			t.Fatalf("%s: curl calls = %q", shell, logged)
		}
		dir := filepath.Dir(fields[1])
		if filepath.Dir(dir) != tmp || !strings.HasPrefix(filepath.Base(dir), "fleet-install.") || strings.Contains(dir, "XXXXXX") ||
			filepath.Dir(fields[2]) != dir {
			t.Fatalf("%s: curl wrote %s and %s, not into a fresh random directory in %s", shell, fields[1], fields[2], tmp)
		}
		entries, _ := os.ReadDir(tmp)
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "fleet-install.") && !strings.Contains(entry.Name(), "XXXXXX") {
				t.Fatalf("%s: the wrapper left %s behind", shell, entry.Name())
			}
		}
	}
}

// installShHelpers runs a test driver after the install-target helpers of
// public/install.sh.
func installShHelpers(t *testing.T, shell, driver string, env ...string) (string, error) {
	t.Helper()
	helpers := scriptBlock(t, repoFile(t, "public/install.sh"), "# >>> install-target helpers", "# <<< install-target helpers")
	script := "set -eu\ndie() { echo \"DIE: $1\" >&2; exit 1; }\n" + helpers + driver
	path := filepath.Join(t.TempDir(), "driver.sh")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := shellCommand(shell, path)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// FND-0336: on macOS the installer never installs into Homebrew's prefix and
// never replaces a Homebrew-managed fleet.
func TestInstallShNeverTargetsHomebrew(t *testing.T) {
	text := repoFile(t, "public/install.sh")
	if strings.Contains(text, `INSTALL_DIR="/opt/homebrew`) {
		t.Fatal("install.sh still installs into /opt/homebrew/bin")
	}
	for _, shell := range posixShells(t) {
		root := t.TempDir()
		system := filepath.Join(root, "usr", "local", "bin")
		user := filepath.Join(root, "home", ".local", "bin")
		keg := filepath.Join(root, "usr", "local", "Cellar", "cenvero-fleet", "2.7.0", "bin")
		noSudo := filepath.Join(root, "nosudo")
		withSudo := filepath.Join(root, "withsudo")
		for _, dir := range []string{system, keg, noSudo, withSudo} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		writeExecutable(t, filepath.Join(withSudo, "sudo"), "#!/bin/sh\nexec \"$@\"\n")
		writeExecutable(t, filepath.Join(keg, "fleet"), "brew's fleet")
		source := filepath.Join(root, "fleet.new")
		writeExecutable(t, source, "new fleet")
		basePath := ":/usr/bin:/bin"

		classify := `for p in "$@"; do if homebrew_owns "$p"; then echo "brew $p"; else echo "self $p"; fi; done` + "\n"
		brewLink := filepath.Join(system, "fleet")
		if err := os.Symlink(filepath.Join("..", "Cellar", "cenvero-fleet", "2.7.0", "bin", "fleet"), brewLink); err != nil {
			t.Fatal(err)
		}
		plain := filepath.Join(root, "plain-fleet")
		writeExecutable(t, plain, "plain")
		out, err := installShHelpers(t, shell, `set -- /opt/homebrew/bin/fleet /home/linuxbrew/.linuxbrew/bin/fleet `+brewLink+` `+plain+` /usr/local/bin/fleet`+"\n"+classify, "PATH="+withSudo+basePath)
		want := "brew /opt/homebrew/bin/fleet\nbrew /home/linuxbrew/.linuxbrew/bin/fleet\nbrew " + brewLink + "\nself " + plain + "\nself /usr/local/bin/fleet\n"
		if err != nil || out != want {
			t.Fatalf("%s: homebrew_owns:\n%s(err %v), want\n%s", shell, out, err, want)
		}

		// A Homebrew link at the target is refused and left in place.
		out, err = installShHelpers(t, shell, `install_fleet_binary "$SRC" "$DIR" direct`+"\n", "PATH="+withSudo+basePath, "SRC="+source, "DIR="+system)
		if err == nil || !strings.Contains(out, "managed by Homebrew") {
			t.Fatalf("%s: replaced a Homebrew link: %v\n%s", shell, err, out)
		}
		if target, err := os.Readlink(brewLink); err != nil || !strings.Contains(target, "Cellar") {
			t.Fatalf("%s: the Homebrew link was changed: %q, %v", shell, target, err)
		}
		if data, _ := os.ReadFile(filepath.Join(keg, "fleet")); string(data) != "brew's fleet" {
			t.Fatalf("%s: the Homebrew keg was written through: %q", shell, data)
		}
		if err := os.Remove(brewLink); err != nil {
			t.Fatal(err)
		}

		choose := `choose_darwin_install_dir "$SYS" "$USR"; echo "$INSTALL_DIR $INSTALL_HOW"` + "\n"
		// A writable /usr/local/bin is used as is.
		out, err = installShHelpers(t, shell, choose, "PATH="+withSudo+basePath, "SYS="+system, "USR="+user)
		if err != nil || out != system+" direct\n" {
			t.Fatalf("%s: writable system dir: %q, %v", shell, out, err)
		}
		// One the user cannot write: sudo if there is one, else ~/.local/bin.
		// Never /opt/homebrew/bin.
		if os.Geteuid() != 0 {
			readOnly := filepath.Join(root, "readonly-bin")
			if err := os.MkdirAll(readOnly, 0o500); err != nil {
				t.Fatal(err)
			}
			out, err = installShHelpers(t, shell, choose, "PATH="+withSudo+basePath, "SYS="+readOnly, "USR="+user)
			if err != nil || out != readOnly+" sudo\n" {
				t.Fatalf("%s: read-only system dir with sudo: %q, %v", shell, out, err)
			}
			out, err = installShHelpers(t, shell, choose, "PATH="+noSudo+basePath, "SYS="+readOnly, "USR="+user)
			if _, sudoErr := exec.LookPath("/usr/bin/sudo"); sudoErr == nil {
				// The test machine's own sudo is on the base PATH.
				if err != nil || out != readOnly+" sudo\n" {
					t.Fatalf("%s: read-only system dir: %q, %v", shell, out, err)
				}
			} else if err != nil || out != user+" user\n" {
				t.Fatalf("%s: read-only system dir without sudo: %q, %v", shell, out, err)
			}
		}
		// The user directory is created and installed into.
		out, err = installShHelpers(t, shell, `install_fleet_binary "$SRC" "$USR" user`+"\n", "PATH="+noSudo+basePath, "SRC="+source, "USR="+user)
		if err != nil {
			t.Fatalf("%s: user install: %v\n%s", shell, err, out)
		}
		if data, _ := os.ReadFile(filepath.Join(user, "fleet")); string(data) != "new fleet" {
			t.Fatalf("%s: user install wrote %q", shell, data)
		}
		_ = os.RemoveAll(filepath.Join(root, "home"))
	}
}

// FND-0341: install.ps1 adds its directory to the raw (unexpanded) user PATH
// and keeps the value's kind, so %VAR% entries stay references.
func TestInstallPs1KeepsUnexpandedUserPathEntries(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh is not installed")
	}
	text := repoFile(t, "public/install.ps1")
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if strings.Contains(line, `GetEnvironmentVariable("PATH", "User")`) || strings.Contains(line, `SetEnvironmentVariable("PATH"`) {
			t.Fatalf("install.ps1 still reads or writes the user PATH through the expanding Environment API: %s", line)
		}
	}
	helpers := scriptBlock(t, text, "# >>> path helpers", "# <<< path helpers")
	driver := `$ErrorActionPreference = "Stop"
Set-StrictMode -Version Latest
` + helpers + `
function New-FakeKey($Names, $Raw, $Kind) {
  $k = [pscustomobject]@{ Names = $Names; Raw = $Raw; Kind = $Kind; Options = $null; Written = $null; WrittenKind = $null }
  $k | Add-Member ScriptMethod GetValueNames { ,@($this.Names) }
  $k | Add-Member ScriptMethod GetValue { param($n, $d, $o) $this.Options = $o; $this.Raw }
  $k | Add-Member ScriptMethod GetValueKind { param($n) $this.Kind }
  $k | Add-Member ScriptMethod SetValue { param($n, $v, $kd) $this.Written = $v; $this.WrittenKind = $kd }
  return $k
}
function Assert($cond, $what) { if (-not $cond) { throw "FAILED: $what" } }
$expand = [Microsoft.Win32.RegistryValueKind]::ExpandString
$plain = [Microsoft.Win32.RegistryValueKind]::String
$dir = 'C:\Users\op\.local\bin'

$raw = '%USERPROFILE%\AppData\Local\Microsoft\WindowsApps;%JAVA_HOME%\bin'
$key = New-FakeKey @('Path', 'TEMP') $raw $expand
Assert (Add-UserPathDirectory $key $dir) "append reports a change"
Assert ($key.Options -eq [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames) "the raw value is read unexpanded"
Assert ($key.Written -ceq "$raw;$dir") "entries kept as references: $($key.Written)"
Assert ($key.WrittenKind -eq $expand) "REG_EXPAND_SZ kept"

$key = New-FakeKey @('PATH') 'C:\tools;' $plain
Assert (Add-UserPathDirectory $key $dir) "append to REG_SZ"
Assert ($key.Written -ceq "C:\tools;$dir") "no empty entry: $($key.Written)"
Assert ($key.WrittenKind -eq $plain) "REG_SZ kept"

$key = New-FakeKey @() $null $plain
Assert (Add-UserPathDirectory $key $dir) "create Path"
Assert ($key.Written -ceq $dir -and $key.WrittenKind -eq $expand) "new Path is REG_EXPAND_SZ"

$env:FLEET_INSTALL_TEST_HOME = 'C:\Users\op'
$key = New-FakeKey @('Path') '%FLEET_INSTALL_TEST_HOME%\.local\bin\;C:\x' $expand
Assert (-not (Add-UserPathDirectory $key $dir)) "an entry naming the directory through a variable counts"
Assert ($null -eq $key.Written) "nothing written when present"
$key = New-FakeKey @('Path') 'c:\users\OP\.local\bin' $expand
Assert (-not (Add-UserPathDirectory $key $dir)) "comparison ignores case"
"ALL PASS"
`
	path := filepath.Join(t.TempDir(), "driver.ps1")
	if err := os.WriteFile(path, []byte(driver), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(pwsh, "-NoLogo", "-NoProfile", "-NonInteractive", "-File", path).CombinedOutput() // #nosec G204 -- test driver
	if err != nil || !strings.Contains(string(out), "ALL PASS") {
		t.Fatalf("install.ps1 PATH helpers: %v\n%s", err, out)
	}
	// The whole installer still parses.
	abs, _ := filepath.Abs(filepath.Join("..", "..", "public", "install.ps1"))
	parse := `$errs = $null; $tokens = $null; [void][System.Management.Automation.Language.Parser]::ParseFile('` + strings.ReplaceAll(abs, "'", "''") +
		`', [ref]$tokens, [ref]$errs); if ($errs.Count) { $errs | ForEach-Object { $_.ToString() }; exit 1 }`
	if out, err := exec.Command(pwsh, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", parse).CombinedOutput(); err != nil { // #nosec G204 -- test driver
		t.Fatalf("install.ps1 does not parse: %v\n%s", err, out)
	}
}

// FND-0357, FND-0368: make and the build scripts leave GOCACHE and GOMODCACHE
// to Go's per-user defaults instead of fixed directories in the shared /tmp.
func TestBuildScriptsDoNotUseSharedTmpGoCaches(t *testing.T) {
	for _, rel := range []string{"Makefile", "scripts/build-local.sh", "scripts/run-release-readiness.sh", "scripts/run-scale-validation.sh"} {
		text := repoFile(t, rel)
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			if strings.Contains(line, "/tmp") || strings.Contains(line, "GOCACHE") || strings.Contains(line, "GOMODCACHE") {
				t.Errorf("%s still sets a Go cache: %q", rel, line)
			}
		}
	}
	if make, err := exec.LookPath("make"); err == nil {
		cmd := exec.Command(make, "-n", "-C", filepath.Join("..", ".."), "build", "test", "fmt") // #nosec G204 -- dry run
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("make -n: %v\n%s", err, out)
		}
		if strings.Contains(string(out), "/tmp") || strings.Contains(string(out), "GOCACHE") {
			t.Fatalf("make passes a Go cache directory:\n%s", out)
		}
	}
}

type workflowFile struct {
	On   yaml.Node              `yaml:"on"`
	Jobs map[string]workflowJob `yaml:"jobs"`
}

type workflowJob struct {
	Needs       yaml.Node `yaml:"needs"`
	If          string    `yaml:"if"`
	Environment string    `yaml:"environment"`
	Steps       []struct {
		Name string            `yaml:"name"`
		Env  map[string]string `yaml:"env"`
		Run  string            `yaml:"run"`
	} `yaml:"steps"`
}

func (j workflowJob) needs() []string {
	switch j.Needs.Kind {
	case yaml.ScalarNode:
		return []string{j.Needs.Value}
	case yaml.SequenceNode:
		var out []string
		for _, n := range j.Needs.Content {
			out = append(out, n.Value)
		}
		return out
	}
	return nil
}

func (j workflowJob) readsSecret(name string) bool {
	for _, step := range j.Steps {
		for _, value := range step.Env {
			if strings.Contains(value, "secrets."+name) {
				return true
			}
		}
		if strings.Contains(step.Run, "secrets."+name) {
			return true
		}
	}
	return false
}

func loadWorkflow(t *testing.T, rel string) workflowFile {
	t.Helper()
	var wf workflowFile
	if err := yaml.Unmarshal([]byte(repoFile(t, rel)), &wf); err != nil {
		t.Fatalf("%s does not parse: %v", rel, err)
	}
	if len(wf.Jobs) == 0 {
		t.Fatalf("%s has no jobs", rel)
	}
	return wf
}

// FND-0349: the manifest is published only after the release smoke test
// passed. FND-0352: every job that reads a release signing secret runs in the
// protected release environment, and the preflight copy does not run on push.
func TestReleaseWorkflowsGateSigningSecretsAndTheManifest(t *testing.T) {
	release := loadWorkflow(t, ".github/workflows/release.yml")
	manifest, ok := release.Jobs["update-manifest"]
	if !ok {
		t.Fatal("release.yml has no update-manifest job")
	}
	if needs := manifest.needs(); !slices.Contains(needs, "smoke-test") || !slices.Contains(needs, "goreleaser") {
		t.Fatalf("update-manifest needs %v; it must wait for the smoke test", needs)
	}
	preflight := loadWorkflow(t, ".github/workflows/secrets-preflight.yml")
	for file, wf := range map[string]workflowFile{"release.yml": release, "secrets-preflight.yml": preflight} {
		for name, job := range wf.Jobs {
			for _, secret := range []string{"MINISIGN_SECRET_KEY", "MINISIGN_PASSWORD", "MINISIGN_PUBLIC_KEY", "HOMEBREW_TOKEN"} {
				if job.readsSecret(secret) && job.Environment != "release" {
					t.Errorf("%s job %s reads %s outside the release environment", file, name, secret)
				}
			}
		}
	}
	job, ok := preflight.Jobs["release-secrets"]
	if !ok {
		t.Fatal("secrets-preflight.yml has no release-secrets job")
	}
	if !strings.Contains(job.If, "github.event_name != 'push'") {
		t.Fatalf("release-secrets runs on push (if: %q)", job.If)
	}
}
