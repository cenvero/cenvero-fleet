// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tasks

import (
	"testing"

	"github.com/cenvero/fleet/internal/safetext"
)

// The output of a task comes from a server that may be hostile. It never makes the
// reader panic, and what people are shown of it is short and drives no terminal.
func FuzzRead(f *testing.F) {
	f.Add(0, 0, "fleet:manager=apt\nfleet:list\nInst nginx [1] (2 x)\nfleet:listed=0\n", "", 0)
	f.Add(1, 0, "fleet:install\n\x1b[2Jfleet:installed=100\nfleet:after\nfleet:end\n", "E: Could not get lock /x\n", 100)
	f.Add(3, 0, "fleet:du\n9223372036854775807\t/\n-5\t/var\n", "", 0)
	f.Add(2, 2, "fleet:mac=26.1\r\n", "\xff", -1)
	f.Add(5, 1, "fleet:error=root\n", "", 1)
	systems := []string{"linux", "windows", "darwin", "", "plan9"}
	f.Fuzz(func(t *testing.T, task, system int, stdout, stderr string, exit int) {
		all := Catalog()
		id, goos := all[uint(task)%uint(len(all))].ID, systems[uint(system)%uint(len(systems))]
		out := Output{Stdout: stdout, Stderr: stderr, ExitCode: exit}
		for _, params := range []map[string]string{nil, {"path": "/var", "unit": "nginx.service", "action": "restart", "what": "packages", "name": "nginx"}} {
			res := Read(id, goos, params, out)
			if safetext.Terminal(res.Summary, false) != res.Summary || len(res.Summary) > 2*maxText {
				t.Fatalf("%s on %q: summary %q", id, goos, res.Summary)
			}
			if safetext.Terminal(res.Details, true) != res.Details || len(res.Details) > maxDetails+100 {
				t.Fatalf("%s on %q: details %q", id, goos, res.Details)
			}
		}
		Installing(goos, stdout)
		InstallProgress(stdout)
		ReadBootID(stdout)
		ReadPackages(out)
		ReadService(out)
		ReadNeedsRestart(out)
		ReadStatus(out)
		if units, ok := ReadFailedServices(stdout); ok {
			for _, unit := range units {
				if !ValidUnit(unit) {
					t.Fatalf("a service is called %q", unit)
				}
			}
		}
	})
}
