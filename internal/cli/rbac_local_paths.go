// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/webui"
	"github.com/spf13/cobra"
)

// webConsoleRunEnv marks a child the web console's Control view started for
// a command that reads or writes a controller-local path. The variable only
// adds a restriction, so a process that sets it itself gains nothing.
const webConsoleRunEnv = "FLEET_WEB_CONSOLE_RUN"

// webConsoleRun reports whether this process is such a child.
func webConsoleRun() bool { return os.Getenv(webConsoleRunEnv) == "1" }

var (
	errControllerFiles = errors.New("it is, or contains, the controller's configuration directory or key files")
	errHomeSettings    = errors.New("it is, or contains, the controller user's settings in their home folder (dot-files and dot-folders such as .ssh, .bashrc or .profile, and ~/Library on macOS or AppData on Windows)")
	errBinaryFolder    = errors.New("it is, or contains, the folder that holds the fleet binary")
)

// refuseScopedProtectedPath stops a scoped RBAC token, and the web console's
// Control view (token or not), from using the local side of a transfer to
// read or write the controller's own protected files: its configuration
// directory (token store, secrets, policies, automations, server records),
// private keys, known_hosts, data, logs and databases, the controller user's
// home dot-files (shell startup files, ~/.ssh, cloud credentials) and the
// folder of the fleet binary. Uploading the controller key to an in-scope
// server would hand out access to every server; downloading over tokens.json,
// the secret store, ~/.bashrc or the fleet binary would rewrite the token's
// own scope or run its code as the controller user. Invocations without a
// token, or with an unscoped admin-equivalent token, at a terminal are
// unaffected. With tree set, a directory that contains a protected location
// is refused too, since its whole tree is read, written or mirrored.
func refuseScopedProtectedPath(cmd *cobra.Command, configDir string, app *core.App, local string, tree bool) error {
	tok, err := currentVerifiedToken(cmd, configDir)
	if err != nil {
		return err
	}
	scoped := tok != nil && tok.IsScoped()
	web := webConsoleRun()
	if !scoped && !web {
		return nil
	}
	if err := checkProtectedLocalPath(app, local, tree); err != nil {
		operator, who := "web-console", "the web console"
		if tok != nil {
			operator = "token:" + tok.Name
		}
		if scoped {
			who = "a scoped token"
		}
		core.AuditDeniedAccess(configDir, operator,
			fmt.Sprintf("%s local path %q: protected controller location", commandSecurityPath(cmd), local))
		return fmt.Errorf("denied: %s cannot read or write %s: %w", who, local, err)
	}
	return nil
}

// checkProtectedLocalPath returns why local (resolved against this process's
// working directory) is off limits, or nil.
func checkProtectedLocalPath(app *core.App, local string, tree bool) error {
	if err := webui.CheckLocalPath(app, local, tree); err != nil {
		return errControllerFiles
	}
	for _, home := range controllerHomes() {
		if homeSettingsPath(home, local, tree) {
			return errHomeSettings
		}
	}
	if exe, err := os.Executable(); err == nil {
		bin := filepath.Dir(exe)
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			if pathWithin(filepath.Dir(real), local) || (tree && pathWithin(local, filepath.Dir(real))) {
				return errBinaryFolder
			}
		}
		if pathWithin(bin, local) || (tree && pathWithin(local, bin)) {
			return errBinaryFolder
		}
	}
	return nil
}

// controllerHomes lists the controller user's home folder as $HOME gives it
// and as the account database does: a wrapper or sudo rule may run fleet
// with a $HOME of the caller's choosing.
func controllerHomes() []string {
	var homes []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		homes = append(homes, home)
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" && !slices.Contains(homes, u.HomeDir) {
		homes = append(homes, u.HomeDir)
	}
	return homes
}

// homeSettingsPath reports whether p is a dot-file or dot-folder directly in
// home, or lies under one; with tree set, also whether p is home itself or a
// folder that contains it.
func homeSettingsPath(home, p string, tree bool) bool {
	for _, h := range localPathForms(home) {
		for _, q := range localPathForms(p) {
			if rel, ok := relWithin(h, q); ok {
				if rel == "." {
					return tree
				}
				first, after, _ := strings.Cut(rel, string(filepath.Separator))
				if strings.HasPrefix(first, ".") {
					return true
				}
				if runtime.GOOS == "darwin" && strings.EqualFold(first, "Library") {
					return true // LaunchAgents, Keychains, application settings
				}
				if runtime.GOOS == "windows" {
					// Windows keeps the same kind of settings, start-up
					// programs and PowerShell profiles here instead.
					second, _, _ := strings.Cut(after, string(filepath.Separator))
					if strings.EqualFold(first, "AppData") || (strings.EqualFold(first, "Documents") &&
						(strings.EqualFold(second, "WindowsPowerShell") || strings.EqualFold(second, "PowerShell"))) {
						return true
					}
				}
				continue
			}
			if tree {
				if _, ok := relWithin(q, h); ok {
					return true
				}
			}
		}
	}
	return false
}

// pathWithin reports whether p is dir or lies under it, comparing every form
// of both (absolute, and with the existing part's symlinks resolved).
func pathWithin(dir, p string) bool {
	for _, d := range localPathForms(dir) {
		for _, q := range localPathForms(p) {
			if _, ok := relWithin(d, q); ok {
				return true
			}
		}
	}
	return false
}

// relWithin returns p relative to root when p is root or lies under it. Both
// are absolute and clean; the comparison ignores case where the controller's
// file system usually does.
func relWithin(root, p string) (string, bool) {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		root, p = strings.ToLower(root), strings.ToLower(p)
	}
	rel, err := filepath.Rel(root, p)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

// localPathForms returns p made absolute with the controller's own path rules
// and, when it differs, the same path with the symlinks of its existing part
// resolved.
func localPathForms(p string) []string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil
	}
	forms := []string{abs}
	cur, tail := abs, []string{}
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			if resolved != abs {
				forms = append(forms, resolved)
			}
			return forms
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return forms
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// downloadLocalTargets lists the local paths a single-file download writes:
// the destination as given and, when that is an existing directory (or empty,
// meaning the working directory), the file inside it named after the remote.
// DownloadFile names that file with the server's path style, which this
// function does not know, so it lists the name under both styles: a POSIX
// file named `cfg\tokens.json` or `C:\...\tokens.json` is one name to a
// POSIX server, but a path to a Windows controller (FND-0551).
func downloadLocalTargets(remote, local string) []string {
	bases := []string{core.TargetPathPOSIX.Base(remote)}
	if win := core.TargetPathWindows.Base(remote); win != bases[0] {
		bases = append(bases, win)
	}
	if local == "" {
		return bases
	}
	targets := []string{local}
	if info, err := os.Stat(local); err == nil && info.IsDir() {
		for _, base := range bases {
			targets = append(targets, filepath.Join(local, base))
		}
	}
	return targets
}
