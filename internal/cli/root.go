// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/tui"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/userpath"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/internal/webui"
	"github.com/cenvero/fleet/pkg/proto"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// actingOperator is the audit-attribution label for the verified --token, set by
// enforceToken AFTER the token is loaded and its name validated. openApp applies
// it to every App it opens so audited actions are attributed to the token. It is
// process-scoped (the CLI runs one command per process) and is never read from or
// written to the environment, which would be forgeable.
var actingOperator string

// validateTokenName rejects a token name that is empty or contains characters
// that must not reach the audit log.
func validateTokenName(name string) error { return core.ValidateTokenName(name) }

// titleAction capitalizes the fixed ASCII action names used in command help.
func titleAction(action string) string {
	if action == "" {
		return ""
	}
	return strings.ToUpper(action[:1]) + action[1:]
}

func NewRootCommand() *cobra.Command {
	var configDir string
	var tokenID string

	// preRun is the gate every command passes before it runs (init check,
	// command policy, RBAC token).
	preRun := func(cmd *cobra.Command, _ []string) error {
		// Flags and arguments have been validated by now, so any error from
		// here on is a runtime failure (a server that doesn't exist, a
		// refused connection): report it without dumping the usage block.
		cmd.SilenceUsage = true
		// A wrapper, a sudo rule or the web console pins --config-dir and the
		// token ahead of the command; a later copy must not override them.
		if err := checkPinnedGlobalFlags(cmd, invocationArgs()); err != nil {
			return err
		}
		configDir = core.ResolveConfigDir(configDir)
		// Commands that are always allowed before init
		switch cmd.Name() {
		case "init", "help", "report", "version", "self-uninstall", "completion", "fleet",
			"check", "apply", "rollback", "channel",
			"backup", "recover", "adjust-init",
			// context/ai/skill describe the CLI and install agent integrations;
			// they never touch controller state, so they must work pre-init.
			"context", "ai", "skill",
			// shell helpers + local-store commands operate on local files only
			// (config dir + shell rc), so they work before init.
			"automation", "shell-init", "autocomplete",
			// `token` (bare) only touches tokens.json in the config dir, so it
			// works before full init (FL-030).
			"token",
			// `secret` only touches secrets.json in the config dir (local store,
			// no server needed), so it works before full init (FL-004).
			"secret",
			"jobs", "cmd-policy", "approvals", "approve":
			return enforceToken(cmd, configDir, tokenID)
		}
		if cmd.HasParent() {
			switch cmd.Parent().Name() {
			// Truly-local helpers (cobra built-ins / CLI self-description) that
			// never touch controller state — safe to short-circuit.
			case "help", "completion":
				return nil
			// Skill targets write integration files unless --print is used. Classify
			// the leaf conservatively and enforce the token gate.
			case "skill":
				return enforceToken(cmd, configDir, tokenID)
			// Subcommands of these parents WRITE local controller state —
			// tokens.json, secrets.json, automations/ (+ the shell rc that
			// shell-init eval()s), and the controller/agent binaries. They MUST be
			// token-enforced (reject unknown/revoked/scoped tokens + record the
			// operator), never bypassed: otherwise a scoped or revoked token could
			// plant a shell-init automation script (RC injection → admin code
			// execution) or trigger a fleet-wide update. enforceToken returns
			// before the init check, so the pre-init local behavior these commands
			// rely on is preserved.
			case "token", "secret", "automation", "autocomplete", "update":
				return enforceToken(cmd, configDir, tokenID)
			// `fleet app` says itself, as JSON, that fleet is not set up yet.
			case "app":
				return enforceToken(cmd, configDir, tokenID)
			}
		}
		if !core.IsInitialized(configDir) {
			// A backup is what is left when the computer is lost, so it can be
			// restored where fleet was never set up. Over a configuration that is
			// there, everything below counts as for any other command.
			if cmd.Name() == "restore" && cmd.HasParent() && cmd.Parent().Name() == "config" {
				return enforceToken(cmd, configDir, tokenID)
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "Fleet is not initialized yet.\n")
			fmt.Fprintf(cmd.ErrOrStderr(), "Run 'fleet init' first to set up the controller, or 'fleet config restore <file>' if you have a backup.\n")
			os.Exit(1)
		}
		// Notices (an update is available, a config migration is pending, a
		// background task failed) are no longer printed before every command,
		// where they got in the way of `fleet ssh`, `fleet exec` and scripts
		// parsing their output. `fleet errors` lists them; bare `fleet` and
		// `fleet status` say how many there are (see core.CollectNotices).
		if cfg, err := core.LoadConfigShared(core.ConfigPath(configDir)); err == nil {
			// Stamp last-seen version so 'fleet recover' can detect mismatches.
			core.StampLastSeenVersion(core.ConfigPath(configDir), cfg)
		}
		// Apply the cmd-policy deny/confirm gate to command paths that run an
		// arbitrary operator-supplied command but are NOT `fleet exec` and so do
		// not carry exec's own preflight: `guard` and `cron add`. (`job run` is
		// gated in jobs.go where it assembles the command; `exec` gates itself.)
		// This runs for every invocation, with or without a token, mirroring how
		// exec always consults the policy.
		if err := enforceCommandPolicyForLeaf(cmd, configDir); err != nil {
			return err
		}
		// FL-030: controller-side RBAC enforcement. After the init check (so a
		// scoped token can resolve servers/groups), if a token is presented,
		// load it and authorize this invocation against its scope.
		return enforceToken(cmd, configDir, tokenID)
	}

	root := &cobra.Command{
		Use:   "fleet",
		Short: "Cenvero Fleet controller",
		Long:  "Cenvero Fleet is a self-hosted, decentralized fleet management platform.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !core.IsInitialized(configDir) {
				fmt.Fprintln(cmd.OutOrStdout(), "Welcome to Cenvero Fleet.")
				fmt.Fprintln(cmd.OutOrStdout())
				fmt.Fprintln(cmd.OutOrStdout(), "Fleet is not initialized yet. Run the setup wizard first:")
				fmt.Fprintln(cmd.OutOrStdout())
				fmt.Fprintln(cmd.OutOrStdout(), "  fleet init")
				fmt.Fprintln(cmd.OutOrStdout())
				fmt.Fprintln(cmd.OutOrStdout(), "To report an issue: fleet report")
				return nil
			}
			if err := cmd.Help(); err != nil {
				return err
			}
			// Bare `fleet` is where an operator looks around, so it lists what
			// needs attention in full. Under a token it gives only the count:
			// the list names servers fleet-wide, which `fleet errors` (denied
			// to scoped tokens) guards.
			if resolveTokenID(cmd) != "" {
				printNoticeSummary(cmd, configDir)
				return nil
			}
			if notices := core.CollectNotices(configDir); len(notices) > 0 {
				fmt.Fprintln(cmd.OutOrStdout())
				writeNotices(cmd.OutOrStdout(), notices)
			}
			return nil
		},
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if err := preRun(cmd, args); err != nil {
				return err
			}
			if helperMustStopFor[commandSecurityPath(cmd)] {
				return withoutHelper(cmd, configDir)
			}
			ensureHelper(cmd, configDir, tokenID)
			followToken(cmd, configDir)
			return nil
		},
		// Runs only after a command's RunE succeeded (cobra skips it on error).
		PersistentPostRunE: func(cmd *cobra.Command, _ []string) error {
			notifyDestructiveOperation(cmd, configDir)
			return nil
		},
	}

	root.Version = version.Version
	root.PersistentFlags().StringVar(&configDir, "config-dir", "", "configuration directory")
	root.PersistentFlags().StringVar(&tokenID, "token", "", "scoped RBAC token id; falls back to FLEET_TOKEN")
	root.SetVersionTemplate("Cenvero Fleet {{.Version}}\n")

	root.AddCommand(newInitCommand(&configDir))
	root.AddCommand(newStatusCommand(&configDir))
	root.AddCommand(newErrorsCommand(&configDir))
	root.AddCommand(newConsoleCommand(&configDir))
	root.AddCommand(newAppCommand(&configDir))
	root.AddCommand(newLifecycleCommand("start", &configDir))
	root.AddCommand(newLifecycleCommand("stop", &configDir))
	root.AddCommand(newLifecycleCommand("daemon", &configDir))
	root.AddCommand(newDashboardCommand(&configDir))
	root.AddCommand(newFilesCommand(&configDir))
	root.AddCommand(newFileManagerCommand(&configDir))
	root.AddCommand(newServerCommand(&configDir))
	root.AddCommand(newServiceCommand(&configDir))
	root.AddCommand(newFileCommand(&configDir))
	root.AddCommand(newSyncCommand(&configDir))
	root.AddCommand(newLogsCommand(&configDir))
	root.AddCommand(newExecCommand(&configDir))
	root.AddCommand(newSSHCommand(&configDir))
	root.AddCommand(newTunnelCommand(&configDir))
	root.AddCommand(newPortCommand(&configDir))
	root.AddCommand(newFirewallCommand(&configDir))
	root.AddCommand(newAlertsCommand(&configDir))
	root.AddCommand(newDatabaseCommand(&configDir))
	root.AddCommand(newConfigCommand(&configDir))
	root.AddCommand(newTemplateCommand(&configDir))
	root.AddCommand(newKeyCommand(&configDir))
	root.AddCommand(newUpdateCommand(&configDir))
	root.AddCommand(newSyncAgentCommand(&configDir))
	root.AddCommand(newBackupCommand(&configDir))
	root.AddCommand(newRecoverCommand(&configDir))
	root.AddCommand(newAdjustInitCommand(&configDir))
	root.AddCommand(newSelfUninstallCommand(&configDir))
	root.AddCommand(newReportCommand())
	root.AddCommand(newVersionCommand())
	root.AddCommand(newContextCommand())
	root.AddCommand(newAutomationCommand(&configDir))
	root.AddCommand(newShellInitCommand())
	root.AddCommand(newAutocompleteCommand())
	root.AddCommand(newTagCommand(&configDir))
	root.AddCommand(newTokenCommand(&configDir))
	root.AddCommand(newSecretCommand(&configDir))
	root.AddCommand(newInventoryCommand(&configDir))
	root.AddCommand(newServiceStatusCommand(&configDir))
	root.AddCommand(newJournalCommand(&configDir))
	root.AddCommand(newTopCommand(&configDir))
	root.AddCommand(newCpCommand(&configDir))
	root.AddCommand(newNotifyCommand(&configDir))
	root.AddCommand(newCronCommand(&configDir))
	root.AddCommand(newDriftCommand(&configDir))
	root.AddCommand(newPolicyCommand(&configDir))
	agentCmd := &cobra.Command{Use: "agent", Short: "Manage fleet agents (version, consistency)"}
	agentCmd.AddCommand(newAgentVersionCommand(&configDir))
	agentCmd.AddCommand(newAgentUpdateCommand(&configDir))
	root.AddCommand(agentCmd)
	root.AddCommand(newRunCommand(&configDir))
	root.AddCommand(newPlaybookCommand(&configDir))
	root.AddCommand(newAnsibleCommand(&configDir))
	root.AddCommand(newGuardCommand(&configDir))
	root.AddCommand(newConfirmCommand(&configDir))
	root.AddCommand(newRevertCommand(&configDir))
	root.AddCommand(newDoctorCommand(&configDir))
	root.AddCommand(newJobCommand(&configDir))
	root.AddCommand(newJobsListCommand(&configDir))
	root.AddCommand(newHelperCommand(&configDir))
	root.AddCommand(newHelperRunCommand(&configDir))
	root.AddCommand(newCmdPolicyCommand(&configDir))
	root.AddCommand(newHealthCommand(&configDir))
	root.AddCommand(newFirewallSafeCommand(&configDir))
	root.AddCommand(newApprovalsCommand(&configDir))
	root.AddCommand(newApproveCommand(&configDir))
	root.AddCommand(newAuditCommand(&configDir))
	root.AddCommand(newAICommand())
	root.AddCommand(newSkillCommand(&configDir))
	installUnknownSubcommandCheck(root)
	installClosedStdoutCheck(root)
	cleanErrors(root)
	return root
}

// helperMustStopFor lists the commands that replace or remove the controller's
// binary, config dir or database and so must not run while the background
// helper does: it would keep running the old binary, or keep writing into a
// directory being removed or a database being left behind. (`config restore`
// takes the helper's lock itself.)
var helperMustStopFor = map[string]bool{
	"self-uninstall": true, "recover": true, "update apply": true, "update rollback": true,
	"database shift": true,
}

// withoutHelper stops the background helper before a command in
// helperMustStopFor, and keeps other fleet commands from starting it again
// until this one has run. It fails the command when it cannot.
func withoutHelper(cmd *cobra.Command, configDir string) error {
	path := commandSecurityPath(cmd)
	if _, err := stopHelperProcess(configDir, helperPreRunStopWait); err != nil {
		return fmt.Errorf("could not stop the background helper before `fleet %s`: %s; it would keep running (and writing into the config dir) while this command replaces or removes the controller. See `fleet helper status`, stop it, and run the command again", path, helperText(err.Error()))
	}
	release, err := core.KeepHelperStopped(configDir)
	if err != nil {
		return fmt.Errorf("could not keep the background helper stopped for `fleet %s`: %s; run the command again", path, helperText(err.Error()))
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	cmd.SetContext(context.WithValue(ctx, helperHoldKey{}, release))
	// cobra runs no hook after a command that fails.
	if run := cmd.RunE; run != nil {
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			defer release()
			return run(cmd, args)
		}
	}
	return nil
}

// helperHoldKey carries, in a command's context, the function that ends
// withoutHelper's hold.
type helperHoldKey struct{}

// releaseHelperHold ends withoutHelper's hold before the command is over.
func releaseHelperHold(cmd *cobra.Command) {
	if release, ok := cmd.Context().Value(helperHoldKey{}).(func()); ok {
		release()
	}
}

// confirmRisky asks before a command that changes every managed server (D8):
// --yes skips the question; on a terminal it asks, defaulting to no; in a
// non-interactive run without --yes it warns and goes ahead, for this release
// only (a later one will require --yes).
func confirmRisky(cmd *cobra.Command, yes bool, command, question string) bool {
	if yes {
		return true
	}
	errOut := cmd.ErrOrStderr()
	if !stdinIsTerminal() {
		fmt.Fprintf(errOut, "warning: `fleet %s` ran without --yes in a non-interactive session; it goes ahead this time, but a later release will require --yes\n", command)
		return true
	}
	fmt.Fprintf(errOut, "%s [y/N]: ", question)
	line, err := readStdinLine(cmd.InOrStdin(), 1024)
	if err != nil {
		return false
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	if answer == "y" || answer == "yes" {
		return true
	}
	fmt.Fprintln(errOut, "Cancelled; nothing was changed.")
	return false
}

// exitPartialFailure finishes a multi-server command whose result has
// already been printed and that returned a *core.PartialFailureError (D1):
// nothing succeeded -> the error (exit 1); partly succeeded -> the error on
// stderr and exit 3.
func exitPartialFailure(cmd *cobra.Command, app *core.App, partial *core.PartialFailureError) error {
	if partial.ExitCode() == 1 {
		return partial
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "Error: %v\n", partial)
	_ = app.Close()
	exitProcess(partial.ExitCode())
	return nil
}

// Replaceable in tests: the operations behind commands that change every
// managed server.
var (
	applyFleetUpdate = func(app *core.App, ctx context.Context, servers []string, allowUnsigned, allowDowngrade bool) (core.FleetUpdateResult, error) {
		return app.ApplyFleetUpdate(ctx, servers, allowUnsigned, allowDowngrade)
	}
	runAgentSync = func(app *core.App, ctx context.Context, servers []string, opts core.AgentSyncOptions) (core.FleetSyncAgentResult, error) {
		return app.RunAgentSync(ctx, servers, opts)
	}
	runtimeInstallManager = core.RuntimeInstallManager
)

// installUnknownSubcommandCheck makes a mistyped subcommand of a command group
// (`fleet server lst`, `fleet key lsit`) an error with suggestions and exit 1.
// Cobra shows the group's help for it and exits 0 — the same as a successful
// command — because a group without a Run of its own only ever returns help, so
// a typo in a script or an AI agent's call silently "succeeded".
func installUnknownSubcommandCheck(root *cobra.Command) {
	defaultHelp := root.HelpFunc()
	root.SetHelpFunc(func(c *cobra.Command, args []string) {
		if c.HasSubCommands() && !c.Runnable() {
			if extra := c.Flags().Args(); len(extra) > 0 {
				writeUnknownSubcommand(c, extra[0])
				exitProcess(1)
				return
			}
		}
		defaultHelp(c, args)
	})
}

// writeUnknownSubcommand prints cobra's own unknown-command wording, with
// suggestions, to stderr.
func writeUnknownSubcommand(c *cobra.Command, name string) {
	fmt.Fprintf(c.ErrOrStderr(), "Error: %s\n", unknownSubcommandMessage(c, name))
}

// unknownSubcommandMessage words an unknown subcommand the way cobra does for
// the root command: the error, any close matches, and where to find usage.
func unknownSubcommandMessage(c *cobra.Command, name string) string {
	if c.SuggestionsMinimumDistance <= 0 {
		c.SuggestionsMinimumDistance = 2
	}
	msg := fmt.Sprintf("unknown command %q for %q", name, c.CommandPath())
	if suggestions := c.SuggestionsFor(name); len(suggestions) > 0 {
		msg += "\n\nDid you mean this?\n\t" + strings.Join(suggestions, "\n\t")
	}
	return msg + fmt.Sprintf("\n\nRun '%s --help' for usage.", c.CommandPath())
}

// noUnknownSubcommand is the Args validator for a command group that also runs
// on its own and takes no arguments (`fleet approvals`, `fleet alerts`): a stray
// word is a mistyped subcommand, so it fails (exit 1) instead of being ignored.
func noUnknownSubcommand(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	cmd.SilenceUsage = true
	return errors.New(unknownSubcommandMessage(cmd, args[0]))
}

// invocationArgs returns the arguments cobra parses for this process: main
// never calls SetArgs, so they are os.Args[1:]. Tests that drive the root
// command with SetArgs replace it.
var invocationArgs = func() []string { return os.Args[1:] }

// checkPinnedGlobalFlags refuses a --config-dir or --token that comes after the
// command name, or that is given twice. Persistent flags parse anywhere on the
// line and the last copy wins, so without this a caller who may only add
// arguments after `fleet exec web-01` (a sudo rule, a wrapper, the web
// console's launcher) could switch to a config dir or token of their own and
// leave the pinned token's scope. A "--" ends the scan only where pflag ends
// flag parsing: after a value-taking flag written without "=", "--" is that
// flag's value and parsing goes on.
func checkPinnedGlobalFlags(cmd *cobra.Command, args []string) error {
	if cmd.DisableFlagParsing {
		// Nothing after the command name is parsed as a flag. (`__complete`,
		// which the shell calls with the user's whole line after it.)
		return nil
	}
	fs := cmd.Flags()
	lookup := func(name string, shorthand bool) (bool, bool) {
		var f *pflag.Flag
		if shorthand {
			f = fs.ShorthandLookup(name)
		} else {
			f = fs.Lookup(name)
		}
		if f == nil {
			return false, false
		}
		return true, f.NoOptDefVal == ""
	}
	flag, repeated := core.MisplacedPinnedFlag(args, true, lookup)
	switch {
	case flag == "":
		return nil
	case repeated:
		return fmt.Errorf("%s was given more than once; give it once, before the command name", flag)
	default:
		return fmt.Errorf("%s must come before the command name (fleet %s <value> <command> ...); after it, it could override the one a wrapper or the web console set", flag, flag)
	}
}

// resolveTokenID returns the presented RBAC token id, mirroring enforceToken:
// the inherited persistent --token flag first, then the FLEET_TOKEN env var. It
// returns "" when no token is presented (an unscoped invocation).
func resolveTokenID(cmd *cobra.Command) string {
	id := ""
	if f := cmd.Flags().Lookup("token"); f != nil {
		id = strings.TrimSpace(f.Value.String())
	}
	if id == "" {
		id = strings.TrimSpace(os.Getenv("FLEET_TOKEN"))
	}
	return id
}

// currentVerifiedToken loads the token presented on this invocation (via --token
// or FLEET_TOKEN). It returns (nil, nil) when no token is presented — an unscoped
// invocation. enforceToken has already run in PersistentPreRunE and exited the
// process for an unknown/revoked token, so a presented token resolves here; the
// returned token carries the scope (incl. AllowSecrets) used for secret
// authorization in the exec `--secret` path.
func currentVerifiedToken(cmd *cobra.Command, configDir string) (*core.Token, error) {
	id := resolveTokenID(cmd)
	if id == "" {
		return nil, nil
	}
	tok, err := core.NewTokenStore(configDir).Get(id)
	if err != nil {
		return nil, errors.New(core.TokenRefusal(err))
	}
	return &tok, nil
}

// serverRecordsForOutput strips pending enrollment credentials for constrained
// tokens, and drops the records of servers outside a server-scoped token's
// scope. No-token invocations and unscoped admin-equivalent tokens retain the
// existing output, preserving administrator workflows such as first enrollment.
func serverRecordsForOutput(cmd *cobra.Command, configDir string, records []core.ServerRecord) ([]core.ServerRecord, error) {
	token, err := currentVerifiedToken(cmd, configDir)
	if err != nil {
		return nil, err
	}
	if token == nil || !token.IsScoped() {
		return records, nil
	}
	tags := core.NewTagStore(configDir)
	redacted := make([]core.ServerRecord, 0, len(records))
	for _, record := range records {
		inScope, err := token.ServerInScope(record.Name, tags)
		if err != nil {
			return nil, fmt.Errorf("denied: %w", err)
		}
		if inScope {
			redacted = append(redacted, record.WithoutEnrollSecret())
		}
	}
	return redacted, nil
}

func serverRecordForOutput(cmd *cobra.Command, configDir string, record core.ServerRecord) (core.ServerRecord, error) {
	records, err := serverRecordsForOutput(cmd, configDir, []core.ServerRecord{record})
	if err != nil {
		return core.ServerRecord{}, err
	}
	if len(records) == 0 {
		return core.ServerRecord{}, fmt.Errorf("denied: server %q is not in this token's scope", record.Name)
	}
	return records[0], nil
}

// enforceToken implements FL-030 CONTROLLER-side RBAC enforcement.
//
// When a scoped token is presented (via --token or the FLEET_TOKEN env var) it
// is loaded from the TokenStore and this invocation is authorized against its
// scope. If the token is unknown/revoked or the invocation is out of scope, a
// clear error is printed to stderr and the process exits 1.
//
// This is controller-side enforcement only: it constrains what THIS controller
// process will attempt. Agent-side enforcement — where the agent validates the
// presented token per-RPC and refuses out-of-scope work even if the controller
// is patched or bypassed — is a future hardening (FL-030 server-side).
func enforceToken(cmd *cobra.Command, configDir, tokenFlag string) error {
	tokenID := strings.TrimSpace(tokenFlag)
	if tokenID == "" {
		tokenID = strings.TrimSpace(os.Getenv("FLEET_TOKEN"))
	}
	if tokenID == "" {
		return nil // no token presented: unscoped invocation
	}

	store := core.NewTokenStore(configDir)
	token, err := store.Get(tokenID)
	if err != nil {
		var expired *core.TokenExpiredError
		if errors.As(err, &expired) && validateTokenName(token.Name) == nil {
			AuditDeniedHardExit(configDir, token.Name, "the token has expired")
		}
		fmt.Fprintln(cmd.ErrOrStderr(), core.TokenRefusal(err))
		os.Exit(1)
	}

	// The token name is used for audit attribution and is embedded in the
	// operator string; validate it against a strict charset BEFORE trusting it so
	// a maliciously-named token cannot inject control characters / forge a
	// different operator label in the audit log (root.go:223 INFO).
	if err := validateTokenName(token.Name); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "denied: token has an invalid name: %v\n", err)
		os.Exit(1)
	}

	// Attribute every audited action to this VERIFIED token (FL-030 audit
	// attribution). This is recorded programmatically and applied to every App
	// opened by this process via openApp -> SetActingOperator; it deliberately
	// does NOT go through an environment variable, which any process could set to
	// spoof the audited operator.
	actingOperator = "token:" + token.Name

	top, sub := topLevelCommand(cmd)
	serverScoped := len(token.Servers) > 0 || len(token.Groups) > 0

	// A scoped token must never be able to mint or modify tokens: that would let
	// a constrained credential escalate its own (or others') scope.
	if token.IsScoped() && top == "token" && (sub == "create" || sub == "revoke") {
		fmt.Fprintf(cmd.ErrOrStderr(), "denied: a scoped token cannot run 'token %s'\n", sub)
		AuditDeniedHardExit(configDir, token.Name, fmt.Sprintf("token %s (scoped token may not mint/modify tokens)", sub))
		os.Exit(1)
	}

	// Sensitive local-store mutations are an escalation surface: secrets, policy,
	// cmd-policy and token mutations all let a constrained credential change what
	// it (or another credential) may do, or read/alter injected secret material.
	// Deny them for ANY scoped token (Servers/Groups/Allow/Deny/ReadOnly set), the
	// same way token create/revoke is denied above. An entirely unscoped token
	// (no constraints at all) is the unprivileged-equivalent admin credential and
	// is unaffected.
	if token.IsScoped() {
		switch {
		case top == "secret" && (sub == "set" || sub == "rotate" || sub == "rm"):
			fmt.Fprintf(cmd.ErrOrStderr(), "denied: a scoped token cannot run 'secret %s'\n", sub)
			AuditDeniedHardExit(configDir, token.Name, fmt.Sprintf("secret %s (scoped token may not mutate secrets)", sub))
			os.Exit(1)
		case top == "policy" && sub == "set":
			fmt.Fprintln(cmd.ErrOrStderr(), "denied: a scoped token cannot run 'policy set'")
			AuditDeniedHardExit(configDir, token.Name, "policy set (scoped token may not change policy)")
			os.Exit(1)
		case top == "cmd-policy" && sub == "set":
			fmt.Fprintln(cmd.ErrOrStderr(), "denied: a scoped token cannot run 'cmd-policy set'")
			AuditDeniedHardExit(configDir, token.Name, "cmd-policy set (scoped token may not change cmd-policy)")
			os.Exit(1)
		case top == "approve":
			// The approval queue is a human sign-off gate: a constrained credential
			// (typically an AI agent) that staged a command must not be able to
			// approve — and thereby run — it itself. (The RBAC v1 backstop below
			// denies it too; this states the rule explicitly and survives any
			// future widening of scopedLocalCommands.)
			fmt.Fprintln(cmd.ErrOrStderr(), "denied: a scoped token cannot run 'approve' (approvals need an operator)")
			AuditDeniedHardExit(configDir, token.Name, "approve (scoped token may not approve staged commands)")
			os.Exit(1)
		case top == "audit":
			// The audit log records what every credential did: a constrained
			// credential must not reseal it (re-anchor its head record and
			// clear a reported tampering) nor read the controller-wide trail.
			// (The RBAC v1 backstop below denies it too; this states the rule.)
			fmt.Fprintf(cmd.ErrOrStderr(), "denied: a scoped token cannot run 'audit %s' (the audit log is for an operator)\n", sub)
			AuditDeniedHardExit(configDir, token.Name, fmt.Sprintf("audit %s (scoped token may not verify or reseal the audit log)", sub))
			os.Exit(1)
		case commandSecurityPath(cmd) == "file ui":
			// Its local side is every file of the controller's user, and whoever
			// may write those can do everything else, too.
			fmt.Fprintln(cmd.ErrOrStderr(), "denied: a scoped token cannot open the web file manager, which reaches the files of the controller's user; use `fleet file list`, `fleet file upload` and `fleet file download`")
			AuditDeniedHardExit(configDir, token.Name, "file ui (scoped token may not open the web file manager)")
			os.Exit(1)
		case top == "token":
			// Any token mutation beyond create/revoke (already handled above).
			if sub != "" && sub != "list" {
				fmt.Fprintf(cmd.ErrOrStderr(), "denied: a scoped token cannot run 'token %s'\n", sub)
				AuditDeniedHardExit(configDir, token.Name, fmt.Sprintf("token %s (scoped token may not mutate tokens)", sub))
				os.Exit(1)
			}
		}
	}

	// The agent-lockout override is for a person with console access to the
	// server, never for a credential handed to a script or an AI agent:
	// with it, a firewall change may cut fleet off from the server for good.
	// Any token is refused it, scoped or not.
	if f := cmd.Flags().Lookup("force-i-have-console"); f != nil && f.Changed && f.Value.String() == "true" {
		fmt.Fprintln(cmd.ErrOrStderr(), "denied: --force-i-have-console cannot be used with a token (--token / FLEET_TOKEN); it is for a person with console access to the server")
		AuditDeniedHardExit(configDir, token.Name, fmt.Sprintf("%s --force-i-have-console denied for a token", commandSecurityPath(cmd)))
		os.Exit(1)
	}

	args := commandPositionalArgs(cmd)
	targetServer := bestEffortTargetServer(top, args)
	// Classify the FULL runnable Cobra path (including nested leaves such as
	// `file defaults set`). Unknown paths are denied rather than silently treated
	// as reads; the exhaustive command-tree test makes additions update this table.
	commandPath, isDestructive, classified := classifyLeaf(cmd)
	if !classified {
		fmt.Fprintf(cmd.ErrOrStderr(), "denied: command %q has no RBAC mutation classification (fail closed)\n", commandPath)
		AuditDeniedHardExit(configDir, token.Name, fmt.Sprintf("%s denied: unclassified command leaf", commandPath))
		os.Exit(1)
	}

	// A server scope is a set of names: adding or removing a server record
	// decides which host a name stands for, so a server-scoped token may never
	// do it, --destructive or not.
	if err := core.AuthorizeServerRebinding(token, commandPath); err != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), err.Error())
		AuditDeniedHardExit(configDir, token.Name, err.Error())
		os.Exit(1)
	}

	// The scope check below vets a server-first command by its first
	// positional. A leaf without an Args validator accepts any positionals and
	// may ignore them (cobra's legacy rule), so a server-scoped token could pass
	// an in-scope name the command never uses: refuse it (fail closed).
	if serverScoped && serverArgCommands[top] && cmd.Args == nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "denied: a server-scoped token cannot run %q: it does not take a server to check against the scope\n", commandPath)
		AuditDeniedHardExit(configDir, token.Name, fmt.Sprintf("%s denied for server-scoped token (leaf does not validate its positionals)", commandPath))
		os.Exit(1)
	}

	// Fan-out commands (`exec --all`, `exec --group EXPR`) run on a set of servers
	// the single best-effort target check cannot vet. A server-scoped token is
	// therefore DENIED them (fail-closed) rather than slipping past with an empty
	// target. Detect the flags on the leaf command directly.
	if serverScoped && top == "exec" {
		allSet, _ := cmd.Flags().GetBool("all")
		groupSet, _ := cmd.Flags().GetString("group")
		if allSet || strings.TrimSpace(groupSet) != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), "denied: a server-scoped token cannot run a fan-out exec (--all/--group) in RBAC v1")
			AuditDeniedHardExit(configDir, token.Name, "exec fan-out (--all/--group) denied for server-scoped token")
			os.Exit(1)
		}
	}

	// `run` executes a playbook against MULTIPLE servers resolved from an explicit
	// positional, --group, OR the playbook's own `hosts` expression. The single
	// best-effort target check cannot vet that set (targets may live inside the
	// playbook file), so — exactly like a fan-out exec — a server-scoped token is
	// DENIED `run` outright (fail-closed) rather than allowed to slip past scoping.
	if serverScoped && top == "run" {
		fmt.Fprintln(cmd.ErrOrStderr(), "denied: a server-scoped token cannot run a playbook (multi-server targets cannot be vetted) in RBAC v1")
		AuditDeniedHardExit(configDir, token.Name, "run playbook denied for server-scoped token (multi-server targets unvettable)")
		os.Exit(1)
	}

	// Fleet-wide READ fan-outs (`top`, `health`, and a bare `inventory`) probe
	// EVERY server, regardless of the token's scope — an information leak for a
	// server-scoped token. They live in command files that re-resolve the server
	// set themselves, so RBAC v1 cannot narrow their fan-out; instead a
	// server-scoped token is DENIED them (fail-closed). `inventory <server>` with
	// an in-scope positional is still allowed (handled by the server-scope check
	// below, since a single-server inventory does not fan out).
	if serverScoped {
		switch top {
		case "top", "health":
			fmt.Fprintf(cmd.ErrOrStderr(), "denied: a server-scoped token cannot run the fleet-wide read %q (it would probe out-of-scope servers) in RBAC v1\n", top)
			AuditDeniedHardExit(configDir, token.Name, fmt.Sprintf("%s fleet-wide read denied for server-scoped token", top))
			os.Exit(1)
		case "inventory":
			// A bare `inventory` (no positional server) fans out to all servers.
			if strings.TrimSpace(bestEffortInventoryServer(args)) == "" {
				fmt.Fprintln(cmd.ErrOrStderr(), "denied: a server-scoped token cannot run a fleet-wide 'inventory' (it would probe out-of-scope servers); target a single in-scope server instead")
				AuditDeniedHardExit(configDir, token.Name, "bare inventory fleet-wide read denied for server-scoped token")
				os.Exit(1)
			}
		}
	}

	// RBAC v1 enforces a single best-effort target server. Cross-server commands
	// (cp, file copy/move/diff) touch two servers the single-target check cannot
	// fully vet, so a server-scoped token is DENIED them (fail-closed) rather than
	// allowed to slip past the scope check with an empty/partial target.
	if serverScoped &&
		(top == "cp" || (top == "file" && (sub == "copy" || sub == "move" || sub == "diff"))) {
		fmt.Fprintf(cmd.ErrOrStderr(), "denied: a server-scoped token cannot run cross-server %q in RBAC v1\n", strings.TrimSpace(top+" "+sub))
		AuditDeniedHardExit(configDir, token.Name, fmt.Sprintf("cross-server %s denied for server-scoped token", strings.TrimSpace(top+" "+sub)))
		os.Exit(1)
	}

	// FAIL-CLOSED: for a server-scoped token, a command that OPERATES ON A SERVER
	// (its target is the first leaf positional) must resolve to a concrete target.
	// If it resolves to NO server (empty), DENY rather than skip the scope check —
	// otherwise a missing/odd-shaped positional would silently bypass scoping.
	if serverScoped && serverArgCommands[top] && strings.TrimSpace(targetServer) == "" {
		fmt.Fprintf(cmd.ErrOrStderr(), "denied: a server-scoped token must target a server in scope for %q (none resolved)\n", strings.TrimSpace(top+" "+sub))
		AuditDeniedHardExit(configDir, token.Name, fmt.Sprintf("%s denied for server-scoped token (no target server resolved)", strings.TrimSpace(top+" "+sub)))
		os.Exit(1)
	}

	// FAIL-CLOSED backstop: ANY scoped token may run ONLY a recognized
	// server-scoped command (scope-checked here / by Authorize) or a known safe
	// local command. Anything else — a controller-management command
	// (config/key/backup/…), an interactive multi-server UI (dashboard/files/ai),
	// or a server-targeting command not yet listed in serverArgCommands — is DENIED.
	//
	// This keys on IsScoped(), not serverScoped: a token scoped ONLY by
	// --allow/--deny/--read-only (no Servers/Groups) is still a constrained
	// credential, but it would otherwise skip this backstop and could run
	// dashboard/files/ai (which Authorize's read/command checks don't catch for a
	// read-only- or deny-only-scoped token). Confining a command-only token to the
	// same scoped-server-or-safe-local surface closes that bypass. An entirely
	// UNSCOPED token (the admin-equivalent) is unaffected.
	//
	// `ansible run` is let through for one purpose: to request a run. It checks
	// the servers itself and then only stages the run for approval (see
	// ansibleRun), because a playbook can run anything on this controller too.
	if token.IsScoped() && !serverArgCommands[top] && top != "inventory" && !scopedLocalCommands[top] && commandPath != "ansible run" {
		fmt.Fprintf(cmd.ErrOrStderr(), "denied: a scoped token cannot run %q — it is neither a scoped server command nor an allowed local command (RBAC v1)\n", strings.TrimSpace(top))
		AuditDeniedHardExit(configDir, token.Name, fmt.Sprintf("%s (backstop: not a scoped server or allowed local command)", strings.TrimSpace(top+" "+sub)))
		os.Exit(1)
	}

	var allServerNames []string
	if core.IsInitialized(configDir) && len(token.Groups) > 0 {
		if app, aerr := openApp(configDir); aerr == nil {
			if servers, serr := app.ListServers(); serr == nil {
				for _, s := range servers {
					allServerNames = append(allServerNames, s.Name)
				}
			}
			_ = app.Close()
		}
	}
	tags := core.NewTagStore(configDir)

	if authErr := core.Authorize(token, top, targetServer, isDestructive, allServerNames, tags); authErr != nil {
		core.AuditDeniedAccess(configDir, "token:"+token.Name, fmt.Sprintf("%s on %q: %s", strings.TrimSpace(top+" "+sub), targetServer, authErr.Error()))
		fmt.Fprintln(cmd.ErrOrStderr(), authErr.Error())
		os.Exit(1)
	}
	return nil
}

// AuditDeniedHardExit records a hard-denial (os.Exit(1)) RBAC refusal to the
// controller audit log so the early fail-closed denials in enforceToken — fan-out
// exec/run, cross-server, fleet-wide reads, the empty-target and fail-closed
// backstop, and the sensitive-local-mutation denials — leave the same audit trail
// the Authorize() failure path already does (root.go:441), rather than exiting
// silently. operator is the (already validated) token name; it is prefixed with
// "token:" to match the Authorize-path attribution. Best-effort.
func AuditDeniedHardExit(configDir, tokenName, detail string) {
	core.AuditDeniedAccess(configDir, "token:"+tokenName, detail)
}

// topLevelCommand walks cmd up to the first-level command under root and returns
// its name plus the immediate subcommand name (the leaf, when it differs from
// the top-level command). For `fleet server remove web-01` it returns
// ("server", "remove"); for `fleet status` it returns ("status", "").
func topLevelCommand(cmd *cobra.Command) (top, sub string) {
	chain := []*cobra.Command{}
	for c := cmd; c != nil && c.HasParent(); c = c.Parent() {
		chain = append([]*cobra.Command{c}, chain...)
	}
	if len(chain) == 0 {
		return cmd.Name(), ""
	}
	top = chain[0].Name()
	if len(chain) > 1 {
		sub = chain[1].Name()
	}
	return top, sub
}

// classifyLeaf returns the command's full security path and the mutation
// classification enforceToken hands to core.Authorize as isDestructive.
func classifyLeaf(cmd *cobra.Command) (path string, mutating, known bool) {
	path = commandSecurityPath(cmd)
	mutating, known = core.ClassifyCommandMutation(path, commandPositionalArgs(cmd))
	return path, mutating, known
}

// commandPositionalArgs returns the positional (non-flag) args for cmd.
func commandPositionalArgs(cmd *cobra.Command) []string {
	if cmd.Flags() != nil {
		return cmd.Flags().Args()
	}
	return nil
}

// commandSecurityPath returns the complete Cobra path below the root command.
// Unlike topLevelCommand it retains nested leaves (`file defaults set`), which is
// required for mutation classification at leaf granularity.
func commandSecurityPath(cmd *cobra.Command) string {
	if cmd == nil {
		return ""
	}
	parts := strings.Fields(cmd.CommandPath())
	if len(parts) <= 1 {
		return "fleet"
	}
	return strings.Join(parts[1:], " ")
}

// serverArgCommands is the set of top-level commands whose targeted server is
// the FIRST leaf positional argument (args[0]) at controller-enforcement time.
//
// CRITICAL: by the time PersistentPreRunE/enforceToken runs, cobra has ALREADY
// consumed the subcommand token, so the LEAF command's positional args do NOT
// contain the subcommand. For BOTH top-level server commands
// (`exec <server> ...`, `journal <server>`, `guard <server> ...`,
// `drift <server>`, `svc <server>`, `tunnel <server> <spec>`,
// `sync <server> ...`, `cron <sub> <server> ...`) AND subcommand commands
// (`file rm <server> <path>`, `firewall enable <server>`,
// `server remove <server>`, `port open <server> <port>`,
// `service start <server> <name>`) the server is therefore args[0].
//
// This set keys on the TOP-LEVEL command; the per-subcommand distinction is no
// longer needed because the subcommand is not in args at runtime.
//
// SECURITY: a command here takes its server as args[0], so a server-scoped token
// is checked against that target. OMITTING a server-first command is a silent
// scope BYPASS — the token would run it against ANY server (the original
// cron/tunnel/sync finding) — so every server-first command MUST be listed.
// `cron` keys here for all of add/list/rm: the subcommand was consumed, leaving
// <server> as the first positional in every case.
var serverArgCommands = map[string]bool{
	// top-level, server is first positional
	"exec":    true,
	"ssh":     true,
	"journal": true,
	"guard":   true,
	"drift":   true,
	"svc":     true,
	"tunnel":  true,
	"sync":    true,
	"cron":    true,
	"tag":     true,
	"doctor":  true,
	// subcommand commands, server is first leaf positional (sub already consumed)
	"server":   true,
	"service":  true,
	"file":     true,
	"firewall": true,
	"fw":       true,
	"port":     true,
	"template": true,
}

// scopedLocalCommands are the only NON server-targeting top-level commands a
// server-scoped token may run: read-only/self/local helpers that never act on a
// specific (possibly out-of-scope) server. Everything not here and not in
// serverArgCommands is denied fail-closed for a server-scoped token, so a
// server-targeting command that is ever added but forgotten cannot silently
// bypass scoping.
//
// `__complete` (shell completion) is deliberately absent: the completion
// functions list every server's name and address, whatever the token's scope.
var scopedLocalCommands = map[string]bool{
	"status":       true,
	"version":      true,
	"context":      true,
	"autocomplete": true,
	"shell-init":   true,
	"completion":   true, // `completion <shell>` prints a script (preRun skips it today)
	"help":         true,
	"fleet":        true, // bare `fleet` (root help): topLevelCommand names the root "fleet"
}

// bestEffortTargetServer extracts the targeted server name for a command, if it
// can be determined cheaply. It is conservative: commands not known to take a
// server as a positional arg (e.g. `health`/`top` which use flags, `revert
// <id>` which takes an id, `cp <src:path> <dst:path>` which encodes servers in
// a colon form) return "" so no server-scope check is applied.
//
// args is the LEAF command's positional args (cobra already consumed any
// subcommand), so the server is the FIRST positional for every command in
// serverArgCommands.
//
// `inventory` is special: its server positional is OPTIONAL (a bare `inventory`
// fans out to all). When present we return it so the scope check applies to a
// single-server inventory; a bare inventory is denied for a scoped token by the
// fleet-wide read fan-out guard, not here.
func bestEffortTargetServer(top string, args []string) string {
	if top == "inventory" {
		return bestEffortInventoryServer(args)
	}
	if serverArgCommands[top] {
		if len(args) >= 1 {
			// `file view|edit|download` also take the combined <server:path>
			// form. Split it exactly as parseServerPath does for the command
			// itself, so the scope check vets the server the command will use.
			if top == "file" {
				if i := strings.IndexByte(args[0], ':'); i > 0 {
					return args[0][:i]
				}
			}
			return args[0]
		}
	}
	return ""
}

// bestEffortInventoryServer returns the optional positional server for
// `inventory [server]`, or "" for a bare (fleet-wide) inventory.
func bestEffortInventoryServer(args []string) string {
	if len(args) >= 1 {
		return strings.TrimSpace(args[0])
	}
	return ""
}

func newInitCommand(configDir *string) *cobra.Command {
	var (
		nonInteractive bool
		alias          string
		mode           string
		algorithm      string
		acceptLegacy   bool
		channel        string
		policy         string
		passphrase     string
		dbBackend      string
		dbDSN          string
		dbDSNFile      string
		agentPort      int
		listenAddress  string
	)

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Run the first-time setup flow",
		RunE: func(cmd *cobra.Command, _ []string) error {
			executable, _ := os.Executable()
			// D15: refused, before anything is created, until Fleet can load
			// passphrase-protected keys. The flag stays so the user gets this
			// message rather than "unknown flag".
			if cmd.Flags().Changed("passphrase") {
				return fmt.Errorf("--passphrase: %w", core.ErrInitPassphraseUnsupported)
			}
			if err := update.Policy(policy).Validate(); err != nil {
				return fmt.Errorf("--policy: %w", err)
			}
			if nonInteractive {
				parsedMode, err := transport.ParseMode(mode)
				if err != nil {
					return err
				}
				dsn, err := dsnFromFlags(cmd, "db-dsn", dbDSN, "db-dsn-file", dbDSNFile)
				if err != nil {
					return err
				}
				result, err := core.Initialize(core.InitOptions{
					ConfigDir:       *configDir,
					Alias:           alias,
					DefaultMode:     parsedMode,
					CryptoAlgorithm: algorithm,
					// A legacy algorithm needs --accept-legacy-crypto; Initialize refuses without it.
					AcceptLegacyCrypto: acceptLegacy,
					UpdateChannel:      channel,
					UpdatePolicy:       update.Policy(policy),
					DatabaseBackend:    store.Backend(strings.TrimSpace(strings.ToLower(dbBackend))),
					DatabaseDSN:        dsn,
					ExecutablePath:     executable,
					DefaultAgentPort:   agentPort,
					ListenAddress:      listenAddress,
				})
				if err != nil {
					return err
				}
				if err := core.SaveActiveConfigDir(result.Config.ConfigDir); err != nil {
					return fmt.Errorf("save active config directory: %w", err)
				}
				// The result echoes the config: never print the DSN's password.
				result.Config = configForDisplay(result.Config, false)
				return writeJSON(cmd, result)
			}
			// --config-dir, --init-config-dir and FLEET_CONFIG_DIR answer the
			// wizard's first question (FND-0510).
			presetDir := ""
			if explicitInitConfigDir(cmd) {
				presetDir = *configDir
			}
			result, err := core.RunInitInteractiveAt(cmd.InOrStdin(), cmd.OutOrStdout(), executable, presetDir)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "\nInitialized %s in %s\n", version.ProductName, result.Config.ConfigDir)
			fmt.Fprintf(cmd.OutOrStdout(), "Run `%s dashboard` or `%s status` next.\n", version.BinaryName, version.BinaryName)
			return nil
		},
	}

	cmd.Flags().BoolVar(&nonInteractive, "non-interactive", false, "initialize without prompts")
	cmd.Flags().StringVar(&alias, "alias", "fleet", "short alias for the controller binary")
	cmd.Flags().StringVar(configDir, "init-config-dir", "", "configuration directory to initialize")
	cmd.Flags().StringVar(&mode, "mode", "reverse", "default transport mode")
	cmd.Flags().StringVar(&algorithm, "crypto", "", "controller key algorithm: mldsa44-ed25519 (post-quantum hybrid, the default), ed25519 (classical), or the legacy rsa-4096 / both, which also need --accept-legacy-crypto")
	cmd.Flags().BoolVar(&acceptLegacy, "accept-legacy-crypto", false, "acknowledge that a legacy --crypto algorithm (rsa-4096, both) is not quantum-safe, is slower, and is kept only for old peers")
	cmd.Flags().StringVar(&channel, "channel", "stable", "default update channel")
	cmd.Flags().StringVar(&policy, "policy", string(update.PolicyNotifyOnly), "update policy: "+string(update.PolicyNotifyOnly)+", "+string(update.PolicyAutoUpdate)+" or "+string(update.PolicyDisabled))
	cmd.Flags().StringVar(&passphrase, "passphrase", "", "not supported yet: init refuses it (fleet cannot load passphrase-protected keys)")
	cmd.Flags().StringVar(&dbBackend, "db-backend", "sqlite", "database backend: sqlite, postgres, mysql, mariadb")
	cmd.Flags().StringVar(&dbDSN, "db-dsn", "", "database DSN for postgres, mysql, or mariadb (on the command line other local users can see it; prefer --db-dsn-file)")
	cmd.Flags().StringVar(&dbDSNFile, "db-dsn-file", "", "read the database DSN from this file ('-' = standard input)")
	cmd.Flags().IntVar(&agentPort, "agent-port", 0, "default agent SSH port for direct mode (0 = use 2222)")
	cmd.Flags().StringVar(&listenAddress, "listen-address", "", "controller listen address for reverse-mode agents (e.g. 0.0.0.0:9443)")
	return cmd
}

// explicitInitConfigDir reports whether `fleet init` was told which
// directory to initialize: --config-dir, --init-config-dir or
// FLEET_CONFIG_DIR.
func explicitInitConfigDir(cmd *cobra.Command) bool {
	for _, name := range []string{"config-dir", "init-config-dir"} {
		if f := cmd.Flags().Lookup(name); f != nil && f.Changed && strings.TrimSpace(f.Value.String()) != "" {
			return true
		}
	}
	return strings.TrimSpace(os.Getenv("FLEET_CONFIG_DIR")) != ""
}

func newStatusCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show controller status",
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			status, err := app.Status()
			if err != nil {
				return err
			}
			daemon := core.DaemonStatus(app.ConfigDir, app.Config.Runtime.ControlAddress)
			status.Daemon = &daemon
			if err := writeJSON(cmd, status); err != nil {
				return err
			}
			printNoticeSummary(cmd, app.ConfigDir) // stderr, terminal only: stdout stays JSON
			if writerIsTerminal(cmd.ErrOrStderr()) {
				printNotifyHint(cmd, app.ConfigDir)
			}
			return nil
		},
	}
}

// lifecycleHelp is the Long help of `fleet start`, `fleet stop` and `fleet daemon`.
var lifecycleHelp = map[string]string{
	"start": "Start the controller daemon in the background, detached from the terminal.\n\n" +
		"Runs `fleet --config-dir <dir> daemon` with its output appended to\n" +
		"<config-dir>/logs/daemon.log and its pid recorded in <config-dir>/data/daemon.pid,\n" +
		"then waits until it accepts connections on runtime.control_address. If a daemon\n" +
		"for this config dir is already running this says so and exits 0. Your --token /\n" +
		"FLEET_TOKEN is not passed on to the daemon.",
	"stop": "Stop the controller daemon for this config dir.\n\n" +
		"Sends SIGTERM (Windows: terminates the process) to the daemon named in\n" +
		"<config-dir>/data/daemon.pid — only if that process still holds the config dir's\n" +
		"daemon lock — and waits up to 15s for it to exit. Exits 0 with \"fleet daemon is\n" +
		"not running\" when there is nothing to stop, removing a stale pid file.",
	"daemon": "Run the controller daemon in the foreground: it accepts reverse-mode agents on\n" +
		"runtime.listen_address, serves local control requests on runtime.control_address,\n" +
		"polls metrics, and checks for updates. It records its pid in\n" +
		"<config-dir>/data/daemon.pid, refuses to start while another daemon runs for the\n" +
		"same config dir, and exits cleanly on SIGINT or SIGTERM. Use `fleet start` to run\n" +
		"it in the background, or a service manager (systemd, launchd) to supervise it.",
}

func newLifecycleCommand(action string, configDir *string) *cobra.Command {
	short := titleAction(action) + " the controller runtime"
	switch action {
	case "start":
		short = "Start the controller daemon in the background"
	case "stop":
		short = "Stop the background controller daemon"
	case "daemon":
		short = "Run the controller daemon in the foreground"
	}
	return &cobra.Command{
		Use:   action,
		Short: short,
		Long:  lifecycleHelp[action],
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			if action == "daemon" {
				ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
				defer stop()
				instance, err := core.ClaimDaemon(app.ConfigDir)
				if err != nil {
					return err
				}
				defer instance.Release()
				// Announce the listeners only once they are bound, so a
				// daemon that cannot bind never claims to be listening.
				ctx = core.WithDaemonReady(ctx, func() { printDaemonBanner(cmd, app) })
				app.DaemonServices = append(app.DaemonServices, appEndpoint(cmd).Run)
				return app.RunDaemon(ctx)
			}
			switch action {
			case "start":
				err = startDaemon(cmd, app)
			case "stop":
				err = stopDaemon(cmd, app)
			}
			if err != nil {
				return err
			}
			// Kept for compatibility: the state DB has always recorded when
			// the controller was last started / stopped.
			return app.StateDB.PutState("controller."+action, time.Now().UTC().Format(time.RFC3339))
		},
	}
}

func printDaemonBanner(cmd *cobra.Command, app *core.App) {
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Cenvero Fleet daemon listening for reverse agents on %s\n", app.Config.Runtime.ListenAddress)
	fmt.Fprintf(out, "Cenvero Fleet local control listening on %s\n", app.Config.Runtime.ControlAddress)
	if strings.TrimSpace(app.Config.Runtime.MetricsPollInterval) != "" {
		fmt.Fprintf(out, "Cenvero Fleet metrics polling every %s\n", app.Config.Runtime.MetricsPollInterval)
	}
	if app.Notifier != nil {
		fmt.Fprintln(out, "Cenvero Fleet desktop notifications enabled")
	}
}

// daemonStartOptions lets tests run a helper process instead of this binary.
var daemonStartOptions = func(app *core.App) core.DaemonStartOptions {
	return core.DaemonStartOptions{ConfigDir: app.ConfigDir, ControlAddress: app.Config.Runtime.ControlAddress}
}

func startDaemon(cmd *cobra.Command, app *core.App) error {
	res, err := core.StartDaemon(daemonStartOptions(app))
	if err != nil {
		return err
	}
	if res.AlreadyRunning {
		fmt.Fprintln(cmd.OutOrStdout(), res.State.Describe())
		return nil
	}
	fmt.Fprintf(cmd.OutOrStdout(), "fleet daemon started (pid %d); logs: %s\n", res.PID, res.LogPath)
	return nil
}

func stopDaemon(cmd *cobra.Command, app *core.App) error {
	res, err := core.StopDaemon(app.ConfigDir, app.Config.Runtime.ControlAddress, core.DaemonStopTimeout)
	if res.RemovedStalePIDFile {
		fmt.Fprintf(cmd.ErrOrStderr(), "removed stale pid file %s\n", core.DaemonPIDPath(app.ConfigDir))
	}
	if err != nil {
		return err
	}
	if !res.WasRunning {
		fmt.Fprintln(cmd.OutOrStdout(), "fleet daemon is not running")
		return nil
	}
	fmt.Fprintf(cmd.OutOrStdout(), "fleet daemon stopped (pid %d)\n", res.PID)
	return nil
}

func newDashboardCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:   "dashboard",
		Short: "Launch the terminal dashboard",
		Long: "Open the live terminal dashboard: fleet overview, servers, services, logs,\n" +
			"alerts and the audit trail, refreshed in the background.\n\n" +
			"Colours follow the terminal's background. Inside tmux or screen the terminal\n" +
			"can't be asked, so the dashboard assumes a dark background unless COLORFGBG\n" +
			"says otherwise; set FLEET_THEME=light (or dark) to choose. NO_COLOR turns\n" +
			"colour off.\n\n" +
			"  fleet dashboard\n" +
			"  FLEET_THEME=light fleet dashboard",
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Dashboard actions re-run this binary; hand them the verified token.
			return tui.RunDashboardWithOptions(tui.DashboardOptions{Context: cmd.Context(), ConfigDir: *configDir, Token: resolveTokenID(cmd)})
		},
	}
}

func newFilesCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:   "files [source...]",
		Short: "Launch the desktop-grade dual-pane file manager",
		Long: "Open a full-screen, desktop-application-grade dual-pane file manager. Each\n" +
			"pane has a source: the local filesystem (\"Local\") or a managed server, so you\n" +
			"can browse and transfer local↔server AND server↔server.\n\n" +
			"  fleet files          Local on the left, the first server on the right\n" +
			"  fleet files a        Local on the left, server 'a' on the right\n" +
			"  fleet files a b      server 'a' on the left, server 'b' on the right\n\n" +
			"Single-click selects, double-click / Enter / → opens a folder, ← goes up.\n" +
			"Drag between panes to copy or move (Finder-style menu), right-click for a\n" +
			"context menu, and use the toolbar or keyboard for every operation. Transfers\n" +
			"use the same chunked, resumable engine as 'fleet file'.",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			// openApp names the acting operator in the audit log.
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			return tui.RunFiles(cmd.Context(), app, args...)
		},
	}
}

// newFileManagerCommand is the friendly-named entry point: `fleet filemanager`
// (alias `fm`) opens the same terminal file manager as `fleet files`, and
// `fleet filemanager ui` launches the browser file manager (like `fleet file ui`).
func newFileManagerCommand(configDir *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "filemanager [source...]",
		Aliases: []string{"fm"},
		Short:   "Dual-pane file manager (terminal); 'filemanager ui' opens the web UI",
		Long: "Friendly alias of `fleet files`: open the desktop-grade dual-pane terminal file\n" +
			"manager. Run `fleet filemanager ui` to launch the localhost browser file manager\n" +
			"instead (same as `fleet file ui`).",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			// openApp names the acting operator in the audit log.
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			return tui.RunFiles(cmd.Context(), app, args...)
		},
	}
	cmd.AddCommand(newUICommand(configDir))
	return cmd
}

// loginPasswordFromStdin reads the SSH login password from the first line of
// stdin when --login-password-stdin is set, so it never appears on a command
// line, where every user on the machine could read it. It returns "" when
// the flag is not set.
func loginPasswordFromStdin(cmd *cobra.Command, fromFlag string) (string, error) {
	if on, _ := cmd.Flags().GetBool("login-password-stdin"); !on {
		return "", nil
	}
	if fromFlag != "" {
		return "", errors.New("use --login-password or --login-password-stdin, not both")
	}
	line, err := readStdinLine(cmd.InOrStdin(), 4096)
	if err != nil {
		return "", fmt.Errorf("read the login password from stdin: %w", err)
	}
	pw := strings.TrimRight(line, "\r\n")
	if pw == "" {
		return "", errors.New("--login-password-stdin: no password on standard input")
	}
	return pw, nil
}

// readStdinLine reads one line a byte at a time, so nothing after it is
// consumed: the answers to later prompts can follow the password on stdin.
func readStdinLine(r io.Reader, limit int) (string, error) {
	var line []byte
	var b [1]byte
	for len(line) < limit {
		n, err := r.Read(b[:])
		if n == 1 {
			if b[0] == '\n' {
				return string(line), nil
			}
			line = append(line, b[0])
		}
		if errors.Is(err, io.EOF) {
			return string(line), nil
		}
		if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("line longer than %d bytes", limit)
}

// uiCommandAuthorizer returns an RBAC check bound to the --token / FLEET_TOKEN
// the web UI was launched with, or nil for an unscoped invocation. A token
// that can no longer be loaded denies everything (fail closed).
func uiCommandAuthorizer(cmd *cobra.Command, configDir string) func(command string) error {
	tokenID := ""
	if f := cmd.Flags().Lookup("token"); f != nil {
		tokenID = strings.TrimSpace(f.Value.String())
	}
	if tokenID == "" {
		tokenID = strings.TrimSpace(os.Getenv("FLEET_TOKEN"))
	}
	if tokenID == "" {
		return nil
	}
	return func(command string) error {
		token, err := core.NewTokenStore(configDir).Get(tokenID)
		if err != nil {
			return errors.New(core.TokenRefusal(err))
		}
		// Every read the web UI authorizes here is fleet-wide (the overview
		// lists every server, alert and tag). core.Authorize only enforces a
		// server scope when a target server is named, so a server-scoped token
		// is refused outright, as the CLI refuses it an untargeted `server
		// list` or a fleet-wide `top`/`health`. (Such a token cannot start the
		// UI today; this keeps the overview closed if that ever changes.)
		if len(token.Servers) > 0 || len(token.Groups) > 0 {
			return fmt.Errorf("denied: a server-scoped token cannot read the fleet-wide %q view", command)
		}
		// The CLI's fail-closed backstop (enforceToken) for every scoped
		// token: it may run only a server command or an allowed local one,
		// so `alerts` (and anything else outside that set) is refused here
		// too, as it is in a terminal. With this the UI can ask about
		// "alerts" itself instead of hiding alerts from every token.
		if token.IsScoped() && !serverArgCommands[command] && command != "inventory" && !scopedLocalCommands[command] {
			return fmt.Errorf("denied: a scoped token cannot read %q — it is neither a scoped server command nor an allowed local command (RBAC v1)", command)
		}
		var names []string
		if len(token.Groups) > 0 {
			if app, aerr := openApp(configDir); aerr == nil {
				if servers, serr := app.ListServers(); serr == nil {
					for _, s := range servers {
						names = append(names, s.Name)
					}
				}
				_ = app.Close()
			}
		}
		return core.Authorize(token, command, "", false, names, core.NewTagStore(configDir))
	}
}

// decideOpenBrowser resolves the --open flag: "yes"/"no" are explicit; "auto"
// prompts on an interactive terminal and otherwise declines (just show the link).
func decideOpenBrowser(cmd *cobra.Command, mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "yes", "y", "true":
		return true
	case "no", "n", "false":
		return false
	}
	if !stdinIsTerminal() {
		return false
	}
	fmt.Fprint(cmd.OutOrStdout(), "Open the web UI in your browser now? [Y/n]: ")
	answer := strings.ToLower(strings.TrimSpace(transport.ReadLine(bufio.NewReader(cmd.InOrStdin()))))
	return answer == "" || answer == "y" || answer == "yes"
}

// resolveHostKeyPrompt returns the host-key-changed handler used by the bootstrap
// flow. With autoAccept (the operator passed --accept-new-host-key after
// verifying the new key out of band) it re-pins a changed key without asking. On
// an interactive terminal it returns a y/N prompt that DEFAULTS TO NO and warns
// about a possible MITM. Non-interactive and without the flag it returns nil,
// preserving the fail-closed default — a changed host key is refused.
func resolveHostKeyPrompt(cmd *cobra.Command, autoAccept bool) func(host, oldFP, newFP string) bool {
	if autoAccept {
		return func(string, string, string) bool { return true }
	}
	if !stdinIsTerminal() {
		return nil
	}
	return func(host, oldFP, newFP string) bool {
		out := cmd.ErrOrStderr()
		fmt.Fprintf(out, "\n⚠  Bootstrap SSH host key for %s has CHANGED.\n", host)
		fmt.Fprintf(out, "     pinned   : %s\n", oldFP)
		fmt.Fprintf(out, "     presented: %s\n", newFP)
		fmt.Fprintln(out, "     Usually this means the server was reinstalled or re-keyed — but it could be a")
		fmt.Fprintln(out, "     man-in-the-middle. Only continue if you have verified the new key out of band.")
		fmt.Fprint(out, "     Replace the pinned key and continue? [y/N]: ")
		ans := strings.ToLower(strings.TrimSpace(transport.ReadLine(bufio.NewReader(cmd.InOrStdin()))))
		return ans == "y" || ans == "yes"
	}
}

// acceptHostKeyAny is what a bare --accept-new-host-key stands for.
const acceptHostKeyAny = "true"

// parseAcceptNewHostKey reads the --accept-new-host-key value of `server add`
// and `server bootstrap`: "" or "false" (off), "true" (the bare flag: re-pin
// whatever key the host presents), or the SHA256 fingerprint the operator
// verified out of band (re-pin only that key).
func parseAcceptNewHostKey(v string) (accept bool, expected string, err error) {
	v = strings.TrimSpace(v)
	switch strings.ToLower(v) {
	case "", "false":
		return false, "", nil
	case acceptHostKeyAny:
		return true, "", nil
	}
	if !strings.HasPrefix(v, "SHA256:") || len(v) <= len("SHA256:") || strings.ContainsAny(v, " \t") {
		return false, "", fmt.Errorf("--accept-new-host-key=%q: give the verified fingerprint as SHA256:<base64> (as `ssh-keygen -lf` prints it)", v)
	}
	return true, v, nil
}

// refuseDetachedFingerprint refuses a positional argument that is a
// fingerprint: `--accept-new-host-key SHA256:x` (with a space) parses as the
// bare flag, which accepts any key, plus a stray argument.
func refuseDetachedFingerprint(args []string) error {
	for _, a := range args {
		if strings.HasPrefix(a, "SHA256:") {
			return fmt.Errorf("%q looks like a host-key fingerprint given as an argument; write it as --accept-new-host-key=%s (with '=')", a, a)
		}
	}
	return nil
}

// warnBlindHostKeyRepin tells the operator what the bare flag does.
func warnBlindHostKeyRepin(cmd *cobra.Command) {
	fmt.Fprintln(cmd.ErrOrStderr(), "warning: --accept-new-host-key without a fingerprint re-pins whatever host key the server presents; pass --accept-new-host-key=SHA256:... with the fingerprint you verified")
}

// resolveHostKeyPromptExpecting is resolveHostKeyPrompt for a fingerprint the
// operator verified: a changed key is re-pinned only when it is that key.
// Without one, the bare --accept-new-host-key re-pins whatever is presented,
// and says so.
func resolveHostKeyPromptExpecting(cmd *cobra.Command, autoAccept bool, expected string) func(host, oldFP, newFP string) bool {
	if autoAccept && expected != "" {
		return func(host, _, newFP string) bool {
			if newFP == expected {
				return true
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "Refusing to re-pin the host key for %s: it presented %s, not the %s given to --accept-new-host-key.\n", host, newFP, expected)
			return false
		}
	}
	if autoAccept {
		warnBlindHostKeyRepin(cmd)
	}
	return resolveHostKeyPrompt(cmd, autoAccept)
}

// printInstallNote prints what App.InstallNote is told, apart from the result.
func printInstallNote(cmd *cobra.Command) func(string) {
	return func(text string) {
		fmt.Fprintf(cmd.ErrOrStderr(), "note: %s\n", safetext.Terminal(text, false))
	}
}

// Replaceable in tests.
var (
	stdinIsTerminal      = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
	readTerminalPassword = func() ([]byte, error) { return term.ReadPassword(int(os.Stdin.Fd())) }
)

// promptLoginPassword asks for an SSH login password. On a terminal it reads
// with echo off (on the real stdin handle, which on Windows is not fd 0) and
// fails rather than read it with echo on. Otherwise it reads one line from
// readLine, as given: only the line ending is removed, never other spaces.
func promptLoginPassword(cmd *cobra.Command, readLine func() (string, bool)) (string, error) {
	fmt.Fprint(cmd.OutOrStdout(), "Password: ")
	if stdinIsTerminal() {
		pw, err := readTerminalPassword()
		fmt.Fprintln(cmd.OutOrStdout())
		if err != nil {
			return "", fmt.Errorf("read the password without echo: %w (use --login-password-stdin)", err)
		}
		return string(pw), nil
	}
	line, ok := readLine()
	if !ok {
		return "", errors.New("no password on standard input")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// openBrowser opens url in the platform default browser.
func openBrowser(url string) error {
	var name string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		name, args = "open", []string{url}
	case "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
	default:
		name, args = "xdg-open", []string{url}
	}
	return exec.Command(name, args...).Start() // #nosec G204 -- name is selected from fixed per-OS constants; no shell
}

func newServerCommand(configDir *string) *cobra.Command {
	serverCmd := &cobra.Command{Use: "server", Short: "Manage servers"}

	var mode string
	var port int
	var keyPath string
	var user string
	var loginUser string
	var loginPort int
	var loginKey string
	var loginPassword string
	var useSudo bool
	var noAgent bool
	var assumeYes bool
	var acceptNewHostKey string
	var enrollTTL string

	add := &cobra.Command{
		Use:   "add [name] [ip]",
		Short: "Add a server to the fleet",
		Args:  cobra.RangeArgs(0, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			scanner := bufio.NewScanner(cmd.InOrStdin())

			prompt := func(label, def string) string {
				if def != "" {
					fmt.Fprintf(cmd.OutOrStdout(), "%s [%s]: ", label, def)
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "%s: ", label)
				}
				scanner.Scan()
				v := strings.TrimSpace(scanner.Text())
				if v == "" {
					return def
				}
				return v
			}

			if pw, err := loginPasswordFromStdin(cmd, loginPassword); err != nil {
				return err
			} else if pw != "" {
				loginPassword = pw
			}
			acceptHostKey, expectedHostKey, err := parseAcceptNewHostKey(acceptNewHostKey)
			if err != nil {
				return err
			}
			if err := refuseDetachedFingerprint(args); err != nil {
				return err
			}
			// "~/.ssh/id_ed25519" from the web console's form, where no shell
			// expands it, and relative paths, which would later resolve
			// against whatever directory the loading process runs in
			// (FND-0529): both key paths are stored absolute.
			if loginKey, err = expandKeyPath(loginKey); err != nil {
				return fmt.Errorf("--login-key: %w", err)
			}
			if keyPath, err = expandKeyPath(keyPath); err != nil {
				return fmt.Errorf("--key: %w", err)
			}
			tokenTTL, err := parseEnrollTTL(enrollTTL)
			if err != nil {
				return fmt.Errorf("--ttl: %w", err)
			}

			name := ""
			address := ""
			if len(args) >= 1 {
				name = args[0]
			}
			if len(args) >= 2 {
				address = args[1]
			}

			// Enter interactive mode when name or address are missing.
			interactive := name == "" || address == ""
			if interactive {
				fmt.Fprintln(cmd.OutOrStdout(), "Adding a server — press Enter to accept defaults.")
				fmt.Fprintln(cmd.OutOrStdout())
			}
			if name == "" {
				name = prompt("Server name", "")
				if name == "" {
					return fmt.Errorf("server name is required")
				}
			}

			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			// A record that exists but cannot be read is still taken: adding
			// over it would replace the server it stands for.
			existingServers, unreadable, err := app.ListServerRecords()
			if err != nil {
				return err
			}
			for _, existing := range existingServers {
				if existing.Name == name {
					return fmt.Errorf("server %q already exists at %s:%d; retry its agent setup with 'fleet server bootstrap %s', or remove it with 'fleet server remove %s --force' before adding it again", name, safetext.Terminal(existing.Address, false), existing.Port, name, name)
				}
			}
			for _, problem := range unreadable {
				if problem.Name == name {
					return fmt.Errorf("a record for server %q already exists but cannot be read (%s); repair the file, or delete it with 'fleet server remove %s --force' before adding the server again", name, safetext.Terminal(problem.Error(), false), name)
				}
			}

			if address == "" {
				address = prompt("IP address or hostname", "")
				if address == "" {
					return fmt.Errorf("address is required")
				}
			}
			// Without --mode the controller's default_transport_mode applies
			// (D9); an interactive add offers it as the default.
			modeFromDefault := !cmd.Flags().Changed("mode")
			if modeFromDefault {
				mode = string(app.Config.DefaultMode)
				if mode == "" {
					mode = string(transport.ModeDirect)
				}
				if interactive {
					mode = prompt("Transport mode (direct/reverse)", mode)
				}
			}

			parsedMode, err := transport.ParseMode(mode)
			if err != nil {
				return err
			}
			if modeFromDefault && !interactive {
				fmt.Fprintf(cmd.OutOrStdout(), "Transport mode: %s (default_transport_mode; pass --mode to choose)\n", parsedMode)
			}

			// For direct mode: prompt for login credentials interactively
			// unless --no-agent was passed or credentials were given as flags.
			if parsedMode == transport.ModeDirect && !noAgent {
				if loginUser == "" && interactive {
					loginUser = prompt("Login user for agent install (--no-agent to skip)", "root")
				}
				if loginUser != "" && loginKey == "" && loginPassword == "" {
					if interactive {
						authChoice := prompt("Auth method — [K]ey or [P]assword", "K")
						if strings.EqualFold(strings.TrimSpace(authChoice), "p") ||
							strings.HasPrefix(strings.ToLower(authChoice), "p") {
							pw, err := promptLoginPassword(cmd, func() (string, bool) {
								if !scanner.Scan() {
									return "", false
								}
								return scanner.Text(), true
							})
							if err != nil {
								return err
							}
							loginPassword = pw
						} else {
							loginKey, err = expandKeyPath(prompt("Path to SSH private key", "~/.ssh/id_ed25519"))
							if err != nil {
								return fmt.Errorf("SSH private key path: %w", err)
							}
						}
					}
				}
				if loginUser != "" && loginPort == 22 && interactive && !cmd.Flags().Changed("login-port") {
					lps := prompt("Login SSH port", "22")
					lpi, err := strconv.Atoi(lps)
					if err != nil {
						return fmt.Errorf("invalid login port %q: must be 1-65535", lps)
					}
					loginPort = lpi
				}
				if loginUser != "" && !cmd.Flags().Changed("sudo") && interactive {
					s := prompt("Use sudo? (yes/no)", "no")
					useSudo = strings.HasPrefix(strings.ToLower(s), "y")
				}
			}
			// An omitted --port falls back to runtime.default_agent_port, then
			// 2222, so a fleet that runs its agents on a non-standard port does
			// not silently get 2222 on every add. Interactive direct-mode adds
			// ask, offering that default.
			if !cmd.Flags().Changed("port") {
				port = app.Config.Runtime.DefaultAgentPort
				if port == 0 {
					port = 2222
				}
				if interactive && parsedMode == transport.ModeDirect {
					ps := prompt("Agent SSH port", strconv.Itoa(port))
					pi, err := strconv.Atoi(ps)
					if err != nil || pi < 1 || pi > 65535 {
						return fmt.Errorf("invalid agent port %q: must be 1-65535", ps)
					}
					port = pi
				}
			}
			if port < 1 || port > 65535 {
				return fmt.Errorf("invalid agent port %d: must be 1-65535", port)
			}
			if loginUser != "" && (loginPort < 1 || loginPort > 65535) {
				return fmt.Errorf("invalid login port %d: must be 1-65535", loginPort)
			}

			limits, err := limitsOf(cmd, *configDir, app)
			if err != nil {
				return err
			}
			if err := errors.Join(limits.checkSignInKey(keyPath), limits.checkSignInKey(loginKey)); err != nil {
				return err
			}

			// Reverse-mode servers get a one-time enrollment token the agent must
			// present on first connect before its key is pinned (closes the
			// rogue-agent TOFU race).
			enrollSecret := ""
			fingerprint := ""
			if parsedMode == transport.ModeReverse || parsedMode == transport.ModePerNode {
				// A run from the web console's Control view must not print the
				// join secret into its run history (D5), however the mode was
				// chosen: --mode, the default_transport_mode, or a stdin
				// answer to the mode prompt (FND-0524).
				if webConsoleRun() {
					return errors.New("a reverse-mode server is added in a terminal (`fleet server add <name> <address> --mode reverse`): it prints a one-time join secret, which the web UI does not keep in its run history")
				}
				// Load the fingerprint before anything is saved: failing
				// after the add would leave a token nobody was shown
				// (FND-0527).
				if fingerprint, err = app.ControllerHostKeyFingerprint(); err != nil {
					return err
				}
				enrollSecret, err = core.GenerateEnrollSecretTTL(tokenTTL)
				if err != nil {
					return err
				}
			} else if cmd.Flags().Changed("ttl") {
				return errors.New("--ttl applies only to the enrollment token of a reverse-mode server")
			}

			autoInstall := loginUser != "" && parsedMode == transport.ModeDirect && !noAgent
			lp := loginPort
			if lp == 0 {
				lp = 22
			}
			// The agent binds its own SSH listener; on the login port it would
			// fight sshd for the socket, so refuse before touching the host.
			if autoInstall && port == lp {
				return fmt.Errorf("agent port %d is the login SSH port; choose a different --port for the agent", port)
			}
			if autoInstall {
				fmt.Fprintln(cmd.OutOrStdout())
				fmt.Fprintf(cmd.OutOrStdout(), "The following will be installed on %s (%s:%d):\n", name, address, lp)
				fmt.Fprintln(cmd.OutOrStdout(), "  • fleet-agent binary  →  /opt/cenvero-fleet/fleet-agent")
				fmt.Fprintf(cmd.OutOrStdout(), "  • agent endpoint  →  %s:%d\n", address, port)
				fmt.Fprintln(cmd.OutOrStdout(), "  • cenvero-fleet-agent.service  →  systemd unit (enabled on boot)")
				fmt.Fprintln(cmd.OutOrStdout(), "  • authorized_keys entry for this controller's public key")
				fmt.Fprintln(cmd.OutOrStdout())
				if assumeYes {
					// --yes: the caller already confirmed (the web console's
					// review step, or a script).
					fmt.Fprintln(cmd.OutOrStdout(), "Installing it (--yes).")
				} else {
					fmt.Fprintln(cmd.OutOrStdout(), "To skip, press Ctrl+C now or re-run with --no-agent.")
					fmt.Fprintf(cmd.OutOrStdout(), "Press Enter to continue: ")
					if !scanner.Scan() {
						if err := scanner.Err(); err != nil {
							return fmt.Errorf("read install confirmation: %w", err)
						}
						return fmt.Errorf("agent install confirmation canceled; server was not added (pass --yes to install without asking)")
					}
				}
			}

			if err := app.AddServer(core.ServerRecord{
				Name:         name,
				Address:      address,
				Mode:         parsedMode,
				Port:         port,
				User:         user,
				KeyPath:      keyPath,
				EnrollSecret: enrollSecret,
			}); err != nil {
				return err
			}

			if autoInstall {
				fmt.Fprintf(cmd.OutOrStdout(), "\nInstalling agent on %s...\n", name)
				// If the box was reinstalled/re-keyed since it was last pinned, a
				// changed bootstrap host key would otherwise hard-fail. With
				// --accept-new-host-key we re-pin automatically; on a terminal we ask.
				app.HostKeyChangedPrompt = resolveHostKeyPromptExpecting(cmd, acceptHostKey, expectedHostKey)
				app.ExpectedHostKey = expectedHostKey
				app.HostKeyChangeUnseen = acceptHostKey && expectedHostKey == ""
				app.InstallNote = printInstallNote(cmd)
				installCtx, stopInstall := signal.NotifyContext(cmd.Context(), os.Interrupt)
				defer stopInstall()
				installErr := app.AutoInstallAgentContext(installCtx, name, loginUser, loginKey, loginPassword, lp, useSudo)
				if installErr != nil {
					var completionErr *core.AgentInstallCompletionError
					if errors.As(installErr, &completionErr) {
						if completionErr.ManagedStateSaved {
							return fmt.Errorf("agent installed and running on %s and controller state is managed, but the audit event could not be written: %w", name, completionErr.Err)
						}
						return fmt.Errorf("agent installed remotely on %s, but controller state needs reconciliation: %w\n"+
							"Do not reinstall blindly; inspect 'fleet server show %s' and try 'fleet server reconnect %s'",
							name, completionErr.Err, name, name)
					}
					return fmt.Errorf("agent install failed; server %q remains registered at %s:%d with install status failed: %w\n%s",
						name, safetext.Terminal(address, false), port, installErr,
						installRetryHint(installErr, name, loginUser, loginKey, loginPassword != "", lp, port, useSudo))
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Agent installed and running. Connect with: fleet server reconnect %s\n", name)
			} else if parsedMode == transport.ModeDirect {
				record, _ := app.GetServer(name)
				fmt.Fprintln(cmd.OutOrStdout(), core.AgentInstallInstructions(record, parsedMode))
			}
			if enrollSecret != "" {
				fmt.Fprintln(cmd.OutOrStdout())
				fmt.Fprintf(cmd.OutOrStdout(), "Reverse-mode enrollment token (one-time, %s):\n\n  %s\n\n", enrollSecretExpiryText(enrollSecret), enrollSecret)
				fmt.Fprintf(cmd.OutOrStdout(), "Verified controller host-key fingerprint:\n\n  %s\n\n", fingerprint)
				fmt.Fprintf(cmd.OutOrStdout(), "Store the token in an owner-only file, then start the agent without exposing it in argv:\n  install -m 600 /dev/null /path/to/fleet-enroll.token\n  # write the token to that file securely\n  fleet-agent reverse --controller <addr> --server-name %s --controller-fingerprint %s --enroll-token-file /path/to/fleet-enroll.token\n\n", name, fingerprint)
				fmt.Fprintln(cmd.OutOrStdout(), "The agent removes the token file after authentication. Re-mint with 'fleet server enroll-token "+name+"'.")
			}
			return nil
		},
	}
	add.Flags().StringVar(&mode, "mode", "", "server transport mode (direct/reverse) (default: the controller's default_transport_mode)")
	add.Flags().IntVar(&port, "port", 0, "agent SSH port (after install) (default: runtime.default_agent_port, else 2222)")
	add.Flags().StringVar(&user, "user", "root", "agent SSH username")
	add.Flags().StringVar(&keyPath, "key", "", "SSH key path override")
	add.Flags().StringVar(&loginUser, "login-user", "", "login user for agent auto-install (e.g. root, ubuntu)")
	add.Flags().IntVar(&loginPort, "login-port", 22, "SSH port for login")
	add.Flags().StringVar(&loginKey, "login-key", "", "SSH private key for login")
	add.Flags().StringVar(&loginPassword, "login-password", "", "SSH password for login (use key auth when possible; other users can see command lines, so prefer --login-password-stdin)")
	add.Flags().Bool("login-password-stdin", false, "read the SSH login password from the first line of standard input")
	add.Flags().BoolVar(&useSudo, "sudo", false, "use sudo for agent install commands")
	add.Flags().BoolVar(&noAgent, "no-agent", false, "skip agent auto-install")
	add.Flags().BoolVarP(&assumeYes, "yes", "y", false, "install the agent without asking to confirm")
	add.Flags().StringVar(&acceptNewHostKey, "accept-new-host-key", "", "re-pin a changed bootstrap SSH host key without prompting; give the fingerprint you verified out of band (--accept-new-host-key=SHA256:..., with '=') to re-pin only that key, also on a first connection")
	add.Flags().Lookup("accept-new-host-key").NoOptDefVal = acceptHostKeyAny
	add.Flags().StringVar(&enrollTTL, "ttl", defaultEnrollTTL, "how long a reverse-mode server's enrollment token stays valid (with a unit: 30m, 12h, 7d; at most 365d)")

	serverCmd.AddCommand(add)
	var listFormat string
	var listShowSecret bool
	list := &cobra.Command{
		Use:   "list",
		Short: "List servers",
		// No positionals: a server name here would be ignored, yet the RBAC
		// scope check would vet it as the target.
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			servers, unreadable, err := app.ListServerRecords()
			if err != nil {
				return err
			}
			servers, err = serverRecordsForOutput(cmd, *configDir, servers)
			if err != nil {
				return err
			}
			servers = withoutEnrollSecrets(servers, listShowSecret)
			unreadable, err = unreadableRecordsForOutput(cmd, *configDir, unreadable)
			if err != nil {
				return err
			}
			if strings.EqualFold(listFormat, "table") {
				return writeServerTableWithProblems(cmd, servers, unreadable)
			}
			// stdout stays a JSON array of records; records that could not be
			// read are named on stderr.
			writeUnreadableServerRecords(cmd.ErrOrStderr(), unreadable)
			return writeJSON(cmd, servers)
		},
	}
	list.Flags().StringVar(&listFormat, "format", "table", "output format: table or json")
	list.Flags().BoolVar(&listShowSecret, "show-secret", false, "include pending reverse-mode enrollment secrets in the output (hidden by default)")
	serverCmd.AddCommand(list)
	var showSecret bool
	showCmd := &cobra.Command{
		Use:               "show <name>",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Show a server definition",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			server, err := app.GetServer(args[0])
			if err != nil {
				return err
			}
			server, err = serverRecordForOutput(cmd, *configDir, server)
			if err != nil {
				return err
			}
			return writeJSON(cmd, serverShowOutput(server, showSecret))
		},
	}
	showCmd.Flags().BoolVar(&showSecret, "show-secret", false, "include a pending reverse-mode enrollment secret in the output (hidden by default)")
	serverCmd.AddCommand(showCmd)
	serverCmd.AddCommand(&cobra.Command{
		Use:               "metrics <name>",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Collect a live metrics snapshot from a server",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			snapshot, err := app.CollectMetrics(args[0])
			if err != nil {
				return err
			}
			return writeJSON(cmd, snapshot)
		},
	})
	removeCmd := &cobra.Command{
		Use:               "remove <name>",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Remove a server (and tear down its agent if managed)",
		Long: `Removes a server from the fleet.

If the agent is managed, fleet asks it over its existing connection to remove
its systemd service, binary, and state directory, and waits for it to stop.
No login credentials are needed. If the agent cannot be reached, fleet falls
back to SSH with the stored login credentials.

If the server is unreachable or credentials have changed, use one of:

  --force          Delete the server record without touching the agent.
  --via-ssh        Tear down over SSH with different credentials.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			force, _ := cmd.Flags().GetBool("force")
			viaSSH, _ := cmd.Flags().GetBool("via-ssh")
			loginUser, _ := cmd.Flags().GetString("login-user")
			loginKey, _ := cmd.Flags().GetString("login-key")
			loginPassword, _ := cmd.Flags().GetString("login-password")
			loginPort, _ := cmd.Flags().GetInt("login-port")
			if pw, err := loginPasswordFromStdin(cmd, loginPassword); err != nil {
				return err
			} else if pw != "" {
				loginPassword = pw
			}

			if viaSSH {
				var err error
				loginUser, loginKey, loginPassword, err = promptTeardownCredentials(cmd, loginUser, loginKey, loginPassword)
				if err != nil {
					return err
				}
			}

			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			limits, err := limitsOf(cmd, *configDir, app)
			if err != nil {
				return err
			}
			if err := limits.checkSignInKey(loginKey); err != nil {
				return err
			}

			return app.RemoveServerWithOptions(args[0], core.RemoveOptions{
				Force:         force,
				OverrideSSH:   viaSSH,
				LoginUser:     loginUser,
				LoginKey:      loginKey,
				LoginPassword: loginPassword,
				LoginPort:     loginPort,
			})
		},
	}
	removeCmd.Flags().Bool("force", false, "delete server record from controller without touching the agent")
	removeCmd.Flags().Bool("via-ssh", false, "retry agent teardown via SSH with the credentials below")
	removeCmd.Flags().String("login-user", "", "SSH login user for teardown (--via-ssh)")
	removeCmd.Flags().String("login-key", "", "SSH private key path for teardown (--via-ssh)")
	removeCmd.Flags().String("login-password", "", "SSH password for teardown (--via-ssh; prefer --login-password-stdin)")
	removeCmd.Flags().Bool("login-password-stdin", false, "read the SSH password for teardown from the first line of standard input")
	removeCmd.Flags().Int("login-port", 0, "SSH port for teardown (--via-ssh, default 22)")
	serverCmd.AddCommand(removeCmd)
	var reconnectAcceptHost string
	reconnect := &cobra.Command{
		Use:               "reconnect <name>",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Reconnect to a server and optionally accept a new host key",
		Args: func(cmd *cobra.Command, args []string) error {
			if err := refuseDetachedFingerprint(args); err != nil {
				return err
			}
			return cobra.ExactArgs(1)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			accept, expected, err := parseAcceptNewHostKey(reconnectAcceptHost)
			if err != nil {
				return err
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			if accept && expected == "" {
				warnBlindHostKeyRepin(cmd)
			}
			if err := app.ReconnectServerExpecting(args[0], accept, expected); err != nil {
				return err
			}
			server, err := app.GetServer(args[0])
			if err != nil {
				return err
			}
			server, err = serverRecordForOutput(cmd, *configDir, server)
			if err != nil {
				return err
			}
			// Never the pending enrollment secret: `server show --show-secret`
			// prints it on request (FND-0522).
			return writeJSON(cmd, server.WithoutEnrollSecret())
		},
	}
	reconnect.Flags().StringVar(&reconnectAcceptHost, "accept-new-host-key", "", "accept a replacement host key; give the fingerprint you verified out of band (--accept-new-host-key=SHA256:..., with '=') to accept only that key")
	reconnect.Flags().Lookup("accept-new-host-key").NoOptDefVal = acceptHostKeyAny
	serverCmd.AddCommand(reconnect)
	serverCmd.AddCommand(&cobra.Command{
		Use:               "mode <name> <mode>",
		ValidArgsFunction: serverNameCompAt(configDir, 0),
		Short:             "Change the transport mode for a server",
		Args:              cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			mode, err := transport.ParseMode(args[1])
			if err != nil {
				return err
			}
			return app.SetServerMode(args[0], mode)
		},
	})

	var (
		bootstrapLoginUser   string
		bootstrapLoginPort   int
		bootstrapLoginKey    string
		bootstrapAgentBinary string
		bootstrapListenAddr  string
		bootstrapController  string
		bootstrapServiceName string
		bootstrapUseSudo     bool
		bootstrapAcceptHost  string
		bootstrapPrintScript bool
		bootstrapTTL         string
	)
	bootstrapCmd := &cobra.Command{
		Use:   "bootstrap <name>",
		Short: "Install and configure a Linux fleet-agent service on a remote host",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			acceptHost, expectedHost, err := parseAcceptNewHostKey(bootstrapAcceptHost)
			if err != nil {
				return err
			}
			if err := refuseDetachedFingerprint(args); err != nil {
				return err
			}
			ttl, err := parseEnrollTTL(bootstrapTTL)
			if err != nil {
				return fmt.Errorf("--ttl: %w", err)
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()

			// A changed bootstrap host key re-pins automatically with
			// --accept-new-host-key (only the given fingerprint, when one is
			// given), prompts (y/N) on a terminal, else fail-closed.
			app.HostKeyChangedPrompt = resolveHostKeyPromptExpecting(cmd, acceptHost, expectedHost)
			app.ExpectedHostKey = expectedHost
			app.HostKeyChangeUnseen = acceptHost && expectedHost == ""
			app.InstallNote = printInstallNote(cmd)

			limits, err := limitsOf(cmd, *configDir, app)
			if err != nil {
				return err
			}
			if err := errors.Join(limits.checkAgentBinary(bootstrapAgentBinary), limits.checkSignInKey(bootstrapLoginKey)); err != nil {
				return err
			}

			result, err := app.BootstrapServer(args[0], core.BootstrapOptions{
				LoginUser:         bootstrapLoginUser,
				LoginPort:         bootstrapLoginPort,
				LoginKeyPath:      bootstrapLoginKey,
				AgentBinaryPath:   bootstrapAgentBinary,
				Local:             limits.access(),
				AgentListenAddr:   bootstrapListenAddr,
				ControllerAddress: bootstrapController,
				ServiceName:       bootstrapServiceName,
				// The prompt above decides; never force a blind re-pin when a
				// fingerprint was given.
				AcceptNewHostKey: acceptHost && expectedHost == "",
				UseSudo:          bootstrapUseSudo,
				PrintScript:      bootstrapPrintScript,
				EnrollTTL:        ttl,
			})
			if err != nil {
				return err
			}
			if bootstrapPrintScript {
				_, err = fmt.Fprint(cmd.OutOrStdout(), result.Script)
				return err
			}
			return writeJSON(cmd, result)
		},
	}
	bootstrapCmd.Flags().StringVar(&bootstrapLoginUser, "login-user", "", "SSH login user used to bootstrap the remote host")
	bootstrapCmd.Flags().IntVar(&bootstrapLoginPort, "login-port", 0, "SSH port used for bootstrap login (default: stored port or 22)")
	bootstrapCmd.Flags().StringVar(&bootstrapLoginKey, "login-key", "", "SSH private key used for the bootstrap login")
	bootstrapCmd.Flags().StringVar(&bootstrapAgentBinary, "agent-binary", "", "local fleet-agent binary to upload")
	bootstrapCmd.Flags().StringVar(&bootstrapListenAddr, "listen", "", "agent listen address for direct mode")
	bootstrapCmd.Flags().StringVar(&bootstrapController, "controller", "", "reachable controller address for reverse mode")
	bootstrapCmd.Flags().StringVar(&bootstrapServiceName, "service-name", "", "systemd service name for the deployed agent")
	bootstrapCmd.Flags().BoolVar(&bootstrapUseSudo, "sudo", true, "run install steps with sudo on the remote host")
	bootstrapCmd.Flags().StringVar(&bootstrapAcceptHost, "accept-new-host-key", "", "accept a replacement bootstrap SSH host key; give the fingerprint you verified out of band (--accept-new-host-key=SHA256:..., with '=') to accept only that key, also on a first connection")
	bootstrapCmd.Flags().Lookup("accept-new-host-key").NoOptDefVal = acceptHostKeyAny
	bootstrapCmd.Flags().StringVar(&bootstrapTTL, "ttl", defaultEnrollTTL, "how long a reverse-mode server's enrollment token stays valid when this command has to mint one (with a unit: 30m, 12h, 7d; at most 365d)")
	bootstrapCmd.Flags().BoolVar(&bootstrapPrintScript, "print-script", false, "print the generated bootstrap script instead of executing it")
	serverCmd.AddCommand(bootstrapCmd)
	var enrollTokenTTL string
	enrollTokenCmd := &cobra.Command{
		Use:   "enroll-token <name>",
		Short: "Mint a fresh one-time reverse-mode enrollment token for a server",
		Long: "Generate a new enrollment token for a reverse-mode server — e.g. to re-enroll\n" +
			"an agent after a key loss, or for a server registered before tokens existed.\n" +
			"The agent must present it on its next first-connect via --enroll-token-file; it is\n" +
			"consumed once the agent's key is pinned. It replaces any token still pending\n" +
			"and expires after --ttl (default 7d).",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ttl, err := parseEnrollTTL(enrollTokenTTL)
			if err != nil {
				return fmt.Errorf("--ttl: %w", err)
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			server, err := app.GetServer(args[0])
			if err != nil {
				return err
			}
			if server.Mode != transport.ModeReverse && server.Mode != transport.ModePerNode {
				return fmt.Errorf("server %q is not a reverse-mode server", args[0])
			}
			// The fingerprint first: failing after the save would replace the
			// pending token with one nobody was shown (FND-0527).
			fingerprint, err := app.ControllerHostKeyFingerprint()
			if err != nil {
				return err
			}
			secret, err := core.GenerateEnrollSecretTTL(ttl)
			if err != nil {
				return err
			}
			if err := app.UpdateServer(args[0], func(server *core.ServerRecord) error {
				server.EnrollSecret = secret
				return nil
			}); err != nil {
				return err
			}
			// A new enrollment credential is an access grant: audit it (never
			// the token itself).
			if err := app.Audit("server.enroll_token", args[0], enrollSecretExpiryText(secret)); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: the token was saved, but the audit entry could not be written: %v\n", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "New enrollment token for %s (one-time, %s):\n\n  %s\n\nController fingerprint:\n\n  %s\n\nStore the token in a 0600 file and use --enroll-token-file with --controller-fingerprint %s.\n", args[0], enrollSecretExpiryText(secret), secret, fingerprint, fingerprint)
			return nil
		},
	}
	enrollTokenCmd.Flags().StringVar(&enrollTokenTTL, "ttl", defaultEnrollTTL, "how long the token stays valid (with a unit: 30m, 12h, 7d; at most 365d)")
	serverCmd.AddCommand(enrollTokenCmd)
	return serverCmd
}

// promptTeardownCredentials asks `server remove --via-ssh` for whatever
// login credential the flags left out. Every answer comes from one reader
// over the command's stdin (FND-0526): a scanner per prompt over os.Stdin
// buffered the piped answers of the later prompts and lost them, so the
// teardown ran with the default key instead of the operator's choice. A
// password that cannot be read is an error, never an empty password. Key
// paths are made absolute.
func promptTeardownCredentials(cmd *cobra.Command, loginUser, loginKey, loginPassword string) (string, string, string, error) {
	scanner := bufio.NewScanner(cmd.InOrStdin())
	readLine := func() (string, bool) {
		if !scanner.Scan() {
			return "", false
		}
		return scanner.Text(), true
	}
	out := cmd.OutOrStdout()
	if loginUser == "" {
		fmt.Fprint(out, "Login user for SSH teardown: ")
		line, _ := readLine()
		loginUser = strings.TrimSpace(line)
		if loginUser == "" {
			return "", "", "", errors.New("--login-user is required with --via-ssh")
		}
	}
	if loginKey == "" && loginPassword == "" {
		fmt.Fprint(out, "Auth method — [K]ey or [P]assword [K]: ")
		line, ok := readLine()
		if !ok {
			return "", "", "", errors.New("no answer to the auth method prompt on standard input; pass --login-key or --login-password-stdin")
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "p") {
			pw, err := promptLoginPassword(cmd, readLine)
			if err != nil {
				return "", "", "", err
			}
			return loginUser, "", pw, nil
		}
		fmt.Fprint(out, "Path to SSH private key [~/.ssh/id_ed25519]: ")
		line, _ = readLine()
		loginKey = strings.TrimSpace(line)
		if loginKey == "" {
			loginKey = "~/.ssh/id_ed25519"
		}
	}
	key, err := expandKeyPath(loginKey)
	if err != nil {
		return "", "", "", fmt.Errorf("SSH private key path: %w", err)
	}
	return loginUser, key, loginPassword, nil
}

// defaultEnrollTTL is the --ttl default of the commands that mint reverse
// enrollment tokens (D14: 7 days).
const defaultEnrollTTL = "7d"

// maxEnrollTTL is the longest --ttl accepted.
const maxEnrollTTL = 365 * 24 * time.Hour

// parseEnrollTTL reads a --ttl value under the D4 duration rules: a unit is
// required (30m, 12h, 7d, 2w; a bare number is refused), the value must be
// positive, and at most 365 days.
func parseEnrollTTL(s string) (time.Duration, error) {
	v := strings.TrimSpace(s)
	if v == "" {
		return 0, errors.New("give a duration such as 12h or 7d")
	}
	d, err := core.ParseFlexDuration(v)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, fmt.Errorf("%q: an enrollment token needs a lifetime above zero", v)
	}
	if d > maxEnrollTTL {
		return 0, fmt.Errorf("%q is longer than the 365d maximum", v)
	}
	return d, nil
}

// enrollSecretExpiryText says when a pending enrollment token expires.
func enrollSecretExpiryText(secret string) string {
	if expires, ok := core.EnrollSecretExpiry(secret); ok {
		return "expires " + expires.UTC().Format(time.RFC3339)
	}
	return "no expiry: minted before enrollment tokens expired"
}

// serverShowRecord is `server show` output: the record, plus when its
// pending enrollment token expires (D14), worked out before the secret
// itself is left out.
type serverShowRecord struct {
	core.ServerRecord
	EnrollSecretExpires string `json:"enroll_secret_expires,omitempty"`
}

func serverShowOutput(record core.ServerRecord, showSecret bool) serverShowRecord {
	out := serverShowRecord{ServerRecord: withoutEnrollSecrets([]core.ServerRecord{record}, showSecret)[0]}
	if record.EnrollSecret == "" {
		return out
	}
	if expires, ok := core.EnrollSecretExpiry(record.EnrollSecret); ok {
		out.EnrollSecretExpires = expires.UTC().Format(time.RFC3339)
	} else {
		out.EnrollSecretExpires = "never"
	}
	return out
}

// expandKeyPath makes an SSH key path given on the command line, at a
// prompt or by the web console's form absolute: a leading ~ (or ~/) is the
// controller user's home, and a relative path is resolved here, so the
// stored path means the same file whichever process later loads it
// (FND-0529).
func expandKeyPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	if p == "~" || strings.HasPrefix(p, "~/") || (runtime.GOOS == "windows" && strings.HasPrefix(p, `~\`)) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("expand %q: %w", p, err)
		}
		p = filepath.Join(home, p[1:])
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("resolve %q: %w", p, err)
	}
	return abs, nil
}

// withoutEnrollSecrets drops pending reverse-mode enrollment secrets from
// records about to be printed, unless show is set (--show-secret). The secret
// lets an agent join as that server, and output is often kept: a terminal's
// scrollback, a log, the web console's run history.
func withoutEnrollSecrets(records []core.ServerRecord, show bool) []core.ServerRecord {
	if show {
		return records
	}
	out := make([]core.ServerRecord, len(records))
	for i, r := range records {
		out[i] = r.WithoutEnrollSecret()
	}
	return out
}

// unreadableRecordsForOutput keeps, for a server-scoped token, only the
// unreadable records of servers in its scope.
func unreadableRecordsForOutput(cmd *cobra.Command, configDir string, problems []core.UnreadableServerRecord) ([]core.UnreadableServerRecord, error) {
	if len(problems) == 0 {
		return problems, nil
	}
	token, err := currentVerifiedToken(cmd, configDir)
	if err != nil {
		return nil, err
	}
	if token == nil || !token.IsScoped() {
		return problems, nil
	}
	tags := core.NewTagStore(configDir)
	kept := problems[:0:0]
	for _, p := range problems {
		inScope, err := token.ServerInScope(p.Name, tags)
		if err != nil {
			return nil, fmt.Errorf("denied: %w", err)
		}
		if inScope {
			kept = append(kept, p)
		}
	}
	return kept, nil
}

// writeUnreadableServerRecords names each server record that could not be
// read, with how to repair or remove it.
func writeUnreadableServerRecords(w io.Writer, problems []core.UnreadableServerRecord) {
	for _, p := range problems {
		name := safetext.Terminal(p.Name, false)
		fmt.Fprintf(w, "unreadable: %s; repair the file, or delete the record with 'fleet server remove %s --force'\n", safetext.Terminal(p.Error(), false), name)
	}
}

// installRetryHint is the next step printed after a failed agent install by
// `server add`. It depends on why the install failed: a refused host key must
// be verified before anything re-pins it, and `server bootstrap` cannot log in
// with a password.
func installRetryHint(installErr error, name, loginUser, loginKey string, usedPassword bool, loginPort, agentPort int, useSudo bool) string {
	var mismatch *transport.HostKeyMismatchError
	if errors.As(installErr, &mismatch) || strings.Contains(strings.ToLower(installErr.Error()), "host key") {
		presented := "the fingerprint you verified"
		if mismatch != nil && mismatch.Presented != "" {
			presented = mismatch.Presented
		}
		return fmt.Sprintf("The server's SSH host key was refused: it is not the key pinned for it, which can mean a man-in-the-middle. "+
			"Check the host key on the server itself (e.g. `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` on its console). "+
			"Only if it matches, retry with 'fleet server bootstrap %s --login-user %s --login-port %d --listen 0.0.0.0:%d --sudo=%t --accept-new-host-key=%s'; "+
			"otherwise remove it with 'fleet server remove %s --force'",
			name, loginUser, loginPort, agentPort, useSudo, presented, name)
	}
	if usedPassword {
		return fmt.Sprintf("'fleet server bootstrap' cannot log in with a password. Remove the server with 'fleet server remove %s --force' and add it again "+
			"(pass the password with --login-password-stdin), or retry with 'fleet server bootstrap %s --login-user %s --login-port %d --login-key <key> --listen 0.0.0.0:%d --sudo=%t' if the host accepts an SSH key",
			name, name, loginUser, loginPort, agentPort, useSudo)
	}
	keyFlag := ""
	if loginKey != "" {
		keyFlag = " --login-key " + loginKey
	}
	return fmt.Sprintf("Retry with 'fleet server bootstrap %s --login-user %s --login-port %d%s --listen 0.0.0.0:%d --sudo=%t', or remove it with 'fleet server remove %s --force' and add it again",
		name, loginUser, loginPort, keyFlag, agentPort, useSudo, name)
}

func newServiceCommand(configDir *string) *cobra.Command {
	serviceCmd := &cobra.Command{Use: "service", Short: "Manage tracked services"}
	var logPath string
	var critical bool

	serviceCmd.AddCommand(&cobra.Command{
		Use:   "list <server>",
		Short: "List services discovered on a server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			services, err := app.ListServices(args[0])
			if err != nil {
				return err
			}
			return writeJSON(cmd, services)
		},
	})

	add := &cobra.Command{
		Use:   "add <server> <name>",
		Short: "Add a service to a server definition",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			return app.AddService(args[0], args[1], logPath, critical)
		},
	}
	add.Flags().StringVar(&logPath, "log", "", "service log path")
	add.Flags().BoolVar(&critical, "critical", false, "mark the service as critical")
	serviceCmd.AddCommand(add)

	for _, action := range []string{"start", "stop", "restart"} {
		action := action
		var confirm bool
		c := &cobra.Command{
			Use:   action + " <server> <name>",
			Short: titleAction(action) + " a tracked service",
			Args:  cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				app, err := openApp(*configDir)
				if err != nil {
					return err
				}
				defer app.Close()
				return app.ControlService(args[0], args[1], action, confirm)
			},
		}
		addConfirmFlag(c, &confirm)
		serviceCmd.AddCommand(c)
	}

	logsCmd := &cobra.Command{
		Use:   "logs <server> <name>",
		Short: "Read a tracked service log over the live transport",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			search, _ := cmd.Flags().GetString("search")
			exportPath, _ := cmd.Flags().GetString("export")
			tailLines, _ := cmd.Flags().GetInt("lines")
			follow, _ := cmd.Flags().GetBool("follow")
			cached, _ := cmd.Flags().GetBool("cached")
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			limits, err := logExportLimits(cmd, *configDir, app, exportPath)
			if err != nil {
				return err
			}
			if cached && follow {
				return fmt.Errorf("--cached cannot be combined with --follow")
			}
			if cached {
				result, err := app.ReadCachedServiceLogs(args[0], args[1], search, tailLines)
				if err != nil {
					return err
				}
				return writeLogOutput(cmd, result, exportPath, limits)
			}
			if follow {
				ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
				defer stop()
				return followServiceLogs(ctx, cmd, app, args[0], args[1], search, tailLines, exportPath, limits)
			}
			result, err := app.ReadServiceLogs(args[0], args[1], search, tailLines, follow)
			if err != nil {
				return err
			}
			return writeLogOutput(cmd, result, exportPath, limits)
		},
	}
	logsCmd.Flags().Bool("follow", false, "follow the remote log")
	logsCmd.Flags().String("search", "", "filter log lines by substring")
	logsCmd.Flags().Int("lines", 200, "maximum number of lines to return")
	logsCmd.Flags().String("export", "", "write log output to a file")
	logsCmd.Flags().Bool("cached", false, "read the controller's aggregated cached copy instead of the live remote log")
	serviceCmd.AddCommand(logsCmd)
	return serviceCmd
}

// logExportLimits vets a --export path of `logs` / `service logs`
// before anything is written (FND-0531): a scoped token or a web console
// run gets the full protected-location guard, and every run is refused the
// controller's own files (its config directory, keys, logs and data), which
// the export would truncate: an audit log or a server record replaced by a
// log listing. The file is then written with the limits returned.
func logExportLimits(cmd *cobra.Command, configDir string, app *core.App, exportPath string) (*localLimits, error) {
	if exportPath == "" {
		return nil, nil
	}
	limits, err := limitsOf(cmd, configDir, app)
	if err != nil {
		return nil, err
	}
	if err := limits.checkPath(exportPath, localUse{write: true}); err != nil {
		return nil, err
	}
	if controllerOwnPath(app, exportPath) {
		return nil, fmt.Errorf("--export %s: refused: %w", exportPath, errControllerFiles)
	}
	return limits, nil
}

// controllerOwnPath reports whether p is in the controller's config
// directory or one of its configured data, log, key or database locations.
// (Unlike webui.PathGuard it needs no server record, so an unreadable
// record does not refuse every path.)
func controllerOwnPath(app *core.App, p string) bool {
	cfg := app.Config
	dirs := []string{app.ConfigDir, cfg.ConfigDir, cfg.Crypto.KnownHostsPath, cfg.Crypto.RotationDirectory,
		cfg.Runtime.DataDir, cfg.Runtime.LogDir, cfg.Runtime.AggregatedLogDir,
		cfg.Database.SQLite.StatePath, cfg.Database.SQLite.MetricsPath, cfg.Database.SQLite.EventsPath}
	for _, dir := range dirs {
		if dir != "" && pathWithin(dir, p) {
			return true
		}
	}
	return false
}

func newLogsCommand(configDir *string) *cobra.Command {
	var exportPath string
	var search string
	var server string
	var service string
	var last string
	var follow bool
	var cached bool

	cmd := &cobra.Command{
		Use:   "logs",
		Short: "Read audit logs or remote service logs",
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			limits, err := logExportLimits(cmd, *configDir, app, exportPath)
			if err != nil {
				return err
			}
			if cached && (server == "" || service == "") {
				return fmt.Errorf("--cached requires both --server and --service")
			}
			var since time.Time
			if cmd.Flags().Changed("last") {
				if server != "" && service != "" {
					return fmt.Errorf("--last filters the audit log; for the log of a service use `fleet journal <server> --unit <name> --since`")
				}
				window, err := core.ParseFlexDuration(last)
				if err != nil {
					return fmt.Errorf("--last: %w", err)
				}
				since = time.Now().Add(-window)
			}
			if server != "" && service != "" {
				if cached && follow {
					return fmt.Errorf("--cached cannot be combined with --follow")
				}
				if cached {
					result, err := app.ReadCachedServiceLogs(server, service, search, 200)
					if err != nil {
						return err
					}
					return writeLogOutput(cmd, result, exportPath, limits)
				}
				if follow {
					ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
					defer stop()
					return followServiceLogs(ctx, cmd, app, server, service, search, 200, exportPath, limits)
				}
				result, err := app.ReadServiceLogs(server, service, search, 200, false)
				if err != nil {
					return err
				}
				return writeLogOutput(cmd, result, exportPath, limits)
			}
			if follow {
				return fmt.Errorf("--follow currently requires both --server and --service")
			}
			entries, err := app.AuditEntries()
			if err != nil {
				return err
			}
			// Each filter applies on its own (they used to work only together
			// with --search, so `--server web-01` alone returned the whole log).
			if search != "" || server != "" || service != "" || !since.IsZero() {
				filtered := entries[:0]
				for _, entry := range entries {
					if !entry.Timestamp.Before(since) && auditEntryMatches(entry, search, server, service) {
						filtered = append(filtered, entry)
					}
				}
				entries = filtered
			}
			if exportPath == "" {
				return writeJSON(cmd, entries)
			}
			data, err := json.MarshalIndent(entries, "", "  ")
			if err != nil {
				return err
			}
			return limits.writeExport(exportPath, append(data, '\n'), false)
		},
	}
	cmd.Flags().StringVar(&server, "server", "", "filter by server name (the entry's target names this server)")
	cmd.Flags().StringVar(&service, "service", "", "filter by service name (the entry's target is <server>/<service>)")
	cmd.Flags().StringVar(&search, "search", "", "case-insensitive text to find in an entry's action, target, operator or details")
	cmd.Flags().StringVar(&last, "last", "", "only audit entries of the last period, e.g. 30m, 12h or 7d")
	cmd.Flags().StringVar(&exportPath, "export", "", "write results to a file")
	cmd.Flags().BoolVar(&follow, "follow", false, "follow a remote service log when --server and --service are set")
	cmd.Flags().BoolVar(&cached, "cached", false, "read the controller's aggregated cached copy when --server and --service are set")
	return cmd
}

// auditEntryMatches applies `fleet logs` filters to an audit entry's decoded
// fields (FND-0528): --search is a case-insensitive substring of its action,
// target, operator or details, as written (not their JSON encoding, which
// escapes <, >, & and quotes, nor the field names or hashes). --server and
// --service match the target exactly: a target is a server name, a
// "<server>/<service>" (or "<server>/<port>") pair, a comma-separated list
// of those, or "<src> -> <dst>"; --service
// also matches a service=<name> field in the details.
func auditEntryMatches(entry logs.AuditEntry, search, server, service string) bool {
	if search != "" {
		needle := strings.ToLower(search)
		found := false
		for _, field := range []string{entry.Action, entry.Target, entry.Operator, entry.Details} {
			if strings.Contains(strings.ToLower(field), needle) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if server == "" && service == "" {
		return true
	}
	for _, part := range strings.FieldsFunc(strings.ReplaceAll(entry.Target, "->", ","), func(r rune) bool { return r == ',' }) {
		srv, svc, _ := strings.Cut(strings.TrimSpace(part), "/")
		if server != "" && !strings.EqualFold(srv, server) {
			continue
		}
		if service != "" && !strings.EqualFold(svc, service) && !detailsNameService(entry.Details, service) {
			continue
		}
		return true
	}
	return false
}

// detailsNameService reports whether audit details carry service=<name>
// as a whole field.
func detailsNameService(details, service string) bool {
	for _, field := range strings.Fields(details) {
		if v, ok := strings.CutPrefix(field, "service="); ok && strings.EqualFold(strings.Trim(v, `"`), service) {
			return true
		}
	}
	return false
}

func newPortCommand(configDir *string) *cobra.Command {
	portCmd := &cobra.Command{Use: "port", Short: "Manage live firewall-exposed ports"}
	portCmd.AddCommand(&cobra.Command{
		Use:   "list <server>",
		Short: "List open ports for a server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			ports, err := app.ListPorts(args[0])
			if err != nil {
				return err
			}
			return writeJSON(cmd, ports)
		},
	})
	for _, action := range []string{"open", "close"} {
		action := action
		var forceConsole, confirm bool
		c := &cobra.Command{
			Use:   action + " <server> <port>",
			Short: titleAction(action) + " a tracked port",
			Args:  cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				port, err := strconv.Atoi(args[1])
				if err != nil {
					return err
				}
				app, err := openApp(*configDir)
				if err != nil {
					return err
				}
				defer app.Close()
				return app.SetPortGuarded(args[0], port, action == "open", core.FirewallGuardOptions{Confirmed: confirm, ForceIHaveConsole: forceConsole})
			},
		}
		addConfirmFlag(c, &confirm)
		if action == "close" {
			c.Long = "Close a port on the server's firewall. Closing the port fleet reaches a direct-mode\n" +
				"agent through is refused: it would lock fleet out of the agent."
			addForceConsoleFlag(c, &forceConsole)
		}
		portCmd.AddCommand(c)
	}
	return portCmd
}

func newFirewallCommand(configDir *string) *cobra.Command {
	firewallCmd := &cobra.Command{Use: "firewall", Short: "Manage live firewall state"}
	firewallCmd.AddCommand(&cobra.Command{
		Use:   "status <server>",
		Short: "Show firewall state for a server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			state, err := app.FirewallStatus(args[0])
			if err != nil {
				return err
			}
			return writeJSON(cmd, state)
		},
	})
	for _, action := range []string{"enable", "disable"} {
		action := action
		var forceConsole, confirm bool
		c := &cobra.Command{
			Use:   action + " <server>",
			Short: titleAction(action) + " a server firewall",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				app, err := openApp(*configDir)
				if err != nil {
					return err
				}
				defer app.Close()
				return app.SetFirewallGuarded(args[0], action == "enable", core.FirewallGuardOptions{Confirmed: confirm, ForceIHaveConsole: forceConsole})
			},
		}
		addConfirmFlag(c, &confirm)
		if action == "enable" {
			c.Long = "Enable the server's firewall. fleet first reads the rules that will be in force and\n" +
				"refuses unless the agent stays reachable: in direct mode the agent's port must be\n" +
				"allowed (the error names the command to run first, e.g. `fleet port open web-01 2222`);\n" +
				"in reverse mode established/related and outgoing traffic must stay allowed."
			addForceConsoleFlag(c, &forceConsole)
		}
		firewallCmd.AddCommand(c)
	}
	var forceConsole, confirm bool
	add := &cobra.Command{
		Use:   "add <server> <rule>",
		Short: "Add a firewall rule to the tracked state",
		Long: "Add a ufw rule. Rules that would deny, reject or rate-limit the port fleet reaches a\n" +
			"direct-mode agent through, and rules fleet cannot read, are refused. For agents that accept\n" +
			"rules blocking by address without a port (the current agent does not), such a rule goes\n" +
			"through only once the agent port is allowed ahead of it.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			return app.AddFirewallRuleGuarded(args[0], args[1], core.FirewallGuardOptions{Confirmed: confirm, ForceIHaveConsole: forceConsole})
		},
	}
	addForceConsoleFlag(add, &forceConsole)
	addConfirmFlag(add, &confirm)
	firewallCmd.AddCommand(add)
	return firewallCmd
}

func newAlertsCommand(configDir *string) *cobra.Command {
	var severity string
	var server string
	alertsCmd := &cobra.Command{
		Use:   "alerts",
		Short: "List alerts",
		Args:  noUnknownSubcommand,
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			list, err := app.ListAlerts(server, severity)
			if err != nil {
				return err
			}
			if list == nil {
				list = []alerts.Alert{} // `[]`, not `null`, when there are none
			}
			return writeJSON(cmd, list)
		},
	}
	alertsCmd.Flags().StringVar(&severity, "severity", "", "filter by severity")
	alertsCmd.Flags().StringVar(&server, "server", "", "filter by server name")
	alertsCmd.AddCommand(&cobra.Command{
		Use:   "ack <alert-id>",
		Short: "Acknowledge an alert",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			return app.AckAlert(args[0])
		},
	})
	var suppressFor time.Duration
	suppressCmd := &cobra.Command{
		Use:   "suppress <alert-id>",
		Short: "Suppress alert notifications for a period of time",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			return app.SuppressAlert(args[0], suppressFor)
		},
	}
	suppressCmd.Flags().DurationVar(&suppressFor, "for", 6*time.Hour, "how long to suppress notifications for this alert")
	alertsCmd.AddCommand(suppressCmd)
	alertsCmd.AddCommand(&cobra.Command{
		Use:   "unsuppress <alert-id>",
		Short: "Remove a suppression window from an alert",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			return app.UnsuppressAlert(args[0])
		},
	})
	return alertsCmd
}

func newDatabaseCommand(configDir *string) *cobra.Command {
	databaseCmd := &cobra.Command{Use: "database", Short: "Manage controller database backends"}

	var dbShowSecrets bool
	dbShow := &cobra.Command{
		Use:   "show",
		Short: "Show the current database backend configuration (DSN passwords masked)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			return writeJSON(cmd, configForDisplay(app.Config, dbShowSecrets).Database)
		},
	}
	dbShow.Flags().BoolVar(&dbShowSecrets, "show-secrets", false, "print database DSNs with their passwords")
	databaseCmd.AddCommand(dbShow)

	var backend string
	var dsn string
	var dsnFile string

	shiftCmd := &cobra.Command{
		Use:   "shift",
		Short: "Copy controller data into a new backend and switch the config",
		Long: `Copies the controller's state, metrics and events into a new database backend
and, once that succeeded, switches config.toml to it. Stop the daemon and a
background web console first (` + "`fleet stop`, `fleet console stop`" + `); the command
refuses while one of them runs.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			value, err := dsnFromFlags(cmd, "dsn", dsn, "dsn-file", dsnFile)
			if err != nil {
				return err
			}
			result, err := core.ShiftDatabase(*configDir, store.Backend(strings.TrimSpace(strings.ToLower(backend))), strings.TrimSpace(value))
			if err != nil {
				return err
			}
			return writeJSON(cmd, result)
		},
	}
	shiftCmd.Flags().StringVar(&backend, "backend", "", "target database backend: sqlite, postgres, mysql, mariadb")
	shiftCmd.Flags().StringVar(&dsn, "dsn", "", "database DSN for postgres, mysql, or mariadb (on the command line other local users can see it; prefer --dsn-file)")
	shiftCmd.Flags().StringVar(&dsnFile, "dsn-file", "", "read the database DSN from this file ('-' = standard input)")
	_ = shiftCmd.MarkFlagRequired("backend")
	databaseCmd.AddCommand(shiftCmd)

	return databaseCmd
}

func newConfigCommand(configDir *string) *cobra.Command {
	configCmd := &cobra.Command{Use: "config", Short: "Inspect controller configuration"}
	var configShowSecrets bool
	configShow := &cobra.Command{
		Use:   "show",
		Short: "Show the current configuration (DSN and URL passwords masked)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			return writeJSON(cmd, configForDisplay(app.Config, configShowSecrets))
		},
	}
	configShow.Flags().BoolVar(&configShowSecrets, "show-secrets", false, "print database DSNs and URLs with their passwords")
	configCmd.AddCommand(configShow)
	configCmd.AddCommand(&cobra.Command{
		Use:   "edit",
		Short: "Open the configuration in $EDITOR (saved only if it is valid)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runConfigEdit(cmd, *configDir)
		},
	})
	configCmd.AddCommand(&cobra.Command{
		Use:   "set <key> <value>",
		Short: "Change a setting after init (job-log-retention, session-grace, edit-*, agent-auto-sync, app.enabled, ...)",
		Long: "Change a configurable runtime setting at any time. Supported keys:\n\n" +
			"  job-log-retention   how long detached job logs are kept before they're\n" +
			"                      auto-deleted on the controller + servers (e.g. 7d, 30d,\n" +
			"                      12h; 0/off/never disables pruning)\n" +
			"  session-grace       how long a session stays alive after an unexpected\n" +
			"                      disconnect so you can reconnect (e.g. 10m, 5m, 1h)\n" +
			"  edit-backups        how many previous versions of each file edited with\n" +
			"                      `fleet file edit` are kept for --undo (0-100, default 10;\n" +
			"                      0 turns the history off)\n" +
			"  edit-max-size       largest file `fleet file view/edit` will load (e.g. 1M,\n" +
			"                      512K; at most and by default 8M)\n" +
			"  edit-require-hash   on: every non-interactive edit of an existing file must\n" +
			"                      pass --expect-sha256, so it can only change the exact\n" +
			"                      version that was viewed (good for AI agents); off: optional\n" +
			"  agent-auto-sync     on (default): with updates.policy = \"auto-update\", keep\n" +
			"                      agents on the controller's version automatically; off:\n" +
			"                      only `fleet sync-agent` does\n" +
			"  app.enabled         on (default): the daemon serves the Mac and Windows apps on\n" +
			"                      a local socket that only you can use; off: it does not\n" +
			"  metrics-interval    how often servers are measured (10s to 24h, default 1m;\n" +
			"                      counts once the daemon is started again)\n" +
			"  agent-port          port of the agents of servers added from now on\n" +
			"  update-policy       auto-update, notify-only or disabled\n" +
			"  update-channel      stable or beta\n" +
			"  transfer-streams    connections used for one file (1-32, default 8)\n" +
			"  listen-address      where reverse-mode agents connect to, such as 0.0.0.0:9443\n" +
			"                      (counts once the daemon is started again)\n\n" +
			"Examples:\n" +
			"  fleet config set job-log-retention 30d\n" +
			"  fleet config set session-grace 15m\n" +
			"  fleet config set edit-backups 20\n" +
			"  fleet config set edit-require-hash on\n" +
			"  fleet config set agent-auto-sync off\n" +
			"  fleet config set app.enabled off",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, value := strings.ToLower(strings.TrimSpace(args[0])), strings.TrimSpace(args[1])
			// Under the config lock, on the file as it is now: saving a copy read
			// earlier would undo what another command changed meanwhile.
			if _, err := core.ModifyConfig(*configDir, func(cfg *core.Config) error {
				setting, ok := core.FindSetting(key)
				if !ok {
					var keys []string
					for _, s := range core.Settings() {
						keys = append(keys, s.Key)
					}
					return fmt.Errorf("unknown key %q (supported: %s)", args[0], strings.Join(keys, ", "))
				}
				if err := setting.Set(cfg, value); err != nil {
					return err
				}
				return cfg.Validate()
			}); err != nil {
				return err
			}
			// Audited like `update channel` and `config import` (FND-0516).
			if err := appendCLIAudit(*configDir, "config.set", key, fmt.Sprintf("value=%q", value)); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: the setting was saved, but the audit entry could not be written: %v\n", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "set %s = %s\n", key, value)
			return nil
		},
	})
	configCmd.AddCommand(&cobra.Command{
		Use:   "validate",
		Short: "Validate the current configuration (an unknown setting is an error)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := core.LoadConfigStrict(core.ConfigPath(*configDir))
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "configuration valid for %s\n", cfg.ProductName)
			return nil
		},
	})
	backupCmd := &cobra.Command{
		Use:   "backup",
		Short: "Create a backup archive of the config directory",
		RunE: func(cmd *cobra.Command, _ []string) error {
			output, _ := cmd.Flags().GetString("output")
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			result, err := app.BackupDetailed(output)
			if err != nil {
				return err
			}
			// Only the path on stdout, for scripts.
			fmt.Fprintln(cmd.OutOrStdout(), result.OutputPath)
			if len(result.ExternalDatabases) > 0 {
				fmt.Fprintln(cmd.ErrOrStderr(), "note: these databases lie outside the config directory; a copy of each is in the archive, but a restore does not put it back for you:")
				for _, db := range result.ExternalDatabases {
					fmt.Fprintf(cmd.ErrOrStderr(), "  %s\n", db)
				}
			}
			return nil
		},
	}
	backupCmd.Flags().String("output", "", "backup path")
	configCmd.AddCommand(backupCmd)
	configCmd.AddCommand(&cobra.Command{
		Use:   "restore <file>",
		Short: "Restore the config directory from a backup archive",
		Long: "Replace the config directory with what is in a backup.\n\n" +
			"Nothing may use the directory meanwhile, so quit the Fleet app (it starts the\n" +
			"daemon again by itself), then run `fleet stop` and `fleet console stop`. While one\n" +
			"of them runs, the restore refuses and changes nothing. The background helper is\n" +
			"stopped for it; the next fleet command starts it again.\n\n" +
			"The archive is checked first. The directory it replaces is kept beside it, as\n" +
			"<config-dir>.pre-restore-<time>.\n\n" +
			"On a new computer this works at once, without `fleet init`.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			result, err := core.RestoreBackupKeepingPrevious(args[0], *configDir)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Restored %s from %s\n", result.ConfigDir, args[0])
			if result.MadeFor != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "The backup was made of %s; its paths lead to the new place now. Paths outside of it, such as folders that are kept the same, stay as they were.\n", safetext.Terminal(result.MadeFor, false))
			}
			if result.PreviousDir != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "The configuration it replaced is kept in %s (it holds the previous keys and secrets; delete it once the restore is verified).\n", result.PreviousDir)
			}
			return nil
		},
	})
	var exportShowSecrets bool
	exportCmd := &cobra.Command{
		Use:   "export",
		Short: "Export the controller state as JSON",
		Long: "Print the controller configuration and every server record as JSON.\n\n" +
			"Database passwords and pending reverse-mode enrollment secrets are left out\n" +
			"(passwords show as ***) unless --show-secrets is given: output is often kept\n" +
			"in scrollback, logs or tickets. `config import` refuses an export whose\n" +
			"database DSN was masked, since it would save *** as the password.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			exportState := app.Export
			if exportShowSecrets {
				exportState = app.ExportWithSecrets
			}
			export, err := exportState()
			if err != nil {
				return err
			}
			shown := exportForDisplay(export, exportShowSecrets)
			// The export carries the server list and, with --show-secrets,
			// credentials: record who took it (FND-0517).
			if err := app.Audit("config.export", app.ConfigDir, fmt.Sprintf("show_secrets=%t", exportShowSecrets)); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: the audit entry for this export could not be written: %v\n", err)
			}
			return writeJSON(cmd, shown)
		},
	}
	exportCmd.Flags().BoolVar(&exportShowSecrets, "show-secrets", false, "include database passwords and pending enrollment secrets (needed for an export that `config import` can restore completely)")
	configCmd.AddCommand(exportCmd)
	configCmd.AddCommand(&cobra.Command{
		Use:   "import <file>",
		Short: "Import controller state from a JSON export",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			export, err := core.ReadExport(args[0])
			if err != nil {
				return err
			}
			if err := refuseMaskedExport(args[0], export); err != nil {
				return err
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			return app.Import(export)
		},
	})
	configCmd.AddCommand(&cobra.Command{
		Use:   "agent-port <port>",
		Short: "Set the default agent SSH port used when installing agents",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			port, err := strconv.Atoi(args[0])
			if err != nil || port < 1 || port > 65535 {
				return fmt.Errorf("invalid port %q: must be 1-65535", args[0])
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			if _, err := core.ModifyConfig(*configDir, func(cfg *core.Config) error {
				cfg.Runtime.DefaultAgentPort = port
				return nil
			}); err != nil {
				return err
			}
			if err := app.Audit("config.set", "agent-port", fmt.Sprintf("value=%d", port)); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: the port was saved, but the audit entry could not be written: %v\n", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "default agent port set to %d\n", port)
			return nil
		},
	})
	return configCmd
}

func newTemplateCommand(configDir *string) *cobra.Command {
	templateCmd := &cobra.Command{Use: "template", Short: "Manage templates"}
	templateCmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List available templates",
		Args:  cobra.NoArgs, // see `server list`
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			templates, err := app.ListTemplates()
			if err != nil {
				return err
			}
			return writeJSON(cmd, templates)
		},
	})
	var confirm bool
	apply := &cobra.Command{
		Use:   "apply <server> <template>",
		Short: "Apply a template to a server record",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			return app.ApplyTemplate(args[0], args[1], confirm)
		},
	}
	addConfirmFlag(apply, &confirm)
	templateCmd.AddCommand(apply)
	return templateCmd
}

// newKeyMigrateCommand is `fleet key migrate`: re-select the controller key
// algorithm on an existing install and, when the post-quantum key is chosen,
// roll it out. Questions and progress go to stderr; the result is JSON on
// stdout.
func newKeyMigrateCommand(configDir *string) *cobra.Command {
	var (
		yes    bool
		retire bool
	)
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Re-select the controller key algorithm and move the fleet to the post-quantum key",
		Long: `Moves an existing controller from a classical key (ed25519, rsa-4096, both)
to the hybrid post-quantum key mldsa44-ed25519 (ML-DSA-44 + Ed25519, the key
type OpenSSH calls ssh-mldsa44-ed25519).

It asks which algorithm to use, generates the new key next to the current one,
then starts the key rotation: the new key is added to every direct-mode server
whose agent can read it. Until every server has it, it only ever adds:

  - the current key stays on this controller and stays authorized on every
    server, and the controller offers both keys;
  - a server whose agent is too old is left alone and listed as "pending agent
    update" — update the agent ('fleet sync-agent') and the migration picks
    it up;
  - reverse-mode servers need nothing: they check the controller's host key,
    which does not change;
  - stored secrets are not touched.

Run it again at any time: it continues where it stopped and skips servers
that already accept the new key. The background helper also continues an
unfinished migration by itself, hourly.

The previous key is retired automatically by the first run that finds every
server on the new key (every server record readable, every direct-mode server
that uses the controller key accepting a login with the new key alone): it is
removed from those servers' authorized keys and no longer offered. Its file
is kept in keys/: it stays the reverse-mode host key and the source of the
secret-encryption key. --retire-old-key runs that retirement step on its own;
it refuses while any server still needs the previous key.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			progress := cmd.ErrOrStderr()
			if retire {
				ctx, stop := keyMigrationContext(cmd)
				defer stop()
				result, err := app.RetirePreviousControllerKeyContext(ctx, progress)
				if err != nil {
					return err
				}
				if result.OldKeyRetired {
					adviseBackup(progress, app.ConfigDir)
				}
				return writeJSON(cmd, result)
			}
			if !app.Config.Crypto.PostQuantumKey() && !yes {
				fmt.Fprintf(progress, "The controller key is %s. Choosing [1] generates the post-quantum key and starts a key rotation.\n\n", app.Config.Crypto.Algorithm)
				chosen, err := core.ChooseKeyAlgorithmForExistingInstall(app.Config, cmd.InOrStdin(), progress)
				if err != nil {
					return err
				}
				if chosen == app.Config.Crypto.Algorithm {
					fmt.Fprintf(progress, "Keeping %s — nothing was changed.\n", chosen)
					return writeJSON(cmd, core.KeyMigrationResult{Algorithm: chosen, PrimaryKey: app.Config.Crypto.PrimaryKey})
				}
			}
			// Ctrl-C (or SIGTERM) stops the rollout; a later run continues
			// it. The context starts after the algorithm question, which
			// keeps Ctrl-C's usual meaning.
			ctx, stop := keyMigrationContext(cmd)
			defer stop()
			result, err := app.MigrateToPostQuantumKeyContext(ctx, progress)
			if err != nil {
				return err
			}
			if result.OldKeyRetired {
				adviseBackup(progress, app.ConfigDir)
			}
			return writeJSON(cmd, result)
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "choose the post-quantum key without asking")
	cmd.Flags().BoolVar(&retire, "retire-old-key", false, "only retire the previous key (remove it from the servers, stop offering it); done automatically once every server has the new key, and refused while any server still needs it")
	return cmd
}

// keyMigrationContext is the context of a post-quantum key rollout or
// retirement: an interrupt or SIGTERM cancels it, so Ctrl-C stops a
// `fleet key migrate` run between servers instead of being ignored until the
// whole fleet was visited.
func keyMigrationContext(cmd *cobra.Command) (context.Context, context.CancelFunc) {
	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
}

// newKeyRotateCommand is `fleet key rotate`. Without --yes it shows what the
// rotation will do and asks first (D8, through confirmRisky). A plan blocker
// refuses before asking, unless an earlier rotation did not finish: the run
// then finishes or rolls that back first, which the blockers (reasons not to
// START a rotation) do not stop, and RotateKeys still refuses a new one
// afterwards for them.
func newKeyRotateCommand(configDir *string) *cobra.Command {
	var yes, skipUnreachable, catchUp bool
	cmd := &cobra.Command{
		Use:   "rotate",
		Short: "Rotate controller keys and roll them out to all managed servers (direct and reverse)",
		Long: `Replace the controller key and roll the new one out to every managed server,
direct and reverse. A failure, or Ctrl-C, rolls everything back.

A server that cannot be reached stops the rotation before anything changes.
With --skip-unreachable it is left out instead: use that when a key may be
compromised and one dead server must not keep it in use. A server left out still
trusts the retired key, which stays archived in keys/rotations until fleet has
moved that server to the current key. The background helper does that once the
server is back, as does the next rotation, or --catch-up right away. A
reverse-mode server left out has to be enrolled again.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			if catchUp {
				ctx, stop := keyMigrationContext(cmd)
				defer stop()
				result, err := app.CatchUpKeyRotation(ctx)
				if err != nil {
					return err
				}
				return writeJSON(cmd, result)
			}
			if !yes {
				plan, err := app.PlanKeyRotation()
				if err != nil {
					return err
				}
				if len(plan.Blockers) > 0 && !plan.Interrupted {
					return fmt.Errorf("key rotation refused, nothing was changed: %s", strings.Join(plan.Blockers, "; "))
				}
				if stdinIsTerminal() {
					printKeyRotationPlan(cmd.ErrOrStderr(), plan)
				}
				if !confirmRisky(cmd, yes, "key rotate", "Rotate the controller key now?") {
					return nil
				}
			}
			// The context starts after the question, which keeps Ctrl-C's
			// usual meaning there.
			ctx, stop := keyMigrationContext(cmd)
			defer stop()
			result, err := app.RotateKeysWithOptions(ctx, core.KeyRotationOptions{SkipUnreachable: skipUnreachable})
			if err != nil {
				return err // *core.KeyRotationError's message already lists every server and step
			}
			for _, warning := range result.Warnings {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", warning)
			}
			if len(result.UnreachableServers) > 0 {
				names := make([]string, 0, len(result.UnreachableServers))
				for _, s := range result.UnreachableServers {
					names = append(names, s.Server)
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: left out because they could not be reached: %s. They still trust the retired key; fleet moves them to the new one when they are back.\n", strings.Join(names, ", "))
			}
			adviseBackup(cmd.ErrOrStderr(), app.ConfigDir)
			return writeJSON(cmd, result)
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "rotate without asking to confirm")
	cmd.Flags().BoolVar(&skipUnreachable, "skip-unreachable", false, "leave out servers that cannot be reached instead of refusing to rotate; they keep trusting the retired key until they are back")
	cmd.Flags().BoolVar(&catchUp, "catch-up", false, "do not rotate; only move servers an earlier rotation left out to the current key")
	cmd.MarkFlagsMutuallyExclusive("skip-unreachable", "catch-up")
	return cmd
}

// printKeyRotationPlan describes a key rotation before confirmRisky asks.
func printKeyRotationPlan(w io.Writer, plan core.KeyRotationPlan) {
	if plan.Interrupted {
		if len(plan.Blockers) > 0 {
			fmt.Fprintln(w, "An earlier key rotation did not finish: this run tries to finish it or roll it back first, and refuses, changing nothing, if the key configuration changed since it started.")
			fmt.Fprintf(w, "A new rotation would be refused: %s\n", strings.Join(plan.Blockers, "; "))
		} else {
			fmt.Fprintln(w, "An earlier key rotation did not finish: this run finishes it or rolls it back first.")
		}
	}
	fmt.Fprintf(w, "This replaces the controller key %s (%s) and rolls the new key out to %d direct and %d reverse server(s)",
		plan.PrimaryKey, plan.Algorithm, len(plan.Direct), len(plan.Reverse))
	if names := append(append([]string{}, plan.Direct...), plan.Reverse...); len(names) > 0 {
		fmt.Fprintf(w, ": %s", strings.Join(names, ", "))
	}
	fmt.Fprintln(w, ".")
	if len(plan.Skipped) > 0 {
		fmt.Fprintf(w, "Left alone (they use a key of their own): %s\n", strings.Join(plan.Skipped, ", "))
	}
	if len(plan.OnRetiredKey) > 0 {
		fmt.Fprintf(w, "Left out of an earlier rotation, and moved to the current key first: %s\n", strings.Join(plan.OnRetiredKey, ", "))
	}
	fmt.Fprintln(w, "The previous key is taken off every server once the new one works; a failure rolls back.")
}

func newKeyCommand(configDir *string) *cobra.Command {
	keyCmd := &cobra.Command{Use: "key", Short: "Manage controller keys"}
	keyCmd.AddCommand(newKeyRotateCommand(configDir))
	keyCmd.AddCommand(newKeyMigrateCommand(configDir))
	keyCmd.AddCommand(&cobra.Command{
		Use:   "fingerprint",
		Short: "Show public key fingerprints",
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			fingerprints, err := crypto.Fingerprints(filepath.Join(app.ConfigDir, "keys"))
			if err != nil {
				return err
			}
			return writeJSON(cmd, fingerprints)
		},
	})
	keyCmd.AddCommand(&cobra.Command{
		Use:   "export-pub",
		Short: "Export controller public keys",
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			keys, err := crypto.ExportPublicKeys(filepath.Join(app.ConfigDir, "keys"))
			if err != nil {
				return err
			}
			return writeJSON(cmd, keys)
		},
	})
	keyCmd.AddCommand(&cobra.Command{
		Use:   "audit",
		Short: "Show key-related audit events",
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			entries, err := app.AuditEntries()
			if err != nil {
				return err
			}
			filtered := entries[:0]
			for _, entry := range entries {
				if strings.Contains(entry.Action, "key") || strings.Contains(entry.Action, "controller.init") {
					filtered = append(filtered, entry)
				}
			}
			return writeJSON(cmd, filtered)
		},
	})
	return keyCmd
}

// describeStaleAgents summarizes managed agents whose last-observed version
// differs from the controller, for a `fleet sync-agent` nudge. Returns "" when
// none are stale.
func describeStaleAgents(stale []core.AgentVersionMismatch) string {
	switch len(stale) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("1 managed agent is on a different version: %s (%s).", stale[0].Server, version.DisplaySemVer(stale[0].AgentVersion))
	default:
		names := make([]string, 0, len(stale))
		for _, s := range stale {
			names = append(names, s.Server)
		}
		return fmt.Sprintf("%d managed agents are on a different version: %s.", len(stale), strings.Join(names, ", "))
	}
}

func newUpdateCommand(configDir *string) *cobra.Command {
	updateCmd := &cobra.Command{Use: "update", Short: "Manage self-update configuration"}
	updateCmd.AddCommand(&cobra.Command{
		Use:   "check",
		Short: "Fetch the update manifest for the current channel",
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			manifest, err := update.Fetch(context.Background(), app.Config.ManifestURL)
			if err != nil {
				return err
			}
			latestVersion, binary, err := manifest.BinaryFor(app.Config.Updates.Channel, false)
			if err != nil {
				return err
			}
			manager := core.RuntimeInstallManager()
			if manager.ManagesController() {
				out := cmd.OutOrStdout()
				writePackageManagerUpdateCheck(out, version.Version, latestVersion, manager.DisplayName(), manager.UpgradeCommand())
				// Package-manager-owned controller updates never roll out agents.
				// Surface any drift already observed on disk.
				if stale, _ := app.AgentsNeedingSync(); len(stale) > 0 {
					fmt.Fprintln(out)
					fmt.Fprintln(out, describeStaleAgents(stale))
					fmt.Fprintln(out, "To bring them in line with the controller, run:")
					fmt.Fprintln(out)
					fmt.Fprintln(out, "  fleet sync-agent")
				}
				return nil
			}
			return writeJSON(cmd, map[string]any{"version": latestVersion, "binary": binary})
		},
	})
	var targetServers []string
	var allowUnsigned bool
	var allowDowngrade bool
	var applyYes bool
	applyCmd := &cobra.Command{
		Use:   "apply",
		Short: "Apply the latest controller update and roll it out across managed agents",
		Long: "Replace this fleet binary with the latest release on its channel and roll the\n" +
			"matching agent out to the managed servers. On a terminal it asks first (default\n" +
			"no); --yes skips the question. A non-interactive run without --yes still goes\n" +
			"ahead in this release, with a warning; a later release will require --yes.\n\n" +
			"Exit status: 0 when everything was updated, 3 when some servers failed and the\n" +
			"rest (or the controller) succeeded, 1 when nothing succeeded. The JSON result is\n" +
			"printed in every case.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// External package managers own the controller executable and package
			// database. Keep this command informational and leave managed-agent
			// rollout to the explicit `fleet sync-agent` command.
			manager := runtimeInstallManager()
			if manager.ManagesController() {
				out := cmd.OutOrStdout()
				fmt.Fprintf(out, "Controller is managed by %s — to update the controller binary:\n", manager.DisplayName())
				fmt.Fprintln(out)
				fmt.Fprintf(out, "  %s\n", manager.UpgradeCommand())
				fmt.Fprintln(out)
				fmt.Fprintf(out, "Agents are not rolled out from `update apply` on %s. To update them, run:\n", manager.DisplayName())
				fmt.Fprintln(out)
				fmt.Fprintln(out, "  fleet sync-agent")
				// Best-effort: name any agents that have drifted from the controller.
				if app, err := openApp(*configDir); err == nil {
					if stale, _ := app.AgentsNeedingSync(); len(stale) > 0 {
						fmt.Fprintln(out)
						fmt.Fprintln(out, describeStaleAgents(stale))
					}
					_ = app.Close()
				}
				return nil
			}
			app, err := openApp(*configDir)
			if err != nil {
				if !core.IsInitialized(*configDir) {
					fmt.Fprintf(cmd.ErrOrStderr(), "Could not open fleet config at %s.\n\n", *configDir)
					// On Linux, sudo changes $HOME so config is not found.
					// macOS users use Homebrew (handled above) so this is Linux-only.
					if sudoUser := os.Getenv("SUDO_USER"); sudoUser != "" {
						suggestedDir := core.DefaultConfigDir(os.Getenv("SUDO_HOME"))
						if suggestedDir == *configDir || os.Getenv("SUDO_HOME") == "" {
							suggestedDir = "/home/" + sudoUser + "/.cenvero-fleet"
						}
						fmt.Fprintf(cmd.ErrOrStderr(), "You appear to be running with sudo, which looks for the config in root's home.\n\n")
						fmt.Fprintf(cmd.ErrOrStderr(), "If the fleet binary is in a directory only root can write, pass --config-dir:\n\n")
						fmt.Fprintf(cmd.ErrOrStderr(), "  sudo fleet --config-dir %s update apply\n\n", suggestedDir)
						fmt.Fprintf(cmd.ErrOrStderr(), "%s\n\n", sudoUpdateNote)
						fmt.Fprintf(cmd.ErrOrStderr(), "Otherwise run `fleet update apply` as %s, without sudo.\n", sudoUser)
					}
				}
				return err
			}
			defer app.Close()
			if runningUnderSudo() {
				fmt.Fprintf(cmd.ErrOrStderr(), "note: %s\n", sudoUpdateNote)
			}
			if !confirmRisky(cmd, applyYes, "update apply", "Replace this fleet binary with the latest release and roll it out to the managed agents?") {
				return nil
			}
			result, err := applyFleetUpdate(app, cmd.Context(), targetServers, allowUnsigned, allowDowngrade)
			var partial *core.PartialFailureError
			if errors.As(err, &partial) {
				if werr := writeJSON(cmd, result); werr != nil {
					return werr
				}
				return exitPartialFailure(cmd, app, partial)
			}
			if err != nil {
				if len(result.NotStarted) > 0 {
					// Interrupted: print what was done and what was left.
					return errors.Join(err, writeJSON(cmd, result))
				}
				return err
			}
			return writeJSON(cmd, result)
		},
	}
	applyCmd.Flags().StringArrayVar(&targetServers, "server", nil, "limit the rollout to one or more specific servers")
	applyCmd.Flags().BoolVar(&allowUnsigned, "allow-unsigned", false, "accept an update without a minisign signature or a valid ML-DSA-87 one, and a manifest that is unsigned or expired (INSECURE; for local/ad-hoc builds only)")
	applyCmd.Flags().BoolVar(&allowDowngrade, "allow-downgrade", false, "permit installing a version older than the running one or below the channel's min_supported")
	applyCmd.Flags().BoolVarP(&applyYes, "yes", "y", false, "apply without asking to confirm")
	updateCmd.AddCommand(applyCmd)
	updateCmd.AddCommand(&cobra.Command{
		Use:   "rollback",
		Short: "Restore the previously backed up controller binary after an applied update",
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			manager := core.RuntimeInstallManager()
			if manager.ManagesController() {
				switch manager {
				case core.InstallManagerHomebrew:
					fmt.Fprintln(cmd.ErrOrStderr(), "Controller is managed by Homebrew — rollback is handled by Homebrew.")
					fmt.Fprintln(cmd.ErrOrStderr(), "To roll back: brew install cenvero/fleet/cenvero-fleet@<version>")
				case core.InstallManagerWinGet:
					fmt.Fprintln(cmd.ErrOrStderr(), "Controller is managed by WinGet — Fleet cannot replace or roll back the package-owned binary.")
					fmt.Fprintf(cmd.ErrOrStderr(), "List retained versions: winget show --id %s --exact --versions\n", core.WinGetPackageIdentifier)
					fmt.Fprintln(cmd.ErrOrStderr(), "Then uninstall and reinstall the required version with WinGet; controller data is preserved.")
				}
				return fmt.Errorf("rollback not available for %s installs", manager.DisplayName())
			}
			result, err := app.RollbackUpdate()
			if err != nil {
				return err
			}
			return writeJSON(cmd, result)
		},
	})
	updateCmd.AddCommand(&cobra.Command{
		Use:   "channel <stable|beta>",
		Short: "Set the update channel",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			manager := core.RuntimeInstallManager()
			if manager.ManagesController() {
				switch manager {
				case core.InstallManagerHomebrew:
					fmt.Fprintln(cmd.ErrOrStderr(), "Controller is managed by Homebrew — the update channel is determined")
					fmt.Fprintln(cmd.ErrOrStderr(), "by which Homebrew tap/formula you have installed.")
				case core.InstallManagerWinGet:
					fmt.Fprintln(cmd.ErrOrStderr(), "Controller is managed by WinGet — Cenvero.Fleet tracks stable releases.")
					fmt.Fprintln(cmd.ErrOrStderr(), "WinGet manifest channels are not implemented; use a self-managed install for beta releases.")
				}
				return fmt.Errorf("update channel not configurable for %s installs", manager.DisplayName())
			}
			if err := app.UpdateChannel(args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "update channel set to %s\n", app.Config.Updates.Channel)
			return nil
		},
	})
	return updateCmd
}

// appendCLIAudit records a controller change made by a CLI path that does not
// go through an App method, attributed like every other entry (verified
// token, configured operator, or OS user). details must carry no secret.
func appendCLIAudit(configDir, action, target, details string) error {
	return core.AuditEvent(configDir, core.OperatorName(configDir, actingOperator), action, target, details)
}

// writePackageManagerUpdateCheck prints `update check` for a controller a
// package manager owns. Only a channel release with a higher SemVer than the
// running binary is announced as newer (FND-0520): a manifest that is behind
// (the tap updated first, a channel moved back) is reported as such, and a
// version that cannot be compared (a dev build) is not called newer. The
// manifest's version string is shown with control characters escaped.
func writePackageManagerUpdateCheck(out io.Writer, current, latest, managerName, upgradeCommand string) {
	shownCurrent := safetext.Terminal(version.Canonical(current), false)
	shownLatest := safetext.Terminal(version.Canonical(latest), false)
	fmt.Fprintf(out, "Current version : %s\n", shownCurrent)
	fmt.Fprintf(out, "Latest version  : %s\n", shownLatest)
	cmp, err := update.CompareSemVer(version.Canonical(latest), version.Canonical(current))
	switch {
	case err != nil && version.Canonical(latest) == version.Canonical(current):
		fmt.Fprintln(out, "You are on the latest version.")
	case err != nil:
		fmt.Fprintln(out)
		fmt.Fprintf(out, "These versions cannot be compared, so neither is called newer. %s owns the controller binary; to move to the channel's release, run:\n", managerName)
		fmt.Fprintln(out)
		fmt.Fprintf(out, "  %s\n", upgradeCommand)
	case cmp > 0:
		fmt.Fprintln(out)
		fmt.Fprintf(out, "A newer version is available. %s owns the controller binary; run:\n", managerName)
		fmt.Fprintln(out)
		fmt.Fprintf(out, "  %s\n", upgradeCommand)
	case cmp < 0:
		fmt.Fprintln(out, "This binary is newer than the channel's latest release; there is nothing to update.")
	default:
		fmt.Fprintln(out, "You are on the latest version.")
	}
}

// sudoUpdateNote says where a root (sudo) update against a config dir that
// root does not own leaves its rollback state: root does not trust a directory
// another user can write, so it keeps the state in one of its own.
const sudoUpdateNote = "running as root via sudo: if the config dir belongs to your user rather than root, the state for rolling back is kept in a directory of root's own, so run `fleet update rollback` with sudo and the same --config-dir too"

// runningUnderSudo reports a root run started through sudo. Replaceable in
// tests.
var runningUnderSudo = func() bool { return os.Geteuid() == 0 && os.Getenv("SUDO_USER") != "" }

func newBackupCommand(configDir *string) *cobra.Command {
	var outputPath string
	cmd := &cobra.Command{
		Use:   "backup",
		Short: "Back up the fleet config directory to a tar.gz archive",
		Long: `Creates a compressed archive of the entire fleet configuration directory:
server records, keys, audit logs, and SQLite databases (as a consistent snapshot,
also while fleet is running).

Ephemeral files (lock files, WAL journals, in-progress temp files) are excluded.
The archive can be used to restore or migrate a fleet controller installation
(fleet config restore).

fleet backup schedule has backups made by themselves, every day or every week.`,
		Args: noUnknownSubcommand,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *configDir == "" {
				*configDir = core.DefaultConfigDir("")
			}
			if !core.IsInitialized(*configDir) {
				return fmt.Errorf("fleet is not initialized at %s — nothing to back up", *configDir)
			}
			result, err := core.Backup(*configDir, core.BackupOptions{OutputPath: outputPath})
			if err != nil {
				return err
			}
			core.RecordBackup(*configDir, result, false)
			// The archive carries every key, token and secret: record it, as
			// `config backup` does (FND-0517).
			if err := appendCLIAudit(*configDir, "config.backup", result.OutputPath, "command=backup"); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: the backup was written, but the audit entry could not be: %v\n", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Backup created: %s\n", result.OutputPath)
			fmt.Fprintf(cmd.OutOrStdout(), "  %d files, %s\n", result.FilesCount, formatBytes(result.SizeBytes))
			if len(result.ExternalDatabases) > 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "  SQLite databases outside the config directory, archived under external-databases/:")
				for _, db := range result.ExternalDatabases {
					fmt.Fprintf(cmd.OutOrStdout(), "    %s\n", db)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&outputPath, "output", "o", "", "output path for the backup archive (default: fleet-backup-<timestamp>.tar.gz)")
	cmd.AddCommand(newBackupScheduleCommand(configDir))
	return cmd
}

func selfManagedUninstallTarget(executablePath string) (string, error) {
	if strings.TrimSpace(executablePath) == "" {
		return "", errors.New("running executable path is empty")
	}
	resolved, err := filepath.EvalSymlinks(executablePath)
	if err != nil {
		return "", fmt.Errorf("resolve running executable path: %w", err)
	}
	return resolved, nil
}

func deferredSelfManagedRemovalCommand(goos, binaryPath string) (string, bool) {
	if goos != "windows" {
		return "", false
	}
	// -LiteralPath prevents wildcard interpretation of operator-controlled paths.
	return "Remove-Item -LiteralPath " + powerShellSingleQuote(binaryPath) + " -Force", true
}

// powerShellSingleQuote quotes s as a PowerShell verbatim (single-quoted)
// string. PowerShell ends such a string at the ASCII apostrophe and also at
// the typographic single quotes U+2018-U+201B, and each is escaped by
// doubling it, so every one of them is doubled (FND-0515).
func powerShellSingleQuote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('\'')
	for _, r := range s {
		switch r {
		case '\'', '‘', '’', '‚', '‛':
			b.WriteRune(r)
		}
		b.WriteRune(r)
	}
	b.WriteByte('\'')
	return b.String()
}

// Replaceable in tests: what self-uninstall stops and removes.
var (
	uninstallExecutable = os.Executable
	uninstallRemove     = os.Remove
	uninstallSudoRemove = func(path string) error {
		return exec.Command("sudo", "rm", "-f", path).Run() // #nosec G204 -- fixed executable/flags; path is an argv element, not shell text
	}
	uninstallStopDaemon = func(configDir, controlAddress string) error {
		_, err := core.StopDaemon(configDir, controlAddress, core.DaemonStopTimeout)
		return err
	}
	uninstallStopConsole = func(configDir string) error {
		_, err := core.StopConsole(configDir, 0)
		return err
	}
)

// uninstallTarget is the config directory self-uninstall would remove.
type uninstallTarget struct {
	// Dir is the directory itself (a symlink resolved).
	Dir string
	// Link is the symlink that named it, if --config-dir / FLEET_CONFIG_DIR
	// named one.
	Link string
	// Exists is false when there is no directory to remove.
	Exists bool
	// PreRestore lists <dir>.pre-restore-* copies that `fleet config
	// restore` kept; they hold the previous keys and secrets.
	PreRestore []string
}

// inspectUninstallTarget checks that dir is a Fleet config directory before
// anything deletes it: it must hold config.toml, and must not be a filesystem
// root or the home directory (FND-0512).
func inspectUninstallTarget(dir string) (uninstallTarget, error) {
	t := uninstallTarget{Dir: dir}
	if strings.TrimSpace(dir) == "" {
		return t, errors.New("no config directory to remove")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return t, fmt.Errorf("resolve %s: %w", dir, err)
	}
	info, err := os.Lstat(abs)
	if os.IsNotExist(err) {
		t.Dir = abs
		return t, nil
	}
	if err != nil {
		return t, fmt.Errorf("inspect %s: %w", abs, err)
	}
	real := abs
	if info.Mode()&os.ModeSymlink != 0 {
		// Removing the link would leave the directory, keys included, behind.
		real, err = filepath.EvalSymlinks(abs)
		if err != nil {
			return t, fmt.Errorf("resolve the symlink %s: %w", abs, err)
		}
		t.Link = abs
		if info, err = os.Stat(real); err != nil {
			return t, fmt.Errorf("inspect %s: %w", real, err)
		}
	}
	t.Dir = real
	if !info.IsDir() {
		return t, fmt.Errorf("refusing to remove %s: it is not a directory", real)
	}
	if real == filepath.Clean(filepath.VolumeName(real)+string(filepath.Separator)) {
		return t, fmt.Errorf("refusing to remove %s: it is a filesystem root", real)
	}
	if home, herr := os.UserHomeDir(); herr == nil {
		h, herr := filepath.EvalSymlinks(home)
		r, rerr := filepath.EvalSymlinks(real)
		if herr == nil && rerr == nil && filepath.Clean(h) == filepath.Clean(r) {
			return t, fmt.Errorf("refusing to remove %s: it is the home directory", real)
		}
	}
	if !looksLikeFleetConfigDir(real) {
		return t, fmt.Errorf("refusing to remove %s: it does not look like a Fleet config directory (no %s with a keys/ or servers/ directory); check --config-dir / FLEET_CONFIG_DIR", real, filepath.Base(core.ConfigPath(real)))
	}
	t.Exists = true
	if matches, gerr := filepath.Glob(real + ".pre-restore-*"); gerr == nil {
		for _, m := range matches {
			if fi, serr := os.Lstat(m); serr == nil && fi.IsDir() && looksLikeFleetConfigDir(m) {
				t.PreRestore = append(t.PreRestore, m)
			}
		}
	}
	return t, nil
}

// looksLikeFleetConfigDir reports whether dir holds config.toml and one of the
// directories init creates (keys/ or servers/): config.toml alone is a common
// file name.
func looksLikeFleetConfigDir(dir string) bool {
	if !core.IsInitialized(dir) {
		return false
	}
	for _, sub := range []string{"keys", "servers"} {
		if fi, err := os.Stat(filepath.Join(dir, sub)); err == nil && fi.IsDir() {
			return true
		}
	}
	return false
}

// removeFleetConfigDir deletes a config directory that inspectUninstallTarget
// accepted. config.toml, the marker that makes it a Fleet config dir, goes
// last, so a run that fails part way can be retried. It reports what it could
// not remove.
func removeFleetConfigDir(dir string) error {
	marker := core.ConfigPath(dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if p == marker {
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
		return err
	}
	if _, err := os.Lstat(dir); err == nil {
		return fmt.Errorf("%s is still there", dir)
	}
	return nil
}

func newSelfUninstallCommand(configDir *string) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "self-uninstall",
		Short: "Remove fleet binary and config directory",
		Long: `Removes the fleet binary from its install location and deletes
the local config directory (servers, keys, logs, etc.), together with any
<config-dir>.pre-restore-* copies that 'fleet config restore' kept.

The directory must be a Fleet config directory (it holds config.toml);
anything else is refused. The controller daemon, the background console and
the background helper for it are stopped first. If any step fails, the
command says what is left and exits non-zero.

On package-manager installs the binary is left in place; this command removes
the config directory and then prints the Homebrew or WinGet uninstall command.

All managed agents on remote servers are left untouched.
Run 'fleet server remove <name>' first if you want to tear those down.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			manager := runtimeInstallManager()
			out := cmd.OutOrStdout()
			if *configDir == "" {
				*configDir = core.DefaultConfigDir("")
			}
			target, err := inspectUninstallTarget(*configDir)
			if err != nil {
				return err
			}
			if !yes {
				fmt.Fprintln(out, "This will:")
				fmt.Fprintln(out, "  • stop the fleet daemon, background console and background helper for it")
				if target.Exists {
					fmt.Fprintf(out, "  • remove the fleet config directory %s (servers, keys, logs, etc.)\n", target.Dir)
					if target.Link != "" {
						fmt.Fprintf(out, "    and the symlink %s that points to it\n", target.Link)
					}
					for _, p := range target.PreRestore {
						fmt.Fprintf(out, "  • remove %s (a configuration kept by 'fleet config restore')\n", p)
					}
				} else {
					fmt.Fprintf(out, "  • (there is no config directory at %s)\n", target.Dir)
				}
				if manager.ManagesController() {
					fmt.Fprintln(out)
					fmt.Fprintf(out, "The fleet binary is managed by %s and is NOT removed by this\n", manager.DisplayName())
					fmt.Fprintln(out, "command. After clearing the config, remove the package with:")
					fmt.Fprintln(out)
					fmt.Fprintf(out, "  %s\n", manager.UninstallCommand())
				} else {
					fmt.Fprintln(out, "  • remove the fleet binary from its install location")
				}
				fmt.Fprintln(out)
				fmt.Fprintln(out, "Remote agents on managed servers are NOT affected.")
				fmt.Fprintln(out)
				fmt.Fprintln(out, "Re-run with --yes to confirm.")
				return nil
			}

			if target.Exists {
				// Stop what runs against the directory first: a daemon or
				// console left running keeps its listeners and can write parts
				// of the tree back (FND-0513). The helper was stopped before
				// this command ran.
				controlAddress := ""
				if cfg, lerr := core.LoadConfigShared(core.ConfigPath(target.Dir)); lerr == nil {
					controlAddress = cfg.Runtime.ControlAddress
				}
				if err := uninstallStopDaemon(target.Dir, controlAddress); err != nil {
					return fmt.Errorf("could not stop the fleet daemon for %s: %w; stop it ('fleet stop') and run self-uninstall again — nothing was removed", target.Dir, err)
				}
				if err := uninstallStopConsole(target.Dir); err != nil {
					return fmt.Errorf("could not stop the background console for %s: %w; stop it ('fleet console stop') and run self-uninstall again — nothing was removed", target.Dir, err)
				}
				if runtime.GOOS == "windows" {
					// A file that is open cannot be removed there, and the
					// lock that keeps the helper from starting is one.
					releaseHelperHold(cmd)
				}
				if err := removeFleetConfigDir(target.Dir); err != nil {
					return fmt.Errorf("could not remove the config directory %s (keys, tokens and secrets may remain): %w; the binary was left in place, run self-uninstall again once fixed", target.Dir, err)
				}
				fmt.Fprintf(out, "Removed config directory: %s\n", target.Dir)
				if target.Link != "" {
					if err := os.Remove(target.Link); err != nil && !os.IsNotExist(err) {
						return fmt.Errorf("removed %s but not the symlink %s to it: %w", target.Dir, target.Link, err)
					}
				}
				for _, p := range target.PreRestore {
					if err := os.RemoveAll(p); err != nil {
						return fmt.Errorf("could not remove %s (a configuration kept by 'fleet config restore', with its keys and secrets): %w", p, err)
					}
					fmt.Fprintf(out, "Removed %s\n", p)
				}
				if err := core.ClearActiveConfigDir(*configDir); err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not clear active config selection: %v\n", err)
				}
			} else {
				fmt.Fprintf(out, "No config directory at %s; nothing to remove there.\n", target.Dir)
			}

			// Package-manager-owned binaries must be removed by their manager so its
			// package database, PATH alias, and Apps & Features entry stay coherent.
			if manager.ManagesController() {
				fmt.Fprintln(out)
				fmt.Fprintf(out, "The fleet binary is managed by %s. To remove it, run:\n", manager.DisplayName())
				fmt.Fprintln(out)
				fmt.Fprintf(out, "  %s\n", manager.UninstallCommand())

				// Homebrew can safely remove the package after this process has opened
				// its executable. WinGet portable upgrades/uninstalls can be blocked by
				// an in-use fleet.exe, so the operator must run it after Fleet exits.
				if manager == core.InstallManagerWinGet {
					fmt.Fprintln(out, "\nRun that command after this Fleet process exits.")
					return nil
				}
				if stdinIsTerminal() {
					fmt.Fprint(out, "\nRun that now? [y/N]: ")
					answer := strings.ToLower(strings.TrimSpace(transport.ReadLine(bufio.NewReader(cmd.InOrStdin()))))
					if answer == "y" || answer == "yes" {
						brewPath, lookErr := exec.LookPath("brew")
						if lookErr != nil {
							return errors.New("'brew' not found on PATH; run the command above to remove the fleet package")
						}
						uninstall := exec.Command(brewPath, "uninstall", "cenvero-fleet") // #nosec G204 -- brewPath is from exec.LookPath; arguments are constant
						uninstall.Stdout = out
						uninstall.Stderr = cmd.ErrOrStderr()
						if runErr := uninstall.Run(); runErr != nil {
							return fmt.Errorf("brew uninstall failed: %w; run the command above to remove the fleet package", runErr)
						}
						fmt.Fprintln(out, "Fleet uninstalled.")
					}
				}
				return nil
			}

			// Remove exactly the executable running this command. Never consult PATH:
			// another Fleet installation may be found there and must not be touched.
			executablePath, err := uninstallExecutable()
			if err != nil {
				return fmt.Errorf("could not locate the running fleet binary (%w); remove it manually", err)
			}
			binaryPath, err := selfManagedUninstallTarget(executablePath)
			if err != nil {
				return fmt.Errorf("could not resolve the running fleet binary: %w; remove it manually", err)
			}

			if removalCommand, deferred := deferredSelfManagedRemovalCommand(runtime.GOOS, binaryPath); deferred {
				fmt.Fprintln(out, "The running Fleet executable cannot be removed safely on Windows.")
				fmt.Fprintln(out, "After this Fleet process exits, run in PowerShell:")
				fmt.Fprintln(out)
				fmt.Fprintf(out, "  %s\n", removalCommand)
				return nil
			}

			if err := uninstallRemove(binaryPath); err != nil {
				if !os.IsPermission(err) {
					return fmt.Errorf("could not remove %s: %w; remove it manually", binaryPath, err)
				}
				// Try with sudo on Unix.
				if sudoErr := uninstallSudoRemove(binaryPath); sudoErr != nil {
					return fmt.Errorf("could not remove %s (permission denied); run: sudo rm -f %s", binaryPath, binaryPath)
				}
			}
			fmt.Fprintf(out, "Removed binary: %s\n", binaryPath)
			if file, backup, err := userpath.Remove(filepath.Dir(binaryPath)); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not take the line for fleet out of your shell's file: %v\n", err)
			} else if file != "" {
				fmt.Fprintf(out, "Removed the line for fleet from %s (a copy of the file as it was: %s)\n", file, backup)
			}
			fmt.Fprintln(out, "Fleet uninstalled.")
			return nil
		},
		Args: cobra.NoArgs,
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm uninstall")
	return cmd
}

// newVersionCommand is `fleet version`, the spelled-out form of `fleet --version`
// that scripts, bug reports and AI agents reach for first.
func newVersionCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print the fleet controller version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if asJSON {
				return writeJSON(cmd, map[string]string{
					"version": version.Version,
					"os":      runtime.GOOS,
					"arch":    runtime.GOARCH,
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Cenvero Fleet %s (%s)\n", version.Version, goRuntimeInfo())
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the version as JSON")
	return cmd
}

func newReportCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "report",
		Short: "Show where to report bugs and get support",
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Fprintln(cmd.OutOrStdout(), "Cenvero Fleet — bug reports & support")
			fmt.Fprintln(cmd.OutOrStdout())
			fmt.Fprintln(cmd.OutOrStdout(), "  GitHub Issues  https://github.com/cenvero/cenvero-fleet/issues")
			fmt.Fprintln(cmd.OutOrStdout(), "  Email          support@cenvero.org")
			fmt.Fprintln(cmd.OutOrStdout(), "  Docs           https://fleet.cenvero.org/docs")
			fmt.Fprintln(cmd.OutOrStdout())
			fmt.Fprintln(cmd.OutOrStdout(), "When reporting, please include:")
			fmt.Fprintf(cmd.OutOrStdout(), "  • Fleet version  %s\n", version.Version)
			fmt.Fprintf(cmd.OutOrStdout(), "  • OS and arch    %s\n", goRuntimeInfo())
			fmt.Fprintln(cmd.OutOrStdout(), "  • Steps to reproduce the issue")
			fmt.Fprintln(cmd.OutOrStdout(), "  • Relevant logs  fleet logs (audit log), fleet logs --server <name> --service <svc>")
			return nil
		},
	}
}

func openApp(configDir string) (*core.App, error) {
	app, err := core.Open(configDir)
	if err != nil {
		if errors.Is(err, core.ErrNotInitialized) {
			return nil, fmt.Errorf("%w; run `fleet init` first", err)
		}
	}
	// Attribute audited actions to the verified --token (set by enforceToken).
	// This replaces the forgeable FLEET_OPERATOR env var: only a token this
	// process actually validated can set the operator label.
	if app != nil && actingOperator != "" {
		app.SetActingOperator(actingOperator)
	}
	if app != nil && openAppHook != nil {
		openAppHook(app)
	}
	return app, err
}

// openAppHook, when non-nil, adjusts every App the CLI opens. Tests use it to
// install in-process RPC fakes; it is never set in production.
var openAppHook func(*core.App)

func writeJSON(cmd *cobra.Command, payload any) error {
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), string(escapeHiddenJSON(data)))
	return err
}

func writeServerTable(cmd *cobra.Command, servers []core.ServerRecord) error {
	return writeServerTableWithProblems(cmd, servers, nil)
}

// writeServerTableWithProblems is the `server list` table: one row per
// readable record, then one "unreadable" row per record that could not be
// read, with the reason under the table.
func writeServerTableWithProblems(cmd *cobra.Command, servers []core.ServerRecord, unreadable []core.UnreadableServerRecord) error {
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "NAME\tMODE\tADDRESS\tSTATUS\tNODE\tOS/ARCH\tVERSION"); err != nil {
		return err
	}
	for _, server := range servers {
		status := "pending"
		switch {
		case server.Observed.Reachable:
			status = "online"
		case server.Agent.Status == "failed":
			status = "install-failed"
		case server.Agent.Status == "reconcile-required":
			status = "reconcile-required"
		case !server.Observed.LastSeen.IsZero() || server.Observed.LastError != "":
			status = "offline"
		}
		osArch := strings.Trim(strings.Join([]string{server.Observed.OS, server.Observed.Arch}, "/"), "/")
		if osArch == "" {
			osArch = "-"
		}
		node := server.Observed.NodeName
		if node == "" {
			node = "-"
		}
		agentVersion := version.DisplaySemVer(server.Observed.AgentVersion)
		// Node, OS/arch and version come from the agent's hello; a record saved
		// before hello text was neutralised may still carry control characters.
		node, osArch, agentVersion = safetext.Terminal(node, false), safetext.Terminal(osArch, false), safetext.Terminal(agentVersion, false)
		// A record's address and name are text from its file, which an
		// import or a hand edit can fill with terminal control sequences.
		name, address, mode := safetext.Terminal(server.Name, false), safetext.Terminal(server.Address, false), safetext.Terminal(string(server.Mode), false)
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s:%d\t%s\t%s\t%s\t%s\n", name, mode, address, server.Port, status, node, osArch, agentVersion); err != nil {
			return err
		}
	}
	for _, p := range unreadable {
		if _, err := fmt.Fprintf(w, "%s\t-\t-\tunreadable\t-\t-\t-\n", safetext.Terminal(p.Name, false)); err != nil {
			return err
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if len(unreadable) > 0 {
		fmt.Fprintln(cmd.OutOrStdout())
		writeUnreadableServerRecords(cmd.OutOrStdout(), unreadable)
	}
	return nil
}

func goRuntimeInfo() string {
	return runtime.GOOS + "/" + runtime.GOARCH
}

func writeLogOutput(cmd *cobra.Command, result proto.LogReadResult, exportPath string, limits *localLimits) error {
	lines := make([]string, 0, len(result.Lines))
	for _, line := range result.Lines {
		text := line.Text
		if exportPath == "" {
			// Remote log text must not drive the operator's terminal; an
			// --export file keeps the log's exact bytes.
			text = safetext.Terminal(text, false)
		}
		lines = append(lines, fmt.Sprintf("%6d  %s", line.Number, text))
	}
	output := strings.Join(lines, "\n")
	if output != "" {
		output += "\n"
	}
	if exportPath == "" {
		_, err := fmt.Fprint(cmd.OutOrStdout(), output)
		return err
	}
	return limits.writeExport(exportPath, []byte(output), false)
}

func followServiceLogs(ctx context.Context, cmd *cobra.Command, app *core.App, serverName, serviceName, search string, tailLines int, exportPath string, limits *localLimits) error {
	if exportPath != "" {
		if err := limits.writeExport(exportPath, nil, false); err != nil {
			return err
		}
	}
	return app.FollowServiceLogs(ctx, serverName, serviceName, search, tailLines, core.DefaultLogFollowInterval, func(line proto.LogLine) error {
		formatted := fmt.Sprintf("%6d  %s\n", line.Number, line.Text)
		if exportPath == "" {
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "%6d  %s\n", line.Number, safetext.Terminal(line.Text, false))
			return err
		}
		return limits.writeExport(exportPath, []byte(formatted), true)
	})
}

// execJSON is the --json shape: remote stdout/stderr/exit_code stay distinct, and
// fleet-layer/transport failures land in agent_error so they never pollute stdout.
type execJSON struct {
	Server     string `json:"server"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	Signal     string `json:"signal,omitempty"` // the signal that killed the command, by name
	DurationMs int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out"`
	AgentError string `json:"agent_error,omitempty"`

	// Additive fields. Status is set only for targets where the command did NOT
	// run (see execStatus*); a result that ran keeps exactly the shape above.
	Status     string `json:"status,omitempty"`
	Error      string `json:"error,omitempty"`       // why it was blocked (policy/guard/confirm, or its on-fail)
	ApprovalID string `json:"approval_id,omitempty"` // --require-approval: the staged approval
	Command    string `json:"command,omitempty"`     // --dry-run: what would run (secret refs only, never values)
	// OnFail is the --on-fail command's own result, when it ran.
	OnFail *execJSON `json:"on_fail,omitempty"`
}

// classifyAgentError labels a transport/agent failure: host-key | unreachable |
// auth | agent-error. A host key that does not match the pinned one (a
// possible man-in-the-middle) is its own class, checked first: the error
// usually arrives wrapped in a dial error and would otherwise read as
// "unreachable".
func classifyAgentError(err error) string {
	var mismatch *transport.HostKeyMismatchError
	if errors.As(err, &mismatch) {
		return "host-key"
	}
	s := strings.ToLower(err.Error())
	switch {
	case strings.Contains(s, "host key"):
		// The text of a HostKeyMismatchError, for an error that reached us as
		// a string (exec --json's agent_error, health rows).
		return "host-key"
	case strings.Contains(s, "dial"), strings.Contains(s, "refused"), strings.Contains(s, "no route"),
		strings.Contains(s, "unreachable"), strings.Contains(s, "timeout"), strings.Contains(s, "i/o"),
		strings.Contains(s, "daemon is not running"):
		return "unreachable"
	case strings.Contains(s, "auth"), strings.Contains(s, "unauthorized"), strings.Contains(s, "permission"),
		strings.Contains(s, "handshake"):
		return "auth"
	default:
		return "agent-error"
	}
}

// loadCmdPolicyOrFailClosed loads the command policy, distinguishing a MISSING
// policy file (allowed: returns an empty store, nil error, so callers run with no
// command gate) from a CORRUPT/UNREADABLE one (the file exists but won't parse:
// returns a non-nil error so the caller FAILS CLOSED and refuses to run).
//
// NewCmdPolicyStore already returns (empty store, nil) for a missing file and
// (nil, err) for a corrupt one; we wrap the error with operator guidance.
func loadCmdPolicyOrFailClosed(configDir string) (*core.CmdPolicyStore, error) {
	p, err := core.NewCmdPolicyStore(configDir)
	if err != nil {
		return nil, fmt.Errorf("refusing to run: the command policy could not be loaded (fix or remove %s): %w", core.CmdPolicyPath(configDir), err)
	}
	return p, nil
}

// enforceCmdPolicy applies the cmd-policy deny/confirm gate to a single operator-
// supplied command, the same gate `exec` uses. It loads the policy FAIL-CLOSED (a
// corrupt policy refuses the command). A deny match is refused outright; a confirm
// match is refused unless confirmed is true (the caller's --confirm). It returns
// nil when the command may proceed.
//
// This is the shared chokepoint for every code path that runs an arbitrary
// operator-supplied command but is NOT `fleet exec`: `job run`, `guard`, and
// `cron add`. Without it those paths bypassed the deny/confirm policy entirely.
// Services, ports, firewalls and templates are checked in core.
func enforceCmdPolicy(configDir, command string, confirmed bool) error {
	return core.CheckCommandPolicy(configDir, confirmed, command)
}

// addConfirmFlag registers the yes to what the command policy asks about.
func addConfirmFlag(cmd *cobra.Command, target *bool) {
	cmd.Flags().BoolVar(target, "confirm", false, "confirm a change that the command policy asks about")
}

// enforceCommandPolicyForLeaf gates the operator-supplied command carried by the
// `guard` and `cron add` leaf commands through the cmd-policy deny/confirm policy
// — the same gate `exec` applies — from the central PersistentPreRunE hook. These
// two paths execute an arbitrary command on a server but live in command files
// outside exec's preflight, so without this they bypassed the deny/confirm policy
// entirely.
//
// It is a no-op for every other command (including `job run`, which is gated in
// jobs.go where it assembles its command, and `exec`, which gates itself). A
// missing policy allows; a corrupt policy fails closed (via enforceCmdPolicy).
func enforceCommandPolicyForLeaf(cmd *cobra.Command, configDir string) error {
	top, sub := topLevelCommand(cmd)
	switch {
	case top == "guard":
		// `guard <server> <risky command...>`: the command is every positional
		// after the server. guard has no --confirm flag, so a confirm-required
		// pattern blocks it (fail-safe) until the operator amends the policy.
		args := commandPositionalArgs(cmd)
		if len(args) < 2 {
			return nil // arg-count errors are surfaced by cobra's own validator
		}
		command := strings.Join(args[1:], " ")
		if err := enforceCmdPolicy(configDir, command, false); err != nil {
			return err
		}
		// The revert command runs on the server too — when the dead-man timer
		// fires, or on `fleet revert` — so it is held to the same policy.
		// Otherwise a denied command could simply be passed as the "undo".
		if revert := strings.TrimSpace(flagValue(cmd, "revert-cmd")); revert != "" {
			return enforceCmdPolicy(configDir, revert, false)
		}
		return nil
	case top == "cron" && sub == "add":
		// `cron add <server> --cmd <command>`: the command is the --cmd flag. cron
		// add has no --confirm flag, so a confirm-required pattern blocks it.
		command := strings.TrimSpace(flagValue(cmd, "cmd"))
		if command == "" {
			return nil // a required-flag error is surfaced by cobra
		}
		return enforceCmdPolicy(configDir, command, false)
	}
	return nil
}

// flagValue safely returns a string flag's value, or "" when the flag is absent
// on this command (so the helper can probe flags that exist only on some leaves).
func flagValue(cmd *cobra.Command, name string) string {
	if f := cmd.Flags().Lookup(name); f != nil {
		return f.Value.String()
	}
	return ""
}

func newExecCommand(configDir *string) *cobra.Command {
	var all, asJSON, propagateExit bool
	var timeout, backoff time.Duration
	var retries, parallel int
	// Exec-time enforcement flags (FL-003/007/008/010/012/013/027/032).
	var (
		dryRun         bool
		onFail         string
		group          string
		guard          bool
		guardWarn      bool
		confirm        bool
		requireApprove bool
		idempotencyKey string
		secretSpecs    []string
		secretFiles    []string
		remote         remoteInputFlags
	)
	cmd := &cobra.Command{
		Use:               "exec <server> <command>",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Run a shell command on one server or all servers",
		Long: `Run a shell command on a managed server via the fleet agent.

The command runs as the agent's user (root, unless you installed it otherwise)
as: /bin/sh -c '<command>'. On Debian and Ubuntu that is dash, not bash. It is
no login shell: HOME, USER and SHELL are set, but no profile is read, so tools
that a profile adds to PATH (nvm, pyenv) need --login. A pkill -f that matches
its own command line kills that shell too. Windows servers use cmd.exe.

How the command runs:
  --shell bash      run it with this shell instead of /bin/sh
  --login           run it in a login shell, so the user's profile is read
  --script FILE     run this local script instead of a command ('-' = standard
                    input). It is copied to a private file on the server, run by
                    --shell, else the interpreter in its first line, else /bin/sh,
                    and deleted. Its arguments follow the server
  --stdin           send standard input to the command (up to 8 MiB). Without it
                    the command reads nothing, and fleet warns when input is piped
  --env NAME=VALUE  set an environment variable (for secrets use --secret)
  These need an agent of this release or later, and stand before the command.

Flags:
  --json            structured output: {stdout, stderr, exit_code, duration_ms, timed_out, agent_error};
                    a command killed by a signal has "signal": "SIGTERM" and exit code 128+N
  --timeout 30s     abort the command after a duration (reports timed_out)
  --retry N         retry ONLY transport failures (never re-runs a command that ran)
  --backoff 2s      delay between transport retries
  --propagate-exit  exit the fleet process with the remote command's exit code
  --parallel N      with --all/--group, run on up to N servers at once (default 16;
                    1 = one server at a time). Output order never changes: each
                    server's block is printed in target order.

Exit status with --all/--group (the single-server rules, applied to every target):
  non-zero when any server failed: blocked by policy, unreachable, timed out, or a
  non-zero remote exit. With --json the array lists EVERY target (targets that did
  not run carry "status": blocked|staged|dry-run|cached, plus "error" when
  blocked); only a policy block makes the exit status non-zero there. With
  --propagate-exit the first non-zero remote exit code in target order becomes
  the exit status.

Enforcement flags:
  --dry-run             print 'would run: <cmd>' for the target(s) and exit without running
  --group EXPR          run on all servers whose tags match EXPR (like --all, filtered)
  --guard               block the command if it could lock out the controller
  --guard-warn          downgrade --guard to a warning (run anyway)
  --confirm             confirm a command that the cmd-policy marks confirm-required
  --require-approval    stage the command (with these options) for approval instead of
                        running it; 'fleet approve <id>' then runs it (secrets must be
                        VAR=@name references, and --stdin can't be staged)
  --idempotency-key KEY return the cached result for KEY (for an hour) instead of
                        re-running; the cached exit code is replayed too. A run
                        that never reached the server is not cached
  --on-fail '<cmd>'     run this command on the same server if the command fails
                        (its result is the "on_fail" object in --json output)

Secrets:
  --secret VAR=@name    inject a stored secret as an environment variable
  --secret-file VAR=PATH  inject the contents of PATH ('-' = standard input)
  --secret VAR=value    a literal value; it is on the command line, where other
                        local users and the shell history can see it (warned)
  Exact copies of the values are scrubbed from the output (best effort: a
  command that transforms a value, e.g. base64 or set -x, can still print it).

Options of the remote command:
  Quote the remote command as one argument, or put '--' before it, so that
  its options reach it: fleet exec web-01 -- docker ps --all
  fleet refuses one of its own options inside an unquoted command, as in
  'fleet exec web-01 docker ps --all', because it can't tell whose it is.

The command policy (fleet cmd-policy) and --guard also look at the text of a
script and of the input sent with --stdin.

Examples:
  fleet exec web-01 uptime
  fleet exec web-01 --json --timeout 10s "df -h /"
  fleet exec web-01 -- docker ps --all
  fleet exec web-01 --shell bash --login 'pm2 list'
  fleet exec web-01 --script ./deploy.sh -- v2.1 --force
  fleet exec web-01 --stdin 'tar -xz -C /srv/app' < app.tar.gz
  fleet exec --all --json uptime
  fleet exec --group role=web uptime`,
		Args: func(cmd *cobra.Command, args []string) error {
			if remote.script != "" && (all || group != "") {
				return nil // every argument is the script's
			}
			return cobra.MinimumNArgs(1)(cmd, args)
		},
		SilenceUsage: true, // a remote non-zero exit / transport error must not dump usage text
		RunE: func(cmd *cobra.Command, args []string) error {
			commandCtx, stopCommand := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stopCommand()
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()

			// Enforcement stores: a MISSING/fresh policy file is treated as "no
			// policy" (these ctors return a nil error + empty store in that case),
			// so plain `fleet exec` never breaks. But a CORRUPT/UNREADABLE file —
			// the file EXISTS yet won't parse — returns a non-nil error, and we must
			// FAIL CLOSED rather than silently run with the security gate disabled.
			// Treating a corrupt cmd-policy as "no policy" let denied/confirm-gated
			// commands through; treating a corrupt redaction policy as "no redaction"
			// leaked secrets the operator meant to scrub. Both refuse to run.
			cmdPolicy, err := loadCmdPolicyOrFailClosed(*configDir)
			if err != nil {
				return err
			}
			var redactor *core.RedactStore
			if rstore, rerr := core.NewRedactStore(*configDir); rerr == nil {
				redactor = rstore
			} else {
				return fmt.Errorf("refusing to run: the output-redaction policy could not be loaded (fix or remove %s): %w", core.PolicyPath(*configDir), rerr)
			}
			approvals := core.NewApprovalStore(*configDir)
			idemStore := core.NewIdempotencyStore(*configDir)
			// A lookup that misses keeps the key in flight until Put; a run that
			// is not cached (never sent, interrupted) lets go of it here.
			defer idemStore.Close()
			tagStore := core.NewTagStore(*configDir)

			// FL-004: resolve --secret VAR=@name (or VAR=literal) and
			// --secret-file VAR=PATH up front. Each resolved value is injected as
			// an environment variable for the remote command and registered for
			// redaction: exact copies of it are scrubbed from stdout/stderr, the
			// echoed/dry-run command and error messages. This is best effort: a
			// remote command that transforms the value (base64, rev, set -x
			// quoting, a slice of it) prints it in a form the scrub does not
			// recognise. A literal VAR=value is on this process's command line,
			// where other local users and the shell history can see it, so it is
			// warned about; VAR=@name and --secret-file keep it off.
			var secrets []resolvedSecret
			if len(secretSpecs) > 0 {
				secretStore := core.NewSecretStore(*configDir)
				// Load the verified token (if any) so each `@name` reference is
				// authorized against its per-token secret allowlist (FL-004 privesc
				// fix): a scoped exec-capable token can read only the secrets in its
				// AllowSecrets, not every stored secret.
				token, terr := currentVerifiedToken(cmd, *configDir)
				if terr != nil {
					return terr
				}
				for _, spec := range secretSpecs {
					rs, perr := parseSecretSpec(spec, secretStore, token)
					if perr != nil {
						return perr
					}
					if rs.literal {
						fmt.Fprintf(cmd.ErrOrStderr(), "warning: --secret %s takes its value from the command line, where other local users and the shell history can see it; prefer --secret %s=@name (a stored secret) or --secret-file %s=PATH\n", rs.name, rs.name, rs.name)
					}
					secrets = append(secrets, rs)
				}
			}
			if len(secretFiles) > 0 {
				// A scoped token must not read the controller's own key or
				// store files into a remote command's environment.
				limits, err := limitsOf(cmd, *configDir, app)
				if err != nil {
					return err
				}
				for _, spec := range secretFiles {
					if _, path, ok := strings.Cut(spec, "="); ok && path != "" && path != "-" {
						if err := limits.checkPath(path, localUse{}); err != nil {
							return err
						}
					}
				}
				fileSecrets, ferr := readSecretFiles(secretFiles, cmd.InOrStdin(), limits)
				if ferr != nil {
					return ferr
				}
				secrets = append(secrets, fileSecrets...)
			}

			// Which words are the command depends on the targets: with --all or
			// --group there is no server among them.
			words := args
			if !all && group == "" {
				if len(args) < 2 && remote.script == "" {
					return fmt.Errorf("usage: fleet exec <server> <command>")
				}
				words = args[1:]
			}
			main, err := remote.resolve(cmd, *configDir, app, words, secretFileReadsStdin(secretFiles))
			if err != nil {
				return err
			}
			for _, sec := range secrets {
				if _, twice := main.input.Env[sec.name]; twice {
					return fmt.Errorf("%s is set by both --env and a secret", sec.name)
				}
			}
			// Without --stdin the remote command's stdin is the null device:
			// piped input would be dropped without a word (`... | fleet exec
			// web-01 'cat > f'` empties f), so say so, unless another option
			// read it (FND-0540). It is not sent unasked: inside a `while read`
			// loop fleet would eat the rest of the loop's input.
			if !remote.stdin && remote.script != "-" && !secretFileReadsStdin(secretFiles) && execStdinHasInput(cmd.InOrStdin()) {
				fmt.Fprintln(cmd.ErrOrStderr(), "warning: standard input is not sent to the remote command, which reads nothing; add --stdin to send it")
			}

			// --require-approval persists the request so `fleet approve` can run it
			// later. Only secret-store references (VAR=@name) can be persisted; a
			// literal value would be written to approvals.json, so refuse it.
			var stagedExec *core.ApprovalExec
			if requireApprove {
				if len(secretFiles) > 0 {
					return fmt.Errorf("--require-approval only supports stored secrets (--secret VAR=@name): a --secret-file value would be persisted in the approval queue")
				}
				for _, spec := range secretSpecs {
					if _, rhs, _ := strings.Cut(spec, "="); !strings.HasPrefix(rhs, "@") {
						return fmt.Errorf("--require-approval only supports stored secrets (--secret VAR=@name): a literal value would be persisted in the approval queue")
					}
				}
				stagedExec, err = stagedApprovalExec(cmd, timeout, retries, backoff, guard, guardWarn, confirm, onFail, idempotencyKey, secretSpecs, main.input)
				if err != nil {
					return err
				}
			}

			// redact scrubs every resolved secret value (longest first) and then
			// applies the configured output redaction patterns. Secrets go first:
			// a pattern that matched only part of a secret would otherwise leave
			// the rest of it behind. Even one-byte values are redacted:
			// readability never takes precedence over confidentiality. It is a
			// best-effort scrub of exact copies, not a guarantee.
			redact := func(s string) string {
				s = redactSecretValues(s, secrets)
				if redactor != nil {
					s = redactor.Redact(s)
				}
				return s
			}
			// auditText is how a command is written to the audit log: the
			// configured patterns and stored (VAR=@name) secret values are
			// scrubbed, but not values the caller supplied itself (a literal
			// VAR=value or a --secret-file): the caller chose those, so a value
			// equal to the command's own text would otherwise hide what ran.
			storedSecrets := make([]resolvedSecret, 0, len(secrets))
			for _, sec := range secrets {
				if sec.stored {
					storedSecrets = append(storedSecrets, sec)
				}
			}
			auditText := func(s string) string {
				s = redactSecretValues(s, storedSecrets)
				if redactor != nil {
					s = redactor.Redact(s)
				}
				return s
			}

			// withSecrets adds each --secret VAR's resolved value to the
			// variables of input for actual execution. The result contains
			// secret VALUES and must NEVER be printed, echoed, or logged — only
			// handed to app.ExecCommandInputContext, which makes the variables
			// visible to the WHOLE remote command (a `VAR='v' cmd` prefix only
			// reached the first simple command).
			withSecrets := func(input core.ExecInput) core.ExecInput {
				if len(secrets) == 0 {
					return input
				}
				env := make(map[string]string, len(secrets)+len(input.Env))
				maps.Copy(env, input.Env)
				for _, sec := range secrets {
					env[sec.name] = sec.value
				}
				input.Env = env
				return input
			}
			// exportedSecrets holds the servers whose agent got the secrets on the
			// command line, until warnExportedSecrets has said so.
			var exportedSecrets sync.Map
			warnExportedSecrets := func(w execWriters, server string) {
				if _, exported := exportedSecrets.LoadAndDelete(server); exported {
					fmt.Fprintf(w.err, "warning: the agent on %s is too old to take secrets separately, so their values were part of the command line there, where other local users could see them; update it with `fleet update apply --server %s`\n", server, server)
				}
			}
			execRemote := func(ctx context.Context, server string, command remoteCommand) (proto.ExecResult, error) {
				r, delivery, err := app.ExecCommandInputContext(ctx, server, command.command, withSecrets(command.input))
				if len(secrets) > 0 && delivery == core.ExecEnvShellExport {
					exportedSecrets.Store(server, true)
				}
				if err != nil {
					// Defence in depth: never let a value slip out via an error.
					if msg := redactSecretValues(err.Error(), secrets); msg != err.Error() {
						err = redactedError{msg: msg, err: err}
					}
				}
				return r, err
			}

			// displayPrefix builds the SAFE assignment prefix for echo/dry-run:
			// `NAME=value VAR1=@name1 ... `. It never contains a secret value.
			displayPrefix := envDisplayPrefix(main.input.Env, secrets)

			// agentPortFor resolves a server's agent SSH port for the safety guard,
			// matching firewallsafe.go: ServerRecord.Port, then the controller
			// default, then 2222. A lookup failure yields 0 (AnalyzeCommandSafety
			// then assumes 2222 itself).
			agentPortFor := func(server string) int {
				record, gerr := app.GetServer(server)
				if gerr != nil {
					return 0
				}
				if record.Port != 0 {
					return record.Port
				}
				if app.Config.Runtime.DefaultAgentPort != 0 {
					return app.Config.Runtime.DefaultAgentPort
				}
				return 2222
			}

			// runOnce applies a deadline that is carried in the RPC envelope. The
			// transport closes the timed-out channel and the agent independently uses
			// the same deadline to kill the complete remote process group. Whichever
			// side notices first, the result is reported as a timeout (see
			// execTimedOut): the agent's own kill used to race the controller's
			// deadline and surface as a bare exit -1 or a transport error.
			runOnce := func(server string, command remoteCommand) (proto.ExecResult, bool, error) {
				if timeout <= 0 {
					start := time.Now()
					r, e := execRemote(commandCtx, server, command)
					if e == nil && agentDefaultLimitHit(r, time.Since(start)) {
						return timedOutExecOutput(r), true,
							fmt.Errorf("timed out after %s (the agent's default command limit): %w", agentDefaultExecTimeout, context.DeadlineExceeded)
					}
					return r, false, e
				}
				execCtx, cancel := context.WithTimeout(commandCtx, timeout)
				defer cancel()
				deadline, _ := execCtx.Deadline()
				r, e := execRemote(execCtx, server, command)
				if execTimedOut(execCtx, commandCtx, timeout, deadline, time.Now(), r, e) {
					return timedOutExecOutput(r), true, fmt.Errorf("timed out after %s: %w", timeout, context.DeadlineExceeded)
				}
				return r, false, e
			}
			// run retries only transport-class failures where the command never
			// reached execution (transport.RequestNotSent: the dial failed, the
			// reverse agent was not connected, the request was never written),
			// never a command that ran or might have: a connection that dropped
			// while waiting for the reply may mean it ran.
			run := func(server string, command remoteCommand) (res proto.ExecResult, timedOut bool, dur time.Duration, agentErr error) {
				for attempt := 0; ; attempt++ {
					start := time.Now()
					res, timedOut, agentErr = runOnce(server, command)
					dur = time.Since(start)
					var tooOld *core.AgentTooOldError
					if agentErr == nil || timedOut || attempt >= retries || !transport.RequestNotSent(agentErr) || errors.As(agentErr, &tooOld) {
						return
					}
					select {
					case <-time.After(backoff):
					case <-commandCtx.Done():
						return
					}
				}
			}
			toJSON := func(server string, r proto.ExecResult, timedOut bool, agentErr error, dur time.Duration) execJSON {
				j := execJSON{Server: server, Stdout: redact(r.Stdout), Stderr: redact(r.Stderr), ExitCode: r.ExitCode, Signal: r.Signal, DurationMs: dur.Milliseconds(), TimedOut: timedOut}
				if agentErr != nil {
					// Scrub secret/redacted content from the transport/agent error too:
					// an agent error string can echo back a value that we redact from
					// stdout/stderr, so it must pass through the same redact() closure.
					// Every consumer (--json output, the human-mode error, and
					// printExecHuman) reads j.AgentError, so redacting here covers them all.
					j.AgentError = redact(agentErr.Error())
				}
				return j
			}

			// preflight runs the policy/safety checks that must pass before a command
			// executes on a server, in the fixed order:
			//   deny-list -> guard -> confirm-required -> require-approval.
			// It returns (blocked=true, "", err) to refuse the command,
			// (true, approvalID, nil) when the command was staged for approval, or
			// (false, "", nil) to proceed. A non-nil err on block carries the reason.
			// Human notes go to w (per server, so concurrent targets never interleave).
			preflight := func(w execWriters, server string, command remoteCommand) (bool, string, error) {
				// 1. deny-list (always on).
				if cmdPolicy != nil {
					for _, text := range command.checked {
						if denied, pat := cmdPolicy.MatchDeny(text); denied {
							return true, "", fmt.Errorf("command blocked by cmd-policy deny pattern %q", pat)
						}
					}
				}
				// 2. guard — detect self-lockout risk.
				if guard || guardWarn {
					var warnings []string
					for _, text := range command.checked {
						for _, warning := range core.AnalyzeCommandSafety(text, agentPortFor(server)) {
							if !slices.Contains(warnings, warning) {
								warnings = append(warnings, warning)
							}
						}
					}
					if len(warnings) > 0 {
						for _, warning := range warnings {
							fmt.Fprintf(w.err, "guard [%s]: %s\n", server, warning)
						}
						if !guardWarn {
							return true, "", fmt.Errorf("command blocked by --guard on %s (pass --guard-warn to run anyway)", server)
						}
					}
				}
				// 3. confirm-required.
				if cmdPolicy != nil {
					for _, text := range command.checked {
						if needs, pat := cmdPolicy.MatchConfirm(text); needs && !confirm {
							return true, "", fmt.Errorf("command matches cmd-policy confirm pattern %q — pass --confirm to run it", pat)
						}
					}
				}
				// 4. require-approval — stage (with the exec options `fleet approve`
				// must run it with) and refuse. A --dry-run never stages anything:
				// it falls through to the dry-run preview below.
				if requireApprove && !dryRun {
					// Only a real, registered server can be staged: the name is
					// later passed to `fleet exec` by `fleet approve`.
					record, gerr := app.GetServer(server)
					if gerr != nil {
						return true, "", fmt.Errorf("stage approval: %w", gerr)
					}
					origin := core.ApprovalOrigin{Operator: app.Operator(), Target: core.ApprovalTarget(record)}
					if tok, terr := currentVerifiedToken(cmd, *configDir); terr != nil {
						return true, "", terr
					} else if tok != nil {
						origin.TokenHash = tok.Hash
					}
					id, serr := approvals.StageRequest(server, command.stagedText(), core.DefaultApprovalTTL, stagedExec, origin)
					if serr != nil {
						return true, "", fmt.Errorf("stage approval: %w", serr)
					}
					_ = app.Audit("approval.stage", server, fmt.Sprintf("id=%s command=%q", id, auditText(displayPrefix+command.display)))
					fmt.Fprintf(w.note, "staged approval %s for %s — run: fleet approve %s\n", id, server, id)
					return true, id, nil
				}
				return false, "", nil
			}

			// execOne runs the full per-server pipeline for one target and prints the
			// result in human mode (used by single-server and --all/--group human
			// paths). It returns the execJSON it produced (for --json aggregation;
			// targets that did not run carry a Status), a skip flag (preflight
			// short-circuited: blocked, approval staged, dry-run, or idempotency hit),
			// and a fatal error (deny/guard/confirm block).
			// idemKey derives the per-(server,command) cache key from the bare
			// --idempotency-key. CRITICAL: keying on the bare flag alone collides
			// across servers (under --all/--group every server would return the
			// FIRST server's cached result) and across different commands sharing a
			// key. Composite-keying with the server and command isolates each entry.
			// The "\x00" separators are bytes that cannot appear in a server name or
			// the user key, so concatenation is unambiguous.
			idemKey := func(server string, command remoteCommand) string {
				sum := sha256.Sum256([]byte(idempotencyKey + "\x00" + server + "\x00" + command.identity()))
				return hex.EncodeToString(sum[:])
			}

			execOne := func(w execWriters, server string, command remoteCommand, printHeader, human bool) (execJSON, bool, error) {
				if blocked, approvalID, berr := preflight(w, server, command); blocked {
					if berr != nil {
						return execJSON{Server: server, Status: execStatusBlocked, Error: redact(berr.Error())}, true, berr
					}
					return execJSON{Server: server, Status: execStatusStaged, ApprovalID: approvalID}, true, nil
				}
				// dry-run: print the resolved command and skip execution. The secret
				// DISPLAY prefix (VAR=@name) is shown, NEVER the resolved value. It
				// comes before the idempotency lookup, which would claim the key.
				if dryRun {
					shown := redact(displayPrefix + command.display)
					fmt.Fprintf(w.note, "would run: %s [%s]\n", shown, server)
					return execJSON{Server: server, Status: execStatusDryRun, Command: shown}, true, nil
				}
				// idempotency-hit: replay the cached result instead of running. It is
				// not "skipped": its exit code, timeout and error decide the exit
				// status as they did when it ran. A cache that cannot be read
				// refuses the run, since running anyway would repeat the command on
				// every retry.
				if idempotencyKey != "" {
					cached, ok, lerr := idemStore.Lookup(idemKey(server, command))
					if lerr != nil {
						berr := fmt.Errorf("--idempotency-key: %w", lerr)
						return execJSON{Server: server, Status: execStatusBlocked, Error: redact(berr.Error())}, true, berr
					}
					if ok {
						if human {
							fmt.Fprintf(w.out, "idempotency-key %s: cached result\n%s\n", idempotencyKey, redact(cached))
						}
						var cj execJSON
						if uerr := json.Unmarshal([]byte(cached), &cj); uerr == nil {
							cj.Stdout = redact(cj.Stdout)
							cj.Stderr = redact(cj.Stderr)
							cj.Status = execStatusCached
							return cj, false, nil
						}
						return execJSON{Server: server, Stdout: redact(cached), Status: execStatusCached}, false, nil
					}
				}
				// Record what is about to run before it is sent, so a controller
				// killed while the command runs still leaves an entry.
				task := taskLabel(displayPrefix + command.display)
				_ = app.Audit("exec.run.start", server, task+fmt.Sprintf("command=%q", auditText(displayPrefix+command.display)))
				// run, then redact, then handle on-fail.
				r, timedOut, dur, agentErr := run(server, command)
				warnExportedSecrets(w, server)
				j := toJSON(server, r, timedOut, agentErr, dur)
				// Audit what ran: the displayed command (secret references, never
				// values), redacted, with its exit code / timeout / error.
				_ = app.Audit("exec.run", server, task+execAuditDetails(auditText(displayPrefix+command.display), j))
				// Cache the outcome, unless the command never reached the server
				// (nothing was sent, or this run was interrupted before or while
				// sending): replaying that failure would keep a retry from ever
				// running it.
				if idempotencyKey != "" && !(agentErr != nil && (transport.RequestNotSent(agentErr) || errors.Is(agentErr, context.Canceled) || commandCtx.Err() != nil)) {
					if data, merr := json.Marshal(j); merr == nil {
						_ = idemStore.Put(idemKey(server, command), string(data), time.Hour)
					}
				}
				// on-fail: a non-zero exit, timeout, or transport error triggers it.
				failed := agentErr != nil || timedOut || r.ExitCode != 0
				if onFail != "" && failed {
					// The on-fail command is a full remote command and MUST pass the
					// same preflight gate as the main one (deny-list, guard, confirm,
					// require-approval). Without this it was a complete gate bypass.
					undo := command.alongside(onFail)
					if blocked, _, berr := preflight(w, server, undo); blocked {
						if human {
							printExecResult(w, j, printHeader)
							if berr != nil {
								fmt.Fprintf(w.err, "--- on-fail blocked: %v ---\n", redact(berr.Error()))
							}
						}
						if berr != nil {
							j.Error = redact("on-fail blocked: " + berr.Error())
						}
						return j, false, berr
					}
					_ = app.Audit("exec.run.start", server, fmt.Sprintf("command=%q on_fail=true", auditText(displayPrefix+undo.display)))
					or, oTimedOut, oDur, oAgentErr := run(server, undo)
					oj := toJSON(server, or, oTimedOut, oAgentErr, oDur)
					_ = app.Audit("exec.run", server, execAuditDetails(auditText(displayPrefix+undo.display), oj)+" on_fail=true")
					if human {
						printExecResult(w, j, printHeader)
						fmt.Fprintf(w.out, "--- on-fail: %s ---\n", redact(onFail))
						printExecHuman(w.out, w.err, oj, false)
					}
					j.OnFail = &oj
					return j, false, nil
				}
				if human {
					printExecResult(w, j, printHeader)
				}
				return j, false, nil
			}

			// resolveTargets returns the server set for --all / --group, or nil when
			// neither is set. --group takes precedence over --all when both are given.
			resolveTargets := func() ([]string, bool, error) {
				servers, lerr := app.ListServers()
				if lerr != nil {
					return nil, false, lerr
				}
				names := make([]string, len(servers))
				for i, s := range servers {
					names[i] = s.Name
				}
				if group != "" {
					matched, merr := tagStore.ServersMatching(group, names)
					if merr != nil {
						return nil, false, merr
					}
					return matched, true, nil
				}
				if all {
					return names, true, nil
				}
				return nil, false, nil
			}

			if parallel < 1 {
				return fmt.Errorf("--parallel must be at least 1")
			}
			targets, multi, err := resolveTargets()
			if err != nil {
				return err
			}

			// In --json mode stdout carries only JSON: human notes (staged
			// approvals, dry-run lines) go to stderr instead.
			noteStream := cmd.OutOrStdout()
			if asJSON {
				noteStream = cmd.ErrOrStderr()
			}

			if multi {
				if len(targets) == 0 && group != "" {
					return fmt.Errorf("no servers match --group %q", group)
				}
				n := len(targets)
				out := make([]execJSON, n)
				skipped := make([]bool, n)
				errs := make([]error, n)
				// Servers run concurrently (bounded by --parallel), but each one's
				// output is captured and replayed in target order as soon as every
				// earlier target has finished, so the printed result is identical
				// to running them one after another.
				captures := make([]execCapture, n)
				flusher := core.NewOrderedFlusher(n, func(i int) {
					captures[i].replay(cmd.OutOrStdout(), cmd.ErrOrStderr())
					captures[i] = execCapture{}
				})
				core.ForEachLimit(n, parallel, func(i int) {
					w := captures[i].writers(asJSON)
					out[i], skipped[i], errs[i] = execOne(w, targets[i], main, true, !asJSON)
					if !asJSON {
						// Human mode has printed (captured) this target's output;
						// only its status decides the exit code, so the output
						// is not kept a second time until the last server ends
						// (FND-0539).
						out[i] = withoutExecOutput(out[i])
					}
					flusher.Done(i)
				})
				if asJSON {
					// Every target is listed, in target order; targets that did not
					// run carry a status (and the block reason in "error").
					if encErr := json.NewEncoder(cmd.OutOrStdout()).Encode(out); encErr != nil {
						return encErr
					}
				}
				// Surface any per-server block reason without aborting the others.
				for i := range errs {
					if errs[i] != nil {
						fmt.Fprintf(cmd.ErrOrStderr(), "%s: %v\n", targets[i], errs[i])
					}
				}
				code, failure := fanoutExitStatus(out, skipped, errs, asJSON, propagateExit)
				if code != 0 {
					_ = idemStore.Close()
					_ = app.Close()
					exitProcess(propagatedExitCode(code))
					return nil
				}
				return failure
			}

			serverName := args[0]
			direct := execWriters{out: cmd.OutOrStdout(), err: cmd.ErrOrStderr(), note: noteStream}
			j, skip, eerr := execOne(direct, serverName, main, false, !asJSON)
			if eerr != nil {
				// --json always prints the object, refusals included: a blocked
				// --on-fail still carries the main command's result.
				if asJSON && j.Server != "" {
					if encErr := json.NewEncoder(cmd.OutOrStdout()).Encode(j); encErr != nil {
						return encErr
					}
				}
				return eerr
			}
			if skip {
				if asJSON && j.Server != "" {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(j)
				}
				return nil
			}

			if asJSON {
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(j); err != nil {
					return err
				}
				if propagateExit && j.AgentError == "" && !j.TimedOut && j.ExitCode != 0 {
					_ = idemStore.Close()
					_ = app.Close()
					exitProcess(propagatedExitCode(j.ExitCode))
				}
				return nil // JSON mode never errors on a remote non-zero exit
			}

			// Human mode: execOne already printed stdout/stderr. Mirror the original
			// error semantics (transport error / timeout / non-zero exit).
			if j.AgentError != "" {
				return fmt.Errorf("%s: %s", classifyAgentErrorStr(j.AgentError), j.AgentError)
			}
			if j.TimedOut {
				return fmt.Errorf("timed out after %s", timeout)
			}
			if j.ExitCode != 0 {
				if propagateExit {
					_ = idemStore.Close()
					_ = app.Close()
					exitProcess(propagatedExitCode(j.ExitCode))
				}
				return remoteExitError(j)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "run on all servers concurrently")
	cmd.Flags().IntVar(&parallel, "parallel", execDefaultParallel, "with --all/--group, run on up to N servers at once (1 = one at a time); output stays in target order")
	cmd.Flags().BoolVar(&asJSON, "json", false, "structured JSON output (stdout/stderr/exit_code/duration/agent_error)")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "abort the command after this duration (e.g. 30s)")
	cmd.Flags().IntVar(&retries, "retry", 0, "retry transport failures up to this many times")
	cmd.Flags().DurationVar(&backoff, "backoff", 2*time.Second, "delay between transport retries")
	cmd.Flags().BoolVar(&propagateExit, "propagate-exit", false, "exit with the remote command's exit code")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print 'would run: <cmd>' for the target(s) and exit without running")
	cmd.Flags().StringVar(&onFail, "on-fail", "", "run this command on the same server if the command fails")
	cmd.Flags().StringVar(&group, "group", "", "run on all servers whose tags match EXPR (e.g. role=web)")
	cmd.Flags().BoolVar(&guard, "guard", false, "block the command if it could lock out the controller")
	cmd.Flags().BoolVar(&guardWarn, "guard-warn", false, "downgrade --guard to a warning and run anyway")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm a command flagged confirm-required by cmd-policy")
	cmd.Flags().BoolVar(&requireApprove, "require-approval", false, "stage the command for approval instead of running it")
	cmd.Flags().StringVar(&idempotencyKey, "idempotency-key", "", "return the cached result for KEY instead of re-running")
	cmd.Flags().StringArrayVar(&secretSpecs, "secret", nil, "inject a secret as an env var: VAR=@name (resolve a stored secret) or VAR=literal (visible to other local users; prefer @name or --secret-file); exact copies of the values are scrubbed from the output (best effort)")
	cmd.Flags().StringArrayVar(&secretFiles, "secret-file", nil, "inject a secret read from a file as an env var: VAR=PATH ('-' reads standard input); scrubbed from the output like --secret")
	remote.register(cmd, true)
	return cmd
}

// execStdinHasInput reports whether exec's stdin is a pipe or a non-empty
// file: input someone meant for the remote command. A terminal, the null
// device (cron, CI) and a closed stdin are not. Replaceable in tests.
var execStdinHasInput = func(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok || f == nil {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	mode := info.Mode()
	return mode&os.ModeNamedPipe != 0 || (mode.IsRegular() && info.Size() > 0)
}

// secretFileReadsStdin reports whether a --secret-file takes its value from
// standard input ("VAR=-").
func secretFileReadsStdin(specs []string) bool {
	for _, spec := range specs {
		if _, path, ok := strings.Cut(spec, "="); ok && path == "-" {
			return true
		}
	}
	return false
}

// printExecResult prints one exec result in human mode. printExecHuman
// shows only the error under a multi-server header when the agent call
// failed; a command stopped by a timeout still printed something before it
// was killed, and that partial output follows the header (FND-0538).
func printExecResult(w execWriters, j execJSON, printHeader bool) {
	printExecHuman(w.out, w.err, j, printHeader)
	if printHeader && j.AgentError != "" {
		if j.Stdout != "" {
			fmt.Fprint(w.out, j.Stdout)
		}
		if j.Stderr != "" {
			fmt.Fprint(w.err, j.Stderr)
		}
	}
}

// timedOutExecOutput keeps what a command printed before a timeout stopped
// it (the agent returns it with the timed_out reply), and nothing else: the
// result stays a timeout, without an exit code (FND-0538).
func timedOutExecOutput(r proto.ExecResult) proto.ExecResult {
	return proto.ExecResult{Stdout: r.Stdout, Stderr: r.Stderr}
}

// withoutExecOutput drops a printed result's stdout and stderr, keeping
// what decides the exit status.
func withoutExecOutput(j execJSON) execJSON {
	j.Stdout, j.Stderr = "", ""
	if j.OnFail != nil {
		of := *j.OnFail
		of.Stdout, of.Stderr = "", ""
		j.OnFail = &of
	}
	return j
}

// propagatedExitCode is the process exit status for a remote exit code
// under --propagate-exit. Unix keeps only the low 8 bits of an exit status,
// so a Windows code of 256 or 512 would exit 0, as success: a code above 255
// becomes 1 (FND-0537). A negative code (-1 for a command killed by a
// signal) is passed on as before, unless its low 8 bits are zero.
func propagatedExitCode(code int) int {
	if code > 255 || (code < 0 && code&0xff == 0) {
		return 1
	}
	return code
}

// resolvedSecret is a single --secret / --secret-file binding after
// resolution: the env VAR, the resolved value (kept out of all output), and the
// safe display reference shown in echoes/dry-run/audit (e.g. "VAR=@name", or
// "VAR=***" for a literal or a file).
type resolvedSecret struct {
	name    string // env var name (VAR)
	value   string // resolved value — NEVER printed/echoed/logged
	display string // safe reference for echo/dry-run, never the value
	// stored is set for VAR=@name, whose value comes from the secret store.
	stored bool
	// literal is set for VAR=value, given on this process's command line.
	literal bool
}

// redactSecretValues replaces every non-empty resolved value with the redaction
// placeholder, longest value first, so a value that is the start of a longer
// one cannot leave the longer one's tail behind. Empty values are skipped
// because replacing the empty string would corrupt all output without
// protecting any secret bytes.
func redactSecretValues(output string, secrets []resolvedSecret) string {
	values := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		values = append(values, secret.value)
	}
	return core.MaskValues(output, values)
}

// parseSecretSpec parses one --secret token. The safe form is `VAR=@name`, which
// resolves the stored secret `name` via the SecretStore. `VAR=literal` is also
// accepted (the value is taken verbatim) but is displayed as `VAR=***` so the
// literal never appears in echoes/dry-run. Both forms keep the value out of the
// returned display string, and a malformed spec is reported without echoing it
// (it may be a value with the name missing).
//
// token is the verified RBAC token for this invocation (nil for an unscoped
// invocation). For the `@name` form it enforces the per-token secret allowlist
// (FL-004 privesc fix) BEFORE reading the value: a scoped token may resolve only
// secrets in its AllowSecrets, so an exec-capable but scoped token can no longer
// read every stored secret by injecting `--secret VAR=@other`. A literal value
// carries no stored-secret reference and is not gated.
func parseSecretSpec(spec string, store *core.SecretStore, token *core.Token) (resolvedSecret, error) {
	name, rhs, ok := strings.Cut(spec, "=")
	name = strings.TrimSpace(name)
	if !ok || name == "" {
		return resolvedSecret{}, errors.New("invalid --secret: expected VAR=@name or VAR=literal (the value is not shown)")
	}
	if err := validateEnvVarName(name); err != nil {
		return resolvedSecret{}, err
	}
	if strings.HasPrefix(rhs, "@") {
		secretName := strings.TrimSpace(strings.TrimPrefix(rhs, "@"))
		// Per-token secret authorization: a scoped token may reference only the
		// secrets in its AllowSecrets; an unscoped admin token is unrestricted.
		if token != nil {
			if err := core.AuthorizeSecret(*token, secretName); err != nil {
				return resolvedSecret{}, err
			}
		}
		value, err := store.Get(secretName)
		if err != nil {
			return resolvedSecret{}, err
		}
		return resolvedSecret{name: name, value: value, display: name + "=@" + secretName, stored: true}, nil
	}
	// Literal value: accepted, but masked in every display path.
	return resolvedSecret{name: name, value: rhs, display: name + "=***", literal: true}, nil
}

// maxSecretFileBytes bounds a --secret-file value.
const maxSecretFileBytes = 1 << 20

// readSecretFiles resolves --secret-file VAR=PATH specs. PATH "-" reads
// standard input (at most one spec may). The value is the file's contents
// with a single trailing newline (\n or \r\n) removed, as `echo` and editors
// leave one.
func readSecretFiles(specs []string, stdin io.Reader, limits *localLimits) ([]resolvedSecret, error) {
	out := make([]resolvedSecret, 0, len(specs))
	usedStdin := false
	for _, spec := range specs {
		name, path, ok := strings.Cut(spec, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" || path == "" {
			return nil, fmt.Errorf("invalid --secret-file %q: expected VAR=PATH ('-' for standard input)", spec)
		}
		if err := validateEnvVarName(name); err != nil {
			return nil, err
		}
		var r io.Reader
		if path == "-" {
			if usedStdin {
				return nil, errors.New("--secret-file: only one secret can be read from standard input")
			}
			usedStdin = true
			r = stdin
		} else {
			f, err := os.Open(path) // #nosec G304 -- operator-selected secret file is the flag's contract
			if err != nil {
				return nil, fmt.Errorf("--secret-file %s: %w", name, err)
			}
			defer f.Close()
			info, err := f.Stat()
			if err == nil {
				err = limits.CheckSource(path, info)
			}
			if err != nil {
				return nil, fmt.Errorf("--secret-file %s: %w", name, err)
			}
			r = f
		}
		data, err := io.ReadAll(io.LimitReader(r, maxSecretFileBytes+1))
		if err != nil {
			return nil, fmt.Errorf("--secret-file %s: %w", name, err)
		}
		if len(data) > maxSecretFileBytes {
			return nil, fmt.Errorf("--secret-file %s: larger than %d bytes", name, maxSecretFileBytes)
		}
		value := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
		if value == "" {
			return nil, fmt.Errorf("--secret-file %s: the file is empty", name)
		}
		out = append(out, resolvedSecret{name: name, value: value, display: name + "=***"})
	}
	return out, nil
}

// validateEnvVarName ensures VAR is a safe POSIX-ish environment variable name
// so it can be prefixed onto the remote command without quoting surprises.
func validateEnvVarName(name string) error {
	for i, r := range name {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r == '_':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return fmt.Errorf("invalid env var name %q in --secret (use [A-Za-z_][A-Za-z0-9_]*)", name)
		}
	}
	if name == "" {
		return fmt.Errorf("empty env var name in --secret")
	}
	return nil
}

// classifyAgentErrorStr is classifyAgentError for an already-stringified error.
func classifyAgentErrorStr(s string) string { return classifyAgentError(fmt.Errorf("%s", s)) }

func newSyncAgentCommand(configDir *string) *cobra.Command {
	var targetServers []string
	var background bool
	cmd := &cobra.Command{
		Use:   "sync-agent",
		Short: "Sync agent versions; Linux restarts automatically, Windows activation is manual",
		Long: `Checks the agent version on every managed server (or the servers you specify
with --server) against the currently installed controller version.

If versions differ, Fleet downloads, verifies, and replaces the agent binary.
On Linux managed nodes, it schedules a systemd service restart automatically.
On Windows managed nodes, Fleet delivers and replaces the executable but cannot
restart or reverify the live Windows service automatically; restart it with
Windows tooling, reconnect, and verify the live agent version. Servers already
running the correct version are skipped.

With updates.policy = "auto-update" in config.toml this also runs automatically
every hour, in the background helper (see ` + "`fleet helper status`" + `) or the daemon;
with any other policy, agents that are behind are only reported. See
` + "`fleet sync-agent auto`" + ` to check on it or turn it off.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			if background {
				// The background helper now runs automatic syncs itself; this
				// flag remains for anything that still starts one this way (a
				// release before the helper), with output to the agent-sync log.
				return app.RunBackgroundAgentSync(cmd.Context(), cmd.ErrOrStderr())
			}
			// Stream per-server progress to stderr as each server (synced
			// concurrently) starts/finishes, so the operator sees instant feedback
			// instead of waiting silently for one big result. stdout stays clean
			// JSON for piping. The callback is invoked serially by SyncAgent.
			errOut := cmd.ErrOrStderr()
			fmt.Fprintln(errOut, "Syncing agents across the fleet (in parallel)...")
			progress := func(p core.SyncAgentProgress) {
				switch p.State {
				case "start":
					fmt.Fprintf(errOut, "  → %s: checking/updating...\n", p.Server)
				case "updated":
					fmt.Fprintf(errOut, "  ✓ %s: updated %s → %s\n", p.Server, p.From, p.To)
				case "pending-activation":
					fmt.Fprintf(errOut, "  ⚠ %s: delivered %s → %s; restart and reconnect to activate/verify\n", p.Server, p.From, p.To)
				case "uptodate":
					fmt.Fprintf(errOut, "  • %s: already up to date (%s)\n", p.Server, p.From)
				case "error":
					fmt.Fprintf(errOut, "  ✗ %s: %s\n", p.Server, p.Err)
				}
			}
			result, err := runAgentSync(app, cmd.Context(), targetServers, core.AgentSyncOptions{
				Trigger:  "manual",
				Wait:     true,
				OnWait:   func() { fmt.Fprintln(errOut, "  … an agent sync is already running; waiting for it to finish") },
				Progress: progress,
			})
			var partial *core.PartialFailureError
			if err != nil && !errors.As(err, &partial) {
				if len(result.NotStarted) > 0 {
					// Interrupted: print what was done and what was left.
					return errors.Join(err, writeJSON(cmd, result))
				}
				return err
			}
			fmt.Fprintf(errOut, "Done: %d updated/delivered, %d up to date, %d failed.\n", result.Synced, result.AlreadyUpToDate, result.Failed)
			if werr := writeJSON(cmd, result); werr != nil {
				return werr
			}
			if partial != nil {
				// D1: 3 when some servers failed and others succeeded, 1 when
				// none succeeded; the result above is printed either way.
				return exitPartialFailure(cmd, app, partial)
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&targetServers, "server", nil, "sync only the specified server(s) instead of all")
	cmd.Flags().BoolVar(&background, "background", false, "run as the automatic background sync (used internally)")
	_ = cmd.Flags().MarkHidden("background")
	cmd.AddCommand(newSyncAgentAutoCommand(configDir))
	return cmd
}

func newSSHCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:               "ssh <server>",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Open an interactive root shell on a server",
		Args:              cobra.ExactArgs(1),
		SilenceUsage:      true,
		RunE: func(cmd *cobra.Command, args []string) error {
			// `ssh` opens an INTERACTIVE root shell: no individual command crosses the
			// transport, so the cmd-policy deny/confirm gate that protects `exec`,
			// `guard`, `cron add`, etc. cannot constrain anything typed inside it. A
			// configured cmd-policy (ANY deny OR confirm pattern) is therefore an
			// explicit operator intent to restrict commands, and `ssh` would silently
			// bypass it. Fail safe: when a non-empty cmd-policy is configured, refuse
			// `ssh` outright. (A corrupt policy also refuses, via fail-closed load.)
			if err := refuseSSHUnderCmdPolicy(*configDir); err != nil {
				return err
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			// Git Bash's own window is a pipe to a Windows program: there is
			// no terminal to copy the size of, or to pass keys through.
			if isatty.IsCygwinTerminal(os.Stdin.Fd()) {
				fmt.Fprintln(cmd.ErrOrStderr(), "note: this window is not a Windows console, so the remote terminal can't follow its size; use Windows Terminal, or run: winpty fleet ssh "+args[0])
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
			defer stop()
			err = app.RunSSHSessionContext(ctx, args[0], cmd.OutOrStdout())
			_ = app.Close()
			if ended := endedByToken(cmd.Context(), nil); ended != nil {
				return ended
			}
			// Exit with the remote shell's status, as ssh(1) does.
			var exitErr *core.RemoteExitError
			if errors.As(err, &exitErr) {
				exitProcess(exitErr.Code)
				return nil
			}
			// Ended on purpose by a signal (Ctrl-C, SIGTERM, a closed
			// terminal): the remote shell was ended (D16). Exit quietly with
			// 128+signal, as a shell does, rather than print it as an error.
			if errors.Is(err, core.ErrSSHSessionEnded) {
				exitProcess(sshEndedExitCode(err))
				return nil
			}
			return err
		},
	}
}

// sshEndedExitCode is the exit status of a `fleet ssh` session ended by a
// signal: 128 plus the signal number. os/signal reports the signal only in
// the cause's text ("interrupt signal received"); an unrecognized cause
// exits 1.
func sshEndedExitCode(err error) int {
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM} {
		if strings.Contains(err.Error(), sig.String()+" signal received") {
			return 128 + int(sig)
		}
	}
	return 1
}

// refuseSSHUnderCmdPolicy denies `fleet ssh` whenever a non-empty command policy
// is configured. An interactive shell cannot be policy-checked command-by-command,
// so a configured deny/confirm policy — the operator's intent to constrain what
// may run — must not be bypassable by opening a shell. A MISSING policy allows ssh
// (returns nil); a CORRUPT policy fails closed (refuses) via the fail-closed load.
// The refusal is a *webui.TerminalBlockedError, for the terminals of the console
// and the apps.
func refuseSSHUnderCmdPolicy(configDir string) error {
	policy, err := loadCmdPolicyOrFailClosed(configDir)
	if err != nil {
		return &webui.TerminalBlockedError{Message: "No shell is opened, because the rules for commands cannot be read", Hint: err.Error()}
	}
	if policy == nil {
		return nil
	}
	deny, confirm := len(policy.DenyPatterns()), len(policy.ConfirmPatterns())
	if deny+confirm == 0 {
		return nil
	}
	return &webui.TerminalBlockedError{
		Message: fmt.Sprintf("No shell is opened while there are rules for commands (%d that never run, %d that ask first), because nobody could check what is typed in it", deny, confirm),
		Hint:    "Run single commands instead (`fleet exec`), which are checked. `fleet cmd-policy show` lists the rules; without any, shells open again.",
	}
}

func newRecoverCommand(configDir *string) *cobra.Command {
	var (
		fromDir    string
		dbBackend  string
		dbDSN      string
		dbDSNFile  string
		skipVerify bool
	)
	cmd := &cobra.Command{
		Use:   "recover",
		Short: "Re-attach fleet to an existing config directory after a reinstall or migration",
		Long: `Recover re-points this fleet installation to an existing config directory.
Use this after reinstalling the OS, moving to a new machine, or after a
broken upgrade that left the binary without its config.

For SQLite (the default), fleet checks that the database files in the
config dir still exist. For PostgreSQL/MySQL/MariaDB, it connects with
the DSN from the existing config and verifies connectivity. --db-backend and
--db-dsn replace what that config says for this check only; to change it, use
'fleet config edit' afterwards.

If the controller version does not match what was last used with that
config, fleet will tell you which version to downgrade to before proceeding.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if fromDir == "" {
				return fmt.Errorf("--from-dir is required: specify the existing fleet config directory")
			}
			dsn, err := dsnFromFlags(cmd, "db-dsn", dbDSN, "db-dsn-file", dbDSNFile)
			if err != nil {
				return err
			}
			return core.Recover(core.RecoverOptions{
				TargetConfigDir:  *configDir,
				FromDir:          fromDir,
				DBBackend:        dbBackend,
				DBDSN:            dsn,
				SkipVersionCheck: skipVerify,
			}, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&fromDir, "from-dir", "", "existing fleet config directory to recover from (required)")
	cmd.Flags().StringVar(&dbBackend, "db-backend", "", "check this database backend instead of the one in the config (sqlite, postgres, mysql, mariadb)")
	cmd.Flags().StringVar(&dbDSN, "db-dsn", "", "check this database DSN instead of the one in the config (for postgres/mysql/mariadb; on the command line other local users can see it, prefer --db-dsn-file)")
	cmd.Flags().StringVar(&dbDSNFile, "db-dsn-file", "", "read the DSN for --db-dsn from this file ('-' = standard input)")
	cmd.Flags().BoolVar(&skipVerify, "skip-version-check", false, "skip the version compatibility check (not recommended)")
	return cmd
}

func newAdjustInitCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:   "adjust-init",
		Short: "Apply pending config migrations after a fleet upgrade",
		Long: `When fleet adds or removes options from the init wizard, your existing
config may be missing new settings or still carry old ones that are no longer used.

adjust-init walks you through every pending change interactively:
  [✕] removed field  — shows what was removed and why; cleans up the config entry
  [+] added field    — prompts you to choose a value for the new option

Run this after upgrading fleet when ` + "`fleet errors`" + ` lists a pending config migration.

It also asks an existing install to re-select its controller key algorithm now
that a post-quantum one exists. Choosing it generates the new key and starts a
key rotation straight away (see 'fleet key migrate'); the current key and all
server records are kept, and the current key is retired from the servers
automatically once every server has the new one.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *configDir == "" {
				*configDir = core.DefaultConfigDir("")
			}
			if !core.IsInitialized(*configDir) {
				return fmt.Errorf("fleet is not initialized at %s — run 'fleet init' first", *configDir)
			}
			outcome, err := core.AdjustInitWithOutcome(*configDir, cmd.InOrStdin(), cmd.OutOrStdout())
			if err != nil {
				return err
			}
			if !outcome.StartKeyMigration {
				return nil
			}
			// The post-quantum key was chosen: it exists and the config points
			// at it. Roll it out now. A failure here loses nothing — the
			// previous key still works everywhere — and `fleet key migrate`
			// picks the rollout up again.
			fmt.Fprintln(cmd.OutOrStdout())
			app, err := openApp(*configDir)
			if err != nil {
				return fmt.Errorf("the new key is in place but the key rotation could not start (run 'fleet key migrate' to start it): %w", err)
			}
			defer app.Close()
			ctx, stop := keyMigrationContext(cmd)
			defer stop()
			if _, err := app.MigrateToPostQuantumKeyContext(ctx, cmd.OutOrStdout()); err != nil {
				return fmt.Errorf("the key rotation did not finish (run 'fleet key migrate' to continue it): %w", err)
			}
			return nil
		},
	}
}

// formatBytes formats a byte count as a human-readable string.
func formatBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// dsnPasswordParam matches a password given as a key=value pair, in a
// key/value DSN ("host=db password=s3cret") or a URL query ("?password=s3cret").
var dsnPasswordParam = regexp.MustCompile(`(?i)\b(password|passwd|pwd)(\s*=\s*)('(?:[^'\\]|\\.)*'|[^\s&;]*)`)

// dsnKeyValueStyle recognises a key/value DSN ("host=db user=app ...").
var dsnKeyValueStyle = regexp.MustCompile(`^\s*[A-Za-z_]+\s*=`)

// maskDSN hides the password in a database DSN or URL for display: the
// password in user:password@ (URL form, and the MySQL driver's
// user:password@tcp(host)/db form; the password may itself contain '@'), and
// any password= / passwd= / pwd= parameter.
func maskDSN(dsn string) string {
	if dsn == "" {
		return dsn
	}
	masked := dsn
	start := -1
	if i := strings.Index(masked, "://"); i >= 0 {
		start = i + 3
	} else if !dsnKeyValueStyle.MatchString(masked) {
		start = 0
	}
	if start >= 0 {
		rest := masked[start:]
		end := len(rest)
		if q := strings.IndexByte(rest, '?'); q >= 0 {
			end = q
		}
		if at := strings.LastIndex(rest[:end], "@"); at >= 0 {
			userinfo := rest[:at]
			if colon := strings.IndexByte(userinfo, ':'); colon >= 0 {
				masked = masked[:start] + userinfo[:colon+1] + "***" + rest[at:]
			}
		}
	}
	return dsnPasswordParam.ReplaceAllString(masked, "${1}${2}***")
}

// configForDisplay returns cfg with the passwords in its database DSNs and
// manifest URL masked, unless show is set.
func configForDisplay(cfg core.Config, show bool) core.Config {
	if show {
		return cfg
	}
	cfg.Database.Postgres.DSN = maskDSN(cfg.Database.Postgres.DSN)
	cfg.Database.MySQL.DSN = maskDSN(cfg.Database.MySQL.DSN)
	cfg.Database.MariaDB.DSN = maskDSN(cfg.Database.MariaDB.DSN)
	cfg.ManifestURL = maskDSN(cfg.ManifestURL)
	return cfg
}

// shownExport is `config export` output: the export, marked when its
// secrets were left out so `config import` can refuse it (core.ReadExport
// ignores the extra field).
type shownExport struct {
	core.ConfigExport
	SecretsMasked bool `json:"secrets_masked,omitempty"`
}

// exportForDisplay masks the database passwords (and manifest URL
// credentials) and drops pending enrollment secrets from a `config export`,
// unless show is set (--show-secrets).
func exportForDisplay(export core.ConfigExport, show bool) shownExport {
	if show {
		return shownExport{ConfigExport: export}
	}
	export.Config = configForDisplay(export.Config, false)
	export.Servers = withoutEnrollSecrets(export.Servers, false)
	return shownExport{ConfigExport: export, SecretsMasked: true}
}

// refuseMaskedExport refuses to import an export made without
// --show-secrets: importing it would clear every pending enrollment token,
// and a masked DSN or manifest URL would be saved with *** as the password.
func refuseMaskedExport(path string, export core.ConfigExport) error {
	if data, err := os.ReadFile(path); err == nil { // #nosec G304 -- the operator's own export file, already read by core.ReadExport
		var marker struct {
			SecretsMasked bool `json:"secrets_masked"`
		}
		if json.Unmarshal(data, &marker) == nil && marker.SecretsMasked {
			return errors.New("import refused: this export was made without --show-secrets (its passwords and enrollment secrets were left out); export again with `fleet config export --show-secrets`")
		}
	}
	for _, v := range []struct{ name, value string }{
		{"database.postgres.dsn", export.Config.Database.Postgres.DSN},
		{"database.mysql.dsn", export.Config.Database.MySQL.DSN},
		{"database.mariadb.dsn", export.Config.Database.MariaDB.DSN},
		{"manifest_url", export.Config.ManifestURL},
	} {
		if v.value != "" && strings.Contains(v.value, "***") && maskDSN(v.value) == v.value {
			return fmt.Errorf("import refused: %s in this export has its password masked (***); export again with `fleet config export --show-secrets`", v.name)
		}
	}
	return nil
}

// maxDSNFileBytes bounds a --db-dsn-file / --dsn-file.
const maxDSNFileBytes = 64 << 10

// dsnFromFlags returns the DSN given by a pair of flags: the value flag (on
// the command line, warned about when it carries a password) or the file flag
// (a path, or "-" for standard input; one trailing newline is removed).
func dsnFromFlags(cmd *cobra.Command, valueFlag, value, fileFlag, file string) (string, error) {
	if file == "" {
		if value != "" && maskDSN(value) != value {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: --%s puts the database password on the command line, where other local users and the shell history can see it; prefer --%s\n", valueFlag, fileFlag)
		}
		return value, nil
	}
	if value != "" {
		return "", fmt.Errorf("use --%s or --%s, not both", valueFlag, fileFlag)
	}
	var r io.Reader
	if file == "-" {
		r = cmd.InOrStdin()
	} else {
		f, err := os.Open(file) // #nosec G304 -- operator-selected DSN file is the flag's contract
		if err != nil {
			return "", fmt.Errorf("--%s: %w", fileFlag, err)
		}
		defer f.Close()
		r = f
	}
	data, err := io.ReadAll(io.LimitReader(r, maxDSNFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("--%s: %w", fileFlag, err)
	}
	if len(data) > maxDSNFileBytes {
		return "", fmt.Errorf("--%s: larger than %d bytes", fileFlag, maxDSNFileBytes)
	}
	dsn := strings.TrimSpace(string(data))
	if dsn == "" {
		return "", fmt.Errorf("--%s: no DSN in %s", fileFlag, file)
	}
	return dsn, nil
}

// adviseBackup says after a change of the controller key that the backups from
// before cannot sign in to the servers.
func adviseBackup(w io.Writer, configDir string) {
	if current, _ := core.BackupHasCurrentKey(configDir); !current {
		fmt.Fprintln(w, "Make a new backup now with 'fleet backup': one from before has the old key, which your servers no longer accept.")
	}
}
