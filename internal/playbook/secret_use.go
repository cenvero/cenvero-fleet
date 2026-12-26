// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package playbook

import (
	"cmp"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
)

// SecretUse finds the playbooks of the library that take secrets from Fleet's
// store. It reads them again only when one has changed.
type SecretUse struct {
	engine *Engine

	mu    sync.Mutex
	stamp string
	used  map[string][]string
}

// NewSecretUse returns one for the library of a controller.
func NewSecretUse(app *core.App) *SecretUse { return &SecretUse{engine: New(app, runs.SourceApp)} }

// Titles returns the titles of the playbooks that take each secret.
func (u *SecretUse) Titles() (map[string][]string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	stamp := u.engine.libraryStamp()
	if u.used != nil && u.stamp == stamp {
		return u.used, nil
	}
	folders, err := u.engine.Keeper.Library.Folders()
	if err != nil {
		return nil, err
	}
	used := map[string][]string{}
	for _, dir := range append([]string{OwnFolder(u.engine.app.ConfigDir)}, folders...) {
		runs.Scan(dir, holdsNoPlaybooks, func(file, name string, _ time.Time) (struct{}, bool) {
			data, err := readFile(file)
			if err != nil {
				return struct{}{}, false
			}
			// Also of one with a mistake elsewhere: it will be put right.
			pb, _, _ := Parse(data)
			for _, secret := range pb.SecretNames() {
				used[secret] = append(used[secret], cmp.Or(pb.Title, strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))))
			}
			return struct{}{}, false
		})
	}
	u.used, u.stamp = used, stamp
	return used, nil
}
