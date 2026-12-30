// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/pkg/proto"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// remoteInputFlags are the options `exec` and `job run` share that say how a
// command runs on the server and what it is given.
type remoteInputFlags struct {
	shell  string
	login  bool
	script string
	env    []string
	stdin  bool // exec only
}

func (f *remoteInputFlags) register(cmd *cobra.Command, withStdin bool) {
	flags := cmd.Flags()
	flags.StringVar(&f.shell, "shell", "", "run the command with this shell on the server, e.g. bash (default /bin/sh)")
	flags.BoolVar(&f.login, "login", false, "run it in a login shell, so the user's profile is read (the user's own shell unless --shell names one)")
	flags.StringVar(&f.script, "script", "", "run this local script on the server instead of a command ('-' = standard input); its arguments follow the server")
	flags.StringArrayVar(&f.env, "env", nil, "set an environment variable for the command: NAME=VALUE (repeatable; for secrets use --secret)")
	names := []string{"shell", "login", "script", "env"}
	if withStdin {
		flags.BoolVar(&f.stdin, "stdin", false, "send this process's standard input to the command (read to its end first, 8 MiB at most)")
		names = append(names, "stdin")
	}
	for _, name := range names {
		flag := flags.Lookup(name)
		flag.Value = &leadingFlag{Value: flag.Value, name: name, flags: flags, strict: true}
	}
	// The older options may still follow a single word, as in
	// `fleet exec web-01 uptime --json`.
	flags.VisitAll(func(flag *pflag.Flag) {
		if _, done := flag.Value.(*leadingFlag); !done {
			flag.Value = &leadingFlag{Value: flag.Value, name: flag.Name, flags: flags}
		}
	})
}

// leadingFlag is a flag that must not follow an unquoted remote command.
// fleet reads its flags anywhere on the line, so
// `fleet exec web-01 docker ps --all` ran `docker ps` on every server, and
// `docker run --env A=1 app` lost its --env without a word.
type leadingFlag struct {
	pflag.Value
	name  string
	flags *pflag.FlagSet
	// strict also refuses the flag after a command of a single word.
	strict bool
}

func (f *leadingFlag) Set(value string) error {
	// The words of the command seen so far. A single one with spaces in it is
	// a quoted command, which is complete.
	words := f.flags.Args()
	allServers := f.name == "all" || f.name == "group" || f.flags.Changed("all") || f.flags.Changed("group")
	if !allServers && len(words) > 0 {
		words = words[1:] // the server
	}
	if len(words) > 1 || (f.strict && len(words) == 1 && !strings.ContainsAny(words[0], " \t\n")) {
		return fmt.Errorf("it stands inside the remote command. For fleet, put --%s before the server; for the command, quote the command or put '--' before it", f.name)
	}
	return f.Value.Set(value)
}

// IsBoolFlag lets pflag treat a wrapped boolean as one.
func (f *leadingFlag) IsBoolFlag() bool { return f.Type() == "bool" }

// remoteCommand is what is about to run on a server.
type remoteCommand struct {
	// display is what people see (dry runs, the audit log, approvals): the
	// command, with a note of everything else that decides what runs.
	display string
	// command is the command line; empty with a script.
	command string
	// checked holds every text the command policy and the guard look at: the
	// command, the script and the standard input, any of which can hold the
	// commands that really run.
	checked []string
	input   core.ExecInput
}

// alongside returns command run with the same shell and environment, but
// without the script or the input (for --on-fail).
func (c remoteCommand) alongside(command string) remoteCommand {
	input := core.ExecInput{Env: c.input.Env, Shell: c.input.Shell, Login: c.input.Login}
	return newRemoteCommand(command, input)
}

// stagedText is the command an approval records. The options, the script
// among them, are recorded beside it.
func (c remoteCommand) stagedText() string {
	if len(c.input.Script) > 0 {
		return shellJoin(append([]string{c.input.ScriptName}, c.input.ScriptArgs...))
	}
	return c.command
}

// identity tells two requests apart that would not do the same.
func (c remoteCommand) identity() string {
	if c.display == c.command && len(c.input.Env) == 0 {
		return c.command
	}
	in := c.input
	data, _ := json.Marshal([]any{c.command, in.Env, in.Shell, in.Login, in.Stdin, in.Script, in.ScriptName, in.ScriptArgs})
	return string(data)
}

func newRemoteCommand(command string, input core.ExecInput) remoteCommand {
	c := remoteCommand{command: command, input: input}
	var notes []string
	shown := command
	if len(input.Script) > 0 {
		c.command = ""
		words := append([]string{input.ScriptName}, input.ScriptArgs...)
		shown = shellJoin(words)
		notes = append(notes, "script "+contentNote(input.Script))
	}
	c.checked = append(c.checked, shown)
	if len(input.Script) > 0 {
		c.checked = append(c.checked, string(input.Script))
	}
	if input.Shell != "" {
		notes = append(notes, "shell "+input.Shell)
	}
	if input.Login {
		notes = append(notes, "login")
	}
	if len(input.Stdin) > 0 {
		notes = append(notes, "stdin "+contentNote(input.Stdin))
		c.checked = append(c.checked, string(input.Stdin))
	}
	c.display = shown
	if len(notes) > 0 {
		c.display += " (" + strings.Join(notes, ", ") + ")"
	}
	return c
}

// envDisplayPrefix shows the variables a command gets: `NAME=value ` for
// --env and the safe form (`VAR=@name `) for secrets, never their values.
func envDisplayPrefix(env map[string]string, secrets []resolvedSecret) string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(env)) {
		b.WriteString(name + "=" + shellJoin([]string{env[name]}) + " ")
	}
	for _, sec := range secrets {
		b.WriteString(sec.display + " ")
	}
	return b.String()
}

// contentNote names content by its size and the start of its SHA-256.
func contentNote(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%d bytes sha256 %s", len(data), hex.EncodeToString(sum[:8]))
}

// checkPolicy applies the command policy to everything that would run.
func (c remoteCommand) checkPolicy(configDir string, confirmed bool) error {
	for _, text := range c.checked {
		if err := enforceCmdPolicy(configDir, text, confirmed); err != nil {
			return err
		}
	}
	return nil
}

// resolve checks the options and reads the script and the input. command is
// the words after the server: the command, or the script's arguments.
func (f *remoteInputFlags) resolve(cmd *cobra.Command, configDir string, app *core.App, words []string, stdinTaken bool) (remoteCommand, error) {
	input := core.ExecInput{Shell: f.shell, Login: f.login}
	if cmd.Flags().Changed("shell") {
		if f.shell == "" || strings.ContainsAny(f.shell, " \t\n") || strings.HasPrefix(f.shell, "-") {
			return remoteCommand{}, fmt.Errorf("--shell takes one program, such as bash or /usr/bin/zsh, not %q", f.shell)
		}
	}
	for _, spec := range f.env {
		name, value, ok := strings.Cut(spec, "=")
		if !ok {
			return remoteCommand{}, fmt.Errorf("invalid --env %q: expected NAME=VALUE", spec)
		}
		if err := validateEnvVarName(name); err != nil {
			return remoteCommand{}, fmt.Errorf("--env: %w", err)
		}
		if input.Env == nil {
			input.Env = map[string]string{}
		}
		input.Env[name] = value
	}
	if f.stdin {
		if stdinTaken || f.script == "-" {
			return remoteCommand{}, errors.New("--stdin: standard input is already used by another option")
		}
		if cmd.InOrStdin() == os.Stdin && stdinIsTerminal() {
			return remoteCommand{}, errors.New("--stdin sends piped or redirected input, and there is none; for a session you can type in use `fleet ssh`")
		}
		data, err := readLimited(cmd.InOrStdin(), proto.MaxExecStdinBytes)
		if err != nil {
			return remoteCommand{}, fmt.Errorf("--stdin: %w; copy larger data with `fleet file upload`", err)
		}
		input.Stdin = data
	}
	if !cmd.Flags().Changed("script") {
		command := strings.Join(words, " ")
		if strings.TrimSpace(command) == "" {
			return remoteCommand{}, errors.New("no command given")
		}
		return newRemoteCommand(command, input), nil
	}
	if stdinTaken && f.script == "-" {
		return remoteCommand{}, errors.New("--script -: standard input is already used by another option")
	}
	script, err := readScript(cmd, configDir, app, f.script)
	if err != nil {
		return remoteCommand{}, fmt.Errorf("--script: %w", err)
	}
	input.Script, input.ScriptName, input.ScriptArgs = script, "script", words
	if f.script != "-" {
		input.ScriptName = proto.ScriptFileName(filepath.Base(f.script))
	}
	return newRemoteCommand("", input), nil
}

func readScript(cmd *cobra.Command, configDir string, app *core.App, path string) ([]byte, error) {
	reader, name := cmd.InOrStdin(), "standard input"
	if path != "-" {
		limits, err := limitsOf(cmd, configDir, app)
		if err != nil {
			return nil, err
		}
		if err := limits.checkPath(path, localUse{}); err != nil {
			return nil, err
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a file", path)
		}
		file, err := os.Open(path) // #nosec G304 -- the operator's own script is the flag's contract
		if err != nil {
			return nil, err
		}
		defer file.Close()
		if info, err = file.Stat(); err == nil {
			err = limits.CheckSource(path, info)
		}
		if err != nil {
			return nil, err
		}
		reader, name = file, path
	}
	script, err := readLimited(reader, proto.MaxExecScriptBytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	firstLine, _, _ := bytes.Cut(script, []byte("\n"))
	switch {
	case len(bytes.TrimSpace(script)) == 0:
		return nil, fmt.Errorf("%s is empty", name)
	case bytes.IndexByte(script, 0) >= 0:
		return nil, fmt.Errorf("%s is a program, not a script; copy it with `fleet file upload` and run it with `fleet exec`", name)
	case bytes.HasSuffix(firstLine, []byte("\r")):
		return nil, fmt.Errorf("%s has Windows line endings (CRLF), which shells do not understand; save it with Unix line endings (LF)", name)
	}
	return script, nil
}

// readLimited reads r to its end, or fails when there is more than limit.
func readLimited(r io.Reader, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("larger than %d MiB", limit>>20)
	}
	return data, nil
}

// remoteExitError describes a remote command that did not exit 0.
func remoteExitError(j execJSON) error {
	switch {
	case j.Signal != "":
		return fmt.Errorf("the remote command was killed by signal %d (%s)", j.ExitCode-128, j.Signal)
	case j.ExitCode == -1:
		return errors.New("the remote command was killed by a signal (exit status -1; its agent is too old to say which)")
	}
	return fmt.Errorf("exit status %d", j.ExitCode)
}
