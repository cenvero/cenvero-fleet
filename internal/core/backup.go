// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/store"
)

// BackupOptions controls how the config-dir backup is created.
type BackupOptions struct {
	// OutputPath is where the .tar.gz will be written.
	// If empty, a timestamped file is placed in the current directory.
	OutputPath string

	// SQLiteStores allows an already-open App to provide its live stores. Any
	// missing workload is opened for the duration of the backup. This keeps the
	// public Backup entrypoint useful while ensuring all three SQLite workloads
	// are snapshotted through SQLite rather than copied behind its WAL.
	SQLiteStores map[store.Workload]*store.Store
}

// BackupResult describes a completed backup.
type BackupResult struct {
	OutputPath string    `json:"output_path"`
	ConfigDir  string    `json:"config_dir"`
	FilesCount int       `json:"files_count"`
	SizeBytes  int64     `json:"size_bytes"`
	CreatedAt  time.Time `json:"created_at"`
	// ExternalDatabases lists each SQLite database configured outside the
	// config directory as "<configured path> -> <archive name>": its
	// snapshot is archived under external-databases/.
	ExternalDatabases []string `json:"external_databases,omitempty"`
}

// skipBackupPattern returns true for files that should never be included in a
// backup — temp files, lock files, SQLite journals/sidecars, the background
// helper's copy of the fleet binary (Windows), and a running console's launch
// key, which is only good while that console runs.
func skipBackupPattern(name string) bool {
	base := filepath.Base(name)
	switch {
	case strings.HasPrefix(base, helperCopyPrefix),
		strings.HasPrefix(base, ".helper-copy-"),
		base == consoleKeyFile:
		return true
	case strings.HasSuffix(base, ".new"),
		strings.HasSuffix(base, ".tmp"),
		strings.HasSuffix(base, ".lock"),
		strings.HasSuffix(base, "-journal"),
		strings.HasSuffix(base, "-wal"),
		strings.HasSuffix(base, "-shm"),
		strings.HasPrefix(base, ".authorized_keys."),
		strings.HasPrefix(base, ".config."): // config.toml temp files and `config edit` drafts
		return true
	}
	return false
}

// skipBackupDir reports whether a folder below the config directory stays out
// of a backup: what `fleet ansible` keeps only while a run is going on (which
// can hold passwords, and disappears any moment), and the Python environment
// `fleet ansible install` made, which works only where it is. So do what `fleet
// run` keeps while it runs, the former files of servers, and the copies of what
// waits for an approval, which are large and are gone soon.
func skipBackupDir(name string) bool {
	if rest, ok := strings.CutPrefix(name, "data/playbooks/runs/"); ok {
		return path.Base(rest) == "former" || path.Base(rest) == "requested"
	}
	rest, ok := strings.CutPrefix(name, "data/ansible/")
	if !ok {
		return false
	}
	return rest == "live" || strings.HasPrefix(rest, "env-") ||
		strings.HasPrefix(rest, "runs/") && (path.Base(rest) == "requested" || strings.HasPrefix(path.Base(rest), "project-"))
}

// journalOfCopied reports whether path is the SQLite write-ahead log or
// rollback journal of a database that was archived as it is. Such a database is
// not one that config.toml names (those get a snapshot): for example the one
// that came along when the directory was moved and config.toml still names the
// old place. What is only in its journal would be lost without it. The database
// comes first in a directory, as its name is a prefix of the journal's.
func journalOfCopied(path string, info os.FileInfo, copied map[string]bool) bool {
	for _, suffix := range []string{"-wal", "-journal"} {
		if base, found := strings.CutSuffix(path, suffix); found {
			return info.Size() > 0 && copied[base]
		}
	}
	return false
}

// externalDatabaseDir is the archive directory that holds the snapshot of a
// SQLite database configured outside the config directory. Restore extracts
// it like any other directory and never writes outside the config directory,
// so such a database is copied back to its configured path by the operator.
const externalDatabaseDir = "external-databases"

// backupBeforeCopy, when set, runs after a config entry has been opened and
// before it is read. Tests use it to change a file in the middle of a backup.
var backupBeforeCopy func(rel string)

// Backup creates a gzipped tar archive of the entire config directory. SQLite
// files are first copied with SQLite's online VACUUM INTO mechanism, which
// produces a consistent standalone database even when committed pages exist
// only in WAL. The controller keys and secrets.json are copied together under
// the secret store's lock, and every other file is copied to private staging
// before it is archived, so a file that grows or shrinks while it is read is
// archived as it was read. The archive is held to the limits RestoreBackup
// enforces, so a backup that completes can be restored. The final archive is
// created owner-only, exclusively, and without following a symlink at the
// output path.
func Backup(configDir string, opts BackupOptions) (BackupResult, error) {
	return backupWithLimits(configDir, opts, defaultRestoreLimits())
}

func backupWithLimits(configDir string, opts BackupOptions, limits restoreLimits) (result BackupResult, retErr error) {
	configDir = filepath.Clean(configDir)
	now := time.Now().UTC()
	outputPath := opts.OutputPath
	if outputPath == "" {
		outputPath = fmt.Sprintf("fleet-backup-%s.tar.gz", now.Format("20060102-150405"))
	}
	absOutputPath, err := filepath.Abs(outputPath)
	if err != nil {
		return BackupResult{}, fmt.Errorf("resolve backup output path: %w", err)
	}

	// O_EXCL refuses all existing targets (including symlinks), while
	// O_NOFOLLOW closes the final-component symlink race on supported systems.
	f, err := os.OpenFile(outputPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, 0o600) // #nosec G304 -- operator-selected backup destination
	if err != nil {
		return BackupResult{}, fmt.Errorf("create backup file exclusively: %w", err)
	}
	keepOutput := false
	defer func() {
		_ = f.Close()
		if !keepOutput {
			_ = os.Remove(outputPath)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return BackupResult{}, fmt.Errorf("secure backup file: %w", err)
	}

	stage, err := os.MkdirTemp("", "fleet-backup-*")
	if err != nil {
		return BackupResult{}, fmt.Errorf("create backup staging directory: %w", err)
	}
	defer os.RemoveAll(stage)
	if err := os.Chmod(stage, 0o700); err != nil { // #nosec G302 -- directory is private but requires the owner execute bit for traversal
		return BackupResult{}, fmt.Errorf("secure backup staging directory: %w", err)
	}

	snapshots, err := prepareSQLiteSnapshots(context.Background(), configDir, opts.SQLiteStores, filepath.Join(stage, "sqlite"))
	if err != nil {
		return BackupResult{}, err
	}

	sourceRoot, err := openVerifiedLocalDir(configDir, 0o700)
	if err != nil {
		return BackupResult{}, fmt.Errorf("open config directory for backup: %w", err)
	}
	defer sourceRoot.Close()

	isOutput := func(path string) bool {
		absPath, err := filepath.Abs(path)
		return err == nil && filepath.Clean(absPath) == filepath.Clean(absOutputPath)
	}
	keyMaterial, err := stageKeyMaterial(configDir, sourceRoot, filepath.Join(stage, "keys"), limits.fileSize, isOutput)
	if err != nil {
		return BackupResult{}, err
	}
	staged := make(map[string]struct{}, len(keyMaterial))
	for _, entry := range keyMaterial {
		staged[entry.name] = struct{}{}
	}
	spool := filepath.Join(stage, "spool")
	// Plain files under external-databases/ (left by an earlier restore) are
	// archived after the walk, once the fresh external snapshots are in.
	type walkedFile struct {
		rel  string
		info os.FileInfo
	}
	var deferred []walkedFile
	// copied holds the files archived as they are, for the journals next to
	// them.
	copied := map[string]bool{}

	gz := gzip.NewWriter(f)
	stream := &tarByteCounter{w: gz}
	tw := tar.NewWriter(stream)
	archive := &backupArchive{tw: tw, stream: stream, limits: limits, names: map[string]struct{}{}}

	walkErr := func() error {
		for _, entry := range keyMaterial {
			if entry.dir {
				if err := archive.addDir(entry.name, entry.mode, entry.modTime); err != nil {
					return err
				}
				continue
			}
			if err := archive.addFile(entry.name, entry.mode, entry.modTime, entry.path); err != nil {
				return err
			}
		}
		return filepath.Walk(configDir, func(path string, info os.FileInfo, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(configDir, path)
			if err != nil {
				return err
			}
			if isOutput(path) {
				return nil
			}
			archiveName := filepath.ToSlash(rel)
			if archiveName == "." {
				return nil
			}
			if _, done := staged[archiveName]; done {
				// Already archived from the key-material copy.
				if info.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if info.IsDir() {
				if skipBackupDir(archiveName) {
					return filepath.SkipDir
				}
				return archive.addDir(archiveName, info.Mode().Perm(), info.ModTime())
			}
			// filepath.Walk uses lstat semantics. Skipping every non-regular entry
			// means backup never follows config-tree symlinks, sockets, or devices.
			if !info.Mode().IsRegular() {
				return nil
			}
			// A configured SQLite database is recognised by file identity, so
			// a path spelled differently in config.toml (relative, through a
			// symlink, or left over from a moved directory) still gets its
			// consistent snapshot rather than a raw copy behind its WAL.
			for _, snapshot := range snapshots {
				if !snapshot.used && os.SameFile(info, snapshot.source) {
					snapshot.used = true
					return archive.addFile(archiveName, info.Mode().Perm(), info.ModTime(), snapshot.path)
				}
			}
			if skipBackupPattern(path) && !journalOfCopied(path, info, copied) {
				return nil
			}
			if strings.HasPrefix(archiveName, externalDatabaseDir+"/") {
				deferred = append(deferred, walkedFile{rel: rel, info: info})
				return nil
			}
			opened, err := spoolConfigFile(sourceRoot, rel, info, spool, limits.fileSize)
			if err != nil {
				return err
			}
			copied[path] = true
			return archive.addFile(archiveName, opened.Mode().Perm(), opened.ModTime(), spool)
		})
	}()
	var external []string
	if walkErr == nil {
		// A configured database the walk never reached lives outside the
		// config directory. Archive its snapshot rather than drop it.
		for _, snapshot := range snapshots {
			if snapshot.used {
				continue
			}
			if !archive.has(externalDatabaseDir) {
				if walkErr = archive.addDir(externalDatabaseDir, 0o700, now); walkErr != nil {
					break
				}
			}
			name := externalDatabaseDir + "/" + string(snapshot.workload) + ".db"
			if walkErr = archive.addFile(name, 0o600, snapshot.source.ModTime(), snapshot.path); walkErr != nil {
				break
			}
			external = append(external, snapshot.sourcePath+" -> "+name)
		}
	}
	if walkErr == nil {
		for _, file := range deferred {
			name := filepath.ToSlash(file.rel)
			if archive.has(name) {
				// An earlier restore's copy, superseded by the snapshot of
				// the database it was taken from.
				continue
			}
			opened, err := spoolConfigFile(sourceRoot, file.rel, file.info, spool, limits.fileSize)
			if err == nil {
				err = archive.addFile(name, opened.Mode().Perm(), opened.ModTime(), spool)
			}
			if err != nil {
				walkErr = err
				break
			}
		}
	}
	if walkErr != nil {
		_ = tw.Close()
		_ = gz.Close()
		return BackupResult{}, fmt.Errorf("walk config directory: %w", walkErr)
	}
	if err := tw.Close(); err != nil {
		_ = gz.Close()
		return BackupResult{}, fmt.Errorf("finalize tar: %w", err)
	}
	if err := archive.checkStream(); err != nil {
		_ = gz.Close()
		return BackupResult{}, err
	}
	if err := gz.Close(); err != nil {
		return BackupResult{}, fmt.Errorf("finalize gzip: %w", err)
	}
	if err := f.Sync(); err != nil {
		return BackupResult{}, fmt.Errorf("sync backup file: %w", err)
	}
	if err := f.Close(); err != nil {
		return BackupResult{}, fmt.Errorf("close backup file: %w", err)
	}
	if err := syncDirectory(filepath.Dir(absOutputPath)); err != nil {
		return BackupResult{}, fmt.Errorf("sync backup output directory: %w", err)
	}
	stat, err := os.Stat(outputPath)
	if err != nil {
		return BackupResult{}, fmt.Errorf("stat backup file: %w", err)
	}
	keepOutput = true
	return BackupResult{
		OutputPath:        absOutputPath,
		ConfigDir:         configDir,
		FilesCount:        archive.files,
		SizeBytes:         stat.Size(),
		CreatedAt:         now,
		ExternalDatabases: external,
	}, nil
}

// tarByteCounter counts the uncompressed tar bytes written.
type tarByteCounter struct {
	w io.Writer
	n int64
}

func (c *tarByteCounter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// backupArchive writes members and holds the archive to the limits restore
// enforces: member count (directories included), per-file and total size,
// names restore accepts, no duplicates, and the tar stream budget.
type backupArchive struct {
	tw      *tar.Writer
	stream  *tarByteCounter
	limits  restoreLimits
	names   map[string]struct{}
	members int
	total   int64
	files   int
}

// has reports whether name is already in the archive.
func (a *backupArchive) has(name string) bool {
	_, ok := a.names[path.Clean(name)]
	return ok
}

func (a *backupArchive) claim(name string, size int64) error {
	clean, err := safeRestoreMemberName(name)
	if err != nil {
		return fmt.Errorf("%w; restore would refuse it, so rename or remove it", err)
	}
	if _, duplicate := a.names[clean]; duplicate {
		return fmt.Errorf("backup would contain %q twice", clean)
	}
	a.names[clean] = struct{}{}
	a.members++
	if a.members > a.limits.members {
		return fmt.Errorf("the config directory holds more than %d entries, which restore refuses; remove old logs or backups from it", a.limits.members)
	}
	if size > a.limits.fileSize {
		return fmt.Errorf("%s is %d bytes, more than the %d bytes restore accepts for one file; move it out of the config directory", name, size, a.limits.fileSize)
	}
	if size > a.limits.totalSize-a.total {
		return fmt.Errorf("the config directory holds more than %d bytes, which restore refuses; remove old logs or backups from it", a.limits.totalSize)
	}
	a.total += size
	return nil
}

func (a *backupArchive) checkStream() error {
	if a.stream.n > archiveStreamBudget(a.total, a.members) {
		return fmt.Errorf("backup tar stream is %d bytes, more than restore accepts for %d members", a.stream.n, a.members)
	}
	return nil
}

func (a *backupArchive) addDir(name string, mode os.FileMode, modTime time.Time) error {
	if err := a.claim(name, 0); err != nil {
		return err
	}
	if err := a.tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeDir,
		Name:     name + "/",
		Mode:     int64(mode.Perm()),
		ModTime:  modTime,
	}); err != nil {
		return err
	}
	return a.checkStream()
}

// addFile archives the private, already-staged copy at path under name. The
// header size is taken from that copy, which nothing else writes.
func (a *backupArchive) addFile(name string, mode os.FileMode, modTime time.Time, path string) error {
	src, err := os.Open(path) // #nosec G304 -- owner-only copy in private backup staging
	if err != nil {
		return fmt.Errorf("open staged copy of %s: %w", name, err)
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return fmt.Errorf("stat staged copy of %s: %w", name, err)
	}
	if err := a.claim(name, info.Size()); err != nil {
		return err
	}
	if err := a.tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     name,
		Mode:     int64(mode.Perm()),
		Size:     info.Size(),
		ModTime:  modTime,
	}); err != nil {
		return err
	}
	if _, err := io.Copy(a.tw, src); err != nil {
		return err
	}
	a.files++
	return a.checkStream()
}

// spoolConfigFile copies the config entry rel, which the walk saw as walked,
// to spoolPath and returns the opened file's info. It reads at most one byte
// more than limit, and fails if there was more.
func spoolConfigFile(root *os.Root, rel string, walked os.FileInfo, spoolPath string, limit int64) (os.FileInfo, error) {
	fsx.PinIdentity(walked)
	src, err := fsx.Patiently(func() (*os.File, error) { return root.OpenFile(rel, os.O_RDONLY|oNoFollow, 0) })
	if err != nil {
		return nil, fmt.Errorf("open config entry %q: %w", rel, err)
	}
	defer src.Close()
	opened, err := src.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(walked, opened) {
		return nil, fmt.Errorf("config entry %q changed while opening", rel)
	}
	if backupBeforeCopy != nil {
		backupBeforeCopy(rel)
	}
	dst, err := os.OpenFile(spoolPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|oNoFollow, 0o600) // #nosec G304 -- fixed file in private backup staging
	if err != nil {
		return nil, fmt.Errorf("stage config entry %q: %w", rel, err)
	}
	n, copyErr := io.Copy(dst, io.LimitReader(src, limit+1))
	closeErr := dst.Close()
	if copyErr != nil {
		return nil, fmt.Errorf("read config entry %q: %w", rel, copyErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("stage config entry %q: %w", rel, closeErr)
	}
	if n > limit {
		return nil, fmt.Errorf("%s is more than the %d bytes restore accepts for one file; move it out of the config directory", filepath.ToSlash(rel), limit)
	}
	return opened, nil
}

// withKeyMaterialLock runs fn holding the lock every secrets.json write takes
// (SecretStore.withWriteLock, which Rekey also takes). Backup reads keys/ and
// secrets.json under it, so it never pairs a key set with secrets re-sealed
// under a different one while a rekey is in progress. A key rotation that
// holds this lock from promoting the new key until the rekey is done makes
// that guarantee cover the whole rotation.
func withKeyMaterialLock(configDir string, fn func() error) error {
	return withAdvisoryFileLock(SecretsPath(configDir)+".lock", fn)
}

// stagedEntry is a config entry copied to private staging ahead of the walk.
type stagedEntry struct {
	name    string // archive name
	dir     bool
	mode    os.FileMode
	modTime time.Time
	path    string // staged copy, for a file
}

// stageKeyMaterial copies keys/ (recursively) and secrets.json into stage in
// one step, under withKeyMaterialLock, so the archive holds a key set and the
// secrets sealed under it. The walk skips these entries.
func stageKeyMaterial(configDir string, root *os.Root, stage string, limit int64, skip func(string) bool) ([]stagedEntry, error) {
	keysDir := filepath.Join(configDir, "keys")
	secretsPath := SecretsPath(configDir)
	hasKeys, hasSecrets := false, false
	if info, err := os.Lstat(keysDir); err == nil {
		hasKeys = info.IsDir()
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("inspect %s: %w", keysDir, err)
	}
	if info, err := os.Lstat(secretsPath); err == nil {
		hasSecrets = info.Mode().IsRegular()
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("inspect %s: %w", secretsPath, err)
	}
	if !hasKeys && !hasSecrets {
		return nil, nil
	}
	if err := os.Mkdir(stage, 0o700); err != nil {
		return nil, fmt.Errorf("create key staging directory: %w", err)
	}
	var entries []stagedEntry
	err := withKeyMaterialLock(configDir, func() error {
		copied := 0
		stageFile := func(rel string, info os.FileInfo) error {
			copied++
			dst := filepath.Join(stage, strconv.Itoa(copied))
			opened, err := spoolConfigFile(root, rel, info, dst, limit)
			if err != nil {
				return err
			}
			entries = append(entries, stagedEntry{name: filepath.ToSlash(rel), mode: opened.Mode().Perm(), modTime: opened.ModTime(), path: dst})
			return nil
		}
		if hasKeys {
			if err := filepath.Walk(keysDir, func(path string, info os.FileInfo, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				rel, err := filepath.Rel(configDir, path)
				if err != nil {
					return err
				}
				if skip(path) {
					return nil
				}
				if info.IsDir() {
					entries = append(entries, stagedEntry{name: filepath.ToSlash(rel), dir: true, mode: info.Mode().Perm(), modTime: info.ModTime()})
					return nil
				}
				if !info.Mode().IsRegular() || skipBackupPattern(path) {
					return nil
				}
				return stageFile(rel, info)
			}); err != nil {
				return err
			}
		}
		if hasSecrets && !skip(secretsPath) {
			info, err := os.Lstat(secretsPath)
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if info.Mode().IsRegular() {
				return stageFile(filepath.Base(secretsPath), info)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("copy controller keys and secrets: %w", err)
	}
	return entries, nil
}

// sqliteSnapshot is a consistent copy of one configured SQLite database.
type sqliteSnapshot struct {
	workload   store.Workload
	sourcePath string      // absolute configured path
	source     os.FileInfo // the configured database file
	path       string      // the snapshot, in private staging
	used       bool        // archived in place of the walked file
}

func prepareSQLiteSnapshots(ctx context.Context, configDir string, supplied map[store.Workload]*store.Store, stage string) ([]*sqliteSnapshot, error) {
	cfgPath := ConfigPath(configDir)
	if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("inspect config for backup: %w", err)
	}
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		return nil, fmt.Errorf("load config for backup: %w", err)
	}
	if cfg.Database.Backend != store.BackendSQLite {
		return nil, nil
	}
	if err := os.Mkdir(stage, 0o700); err != nil {
		return nil, fmt.Errorf("create sqlite backup staging directory: %w", err)
	}

	workloads := []store.Workload{store.WorkloadState, store.WorkloadMetrics, store.WorkloadEvents}
	seen := make(map[string]struct{}, len(workloads))
	snapshots := make([]*sqliteSnapshot, 0, len(workloads))
	opened := make([]*store.Store, 0, len(workloads))
	defer func() {
		for _, st := range opened {
			_ = st.Close()
		}
	}()
	for _, workload := range workloads {
		sourcePath, err := filepath.Abs(cfg.Database.PathFor(workload))
		if err != nil {
			return nil, fmt.Errorf("resolve %s sqlite path: %w", workload, err)
		}
		sourcePath = filepath.Clean(sourcePath)
		if _, duplicate := seen[sourcePath]; duplicate {
			return nil, fmt.Errorf("sqlite workloads must use distinct database paths: %s", sourcePath)
		}
		seen[sourcePath] = struct{}{}
		// A database that does not exist holds nothing to back up; opening
		// it would create an empty one at the configured path.
		source, err := os.Stat(sourcePath)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect %s sqlite database: %w", workload, err)
		}
		st := supplied[workload]
		if st == nil {
			st, err = store.Open(cfg.Database, workload)
			if err != nil {
				return nil, fmt.Errorf("open %s store for backup: %w", workload, err)
			}
			opened = append(opened, st)
		}
		destination := filepath.Join(stage, string(workload)+".db")
		if err := st.SnapshotSQLite(ctx, destination); err != nil {
			return nil, fmt.Errorf("snapshot %s store: %w", workload, err)
		}
		snapshots = append(snapshots, &sqliteSnapshot{workload: workload, sourcePath: sourcePath, source: source, path: destination})
	}
	return snapshots, nil
}
