// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/safetext"
)

// The previous controller key stays valid on every server until the last one has
// the new key, so one server that is never reached keeps it valid everywhere. What
// each run of the migration had to leave behind is kept, with the time since when,
// so that such a server can be named.

// keyMigrationPatience is how long a server may hold up the migration before it is
// named. An agent waiting for its update is nothing special for a while.
const keyMigrationPatience = 3 * 24 * time.Hour

type keyMigrationWaiting struct {
	PreviousKey string               `json:"previous_key"`
	Since       map[string]time.Time `json:"since"` // by server
}

func keyMigrationWaitingPath(configDir string) string {
	return filepath.Join(configDir, "data", "key-migration.json")
}

func readKeyMigrationWaiting(configDir string) keyMigrationWaiting {
	var waiting keyMigrationWaiting
	if data, err := fsx.ReadFile(keyMigrationWaitingPath(configDir)); err == nil { // fixed file inside the controller's own config dir
		_ = json.Unmarshal(data, &waiting)
	}
	return waiting
}

// noteKeyMigrationWaiting records which servers a finished run left on previous. The
// caller holds the key-migration lock.
func noteKeyMigrationWaiting(configDir, previous string, result KeyMigrationResult, now time.Time) error {
	if result.Complete {
		return forgetKeyMigrationWaiting(configDir)
	}
	before := readKeyMigrationWaiting(configDir)
	waiting := keyMigrationWaiting{PreviousKey: previous, Since: map[string]time.Time{}}
	names := slices.Clone(result.PendingAgentUpdate)
	for _, failed := range result.Failed {
		names = append(names, failed.Server)
	}
	for _, name := range names {
		waiting.Since[name] = now.UTC()
		if since, ok := before.Since[name]; ok && before.PreviousKey == previous && since.Before(now) {
			waiting.Since[name] = since
		}
	}
	data, err := json.MarshalIndent(waiting, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WritePrivate(keyMigrationWaitingPath(configDir), data)
}

func forgetKeyMigrationWaiting(configDir string) error {
	if err := os.Remove(keyMigrationWaitingPath(configDir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// keyMigrationHeldUp names the servers that have kept previous in use for longer
// than keyMigrationPatience, or is "".
func keyMigrationHeldUp(configDir, previous string, now time.Time) string {
	waiting := readKeyMigrationWaiting(configDir)
	if waiting.PreviousKey != previous {
		return ""
	}
	var held []string
	for name, since := range waiting.Since {
		if now.Sub(since) > keyMigrationPatience {
			held = append(held, fmt.Sprintf("%s (since %s)", safetext.Bound(safetext.Terminal(name, false), 64), since.UTC().Format(time.DateOnly)))
		}
	}
	if len(held) == 0 {
		return ""
	}
	slices.Sort(held)
	const most = 8
	if more := len(held) - most; more > 0 {
		held = append(held[:most], fmt.Sprintf("%d more", more))
	}
	return "These servers have kept the previous key valid on all servers for days: " + strings.Join(held, ", ") +
		". Bring them back, or take those that are gone off the list ('fleet server remove NAME --force'). "
}
