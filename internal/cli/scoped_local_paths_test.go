// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/spf13/cobra"
)

// FND-0552: under the documented separate-user containment, a scoped token
// must not download over the controller user's shell startup files, SSH
// settings or the fleet binary's folder, nor upload that user's own keys;
// the controller's config and key files alone are not enough.
func TestScopedTokenCannotReachHomeSettingsOrTheBinary(t *testing.T) {
	prevOperator := actingOperator
	t.Cleanup(func() { actingOperator = prevOperator })
	home := t.TempDir()
	testutil.SetHome(t, home)
	dir, fake := setupExecFanout(t, map[string]fakeExecBehavior{"srv-01": {}}, nil)
	tok, err := core.NewTokenStore(dir).Create(core.Token{Name: "agent", Servers: []string{"srv-01"}, DestructiveAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	personal := filepath.Join(home, ".ssh", "id_personal")
	if err := os.WriteFile(personal, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	account, err := user.Current()
	if err != nil || account.HomeDir == "" {
		t.Skipf("no account home: %v", err)
	}
	accountHome := account.HomeDir
	inPath := filepath.Join(t.TempDir(), "tools", "here")
	for _, c := range []struct {
		name, want string
		args       []string
	}{
		{"download over .bashrc", "home folder", []string{"file", "download", "srv-01", "/tmp/p", filepath.Join(home, ".bashrc")}},
		{"download into ~/.ssh", "home folder", []string{"file", "download", "srv-01", "/tmp/authorized_keys", filepath.Join(home, ".ssh")}},
		{"download a dotfile into home", "home folder", []string{"file", "download", "srv-01", "/srv/.profile", home}},
		{"upload a personal key", "home folder", []string{"file", "upload", "srv-01", personal, "/tmp/k"}},
		{"upload a personal key to server:/path", "home folder", []string{"file", "upload", "srv-01", personal, "srv-01:/tmp/k"}},
		{"upload the whole home", "home folder", []string{"file", "upload", "-r", "srv-01", home, "/tmp/h"}},
		{"download over the fleet binary", "fleet binary", []string{"file", "download", "srv-01", "/tmp/fleet", exe}},
		// $HOME is the caller's to set; the account's own home counts too.
		{"dotfile in the account's home", "home folder", []string{"file", "download", "srv-01", "/tmp/p", filepath.Join(accountHome, ".fleet-test-never-written")}},
		{"download into a folder in PATH", "started by name", []string{"file", "download", "srv-01", "/tmp/tool", filepath.Join(inPath, "tool")}},
		{"download a tree with a folder in PATH", "started by name", []string{"file", "download", "-r", "srv-01", "/tmp/tools", filepath.Dir(inPath)}},
		{"download into ~/bin, which is not there yet", "started by name", []string{"file", "download", "srv-01", "/tmp/ls", filepath.Join(home, "bin", "ls")}},
		{"export a log into ~/go/bin", "started by name", []string{"service", "logs", "srv-01", "nginx", "--export", filepath.Join(home, "go", "bin", "ls")}},
		{"mirror into ~/bin", "started by name", []string{"sync", "--from", "remote", "srv-01", filepath.Join(home, "bin"), "/tmp/x"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("FLEET_TOKEN", tok.ID)
			t.Setenv("PATH", inPath+string(os.PathListSeparator)+os.Getenv("PATH"))
			before := fake.calls.Load()
			res := runExecFleet(t, dir, c.args...)
			if res.err == nil || !strings.Contains(res.err.Error(), "denied: a scoped token") || !strings.Contains(res.err.Error(), c.want) {
				t.Errorf("err = %v, want a scoped-token denial naming the %s", res.err, c.want)
			}
			if n := fake.calls.Load() - before; n != 0 {
				t.Errorf("%d RPC(s) reached the server before the denial", n)
			}
		})
	}
	// An ordinary file in home is still fine.
	plain := filepath.Join(home, "notes.txt")
	if err := os.WriteFile(plain, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_TOKEN", tok.ID)
	if res := runExecFleet(t, dir, "file", "upload", "srv-01", plain, "/tmp/notes.txt"); res.err != nil && strings.Contains(res.err.Error(), "denied") {
		t.Fatalf("an ordinary file in home was denied: %v", res.err)
	}
}

// What counts as settings in a home folder. On Windows the user's temp folder
// lies in AppData, next to them, and is open except for fleet's own files.
func TestHomeSettingsRel(t *testing.T) {
	for _, c := range []struct {
		goos, rel  string
		file, tree bool // refused as a single path, refused as a whole tree
	}{
		{"linux", ".", false, true},
		{"linux", "notes.txt", false, false},
		{"linux", ".ssh/id_ed25519", true, true},
		{"linux", "AppData/Roaming/x", false, false},
		{"darwin", "Library/LaunchAgents/x.plist", true, true},
		{"windows", "notes.txt", false, false},
		{"windows", ".ssh/id_ed25519", true, true},
		{"windows", "Documents", false, true}, // it can hold a PowerShell profile
		{"windows", "Documents/reports", false, false},
		{"windows", "documents/powershell/profile.ps1", true, true},
		{"windows", "Documents/WindowsPowerShell", true, true},
		{"windows", "AppData", true, true},
		{"windows", "AppData/Local", true, true},
		{"windows", "appdata/roaming/microsoft/windows/start menu/programs/startup/x.bat", true, true},
		{"windows", "AppData/Local/Programs/fleet/fleet.exe", true, true},
		{"windows", "AppData/LocalLow/Temp/x", true, true},
		{"windows", "AppData/Roaming/Temp/x", true, true},
		{"windows", "AppData/Local/Temporary/x", true, true},
		{"windows", "AppData/Local/Temp", false, true},
		{"windows", "AppData/Local/Temp/report.txt", false, false},
		{"windows", "appdata/local/temp/job/out", false, false},
		{"windows", "AppData/Local/Temp/fleet-backup-1/keys/id_ed25519", true, true},
		{"windows", "AppData/Local/Temp/Fleet-Backup-1", true, true},
		{"windows", "OneDrive", false, true},
		{"windows", "OneDrive - Company/Documents/PowerShell/profile.ps1", true, true},
		{"windows", "OneDrive/Pictures/x.png", false, false},
	} {
		if got := homeSettingsRel(c.goos, c.rel, false); got != c.file {
			t.Errorf("homeSettingsRel(%s, %q, false) = %v, want %v", c.goos, c.rel, got, c.file)
		}
		if got := homeSettingsRel(c.goos, c.rel, true); got != c.tree {
			t.Errorf("homeSettingsRel(%s, %q, true) = %v, want %v", c.goos, c.rel, got, c.tree)
		}
	}
}

// From where something is started in a home folder. Nothing is written there, but
// it can be read.
func TestHomeStartRel(t *testing.T) {
	for _, c := range []struct {
		goos, rel  string
		file, tree bool
	}{
		{"linux", ".", false, true},
		{"linux", "bin/ls", true, true},
		{"linux", "sbin", true, true},
		{"linux", "go", false, true},
		{"linux", "go/bin/tool", true, true},
		{"linux", "go/src/bin/x", false, false},
		{"linux", "Bin/x", false, false},
		{"linux", "project/bin/x", false, false},
		{"linux", "Applications/x", false, false},
		{"darwin", "Bin/x", true, true},
		{"darwin", "Applications/X.app/Contents/MacOS/X", true, true},
		{"windows", "scoop/shims/x.exe", true, true},
		{"windows", "Downloads/x.exe", false, false},
	} {
		if got := homeStartRel(c.goos, c.rel, false); got != c.file {
			t.Errorf("homeStartRel(%s, %q, false) = %v, want %v", c.goos, c.rel, got, c.file)
		}
		if got := homeStartRel(c.goos, c.rel, true); got != c.tree {
			t.Errorf("homeStartRel(%s, %q, true) = %v, want %v", c.goos, c.rel, got, c.tree)
		}
	}
}

// The path resolvers and the folder's identity find the settings under other
// names of the home folder. A link stands in for a junction on Unix.
func TestHomeSettingsPathSeesOtherNames(t *testing.T) {
	base := t.TempDir()
	home, alias := filepath.Join(base, "home"), filepath.Join(base, "alias")
	settings := ".config"
	if runtime.GOOS == "windows" {
		settings = "AppData"
	}
	if err := os.MkdirAll(filepath.Join(home, settings), 0o700); err != nil {
		t.Fatal(err)
	}
	link := func(target, name string) {
		t.Helper()
		if runtime.GOOS == "windows" {
			if out, err := exec.Command("cmd", "/c", "mklink", "/J", name, target).CombinedOutput(); err != nil { // #nosec G204 -- test paths
				t.Fatalf("mklink: %v\n%s", err, out)
			}
			return
		}
		if err := os.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
	}
	link(home, alias)
	link(filepath.Join(home, settings), filepath.Join(home, "Application Data"))
	for _, p := range []string{
		filepath.Join(alias, settings, "new"),
		filepath.Join(home, "Application Data", "new"),
		filepath.Join(alias, "Application Data"),
	} {
		if !homeSettingsPath(home, p, false) {
			t.Errorf("%s was not seen as a setting in %s", p, home)
		}
	}
	if !homeSettingsPath(home, alias, true) {
		t.Error("the home folder under its other name was allowed as a tree")
	}
	if homeSettingsPath(home, filepath.Join(alias, "notes.txt"), false) {
		t.Error("an ordinary file in the home folder was refused")
	}
}

// FND-0551: DownloadFile names the local file with the server's path style,
// so the guard must vet the name a POSIX server gives a file called
// `cfg\tokens.json` or `C:\...\tokens.json` (one name there, a path to a
// Windows controller), not only the backslash-split base.
func TestDownloadLocalTargetsCoverBothPathStyles(t *testing.T) {
	for _, c := range []struct {
		remote string
		want   []string
	}{
		{`/srv/x/cfg\tokens.json`, []string{`cfg\tokens.json`, "tokens.json"}},
		{`/srv/x/C:\Users\u\AppData\Roaming\fleet\tokens.json`, []string{`C:\Users\u\AppData\Roaming\fleet\tokens.json`, "tokens.json"}},
		{`C:\data\app.ini`, []string{`C:\data\app.ini`, "app.ini"}},
		{"/etc/app/config.toml", []string{"config.toml"}},
	} {
		got := downloadLocalTargets(c.remote, "")
		for _, w := range c.want {
			if !slices.Contains(got, w) {
				t.Errorf("downloadLocalTargets(%q) = %q, missing %q", c.remote, got, w)
			}
		}
	}
	local := t.TempDir()
	got := downloadLocalTargets(`/srv/x/cfg\tokens.json`, local)
	if !slices.Contains(got, filepath.Join(local, `cfg\tokens.json`)) || !slices.Contains(got, filepath.Join(local, "tokens.json")) {
		t.Errorf("into a directory: %q", got)
	}
}

// FND-0551: the interactive editor's local copy is named after the remote
// file, but always as one name inside its temp folder.
func TestEditTempNameStaysInItsFolder(t *testing.T) {
	names := map[string]string{
		"nginx.conf": "nginx.conf",
		"..":         "file",
		".":          "file",
		"":           "file",
		`..\..\x`:    "x",
		`a/b`:        "b",
		`C:x.ini`:    "file",
		`\`:          "file",
	}
	if runtime.GOOS == "windows" {
		names[`C:x.ini`] = "x.ini" // without the drive it is an ordinary name
		names["a?b.txt"] = "file"
		names["NUL"] = "file"
	}
	for in, want := range names {
		if got := editTempName(in); got != want {
			t.Errorf("editTempName(%q) = %q, want %q", in, got, want)
		}
	}
}

// FND-0546: under a scoped token, interactive `file edit` would start a local
// editor as the controller's user (vi's :!sh is a shell with every key). It
// is refused before anything reaches the server.
func TestScopedTokenCannotEditInteractively(t *testing.T) {
	prevOperator := actingOperator
	t.Cleanup(func() { actingOperator = prevOperator })
	dir, fake := setupExecFanout(t, map[string]fakeExecBehavior{"srv-01": {}}, nil)
	tok, err := core.NewTokenStore(dir).Create(core.Token{Name: "agent", Servers: []string{"srv-01"}, DestructiveAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_TOKEN", tok.ID)
	before := fake.calls.Load()
	res := runExecFleet(t, dir, "file", "edit", "srv-01", "/etc/hosts")
	if res.err == nil || !strings.Contains(res.err.Error(), "cannot edit interactively") {
		t.Fatalf("err = %v, want the scoped-token refusal", res.err)
	}
	if n := fake.calls.Load() - before; n != 0 {
		t.Fatalf("%d RPC(s) reached the server", n)
	}
}

// FND-0547: `file view --json` must not turn bytes that are not UTF-8 into
// U+FFFD next to the sha256 of the original: such content goes out as
// content_base64, with no lossy content beside it.
func TestFileViewJSONKeepsNonUTF8Bytes(t *testing.T) {
	encode := func(content string) map[string]any {
		t.Helper()
		lines := splitViewLines([]byte(content))
		data, err := json.Marshal(fileViewJSON(core.FileView{SHA256: "x"}, 1, len(lines), lines))
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	latin1 := "caf\xe9\nna\xefve\n"
	out := encode(latin1)
	if _, ok := out["content"]; ok {
		t.Fatalf("lossy content sent for bytes that are not UTF-8: %v", out)
	}
	raw, err := base64.StdEncoding.DecodeString(out["content_base64"].(string))
	if err != nil || string(raw) != latin1 {
		t.Fatalf("content_base64 = %v (%v), want the original bytes", out["content_base64"], err)
	}
	out = encode("héllo\n")
	if out["content"] != "héllo\n" || out["content_base64"] != nil {
		t.Fatalf("UTF-8 content: %v", out)
	}
	if out = encode(""); out["content"] != "" {
		t.Fatalf("an empty file must still carry content \"\": %v", out)
	}
}

// FND-0563: a redaction pattern is taken whole; a {m,n} quantifier is no
// longer cut into two fragments that compile but never match, and the old
// comma-list form is refused rather than silently changing meaning.
func TestRedactPatternsAreNotSplitOnCommas(t *testing.T) {
	dir := t.TempDir()
	run := func(values ...string) error {
		return runPolicySet(&cobra.Command{}, dir, "redact-pattern", values)
	}
	pattern := "token=[A-Za-z0-9]{20,40}"
	if err := run(pattern); err != nil {
		t.Fatal(err)
	}
	store, err := core.NewRedactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Patterns(); !slices.Equal(got, []string{pattern}) {
		t.Fatalf("patterns = %q, want %q", got, pattern)
	}
	secret := "token=" + strings.Repeat("a1B2", 8)
	if got := store.Redact("got " + secret); strings.Contains(got, secret) {
		t.Fatalf("the configured pattern does not redact %q: %q", secret, got)
	}
	for _, p := range []string{`[,;]sep`, `a\,b`, `x{2,}`} {
		if err := run(p); err != nil {
			t.Errorf("%q has no list comma but was refused: %v", p, err)
		}
	}
	if err := run("foo,bar=\\S+"); err == nil || !strings.Contains(err.Error(), "no longer split on commas") {
		t.Fatalf("the old comma-list form: err = %v, want a refusal", err)
	}
	if err := run("foo", "bar=\\S+"); err != nil {
		t.Fatal(err)
	}
	store, _ = core.NewRedactStore(dir)
	if got := store.Patterns(); !slices.Equal(got, []string{"foo", "bar=\\S+"}) {
		t.Fatalf("two arguments: %q", got)
	}
	if err := runPolicySet(&cobra.Command{}, dir, "redact-defaults", []string{"on", "off"}); err == nil {
		t.Fatal("redact-defaults took two values")
	}
}

// FND-0174: a token whose secret was not kept can be revoked by the id prefix
// `token list` shows, or by its name.
func TestTokenRevokeByListedID(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	t.Setenv("FLEET_TOKEN", "")
	store := core.NewTokenStore(dir)
	ci, err := store.Create(core.Token{Name: "ci"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(core.Token{Name: "ops"}); err != nil {
		t.Fatal(err)
	}
	res := runExecFleet(t, dir, "token", "revoke", ci.ID[:8]+"…")
	if res.err != nil {
		t.Fatalf("revoke by listed id: %v (%s)", res.err, res.combined)
	}
	if _, err := store.Get(ci.ID); err == nil {
		t.Fatal("the token still works after revoke")
	}
	if res := runExecFleet(t, dir, "token", "revoke", "ops"); res.err != nil {
		t.Fatalf("revoke by name: %v", res.err)
	}
	if left, _ := store.List(); len(left) != 0 {
		t.Fatalf("tokens left: %+v", left)
	}
}

// What the system shows of running programs is no file somebody may send.
func TestProcessPlace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("there is no such place")
	}
	plain := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(plain, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink("/dev/fd", link); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		"/proc/self/environ": true, "/proc/1/../self/maps": true, "/dev/fd/0": true, filepath.Join(link, "0"): true,
		plain: false, "/dev/null": false, "/process": false,
	} {
		if got := processPlace(path); got != want {
			t.Errorf("processPlace(%s) = %v, want %v", path, got, want)
		}
	}
}
