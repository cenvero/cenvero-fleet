// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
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
	t.Setenv("HOME", home)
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
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("FLEET_TOKEN", tok.ID)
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
	for in, want := range map[string]string{
		"nginx.conf": "nginx.conf",
		"..":         "file",
		".":          "file",
		"":           "file",
		`..\..\x`:    "x",
		`a/b`:        "b",
		`C:x.ini`:    "file",
		`\`:          "file",
	} {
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
