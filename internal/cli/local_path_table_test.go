// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Every flag and argument that takes text is in one of these tables, so that a new one
// that names a file of the controller's computer cannot be forgotten: a scoped token
// must not get at the controller's own files with it (see localLimits).

// notLocalFlags and notLocalArgs are no paths on the controller's computer, in
// whatever command they are.
var notLocalFlags = strings.Fields(`accept-new-host-key addr alias allow allow-secret at-once backend become-pass-secret
	become-user channel chunk-size cmd controller crypto db-backend db-dsn deny disk dsn env event expect-sha256 expires format
	grep group idempotency-key kind last limit lines listen listen-address load login-password login-user mode name new old on
	on-fail open operator-name passphrase paths policy remote-dir revert-cmd schedule search section secret server servers
	service service-name set severity shell since skip-tags start-at-task tags text ttl unit user value vault-pass-secret`)

var notLocalArgs = strings.Fields(`action alert-id archive archivePath command day|week|off deny|confirm dstServer:path from id
	id|name|secret index|url ip item key key=value localPort:targetHost:targetPort mode name on|off|status path patterns port
	port[/proto] remote remote-dir risky|command rule server serverA:path serverB:path slack|webhook srcServer:path stable|beta
	template to unit url value`)

const (
	// tokensNot: enforceToken refuses the whole command to every scoped token.
	tokensNot = "not for scoped tokens"
	// guarded: the command refuses the path. How it is called is in guardedCalls.
	guarded = "guarded"
)

var localPaths = map[string]string{
	"ansible add <folder>":              tokensNot,
	"ansible remove <folder>":           tokensNot,
	"ansible run --extra-vars":          "scopedAnsibleRequest looks at an @file",
	"ansible run --vault-password-file": "scopedAnsibleRequest",
	"ansible run <playbook.yml>":        "scopedAnsibleRequest",
	"automation set --file":             tokensNot,
	"backup --output":                   tokensNot,
	"backup schedule --folder":          tokensNot,
	"config backup --output":            tokensNot,
	"config import <file>":              tokensNot,
	"config restore <file>":             tokensNot,
	"cron list --group":                 "has no effect",
	"database shift --dsn-file":         tokensNot,
	"exec --script":                     guarded,
	"exec --secret-file":                guarded,
	"file download <local>":             guarded,
	"file edit --content":               guarded,
	"file edit --edits":                 guarded,
	"file upload <local>":               guarded,
	"filemanager <source>":              "a server, or Local; " + tokensNot,
	"files <source>":                    "a server, or Local; " + tokensNot,
	"init --db-dsn-file":                tokensNot,
	"init --init-config-dir":            tokensNot,
	"job run --script":                  tokensNot + ", but guarded for the web console",
	"logs --export":                     tokensNot + ", but guarded for the web console",
	"notify add --signing-secret-file":  tokensNot + ", but guarded for the web console",
	"playbook check <playbook.yaml>":    tokensNot,
	"playbook new --from":               "the name of a starter",
	"recover --db-dsn-file":             tokensNot,
	"recover --from-dir":                tokensNot,
	"run <playbook.yaml>":               tokensNot + ", but guarded for the web console",
	"secret set --value-file":           tokensNot,
	"server add --key":                  guarded,
	"server add --login-key":            guarded,
	"server bootstrap --agent-binary":   guarded,
	"server bootstrap --login-key":      guarded,
	"server remove --login-key":         guarded,
	"service add --log":                 "a path on the server",
	"service logs --export":             guarded,
	"skill agents --dir":                tokensNot,
	"skill claude --dir":                tokensNot,
	"skill codex --dir":                 tokensNot,
	"sync --from":                       "local or remote",
	"sync <local-dir>":                  guarded,
}

// guardedCalls use each guarded path; PATH stands for it.
var guardedCalls = map[string][]string{
	"exec --script":                   {"exec", "--script", "PATH", "srv-01"},
	"exec --secret-file":              {"exec", "--secret-file", "K=PATH", "srv-01", "true"},
	"file download <local>":           {"file", "download", "srv-01", "/tmp/x", "PATH"},
	"file edit --content":             {"file", "edit", "srv-01", "/tmp/x", "--content", "PATH", "--force"},
	"file edit --edits":               {"file", "edit", "srv-01", "/tmp/x", "--edits", "PATH"},
	"file upload <local>":             {"file", "upload", "srv-01", "PATH", "/tmp/x"},
	"server add --key":                {"server", "add", "new-01", "127.0.0.1", "--mode", "direct", "--no-agent", "--key", "PATH"},
	"server add --login-key":          {"server", "add", "new-01", "127.0.0.1", "--mode", "direct", "--yes", "--login-user", "root", "--login-key", "PATH"},
	"server bootstrap --agent-binary": {"server", "bootstrap", "srv-01", "--login-user", "root", "--agent-binary", "PATH"},
	"server bootstrap --login-key":    {"server", "bootstrap", "srv-01", "--login-user", "root", "--login-key", "PATH"},
	"server remove --login-key":       {"server", "remove", "srv-01", "--via-ssh", "--login-user", "root", "--login-key", "PATH"},
	"service logs --export":           {"service", "logs", "srv-01", "nginx", "--export", "PATH"},
	"sync <local-dir>":                {"sync", "srv-01", "PATH", "/tmp/x"},
}

func TestEveryLocalPathIsGuardedOrExplained(t *testing.T) {
	notFlag, notArg, seen := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, name := range notLocalFlags {
		notFlag[name] = true
	}
	for _, name := range notLocalArgs {
		notArg[strings.Replace(name, "risky|command", "risky command", 1)] = true
	}
	check := func(path, what string, known bool) {
		entry := path + " " + what
		seen[entry] = true
		why, listed := localPaths[entry]
		switch {
		case !listed && !known:
			t.Errorf("fleet %s is in none of the tables of this file. If it is a path on the controller's computer, it needs localLimits", entry)
		case strings.Contains(why, tokensNot):
			top, _, _ := strings.Cut(path, " ")
			if serverArgCommands[top] || scopedLocalCommands[top] || top == "inventory" {
				t.Errorf("fleet %s: a scoped token can run it", entry)
			}
		case why == guarded && guardedCalls[entry] == nil:
			t.Errorf("fleet %s: guardedCalls does not try it", entry)
		}
	}
	walkRunnable(executedRootCommand(t), func(c *cobra.Command) {
		path := commandSecurityPath(c)
		c.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
			switch f.Value.Type() {
			case "bool", "int", "duration", "count", "float64":
			default:
				check(path, "--"+f.Name, notFlag[f.Name])
			}
		})
		for _, arg := range parseUseArgs(c.Use, nil) {
			check(path, "<"+arg.Name+">", notArg[arg.Name])
		}
	})
	for entry := range localPaths {
		if !seen[entry] {
			t.Errorf("there is no fleet %s any more", entry)
		}
	}
}

func TestGuardedPathsRefuseTheControllersFiles(t *testing.T) {
	prevOperator := actingOperator
	t.Cleanup(func() { actingOperator = prevOperator })
	dir, fake := setupExecFanout(t, map[string]fakeExecBehavior{"srv-01": {}}, nil)
	// Without a scope of servers, as such a token cannot add any.
	tok, err := core.NewTokenStore(dir).Create(core.Token{Name: "agent", DestructiveAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_TOKEN", tok.ID)
	key := filepath.Join(dir, "keys", "id_ed25519")
	if _, err := os.Stat(key); err != nil {
		t.Fatal(err)
	}
	for entry, call := range guardedCalls {
		if localPaths[entry] != guarded {
			t.Errorf("%s is not in the table", entry)
		}
		args := make([]string, len(call))
		for i, arg := range call {
			args[i] = strings.Replace(arg, "PATH", key, 1)
		}
		before := fake.calls.Load()
		res := runExecFleet(t, dir, args...)
		if res.err == nil || !strings.Contains(res.err.Error(), "denied: a scoped token") {
			t.Errorf("fleet %s: %v", entry, res.err)
		}
		if n := fake.calls.Load() - before; n != 0 {
			t.Errorf("fleet %s: %d calls reached the server", entry, n)
		}
	}
}
