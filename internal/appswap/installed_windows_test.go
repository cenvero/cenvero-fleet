// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appswap

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"
)

func TestTheEntryUnderInstalledAppsFollowsTheUpdate(t *testing.T) {
	t.Parallel()
	app := installed(t)
	if err := os.WriteFile(filepath.Join(app, "large.dll"), make([]byte, 3<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf(`Software\fleet-test-%d`, os.Getpid())
	if err := noteInstalled(name, app, "1.2.0"); err != nil {
		t.Errorf("without an entry: %v", err)
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, name, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = key.Close(); _ = registry.DeleteKey(registry.CURRENT_USER, name) })
	for place, want := range map[string]string{filepath.Dir(app) + `\`: "1.2.0-beta.3", t.TempDir(): "1.0.0"} {
		if err := errors.Join(key.SetStringValue("InstallLocation", place), key.SetStringValue("DisplayVersion", "1.0.0")); err != nil {
			t.Fatal(err)
		}
		if err := noteInstalled(name, app, "1.2.0-beta.3"); err != nil {
			t.Fatal(err)
		}
		if got, _, err := key.GetStringValue("DisplayVersion"); got != want || err != nil {
			t.Errorf("installed in %s: version %q, %v", place, got, err)
		}
	}
	for value, want := range map[string]uint64{"VersionMajor": 1, "VersionMinor": 2, "EstimatedSize": 3 << 10} {
		if got, _, err := key.GetIntegerValue(value); got != want || err != nil {
			t.Errorf("%s is %d, %v", value, got, err)
		}
	}
}

// The folders with signed programs come from apps/windows/scripts/installer-test.ps1.
func TestASignedAppIsOnlyReplacedByItsPublisher(t *testing.T) {
	t.Parallel()
	signed := os.Getenv("FLEET_TEST_SIGNED")
	if signed == "" {
		t.Skip("needs programs that were signed for it")
	}
	files := func(t *testing.T, folder string) map[string]string {
		t.Helper()
		holds := map[string]string{versionFile: "1.1.0"}
		for _, name := range ours {
			holds[name] = content(t, signed, folder, name)
		}
		return holds
	}
	try := func(t *testing.T, from string, update map[string]string) error {
		t.Helper()
		app := filepath.Join(t.TempDir(), "Fleet")
		if err := os.CopyFS(app, os.DirFS(filepath.Join(signed, from))); err != nil {
			t.Fatal(err)
		}
		return Replace(context.Background(), app, zipOf(t, update), "v1.1.0", t.TempDir())
	}
	for _, from := range []string{"first", "none"} {
		if err := try(t, from, files(t, "first")); err != nil {
			t.Errorf("from %s to the first publisher: %v", from, err)
		}
	}
	if err := try(t, "none", files(t, "none")); err != nil {
		t.Errorf("without signatures: %v", err)
	}
	if err := try(t, "first", files(t, "renewed")); err != nil {
		t.Errorf("with another certificate of the same publisher: %v", err)
	}
	mixed := files(t, "first")
	mixed["Fleet.Core.dll"] = content(t, signed, "second", "Fleet.Core.dll")
	changed := files(t, "first")
	changed["FleetApp.dll"] = strings.Replace(changed["FleetApp.dll"], "This program cannot be run in DOS mode", "This program cannot be run in DOS made", 1)
	for name, update := range map[string]map[string]string{"another publisher": files(t, "second"), "no signature": files(t, "none"), "one file of another": mixed, "a changed file": changed} {
		if err := try(t, "first", update); err == nil {
			t.Errorf("%s was accepted", name)
		} else {
			t.Logf("%s: %v", name, err)
		}
	}
}
