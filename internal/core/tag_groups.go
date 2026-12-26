// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/safetext"
)

// TagGroup is a tag expression with a name, for the side bar of the apps.
type TagGroup struct {
	Name string `json:"name"`
	Expr string `json:"expr"`
	// Color is a word ("blue") or "#rrggbb"; what it looks like is up to the app.
	Color string `json:"color,omitempty"`
}

const maxTagGroups = 100

var tagGroupColor = regexp.MustCompile(`^([a-z]{1,20}|#[0-9a-fA-F]{6})?$`)

// ErrGroupsChanged: the groups are not what the caller took them for.
var ErrGroupsChanged = errors.New("the groups were changed meanwhile")

// TagGroupsPath is the file with the groups, in their order.
func TagGroupsPath(configDir string) string { return filepath.Join(configDir, "data", "groups.json") }

// TagGroups returns the groups.
func TagGroups(configDir string) ([]TagGroup, error) {
	groups := []TagGroup{}
	data, err := os.ReadFile(TagGroupsPath(configDir)) // #nosec G304 -- fixed file beneath the controller data directory
	if errors.Is(err, os.ErrNotExist) {
		return groups, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &groups)
	}
	if err != nil {
		return nil, fmt.Errorf("read the groups: %w", err)
	}
	return groups, nil
}

// CheckTagGroups says what is wrong with groups somebody made.
func CheckTagGroups(groups []TagGroup) error {
	if len(groups) > maxTagGroups {
		return fmt.Errorf("there can be at most %d groups", maxTagGroups)
	}
	names := map[string]bool{}
	for _, g := range groups {
		switch {
		case strings.TrimSpace(g.Name) == "" || len(g.Name) > 100 || safetext.Terminal(g.Name, false) != g.Name:
			return errors.New("a group needs a name of at most 100 characters, on one line")
		case names[g.Name]:
			return fmt.Errorf("there are two groups named %q", g.Name)
		case !tagGroupColor.MatchString(g.Color):
			return fmt.Errorf("%q is not a colour", g.Color)
		}
		if err := CheckTagExpr(g.Expr); err != nil {
			return fmt.Errorf("the group %q: %w", g.Name, err)
		}
		names[g.Name] = true
	}
	return nil
}

// SetTagGroups replaces the groups. With previous, nothing is written when they
// are others by now.
func SetTagGroups(configDir string, groups []TagGroup, previous *[]TagGroup) error {
	if err := CheckTagGroups(groups); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(TagGroupsPath(configDir)), 0o700); err != nil {
		return err
	}
	return withAdvisoryFileLock(TagGroupsPath(configDir)+".lock", func() error {
		if previous != nil {
			now, err := TagGroups(configDir)
			if err != nil {
				return err
			}
			if !slices.Equal(now, *previous) {
				return ErrGroupsChanged
			}
		}
		data, err := json.MarshalIndent(groups, "", "  ")
		if err != nil {
			return err
		}
		return fsx.WritePrivate(TagGroupsPath(configDir), data)
	})
}
