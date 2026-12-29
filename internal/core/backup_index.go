// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/version"
)

// Which backups were made and where they are, and the schedule by which the
// background helper makes more.

// BackupRecord is a backup Fleet has made.
type BackupRecord struct {
	File    string    `json:"file"`
	Created time.Time `json:"created"`
	Bytes   int64     `json:"bytes"`
	// Scheduled: nobody asked for it, so it may be deleted for a newer one.
	Scheduled bool `json:"scheduled,omitempty"`
	// Key is the keyMark of the key in it.
	Key string `json:"key,omitempty"`

	there bool
}

// BackupSchedule says how often a backup is made.
type BackupSchedule struct {
	// Every is "day", "week" or "" for never.
	Every string `json:"every"`
	// Keep is how many of these there are at most.
	Keep int `json:"keep,omitempty"`
	// Folder is where they go; "" is BackupFolder.
	Folder string `json:"folder,omitempty"`
	// Tried is when the last one was due, and Error why it was not made.
	Tried time.Time `json:"tried,omitzero"`
	Error string    `json:"error,omitempty"`
}

// BackupIndex is data/backups.json.
type BackupIndex struct {
	Backups  []BackupRecord `json:"backups"`
	Schedule BackupSchedule `json:"schedule"`
}

// DefaultBackupsKept is how many scheduled backups are kept when nobody says.
const DefaultBackupsKept = 7

// BackupsPath is the file with what Fleet knows about its backups.
func BackupsPath(configDir string) string { return filepath.Join(configDir, "data", "backups.json") }

// BackupFolder is where backups go when nobody says: beside the controller's
// folder, as those in it would be in the next one.
func BackupFolder(configDir string) string { return filepath.Clean(configDir) + "-backups" }

// ReadBackups returns the index, the newest backup first. Those whose file is
// not there are left out.
func ReadBackups(configDir string) (BackupIndex, error) {
	index, err := readBackupIndex(configDir)
	index.Backups = slices.DeleteFunc(index.Backups, func(b BackupRecord) bool { return !b.there })
	return index, err
}

func readBackupIndex(configDir string) (BackupIndex, error) {
	index := BackupIndex{}
	data, err := os.ReadFile(BackupsPath(configDir)) // #nosec G304 -- fixed file beneath the controller data directory
	if err == nil {
		err = json.Unmarshal(data, &index)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return BackupIndex{}, fmt.Errorf("read the list of backups: %w", err)
	}
	backups := []BackupRecord{}
	for _, b := range index.Backups {
		info, err := os.Lstat(b.File)
		if b.there = err == nil && info.Mode().IsRegular(); b.there {
			b.Bytes = info.Size()
		} else if _, err := os.Stat(filepath.Dir(b.File)); err == nil {
			continue // somebody has deleted it
		}
		// Without its folder it is on a disk that is not connected right now.
		backups = append(backups, b)
	}
	slices.SortStableFunc(backups, func(a, b BackupRecord) int { return b.Created.Compare(a.Created) })
	index.Backups = backups
	return index, nil
}

func changeBackups(configDir string, change func(*BackupIndex) error) error {
	return withAdvisoryFileLock(BackupsPath(configDir)+".lock", func() error {
		index, err := readBackupIndex(configDir)
		if err != nil {
			return err
		}
		if err := change(&index); err != nil {
			return err
		}
		data, err := json.MarshalIndent(index, "", "  ")
		if err != nil {
			return err
		}
		return fsx.WritePrivate(BackupsPath(configDir), data)
	})
}

// RecordBackup adds a backup to the list. Best effort: the file is there either
// way.
func RecordBackup(configDir string, result BackupResult, scheduled bool) BackupRecord {
	record := BackupRecord{File: result.OutputPath, Created: result.CreatedAt, Bytes: result.SizeBytes, Scheduled: scheduled, Key: keyMark(configDir)}
	_ = changeBackups(configDir, func(index *BackupIndex) error {
		index.Backups = append(slices.DeleteFunc(index.Backups, func(b BackupRecord) bool { return b.File == record.File }), record)
		return nil
	})
	return record
}

// keepBackupList adds the backups that the controller in from knows to the list of
// the one in to: the list in a backup lacks at least that backup itself. Best
// effort, like RecordBackup.
func keepBackupList(from, to string) {
	known, err := readBackupIndex(from)
	if err != nil || len(known.Backups) == 0 {
		return
	}
	_ = changeBackups(to, func(index *BackupIndex) error {
		for _, b := range known.Backups {
			if !slices.ContainsFunc(index.Backups, func(have BackupRecord) bool { return have.File == b.File }) {
				index.Backups = append(index.Backups, b)
			}
		}
		return nil
	})
}

// ErrNoBackup: the list does not have this file.
var ErrNoBackup = errors.New("there is no such backup any more")

// RemoveBackup deletes a backup that is on the list, and nothing else.
func (a *App) RemoveBackup(file string) error {
	err := changeBackups(a.ConfigDir, func(index *BackupIndex) error {
		i := slices.IndexFunc(index.Backups, func(b BackupRecord) bool { return b.File == file })
		if i < 0 {
			return ErrNoBackup
		}
		if !beginsLikeBackup(file) {
			return fmt.Errorf("%s does not look like a backup of Fleet, so it was not deleted; look at it, and delete it yourself if it can go", file)
		}
		if err := os.Remove(file); err != nil {
			return fmt.Errorf("delete the backup: %w", err)
		}
		index.Backups = slices.Delete(index.Backups, i, i+1)
		return nil
	})
	if err == nil {
		_ = a.Audit("backup.remove", file, "")
	}
	return err
}

// MakeBackup makes a backup in a folder, which it makes too when it is not there.
// A scheduled one does so only with Fleet's own: another may be on a disk that is
// not connected.
func (a *App) MakeBackup(folder string, scheduled bool) (BackupRecord, error) {
	if folder != "" && scheduled {
		if _, err := os.Stat(folder); err != nil {
			return BackupRecord{}, fmt.Errorf("the folder for backups is not there: %w", err)
		}
	} else if err := makeBackupFolder(cmp.Or(folder, BackupFolder(a.ConfigDir))); err != nil {
		return BackupRecord{}, err
	}
	folder = cmp.Or(folder, BackupFolder(a.ConfigDir))
	name := filepath.Join(folder, backupNameBeginning+time.Now().UTC().Format("20060102-150405"))
	result, err := a.backupTo(name+".tar.gz", scheduled)
	for i := 2; errors.Is(err, os.ErrExist) && i < 10; i++ { // two within a second
		result, err = a.backupTo(fmt.Sprintf("%s-%d.tar.gz", name, i), scheduled)
	}
	if err != nil {
		return BackupRecord{}, err
	}
	return BackupRecord{File: result.OutputPath, Created: result.CreatedAt, Bytes: result.SizeBytes, Scheduled: scheduled}, nil
}

func makeBackupFolder(folder string) error {
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return fmt.Errorf("make the folder for backups: %w", err)
	}
	return nil
}

// SetBackupSchedule changes when backups are made.
func (a *App) SetBackupSchedule(every string, keep int, folder string) error {
	if every != "" && every != "day" && every != "week" {
		return errors.New("a backup can be made every day, every week or not at all")
	}
	if keep < 1 || keep > 1000 {
		return errors.New("keep 1 to 1000 backups")
	}
	if every != "" && folder != "" {
		if err := makeBackupFolder(folder); err != nil {
			return err
		}
	}
	err := changeBackups(a.ConfigDir, func(index *BackupIndex) error {
		index.Schedule = BackupSchedule{Every: every, Keep: keep, Folder: folder, Tried: index.Schedule.Tried}
		return nil
	})
	if err == nil {
		_ = a.Audit("backup.schedule", "controller", fmt.Sprintf("every=%q keep=%d folder=%q", every, keep, folder))
	}
	return err
}

// Next is when the next backup is due, given those there are. ok is false when
// none is.
func (s BackupSchedule) Next(backups []BackupRecord) (at time.Time, ok bool) {
	after := 24 * time.Hour
	switch s.Every {
	case "day":
	case "week":
		after *= 7
	default:
		return time.Time{}, false
	}
	for _, b := range backups { // the newest one first
		if b.Scheduled {
			at = b.Created.Add(after)
			break
		}
	}
	if s.Error != "" { // it is tried again after an hour
		if again := s.Tried.Add(time.Hour); again.After(at) {
			at = again
		}
	}
	return at, true
}

// scheduledBackupDue reports whether the helper has a backup to make.
func scheduledBackupDue(configDir string, now time.Time) bool {
	index, err := ReadBackups(configDir)
	if err != nil {
		return true // the run reports it
	}
	at, ok := index.Schedule.Next(index.Backups)
	// After a change of the key one is made at once, unless that has just failed.
	if current, known := BackupHasCurrentKey(configDir); ok && known && !current && (index.Schedule.Error == "" || now.Sub(index.Schedule.Tried) > time.Hour) {
		return true
	}
	// One from the future is from before the clock was set back.
	return ok && (!now.Before(at) || at.Sub(now) > 8*24*time.Hour)
}

// helperBackup is the "backup" task of the background helper.
func helperBackup(ctx context.Context, app *App) error {
	index, err := ReadBackups(app.ConfigDir)
	if err != nil {
		return err
	}
	if !scheduledBackupDue(app.ConfigDir, time.Now()) {
		helperSay(ctx, "nothing due")
		return nil
	}
	record, err := app.MakeBackup(index.Schedule.Folder, true)
	saved := changeBackups(app.ConfigDir, func(index *BackupIndex) error {
		index.Schedule.Tried, index.Schedule.Error = time.Now().UTC(), ""
		if err != nil {
			index.Schedule.Error = truncateHelperText(err.Error())
			return nil
		}
		// The list came with a backup when the controller was restored from one, so
		// what it says is made by the schedule need not be. Such an entry is not
		// counted, and its file is left alone, now and later.
		for i := range index.Backups {
			if b := &index.Backups[i]; b.Scheduled && b.there && !madeBySchedule(b.File) {
				b.Scheduled = false
			}
		}
		kept := 0
		index.Backups = slices.DeleteFunc(index.Backups, func(b BackupRecord) bool {
			if !b.Scheduled || !b.there {
				return false
			}
			if kept++; kept <= max(index.Schedule.Keep, 1) {
				return false
			}
			return os.Remove(b.File) == nil
		})
		return nil
	})
	if err != nil {
		return fmt.Errorf("the backup could not be made: %w", err)
	}
	helperSay(ctx, "made %s", record.File)
	return saved
}

// scheduledName is what MakeBackup calls a backup.
var scheduledName = regexp.MustCompile(`^` + backupNameBeginning + `\d{8}-\d{6}(-\d)?\.tar\.gz$`)

// madeBySchedule reports whether a file is one that the helper may delete: it has
// the name of a scheduled backup and is a backup.
func madeBySchedule(file string) bool {
	return filepath.IsAbs(file) && scheduledName.MatchString(filepath.Base(file)) && beginsLikeBackup(file)
}

// backupMembers are the files and folders of a controller, one of which a backup
// begins with: the keys, as they are put in first, or what comes first by name.
var backupMembers = []string{"keys", "secrets.json", "alerts", "backups", "config.toml", "data", "logs", "servers", "templates", "tmp"}

// beginsLikeBackup looks at the beginning of a file only: a backup can be large,
// and one that is damaged further on may still be deleted.
func beginsLikeBackup(file string) bool {
	if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(file) // #nosec G304 -- a file on the list of backups; only its beginning is read
	if err != nil {
		return false
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return false
	}
	defer z.Close()
	header, err := tar.NewReader(io.LimitReader(z, 1<<20)).Next()
	if err != nil {
		return false
	}
	first, _, _ := strings.Cut(path.Clean(header.Name), "/")
	return slices.Contains(backupMembers, first)
}

// backupTo makes a backup, records it and puts it into the audit log.
func (a *App) backupTo(outputPath string, scheduled bool) (BackupResult, error) {
	result, err := Backup(a.ConfigDir, BackupOptions{OutputPath: outputPath, SQLiteStores: a.liveStores()})
	if err != nil {
		return BackupResult{}, err
	}
	RecordBackup(a.ConfigDir, result, scheduled)
	// Best-effort: backup is already written; don't fail on audit log error.
	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   "config.backup",
		Target:   result.OutputPath,
		Operator: a.operator(),
	})
	return result, nil
}

// ---- looking into one ----

// BackupContents is what a backup holds.
type BackupContents struct {
	// Created is when it was made, as far as its name says it, or when its file was
	// written.
	Created time.Time `json:"created"`
	Bytes   int64     `json:"bytes"`
	// Version is that of the Fleet it was made with, and Alias how that is called.
	Version string `json:"version,omitempty"`
	Alias   string `json:"alias,omitempty"`
	Servers int    `json:"servers"`
	// Keys and Secrets: whoever has this file has these.
	Keys    bool `json:"keys"`
	Secrets bool `json:"secrets"`
	// Problem is why it cannot be restored with this Fleet.
	Problem string `json:"problem,omitempty"`
}

var backupTime = regexp.MustCompile(`-(\d{8}-\d{6})(?:-\d+)?\.tar\.gz$`)

// maxBackupConfig bounds the one file of a backup that is read into memory.
const maxBackupConfig = 1 << 20

// CheckBackup looks into a backup without unpacking it. An error means that it
// is none, or that it is damaged.
func CheckBackup(file string) (BackupContents, error) {
	f, err := os.Open(file) // #nosec G304 -- operator-selected backup
	if err != nil {
		return BackupContents{}, fmt.Errorf("open the backup: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return BackupContents{}, err
	}
	if !info.Mode().IsRegular() {
		return BackupContents{}, errors.New("this is not a file")
	}
	out := BackupContents{Created: info.ModTime().UTC(), Bytes: info.Size()}
	if m := backupTime.FindStringSubmatch(file); m != nil {
		if at, err := time.Parse("20060102-150405", m[1]); err == nil {
			out.Created = at.UTC()
		}
	}
	var config []byte
	err = readBackup(f, defaultRestoreLimits(), func(name string, header *tar.Header, content io.Reader) error {
		if header.Typeflag != tar.TypeReg {
			return nil
		}
		dir, base := path.Split(name)
		switch {
		case name == "config.toml":
			var err error
			if config, err = io.ReadAll(io.LimitReader(content, maxBackupConfig+1)); err == nil && len(config) > maxBackupConfig {
				err = errors.New("its config.toml is too large")
			}
			return err
		case dir == "servers/" && strings.HasSuffix(base, ".toml") && !strings.HasPrefix(base, "."):
			out.Servers++
		case dir == "keys/" && strings.HasPrefix(base, "id_") && !strings.HasSuffix(base, ".pub"):
			out.Keys = true
		case name == "secrets.json":
			out.Secrets = true
		}
		return nil
	})
	if err != nil {
		return BackupContents{}, err
	}
	if config == nil {
		return BackupContents{}, errors.New("this is no backup of Fleet: it has no config.toml")
	}
	var cfg Config
	if _, err := toml.Decode(string(config), &cfg); err != nil {
		return BackupContents{}, errors.New("its config.toml cannot be read")
	}
	out.Version, out.Alias = cfg.LastSeenVersion, cfg.Alias
	if err := checkRestoreVersion(cfg, version.Version); err != nil {
		out.Problem = "It was made with a newer Fleet, so update this one first"
	}
	return out, nil
}
