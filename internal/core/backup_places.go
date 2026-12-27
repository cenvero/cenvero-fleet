// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A backup of the controller holds what its folder does: the private keys, the
// secrets and the tokens. So whoever is kept away from the one must be kept away
// from the other, wherever it is.

// KeptPlaces says where copies of a controller's folder are.
type KeptPlaces struct {
	// Paths are the copies there are, and folders that hold nothing else.
	Paths []string
	// Beginnings are, for each folder that copies are made in beside other
	// things, how the name of a copy begins, for one that is just being made.
	Beginnings map[string][]string
	// Chosen are folders that somebody chose for copies: also before there is one
	// in them they are not to be copied, moved or deleted as a whole.
	Chosen []string
}

func (p *KeptPlaces) add(folder string, beginnings ...string) {
	if folder = filepath.Clean(folder); slices.Contains(p.Beginnings[folder], beginnings[0]) {
		return
	}
	if p.Beginnings == nil {
		p.Beginnings = map[string][]string{}
	}
	p.Beginnings[folder] = append(p.Beginnings[folder], beginnings...)
	entries, _ := os.ReadDir(folder) // what cannot be listed is known by its name alone
	for _, entry := range entries {
		if slices.ContainsFunc(beginnings, func(b string) bool { return hasPrefixFold(entry.Name(), b) }) {
			p.Paths = append(p.Paths, filepath.Join(folder, entry.Name()))
		}
	}
}

// hasPrefixFold is strings.HasPrefix for file names: some systems take capital and
// small letters for the same.
func hasPrefixFold(name, beginning string) bool {
	return strings.HasPrefix(strings.ToLower(name), strings.ToLower(beginning))
}

// Join adds the places of another controller's folder.
func (p *KeptPlaces) Join(other KeptPlaces) {
	p.Paths, p.Chosen = append(p.Paths, other.Paths...), append(p.Chosen, other.Chosen...)
	for folder, beginnings := range other.Beginnings {
		if p.Beginnings == nil {
			p.Beginnings = map[string][]string{}
		}
		p.Beginnings[folder] = append(p.Beginnings[folder], beginnings...)
	}
}

// backupNameBeginning is how the names of backups begin, and those of the
// folders in the system's one for temporary files where they are put together.
const backupNameBeginning = "fleet-backup-"

// BackupPlaces returns where the backups of a controller are: Fleet's own folder
// for them, every one on the list, and those in the folder of the schedule and in
// the folders of the ones on the list. With an error the places are only those
// that are known without the list.
func BackupPlaces(configDir string) (KeptPlaces, error) {
	places := KeptPlaces{Paths: []string{BackupFolder(configDir)}}
	places.add(os.TempDir(), backupNameBeginning)
	index, err := readBackupIndex(configDir)
	if err != nil {
		return places, err
	}
	if folder := index.Schedule.Folder; filepath.IsAbs(folder) {
		places.add(folder, backupNameBeginning)
		places.Chosen = append(places.Chosen, folder)
	}
	for _, b := range index.Backups {
		if !filepath.IsAbs(b.File) {
			continue
		}
		places.Paths = append(places.Paths, b.File)
		places.add(filepath.Dir(b.File), backupNameBeginning)
	}
	return places, nil
}

// RestorePlaces returns where a restore keeps the folder it replaces, and where
// it unpacks the new one: beside the controller's own.
func RestorePlaces(configDir string) KeptPlaces {
	places := KeptPlaces{}
	configDir = filepath.Clean(cmp.Or(configDir, "."))
	places.add(filepath.Dir(configDir), filepath.Base(configDir)+preRestoreMark, restoreStageBeginning)
	return places
}
