// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/webui"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// The web UI's Control view runs fleet commands as child processes of this
// same binary (see internal/webui/console.go). This file builds the command
// catalog the browser sees from the live Cobra tree, and the launcher that
// starts each run, so new commands appear in the UI with no extra wiring.

// webUnavailable lists commands the browser cannot drive, and why. They need
// a terminal (full-screen UIs, an interactive shell, $EDITOR), or they would
// set up, replace or remove the controller this UI is running from.
var webUnavailable = map[string]string{ // #nosec G101 -- command names and refusal reasons, not credentials
	"dashboard":      "it is a full-screen terminal UI. Run `fleet dashboard` in a terminal, or use the Fleet view here",
	"files":          "it is a full-screen terminal UI. Use the Files view here",
	"filemanager":    "it is a full-screen terminal UI. Use the Files view here",
	"filemanager ui": "this web UI is already running",
	"file ui":        "this web UI is already running",
	"console":        "this web console is already running",
	"console open":   "this web console is already open",
	"console stop":   "it would stop the console this page runs in. Run `fleet console stop` in a terminal",
	"console serve":  "this web console is already running",
	"ssh":            "it is an interactive shell. Open it from the Terminal tab",
	"config edit":    "it opens $EDITOR. Use `config set`, or run `fleet config edit` in a terminal",
	"daemon":         "it runs the daemon in the foreground. Use `start` / `stop` to run it in the background",
	"init":           "it sets up the controller this UI is already running from. Run it in a terminal",
	"recover":        "it re-attaches the controller this UI is running from. Run it in a terminal",
	"self-uninstall": "it removes the controller this UI is running from. Run it in a terminal",
	"helper restart": "it restarts the controller's background helper. Run it in a terminal",

	// The browser must never be able to read or plant the controller's keys,
	// tokens or secrets (see internal/webui/protect.go), nor loosen the
	// guardrails that hold unattended runs back. These commands do exactly
	// that, so they stay terminal-only even with the Control view on.
	"backup":              webCredentialReason,
	"config backup":       webCredentialReason,
	"config restore":      webCredentialReason,
	"config import":       webCredentialReason,
	"config export":       webCredentialReason,
	"config show":         "it prints the database DSN, which can carry a password. Run it in a terminal",
	"database show":       "it prints the database DSN, which can carry a password. Run it in a terminal",
	"database shift":      webCredentialReason,
	"token create":        webCredentialReason,
	"token revoke":        webCredentialReason,
	"secret set":          webCredentialReason,
	"secret rotate":       webCredentialReason,
	"secret rm":           webCredentialReason,
	"key rotate":          webCredentialReason,
	"key migrate":         webCredentialReason,
	"server enroll-token": "it mints a join secret for a reverse-mode agent. Run it in a terminal",
	"automation set":      "it stores a script that every new shell runs. Run it in a terminal",
	"automation rm":       "it changes the scripts every new shell runs. Run it in a terminal",
	"cmd-policy set":      webGuardrailReason,
	"policy set":          webGuardrailReason,
	"approve":             "approving a staged command is a decision for an operator at a terminal. Run `fleet approve` there",
	"adjust-init":         "it asks questions on the terminal. Run it in a terminal",
	"audit reseal":        "it accepts the audit log as it is now and clears any reported tampering, a decision for an operator at a terminal. Run `fleet audit reseal` there",
}

// webAllowed is the explicit list of commands the Control view runs. Anything
// else, including every command added to the CLI later, stays terminal-only
// until it is reviewed and listed here: a browser tab must never reach the
// controller's keys, tokens, stored secrets or enrolment secrets, and a block
// list misses whatever it does not name. Entries in webUnavailable keep their
// own reason; webAllowed must not name them.
var webAllowed = map[string]bool{
	// Servers and the fleet
	"server add": true, "server list": true, "server show": true, "server metrics": true,
	"server mode": true, "server reconnect": true, "server remove": true, "server bootstrap": true,
	"status": true, "inventory": true, "doctor": true, "drift": true, "drift capture": true,
	"tag": true, "template apply": true, "template list": true, "health": true, "top": true,
	"report": true, "errors": true, "version": true, "context": true, "ai": true, "skill list": true,
	// Alerts and notifications (`notify list`, `notify rm` and `notify test`
	// print stored webhook URLs, which carry credentials)
	"alerts": true, "alerts ack": true, "alerts suppress": true, "alerts unsuppress": true,
	"notify add": true,
	// Services and logs
	"service add": true, "service list": true, "service logs": true, "service restart": true,
	"service start": true, "service stop": true, "svc disable": true, "svc enable": true,
	"svc restart": true, "svc start": true, "svc status": true, "svc stop": true,
	"journal": true, "logs": true,
	// Commands, jobs and approvals
	"exec": true, "job logs": true, "job run": true, "job status": true, "job wait": true,
	"jobs": true, "run": true, "guard": true, "confirm": true, "revert": true,
	"cron add": true, "cron list": true, "cron rm": true, "tunnel": true,
	"automation get": true, "automation list": true,
	"approvals": true, "approvals list": true, "approvals reject": true,
	// Files
	"file cat": true, "file compress": true, "file copy": true, "file defaults set": true,
	"file defaults show": true, "file diff": true, "file download": true, "file edit": true,
	"file extract": true, "file list": true, "file mkdir": true, "file move": true, "file mv": true,
	"file rm": true, "file stat": true, "file tail": true, "file upload": true, "file view": true,
	"cp": true, "sync": true,
	// Security (names, prefixes and fingerprints only)
	"firewall add": true, "firewall disable": true, "firewall enable": true, "firewall status": true,
	"fw allow": true, "fw enable": true, "fw status": true,
	"port close": true, "port list": true, "port open": true,
	"key audit": true, "key export-pub": true, "key fingerprint": true,
	"token list": true, "secret list": true, "cmd-policy show": true, "policy show": true,
	"audit verify": true,
	// Agents, updates and the controller
	"agent update": true, "agent version": true, "update apply": true, "update channel": true,
	"update check": true, "update rollback": true, "sync-agent": true, "sync-agent auto": true,
	"start": true, "stop": true, "helper status": true, "console status": true,
	"config agent-port": true, "config set": true, "config validate": true,
}

// webNotAllowedReason is shown for a command that is not on webAllowed.
const webNotAllowedReason = "the web console runs only the commands on its list, and this one is not on it. Run it in a terminal"

// webTerminalOnlyFlag is the agent-lockout override: never offered to, or
// accepted from, the browser.
const webTerminalOnlyFlag = "force-i-have-console"

// webRefusedFlags are flags of otherwise allowed commands that the browser is
// never offered and the launcher refuses, with the reason.
var webRefusedFlags = map[string]map[string]string{
	// The secret's value goes into the remote command's environment, where the
	// command can print it back past the redaction.
	"exec": {"secret": "--secret puts a stored secret where the command can print it, and stored secrets never reach the browser. Run it in a terminal"},
	// The generated script carries a reverse-mode server's enrolment secret.
	"server bootstrap": {"print-script": "--print-script prints the server's enrolment secret, which never reaches the browser. Run it in a terminal"},
	"update apply":     {"allow-unsigned": "--allow-unsigned turns off the release signature check, a decision for an operator at a terminal"},
	// --show-secret prints a reverse-mode server's pending enrolment secret.
	"server show": {"show-secret": "--show-secret prints the server's enrolment secret, which never reaches the browser. Run it in a terminal"},
	"server list": {"show-secret": "--show-secret prints pending enrolment secrets, which never reach the browser. Run it in a terminal"},
}

// webConfirmedYes are commands that ask on a terminal and need --yes when
// run without one. The browser has already asked (they are destructive, so
// the page confirms before it starts them), so the launcher adds --yes when
// the command has that flag.
var webConfirmedYes = map[string]bool{"update apply": true}

const (
	webCredentialReason = "it reads or writes the controller's keys, tokens or secrets, which a browser tab must never reach. Run it in a terminal" // #nosec G101 -- a refusal message, not a credential
	webGuardrailReason  = "it changes the guardrails that hold commands back, so it stays with an operator at a terminal"
)

// webDestructiveLeaves are command names that change or remove things in a
// way worth a confirmation click in the browser.
var webDestructiveLeaves = map[string]bool{
	"remove": true, "rm": true, "revoke": true, "rollback": true, "restore": true, "import": true,
	"disable": true, "stop": true, "rotate": true, "shift": true, "reject": true, "revert": true,
	"close": true, "approve": true, "move": true,
}

var webDestructivePaths = map[string]bool{
	"agent update": true, "update apply": true, "server mode": true, "firewall enable": true,
	"fw enable": true, "sync-agent": true, "key rotate": true, "restart": true, "service restart": true,
	"svc restart": true, "guard": true, "cmd-policy set": true, "policy set": true, "database shift": true,
}

// webStdinCommands read their main input from stdin when no flag supplies it.
var webStdinCommands = map[string]bool{"secret set": true, "automation set": true,
	// The SSH login password travels on stdin (--login-password-stdin).
	"server add": true, "server remove": true}

// webArgOnlyByStdin are flags whose value the browser must send on stdin
// instead (the run's arguments are a child process's command line, which
// every user on the machine can read).
var webArgOnlyByStdin = map[string]string{"login-password": "login-password-stdin"}

// webConsoleCatalog walks the command tree and describes every runnable,
// visible command for the browser.
func webConsoleCatalog(root *cobra.Command) []webui.CommandSpec {
	var out []webui.CommandSpec
	var walk func(c *cobra.Command, path []string)
	walk = func(c *cobra.Command, path []string) {
		for _, sub := range c.Commands() {
			if sub.Hidden || sub.Deprecated != "" {
				continue
			}
			// Cobra's own help and completion commands (added at run time)
			// mean nothing in a browser; the UI has its own help and the
			// autocomplete command covers shells.
			if len(path) == 0 && (sub.Name() == "help" || sub.Name() == "completion") {
				continue
			}
			p := append(append([]string(nil), path...), sub.Name())
			if sub.Runnable() {
				out = append(out, webCommandSpec(sub, p))
			}
			walk(sub, p)
		}
	}
	walk(root, nil)
	return out
}

func webCommandSpec(c *cobra.Command, path []string) webui.CommandSpec {
	key := strings.Join(path, " ")
	spec := webui.CommandSpec{
		Path:        path,
		Use:         c.Use,
		Short:       c.Short,
		Long:        c.Long,
		Example:     c.Example,
		Args:        parseUseArgs(c.Use, path),
		Flags:       []webui.CommandFlag{},
		Destructive: webDestructiveLeaves[path[len(path)-1]] || webDestructivePaths[key],
		Mutating:    webCommandMutates(key),
		Stdin:       webStdinCommands[key],
		Unavailable: webUnavailable[key],
	}
	if spec.Unavailable == "" && !webAllowed[key] {
		spec.Unavailable = webNotAllowedReason
	}
	c.LocalFlags().VisitAll(func(f *pflag.Flag) {
		if f.Hidden || f.Deprecated != "" || f.Name == "help" || f.Name == "token" || f.Name == "config-dir" || f.Name == webTerminalOnlyFlag {
			return
		}
		if _, refused := webRefusedFlags[key][f.Name]; refused {
			return
		}
		required := false
		if v, ok := f.Annotations[cobra.BashCompOneRequiredFlag]; ok && len(v) > 0 && v[0] == "true" {
			required = true
		}
		def := f.DefValue
		if def == "[]" || (f.Value.Type() == "bool" && def == "false") {
			def = ""
		}
		spec.Flags = append(spec.Flags, webui.CommandFlag{
			Name: f.Name, Shorthand: f.Shorthand, Type: f.Value.Type(), Default: def, Usage: f.Usage,
			Required: required, Sensitive: webui.IsSensitiveFlag(f.Name),
		})
	})
	return spec
}

// parseUseArgs turns a usage line ("exec <server> <command>", "tag [<server>
// [key=value...]]", "auto [on|off|status]") into positional argument fields.
// Flag syntax in the usage line ("--unit <name>", "[--all | --group EXPR]") is
// skipped, because flags get their own fields. For alternative forms
// ("a | b") only the first is used; an "extra arguments" box in the UI covers
// the rest.
func parseUseArgs(use string, path []string) []webui.CommandArg {
	fields := splitUseTokens(use)
	if len(fields) <= 1 {
		return []webui.CommandArg{}
	}
	var args []webui.CommandArg
	skipValue := false
	for _, tok := range fields[1:] {
		if tok == "|" {
			break // an alternative form follows
		}
		if skipValue {
			skipValue = false
			// "--unit <name>", "--group EXPR", "--paths /etc/a,/etc/b": the
			// token after a flag is its value, not a positional argument.
			if !strings.HasPrefix(tok, "-") && !strings.HasPrefix(tok, "[") {
				continue
			}
		}
		if strings.HasPrefix(tok, "-") {
			skipValue = true // "--unit <name>": the next token is the flag's value
			continue
		}
		required := true
		inner := tok
		if strings.HasPrefix(tok, "[") && strings.HasSuffix(tok, "]") {
			required = false
			inner = strings.TrimSpace(tok[1 : len(tok)-1])
			if strings.Contains(inner, "flags") {
				continue // "[scope flags]": described by the flag fields
			}
			// "[--all|<server>]": keep the first alternative that is not a
			// flag. "[on|off|status]" (no flags) stays one field with choices.
			if strings.Contains(inner, "-") || strings.Contains(inner, "<") {
				alt := ""
				for _, part := range strings.Split(inner, "|") {
					part = strings.TrimSpace(part)
					if part != "" && !strings.HasPrefix(part, "-") {
						alt = part
						break
					}
				}
				if alt == "" {
					continue // a group of flags only
				}
				inner = alt
			}
			// "[<server> [key=value...]]": a nested optional group.
			if strings.ContainsAny(inner, "<[") {
				if sub := splitUseTokens("x " + inner); len(sub) > 2 {
					for _, a := range parseUseArgs("x "+inner, path) {
						a.Required = false
						args = append(args, a)
					}
					continue
				}
			}
		}
		variadic := false
		if strings.HasSuffix(inner, "...") {
			variadic = true
			inner = strings.TrimSuffix(inner, "...")
		}
		name := inner
		if strings.HasPrefix(name, "<") && strings.HasSuffix(name, ">") && strings.Count(name, "<") == 1 {
			name = name[1 : len(name)-1]
		} else {
			name = strings.NewReplacer("<", "", ">", "").Replace(name)
		}
		if strings.HasSuffix(name, "...") {
			variadic = true
			name = strings.TrimSuffix(name, "...")
		}
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		arg := webui.CommandArg{Name: name, Required: required, Variadic: variadic}
		if strings.Contains(name, "|") && !strings.Contains(name, " ") {
			arg.Suggest = strings.Split(name, "|")
		}
		lower := strings.ToLower(name)
		if strings.Contains(lower, "server") || (lower == "name" && len(path) > 0 && path[0] == "server") {
			arg.Server = true
		}
		args = append(args, arg)
		if variadic {
			break
		}
	}
	if args == nil {
		args = []webui.CommandArg{}
	}
	return args
}

// splitUseTokens splits a usage line on spaces, keeping bracketed groups
// ("[--all | --group EXPR]", "<risky command...>") together.
func splitUseTokens(use string) []string {
	var out []string
	var cur strings.Builder
	depth := 0
	for _, r := range use {
		switch r {
		case '[', '<':
			depth++
		case ']', '>':
			if depth > 0 {
				depth--
			}
		}
		if r == ' ' && depth == 0 {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteRune(r)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// webConsoleLauncher starts each browser run as `<this binary> --config-dir=<dir>
// <path...> <args...>`, with the RBAC token this UI was launched with. Before
// starting it, it checks that Cobra resolves the arguments to exactly the
// command the operator picked, so a run can never route into a different
// command: neither an unavailable one, nor a subcommand named in the arguments
// (which would also be audited and confirmed as the wrong command).
func webConsoleLauncher(root *cobra.Command, configDir, tokenID string, catalog []webui.CommandSpec) webui.CommandLauncher {
	available := map[string]bool{}
	for _, spec := range catalog {
		if spec.Unavailable == "" {
			available[strings.Join(spec.Path, " ")] = true
		}
	}
	return func(ctx context.Context, path, args []string) (*exec.Cmd, error) {
		requested := strings.Join(path, " ")
		if !available[requested] || !webAllowed[requested] {
			return nil, fmt.Errorf("fleet %s cannot run from the web UI", requested)
		}
		for _, a := range args {
			if a == "--"+webTerminalOnlyFlag || strings.HasPrefix(a, "--"+webTerminalOnlyFlag+"=") {
				return nil, fmt.Errorf("--%s cannot be used from the web UI: it is for a person at the server's console, in a terminal", webTerminalOnlyFlag)
			}
			for flag, viaStdin := range webArgOnlyByStdin {
				if a == "--"+flag || strings.HasPrefix(a, "--"+flag+"=") {
					return nil, fmt.Errorf("--%s cannot be passed from the web UI, where it would show in the process list; send it with --%s", flag, viaStdin)
				}
			}
		}
		if requested == "server add" && webAddsReverseServer(args) {
			return nil, errors.New("a reverse-mode server is added in a terminal (`fleet server add <name> --mode reverse`): it prints a one-time join secret, which the web UI does not keep in its run history")
		}
		argv := append(append([]string(nil), path...), args...)
		target, _, err := root.Find(argv)
		if err != nil {
			return nil, err
		}
		resolved := strings.TrimSpace(strings.TrimPrefix(target.CommandPath(), root.Name()))
		if resolved != requested {
			return nil, fmt.Errorf("these arguments would run `fleet %s`, not `fleet %s`; pick fleet %s from the list instead", resolved, requested, resolved)
		}
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("locate the fleet binary: %w", err)
		}
		if configDir == "" {
			return nil, errors.New("the controller config dir is unknown")
		}
		dir := webChildDir(configDir)
		if err := webVetRun(configDir, dir, requested, argv); err != nil {
			return nil, err
		}
		if webConfirmedYes[requested] && webCommandHasFlag(requested, "yes") && !webArgsSetFlag(args, "yes") {
			argv = append(append(append([]string(nil), path...), "--yes"), args...)
		}
		// --config-dir goes first, before the command path. Placed after the
		// operator's arguments, a trailing value-taking flag ("--format") would
		// swallow it as its value and the child would fall back to another
		// controller. FLEET_CONFIG_DIR pins the same directory as a backstop.
		full := append([]string{"--config-dir=" + configDir}, argv...)
		cmd := exec.CommandContext(ctx, exe, full...) // #nosec G204 -- this binary, args checked above
		cmd.Env = webChildEnv(os.Environ(), tokenID, configDir)
		if webLocalPathCommands[requested] {
			// The child refuses local paths that reach the controller's own
			// files (see refuseScopedProtectedPath), token or not.
			cmd.Env = append(cmd.Env, webConsoleRunEnv+"=1")
		}
		// Relative paths and an omitted local destination resolve in the
		// operator's home, never in the controller's config dir.
		cmd.Dir = dir
		return cmd, nil
	}
}

// webLocalPathCommands read or write a controller-local path the operator
// names. Run from the browser, their children apply the protected-location
// guard whatever the token (FND-0556, FND-0557).
var webLocalPathCommands = map[string]bool{
	"file upload": true, "file download": true, "file edit": true, "sync": true, "service logs": true,
}

// webChildDir is the working directory of a browser-started child: the
// operator's home, or the temp dir when there is none. Never the config dir,
// where a download with no local path would land on the controller's own
// files.
func webChildDir(configDir string) string {
	candidates := []string{}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, home)
	}
	candidates = append(candidates, os.TempDir())
	for _, dir := range candidates {
		abs, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		if info, err := os.Stat(abs); err != nil || !info.IsDir() {
			continue
		}
		if pathWithin(configDir, abs) {
			continue
		}
		return abs
	}
	return os.TempDir()
}

// webVetRun checks the arguments of an allowed command for the parts the
// browser must not use: flags that print a secret or loosen a guardrail,
// output that would carry a pending enrolment secret, and controller-local
// paths that commands without their own guard would read or write. The
// arguments are parsed on a fresh command tree (never the running one), the
// way the child will parse them; dir is the child's working directory.
func webVetRun(configDir, dir, requested string, argv []string) error {
	fresh := NewRootCommand()
	target, rest, err := fresh.Find(argv)
	if err != nil {
		return err
	}
	if err := target.ParseFlags(rest); err != nil {
		// The child parses the same arguments the same way before it does
		// anything, so it fails with this error itself (and says so in the
		// run's output).
		return nil
	}
	fl := target.Flags()
	for name, reason := range webRefusedFlags[requested] {
		if f := fl.Lookup(name); f != nil && f.Changed {
			return fmt.Errorf("fleet %s --%s cannot run from the web UI: %s", requested, name, reason)
		}
	}
	if requested == "server add" {
		// A reverse-mode add prints a one-time join secret. Without --mode the
		// controller's default transport mode decides, which may be reverse.
		mode := ""
		if f := fl.Lookup("mode"); f != nil && f.Changed {
			mode = f.Value.String()
		} else {
			mode = webDefaultServerMode(configDir)
		}
		if !strings.EqualFold(strings.TrimSpace(mode), "direct") {
			return errors.New("a reverse-mode server is added in a terminal (`fleet server add <name> --mode reverse`): it prints a one-time join secret, which the web UI does not keep in its run history; from here, add a direct-mode server with --mode direct")
		}
	}
	pos := fl.Args()
	localPath := func(p string) string {
		if p == "" || filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(dir, p)
	}
	var local []string
	switch requested {
	case "run":
		if len(pos) > 0 {
			local = append(local, localPath(pos[0]))
		}
	case "logs":
		if v, _ := fl.GetString("export"); v != "" {
			local = append(local, localPath(v))
		}
	case "server bootstrap":
		if v, _ := fl.GetString("agent-binary"); v != "" {
			local = append(local, localPath(v))
		}
	case "server list", "server show", "server reconnect":
		if requested == "server list" {
			if format, _ := fl.GetString("format"); strings.EqualFold(strings.TrimSpace(format), "table") {
				return nil // the table has no enrolment secret
			}
		}
		return webRefusePendingEnrolment(configDir, requested, pos)
	}
	if len(local) == 0 {
		return nil
	}
	app, err := openApp(configDir)
	if err != nil {
		return err
	}
	defer app.Close()
	for _, p := range local {
		if err := checkProtectedLocalPath(app, p, false); err != nil {
			return fmt.Errorf("fleet %s cannot use %s from the web UI: %w", requested, p, err)
		}
	}
	return nil
}

// webDefaultServerMode is the transport mode `server add` uses without
// --mode: the controller's default_transport_mode, or "" (treated as not
// direct) when the config cannot be read or names none.
func webDefaultServerMode(configDir string) string {
	cfg, err := core.LoadConfig(core.ConfigPath(configDir))
	if err != nil {
		return ""
	}
	return string(cfg.DefaultMode)
}

// webCommandHasFlag reports whether the command at requested has a flag
// called name in this build.
func webCommandHasFlag(requested, name string) bool {
	target, _, err := NewRootCommand().Find(strings.Fields(requested))
	return err == nil && target.Flags().Lookup(name) != nil
}

// webArgsSetFlag reports whether args set --name before any "--".
func webArgsSetFlag(args []string, name string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "--"+name || strings.HasPrefix(a, "--"+name+"=") {
			return true
		}
	}
	return false
}

// webRefusePendingEnrolment refuses a server listing, show or reconnect whose
// JSON output would carry a reverse-mode server's pending enrolment secret
// (without a scoped token the CLI prints it).
func webRefusePendingEnrolment(configDir, requested string, pos []string) error {
	app, err := openApp(configDir)
	if err != nil {
		return err
	}
	defer app.Close()
	var records []core.ServerRecord
	if requested == "server list" {
		records, _, err = app.ListServerRecords()
		if err != nil {
			return err
		}
	} else if len(pos) > 0 {
		rec, err := app.GetServer(pos[0])
		if err != nil {
			return nil // the child reports the unknown server
		}
		records = append(records, rec)
	}
	for _, rec := range records {
		if rec.EnrollSecret != "" {
			return fmt.Errorf("fleet %s cannot run from the web UI while %s has a pending enrolment secret, which it would print; run it in a terminal (or `fleet server list` as a table)", requested, rec.Name)
		}
	}
	return nil
}

// webChildEnv is the parent's environment with the token pinned to the one
// this UI was launched with (or removed), the config dir pinned to this UI's,
// and colour/pager output turned off for a non-terminal.
func webChildEnv(parent []string, tokenID, configDir string) []string {
	env := make([]string, 0, len(parent)+6)
	for _, kv := range parent {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "FLEET_TOKEN", "FLEET_CONFIG_DIR", "NO_COLOR", "TERM", "CLICOLOR", "CLICOLOR_FORCE", "FORCE_COLOR", "PAGER":
			continue
		}
		env = append(env, kv)
	}
	if tokenID != "" {
		env = append(env, "FLEET_TOKEN="+tokenID)
	}
	return append(env, "FLEET_CONFIG_DIR="+configDir, "NO_COLOR=1", "CLICOLOR=0", "TERM=dumb", "PAGER=cat")
}

// webTerminalLauncher starts a browser terminal session as `<this binary>
// --config-dir=<dir> ssh -- <server>`, with the token this UI was launched with,
// so the session is exactly `fleet ssh` (RBAC, the command-policy refusal,
// host-key pinning and audit included). The web UI has already checked that
// the server exists; "--" keeps the name from ever being read as a flag.
func webTerminalLauncher(configDir, tokenID string) webui.TerminalLauncher {
	return func(ctx context.Context, server string) (*exec.Cmd, error) {
		if server == "" || strings.HasPrefix(server, "-") || strings.ContainsAny(server, "\x00\n\r") {
			return nil, errors.New("invalid server name")
		}
		if configDir == "" {
			return nil, errors.New("the controller config dir is unknown")
		}
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("locate the fleet binary: %w", err)
		}
		cmd := exec.CommandContext(ctx, exe, "--config-dir="+configDir, "ssh", "--", server) // #nosec G204 -- this binary; server checked against the server list
		cmd.Env = webTerminalEnv(os.Environ(), tokenID, configDir)
		cmd.Dir = webChildDir(configDir)
		return cmd, nil
	}
}

// webTerminalEnv is the parent's environment with the token and config dir
// pinned (the token removed when this UI has none) and a colour-capable
// terminal type, as a real terminal would have.
func webTerminalEnv(parent []string, tokenID, configDir string) []string {
	env := make([]string, 0, len(parent)+5)
	for _, kv := range parent {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "FLEET_TOKEN", "FLEET_CONFIG_DIR", "NO_COLOR", "TERM", "COLORTERM", "CLICOLOR", "CLICOLOR_FORCE", "FORCE_COLOR":
			continue
		}
		env = append(env, kv)
	}
	if tokenID != "" {
		env = append(env, "FLEET_TOKEN="+tokenID)
	}
	return append(env, "FLEET_CONFIG_DIR="+configDir, "TERM=xterm-256color", "COLORTERM=truecolor")
}

// webCommandMutates is the RBAC classification of a command path with no
// arguments; an unclassified command counts as mutating.
func webCommandMutates(key string) bool {
	mutating, known := core.ClassifyCommandMutation(key, nil)
	return mutating || !known
}

// webAddsReverseServer reports whether server add arguments ask for a
// reverse-mode (or per-node) server, whose add prints a join secret.
func webAddsReverseServer(args []string) bool {
	for i, a := range args {
		v := ""
		switch {
		case strings.HasPrefix(a, "--mode="):
			v = strings.TrimPrefix(a, "--mode=")
		case a == "--mode" && i+1 < len(args):
			v = args[i+1]
		default:
			continue
		}
		if m := strings.ToLower(strings.TrimSpace(v)); m != "direct" {
			return true
		}
	}
	return false
}
