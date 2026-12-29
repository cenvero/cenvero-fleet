// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

// movedPath is where a stored path leads once the config directory from has
// become to. A path outside of from stays as it is. from may be that of another
// system: a backup of a Windows computer can be restored on a Mac.
func movedPath(from, to, stored string) string {
	if from == "" || stored == "" {
		return stored
	}
	windows := strings.Contains(from, `\`)
	unify := func(s string) string {
		if windows {
			s = strings.ReplaceAll(s, `\`, "/")
		}
		return path.Clean(filepath.ToSlash(s))
	}
	base, target := unify(from), unify(stored)
	same := func(a, b string) bool { return a == b || windows && strings.EqualFold(a, b) }
	if same(target, base) {
		return to
	}
	if base = strings.TrimSuffix(base, "/") + "/"; len(target) <= len(base) || !same(target[:len(base)], base) {
		return stored
	}
	return filepath.Join(to, filepath.FromSlash(target[len(base):]))
}

// moveStoredPaths makes the configuration in stage, which was written for another
// config directory, lead into to: its own paths, and the keys the server records
// name. It returns the directory it was written for, or "" when nothing moved.
func moveStoredPaths(stage, to string) (from string, err error) {
	cfg, err := LoadConfig(ConfigPath(stage))
	if err != nil {
		return "", err
	}
	from = cfg.ConfigDir
	if from == "" || filepath.Clean(from) == to {
		return "", nil
	}
	for _, stored := range []*string{
		&cfg.ConfigDir, &cfg.Crypto.KnownHostsPath, &cfg.Crypto.RotationDirectory,
		&cfg.Runtime.DataDir, &cfg.Runtime.LogDir, &cfg.Runtime.AggregatedLogDir,
		&cfg.Database.SQLite.StatePath, &cfg.Database.SQLite.MetricsPath, &cfg.Database.SQLite.EventsPath,
	} {
		*stored = movedPath(from, to, *stored)
	}
	if err := SaveConfig(ConfigPath(stage), cfg); err != nil {
		return "", fmt.Errorf("adjust the paths in config.toml: %w", err)
	}
	staged := &App{ConfigDir: stage}
	servers, _, err := staged.listServerRecords() // one that cannot be read stays as it is
	if err != nil {
		return "", err
	}
	for _, server := range servers {
		key, login := movedPath(from, to, server.KeyPath), movedPath(from, to, server.Agent.LoginKey)
		if key == server.KeyPath && login == server.Agent.LoginKey {
			continue
		}
		server.KeyPath, server.Agent.LoginKey = key, login
		if err := staged.writeServerFile(server); err != nil {
			return "", err
		}
	}
	return from, nil
}
