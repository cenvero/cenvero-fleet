// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package core

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeJobTools puts fake systemd-run and setsid on PATH and points the
// launcher at a fake systemd. The fake systemd-run records its arguments and
// then runs its command, as `systemd-run --scope` does; failSystemdRun makes
// it fail instead. Not parallel-safe: it changes PATH and package variables.
func fakeJobTools(t *testing.T, failSystemdRun bool) (calls string) {
	t.Helper()
	bin := t.TempDir()
	calls = filepath.Join(bin, "systemd-run.calls")
	fail := ""
	if failSystemdRun {
		fail = "exit 1\n"
	}
	scripts := map[string]string{
		"systemd-run": "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(calls) + "\n" + fail +
			"[ \"$1\" = --scope ] || exit 2\nshift\nexec \"$@\"\n",
		"setsid": "#!/bin/sh\nexec \"$@\"\n",
	}
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o700); err != nil { // #nosec G306 -- test fake must be executable
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	oldRunner, oldDir := jobScopeRunner, jobSystemdDir
	jobScopeRunner, jobSystemdDir = "systemd-run", t.TempDir()
	t.Cleanup(func() { jobScopeRunner, jobSystemdDir = oldRunner, oldDir })
	return calls
}

// runLauncher runs the job launcher in a real shell and waits for the job to
// write its marker.
func runLauncher(t *testing.T, command string) (logfile, out string, code int) {
	t.Helper()
	const nonce = "0123456789abcdef0123456789abcdef"
	logfile = filepath.Join(t.TempDir(), "job.log")
	raw, err := exec.Command("/bin/sh", "-c", buildJobLaunch(command, ExecInput{}, logfile, nonce)).CombinedOutput() // #nosec G204 -- test runs the launcher it builds
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return logfile, string(raw), code
}

// setsid leaves the job in the agent service's cgroup, which systemd kills
// whenever the agent is stopped or restarted (an agent update restarts it).
// Where systemd-run works the job runs in a transient scope of its own, and
// the reported pid is still the wrapper.
func TestJobLaunchRunsInASystemdScopeWhenItCan(t *testing.T) {
	calls := fakeJobTools(t, false)
	logfile, out, code := runLauncher(t, "printf scoped")
	if code != 0 || parseJobPID(out) == 0 {
		t.Fatalf("launch: exit %d, output %q", code, out)
	}
	content := waitForFileContaining(t, logfile, jobExitMarker)
	if !strings.HasPrefix(content, "scoped") {
		t.Fatalf("job output = %q", content)
	}
	data, err := os.ReadFile(calls) // #nosec G304 -- test temp file
	if err != nil {
		t.Fatalf("systemd-run was never tried: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 || lines[0] != "--scope true" || !strings.HasPrefix(lines[1], "--scope setsid sh -c ") {
		t.Fatalf("systemd-run calls = %q; want the check, then the job in a scope", lines)
	}
}

// A systemd-run that does not work (the agent may not create units) is found
// out before the job is backgrounded, and setsid is used as before.
func TestJobLaunchFallsBackToSetsidWhenSystemdRunFails(t *testing.T) {
	calls := fakeJobTools(t, true)
	logfile, out, code := runLauncher(t, "printf plain")
	if code != 0 || parseJobPID(out) == 0 {
		t.Fatalf("launch: exit %d, output %q", code, out)
	}
	if content := waitForFileContaining(t, logfile, jobExitMarker); !strings.HasPrefix(content, "plain") {
		t.Fatalf("job output = %q", content)
	}
	data, _ := os.ReadFile(calls) // #nosec G304 -- test temp file
	if got := strings.TrimSpace(string(data)); got != "--scope true" {
		t.Fatalf("systemd-run calls = %q; want only the check", got)
	}
}

// A backgrounded setsid that is missing fails where nobody sees it, and the
// launcher still reported a pid, so the job was recorded running. Now the
// launcher checks first, says why, exits non-zero and starts nothing.
func TestJobLaunchRefusesWithoutSetsid(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no setsid (and no systemd-run)
	logfile, out, code := runLauncher(t, "true")
	if code != jobLaunchUnsupportedExit || parseJobPID(out) != 0 || !strings.Contains(out, jobLaunchErrorPrefix+"neither setsid nor perl is installed") {
		t.Fatalf("launch without setsid: exit %d, output %q", code, out)
	}
	if _, err := os.Stat(logfile); !os.IsNotExist(err) {
		t.Fatalf("something ran: log %v", err)
	}
	if got := launchFailure(out, code); got != "neither setsid nor perl is installed on this server" {
		t.Fatalf("launchFailure = %q", got)
	}
}

// shellExec runs commands in a real shell, as the agent would.
func shellExec(_, command string) (string, int, error) {
	out, err := exec.Command("/bin/sh", "-c", command).Output() // #nosec G204 -- test runs the commands the job store builds
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return string(out), exitErr.ExitCode(), nil
	}
	return string(out), 0, err
}

// Tail's window always ends at the log's end, so a follower that counted the
// bytes it had printed skipped output once the log passed 4 MiB, and then
// printed nothing new. ReadLog continues from a byte offset instead.
func TestJobReadLogFollowsPastTheTailWindow(t *testing.T) {
	dir := t.TempDir()
	store := NewJobStore(dir)
	logfile := filepath.Join(t.TempDir(), "job.log")
	const nonce = "0123456789abcdef0123456789abcdef"
	if err := store.write(jobsDocument{Counter: 1, Jobs: []JobRecord{{ID: 1, Server: "web", Logfile: logfile, Nonce: nonce, Status: JobDone}}}); err != nil {
		t.Fatal(err)
	}
	if _, chunk, err := store.ReadLog(shellExec, 1, -1); err != nil || !chunk.Missing || chunk.Output != "" {
		t.Fatalf("no log yet: %+v %v", chunk, err)
	}
	line := strings.Repeat("x", 99) + "\n"
	first := strings.Repeat(line, (maxJobLogBytes+5000)/len(line))
	if err := os.WriteFile(logfile, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}
	_, chunk, err := store.ReadLog(shellExec, 1, -1)
	if err != nil {
		t.Fatal(err)
	}
	if chunk.Size != int64(len(first)) || chunk.Start != int64(len(first)-maxJobLogBytes) || chunk.More {
		t.Fatalf("first read: size %d start %d more %v", chunk.Size, chunk.Start, chunk.More)
	}
	shown := chunk.Output
	f, err := os.OpenFile(logfile, os.O_APPEND|os.O_WRONLY, 0) // #nosec G304 -- test temp file
	if err != nil {
		t.Fatal(err)
	}
	added := strings.Repeat("y", maxJobLogBytes+10) + "\nlast line\n"
	if _, err := f.WriteString(added + "\n" + jobExitMarker + nonce + ":0\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	for i := 0; ; i++ {
		_, chunk, err = store.ReadLog(shellExec, 1, chunk.Next)
		if err != nil {
			t.Fatal(err)
		}
		shown += chunk.Output
		if !chunk.More {
			break
		}
		if i > 3 {
			t.Fatal("ReadLog never caught up")
		}
	}
	if want := first[len(first)-maxJobLogBytes:] + added; shown != want {
		t.Fatalf("followed output differs from the log: got %d bytes, want %d (ends %q)", len(shown), len(want), shown[max(0, len(shown)-20):])
	}
}

// The agent's reply travels as JSON, where each byte that is not valid UTF-8
// becomes a 3-byte replacement character, so counting the bytes received
// overshot the offset and skipped output. Offsets count the file's bytes.
func TestJobReadLogOffsetsCountFileBytes(t *testing.T) {
	overJSON := func(server, command string) (string, int, error) {
		out, code, err := shellExec(server, command)
		data, _ := json.Marshal(out)
		var got string
		_ = json.Unmarshal(data, &got)
		return got, code, err
	}
	store := NewJobStore(t.TempDir())
	logfile := filepath.Join(t.TempDir(), "job.log")
	if err := store.write(jobsDocument{Counter: 1, Jobs: []JobRecord{{ID: 1, Server: "web", Logfile: logfile, Nonce: "abc", Status: JobDone}}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logfile, []byte("bin \xff\xfe\xfd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, chunk, err := store.ReadLog(overJSON, 1, -1)
	if err != nil {
		t.Fatal(err)
	}
	if chunk.Next != int64(len("bin \xff\xfe\xfd")) {
		t.Fatalf("next offset %d, want %d (the file's bytes)", chunk.Next, len("bin \xff\xfe\xfd"))
	}
	f, err := os.OpenFile(logfile, os.O_APPEND|os.O_WRONLY, 0) // #nosec G304 -- test temp file
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("next line\n")
	_ = f.Close()
	if _, chunk, err = store.ReadLog(overJSON, 1, chunk.Next); err != nil || chunk.Output != "\nnext line" {
		t.Fatalf("second read: %q, %v", chunk.Output, err)
	}
}

// Macs have no setsid program: perl does it there.
func TestJobLaunchWithoutSetsidUsesPerl(t *testing.T) {
	perl, err := exec.LookPath("perl")
	if err != nil {
		t.Skip("no perl")
	}
	bin := t.TempDir()
	for _, name := range []string{"sh", "rm", "sleep"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(perl, filepath.Join(bin, "perl")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	logfile, out, code := runLauncher(t, "printf 'by perl'; exit 4")
	if code != 0 || parseJobPID(out) == 0 {
		t.Fatalf("launch: exit %d, output %q", code, out)
	}
	if content := waitForFileContaining(t, logfile, jobExitMarker); !strings.HasPrefix(content, "by perl") || !strings.Contains(content, ":4\n") {
		t.Fatalf("job output = %q", content)
	}
}
