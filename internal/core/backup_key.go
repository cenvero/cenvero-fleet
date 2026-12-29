// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"

	"github.com/cenvero/fleet/internal/fsx"
)

// A backup holds the controller's key of its time. Once the servers accept only a
// newer one, it still brings back everything but the way to them.

// keyMark tells the key a controller signs in with from every other one, without
// saying anything about it. It is "" when there is none.
func keyMark(configDir string) string {
	cfg, err := LoadConfigShared(ConfigPath(configDir))
	if err != nil || cfg.Crypto.PrimaryKey == "" {
		return ""
	}
	data, err := fsx.ReadFile(filepath.Join(KeysPath(configDir), cfg.Crypto.PrimaryKey+".pub")) // the controller's own public key
	fields := strings.Fields(string(data))
	if err != nil || len(fields) < 2 {
		return ""
	}
	sum := sha256.Sum256([]byte(fields[1]))
	return hex.EncodeToString(sum[:8])
}

// BackupHasCurrentKey reports whether the newest backup Fleet knows of can sign in
// to the servers. known is false when there is none, or it does not say.
func BackupHasCurrentKey(configDir string) (current, known bool) {
	index, err := ReadBackups(configDir)
	if err != nil || len(index.Backups) == 0 || index.Backups[0].Key == "" {
		return false, false
	}
	cfg, err := LoadConfigShared(ConfigPath(configDir))
	if err != nil {
		return false, false
	}
	mark := keyMark(configDir)
	// While a move to another key goes on, the servers accept the one before, too.
	return cfg.Crypto.PreviousPrimaryKey != "" || mark == "" || index.Backups[0].Key == mark, true
}
