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
	errControllerFiles = errors.New("it is, or contains, the controller's configuration directory or key files, or a backup of them")
	errHomeSettings    = errors.New("it is, or contains, the controller user's settings in their home folder (dot-files and dot-folders such as .ssh, .bashrc or .profile, and ~/Library on macOS or AppData on Windows, where only files in its Temp folder other than fleet's own are open)")
	errBinaryFolder    = errors.New("it is, or contains, the folder that holds the fleet binary")
)

// refuseScopedProtectedPath stops a scoped RBAC token, and the web console's
// Control view (token or not), from using the local side of a transfer to
// read or write the controller's own protected files: its configuration
// directory (token store, secrets, policies, automations, server records), the
// backups of it, private keys, known_hosts, data, logs and databases, the controller user's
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
// home, or lies under one (homeSettingsRel); with tree set, also whether p is
// home itself or a folder that contains it.
func homeSettingsPath(home, p string, tree bool) bool {
	forms := localPathForms(p)
	for _, h := range localPathForms(home) {
		for _, q := range forms {
			if rel, ok := relWithin(h, q); ok {
				if homeSettingsRel(runtime.GOOS, rel, tree) {
					return true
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
	// The home folder has other names too, which no comparison of paths
	// finds: C:\Documents and Settings\<user> and \\localhost\C$\Users\<user> on
	// Windows, /System/Volumes/Data/Users/<user> on macOS. It is the same
	// folder under each of them.
	homeInfo, err := os.Stat(home)
	if err != nil {
		return false
	}
	for _, q := range forms {
		for cur, rel := q, "."; ; {
			if info, err := os.Stat(cur); err == nil && os.SameFile(info, homeInfo) && homeSettingsRel(runtime.GOOS, rel, tree) {
				return true
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur, rel = parent, filepath.Join(filepath.Base(cur), rel)
		}
		if !tree {
			continue
		}
		info, err := os.Stat(q)
		if err != nil {
			continue
		}
		for cur := filepath.Dir(home); ; cur = filepath.Dir(cur) {
			if above, err := os.Stat(cur); err == nil && os.SameFile(info, above) {
				return true
			}
			if filepath.Dir(cur) == cur {
				break
			}
		}
	}
	return false
}

// homeSettingsRel is homeSettingsPath for rel, a path relative to the home
// folder of a user on goos.
func homeSettingsRel(goos, rel string, tree bool) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	part := func(i int) string {
		if i < len(parts) {
			return parts[i]
		}
		return ""
	}
	first, second := part(0), part(1)
	switch {
	case rel == ".":
		return tree
	case strings.HasPrefix(first, "."):
		return true
	case goos == "darwin":
		return strings.EqualFold(first, "Library") // LaunchAgents, Keychains, application settings
	case goos != "windows":
		return false
	}
	// Windows keeps the same kind of settings, start-up programs and
	// PowerShell profiles here instead.
	if strings.EqualFold(first, "Documents") {
		return (tree && second == "") || strings.EqualFold(second, "WindowsPowerShell") || strings.EqualFold(second, "PowerShell")
	}
	if !strings.EqualFold(first, "AppData") {
		return false
	}
	// The user's temp folder lies in AppData as well. It is where scripts keep
	// their working files, as in /tmp elsewhere, and holds no settings. Only
	// what fleet itself stages there (fleet-backup-* has copies of the keys)
	// stays closed, and with it the folder as a whole.
	if !strings.EqualFold(second, "Local") || !strings.EqualFold(part(2), "Temp") {
		return true
	}
	if part(3) == "" {
		return tree
	}
	return strings.HasPrefix(strings.ToLower(part(3)), "fleet-")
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
// and, where they differ, the same path with its existing part as each of
// pathResolvers gives it: without symlinks, and on Windows without junctions.
func localPathForms(p string) []string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil
	}
	forms := []string{abs}
	for _, resolve := range pathResolvers {
		if resolved := resolveExistingPart(abs, resolve); resolved != "" && !slices.Contains(forms, resolved) {
			forms = append(forms, resolved)
		}
	}
	return forms
}

// resolveExistingPart returns abs with its longest part that resolve accepts
// replaced by what resolve returns, or "" when it accepts none.
func resolveExistingPart(abs string, resolve func(string) (string, error)) string {
	for cur, tail := abs, ""; ; {
		if resolved, err := resolve(cur); err == nil {
			return filepath.Join(resolved, tail)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur, tail = parent, filepath.Join(filepath.Base(cur), tail)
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
