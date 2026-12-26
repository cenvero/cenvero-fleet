// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/pkg/proto"
)

// FL-021 — validUnitName / shellQuote / parseShowProperties.

func TestValidUnitName(t *testing.T) {
	valid := []string{"nginx", "nginx.service", "postgres@14-main.service", "a_b-c.socket", "getty@tty1.service"}
	for _, n := range valid {
		if err := validUnitName(n); err != nil {
			t.Errorf("expected %q valid, got %v", n, err)
		}
	}
	bad := []string{
		"", "a b", "rm -rf /", "nginx;reboot", "$(id)", "a|b", "x`y`", "a&b", "a>b", "a\nb",
		// Leading '-' is option injection even when shell-quoted: systemctl would
		// parse these as options, not as a unit argument.
		"-foo", "--version", "-H host", `a\b`,
	}
	for _, n := range bad {
		if err := validUnitName(n); err == nil {
			t.Errorf("expected %q to be rejected", n)
		}
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote("nginx"); got != "'nginx'" {
		t.Errorf("shellQuote(nginx)=%q", got)
	}
	// An embedded single quote must be neutralized so it cannot break out.
	got := shellQuote("a'b")
	if strings.Contains(got, "a'b") {
		t.Errorf("single quote not escaped: %q", got)
	}
	if !strings.HasPrefix(got, "'") || !strings.HasSuffix(got, "'") {
		t.Errorf("result not wrapped in single quotes: %q", got)
	}
}

func TestParseShowProperties(t *testing.T) {
	out := "ActiveState=active\nSubState=running\nUnitFileState=enabled\nDescription=The nginx HTTP server\nMainPID=1234\nActiveEnterTimestamp=Tue 2026-06-11 10:00:00 UTC\n"
	props := parseShowProperties(out)
	cases := map[string]string{
		"ActiveState":          "active",
		"SubState":             "running",
		"UnitFileState":        "enabled",
		"Description":          "The nginx HTTP server",
		"MainPID":              "1234",
		"ActiveEnterTimestamp": "Tue 2026-06-11 10:00:00 UTC",
	}
	for k, want := range cases {
		if got := props[k]; got != want {
			t.Errorf("prop %s=%q want %q", k, got, want)
		}
	}
	// Lines without '=' or with an empty key are ignored.
	if len(parseShowProperties("garbage\n=novalue\n")) != 0 {
		t.Errorf("expected no properties from malformed input")
	}
}

// fakeSystemd answers the commands collectServiceStatus runs. show is the
// output of `systemctl show`; the other maps go by command prefix.
func fakeSystemd(show proto.ExecResult, others map[string]proto.ExecResult) core.HealthExecFunc {
	return func(_, command string) (proto.ExecResult, error) {
		if strings.HasPrefix(command, "systemctl show ") {
			return show, nil
		}
		for prefix, res := range others {
			if strings.HasPrefix(command, prefix) {
				return res, nil
			}
		}
		return proto.ExecResult{ExitCode: 127, Stderr: "not found"}, nil
	}
}

func TestCollectServiceStatusFailedFlag(t *testing.T) {
	for active, want := range map[string]bool{"failed": true, "active": false, "inactive": false, "activating": false} {
		exec := fakeSystemd(proto.ExecResult{Stdout: "LoadState=loaded\nActiveState=" + active + "\nUnitFileState=enabled\n"}, nil)
		s, err := collectServiceStatus(exec, "web-1", "nginx")
		if err != nil {
			t.Fatal(err)
		}
		if s.Failed != want || s.Active != active || s.LoadState != "loaded" {
			t.Errorf("ActiveState=%s: %+v, want failed=%v", active, s, want)
		}
	}
}

func TestCollectServiceStatusUnknownUnitAndHost(t *testing.T) {
	missing := proto.ExecResult{Stdout: "LoadState=not-found\nActiveState=inactive\nSubState=dead\nUnitFileState=\n"}
	s, err := collectServiceStatus(fakeSystemd(missing, nil), "web-1", "ngnix")
	if !errors.Is(err, errUnitNotFound) || s.LoadState != "not-found" {
		t.Fatalf("a unit systemd does not know: %+v, %v", s, err)
	}

	// The file of a unit that still runs was deleted: it is not a missing unit.
	gone := proto.ExecResult{Stdout: "LoadState=not-found\nActiveState=active\n"}
	if s, err := collectServiceStatus(fakeSystemd(gone, nil), "web-1", "nginx"); err != nil || s.Active != "active" {
		t.Fatalf("a running unit without its file: %+v, %v", s, err)
	}

	noSystemd := proto.ExecResult{ExitCode: 127, Stderr: "sh: systemctl: not found"}
	if _, err := collectServiceStatus(fakeSystemd(noSystemd, nil), "web-1", "nginx"); err == nil || !strings.Contains(err.Error(), "systemctl: not found") {
		t.Fatalf("a host without systemd: %v", err)
	}
}

// is-active and is-enabled exit non-zero for ordinary states, so the word they
// print counts, but an error message is not a state.
func TestCollectServiceStatusFallbacks(t *testing.T) {
	exec := fakeSystemd(proto.ExecResult{}, map[string]proto.ExecResult{
		"systemctl is-active":  {Stdout: "inactive\n", ExitCode: 3},
		"systemctl is-enabled": {Stdout: "Failed to get unit file state\n", ExitCode: 1},
		"journalctl":           {Stdout: "No journal files were found.\n", ExitCode: 1},
	})
	s, err := collectServiceStatus(exec, "web-1", "nginx")
	if err != nil || s.Active != "inactive" || s.Enabled != "" || s.LogLines != nil {
		t.Fatalf("%+v, %v", s, err)
	}
}

// `fleet svc status` of a unit that does not exist must not exit 0.
func TestSvcStatusOfMissingUnitFails(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{
		"web-1": {stdout: "LoadState=not-found\nActiveState=inactive\n"},
	}, nil)
	for _, extra := range [][]string{nil, {"--json"}} {
		r := runExecFleet(t, dir, append([]string{"svc", "status", "web-1", "ngnix"}, extra...)...)
		if r.err == nil || !strings.Contains(r.err.Error(), "no such unit on web-1: ngnix") {
			t.Fatalf("%v: err=%v out=%q", extra, r.err, r.combined)
		}
		if want := `"load_state": "not-found"`; len(extra) > 0 && !strings.Contains(r.stdout, want) {
			t.Fatalf("--json did not print the state: %q", r.stdout)
		}
	}
}

// FL-022 — journalCommand / matchGrep / newJournalLines / validJournalSince.

func TestJournalCommand(t *testing.T) {
	cmd := journalCommand("nginx", "1h", 50)
	for _, want := range []string{"journalctl", "-u 'nginx'", "--no-pager", "--since '1h'", "-n 50"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("journal command %q missing %q", cmd, want)
		}
	}
	// No since / no tail produces a minimal command.
	cmd = journalCommand("nginx", "", 0)
	if strings.Contains(cmd, "--since") || strings.Contains(cmd, "-n ") {
		t.Errorf("unexpected flags in %q", cmd)
	}
}

func TestMatchGrep(t *testing.T) {
	if !matchGrep("an ERROR occurred", "error") {
		t.Error("expected case-insensitive match")
	}
	if matchGrep("all good", "fail") {
		t.Error("did not expect a match")
	}
	if !matchGrep("anything", "") {
		t.Error("empty grep should match everything")
	}
}

func TestNewJournalLines(t *testing.T) {
	batch := []string{"l1", "l2", "l3", "l4"}
	got := newJournalLines(batch, "l2")
	if strings.Join(got, ",") != "l3,l4" {
		t.Errorf("after l2 got %v", got)
	}
	// lastSeen absent → whole batch is new (rotation case).
	if got := newJournalLines(batch, "gone"); len(got) != len(batch) {
		t.Errorf("missing lastSeen should return whole batch, got %v", got)
	}
	// Empty lastSeen → whole batch (first poll).
	if got := newJournalLines(batch, ""); len(got) != len(batch) {
		t.Errorf("empty lastSeen should return whole batch, got %v", got)
	}
	// lastSeen is the final line → nothing new.
	if got := newJournalLines(batch, "l4"); len(got) != 0 {
		t.Errorf("expected no new lines, got %v", got)
	}
}

func TestValidJournalSince(t *testing.T) {
	for _, s := range []string{"", "1h", "2026-01-01", "2026-01-01 10:00:00", "-30 min"} {
		if err := validJournalSince(s); err != nil {
			t.Errorf("expected %q valid, got %v", s, err)
		}
	}
	for _, s := range []string{"$(id)", "a;b", "a|b", "`x`", "a&b", "a\nb"} {
		if err := validJournalSince(s); err == nil {
			t.Errorf("expected %q rejected", s)
		}
	}
}

// FL-023 — formatting + parsing helpers for the live table.

func TestParseFloat(t *testing.T) {
	v, err := parseFloat(" 1.50 ")
	if err != nil || v != 1.5 {
		t.Errorf("parseFloat(1.50)=%v err=%v", v, err)
	}
	for _, text := range []string{"notanumber", "NaN", "+Inf", "-inf"} {
		if v, err := parseFloat(text); err == nil {
			t.Errorf("parseFloat(%q) = %v, want an error", text, v)
		}
	}
}

func TestFormatHelpers(t *testing.T) {
	if formatPercent(12.345) != "12.3" {
		t.Errorf("formatPercent=%q", formatPercent(12.345))
	}
	if formatSwap(-1) != "-" {
		t.Errorf("formatSwap(-1)=%q want -", formatSwap(-1))
	}
	if formatSwap(5.0) != "5.0" {
		t.Errorf("formatSwap(5.0)=%q", formatSwap(5.0))
	}
	if formatLoad(0.5) != "0.50" {
		t.Errorf("formatLoad(0.5)=%q", formatLoad(0.5))
	}
}

// `fleet svc restart` and the like change a server, so the audit log has them,
// also when they failed.
func TestSvcActionsAreAudited(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		exit    int
		stderr  string
		err     error
		entry   string
		details string
	}{
		"done":        {entry: "service.restart"},
		"refused":     {exit: 1, stderr: "Access denied", entry: "service.restart.failed", details: "Access denied"},
		"unreachable": {err: errors.New("connection refused"), entry: "service.restart.failed", details: "connection refused"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var command string
			exec := func(server, cmd string) (proto.ExecResult, error) {
				command = server + ": " + cmd
				return proto.ExecResult{ExitCode: c.exit, Stderr: c.stderr}, c.err
			}
			var entries []string
			audit := func(action, target, details string) error {
				entries = append(entries, action+" "+target)
				if !strings.Contains(details, c.details) {
					t.Errorf("details = %q, want %q in it", details, c.details)
				}
				return nil
			}
			if err := controlUnit(exec, audit, "web-01", "restart", "nginx"); (err != nil) != (c.details != "") {
				t.Errorf("err = %v", err)
			}
			if command != "web-01: systemctl restart -- 'nginx'" {
				t.Errorf("ran %q", command)
			}
			if want := []string{c.entry + " web-01/nginx"}; !slices.Equal(entries, want) {
				t.Errorf("audit = %q, want %q", entries, want)
			}
		})
	}
}
