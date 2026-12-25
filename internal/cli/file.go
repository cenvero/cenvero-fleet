// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/pkg/proto"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func newFileCommand(configDir *string) *cobra.Command {
	fileCmd := &cobra.Command{
		Use:   "file",
		Short: "Browse and transfer files to and from managed servers",
		Long: "Browse and transfer files over the same authenticated, host-key-pinned SSH\n" +
			"channel the controller already uses — no extra port or daemon. Transfers are\n" +
			"split into chunks sent over several concurrent channels, every chunk and the\n" +
			"whole file are SHA-256 verified, and an interrupted upload or download resumes\n" +
			"from where it stopped when you re-run it. Parallelism and chunk size come from\n" +
			"per-server then global defaults (see 'file defaults'). Related: 'fleet files'\n" +
			"(terminal UI), 'fleet file ui' (web UI), and 'fleet sync' (live directory sync).",
	}

	fileCmd.AddCommand(newFileListCommand(configDir))
	fileCmd.AddCommand(newFileStatCommand(configDir))
	fileCmd.AddCommand(newFileCatCommand(configDir))
	fileCmd.AddCommand(newFileTailCommand(configDir))
	fileCmd.AddCommand(newFileViewCommand(configDir))
	fileCmd.AddCommand(newFileEditCommand(configDir))
	fileCmd.AddCommand(newFileDiffCommand(configDir))
	fileCmd.AddCommand(newFileUploadCommand(configDir))
	fileCmd.AddCommand(newFileDownloadCommand(configDir))
	fileCmd.AddCommand(newFileCopyCommand(configDir))
	fileCmd.AddCommand(newFileServerMoveCommand(configDir))
	fileCmd.AddCommand(newFileCompressCommand(configDir))
	fileCmd.AddCommand(newFileExtractCommand(configDir))
	fileCmd.AddCommand(newFileMkdirCommand(configDir))
	fileCmd.AddCommand(newFileRemoveCommand(configDir))
	fileCmd.AddCommand(newFileMoveCommand(configDir))
	fileCmd.AddCommand(newUICommand(configDir))
	fileCmd.AddCommand(newFileDefaultsCommand(configDir))

	return fileCmd
}

func newFileListCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:               "list <server> [path]",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "List a directory on a managed server",
		Args:              cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			path := ""
			if len(args) == 2 {
				if path, err = remotePathArg(app, args[0], args[1]); err != nil {
					return err
				}
			}
			result, err := app.ListRemoteDir(args[0], path)
			if err != nil {
				return err
			}
			return writeJSON(cmd, result)
		},
	}
}

func newFileUploadCommand(configDir *string) *cobra.Command {
	var parallel int
	var chunkSize string
	var recursive bool
	cmd := &cobra.Command{
		Use:               "upload <server> <local> [remote]",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Upload a local file (or directory with -r) to a server (chunked, parallel, resumable)",
		Long: "Upload <local> to <remote> on <server>. If <remote> is omitted (or ends in '/')\n" +
			"the file lands in the server's default remote directory under its base name.\n" +
			"The transfer is chunked, run over --parallel concurrent channels, SHA-256\n" +
			"verified, and resumable: re-running the same command after an interruption\n" +
			"skips the chunks already on the server. Progress goes to stderr: a live bar on\n" +
			"a terminal, otherwise one JSON object per line about once a second.\n\n" +
			"<remote> may name the server again, as in `file download` and `cp`. It has to be\n" +
			"the same server. In Git Bash on Windows this keeps the remote path as typed\n" +
			"while the local one is still converted:\n" +
			"  fleet file upload web-01 /tmp/app.conf web-01:/etc/app/app.conf\n\n" +
			"With -r/--recursive, <local> is a directory and <remote> (required) is the\n" +
			"destination directory; the whole tree is uploaded, preserving structure.",
		Args: cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			opts, err := transferOptsFromFlags(parallel, chunkSize)
			if err != nil {
				return err
			}
			remote := ""
			if len(args) == 3 {
				if remote, err = uploadDestination(args[0], args[2]); err != nil {
					return err
				}
				if remote, err = remotePathArg(app, args[0], remote); err != nil {
					return err
				}
			}
			if err := refuseScopedProtectedPath(cmd, *configDir, app, args[1], recursive); err != nil {
				return err
			}
			if recursive {
				if remote == "" {
					return fmt.Errorf("recursive upload requires a <remote> directory")
				}
				n, err := app.UploadDir(args[0], args[1], remote, opts, nil)
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "uploaded %d files to %s\n", n, remote)
				return nil
			}
			progress, finish := newProgressReporter(cmd, "upload")
			result, err := app.UploadFile(args[0], args[1], remote, opts, progress)
			finish()
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "uploaded %s (%s, sha256=%s)\n", result.Path, humanizeBytes(result.Size), shortHash(result.SHA256))
			return nil
		},
	}
	cmd.Flags().IntVar(&parallel, "parallel", 0, "number of parallel streams (0 = use server/global default)")
	cmd.Flags().StringVar(&chunkSize, "chunk-size", "", "chunk size, e.g. 4M, 8M (0 = use default)")
	cmd.Flags().BoolVarP(&recursive, "recursive", "r", false, "upload a directory tree")
	return cmd
}

func newFileDownloadCommand(configDir *string) *cobra.Command {
	var parallel int
	var chunkSize string
	var recursive bool
	cmd := &cobra.Command{
		Use:               "download <server> <remote> [local] | <server:remote> [local]",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Download a file (or directory with -r) from a server (chunked, parallel, resumable)",
		Long: "Download <remote> from <server> into <local> (defaults to the remote base name\n" +
			"in the current directory; a local directory is allowed and the base name is\n" +
			"appended). Same engine as upload: chunked, parallel, SHA-256 verified, and\n" +
			"resumable from a partial local file. Progress goes to stderr: a live bar on a\n" +
			"terminal, otherwise one JSON object per line about once a second.\n\n" +
			"The source may be given as two arguments (<server> <remote>) or combined as\n" +
			"<server:remote>, so both of these are equivalent:\n" +
			"  fleet file download web-01 /root/x.log ./\n" +
			"  fleet file download web-01:/root/x.log ./\n\n" +
			"With -r/--recursive, <remote> is a directory and the whole tree is downloaded\n" +
			"into <local> (default: current directory). Remote names are vetted so a\n" +
			"compromised server cannot write outside <local>.",
		Args: cobra.RangeArgs(1, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			opts, err := transferOptsFromFlags(parallel, chunkSize)
			if err != nil {
				return err
			}
			server, remote, local, err := parseDownloadArgs(args)
			if err != nil {
				return err
			}
			if remote, err = remotePathArg(app, server, remote); err != nil {
				return err
			}
			if recursive {
				dest := local
				if dest == "" {
					dest = "."
				}
				if err := refuseScopedProtectedPath(cmd, *configDir, app, dest, true); err != nil {
					return err
				}
				n, err := app.DownloadDir(server, remote, dest, opts, nil)
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "downloaded %d files into %s\n", n, dest)
				return nil
			}
			for _, target := range downloadLocalTargets(remote, local) {
				if err := refuseScopedProtectedPath(cmd, *configDir, app, target, false); err != nil {
					return err
				}
			}
			progress, finish := newProgressReporter(cmd, "download")
			result, err := app.DownloadFile(server, remote, local, opts, progress)
			finish()
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "downloaded %s (%s)\n", remote, humanizeBytes(result.Entry.Size))
			return nil
		},
	}
	cmd.Flags().IntVar(&parallel, "parallel", 0, "number of parallel streams (0 = use server/global default)")
	cmd.Flags().StringVar(&chunkSize, "chunk-size", "", "chunk size, e.g. 4M, 8M (0 = use default)")
	cmd.Flags().BoolVarP(&recursive, "recursive", "r", false, "download a directory tree")
	return cmd
}

func newFileStatCommand(configDir *string) *cobra.Command {
	var withHash bool
	cmd := &cobra.Command{
		Use:               "stat <server> <path>",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Show metadata (size, mode, mtime, type) for a remote path",
		Long: "Print the size, mode, modification time and type of a remote path as JSON.\n\n" +
			"With --sha256 the output also has the file's sha256, the hash that\n" +
			"`fleet file edit --expect-sha256` takes. The file is read from the server to\n" +
			"hash it (each chunk checksum-verified), so a big file takes as long as a\n" +
			"download, and it works with every agent version. Only a regular file has a\n" +
			"hash: --sha256 on a directory is an error.\n\n" +
			"  fleet file stat web-01 /etc/nginx/nginx.conf --sha256",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			path, err := remotePathArg(app, args[0], args[1])
			if err != nil {
				return err
			}
			res, err := app.StatRemoteFile(args[0], path)
			if err != nil {
				return err
			}
			if !withHash {
				return writeJSON(cmd, res.Entry)
			}
			sum, err := remoteFileHash(app, args[0], path)
			if err != nil {
				return err
			}
			return writeJSON(cmd, fileStatWithHash{Entry: res.Entry, SHA256: sum})
		},
	}
	cmd.Flags().BoolVar(&withHash, "sha256", false, "also print the file's sha256 (reads the whole file)")
	return cmd
}

// remoteFileHash is the sha256 of a remote file, computed from its bytes, with
// an error that says what was asked for when the path has none (a directory).
func remoteFileHash(app *core.App, server, path string) (string, error) {
	sum, err := app.ChecksumPath(server, path)
	if err != nil {
		return "", fmt.Errorf("no sha256 of %s: %w", path, err)
	}
	return sum, nil
}

// fileStatWithHash is `file stat --sha256`: the entry's own JSON object with
// the hash added to it. FileEntry writes itself (it clamps odd times), so
// embedding it here would lose the hash.
type fileStatWithHash struct {
	Entry  proto.FileEntry
	SHA256 string
}

func (s fileStatWithHash) MarshalJSON() ([]byte, error) {
	entry, err := json.Marshal(s.Entry)
	if err != nil {
		return nil, err
	}
	sum, err := json.Marshal(s.SHA256)
	if err != nil {
		return nil, err
	}
	out := append(entry[:len(entry)-1], `,"sha256":`...)
	return append(append(out, sum...), '}'), nil
}

func newFileCatCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:               "cat <server> <path>",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Stream a remote file to stdout (each chunk checksum-verified)",
		Args:              cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			path, err := remotePathArg(app, args[0], args[1])
			if err != nil {
				return err
			}
			_, err = app.CatRemoteFile(args[0], path, cmd.OutOrStdout())
			return err
		},
	}
}

func newFileTailCommand(configDir *string) *cobra.Command {
	var lines int
	var search string
	cmd := &cobra.Command{
		Use:               "tail <server> <path>",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Show the last lines of a remote text file",
		Args:              cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			path, err := remotePathArg(app, args[0], args[1])
			if err != nil {
				return err
			}
			res, err := app.TailRemoteFile(args[0], path, lines, search)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			for _, line := range res.Lines {
				if _, err := fmt.Fprintln(out, safetext.Terminal(line.Text, false)); err != nil {
					return err
				}
			}
			return nil
		},
	}
	cmd.Flags().IntVarP(&lines, "lines", "n", 200, "number of trailing lines to show")
	cmd.Flags().StringVar(&search, "search", "", "only show lines containing this substring")
	return cmd
}

// editorShellMetachars are the characters a shell would act on. The editor is
// started directly, without a shell, so $EDITOR written as a shell snippet
// would not do what it says; it is refused instead.
const editorShellMetachars = "|&;<>()$`*?[]{}~!#"

// editorShells are programs that would run the opened file as a script, or a
// command line of their own, instead of editing it.
var editorShells = map[string]bool{
	"sh": true, "ash": true, "bash": true, "dash": true, "zsh": true, "ksh": true, "mksh": true, "fish": true,
	"csh": true, "tcsh": true, "cmd": true, "powershell": true, "pwsh": true,
}

// editorWrappers are programs whose first operand is the program that runs.
var editorWrappers = map[string]bool{
	"env": true, "busybox": true, "sudo": true, "doas": true, "nohup": true, "nice": true, "exec": true, "command": true,
}

// parseEditorCommand splits $EDITOR into a program and its arguments the way a
// shell would: spaces separate words, and quotes (and, except on Windows,
// a backslash) keep them together. On Windows a backslash is a path separator
// and is taken as written. A value that is the path of an existing file is
// one word, so C:\Program Files\... works without quotes.
//
// It refuses shell syntax and an editor that is itself a shell (EDITOR=sh
// would run the fetched file). This catches mistakes and the simplest misuse;
// it is no security boundary: whoever sets $EDITOR chooses a program to run
// as the controller's user, and many editors can run commands themselves.
func parseEditorCommand(editor, goos string) ([]string, error) {
	windows := goos == "windows"
	if strings.ContainsAny(editor, "\n\r\x00") {
		return nil, fmt.Errorf("refusing to run $EDITOR %q: it contains a line break", editor)
	}
	meta := editorShellMetachars
	if windows {
		meta = strings.ReplaceAll(meta, "~", "") // short names such as C:\PROGRA~1
	}
	refuse := func() ([]string, error) {
		return nil, fmt.Errorf("refusing to run $EDITOR %q: it contains shell metacharacters (set $EDITOR to a plain `program [args]` invocation)", editor)
	}
	var parts []string
	if info, err := os.Stat(strings.TrimSpace(editor)); err == nil && info.Mode().IsRegular() { // #nosec G703 -- the operator's own $EDITOR; only looked at, to tell a path with spaces from a command line
		parts = []string{strings.TrimSpace(editor)}
	} else {
		var word strings.Builder
		inWord, escaped := false, false
		quote := rune(0)
		for _, r := range editor {
			switch {
			case escaped:
				word.WriteRune(r)
				escaped = false
			case r == '\\' && !windows && quote != '\'':
				inWord, escaped = true, true
			case quote != 0 && r == quote:
				quote = 0
			case quote == '"' && (r == '$' || r == '`'):
				return refuse() // a shell expands these inside double quotes
			case quote != 0:
				word.WriteRune(r)
			case r == '"' || r == '\'':
				inWord, quote = true, r
			case r == ' ' || r == '\t':
				if inWord {
					parts = append(parts, word.String())
					word.Reset()
					inWord = false
				}
			case strings.ContainsRune(meta, r):
				return refuse()
			default:
				inWord = true
				word.WriteRune(r)
			}
		}
		if quote != 0 || escaped {
			return nil, fmt.Errorf("refusing to run $EDITOR %q: it has an unfinished quote", editor)
		}
		if inWord {
			parts = append(parts, word.String())
		}
	}
	if len(parts) == 0 || parts[0] == "" {
		return nil, fmt.Errorf("$EDITOR %q names no program", editor)
	}
	for i, word := range parts {
		if i > 0 && (strings.HasPrefix(word, "-") || strings.Contains(word, "=")) {
			continue // an option or VAR=value of a wrapper
		}
		name := editorProgramName(word)
		if editorShells[name] {
			return nil, fmt.Errorf("refusing to run $EDITOR %q: %s is a shell, not an editor (it would run the file)", editor, name)
		}
		if !editorWrappers[name] {
			break
		}
	}
	return parts, nil
}

// editorProgramName is a program's name without its folder and .exe.
func editorProgramName(word string) string {
	name := strings.ToLower(word)
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	return strings.TrimSuffix(name, ".exe")
}

// openInEditor opens path in the operator's editor: $EDITOR (then $VISUAL),
// falling back to vi, nano, then (Windows) notepad. A variable that is empty or
// blank counts as not set. stdin/stdout/stderr are wired to the terminal so
// full-screen editors work.
//
// $EDITOR runs locally on the controller, so it goes through the same
// cmd-policy deny/confirm gate as exec, guard and cron: both as written and
// as it will run, since quoting could otherwise hide a denied word. A
// built-in fallback is trusted and not re-gated.
func openInEditor(cmd *cobra.Command, configDir, path string) error {
	var parts []string
	for _, editor := range []string{os.Getenv("EDITOR"), os.Getenv("VISUAL")} {
		if strings.TrimSpace(editor) == "" {
			continue
		}
		var err error
		if parts, err = parseEditorCommand(editor, runtime.GOOS); err != nil {
			return err
		}
		// `file edit` has no --confirm flag, so a confirm-required pattern
		// blocks it (fail-safe).
		for _, form := range []string{editor, strings.Join(parts, " ")} {
			if err := enforceCmdPolicy(configDir, form, false); err != nil {
				return err
			}
		}
		break
	}
	if parts == nil {
		candidates := []string{"vi", "nano"}
		if runtime.GOOS == "windows" {
			candidates = append(candidates, "notepad")
		}
		for _, candidate := range candidates {
			if _, err := exec.LookPath(candidate); err == nil {
				parts = []string{candidate}
				break
			}
		}
	}
	if parts == nil {
		return fmt.Errorf("no editor found: set $EDITOR (or install vi/nano)")
	}
	c := exec.Command(parts[0], append(parts[1:], path)...) // #nosec G204,G702 -- plain argv; no shell; cmd-policy-gated
	c.Stdin = os.Stdin
	c.Stdout = cmd.OutOrStdout()
	c.Stderr = cmd.ErrOrStderr()
	if err := c.Run(); err != nil {
		return fmt.Errorf("editor exited with error: %w", err)
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func newFileDiffCommand(configDir *string) *cobra.Command {
	var group string
	cmd := &cobra.Command{
		Use:   "diff <serverA:path> <serverB:path> | --group EXPR <path>",
		Short: "Show a unified line diff of a file across two (or a group of) servers",
		Long: "Fetch a file from each side (each chunk checksum-verified) and print a unified\n" +
			"line diff (the format `patch` understands). Useful for spotting config drift\n" +
			"across the fleet.\n\n" +
			"Two-server form (compare one file on each of two servers):\n\n" +
			"  fleet file diff web-01:/etc/nginx/nginx.conf web-02:/etc/nginx/nginx.conf\n\n" +
			"Group form (compare the SAME path across every server matching a tag\n" +
			"expression, each diffed against the first server):\n\n" +
			"  fleet file diff --group role=web /etc/nginx/nginx.conf\n\n" +
			"On a terminal, control characters in the files are shown as escapes; piped output\n" +
			"is byte-exact.\n\n" +
			"Exit status, as for diff(1): 0 when the files are identical, 1 when they differ,\n" +
			"2 when they could not be compared (a server or file could not be read, or the\n" +
			"arguments are wrong). In the group form 2 wins: some servers may differ as well.",
		// With --group exactly one <path> arg; otherwise the two-server form.
		Args: func(cmd *cobra.Command, args []string) error {
			err := cobra.ExactArgs(2)(cmd, args)
			if strings.TrimSpace(group) != "" {
				err = nil
				if len(args) != 1 {
					err = fmt.Errorf("--group takes a single <path> argument, got %d", len(args))
				}
			}
			if err != nil {
				return exitDiffTrouble(cmd, err)
			}
			return nil
		},
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			// "Files differ" must not print an "Error: files differ" line: the
			// diff itself is the output. Other errors are printed below.
			cmd.SilenceErrors = true
			var err error
			if strings.TrimSpace(group) != "" {
				err = runFileDiffGroup(cmd, *configDir, group, args[0])
			} else {
				err = runFileDiff(cmd, *configDir, args[0], args[1])
			}
			if err != nil && !errors.Is(err, errFilesDiffer) {
				return exitDiffTrouble(cmd, err)
			}
			return err
		},
	}
	cmd.SetFlagErrorFunc(exitDiffTrouble)
	cmd.Flags().StringVar(&group, "group", "", "diff <path> across every server whose tags match EXPR (e.g. role=web,env=prod)")
	return cmd
}

// exitDiffTrouble ends `fleet file diff` with diff(1)'s status 2: the files
// could not be compared, as opposed to 1, they differ. The error is still
// returned, for a test that replaced exitProcess.
func exitDiffTrouble(cmd *cobra.Command, err error) error {
	cmd.SilenceErrors = true
	fmt.Fprintf(cmd.ErrOrStderr(), "Error: %s\n", safetext.Terminal(err.Error(), true))
	exitProcess(2)
	return err
}

// printDiff writes a diff of file content from servers: with control
// characters neutralised on a terminal, byte-exact otherwise.
func printDiff(out io.Writer, diff string) {
	if writerIsTerminal(out) {
		diff = terminalSafeLines(diff)
	}
	fmt.Fprint(out, diff)
}

// runFileDiffGroup fetches the same path from every server matching the tag
// expression and diffs each server against the first (reference). It prints one
// labelled section per server and returns errFilesDiffer if any server's content
// differs from the reference, mirroring the two-server form's exit semantics. A
// server that could not be read is not a difference: it is another error.
func runFileDiffGroup(cmd *cobra.Command, configDir, group, remotePath string) error {
	app, err := openApp(configDir)
	if err != nil {
		return err
	}
	defer app.Close()

	records, err := app.ListServers()
	if err != nil {
		return err
	}
	allServerNames := make([]string, 0, len(records))
	for _, r := range records {
		allServerNames = append(allServerNames, r.Name)
	}
	servers, err := core.NewTagStore(configDir).ServersMatching(group, allServerNames)
	if err != nil {
		return err
	}
	if len(servers) == 0 {
		return fmt.Errorf("no servers match %q", group)
	}
	if len(servers) == 1 {
		return fmt.Errorf("only one server (%s) matches %q — need at least two to diff", servers[0], group)
	}

	// Fetch the path from every matching server, in resolved (sorted) order.
	type fetched struct {
		server  string
		content string
		err     error
	}
	results := make([]fetched, len(servers))
	for i, name := range servers {
		content, ferr := readRemoteForDiff(app, name, remotePath)
		if ferr != nil {
			results[i] = fetched{server: name, err: ferr}
			continue
		}
		results[i] = fetched{server: name, content: content}
	}

	out := cmd.OutOrStdout()
	reference := results[0]
	if reference.err != nil {
		return fmt.Errorf("read %s:%s (reference): %w", reference.server, remotePath, reference.err)
	}
	refLabel := reference.server + ":" + remotePath
	fmt.Fprintf(out, "reference: %s\n\n", refLabel)

	differ, unread := false, 0
	for _, r := range results[1:] {
		label := r.server + ":" + remotePath
		if r.err != nil {
			unread++
			fmt.Fprintf(out, "ERROR    %s (%s)\n\n", label, safetext.Terminal(r.err.Error(), false))
			continue
		}
		d := unifiedDiff(refLabel, label, reference.content, r.content)
		if d == "" {
			fmt.Fprintf(out, "same     %s\n", label)
			continue
		}
		differ = true
		fmt.Fprintf(out, "DIFFERS  %s\n", label)
		printDiff(out, d)
		fmt.Fprintln(out)
	}
	if unread > 0 {
		return fmt.Errorf("%s from %d of %d servers could not be compared", remotePath, unread, len(servers))
	}
	if differ {
		// Mirror diff(1) / the two-server form: non-zero exit when anything differs.
		return errFilesDiffer
	}
	fmt.Fprintf(out, "\nall %d server(s) agree on %s\n", len(servers), remotePath)
	return nil
}

func runFileDiff(cmd *cobra.Command, configDir, srcA, srcB string) error {
	serverA, pathA, err := parseServerPath(srcA)
	if err != nil {
		return err
	}
	serverB, pathB, err := parseServerPath(srcB)
	if err != nil {
		return err
	}
	app, err := openApp(configDir)
	if err != nil {
		return err
	}
	defer app.Close()

	contentA, err := readRemoteForDiff(app, serverA, pathA)
	if err != nil {
		return fmt.Errorf("read %s: %w", srcA, err)
	}
	contentB, err := readRemoteForDiff(app, serverB, pathB)
	if err != nil {
		return fmt.Errorf("read %s: %w", srcB, err)
	}

	out := unifiedDiff(srcA, srcB, contentA, contentB)
	if out == "" {
		fmt.Fprintf(cmd.OutOrStdout(), "files are identical\n")
		return nil
	}
	printDiff(cmd.OutOrStdout(), out)
	// Mirror diff(1): exit non-zero when the files differ.
	return errFilesDiffer
}

// errFilesDiffer signals that `fleet file diff` found differences. main.go
// exits 1 for any returned error.
var errFilesDiffer = errors.New("files differ")

// readRemoteForDiff reads a remote file for diffing, bounded to maxDiffFileBytes
// so a hostile/huge file can't exhaust controller memory (diff buffers both
// operands whole before comparing).
func readRemoteForDiff(app *core.App, server, remotePath string) (string, error) {
	remotePath, err := remotePathArg(app, server, remotePath)
	if err != nil {
		return "", err
	}
	cw := &cappedWriter{limit: maxDiffFileBytes}
	if _, err := app.CatRemoteFile(server, remotePath, cw); err != nil {
		if errors.Is(err, errDiffFileTooLarge) {
			return "", fmt.Errorf("%s exceeds the %d-byte diff size limit", remotePath, maxDiffFileBytes)
		}
		return "", err
	}
	return cw.buf.String(), nil
}

// parseServerPath splits a "<server>:<path>" argument.
func parseServerPath(arg string) (server, remotePath string, err error) {
	i := strings.IndexByte(arg, ':')
	if i <= 0 || i == len(arg)-1 {
		return "", "", fmt.Errorf("expected <server>:<path>, got %q", arg)
	}
	return arg[:i], arg[i+1:], nil
}

// parseDownloadArgs accepts the download source either as two positional
// arguments (<server> <remote> [local]) or a combined <server:remote> [local],
// returning the server, remote path, and optional local destination ("" if
// none). It lets the same command serve both ergonomic forms.
func parseDownloadArgs(args []string) (server, remote, local string, err error) {
	if len(args) >= 1 && strings.ContainsRune(args[0], ':') {
		// Combined <server:remote> form; at most one extra arg (the local dest).
		if len(args) > 2 {
			return "", "", "", fmt.Errorf("with <server:remote>, pass at most one [local] argument")
		}
		server, remote, err = parseServerPath(args[0])
		if err != nil {
			return "", "", "", err
		}
		if len(args) == 2 {
			local = args[1]
		}
		return server, remote, local, nil
	}
	// Split <server> <remote> [local] form.
	if len(args) < 2 {
		return "", "", "", fmt.Errorf("expected <server> <remote> [local] or <server:remote> [local]")
	}
	server, remote = args[0], args[1]
	if len(args) == 3 {
		local = args[2]
	}
	return server, remote, local, nil
}

func newFileCopyCommand(configDir *string) *cobra.Command {
	var recursive bool
	var parallel int
	var chunkSize string
	cmd := &cobra.Command{
		Use:   "copy <srcServer:path> <dstServer:path>",
		Short: "Copy a file (or directory with -r) directly between two servers",
		Long: "Copy a file or, with -r, a whole directory tree from one managed server to\n" +
			"another. Within one server the agent copies the file itself; across servers the\n" +
			"bytes stream through the controller chunk by chunk (no temp copy), so it works\n" +
			"for every server mode and reuses the resumable, checksummed engine. Progress\n" +
			"for a single file goes to stderr (a live bar on a terminal, JSON lines otherwise).\n\n" +
			"Examples:\n" +
			"  fleet file copy web-01:/etc/hosts db-01:/tmp/hosts\n" +
			"  fleet file copy web-01:/srv/app db-01:/srv/app -r",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			srcServer, srcPath, err := parseServerPath(args[0])
			if err != nil {
				return err
			}
			dstServer, dstPath, err := parseServerPath(args[1])
			if err != nil {
				return err
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			opts, err := transferOptsFromFlags(parallel, chunkSize)
			if err != nil {
				return err
			}
			if srcPath, err = remotePathArg(app, srcServer, srcPath); err != nil {
				return err
			}
			if dstPath, err = remotePathArg(app, dstServer, dstPath); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if recursive {
				n, err := app.CopyDir(srcServer, srcPath, dstServer, dstPath, opts, nil)
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "copied %d files %s -> %s\n", n, args[0], args[1])
				return nil
			}
			progress, finish := newProgressReporter(cmd, "copy")
			res, err := app.CopyFile(srcServer, srcPath, dstServer, dstPath, opts, progress)
			finish()
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "copied %s -> %s:%s (%s)\n", args[0], dstServer, res.Path, humanizeBytes(res.Size))
			return nil
		},
	}
	cmd.Flags().BoolVarP(&recursive, "recursive", "r", false, "copy a directory tree")
	cmd.Flags().IntVar(&parallel, "parallel", 0, "parallel streams per file (0 = server/global default)")
	cmd.Flags().StringVar(&chunkSize, "chunk-size", "", "chunk size, e.g. 4M, 8M (0 = use default)")
	return cmd
}

func newFileServerMoveCommand(configDir *string) *cobra.Command {
	var recursive bool
	var parallel int
	var chunkSize string
	cmd := &cobra.Command{
		Use:   "move <srcServer:path> <dstServer:path>",
		Short: "Move a file (or directory with -r) between two servers",
		Long: "Move a file or, with -r, a whole directory tree between managed servers.\n" +
			"Within one server it's an efficient rename; across servers it copies (streamed\n" +
			"through the controller) then deletes the source. ('fleet file mv' renames within\n" +
			"a single server.) A folder moved onto an existing folder is merged into it: files\n" +
			"of the same name are replaced, everything else there stays. Progress for a single file goes to stderr (a live bar on a\n" +
			"terminal, JSON lines otherwise).\n\n" +
			"Examples:\n" +
			"  fleet file move web-01:/tmp/a db-01:/tmp/a\n" +
			"  fleet file move web-01:/srv/app db-01:/srv/app -r",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			srcServer, srcPath, err := parseServerPath(args[0])
			if err != nil {
				return err
			}
			dstServer, dstPath, err := parseServerPath(args[1])
			if err != nil {
				return err
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			opts, err := transferOptsFromFlags(parallel, chunkSize)
			if err != nil {
				return err
			}
			if srcPath, err = remotePathArg(app, srcServer, srcPath); err != nil {
				return err
			}
			if dstPath, err = remotePathArg(app, dstServer, dstPath); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if recursive {
				n, err := app.MoveDir(srcServer, srcPath, dstServer, dstPath, opts, nil)
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "moved %d files %s -> %s\n", n, args[0], args[1])
				return nil
			}
			progress, finish := newProgressReporter(cmd, "move")
			err = app.MoveFile(srcServer, srcPath, dstServer, dstPath, opts, progress)
			finish()
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "moved %s -> %s\n", args[0], args[1])
			return nil
		},
	}
	cmd.Flags().BoolVarP(&recursive, "recursive", "r", false, "move a directory tree")
	cmd.Flags().IntVar(&parallel, "parallel", 0, "parallel streams per file (0 = server/global default)")
	cmd.Flags().StringVar(&chunkSize, "chunk-size", "", "chunk size, e.g. 4M, 8M (0 = use default)")
	return cmd
}

func splitRemoteCompressPaths(style core.TargetPathStyle, archive string, items []string) (dir, archiveBase string, names []string, err error) {
	dir = style.Dir(archive)
	archiveBase = style.Base(archive)
	if archiveBase == "." || archiveBase == style.Separator() || strings.ContainsAny(archiveBase, `/\`) {
		return "", "", nil, fmt.Errorf("invalid archive path %q", archive)
	}
	names = make([]string, len(items))
	for i, item := range items {
		base := style.Base(item)
		// An item is a plain name in the archive's directory, or that same
		// entry written as a full path (/srv/public next to /srv/site.tar.gz).
		// Join cleans, so a path with "." or ".." components never matches.
		inDir := item == base || item == style.Join(dir, base)
		if !inDir || base == ".." || base == "." || strings.ContainsAny(base, `/\`) {
			return "", "", nil, fmt.Errorf("invalid item %q: items must be names (or full paths) of entries in the archive's directory %s", item, dir)
		}
		names[i] = base
	}
	return dir, archiveBase, names, nil
}

// maxCompressItems caps the number of items a single `file compress` may include.
// Each item is interpolated as an argument into the remote archive command, so an
// unbounded list is a remote argv/DoS amplifier; the cap is generous for real use.
const maxCompressItems = 1024

func newFileCompressCommand(configDir *string) *cobra.Command {
	var format string
	cmd := &cobra.Command{
		Use:   "compress <server> <archive> <item>...",
		Short: "Compress files/folders into an archive on a server (zip, tar.gz, ...)",
		Long: "Create <archive> on <server> containing the given items, which must live in the\n" +
			"same directory as <archive>: give their names, or their full paths in that directory.\n" +
			"Format is taken from the archive extension, or --format.\n\n" +
			"  fleet file compress web-01 /srv/site.tar.gz public index.html\n" +
			"  fleet file compress web-01 /srv/site.tar.gz /srv/public /srv/index.html   # same\n" +
			"  fleet file compress web-01 /var/log/app-logs.zip app.log app.log.1 --format zip",
		Args: cobra.MinimumNArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			server, archive, items := args[0], args[1], args[2:]
			// Bound the item count: every item becomes an archive operand, so an
			// unbounded list is a transfer and argv/DoS amplifier.
			if len(items) > maxCompressItems {
				return fmt.Errorf("too many items (%d): compress accepts at most %d in one call", len(items), maxCompressItems)
			}
			record, err := app.GetServer(server)
			if err != nil {
				return err
			}
			if archive, err = remotePathArg(app, server, archive); err != nil {
				return err
			}
			for i := range items {
				if items[i], err = remotePathArg(app, server, items[i]); err != nil {
					return err
				}
			}
			style := core.TargetPathStyleForServer(record)
			dir, archiveBase, names, err := splitRemoteCompressPaths(style, archive, items)
			if err != nil {
				return err
			}
			f := format
			if f == "" {
				f = core.FormatFromName(archiveBase)
			}
			if err := app.CompressPaths(server, dir, names, archiveBase, f); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "created %s\n", archive)
			return nil
		},
	}
	cmd.Flags().StringVar(&format, "format", "", "zip | tar.gz | tar.bz2 | tar.xz | tar (default: from extension)")
	return cmd
}

func newFileExtractCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:   "extract <server> <archivePath>",
		Short: "Extract an archive into its directory on a server",
		Long: "Extract <archivePath> (zip, tar, tar.gz/tgz, tar.bz2 or tar.xz) into the directory that\n" +
			"contains it. Files already there with the same names are overwritten. Archives with\n" +
			"absolute or \"..\" member paths, links or special files are refused.\n\n" +
			"  fleet file extract web-01 /srv/releases/site.tar.gz",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			path, err := remotePathArg(app, args[0], args[1])
			if err != nil {
				return err
			}
			if err := app.ExtractArchive(args[0], path); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "extracted %s\n", path)
			return nil
		},
	}
}

func newFileMkdirCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:               "mkdir <server> <path>",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Create a directory on a managed server",
		Args:              cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			path, err := remotePathArg(app, args[0], args[1])
			if err != nil {
				return err
			}
			if err := app.RemoteMkdir(args[0], path); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "created %s\n", path)
			return nil
		},
	}
}

func newFileRemoveCommand(configDir *string) *cobra.Command {
	var recursive bool
	cmd := &cobra.Command{
		Use:               "rm <server> <path>",
		ValidArgsFunction: serverNameComp(configDir),
		Short:             "Remove a file or directory on a managed server",
		Args:              cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			path, err := remotePathArg(app, args[0], args[1])
			if err != nil {
				return err
			}
			if err := app.RemoteDelete(args[0], path, recursive); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "removed %s\n", path)
			return nil
		},
	}
	cmd.Flags().BoolVar(&recursive, "recursive", false, "remove directories and their contents recursively")
	return cmd
}

func newFileMoveCommand(configDir *string) *cobra.Command {
	return &cobra.Command{
		Use:   "mv <server> <from> <to>",
		Short: "Rename or move a path on a managed server",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			from, err := remotePathArg(app, args[0], args[1])
			if err != nil {
				return err
			}
			to, err := remotePathArg(app, args[0], args[2])
			if err != nil {
				return err
			}
			if err := app.RemoteRename(args[0], from, to); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "moved %s -> %s\n", from, to)
			return nil
		},
	}
}

func newFileDefaultsCommand(configDir *string) *cobra.Command {
	defaultsCmd := &cobra.Command{
		Use:   "defaults",
		Short: "Show or set file-transfer defaults (global or per-server)",
	}

	defaultsCmd.AddCommand(&cobra.Command{
		Use:   "show [server]",
		Short: "Show global defaults, or the effective defaults for a server",
		Args:  cobra.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			if len(args) == 1 {
				effective, err := app.FileTransferDefaultsFor(args[0])
				if err != nil {
					return err
				}
				return writeJSON(cmd, effective)
			}
			return writeJSON(cmd, app.Config.Runtime.FileTransfer)
		},
	})

	var parallel int
	var chunkSize string
	var remoteDir string
	setCmd := &cobra.Command{
		Use:   "set [server]",
		Short: "Set global defaults, or per-server overrides when a server is given",
		Args:  cobra.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()

			var chunkBytes int64
			if chunkSize != "" {
				chunkBytes, err = parseSize(chunkSize)
				if err != nil {
					return err
				}
			}
			if parallel < 0 {
				return fmt.Errorf("--parallel must be a positive number of streams (0 restores the built-in default)")
			}

			if len(args) == 1 {
				if _, err := app.GetServer(args[0]); err != nil {
					return err
				}
				if remoteDir, err = remotePathArg(app, args[0], remoteDir); err != nil {
					return err
				}
				// Change the record and the config as they are on disk now, so
				// a change made by another fleet process is not undone.
				var saved core.FileTransferDefaults
				if err := app.UpdateServer(args[0], func(server *core.ServerRecord) error {
					applyDefaultFlags(&server.FileTransfer, cmd, parallel, chunkBytes, remoteDir)
					saved = server.FileTransfer
					return nil
				}); err != nil {
					return err
				}
				return writeJSON(cmd, saved)
			}

			cfg, err := core.ModifyConfig(*configDir, func(cfg *core.Config) error {
				applyDefaultFlags(&cfg.Runtime.FileTransfer, cmd, parallel, chunkBytes, remoteDir)
				return nil
			})
			if err != nil {
				return err
			}
			return writeJSON(cmd, cfg.Runtime.FileTransfer)
		},
	}
	setCmd.Flags().IntVar(&parallel, "parallel", 0, "default number of parallel streams (0 restores the built-in default)")
	setCmd.Flags().StringVar(&chunkSize, "chunk-size", "", "default chunk size, e.g. 4M, 8M")
	setCmd.Flags().StringVar(&remoteDir, "remote-dir", "", "default remote directory for uploads")
	defaultsCmd.AddCommand(setCmd)

	return defaultsCmd
}

func applyDefaultFlags(d *core.FileTransferDefaults, cmd *cobra.Command, parallel int, chunkBytes int64, remoteDir string) {
	if cmd.Flags().Changed("parallel") {
		d.ParallelStreams = parallel
	}
	if cmd.Flags().Changed("chunk-size") {
		d.ChunkSizeBytes = chunkBytes
	}
	if cmd.Flags().Changed("remote-dir") {
		d.RemoteDir = remoteDir
	}
}

func transferOptsFromFlags(parallel int, chunkSize string) (core.FileTransferOptions, error) {
	opts := core.FileTransferOptions{Parallel: parallel}
	if chunkSize != "" {
		bytes, err := parseSize(chunkSize)
		if err != nil {
			return core.FileTransferOptions{}, err
		}
		opts.ChunkSize = bytes
	}
	return opts, nil
}

// parseSize parses a byte size with an optional K/M/G suffix (powers of 1024).
func parseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	upper := strings.ToUpper(strings.TrimSuffix(strings.ToUpper(s), "B"))
	multiplier := int64(1)
	switch {
	case strings.HasSuffix(upper, "K"):
		multiplier, upper = 1024, strings.TrimSuffix(upper, "K")
	case strings.HasSuffix(upper, "M"):
		multiplier, upper = 1024*1024, strings.TrimSuffix(upper, "M")
	case strings.HasSuffix(upper, "G"):
		multiplier, upper = 1024*1024*1024, strings.TrimSuffix(upper, "G")
	}
	value, err := strconv.ParseInt(strings.TrimSpace(upper), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q: %w", s, err)
	}
	if value < 0 {
		return 0, fmt.Errorf("invalid size %q: must not be negative", s)
	}
	if value > math.MaxInt64/multiplier {
		return 0, fmt.Errorf("invalid size %q: too large", s)
	}
	return value * multiplier, nil
}

// newProgressReporter returns a core.ProgressFunc that renders a live one-line
// bar on a TTY (throttled), or periodic percentage lines otherwise, plus a
// finish func that closes the line.
// newProgressReporter reports transfer progress on stderr, never stdout, which
// carries the command's result for scripts. On a terminal it redraws a live
// bar; otherwise it writes one JSON object per line at most once a second
// (plus the final update), as the upload help documents.
func newProgressReporter(cmd *cobra.Command, verb string) (core.ProgressFunc, func()) {
	out := cmd.ErrOrStderr()
	return newProgressWriter(out, verb, writerIsTerminal(out))
}

// progressLine is one non-terminal progress record: the transfer's
// ProgressUpdate fields plus the operation and a whole percentage.
type progressLine struct {
	Op      string `json:"op"`
	Percent int    `json:"percent"`
	core.ProgressUpdate
}

func newProgressWriter(out io.Writer, verb string, isTTY bool) (core.ProgressFunc, func()) {
	var (
		mu       sync.Mutex
		last     time.Time
		anything bool
	)
	interval := time.Second
	if isTTY {
		interval = 100 * time.Millisecond
	}
	report := func(u core.ProgressUpdate) {
		mu.Lock()
		defer mu.Unlock()
		now := time.Now()
		if !u.Done && now.Sub(last) < interval {
			return
		}
		last = now
		anything = true
		pct := 0
		if u.TotalBytes > 0 {
			pct = int(u.BytesDone * 100 / u.TotalBytes)
		}
		if isTTY {
			fmt.Fprintf(out, "\r%s %s  %s  %d streams  %s/%s   ",
				verb, renderBar(pct, 24), humanizeRate(u.RatePerSec), u.ActiveStreams,
				humanizeBytes(u.BytesDone), humanizeBytes(u.TotalBytes))
			return
		}
		if data, err := json.Marshal(progressLine{Op: verb, Percent: pct, ProgressUpdate: u}); err == nil {
			fmt.Fprintf(out, "%s\n", data)
		}
	}
	finish := func() {
		mu.Lock()
		defer mu.Unlock()
		if anything && isTTY {
			fmt.Fprintln(out)
		}
	}
	return report, finish
}

// writerIsTerminal reports whether w is a terminal (an *os.File on a tty).
// writerIsTerminal is replaceable in tests.
var writerIsTerminal = func(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd())) // #nosec G115 -- a file descriptor fits in int
}

func renderBar(pct, width int) string {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := pct * width / 100
	return "[" + strings.Repeat("█", filled) + strings.Repeat("░", width-filled) + "] " + fmt.Sprintf("%3d%%", pct)
}

func humanizeBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for x := n / unit; x >= unit; x /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func humanizeRate(bytesPerSec float64) string {
	if bytesPerSec <= 0 {
		return "0 B/s"
	}
	return humanizeBytes(int64(bytesPerSec)) + "/s"
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
