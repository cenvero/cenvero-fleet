// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/webui"
	"github.com/spf13/cobra"
)

// webConsoleRunEnv marks a child the web console's Control view started. The
// variable only adds a restriction, so a process that sets it itself gains nothing.
const webConsoleRunEnv = core.WebConsoleRunEnv

// webConsoleRun reports whether this process is such a child.
func webConsoleRun() bool { return os.Getenv(webConsoleRunEnv) == "1" }

var (
	errControllerFiles = errors.New("it is, or contains, the controller's configuration directory or key files, or a backup of them")
	errHomeSettings    = errors.New("it is, or contains, the controller user's settings in their home folder (dot-files and dot-folders such as .ssh, .bashrc or .profile, and ~/Library on macOS or AppData on Windows, where only files in its Temp folder other than fleet's own are open)")
	errBinaryFolder    = errors.New("it is, or contains, the folder that holds the fleet binary")
	errStartPlace      = errors.New("it is, or contains, a place from which programs are started by name or by the system (a folder in PATH, ~/bin, ~/go/bin, start-up folders and the settings of the system)")
	errProcessPlace    = errors.New("it leads to what the system shows of running programs, which can hold secrets; use - for standard input")
)

// localUse says what a command does with a path on the controller: whether it is a
// whole folder, and whether something is written.
type localUse struct{ tree, write bool }

// localLimits stops a scoped RBAC token, and the web console's Control view
// (token or not), from using the local side of a transfer to read or write the
// controller's own protected files: its configuration directory (token store,
// secrets, policies, automations, server records), the backups of it, private
// keys, known_hosts, data, logs and databases, the controller user's home
// dot-files (shell startup files, ~/.ssh, cloud credentials) and the folder of
// the fleet binary; from writing where something is started from (startPlace); and
// from reading what the system shows of running programs (processPlace). Uploading the controller key to an in-scope server would
// hand out access to every server; downloading over tokens.json, the secret
// store, ~/.bashrc or the fleet binary would rewrite the token's own scope or
// run its code as the controller user.
//
// A path is checked before anything is done with it (checkPath). What it leads to
// can change right after, so what was opened is checked too, by where it is and
// not by its name: files before they are read (CheckSource), folders before
// something is written in them (OpenParent, OpenTree). A nil *localLimits, as
// for everybody else, allows everything.
type localLimits struct {
	guard     *webui.PathGuard
	configDir string
	command   string
	operator  string // for the audit log
	who       string
	scoped    bool
}

// limitsOf returns the limits of this run. Invocations without a token, or with
// an unscoped admin-equivalent token, at a terminal have none.
func limitsOf(cmd *cobra.Command, configDir string, app *core.App) (*localLimits, error) {
	tok, err := currentVerifiedToken(cmd, configDir)
	if err != nil {
		return nil, err
	}
	scoped := tok != nil && tok.IsScoped()
	if !scoped && !webConsoleRun() {
		return nil, nil
	}
	l := &localLimits{guard: webui.NewPathGuard(app), configDir: configDir, command: commandSecurityPath(cmd), operator: "web-console", who: "the web console"}
	if tok != nil {
		l.operator = "token:" + tok.Name
	}
	if l.scoped = scoped; scoped {
		l.who = "a scoped token"
	}
	return l, nil
}

// refuseScopedProtectedPath is localLimits.checkPath for a file that another
// program opens.
func refuseScopedProtectedPath(cmd *cobra.Command, configDir string, app *core.App, local string) error {
	l, err := limitsOf(cmd, configDir, app)
	if err != nil {
		return err
	}
	return l.checkPath(local, localUse{})
}

// testHookPathChecked, when a test sets it, runs once a path was let through:
// from here on it can lead somewhere else.
var testHookPathChecked func(local string)

// checkPath refuses a path that leads to a protected location. Of a tree, a
// folder that contains one is refused too, since all of it is read, written or
// mirrored.
func (l *localLimits) checkPath(local string, use localUse) error {
	if l == nil {
		return nil
	}
	if err := checkProtectedLocalPath(l.guard, local, use); err != nil {
		return l.refused(local, err)
	}
	if testHookPathChecked != nil {
		testHookPathChecked(local)
	}
	return nil
}

// checkAgentBinary refuses a scoped token a program of its own as the agent: the
// file would be sent to the server.
func (l *localLimits) checkAgentBinary(path string) error {
	if l == nil || !l.scoped || path == "" {
		return nil
	}
	core.AuditDeniedAccess(l.configDir, l.operator, l.command+" --agent-binary")
	return errors.New("denied: a scoped token cannot use --agent-binary, which sends a file of this computer to the server; leave it out to install the signed release")
}

// checkSignInKey refuses a scoped token a private key it may not read, which would
// sign in for it. The web console may use one: it goes nowhere.
func (l *localLimits) checkSignInKey(path string) error {
	if l == nil || !l.scoped || path == "" {
		return nil
	}
	if err := l.checkPath(path, localUse{}); err != nil {
		return err
	}
	f, err := os.Open(path) // #nosec G304 -- looked at, not read
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return l.CheckSource(path, info)
}

func (l *localLimits) refused(local string, err error) error {
	core.AuditDeniedAccess(l.configDir, l.operator, fmt.Sprintf("%s local path %q: protected controller location", l.command, local))
	return fmt.Errorf("denied: %s cannot read or write %s: %w", l.who, local, err)
}

// checkOpened is checkPath for the entry name of the open folder dir, or for the
// folder itself when name is empty. local is what the user calls it.
func (l *localLimits) checkOpened(dir *os.Root, name, local string, use localUse) error {
	where, err := fsx.PathOf(dir)
	if err != nil {
		return err
	}
	err = checkProtectedLocalPath(l.guard, filepath.Join(where, name), use)
	if err == nil && l.guard.CheckOpened(dir, name) != nil {
		err = errControllerFiles
	}
	if err != nil {
		return l.refused(local, err)
	}
	return nil
}

// access is the limits for a transfer.
func (l *localLimits) access() core.LocalAccess {
	if l == nil {
		return nil
	}
	return l
}

// CheckSource refuses the open file info, which was opened as local, unless
// local leads to that very file and it is not a protected one.
func (l *localLimits) CheckSource(local string, info os.FileInfo) error {
	if l == nil || !info.Mode().IsRegular() { // a pipe has nothing of the controller's
		return nil
	}
	path, err := filepath.Abs(local)
	if err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	dir, err := core.OpenLocalRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	name := filepath.Base(path)
	if err := l.checkOpened(dir, name, local, localUse{}); err != nil {
		return err
	}
	// The file is still open, so nothing else can have its identity.
	if there, err := dir.Lstat(name); err != nil || !os.SameFile(there, info) {
		return fmt.Errorf("%s changed while it was opened; try again", local)
	}
	if l.guard.CheckFile(info) != nil {
		return l.refused(local, errControllerFiles)
	}
	return nil
}

// OpenParent opens the folder the file local is written in, and makes it when it
// is missing.
func (l *localLimits) OpenParent(local string) (*os.Root, error) {
	path, err := filepath.Abs(local)
	if err != nil {
		return nil, err
	}
	return l.openFolder(filepath.Dir(path), local, filepath.Base(path), 0o750, true, localUse{write: true})
}

// OpenTree opens the folder local with all that is in it.
func (l *localLimits) OpenTree(local string, perm os.FileMode, create bool) (*os.Root, error) {
	path, err := filepath.Abs(local)
	if err != nil {
		return nil, err
	}
	if create { // perm is for the folder itself
		above, err := l.openFolder(filepath.Dir(path), local, filepath.Base(path), 0o750, true, localUse{write: true})
		if err != nil {
			return nil, err
		}
		_ = above.Close()
	}
	return l.openFolder(path, local, "", perm, create, localUse{tree: true, write: create})
}

// openFolder opens the folder path for its entry name, or for all that is in it.
func (l *localLimits) openFolder(path, local, name string, perm os.FileMode, create bool, use localUse) (*os.Root, error) {
	dir, err := core.OpenLocalFolder(path, perm, create, func(parent *os.Root, name string) error {
		return l.checkOpened(parent, name, local, localUse{write: use.write})
	})
	if err != nil {
		return nil, err
	}
	if err := l.checkOpened(dir, name, local, use); err != nil {
		_ = dir.Close()
		return nil, err
	}
	return dir, nil
}

// openToWrite opens the file local as os.WriteFile and O_APPEND do. Nothing is
// made or emptied before what was opened is checked.
func (l *localLimits) openToWrite(local string, appending bool) (*os.File, error) {
	flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	if appending {
		flags = os.O_WRONLY | os.O_APPEND
	}
	if l == nil {
		return os.OpenFile(local, flags, 0o600) // #nosec G304 -- an operator-selected path is the command's contract
	}
	if info, err := os.Stat(local); err == nil && !info.Mode().IsRegular() {
		f, err := os.OpenFile(local, os.O_WRONLY, 0) // #nosec G304 -- a terminal or a pipe, which is checked next
		if err != nil {
			return nil, err
		}
		if info, err = f.Stat(); err == nil && info.Mode().IsRegular() {
			err = fmt.Errorf("%s changed while it was opened; try again", local)
		}
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		return f, nil
	}
	path, err := filepath.Abs(local)
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	dir, err := core.OpenLocalRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	name := filepath.Base(path)
	if err := l.checkOpened(dir, name, local, localUse{write: true}); err != nil {
		return nil, err
	}
	// Security: name can be a link by now, which is not followed.
	before, err := dir.Lstat(name)
	var f *os.File
	switch {
	case errors.Is(err, fs.ErrNotExist) && !appending:
		return dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	case err != nil:
		return nil, err
	case !before.Mode().IsRegular():
		return nil, fmt.Errorf("%s is not a file", local)
	}
	if f, err = dir.OpenFile(name, flags&^(os.O_CREATE|os.O_TRUNC), 0); err != nil {
		return nil, err
	}
	info, err := f.Stat()
	switch {
	case err != nil:
	case !os.SameFile(before, info):
		err = fmt.Errorf("%s changed while it was opened; try again", local)
	case l.guard.CheckFile(info) != nil:
		err = l.refused(local, errControllerFiles)
	case !appending:
		err = f.Truncate(0)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// writeExport writes what a command exports to the file local.
func (l *localLimits) writeExport(local string, data []byte, appending bool) error {
	f, err := l.openToWrite(local, appending)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

// checkProtectedLocalPath returns why local (resolved against this process's
// working directory) is off limits, or nil.
func checkProtectedLocalPath(guard *webui.PathGuard, local string, use localUse) error {
	tree := use.tree
	if err := guard.Check(local, tree); err != nil {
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
	if use.write && startPlace(local, tree) {
		return errStartPlace
	}
	if processPlace(local) {
		return errProcessPlace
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
	return homePath(home, p, tree, func(rel string) bool { return homeSettingsRel(runtime.GOOS, rel, tree) })
}

// homePath reports whether p lies in home at a place that counts, which is asked
// about it relative to home; with tree set, also whether p contains home.
func homePath(home, p string, tree bool, counts func(rel string) bool) bool {
	forms := localPathForms(p)
	for _, h := range localPathForms(home) {
		for _, q := range forms {
			if rel, ok := relWithin(h, q); ok {
				if counts(rel) {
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
			if info, err := os.Stat(cur); err == nil && os.SameFile(info, homeInfo) && counts(rel) {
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
	if goos == "windows" && strings.HasPrefix(strings.ToLower(parts[0]), "onedrive") {
		if len(parts) == 1 {
			return tree
		}
		parts = parts[1:] // Documents can be in there
		if !strings.EqualFold(parts[0], "Documents") {
			return false
		}
	}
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
