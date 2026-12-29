// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
)

// AutomationsPath is the folder with the named shell scripts, which `fleet
// shell-init` loads into new shells and the apps run on servers. It lives under
// the config dir so it travels with the controller config.
func AutomationsPath(configDir string) string { return filepath.Join(configDir, "automations") }

// ValidateAutomationName keeps a name confined to the store directory AND safe to
// interpolate into the shell-init rc snippet. The name is emitted unescaped into
// `eval "$(fleet automation get <name>)"`, so it must contain no shell
// metacharacters whatsoever. We allow only a strict charset — [A-Za-z0-9._-] —
// and forbid a leading '.' or '-' (no hidden files, no traversal, no leading
// dash that an argv parser could mistake for an option). This makes both the
// on-disk path and the generated rc snippet safe.
func ValidateAutomationName(name string) error {
	if name == "" {
		return fmt.Errorf("invalid automation name: must not be empty")
	}
	if len(name) > 100 {
		return fmt.Errorf("invalid automation name: at most 100 characters")
	}
	if name[0] == '.' || name[0] == '-' {
		return fmt.Errorf("invalid automation name %q: must not start with '.' or '-'", name)
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-':
		default:
			return fmt.Errorf("invalid automation name %q: only letters, digits, '.', '_', '-' are allowed", name)
		}
	}
	return nil
}

// AutomationPath is where a script is.
func AutomationPath(configDir, name string) (string, error) {
	if err := ValidateAutomationName(name); err != nil {
		return "", err
	}
	return filepath.Join(AutomationsPath(configDir), name+".sh"), nil
}

// Automation is a stored script.
type Automation struct {
	Name    string
	Text    string
	Changed time.Time
}

// Automations returns all scripts, by name.
func Automations(configDir string) ([]Automation, error) {
	entries, err := os.ReadDir(AutomationsPath(configDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	out := []Automation{}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".sh")
		if !ok || e.IsDir() || ValidateAutomationName(name) != nil {
			continue
		}
		if one, err := ReadAutomation(configDir, name); err == nil {
			out = append(out, one)
		}
	}
	slices.SortFunc(out, func(a, b Automation) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// ReadAutomation returns a script. One that does not exist is os.ErrNotExist.
func ReadAutomation(configDir, name string) (Automation, error) {
	path, err := AutomationPath(configDir, name)
	if err != nil {
		return Automation{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return Automation{}, err
	}
	text, err := fsx.ReadFile(path) // name validated, confined to the store dir
	return Automation{Name: name, Text: string(text), Changed: info.ModTime().UTC()}, err
}

// ErrEmptyAutomation: an empty script would only erase what was there.
var ErrEmptyAutomation = errors.New("the script is empty")

// SaveAutomation stores a script and returns the details for the audit log: by
// checksum, since the text may hold secrets.
func SaveAutomation(configDir, name string, text []byte) (auditDetails string, err error) {
	path, err := AutomationPath(configDir, name)
	if err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(text)) == 0 {
		return "", ErrEmptyAutomation
	}
	_, statErr := os.Lstat(path)
	if err := os.MkdirAll(AutomationsPath(configDir), 0o700); err != nil {
		return "", err
	}
	out, err := CreateAtomicLocalFile(path, 0o600)
	if err != nil {
		return "", err
	}
	defer out.Abort()
	if _, err := out.File().Write(text); err != nil {
		return "", err
	}
	if err := out.Commit(); err != nil {
		return "", err
	}
	return fmt.Sprintf("bytes=%d sha256=%x replaced=%t", len(text), sha256.Sum256(text), statErr == nil), nil
}

// RemoveAutomation deletes a script. One that does not exist is os.ErrNotExist.
func RemoveAutomation(configDir, name string) error {
	path, err := AutomationPath(configDir, name)
	if err != nil {
		return err
	}
	return os.Remove(path)
}
