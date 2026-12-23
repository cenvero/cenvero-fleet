// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// fakeFileAgent serves one file per server to a reverse-mode controller, as an
// agent too old for file.edit. An error stands for a server that is down.
type fakeFileAgent struct {
	mu      sync.Mutex
	content map[string]string
	down    map[string]error
	mode    os.FileMode
	onEdit  func() // runs (locked) when file.edit is refused
	other   []string
}

func (f *fakeFileAgent) call(_ context.Context, server string, env proto.Envelope) (proto.Envelope, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.down[server]; err != nil {
		return proto.Envelope{}, err
	}
	content := f.content[server]
	switch env.Action {
	case proto.ActionFileStat:
		p, err := proto.DecodePayload[proto.FileStatPayload](env.Payload)
		if err != nil {
			return proto.Envelope{}, err
		}
		return proto.Envelope{Payload: proto.FileStatResult{Entry: proto.FileEntry{
			Name: filepath.Base(p.Path), Path: p.Path, Size: int64(len(content)), Mode: uint32(f.mode), Type: proto.FileEntryTypeRegular,
		}}}, nil
	case proto.ActionFileRead:
		p, err := proto.DecodePayload[proto.FileReadPayload](env.Payload)
		if err != nil {
			return proto.Envelope{}, err
		}
		data := []byte(content)[min(p.Offset, int64(len(content))):]
		sum := sha256.Sum256(data)
		return proto.Envelope{Payload: proto.FileReadResult{
			Offset: p.Offset, Length: int64(len(data)), Data: data, SHA256: hex.EncodeToString(sum[:]), EOF: true,
		}}, nil
	case proto.ActionFileEdit:
		if f.onEdit != nil {
			f.onEdit()
		}
		return proto.Envelope{Error: &proto.Error{Code: "unsupported_action", Message: "unsupported"}}, nil
	}
	f.other = append(f.other, env.Action)
	return proto.Envelope{Error: &proto.Error{Code: "refused", Message: env.Action + " refused by the test"}}, nil
}

func setupFileAgents(t *testing.T, content map[string]string) (string, *fakeFileAgent) {
	t.Helper()
	t.Setenv("FLEET_TOKEN", "")
	dir := newServerCommandTestConfig(t)
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	tags := core.NewTagStore(dir)
	for name := range content {
		if err := app.AddServer(core.ServerRecord{Name: name, Address: "127.0.0.1", Port: 1, Mode: transport.ModeReverse}); err != nil {
			t.Fatal(err)
		}
		if err := tags.SetTags(name, map[string]string{"role": "web"}); err != nil {
			t.Fatal(err)
		}
	}
	_ = app.Close()
	fake := &fakeFileAgent{content: content, down: map[string]error{}, mode: 0o644}
	openAppHook = func(a *core.App) { a.ReverseRPCContext = fake.call }
	t.Cleanup(func() { openAppHook = nil })
	return dir, fake
}

// FND-0545: exit 1 meant both "the files differ" and "a server could not be
// read". 2 is the error now, as for diff(1).
func TestFileDiffExitStatus(t *testing.T) {
	dir, fake := setupFileAgents(t, map[string]string{"a": "one\n", "b": "one\n", "c": "two\n", "d": ""})
	fake.down["d"] = errors.New("connection refused\x1b[2J")

	// An unset exitCode (-1) with an error is main's exit 1.
	for _, tc := range []struct {
		name     string
		args     []string
		exitCode int
		wantErr  bool
		want     string
	}{
		{"same", []string{"a:/f", "b:/f"}, -1, false, "files are identical"},
		{"differ", []string{"a:/f", "c:/f"}, -1, true, "-one\n+two\n"},
		{"unreadable", []string{"a:/f", "d:/f"}, 2, true, "connection refused"},
		{"unknown server", []string{"a:/f", "nope:/f"}, 2, true, "nope"},
		{"bad argument", []string{"a", "b:/f"}, 2, true, "expected <server>:<path>"},
		{"missing argument", []string{"a:/f"}, 2, true, "accepts 2 arg(s)"},
		{"bad flag", []string{"--nope"}, 2, true, "unknown flag"},
		{"group", []string{"--group", "role=web", "/f"}, 2, true, "1 of 4 servers could not be compared"},
	} {
		stdout, stderr, code, err := runRoot(t, dir, "", append([]string{"file", "diff"}, tc.args...)...)
		if code != tc.exitCode || (err != nil) != tc.wantErr {
			t.Errorf("%s: exit %d, err %v; want exit %d, err %v", tc.name, code, err, tc.exitCode, tc.wantErr)
		}
		if !strings.Contains(stdout+stderr, tc.want) {
			t.Errorf("%s: output lacks %q:\n%s%s", tc.name, tc.want, stdout, stderr)
		}
		if strings.Contains(stdout+stderr, "\x1b") {
			t.Errorf("%s: a server's error text reached the terminal raw: %q", tc.name, stdout+stderr)
		}
		if tc.name == "differ" && stderr != "" {
			t.Errorf("a difference printed an error: %q", stderr)
		}
	}

	// The unreadable server is listed as an error, not as a difference, and
	// the others are still compared.
	stdout, _, _, _ := runRoot(t, dir, "", "file", "diff", "--group", "role=web", "/f")
	for _, want := range []string{"same     b:/f", "DIFFERS  c:/f", "ERROR    d:/f"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("group output lacks %q:\n%s", want, stdout)
		}
	}
	// Without the unreadable server a difference is exit 1 again.
	fake.down = map[string]error{}
	fake.content["d"] = "one\n"
	if _, _, code, err := runRoot(t, dir, "", "file", "diff", "--group", "role=web", "/f"); code != -1 || !errors.Is(err, errFilesDiffer) {
		t.Errorf("group with a difference: exit %d, err %v", code, err)
	}
}

// FND-0543: a compared file could send escape sequences to the terminal.
func TestFileDiffNeutralisesContentOnATerminalOnly(t *testing.T) {
	dir, _ := setupFileAgents(t, map[string]string{"a": "ok\n", "b": "\x1b]0;owned\x07\x1b[2J\n"})
	for _, args := range [][]string{{"a:/f", "b:/f"}, {"--group", "role=web", "/f"}} {
		args = append([]string{"file", "diff"}, args...)
		piped, _, _, _ := runRoot(t, dir, "", args...)
		if !strings.Contains(piped, "\x1b[2J") {
			t.Errorf("%v: piped output is not byte-exact: %q", args, piped)
		}
		orig := writerIsTerminal
		writerIsTerminal = func(io.Writer) bool { return true }
		shown, _, _, _ := runRoot(t, dir, "", args...)
		writerIsTerminal = orig
		if strings.ContainsAny(shown, "\x1b\x07") || !strings.Contains(shown, `\x1b[2J`) {
			t.Errorf("%v: terminal output = %q", args, shown)
		}
	}
}

// FND-0544: a blank $EDITOR panicked, Windows paths were refused, and
// EDITOR=sh ran the opened file.
func TestParseEditorCommand(t *testing.T) {
	t.Parallel()
	spaced := filepath.Join(t.TempDir(), "my editor")
	if err := os.WriteFile(spaced, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		editor, goos string
		want         []string // nil = refused
	}{
		{"vim", "linux", []string{"vim"}},
		{" code  --wait ", "linux", []string{"code", "--wait"}},
		{`"/opt/my editor/ed" -n`, "linux", []string{"/opt/my editor/ed", "-n"}},
		{`/opt/my\ editor/ed '+set ft=toml'`, "linux", []string{"/opt/my editor/ed", "+set ft=toml"}},
		{`C:\Windows\notepad.exe`, "windows", []string{`C:\Windows\notepad.exe`}},
		{`"C:\Program Files\Notepad++\notepad++.exe" -multiInst`, "windows", []string{`C:\Program Files\Notepad++\notepad++.exe`, "-multiInst"}},
		{`C:\PROGRA~1\vim\vim.exe`, "windows", []string{`C:\PROGRA~1\vim\vim.exe`}},
		{spaced, runtime.GOOS, []string{spaced}},
		{"env TERM=xterm vim", "linux", []string{"env", "TERM=xterm", "vim"}},
		{"env SHELL=/bin/sh vim", "linux", []string{"env", "SHELL=/bin/sh", "vim"}},
		{" ", "linux", nil},
		{`""`, "linux", nil},
		{"sh", "linux", nil},
		{"/bin/bash", "linux", nil},
		{"sh -c reboot", "linux", nil},
		{"'sh' -c reboot", "linux", nil},
		{"env -i sh", "linux", nil},
		{"busybox sh", "linux", nil},
		{`C:\Windows\System32\cmd.exe /c dir`, "windows", nil},
		{"vim; reboot", "linux", nil},
		{"vim $(reboot)", "linux", nil},
		{`vim "$(reboot)"`, "linux", nil},
		{"vim > /etc/x", "linux", nil},
		{"vim 'x", "linux", nil},
		{`vim \`, "linux", nil},
		{"vim\nreboot", "linux", nil},
	} {
		got, err := parseEditorCommand(tc.editor, tc.goos)
		if tc.want == nil {
			if err == nil {
				t.Errorf("%q was accepted as %q", tc.editor, got)
			}
			continue
		}
		if err != nil || strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") {
			t.Errorf("%q = %q, %v; want %q", tc.editor, got, err, tc.want)
		}
	}
}

// Quoting must not hide a word the command policy denies.
func TestEditorCommandPolicySeesTheParsedCommand(t *testing.T) {
	dir, _ := setupFileAgents(t, map[string]string{"a": "x\n"})
	fakeTerminal(t, true)
	if _, err := runFleetIn(t, dir, "cmd-policy", "set", "deny", "badeditor"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EDITOR", `bad"editor"`)
	if _, err := runFleetIn(t, dir, "file", "edit", "a:/f"); err == nil || !strings.Contains(err.Error(), "blocked by cmd-policy") {
		t.Fatalf("err = %v, want the policy to block it", err)
	}
}

var keptCopy = regexp.MustCompile(`(?:kept at|is in) ([^\s)]+)`)

// wantKept reads the edited copy an error names, checks it and removes it.
func wantKept(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatal("the save did not fail")
	}
	m := keptCopy.FindStringSubmatch(err.Error())
	if m == nil {
		t.Fatalf("the error names no kept copy: %v", err)
	}
	data, rerr := os.ReadFile(m[1])
	if rerr != nil || !strings.Contains(string(data), want) {
		t.Fatalf("kept copy %s = %q, %v; want it to hold %q", m[1], data, rerr, want)
	}
	if dir := filepath.Dir(m[1]); strings.HasPrefix(filepath.Base(dir), "fleet-edit-") {
		_ = os.RemoveAll(dir)
	}
}

func TestInteractiveEditKeepsTheEditedCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a /bin/sh editor script")
	}
	dir, fake := setupFileAgents(t, map[string]string{"a": "old\n"})
	fakeTerminal(t, true)

	// FND-0548: the editor saves, then exits 1.
	t.Setenv("EDITOR", writeEditorScript(t, `echo mine >> "$1"; exit 1`))
	_, err := runFleetIn(t, dir, "file", "edit", "a:/f")
	wantKept(t, err, "mine")
	// Nothing edited: nothing worth keeping.
	t.Setenv("EDITOR", writeEditorScript(t, `exit 1`))
	if _, err := runFleetIn(t, dir, "file", "edit", "a:/f"); err == nil || strings.Contains(err.Error(), "kept at") {
		t.Fatalf("unchanged file: err = %v", err)
	}

	// FND-0549: an old agent, and the file changed meanwhile: no upload.
	t.Setenv("EDITOR", writeEditorScript(t, `echo mine >> "$1"`))
	fake.onEdit = func() { fake.content["a"] = "theirs\n" }
	_, err = runFleetIn(t, dir, "file", "edit", "a:/f")
	wantKept(t, err, "mine")
	if !strings.Contains(err.Error(), "changed on the server while you were editing") || len(fake.other) != 0 {
		t.Fatalf("err = %v, requests = %v; want a conflict and no upload", err, fake.other)
	}

	// Unchanged: the upload is attempted, and the lost mode bits are named.
	fake.onEdit = nil
	fake.mode = 0o755 | os.ModeSetuid
	out, err := runFleetIn(t, dir, "file", "edit", "a:/f")
	wantKept(t, err, "mine")
	if len(fake.other) == 0 || !strings.Contains(out, "it was 4755") {
		t.Fatalf("requests = %v, output:\n%s", fake.other, out)
	}
}

// A concurrent change to another setting must survive `file defaults set`.
func TestFileDefaultsSetKeepsConcurrentChanges(t *testing.T) {
	dir, _ := setupFileAgents(t, map[string]string{"a": ""})
	openAppHook = func(*core.App) {
		// Another fleet process, after this one loaded the config.
		openAppHook = nil
		if _, err := core.ModifyConfig(dir, func(c *core.Config) error { c.Updates.Channel = "beta"; return nil }); err != nil {
			t.Error(err)
		}
	}
	out, err := runFleetIn(t, dir, "file", "defaults", "set", "--parallel", "7")
	if err != nil {
		t.Fatal(err)
	}
	var shown core.FileTransferDefaults
	if err := json.Unmarshal([]byte(out), &shown); err != nil || shown.ParallelStreams != 7 {
		t.Fatalf("output %q, %v", out, err)
	}
	cfg, err := core.LoadConfig(core.ConfigPath(dir))
	if err != nil || cfg.Updates.Channel != "beta" || cfg.Runtime.FileTransfer.ParallelStreams != 7 {
		t.Fatalf("channel %q, parallel %d, %v", cfg.Updates.Channel, cfg.Runtime.FileTransfer.ParallelStreams, err)
	}

	if out, err := runFleetIn(t, dir, "file", "defaults", "set", "a", "--remote-dir", "/srv"); err != nil || !strings.Contains(out, "/srv") {
		t.Fatalf("per-server defaults: %q, %v", out, err)
	}
	if _, err := runFleetIn(t, dir, "file", "defaults", "set", "nope", "--parallel", "2"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown server: %v", err)
	}
}

// FND-0589, and the same loss when the editor fails.
func TestConfigEditKeepsAValidDraftItCannotInstall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a /bin/sh editor script")
	}
	dir := newServerCommandTestConfig(t)
	orig := renameConfigDraft
	renameConfigDraft = func(string, string) error { return errors.New("device or resource busy") }
	t.Cleanup(func() { renameConfigDraft = orig })
	t.Setenv("EDITOR", writeEditorScript(t, `echo '# my note' >> "$1"`))
	_, err := runFleetIn(t, dir, "config", "edit")
	wantKept(t, err, "# my note")

	renameConfigDraft = orig
	t.Setenv("EDITOR", writeEditorScript(t, `echo '# my note' >> "$1"; exit 1`))
	_, err = runFleetIn(t, dir, "config", "edit")
	wantKept(t, err, "# my note")
	if data, _ := os.ReadFile(core.ConfigPath(dir)); strings.Contains(string(data), "my note") {
		t.Fatal("a failed editor's file was installed")
	}

	// A misspelled setting is refused, not silently ignored later.
	t.Setenv("EDITOR", writeEditorScript(t, `printf '\n[runtme]\nx = 1\n' >> "$1"`))
	_, err = runFleetIn(t, dir, "config", "edit")
	wantKept(t, err, "runtme")
}

func storedSecret(t *testing.T, dir, name string) string {
	t.Helper()
	value, err := core.NewSecretStore(dir).Get(name)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// FND-0562: a value typed at a terminal was echoed, and --value was the only
// other way besides a pipe.
func TestSecretSetSources(t *testing.T) {
	dir := newServerCommandTestConfig(t)
	const secret = "s3cr3t-value"
	run := func(stdin string, args ...string) (string, error) {
		stdout, stderr, _, err := runRoot(t, dir, stdin, append([]string{"secret", "set"}, args...)...)
		if strings.Contains(stdout+stderr, secret) {
			t.Fatalf("%v printed the value: %s%s", args, stdout, stderr)
		}
		return stdout + stderr, err
	}
	file := filepath.Join(t.TempDir(), "v")
	if err := os.WriteFile(file, []byte(secret+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, stdin string
		args        []string
		want        string
	}{
		{"stdin", secret + "\n", nil, secret},
		{"dash", secret + "\n", []string{"--value-file", "-"}, secret},
		{"file", "", []string{"--value-file", file}, secret},
		{"oneline", secret + "\n\n", nil, secret + "\n"}, // only one line ending goes
	} {
		if _, err := run(tc.stdin, append([]string{tc.name}, tc.args...)...); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := storedSecret(t, dir, tc.name); got != tc.want {
			t.Fatalf("%s: stored %q, want %q", tc.name, got, tc.want)
		}
	}

	out, err := run("", "flag", "--value", secret)
	if err != nil || !strings.Contains(out, "can be seen by other users") {
		t.Fatalf("--value: %v, output %q; want a warning", err, out)
	}
	if storedSecret(t, dir, "flag") != secret {
		t.Fatal("--value no longer stores the value")
	}
	for _, args := range [][]string{{"x"}, {"x", "--value", "a", "--value-file", file}, {"x", "--generate", "9", "--value-file", file}} {
		if _, err := run("", args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}

	// On a terminal the value is asked for with echo off, twice.
	fakeTerminal(t, true)
	origRead := readTerminalPassword
	t.Cleanup(func() { readTerminalPassword = origRead })
	answers := []string{secret, secret, secret, "typo"}
	readTerminalPassword = func() ([]byte, error) {
		a := answers[0]
		answers = answers[1:]
		return []byte(a), nil
	}
	if out, err := run("not this", "tty"); err != nil || !strings.Contains(out, "not shown") {
		t.Fatalf("prompt: %v, output %q", err, out)
	}
	if storedSecret(t, dir, "tty") != secret {
		t.Fatal("the prompted value was not stored")
	}
	if _, err := run("", "tty2"); err == nil || !strings.Contains(err.Error(), "differ") {
		t.Fatalf("two different answers: %v", err)
	}
	readTerminalPassword = func() ([]byte, error) { return nil, errors.New("no echo control") }
	if _, err := run(secret, "tty3"); err == nil {
		t.Fatal("fell back to reading the value with echo on")
	}
}
