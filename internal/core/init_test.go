// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

func TestInitConfigChoicesLinuxUnchanged(t *testing.T) {
	t.Parallel()

	choices := initConfigChoices("linux", nil, "/home/operator")
	wantPaths := []string{
		"/home/operator/.cenvero-fleet",
		"/etc/cenvero-fleet",
		"/opt/cenvero-fleet",
	}
	for i, want := range wantPaths {
		if choices[i].Path != want {
			t.Fatalf("choice %d path = %q, want %q", i+1, choices[i].Path, want)
		}
	}
	if choices[1].Description != "system-wide, requires sudo" {
		t.Fatalf("Linux system-wide guidance changed: %q", choices[1].Description)
	}

	var menu bytes.Buffer
	writeInitConfigChoices(&menu, "linux", choices)
	wantMenu := "  [1] /home/operator/.cenvero-fleet              (recommended, per-user)\n" +
		"  [2] /etc/cenvero-fleet            (system-wide, requires sudo)\n" +
		"  [3] /opt/cenvero-fleet\n" +
		"  [4] Custom path\n"
	if got := menu.String(); got != wantMenu {
		t.Fatalf("Linux menu changed:\n%s\nwant:\n%s", got, wantMenu)
	}
}

func TestInitConfigChoicesWindowsUseOnlyWindowsLocations(t *testing.T) {
	t.Parallel()

	home := `C:\Users\O'Brien Operator`
	choices := initConfigChoices("windows", map[string]string{
		"LOCALAPPDATA": `D:\Local Data\O'Brien`,
		"PROGRAMDATA":  `E:\Shared Program Data`,
	}, home)
	wantPaths := []string{
		`D:\Local Data\O'Brien\Cenvero Fleet`,
		`C:\Users\O'Brien Operator\.cenvero-fleet`,
		`E:\Shared Program Data\Cenvero Fleet`,
	}
	for i, want := range wantPaths {
		if choices[i].Path != want {
			t.Fatalf("choice %d path = %q, want %q", i+1, choices[i].Path, want)
		}
	}

	var menu bytes.Buffer
	writeInitConfigChoices(&menu, "windows", choices)
	output := menu.String()
	for _, forbidden := range []string{"/etc", "/opt", "sudo"} {
		if strings.Contains(strings.ToLower(output), forbidden) {
			t.Fatalf("Windows menu contains Linux guidance %q:\n%s", forbidden, output)
		}
	}
	if !strings.Contains(output, "requires administrator") {
		t.Fatalf("Windows menu does not use administrator guidance:\n%s", output)
	}
}

func TestInitConfigChoicesWindowsFallbacks(t *testing.T) {
	t.Parallel()

	choices := initConfigChoices("windows", map[string]string{"SystemDrive": "Z:"}, `Z:\Users\operator`)
	if got, want := choices[0].Path, `Z:\Users\operator\AppData\Local\Cenvero Fleet`; got != want {
		t.Fatalf("LOCALAPPDATA fallback = %q, want %q", got, want)
	}
	if got, want := choices[2].Path, `Z:\ProgramData\Cenvero Fleet`; got != want {
		t.Fatalf("PROGRAMDATA fallback = %q, want %q", got, want)
	}
}

func TestInitConfigChoicesDarwinUseApplicationSupport(t *testing.T) {
	t.Parallel()

	choices := initConfigChoices("darwin", nil, "/Users/O'Brien Operator")
	var menu bytes.Buffer
	writeInitConfigChoices(&menu, "darwin", choices)
	output := menu.String()

	for _, want := range []string{
		"/Users/O'Brien Operator/Library/Application Support/Cenvero Fleet",
		"/Library/Application Support/Cenvero Fleet",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("macOS menu missing %q:\n%s", want, output)
		}
	}
	for _, forbidden := range []string{"/etc", "/opt", "sudo"} {
		if strings.Contains(strings.ToLower(output), forbidden) {
			t.Fatalf("macOS menu contains Linux guidance %q:\n%s", forbidden, output)
		}
	}
}

// FND-0067: a config SaveConfig would refuse (here: a bad alias) is refused
// before any key is generated, so the retry with a valid one succeeds instead
// of failing with "file exists" on the keys the first run left behind.
func TestInitializeValidatesTheConfigBeforeGeneratingKeys(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "fleet")
	opts := InitOptions{
		ConfigDir: configDir, Alias: "not a valid alias", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}
	if _, err := Initialize(opts); err == nil || !strings.Contains(err.Error(), "alias") {
		t.Fatalf("Initialize() with a bad alias error = %v", err)
	}
	for _, name := range []string{"id_ed25519", "id_ed25519.pub"} {
		if _, err := os.Stat(filepath.Join(configDir, "keys", name)); !os.IsNotExist(err) {
			t.Fatalf("a refused init left keys/%s behind: %v", name, err)
		}
	}
	opts.Alias = "fleet"
	if _, err := Initialize(opts); err != nil {
		t.Fatalf("Initialize() retry with a valid alias error = %v", err)
	}
}

// D15: a key passphrase is refused before anything is created (Fleet cannot
// load passphrase-protected keys, so the install could reach no server).
func TestInitializeRefusesAPassphrase(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "fleet")
	_, err := Initialize(InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
		Passphrase: "secret",
	})
	if err == nil || !strings.Contains(err.Error(), "passphrase-protected controller keys are not supported yet") {
		t.Fatalf("Initialize() with a passphrase error = %v", err)
	}
	if _, err := os.Stat(configDir); !os.IsNotExist(err) {
		t.Fatalf("a refused init created %s: %v", configDir, err)
	}
}

// FND-0459: a database that cannot be opened leaves no config.toml and no
// keys, so init can simply be run again.
func TestInitializeOpensTheDatabaseBeforeWritingTheConfig(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "fleet")
	opts := InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
		DatabaseBackend: store.BackendMySQL, DatabaseDSN: "not a dsn",
	}
	if _, err := Initialize(opts); err == nil {
		t.Fatal("Initialize() accepted a DSN that cannot be opened")
	}
	if IsInitialized(configDir) {
		t.Fatal("a failed init left config.toml behind")
	}
	if _, err := os.Stat(filepath.Join(configDir, "keys", "id_ed25519")); !os.IsNotExist(err) {
		t.Fatalf("a failed init left a key behind: %v", err)
	}
	opts.DatabaseBackend, opts.DatabaseDSN = store.BackendSQLite, ""
	if _, err := Initialize(opts); err != nil {
		t.Fatalf("Initialize() retry error = %v", err)
	}
	if !IsInitialized(configDir) {
		t.Fatal("the retry did not initialize the directory")
	}
}

// FND-0459: a step that fails after the keys exist removes them again.
func TestInitializeRemovesItsKeysWhenALaterStepFails(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "fleet")
	// The audit log cannot be opened: a directory is in its place.
	blocker := filepath.Join(configDir, "logs", "_audit.log")
	if err := os.MkdirAll(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	opts := InitOptions{ConfigDir: configDir, DefaultMode: transport.ModeDirect, CryptoAlgorithm: "ed25519"}
	if _, err := Initialize(opts); err == nil {
		t.Fatal("Initialize() succeeded without an audit log")
	}
	if IsInitialized(configDir) {
		t.Fatal("a failed init left config.toml behind")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if _, err := Initialize(opts); err != nil {
		t.Fatalf("Initialize() retry error = %v", err)
	}
}

func TestInitializeRefusesAnExistingConfig(t *testing.T) {
	configDir := initConfigDir(t)
	before, err := os.ReadFile(ConfigPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Initialize(InitOptions{ConfigDir: configDir, DefaultMode: transport.ModeReverse})
	if err == nil || !strings.Contains(err.Error(), "configuration already exists") {
		t.Fatalf("Initialize() over an existing config error = %v", err)
	}
	if after, _ := os.ReadFile(ConfigPath(configDir)); !bytes.Equal(before, after) {
		t.Fatal("the refused init changed config.toml")
	}
}

func TestInitializeCreatesTheAliasSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}
	bin := t.TempDir()
	executable := filepath.Join(bin, "fleet")
	if err := os.WriteFile(executable, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Initialize(InitOptions{
		ConfigDir: filepath.Join(t.TempDir(), "fleet"), Alias: "flt", ExecutablePath: executable,
		DefaultMode: transport.ModeDirect, CryptoAlgorithm: "ed25519",
	}); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(bin, "flt")
	if target, err := os.Readlink(link); err != nil || target != executable {
		t.Fatalf("alias symlink -> %q, %v", target, err)
	}
	// An existing file of that name is never replaced.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := maybeCreateAlias(executable, "flt"); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(link); string(data) != "mine" {
		t.Fatalf("maybeCreateAlias replaced an existing file: %q", data)
	}
}

// isolateHome points every variable the config directory lookup reads at a
// temporary home, so a test never touches the real one.
func isolateHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("FLEET_CONFIG_DIR", "")
	return home
}

func TestRunInitInteractiveRefusesBadAnswers(t *testing.T) {
	isolateHome(t)
	for name, tc := range map[string]struct{ input, want string }{
		// mode direct, port
		"port": {"2\nnot-a-port\n", "invalid agent port"},
		// mode reverse, listen address, key algorithm, channel, policy,
		// PostgreSQL, no DSN
		"dsn": {"1\n\n\n\n\n2\n\n", "dsn is required"},
	} {
		configDir := filepath.Join(t.TempDir(), "fleet")
		var out bytes.Buffer
		_, err := RunInitInteractiveAt(strings.NewReader(tc.input), &out, "", configDir)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: error = %v, want %q\n%s", name, err, tc.want, out.String())
		}
		if _, err := os.Stat(configDir); !os.IsNotExist(err) {
			t.Fatalf("%s: a refused wizard created %s: %v", name, configDir, err)
		}
	}
}

// The wizard records a directory other than the default one, so later commands
// find it; with a directory given it does not ask for one.
func TestRunInitInteractiveSavesTheActiveConfigDir(t *testing.T) {
	isolateHome(t)
	custom := filepath.Join(t.TempDir(), "elsewhere")
	var out bytes.Buffer
	if _, err := RunInitInteractive(strings.NewReader("4\n"+custom+"\n2\n"), &out, ""); err != nil {
		t.Fatalf("RunInitInteractive() error = %v\n%s", err, out.String())
	}
	if got := ResolveConfigDir(""); got != custom {
		t.Fatalf("ResolveConfigDir() = %q, want %q", got, custom)
	}
	preset := filepath.Join(t.TempDir(), "preset")
	out.Reset()
	if _, err := RunInitInteractiveAt(strings.NewReader("2\n"), &out, "", preset); err != nil {
		t.Fatalf("RunInitInteractiveAt() error = %v\n%s", err, out.String())
	}
	if !IsInitialized(preset) || strings.Contains(out.String(), "Custom path") {
		t.Fatalf("the preset directory was not used:\n%s", out.String())
	}
	if got := ResolveConfigDir(""); got != preset {
		t.Fatalf("ResolveConfigDir() = %q, want %q", got, preset)
	}
}
