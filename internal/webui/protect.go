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
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/logs"
)

// errProtectedPath is returned for any Local-source request that would read,
// list, write or delete inside a protected controller location: the
// configuration directory (SSH private keys, RBAC token hashes, the secret
// store, enrollment secrets, server records, automations and the audit log), the
// backups of it, and the key and known-hosts files the controller uses even when
// they live elsewhere. A browser tab must never be able to list or exfiltrate them (or
// plant files in them), even though the operator running `fleet file ui` could
// read them from a shell.
var errProtectedPath = errors.New("access denied: the controller's configuration directory, its backups and key files (keys, tokens, secrets) are not available in the web UI")

// errContainsProtected is returned when an operation would act on a whole tree
// (recursive copy, move, rename, delete, archive, extraction target), or change
// the mode of a directory, that contains a protected location. Acting on the
// ancestor would copy, archive, relocate, overwrite, lock away or open up the
// protected files without ever naming them.
var errContainsProtected = errors.New("access denied: this location contains the controller's configuration directory, a backup of it or key files, so the web UI will not copy, move, rename, archive or delete it as a whole, or change its permissions")

// errGuardUnavailable is returned for every Local-source request while the
// guard cannot tell which key files to protect: a server record could not be
// read and no complete list of the servers' key paths was ever loaded.
var errGuardUnavailable = errors.New("access denied: a server record could not be read, so the web UI cannot tell which SSH key files to keep out of the Local source")

// errBackupsUnknown is the same for the list of the controller's backups.
var errBackupsUnknown = errors.New("access denied: the list of the controller's backups could not be read, so the web UI cannot tell which files to keep out of the Local source")

// errPathTooLong is returned for a path longer or deeper than the guard checks
// (see maxGuardPathBytes). No supported filesystem opens such a path.
var errPathTooLong = errors.New("access denied: the path is too long for the web UI to check against the controller's configuration directory and key files")

// errNotRegular is returned by openLocalRegular for a directory, FIFO, device,
// socket or other entry that is not a regular file.
var errNotRegular = errors.New("not a regular file")

// isProtectedErr reports whether err is one of the guard's refusals.
func isProtectedErr(err error) bool {
	return errors.Is(err, errProtectedPath) || errors.Is(err, errContainsProtected) ||
		errors.Is(err, errGuardUnavailable) || errors.Is(err, errBackupsUnknown) || errors.Is(err, errPathTooLong)
}

// localGuard confines the Local source away from protected locations. It is
// deliberately conservative and compares paths several ways, refusing if any
// of them matches:
//
//   - lexically, as given (folding case on macOS and Windows);
//   - after resolving symlinks in the longest existing prefix, so a symlink
//     planted elsewhere cannot be used to reach a protected root;
//   - by file identity (os.SameFile) of every existing ancestor, so spellings
//     the filesystem treats as the same entry — Unicode NFC vs NFD names on
//     macOS, case variants on case-insensitive volumes — cannot slip past the
//     string comparisons;
//   - by a loose form of the names (see nameKey) where a protected path does
//     not exist yet and so has no identity to compare;
//   - by the identity of every file and directory inside a protected root, so
//     a hard link to a file in the config dir (the default primary key is
//     one) or a bind mount of one of its subdirectories is refused too.
//
// What the guard approves is a path, and the filesystem can change after
// that. Reads therefore go through openLocalRegular, which checks the handle
// it opened against the same identities, and changes go through the opened
// folder they are made in (see localroot.go), which is checked the same way. A
// tree that merely contains a hard link to a protected file is not detected by
// the tree checks; a copy or an upload stops when it reaches one.
type localGuard struct {
	roots []string
	fold  bool
	// ids holds, per root, the identity of every existing ancestor-or-self of
	// that root together with the path components below it.
	ids [][]pathLink
	// inside is the identity of every entry inside a protected root, built on
	// first use.
	inside *identitySet
	// kept are folders with backups of the config dir among other things. What
	// is there when the guard is made is among the roots; these say how the
	// name of one that is made since begins (see nameKey).
	kept []keptNames
	// chosen are the folders of the backup schedule, as ids are: they count for
	// the tree checks also while no backup is in them.
	chosen [][]pathLink
	// unavailable, when set, refuses every path (see errGuardUnavailable).
	unavailable error
	// stat is os.Stat, except in tests that play a filesystem which treats
	// differently spelled names as the same entry.
	stat func(string) (os.FileInfo, error)
}

// pathLink is one existing ancestor-or-self of a path: where it is, its
// identity and the components of the original path beneath it. path is empty for
// an opened folder, which is only known by its identity.
type pathLink struct {
	path string
	info os.FileInfo
	rest []string
}

// keptNames is a folder in which entries whose names begin like one of
// beginnings are protected.
type keptNames struct {
	folder     os.FileInfo
	beginnings []string
}

// has reports whether the name of an entry begins like that.
func (k keptNames) has(name string) bool {
	return slices.ContainsFunc(k.beginnings, func(b string) bool { return strings.HasPrefix(nameKey(name), nameKey(b)) })
}

func newLocalGuard(paths ...string) localGuard { return newLocalGuardStat(os.Stat, paths...) }

func newLocalGuardStat(stat func(string) (os.FileInfo, error), paths ...string) localGuard {
	g := localGuard{fold: runtime.GOOS == "windows" || runtime.GOOS == "darwin", stat: stat}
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
		if chain := existingChainStat(root, g.stat); len(chain) > 0 {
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

// nameKey is a loose form of one path component: ASCII case is folded, and
// each run of other characters (with the letter a combining mark belongs to)
// becomes one placeholder. So the composed and decomposed forms of a name (é
// as one character, or e and an accent), which macOS and case-folding Linux
// directories treat as the same entry, have the same key. Different names can
// share a key too; that only ever refuses more.
func nameKey(name string) string {
	const other = utf8.RuneError
	out := make([]rune, 0, len(name))
	for _, r := range name {
		switch {
		case r == '\u212a': // the Kelvin sign is a K
			r = 'k'
		case r == '\u017f': // the long s folds to s
			r = 's'
		case r >= utf8.RuneSelf:
			if n := len(out); unicode.Is(unicode.M, r) && n > 0 && out[n-1] != other {
				out = out[:n-1] // the letter this mark belongs to
			}
			if n := len(out); n > 0 && out[n-1] == other {
				continue
			}
			r = other
		}
		out = append(out, unicode.ToLower(r))
	}
	return string(out)
}

// sameMissing covers what identities cannot: q and a are the same directory
// D, the protected root is D/a.rest, and part of it does not exist yet. It
// reports whether p = D/q.rest could be that root or lie inside it (or, with
// tree set, contain it) under another spelling of the missing names. Names
// that both exist are compared by identity, and a name that exists is not
// another spelling of one that does not.
func (g localGuard) sameMissing(q, a pathLink, tree bool) bool {
	n := min(len(q.rest), len(a.rest))
	if n == 0 || (n < len(a.rest) && !tree) {
		return false
	}
	diff := -1
	for i := range n {
		if q.rest[i] == a.rest[i] {
			continue
		}
		if nameKey(q.rest[i]) != nameKey(a.rest[i]) {
			return false
		}
		if diff < 0 {
			diff = i
		}
	}
	if diff < 0 {
		return true
	}
	base := q.path
	if base == "" {
		base = a.path // the same directory
	}
	qi, qerr := g.stat(filepath.Join(base, filepath.Join(q.rest[:diff+1]...)))
	ai, aerr := g.stat(filepath.Join(a.path, filepath.Join(a.rest[:diff+1]...)))
	if qerr == nil && aerr == nil {
		return os.SameFile(qi, ai)
	}
	return qerr != nil && aerr != nil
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
	for _, f := range forms {
		if g.matchesIdentity(f, tree) {
			return true
		}
	}
	return false
}

// matchesIdentity is the part of matches that compares file identities.
func (g localGuard) matchesIdentity(p string, tree bool) bool {
	return g.matchesLinks(existingChainStat(p, g.stat), tree)
}

// matchesLinks is matchesIdentity for what is already known of a path: some of
// its existing ancestors-or-self.
func (g localGuard) matchesLinks(chain []pathLink, tree bool) bool {
	for _, q := range chain {
		// p is, or lies beneath, an entry that is inside a protected root
		// under another name: a hard link or a bind mount.
		if g.protectsIdentity(q.info) {
			return true
		}
		for _, k := range g.kept {
			if len(q.rest) > 0 && k.has(q.rest[0]) && os.SameFile(q.info, k.folder) {
				return true
			}
		}
	}
	if tree {
		for _, folder := range g.chosen {
			for _, q := range chain {
				if slices.ContainsFunc(folder, func(a pathLink) bool { return g.sameEntry(q.info, a) && g.hasPrefix(a.rest, q.rest) }) {
					return true
				}
			}
		}
	}
	for _, rootChain := range g.ids {
		for _, q := range chain {
			for _, a := range rootChain {
				if !g.sameEntry(q.info, a) {
					continue
				}
				// q and a are the same directory entry D: p = D/q.rest and the
				// root = D/a.rest.
				if g.hasPrefix(q.rest, a.rest) || (tree && g.hasPrefix(a.rest, q.rest)) || g.sameMissing(q, a, tree) {
					return true
				}
			}
		}
	}
	return false
}

// sameEntry reports whether info is of the entry that a was when the guard was
// made, and a still is that one. The controller replaces and removes files all the
// time (the folder a backup is made in, for one), and the inode number can be given
// to an unrelated new entry at once: that is not a, though its number is the one
// noted. identitySet.has confirms a match in the same way.
func (g localGuard) sameEntry(info os.FileInfo, a pathLink) bool {
	return os.SameFile(info, a.info) && g.unchanged(a)
}

// unchanged reports whether a is still where it was when the guard was made. One
// that can't be looked at counts as unchanged, so that nothing is let through for it.
func (g localGuard) unchanged(a pathLink) bool {
	now, err := g.stat(a.path)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	return os.SameFile(now, a.info)
}

// maxGuardPathBytes and maxGuardComponents bound the paths the guard checks:
// it looks at every ancestor of a path, so an absurdly long one would keep it
// busy. They are above what Linux, macOS and Windows accept in one path.
// Anything past them is refused, never let through unchecked.
const (
	maxGuardPathBytes  = 100_000
	maxGuardComponents = 4096
)

func guardPathTooLong(p string) bool {
	return len(p) > maxGuardPathBytes || strings.Count(p, string(filepath.Separator)) > maxGuardComponents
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
	if guardPathTooLong(p) {
		return errPathTooLong
	}
	if g.matches(p, false) {
		return errProtectedPath
	}
	return nil
}

// checkTree is check plus a refusal when p contains a protected root (is an
// ancestor of it or equal to it). Use it for every operation that acts on a
// whole tree: copy, move, rename, delete, archive members and the target of a
// merge. chmod uses it too: the mode of a directory above a protected location
// decides who can reach or replace it.
func (g localGuard) checkTree(p string) error {
	if g.unavailable != nil {
		return g.unavailable
	}
	if len(g.roots) == 0 {
		return nil
	}
	if guardPathTooLong(p) {
		return errPathTooLong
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
func existingChain(p string) []pathLink { return existingChainStat(p, os.Stat) }

func existingChainStat(p string, stat func(string) (os.FileInfo, error)) []pathLink {
	p = filepath.Clean(p)
	var below []string // components under cur, innermost last-in
	var out []pathLink
	cur := p
	for {
		// codeql[go/path-injection] read-only stat performed by the protected-path guard itself to decide whether to refuse the request
		if info, err := stat(cur); err == nil { // #nosec G703 -- read-only stat by the protected-path guard itself, to decide whether to refuse the request
			rest := make([]string, len(below))
			for j := range below {
				rest[j] = below[len(below)-1-j]
			}
			out = append(out, pathLink{path: cur, info: info, rest: rest})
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
// "<symlink-to-config>/new.txt" is attributed to where it would really land. A
// link whose target does not exist yet is followed as well: a write through it
// creates that target.
func resolveExistingPrefix(p string) string {
	p = filepath.Clean(p)
	var tail []string
	links := 0
	cur := p
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
		// codeql[go/path-injection] read-only readlink performed by the protected-path guard itself to decide whether to refuse the request
		if target, err := os.Readlink(cur); err == nil { // #nosec G703 -- read-only readlink by the protected-path guard itself
			if links++; links > maxGuardLinks {
				return "" // a loop: nothing can be opened through it
			}
			cur = linkTarget(cur, target)
			continue
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// maxGuardLinks bounds how many dangling links resolveExistingPrefix follows,
// as the kernel does for one path.
const maxGuardLinks = 40

// linkTarget is where the symlink at link, reading target, points. Every part
// of it that exists is resolved as the walk goes, so a ".." after a link goes
// up from where that link leads.
func linkTarget(link, target string) string {
	vol := filepath.VolumeName(target)
	cur := vol + string(filepath.Separator)
	if !filepath.IsAbs(target) {
		cur = filepath.Dir(link)
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			cur = real
		}
	}
	for _, name := range strings.Split(filepath.FromSlash(target[len(vol):]), string(filepath.Separator)) {
		switch name {
		case "", ".":
		case "..":
			cur = filepath.Dir(cur)
		default:
			cur = filepath.Join(cur, name)
			if real, err := filepath.EvalSymlinks(cur); err == nil {
				cur = real
			}
		}
	}
	return cur
}

// guardTTL bounds how long a protected-path snapshot is reused. It only
// collapses bursts of requests (a pane repaint lists several directories);
// server key paths are re-read from the server records after it expires.
const guardTTL = time.Second

// pathGuard returns the current protected-path guard: the controller's config dir
// and the backups of it, plus every key, known-hosts, data and log location the controller is
// configured to use, including each managed server's SSH key.
func (s *Server) pathGuard() localGuard {
	if s.app == nil {
		return localGuard{}
	}
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	// A new schedule or backup counts at once: a folder that is kept the same is
	// copied right after a change in it.
	list, _ := os.Stat(core.BackupsPath(s.app.ConfigDir))
	// So does a restore, which puts another folder in the place of the config dir.
	dir, _ := os.Stat(s.app.ConfigDir)
	if !s.guardAt.IsZero() && time.Since(s.guardAt) < guardTTL && sameList(list, s.guardList) && samePlace(dir, s.guardDir) {
		return s.guardSnap
	}
	if !samePlace(dir, s.guardDir) {
		s.guardIDs = nil
	}
	s.guardList, s.guardDir = list, dir
	g := s.newGuard(true)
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

// samePlace reports whether two looks at a folder, nil without one, found the same.
func samePlace(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == b
	}
	return os.SameFile(a, b)
}

// sameList reports whether two looks at the list of backups, nil without one, found
// the same.
func sameList(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == b
	}
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}

// newGuard makes a guard for what is protected now. Without backups it lets
// these through, for what is about them. Caller holds guardMu.
func (s *Server) newGuard(backups bool) localGuard {
	paths, unavailable := s.protectedPaths()
	places, err := s.copiesOfConfig(backups)
	g := newLocalGuard(append(paths, places.Paths...)...)
	for folder, beginnings := range places.Beginnings {
		if info, err := os.Stat(folder); err == nil {
			g.kept = append(g.kept, keptNames{info, beginnings})
		}
	}
	for _, folder := range places.Chosen {
		if resolved := resolveExistingPrefix(folder); resolved != "" { // as with the roots
			g.chosen = append(g.chosen, existingChainStat(resolved, g.stat))
		}
	}
	if g.unavailable = unavailable; unavailable == nil {
		g.unavailable = err
	}
	return g
}

// copiesOfConfig returns where copies of the config dir are that have the same
// keys and secrets: what a restore has put aside and, with backups, those. When
// the list of these cannot be read, it is as with a server record (see
// protectedPaths): the last list stays protected, or everything is refused.
func (s *Server) copiesOfConfig(backups bool) (core.KeptPlaces, error) {
	places := core.RestorePlaces(s.app.ConfigDir)
	others := []string{}
	if !s.ownPathsOnly {
		others = otherConfigDirs()
	}
	for _, dir := range others {
		places.Join(core.RestorePlaces(dir))
	}
	if !backups {
		return places, nil
	}
	for _, dir := range others { // of these, as many as can be found
		theirs, _ := core.BackupPlaces(dir)
		places.Join(theirs)
	}
	own, err := core.BackupPlaces(s.app.ConfigDir)
	if err == nil {
		s.backupPlaces, s.backupPlacesLoaded = own, true
	} else if own.Join(s.backupPlaces); s.backupPlacesLoaded {
		err = nil
	}
	places.Join(own)
	if err != nil {
		err = fmt.Errorf("%w (%v); restore or remove that file, then retry", errBackupsUnknown, err)
	}
	return places, err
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
// Server loaded stays protected, and if there never was one (a fresh process) the returned error makes the guard refuse everything.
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
	if !s.ownPathsOnly {
		paths = append(paths, otherConfigDirs()...)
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

// otherConfigDirs lists the config directories a fleet command started without
// --config-dir looks at (core.ResolveConfigDir): the native and legacy
// defaults and the one it would use now. When this controller runs from
// another directory they still matter: the native one holds the
// .active-config locator that decides which controller later commands load,
// and a former config dir still holds its keys.
func otherConfigDirs() []string {
	dirs := []string{core.DefaultConfigDir(""), core.ResolveConfigDir("")}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, ".cenvero-fleet"))
	}
	return dirs
}

// PathGuard is the Local source's protected-location guard for callers outside
// the web UI: the CLI refuses a scoped RBAC token the same locations, which are
// the controller's config directory, the backups of it, and any key,
// known-hosts, data, log or database location.
type PathGuard struct{ all, own *Server }

// NewPathGuard returns the guard for a controller. It can be used for long: it
// looks again at what is protected.
func NewPathGuard(app *core.App) *PathGuard {
	return &PathGuard{all: &Server{app: app}, own: &Server{app: app, ownPathsOnly: true}}
}

// Check returns an error when p is, lies inside, resolves into or, with tree
// set, contains a protected location.
//
// A tree that contains the home folder is not refused for the default config
// directories in it alone: the CLI refuses every such tree itself, and names
// the home folder as the reason.
func (g *PathGuard) Check(p string, tree bool) error {
	abs, err := filepath.Abs(p)
	if err != nil {
		return err
	}
	if !tree {
		return g.all.pathGuard().check(abs)
	}
	s := g.all
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rel, err := filepath.Rel(abs, home); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			s = g.own
		}
	}
	return s.pathGuard().checkTree(abs)
}

// CheckOpened is Check for the entry name of an open folder, or the folder
// itself when name is empty, by what they are and not by a path.
func (g *PathGuard) CheckOpened(dir *os.Root, name string) error {
	return g.all.pathGuard().checkOpened(dir, name, false)
}

// CheckFile refuses an open file that is a protected one under another name.
func (g *PathGuard) CheckFile(info os.FileInfo) error { return g.all.pathGuard().checkFile(info) }

// CheckBackupPath is PathGuard.Check for a folder that backups go into: these are
// not in the way, but everything else of the controller's is.
func CheckBackupPath(app *core.App, p string) error {
	abs, err := filepath.Abs(p)
	if err != nil {
		return err
	}
	_, err = (&Server{app: app}).LocalBackupPath(abs)
	return err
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
// archive output, extraction target): the raw path must be non-empty
// and free of "." and ".." components before it is cleaned.
func (s *Server) cleanLocalWrite(p string) (string, error) {
	if err := validateLocalMutationPath(p); err != nil {
		return "", err
	}
	return s.cleanLocal(p)
}

// cleanLocalTree is cleanLocalWrite for operations that act on a whole tree
// (copy, move, rename, delete, duplicate) and for chmod: it also refuses a
// path that contains a protected location.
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
//
// Either way the audit log gets the archive's own path, and an extraction that
// fails is recorded too: it can leave members in place.
//
// Both the archive and its folder are held open: what is read, and where the
// members go, does not depend on what their paths lead to later.
func (s *Server) extractLocalGuarded(archive string) error {
	g := s.pathGuard()
	// A FIFO or device named like an archive would block the extractor's
	// open; refuse anything that is not a regular file up front.
	f, _, err := s.openLocalRegular(archive, true)
	if err != nil {
		return err
	}
	defer f.Close()
	destDir := filepath.Dir(archive)
	dest, _, err := s.openLocalTarget(archive, false, false)
	if err != nil {
		s.auditLocal("file.extract", archive, err)
		return err
	}
	defer dest.Close()
	err = g.checkTree(destDir)
	if err == nil {
		err = g.checkOpened(dest, "", true)
	}
	if err == nil {
		err := s.app.ExtractLocalArchive(f, archive, dest) // records a success itself
		if err != nil {
			s.auditLocal("file.extract", archive, err)
		}
		return err
	} else if !errors.Is(err, errContainsProtected) {
		return err
	}
	err = s.extractLocalStaged(g, f, archive, dest)
	s.auditLocal("file.extract", fmt.Sprintf("%s -> %s, extracted privately and every member checked because the folder contains protected controller files", archive, destDir), err)
	return err
}

// extractLocalStaged is extractLocalGuarded's path for a destination that
// contains a protected location. f is the opened archive and dest its folder.
func (s *Server) extractLocalStaged(g localGuard, f *os.File, archive string, dest *os.Root) error {
	destDir := filepath.Dir(archive)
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
	if err := copyArchiveForStaging(f, staged); err != nil {
		return err
	}
	// core records the archive path it is given. This one is a private copy
	// that is about to be deleted, so it is recorded in a log that goes with it
	// and the caller records the real archive.
	stagedApp := &core.App{ConfigDir: s.app.ConfigDir, Config: s.app.Config, AuditLog: logs.NewAuditLog(filepath.Join(stage, "audit.log"))}
	if err := stagedApp.ExtractArchive("", staged); err != nil {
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
	from, err := os.OpenRoot(members)
	if err != nil {
		return err
	}
	defer from.Close()
	// Checked again as it goes: a folder on the way can have been replaced
	// since the walk above.
	if err := core.CopyLocalTreeIn(from, dest, nil, g.entryCheck(false)); err != nil {
		return fmt.Errorf("extraction stopped part way, some files may already be in place: %w", err)
	}
	return nil
}

// copyArchiveForStaging copies the archive into the private staging dir.
func copyArchiveForStaging(in io.Reader, dst string) error {
	// codeql[go/path-injection] generated Base() name inside a freshly created private 0700 staging directory
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304,G703 -- generated name inside a private 0700 staging dir
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if from, ok := in.(*os.File); ok {
		fsx.CarryMark(from, out) // so that the members get it, too
	}
	return out.Close()
}

// localOpenHook, when set by a test, runs after a Local path was approved and
// right before it (or its folder, for a change) is opened: the window in which
// the filesystem can change.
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
