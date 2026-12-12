// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
)

// errProtectedPath is returned for any Local-source request that would read,
// list, write or delete inside a protected controller location: the
// configuration directory (SSH private keys, RBAC token hashes, the secret
// store, enrollment secrets, server records, automations and the audit log) and
// the key and known-hosts files the controller uses even when they live
// elsewhere. A browser tab must never be able to list or exfiltrate them (or
// plant files in them), even though the operator running `fleet file ui` could
// read them from a shell.
var errProtectedPath = errors.New("access denied: the controller's configuration directory and key files (keys, tokens, secrets) are not available in the web UI")

// errContainsProtected is returned when an operation would act on a whole tree
// (recursive copy, move, rename, delete, archive, extraction target) that
// contains a protected location. Acting on the ancestor would copy, archive,
// relocate or overwrite the protected files without ever naming them.
var errContainsProtected = errors.New("access denied: this location contains the controller's configuration directory or key files, so the web UI will not copy, move, rename, archive or delete it as a whole")

// errGuardUnavailable is returned for every Local-source request while the
// guard cannot tell which key files to protect: a server record could not be
// read and no complete list of the servers' key paths was ever loaded.
var errGuardUnavailable = errors.New("access denied: a server record could not be read, so the web UI cannot tell which SSH key files to keep out of the Local source")

// errNotRegular is returned by openLocalRegular for a directory, FIFO, device,
// socket or other entry that is not a regular file.
var errNotRegular = errors.New("not a regular file")

// isProtectedErr reports whether err is one of the guard's refusals.
func isProtectedErr(err error) bool {
	return errors.Is(err, errProtectedPath) || errors.Is(err, errContainsProtected) || errors.Is(err, errGuardUnavailable)
}

// localGuard confines the Local source away from protected locations. It is
// deliberately conservative and compares paths three ways, refusing if any of
// them matches:
//
//   - lexically, as given (folding case on macOS and Windows);
//   - after resolving symlinks in the longest existing prefix, so a symlink
//     planted elsewhere cannot be used to reach a protected root;
//   - by file identity (os.SameFile) of every existing ancestor, so spellings
//     the filesystem treats as the same entry — Unicode NFC vs NFD names on
//     macOS, case variants on case-insensitive volumes — cannot slip past the
//     string comparisons;
//   - by the identity of every file and directory inside a protected root, so
//     a hard link to a file in the config dir (the default primary key is
//     one) or a bind mount of one of its subdirectories is refused too.
//
// What the guard approves is a path, and the filesystem can change after
// that. Reads therefore go through openLocalRegular, which checks the handle
// it opened against the same identities. A tree that merely contains a hard
// link to a protected file is not detected by the tree checks.
type localGuard struct {
	roots []string
	fold  bool
	// ids holds, per root, the identity of every existing ancestor-or-self of
	// that root together with the path components below it.
	ids [][]pathLink
	// inside is the identity of every entry inside a protected root, built on
	// first use.
	inside *identitySet
	// unavailable, when set, refuses every path (see errGuardUnavailable).
	unavailable error
}

// pathLink is one existing ancestor-or-self of a path: its identity and the
// components of the original path beneath it.
type pathLink struct {
	info os.FileInfo
	rest []string
}

func newLocalGuard(paths ...string) localGuard {
	g := localGuard{fold: runtime.GOOS == "windows" || runtime.GOOS == "darwin"}
	seen := map[string]bool{}
	add := func(p string) {
		if p == "" || !filepath.IsAbs(p) {
			return
		}
		p = filepath.Clean(p)
		key := g.key(p)
		if seen[key] {
			return
		}
		seen[key] = true
		g.roots = append(g.roots, p)
	}
	for _, d := range paths {
		if strings.TrimSpace(d) == "" {
			continue
		}
		abs, err := filepath.Abs(d)
		if err != nil {
			continue
		}
		add(abs)
		if resolved := resolveExistingPrefix(abs); resolved != "" {
			add(resolved)
		}
	}
	for _, root := range g.roots {
		if chain := existingChain(root); len(chain) > 0 {
			g.ids = append(g.ids, chain)
		}
	}
	g.inside = &identitySet{roots: g.roots}
	return g
}

// maxProtectedEntries bounds the walk that collects the identities inside the
// protected roots (a log directory can grow large). Entries past it are still
// protected by path, just not against hard links or bind mounts.
const maxProtectedEntries = 200_000

// identitySet holds the identity of every file and directory inside the
// protected roots (and of regular files that symlinks there point to). It is
// built once, on first use, per guard snapshot.
type identitySet struct {
	roots []string
	once  sync.Once
	// ids maps each identity to where it was found (a hard-linked file can
	// be found more than once).
	ids map[fileID][]identitySource
	// infos are the entries whose identity the platform does not expose
	// (Windows); they are compared with os.SameFile.
	infos []os.FileInfo
}

// identitySource is where an identity was found inside a protected root: the
// entry's path, and whether it was reached through a symlink there (follow).
type identitySource struct {
	path   string
	follow bool
}

func (set *identitySet) add(p string, follow bool, info os.FileInfo) {
	if id, ok := fileIdentity(info); ok {
		set.ids[id] = append(set.ids[id], identitySource{path: p, follow: follow})
		return
	}
	set.infos = append(set.infos, info)
}

// has reports whether info is one of the recorded identities. The set is
// reused for identityTTL, and an inode number freed since (the controller
// replaces files in its config dir all the time, e.g. the audit head) can be
// given to an unrelated new file on the same filesystem. So a match is
// confirmed by looking at where the identity was found: only if that entry
// still has it is info protected.
func (set *identitySet) has(info os.FileInfo) bool {
	if id, ok := fileIdentity(info); ok {
		for _, src := range set.ids[id] {
			stat := os.Lstat
			if src.follow {
				stat = os.Stat
			}
			// Security: src.path is an entry inside one of the controller's
			// own protected locations, recorded by build.
			if cur, err := stat(src.path); err == nil && os.SameFile(cur, info) { // #nosec G703 -- the controller's own protected entry
				return true
			}
		}
		return false
	}
	for _, known := range set.infos {
		if os.SameFile(known, info) {
			return true
		}
	}
	return false
}

func (set *identitySet) build() {
	set.ids = map[fileID][]identitySource{}
	n := 0
	for _, root := range set.roots {
		// Security: root is one of the controller's own protected locations
		// (config dir, key, data or log path); this read-only walk only
		// records identities so that other spellings of them are refused.
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error { // #nosec G703 -- read-only walk of the controller's own protected locations
			if err != nil {
				return nil // missing or unreadable: nothing to record
			}
			n++
			if n > maxProtectedEntries {
				return filepath.SkipAll
			}
			if p == root && d.IsDir() {
				if info, err := os.Stat(p); err == nil && set.has(info) {
					return filepath.SkipDir // the same directory under another spelling
				}
			}
			if d.Type()&fs.ModeSymlink != 0 {
				// A link inside a protected directory is not walked, but the
				// regular file it names is what the controller uses there.
				if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
					set.add(p, true, info)
				}
				return nil
			}
			if info, err := os.Lstat(p); err == nil {
				set.add(p, false, info)
			}
			return nil
		})
	}
}

// protectsIdentity reports whether info is the identity of an entry inside a
// protected root.
func (g localGuard) protectsIdentity(info os.FileInfo) bool {
	if g.inside == nil || info == nil {
		return false
	}
	g.inside.once.Do(g.inside.build)
	return g.inside.has(info)
}

func (g localGuard) key(p string) string {
	if g.fold {
		return strings.ToLower(p)
	}
	return p
}

// within reports whether p equals root or lies beneath it.
func (g localGuard) within(root, p string) bool {
	root, p = g.key(root), g.key(p)
	if p == root {
		return true
	}
	prefix := root
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	return strings.HasPrefix(p, prefix)
}

// hasPrefix reports whether the component list full starts with prefix.
func (g localGuard) hasPrefix(full, prefix []string) bool {
	if len(prefix) > len(full) {
		return false
	}
	for i := range prefix {
		if g.key(prefix[i]) != g.key(full[i]) {
			return false
		}
	}
	return true
}

// matches reports whether p lies inside (or is) a protected root, or — when
// tree is set — whether a protected root lies inside p.
func (g localGuard) matches(p string, tree bool) bool {
	forms := []string{p}
	if resolved := resolveExistingPrefix(p); resolved != "" && resolved != p {
		forms = append(forms, resolved)
	}
	for _, f := range forms {
		for _, root := range g.roots {
			if g.within(root, f) || (tree && g.within(f, root)) {
				return true
			}
		}
	}
	chain := existingChain(p)
	for _, q := range chain {
		// p is, or lies beneath, an entry that is inside a protected root
		// under another name: a hard link or a bind mount.
		if g.protectsIdentity(q.info) {
			return true
		}
	}
	for _, rootChain := range g.ids {
		for _, q := range chain {
			for _, a := range rootChain {
				if !os.SameFile(q.info, a.info) {
					continue
				}
				// q and a are the same directory entry D: p = D/q.rest and the
				// root = D/a.rest.
				if g.hasPrefix(q.rest, a.rest) || (tree && g.hasPrefix(a.rest, q.rest)) {
					return true
				}
			}
		}
	}
	return false
}

// check returns errProtectedPath when the absolute, cleaned path p (or where it
// resolves to, or any spelling of it the filesystem treats as the same entry)
// is inside a protected root. Use it for single-entry operations: listing,
// reading, writing or creating one file or directory.
func (g localGuard) check(p string) error {
	if g.unavailable != nil {
		return g.unavailable
	}
	if len(g.roots) == 0 {
		return nil
	}
	if g.matches(p, false) {
		return errProtectedPath
	}
	return nil
}

// checkTree is check plus a refusal when p contains a protected root (is an
// ancestor of it or equal to it). Use it for every operation that acts on a
// whole tree: copy, move, rename, delete, archive members and the target of a
// merge.
func (g localGuard) checkTree(p string) error {
	if g.unavailable != nil {
		return g.unavailable
	}
	if len(g.roots) == 0 {
		return nil
	}
	if g.matches(p, false) {
		return errProtectedPath
	}
	if g.matches(p, true) {
		return errContainsProtected
	}
	return nil
}

// checkFollowedTree walks p the way a symlink-following archiver would and
// refuses if any symlink beneath it reaches, or contains, a protected root.
// Symlinked directories are walked too, once each. core no longer lets zip
// follow links (it passes -y on Unix and refuses links on Windows), so this is
// defence in depth for zip archives: a link stored in one still names a
// protected location.
func (g localGuard) checkFollowedTree(p string) error {
	if g.unavailable != nil {
		return g.unavailable
	}
	if len(g.roots) == 0 {
		return nil
	}
	visited := map[string]bool{}
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		if depth > 40 {
			return fmt.Errorf("too many nested symlinks under %s", dir)
		}
		real, err := filepath.EvalSymlinks(dir)
		if err != nil || visited[real] {
			return nil // gone, dangling or already walked: nothing to follow
		}
		visited[real] = true
		return filepath.WalkDir(real, func(q string, d fs.DirEntry, err error) error { // #nosec G703 -- read-only walk of an operator-selected tree, only to find symlinks
			if err != nil {
				return nil // unreadable here means unreadable to the archiver too
			}
			if d.Type()&fs.ModeSymlink == 0 {
				return nil
			}
			if err := g.checkTree(q); err != nil {
				return err
			}
			if info, err := os.Stat(q); err == nil && info.IsDir() {
				return walk(q, depth+1)
			}
			return nil
		})
	}
	return walk(p, 0)
}

// existingChain returns the identity of every existing ancestor-or-self of the
// cleaned path p (following symlinks), deepest first, each with the components
// of p beneath it.
//
// Security: p is the request path being checked; this is the guard itself,
// and it only stats p and its ancestors to decide whether to refuse it.
func existingChain(p string) []pathLink {
	p = filepath.Clean(p)
	var below []string // components under cur, innermost last-in
	var out []pathLink
	cur := p
	for i := 0; i < 512; i++ {
		// codeql[go/path-injection] read-only stat performed by the protected-path guard itself to decide whether to refuse the request
		if info, err := os.Stat(cur); err == nil { // #nosec G703 -- read-only stat by the protected-path guard itself, to decide whether to refuse the request
			rest := make([]string, len(below))
			for j := range below {
				rest[j] = below[len(below)-1-j]
			}
			out = append(out, pathLink{info: info, rest: rest})
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		below = append(below, filepath.Base(cur))
		cur = parent
	}
	return out
}

// resolveExistingPrefix resolves symlinks in the longest existing ancestor of
// p and re-appends the not-yet-existing tail, so a create/write target such as
// "<symlink-to-config>/new.txt" is attributed to where it would really land.
func resolveExistingPrefix(p string) string {
	p = filepath.Clean(p)
	var tail []string
	cur := p
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// guardTTL bounds how long a protected-path snapshot is reused. It only
// collapses bursts of requests (a pane repaint lists several directories);
// server key paths are re-read from the server records after it expires.
const guardTTL = time.Second

// pathGuard returns the current protected-path guard: the controller's config dir
// plus every key, known-hosts, data and log location the controller is
// configured to use, including each managed server's SSH key.
func (s *Server) pathGuard() localGuard {
	if s.app == nil {
		return localGuard{}
	}
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	if !s.guardAt.IsZero() && time.Since(s.guardAt) < guardTTL {
		return s.guardSnap
	}
	paths, unavailable := s.protectedPaths()
	g := newLocalGuard(paths...)
	g.unavailable = unavailable
	// Walking the protected trees for their identities costs more than the
	// rest of the guard, so the walk is reused for identityTTL while the
	// roots stay the same.
	rootsKey := strings.Join(g.roots, "\x00")
	if s.guardIDs != nil && s.guardIDsKey == rootsKey && time.Since(s.guardIDsAt) < identityTTL {
		g.inside = s.guardIDs
	} else {
		s.guardIDs, s.guardIDsKey, s.guardIDsAt = g.inside, rootsKey, time.Now()
	}
	s.guardSnap = g
	s.guardAt = time.Now()
	return s.guardSnap
}

// identityTTL bounds how long the identities collected inside the protected
// roots are reused. An entry created there since is still protected by path;
// only a hard link made to it within this window could go unnoticed.
const identityTTL = 10 * time.Second

// protectedPaths lists the controller locations the Local source must never
// expose. Most live inside the config dir by default, but each can be
// configured elsewhere (and server key paths usually are). Caller holds guardMu.
//
// The key paths of every readable server record are always included. When a
// record cannot be read its key path is unknown: the last complete list this
// Server loaded stays protected, and if there never was one (a fresh process,
// or CheckLocalPath) the returned error makes the guard refuse everything.
func (s *Server) protectedPaths() ([]string, error) {
	cfg := s.app.Config
	paths := []string{
		s.app.ConfigDir,
		cfg.ConfigDir,
		cfg.Crypto.KnownHostsPath,
		cfg.Crypto.RotationDirectory,
		cfg.Runtime.DataDir,
		cfg.Runtime.LogDir,
		cfg.Runtime.AggregatedLogDir,
	}
	for _, key := range []string{cfg.Crypto.PrimaryKey, cfg.Crypto.HostKey, cfg.Crypto.PreviousPrimaryKey} {
		switch {
		case key == "":
		case filepath.IsAbs(key):
			paths = append(paths, key)
		default:
			// core opens a key name as ConfigDir/keys/<name>; a name with
			// ".." in it lands outside the config dir.
			paths = append(paths, filepath.Join(s.app.ConfigDir, "keys", key))
		}
	}
	for _, db := range []string{cfg.Database.SQLite.StatePath, cfg.Database.SQLite.MetricsPath, cfg.Database.SQLite.EventsPath} {
		if db != "" {
			paths = append(paths, db, db+"-wal", db+"-shm", db+"-journal")
		}
	}
	servers, problems, err := s.app.ListServerRecords()
	keys := make([]string, 0, 2*len(servers))
	for _, rec := range servers {
		keys = append(keys, rec.KeyPath, rec.Agent.LoginKey)
	}
	if err == nil && len(problems) == 0 {
		s.serverKeys = keys
		s.serverKeysLoaded = true
		return append(paths, keys...), nil
	}
	paths = append(append(paths, keys...), s.serverKeys...)
	if s.serverKeysLoaded {
		return paths, nil // the last complete list stays protected
	}
	if err == nil {
		errs := make([]error, 0, len(problems))
		for _, problem := range problems {
			errs = append(errs, problem)
		}
		err = errors.Join(errs...)
	}
	return paths, fmt.Errorf("%w (%v); fix or remove that record, then retry", errGuardUnavailable, err)
}

// CheckLocalPath applies the Local source's protected-location guard to a
// controller-local path for callers outside the web UI (the CLI refuses a
// scoped RBAC token the same locations). It returns an error when p is, lies
// inside, resolves into or — with tree set — contains the controller's config
// directory or any key, known-hosts, data, log or database location.
func CheckLocalPath(app *core.App, p string, tree bool) error {
	if app == nil {
		return nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return err
	}
	g := (&Server{app: app}).pathGuard()
	if tree {
		return g.checkTree(abs)
	}
	return g.check(abs)
}

// cleanLocal validates a controller-side path exactly like cleanLocalPath and
// additionally refuses protected locations. Every Local-source handler that
// touches a single entry goes through it.
//
// Security: the Local source deliberately accepts any absolute path the
// operator picks — it is the operator's own file manager, reachable only over
// loopback with the per-process token, a loopback Host header and (for every
// mutation) a same-origin POST. The trust boundary is therefore the protected
// controller locations, not the path itself: cleanLocal, cleanLocalWrite and
// cleanLocalTree are the checks every Local handler applies before touching
// the filesystem, which is why CodeQL go/path-injection alerts on those
// handlers (and on the core helpers they call) are false positives.
func (s *Server) cleanLocal(p string) (string, error) {
	clean, err := cleanLocalPath(p)
	if err != nil {
		return "", err
	}
	if err := s.pathGuard().check(clean); err != nil {
		return "", err
	}
	return clean, nil
}

// cleanLocalWrite is cleanLocal for a single-entry mutation (write, create,
// chmod, archive output, extraction target): the raw path must be non-empty
// and free of "." and ".." components before it is cleaned.
func (s *Server) cleanLocalWrite(p string) (string, error) {
	if err := validateLocalMutationPath(p); err != nil {
		return "", err
	}
	return s.cleanLocal(p)
}

// cleanLocalTree is cleanLocalWrite for operations that act on a whole tree
// (copy, move, rename, delete, duplicate): it also refuses a path that
// contains a protected location.
func (s *Server) cleanLocalTree(p string) (string, error) {
	if err := validateLocalMutationPath(p); err != nil {
		return "", err
	}
	clean, err := cleanLocalPath(p)
	if err != nil {
		return "", err
	}
	if err := s.pathGuard().checkTree(clean); err != nil {
		return "", err
	}
	return clean, nil
}

// initialLocalRoot is the Local pane's starting directory: the working
// directory, unless that is itself protected, in which case the directory
// containing the protected tree is used instead.
func (s *Server) initialLocalRoot() string {
	start := initialLocalPath()
	g := s.pathGuard()
	for i := 0; i < 64 && g.check(start) != nil; i++ {
		parent := filepath.Dir(start)
		if parent == start {
			break
		}
		start = parent
	}
	return start
}

// checkLocalCompress refuses a local archive that would include a protected
// location (a selected entry that is, contains or links to one) or whose output
// file would land on one. For zip the selected trees are also walked for
// symlinks that lead to a protected root (see checkFollowedTree).
func (s *Server) checkLocalCompress(dir string, names []string, archive, format string) error {
	g := s.pathGuard()
	for _, name := range names {
		member := filepath.Join(dir, filepath.Base(name))
		if err := g.checkTree(member); err != nil {
			return err
		}
		if format == "zip" {
			if err := g.checkFollowedTree(member); err != nil {
				return err
			}
		}
	}
	return g.check(filepath.Join(dir, filepath.Base(archive)))
}

// extractLocalGuarded extracts a controller-local archive into its own
// directory without ever letting a member land inside a protected location.
//
// When the destination directory contains no protected root, core's extractor
// is already sufficient: it refuses link members and confines every write to
// the destination through os.Root, so no member can reach a protected root.
//
// When the destination does contain one (an archive sitting in $HOME next to
// the config dir), the archive is copied into a private staging directory
// inside the controller's own tmp dir — which the Local source can never reach,
// so neither the copy nor its extracted tree can be swapped by a concurrent
// request — extracted there, and every extracted member's final destination is
// checked against the guard before anything is merged into place.
func (s *Server) extractLocalGuarded(archive string) error {
	g := s.pathGuard()
	// A FIFO or device named like an archive would block the extractor's
	// open; refuse anything that is not a regular file up front.
	f, _, err := s.openLocalRegular(archive, true)
	if err != nil {
		return err
	}
	_ = f.Close()
	destDir := filepath.Dir(archive)
	if err := g.checkTree(destDir); err == nil {
		return s.app.ExtractArchive("", archive)
	} else if !errors.Is(err, errContainsProtected) {
		return err
	}

	stageParent := filepath.Join(s.app.ConfigDir, "tmp")
	if err := os.MkdirAll(stageParent, 0o700); err != nil {
		return fmt.Errorf("prepare private extraction directory: %w", err)
	}
	stage, err := os.MkdirTemp(stageParent, "webui-extract-*")
	if err != nil {
		return fmt.Errorf("prepare private extraction directory: %w", err)
	}
	defer os.RemoveAll(stage)
	members := filepath.Join(stage, "members")
	if err := os.Mkdir(members, 0o700); err != nil {
		return err
	}
	tag, err := randomToken()
	if err != nil {
		return err
	}
	// Keep the original base name so core picks the same format; the random
	// prefix keeps the copy from colliding with any member.
	//
	// Security: staged is a single random-prefixed entry (filepath.Base of the
	// already-guarded archive path) inside the private 0700 staging directory,
	// which the Local source can never reach.
	staged := filepath.Join(members, ".fleet-extract-"+tag[:16]+"-"+filepath.Base(archive))
	if err := s.copyArchiveForStaging(archive, staged); err != nil {
		return err
	}
	if err := s.app.ExtractArchive("", staged); err != nil {
		return err
	}
	// codeql[go/path-injection] generated Base() name inside a freshly created private 0700 staging directory
	if err := os.Remove(staged); err != nil {
		return err
	}
	if err := filepath.WalkDir(members, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(members, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink archive member %s", rel)
		}
		return g.check(filepath.Join(destDir, rel))
	}); err != nil {
		return err
	}
	if err := core.CopyLocalTreeAtomic(members, destDir); err != nil {
		return err
	}
	s.audit("file.extract", "local", fmt.Sprintf("%s -> %s (web UI; extracted privately and every member checked because the folder contains protected controller files)", archive, destDir))
	return nil
}

// copyArchiveForStaging copies the archive into the private staging dir.
func (s *Server) copyArchiveForStaging(src, dst string) error {
	in, _, err := s.openLocalRegular(src, true)
	if errors.Is(err, errNotRegular) {
		return fmt.Errorf("%s is not a regular file", filepath.Base(src))
	}
	if err != nil {
		return err
	}
	defer in.Close()
	// codeql[go/path-injection] generated Base() name inside a freshly created private 0700 staging directory
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304,G703 -- generated name inside a private 0700 staging dir
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// localOpenHook, when set by a test, runs after a Local read path was approved
// and right before it is opened: the window in which the filesystem can change.
var localOpenHook func(clean string)

// openLocalRegular opens an already-approved controller-local path for
// reading and returns the handle with its own Stat. It refuses (errNotRegular,
// with the entry's info when known) anything but a regular file without
// waiting on a FIFO or device, and refuses (errProtectedPath) a handle that
// turns out to be a protected file: the path can be swapped for a symlink, or
// one of its directories for a link into the config dir, after the guard
// approved it. follow=false also refuses a symlink as the final component.
func (s *Server) openLocalRegular(clean string, follow bool) (*os.File, os.FileInfo, error) {
	stat := os.Stat
	if !follow {
		stat = os.Lstat
	}
	// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; protected controller paths are refused by cleanLocal before this, and the opened handle is checked again below
	before, err := stat(clean) // #nosec G703 -- operator-selected local path already approved by cleanLocal
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, before, errNotRegular
	}
	if localOpenHook != nil {
		localOpenHook(clean)
	}
	flags := os.O_RDONLY | oNonBlock
	if !follow {
		flags |= oNoFollow
	}
	// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; protected controller paths are refused by cleanLocal before this, and the opened handle is checked again below
	f, err := os.OpenFile(clean, flags, 0) // #nosec G304,G703 -- operator-selected local path approved by cleanLocal; the handle's type and identity are checked next
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, info, errNotRegular
	}
	if s.pathGuard().protectsIdentity(info) {
		_ = f.Close()
		return nil, nil, errProtectedPath
	}
	return f, info, nil
}
