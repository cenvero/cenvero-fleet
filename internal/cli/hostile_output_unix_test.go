// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/pkg/proto"
)

// Whatever a server answers, the tables and lines of a command do not drive the
// terminal with it.
func TestAnswersOfServersDoNotDriveTheTerminal(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"box": {}}, nil)
	const esc = "x\x1b[2K\u202ey"
	var lines []string
	for _, key := range []string{"LoadState", "ActiveState", "SubState", "UnitFileState", "Description", "ActiveEnterTimestamp", "MainPID",
		"HOSTNAME", "OS", "OSVERSION", "ARCH", "MEM", "DISKTOTAL", "DISKUSED", "IPS", "SERVICES", "DISK", "LOAD", "SWAP", "REBOOT", "EPOCH"} {
		lines = append(lines, key+"="+esc)
	}
	lines = append(lines, "# >>> fleet:"+esc+" >>>", "0 0 * * * "+esc, "# <<< fleet:"+esc+" <<<")
	entry := map[string]any{"name": esc, "path": "/" + esc, "type": "file", "size": 1, "server": esc, "description": esc, "active_state": esc, "line": esc, "text": esc, "message": esc}
	answer := map[string]any{"stdout": strings.Join(lines, "\n") + "\n", "path": "/" + esc, "entry": entry, "entries": []any{entry}, "lines": []any{entry}, "services": []any{entry},
		"rules": []string{esc}, "sha256": esc, "hostname": esc, "disk_path": esc}
	openAppHook = func(a *core.App) {
		a.ReverseRPCContext = func(context.Context, string, proto.Envelope) (proto.Envelope, error) {
			return proto.Envelope{Payload: answer}, nil
		}
	}
	printed := 0
	for _, command := range []string{"svc status box nginx", "svc restart box nginx", "doctor box", "health", "inventory", "inventory box", "top --once", "cron list box", "journal box", "server list", "server show box",
		"server metrics box", "service list box", "service logs box nginx", "logs box nginx", "port list box", "firewall status box", "fw status box", "file list box /", "file stat box /x", "file tail box /x",
		"alerts", "errors", "status", "jobs"} {
		res := runExecFleet(t, dir, strings.Fields(command)...)
		if strings.ContainsAny(res.stdout, "\x1b\u202e") {
			t.Errorf("%s: %q", command, res.stdout)
		}
		if strings.Contains(res.stdout, `\x1b[2K`) || strings.Contains(res.stdout, `\u001b[2K`) {
			printed++
		}
	}
	if printed < 5 {
		t.Errorf("only %d commands have shown an answer, so this looks at nothing", printed)
	}
}

// A playbook can be from anywhere. What is looked at before it runs, and what is
// said afterwards, shows it as it is.
func TestThePlanShowsAPlaybookAsItIs(t *testing.T) {
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"box": {}}, nil)
	file := writeLocalScript(t, "p.yaml", "name: \"Update\\e[1A\"\nsteps:\n  - name: \"Look\\e[2K\"\n    apply: \"one\\e[2K\\rtwo\"\n")
	for _, how := range []string{"--dry-run", "--at-once=1"} {
		res := runExecFleet(t, dir, "run", file, "box", how)
		if res.err != nil || strings.ContainsAny(res.stdout, "\x1b\r") || !strings.Contains(res.stdout, `Look\x1b[2K`) {
			t.Errorf("%s: %v %q", how, res.err, res.stdout)
		}
	}
}
