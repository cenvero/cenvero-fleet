// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestCronWriteCommandNormalContent confirms ordinary crontab content produces a
// quoted-heredoc write whose body is passed through verbatim.
func TestCronWriteCommandNormalContent(t *testing.T) {
	content, err := UpsertManagedCron("", CronJob{
		Name:     "backup",
		Schedule: "0 3 * * *",
		Command:  "/usr/bin/backup --now $HOME",
	})
	if err != nil {
		t.Fatal(err)
	}
	cmd := CronWriteCommand(content)
	if !strings.Contains(cmd, "crontab - <<'"+cronHeredocDelim+"'") {
		t.Fatalf("expected a quoted heredoc with the fleet delimiter, got:\n%s", cmd)
	}
	// The command line (including the literal $HOME) must survive verbatim inside
	// the heredoc body.
	if !strings.Contains(cmd, "/usr/bin/backup --now $HOME") {
		t.Fatalf("heredoc body did not preserve the command verbatim:\n%s", cmd)
	}
	// The body must be terminated by the delimiter on its own line.
	if !strings.Contains(cmd, "\n"+cronHeredocDelim+"\n") {
		t.Fatalf("heredoc not terminated by the delimiter line:\n%s", cmd)
	}
}

// TestCronWriteCommandRejectsDelimiterLine is the hardening regression: content
// containing a line equal to the heredoc delimiter must NOT yield a heredoc that
// can be broken out of. Instead CronWriteCommand emits a remote command that
// fails (non-zero exit) and writes nothing.
func TestCronWriteCommandRejectsDelimiterLine(t *testing.T) {
	// A crafted crontab whose preserved (non-fleet) content includes a bare line
	// equal to the delimiter, plus a payload that would run if the heredoc broke.
	malicious := "0 0 * * * /bin/true\n" + cronHeredocDelim + "\nrm -rf /tmp/should-not-run\n"

	if !ContentBreaksCronHeredoc(malicious) {
		t.Fatal("ContentBreaksCronHeredoc should detect the delimiter line")
	}

	cmd := CronWriteCommand(malicious)
	if strings.Contains(cmd, "crontab - <<'") {
		t.Fatalf("CronWriteCommand emitted a breakable heredoc for delimiter-laden content:\n%s", cmd)
	}
	if !strings.Contains(cmd, "exit 1") {
		t.Fatalf("CronWriteCommand should fail loudly (exit 1) for delimiter-laden content, got:\n%s", cmd)
	}
	// The injected payload must NOT appear in a position where the shell would run
	// it (the refusal command must not embed it as code).
	if strings.Contains(cmd, "rm -rf /tmp/should-not-run") {
		t.Fatalf("refusal command leaked the injected payload:\n%s", cmd)
	}
}

// TestContentBreaksCronHeredocTrailingCR confirms a delimiter line with a
// trailing carriage return (CRLF content) is still detected.
func TestContentBreaksCronHeredocTrailingCR(t *testing.T) {
	if !ContentBreaksCronHeredoc("a\n" + cronHeredocDelim + "\r\nb") {
		t.Fatal("delimiter line with trailing CR should be detected")
	}
	if ContentBreaksCronHeredoc("0 0 * * * echo " + cronHeredocDelim + "-suffix") {
		t.Fatal("a line merely CONTAINING the delimiter as a substring must not be rejected")
	}
}

// A fleet block whose end marker is missing (a hand edit removed it) used to
// make removal drop every line after its start marker, other jobs and
// hand-written entries included; `cron add` went through the same path.
// Now the edit is refused and the crontab is left alone.
func TestRemoveManagedCronRefusesAnUnterminatedBlock(t *testing.T) {
	orphan := "MAILTO=ops\n" +
		"# >>> fleet:backup >>>\n" +
		"0 3 * * * /opt/backup.sh\n" +
		"@reboot /usr/local/bin/hand-written\n" +
		"# >>> fleet:rotate >>>\n" +
		"0 4 * * * /opt/rotate.sh\n" +
		"# <<< fleet:rotate <<<\n" +
		"*/5 * * * * /usr/local/bin/also-hand-written\n"
	if got, err := RemoveManagedCron(orphan, "backup"); err == nil {
		t.Fatalf("removing an unterminated block succeeded; the crontab would become:\n%s", got)
	} else if !strings.Contains(err.Error(), "no end marker") {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, err := UpsertManagedCron(orphan, CronJob{Name: "backup", Schedule: "0 3 * * *", Command: "/opt/backup.sh"}); err == nil {
		t.Fatalf("upserting over an unterminated block succeeded; the crontab would become:\n%s", got)
	}
	// Missing at the very end too.
	if _, err := RemoveManagedCron("# >>> fleet:backup >>>\n0 3 * * * /opt/backup.sh\n@daily /keep-me\n", "backup"); err == nil {
		t.Fatal("removing a block with no end marker at all succeeded")
	}
	// Other names are still edited normally: their block is intact.
	got, err := RemoveManagedCron(orphan, "rotate")
	if err != nil {
		t.Fatal(err)
	}
	for _, keep := range []string{"MAILTO=ops", "# >>> fleet:backup >>>", "/usr/local/bin/hand-written", "/usr/local/bin/also-hand-written"} {
		if !strings.Contains(got, keep) {
			t.Fatalf("removing rotate lost %q:\n%s", keep, got)
		}
	}
	if strings.Contains(got, "rotate") {
		t.Fatalf("rotate was not removed:\n%s", got)
	}
}

// Removal keeps everything outside the named block verbatim, removes every
// block of that name, and leaves an empty crontab empty.
func TestRemoveManagedCronKeepsOtherContent(t *testing.T) {
	crontab := "# hand comment\n" +
		"0 1 * * * /hand/one\n" +
		"# >>> fleet:backup >>>\n" +
		"0 3 * * * /opt/backup.sh\n" +
		"# <<< fleet:backup <<<\n" +
		"0 2 * * * /hand/two\n"
	got, err := RemoveManagedCron(crontab, "backup")
	if err != nil {
		t.Fatal(err)
	}
	if want := "# hand comment\n0 1 * * * /hand/one\n0 2 * * * /hand/two\n"; got != want {
		t.Fatalf("got:\n%q\nwant:\n%q", got, want)
	}
	if got, err := RemoveManagedCron(crontab, "absent"); err != nil || got != crontab {
		t.Fatalf("removing an absent job changed the crontab: %q, %v", got, err)
	}
	only := "# >>> fleet:backup >>>\n0 3 * * * /opt/backup.sh\n# <<< fleet:backup <<<\n"
	if got, err := RemoveManagedCron(only, "backup"); err != nil || got != "" {
		t.Fatalf("removing the only block: %q, %v", got, err)
	}
}

// Upsert replaces a job in place of its old block and parses back to what
// was written.
func TestUpsertAndParseManagedCron(t *testing.T) {
	crontab := "0 1 * * * /hand/one\n"
	var err error
	for _, job := range []CronJob{
		{Name: "backup", Schedule: "0 3 * * *", Command: "/opt/backup.sh  --full"},
		{Name: "weekly", Schedule: "@weekly", Command: "/opt/weekly.sh"},
		{Name: "backup", Schedule: "30 3 * * *", Command: "/opt/backup.sh --incremental"},
	} {
		if crontab, err = UpsertManagedCron(crontab, job); err != nil {
			t.Fatal(err)
		}
	}
	jobs := ParseManagedCron(crontab)
	want := []CronJob{
		{Name: "weekly", Schedule: "@weekly", Command: "/opt/weekly.sh"},
		{Name: "backup", Schedule: "30 3 * * *", Command: "/opt/backup.sh --incremental"},
	}
	if len(jobs) != len(want) {
		t.Fatalf("parsed %+v, want %+v\n%s", jobs, want, crontab)
	}
	for i := range want {
		if jobs[i] != want[i] {
			t.Fatalf("job %d = %+v, want %+v\n%s", i, jobs[i], want[i], crontab)
		}
	}
	if !strings.HasPrefix(crontab, "0 1 * * * /hand/one\n") {
		t.Fatalf("hand-written entry moved or lost:\n%s", crontab)
	}
}

// cron ends a command at an unescaped '%' and feeds the rest to it as input,
// so `date +%F` ran as `date +`. Each '%' is now escaped when written, one
// the operator already escaped for cron is kept, and `cron list` shows the
// command that runs.
func TestCronCommandPercentIsEscaped(t *testing.T) {
	cases := []struct{ command, written, listed string }{
		{"tar czf /b/$(date +%F).tgz /etc", `tar czf /b/$(date +\%F).tgz /etc`, "tar czf /b/$(date +%F).tgz /etc"},
		{`date +\%s`, `date +\%s`, "date +%s"},
		{`printf '%s\\%d' a 1`, `printf '\%s\\\%d' a 1`, `printf '%s\\%d' a 1`},
		{"no percent", "no percent", "no percent"},
		{`trailing \`, `trailing \`, `trailing \`},
	}
	for _, tc := range cases {
		content, err := UpsertManagedCron("", CronJob{Name: "j", Schedule: "0 3 * * *", Command: tc.command})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(content, "\n0 3 * * * "+tc.written+"\n") {
			t.Errorf("%q written as:\n%s\nwant the entry %q", tc.command, content, tc.written)
		}
		jobs := ParseManagedCron(content)
		if len(jobs) != 1 || jobs[0].Command != tc.listed {
			t.Errorf("%q listed as %+v, want %q", tc.command, jobs, tc.listed)
			continue
		}
		// Adding the listed command again writes the same entry.
		again, err := UpsertManagedCron(content, jobs[0])
		if err != nil || again != content {
			t.Errorf("%q re-added: %q (%v), want %q", tc.command, again, err, content)
		}
	}
}

func TestValidateCronInput(t *testing.T) {
	for _, name := range []string{"backup", "a.b_c-1"} {
		if err := ValidateCronName(name); err != nil {
			t.Errorf("name %q: %v", name, err)
		}
	}
	for _, name := range []string{"", "a b", "a\nb", "x..y", "a/b", "fleet:x", strings.Repeat("a", 65)} {
		if ValidateCronName(name) == nil {
			t.Errorf("name %q accepted", name)
		}
	}
	for _, schedule := range []string{"0 3 * * *", "*/5 1-3 * * 1,5", "@daily", " @hourly "} {
		if err := ValidateCronSchedule(schedule); err != nil {
			t.Errorf("schedule %q: %v", schedule, err)
		}
	}
	for _, schedule := range []string{"", "0 3 * *", "0 3 * * * *", "0 3 * * mon", "0 3 * * *\n* * * * * x", "@sometimes", "0 3 * * $(id)"} {
		if ValidateCronSchedule(schedule) == nil {
			t.Errorf("schedule %q accepted", schedule)
		}
	}
	if err := ValidateCronCommand("/opt/backup.sh --date $(date +%F)"); err != nil {
		t.Errorf("command with %%: %v", err)
	}
	for _, command := range []string{"", "   ", "a\nb", "a\rb", "x\n# <<< fleet:j <<<"} {
		if ValidateCronCommand(command) == nil {
			t.Errorf("command %q accepted", command)
		}
	}
}

// CronReplaceCommand run by a real shell against a stand-in crontab: it writes
// only over the crontab the change was made from.
func TestCronReplaceCommandInAShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	dir := t.TempDir()
	tab := filepath.Join(dir, "tab")
	fake := "#!/bin/sh\ncase $1 in\n-l) cat " + tab + " 2>/dev/null || { echo no crontab for me >&2; exit 1; } ;;\n-r) rm " + tab + " ;;\n-) cat > " + tab + " ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "crontab"), []byte(fake), 0o700); err != nil { // #nosec G306 -- test fake
		t.Fatal(err)
	}
	run := func(command string) int {
		cmd := exec.Command(sh, "-c", command)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatalf("%v: %s", err, out)
		}
		return cmd.ProcessState.ExitCode()
	}
	content := func() string { data, _ := os.ReadFile(tab); return string(data) }

	const first = "0 1 * * * echo \"it's $HOME `id` $(id) ) \\% done\"\n"
	if code := run(CronReplaceCommand("", first)); code != 0 || content() != first {
		t.Fatalf("first write: exit %d, crontab %q", code, content())
	}
	const second = first + "@daily /opt/two.sh\n"
	if code := run(CronReplaceCommand("something else\n", second)); code != CronChangedExit || content() != first {
		t.Fatalf("write over a changed crontab: exit %d, crontab %q", code, content())
	}
	if code := run(CronReplaceCommand(first, second)); code != 0 || content() != second {
		t.Fatalf("second write: exit %d, crontab %q", code, content())
	}
	if code := run(CronReplaceCommand(first, "")); code != CronChangedExit || content() != second {
		t.Fatalf("removal of a changed crontab: exit %d, crontab %q", code, content())
	}
	if code := run(CronReplaceCommand(second, "")); code != 0 {
		t.Fatalf("removal: exit %d", code)
	}
	if _, err := os.Stat(tab); !os.IsNotExist(err) {
		t.Fatalf("the crontab is still there: %v", err)
	}
	if code := run(CronReplaceCommand(cronHeredocDelim+"\nid\n", second)); code != 1 {
		t.Fatalf("content with the delimiter: exit %d, want a refusal", code)
	}
}
