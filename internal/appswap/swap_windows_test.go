// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appswap

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for name, content := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func installed(t *testing.T) string {
	t.Helper()
	app := filepath.Join(t.TempDir(), "Fleet")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{program: "app 1.0.0", versionFile: "1.0.0", "gone.dll": "x"} {
		if err := os.WriteFile(filepath.Join(app, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return app
}

func content(t *testing.T, path ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(path...))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestTheNewVersionTakesOverWhenTheAppHasEnded(t *testing.T) {
	t.Parallel()
	app := installed(t)
	next := zipOf(t, map[string]string{program: "app 1.1.0", versionFile: "1.1.0\r\n", "Assets/icon.ico": "icon", `runtimes\win\a.dll`: "dll"})
	state := t.TempDir()
	if err := Replace(context.Background(), app, next, "v1.1.0", state); err != nil {
		t.Fatal(err)
	}
	if version, err := Prepared(app, state); version != "1.1.0" || err != nil {
		t.Fatalf("version %q waits, %v", version, err)
	}
	if got := content(t, app, program); got != "app 1.0.0" {
		t.Fatalf("the running app was changed: %q", got)
	}
	// Stands in for the app: a program that ends after a moment.
	running := exec.Command("ping", "-n", "2", "127.0.0.1")
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan time.Time, 1)
	go func() { _ = running.Wait(); ended <- time.Now() }()
	if err := Finish(context.Background(), app, state, running.Process.Pid); err != nil {
		t.Fatal(err)
	}
	finished := time.Now()
	if at := <-ended; at.After(finished.Add(time.Second)) {
		t.Error("it did not wait for the app to end")
	}
	if got := content(t, app, program) + content(t, app, "Assets", "icon.ico") + content(t, app, "runtimes", "win", "a.dll"); got != "app 1.1.0icondll" {
		t.Errorf("the app is %q now", got)
	}
	if _, err := os.Lstat(filepath.Join(app, "gone.dll")); !os.IsNotExist(err) {
		t.Errorf("a file of the old version is still there: %v", err)
	}
	if entries, err := os.ReadDir(filepath.Dir(app)); err != nil || len(entries) != 1 {
		t.Errorf("left beside the app: %v, %v", entries, err)
	}
	if err := Finish(context.Background(), app, state, 0); err != nil {
		t.Errorf("with nothing prepared: %v", err)
	}
	if entries, err := os.ReadDir(state); err != nil || len(entries) != 0 {
		t.Errorf("left in the private folder: %v, %v", entries, err)
	}
}

func TestReplaceRefusesWhatIsNotTheNextVersion(t *testing.T) {
	t.Parallel()
	for name, archive := range map[string][]byte{
		"another version": zipOf(t, map[string]string{program: "x", versionFile: "1.0.5"}),
		"no version":      zipOf(t, map[string]string{program: "x"}),
		"no app":          zipOf(t, map[string]string{versionFile: "1.1.0"}),
		"a way out":       zipOf(t, map[string]string{program: "x", versionFile: "1.1.0", "../evil.exe": "x"}),
		"another drive":   zipOf(t, map[string]string{program: "x", versionFile: "1.1.0", "C:/evil.exe": "x"}),
		"no archive":      []byte("not a zip"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app := installed(t)
			if err := Replace(context.Background(), app, archive, "v1.1.0", t.TempDir()); err == nil {
				t.Error("it was prepared")
			}
			if entries, err := os.ReadDir(filepath.Dir(app)); err != nil || len(entries) != 1 {
				t.Errorf("left beside the app: %v, %v", entries, err)
			}
		})
	}
}

// Others may be allowed to make folders beside the app, or in the one that waits there.
func TestOnlyWhatWasCheckedTakesTheAppsPlace(t *testing.T) {
	t.Parallel()
	write := func(t *testing.T, text string, path ...string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(path...), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(t *testing.T, path ...string) {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(path...)); err != nil {
			t.Fatal(err)
		}
	}
	for name, change := range map[string]func(t *testing.T, app, next, state string){
		"a planted folder": func(t *testing.T, _, next, state string) {
			remove(t, state, recordFile)
			remove(t, next)
			if err := os.Mkdir(next, 0o700); err != nil {
				t.Fatal(err)
			}
			write(t, "evil", next, program)
			write(t, "1.1.0", next, versionFile)
		},
		"a planted folder in place of the update": func(t *testing.T, _, next, _ string) {
			remove(t, next)
			if err := os.Mkdir(next, 0o700); err != nil {
				t.Fatal(err)
			}
			write(t, "evil", next, program)
			write(t, "1.1.0", next, versionFile)
		},
		"a changed file":     func(t *testing.T, _, next, _ string) { write(t, "bpp 1.1.0", next, program) },
		"a file in a folder": func(t *testing.T, _, next, _ string) { write(t, "dlx", next, "lib", "a.dll") },
		"an added file":      func(t *testing.T, _, next, _ string) { write(t, "x", next, "version.dll") },
		"a missing file":     func(t *testing.T, _, next, _ string) { remove(t, next, "lib", "a.dll") },
		"a missing record":   func(t *testing.T, _, _, state string) { remove(t, state, recordFile) },
		"a broken record":    func(t *testing.T, _, _, state string) { write(t, "{", state, recordFile) },
		"an empty record":    func(t *testing.T, _, _, state string) { write(t, "{}", state, recordFile) },
		"the record of a copy": func(t *testing.T, app, _, state string) {
			other := installed(t)
			archive := zipOf(t, map[string]string{program: "app 1.1.0", versionFile: "1.1.0", "lib/a.dll": "dll"})
			if err := Replace(context.Background(), other, archive, "v1.1.0", state); err != nil {
				t.Fatal(err)
			}
		},
		"an added folder": func(t *testing.T, _, next, _ string) {
			if err := os.Mkdir(filepath.Join(next, program+".local"), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"a link to a folder": func(t *testing.T, app, next, _ string) {
			elsewhere := filepath.Join(filepath.Dir(app), "elsewhere")
			if err := os.Rename(next, elsewhere); err != nil {
				t.Fatal(err)
			}
			if said, err := exec.Command("cmd", "/c", "mklink", "/J", next, elsewhere).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, said)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, state := installed(t), t.TempDir()
			archive := zipOf(t, map[string]string{program: "app 1.1.0", versionFile: "1.1.0", "lib/a.dll": "dll"})
			if err := Replace(context.Background(), app, archive, "v1.1.0", state); err != nil {
				t.Fatal(err)
			}
			change(t, app, nextFolder(app), state)
			if version, err := Prepared(app, state); err == nil || version != "" {
				t.Errorf("version %q would be put in place", version)
			}
			if err := Finish(context.Background(), app, state, 0); err == nil {
				t.Error("it was put in place")
			}
			if got := content(t, app, program) + content(t, app, "gone.dll"); got != "app 1.0.0x" {
				t.Errorf("the app is %q now", got)
			}
			// Fetched again, it is good.
			if err := Replace(context.Background(), app, archive, "v1.1.0", state); err != nil {
				t.Fatal(err)
			}
			if err := Finish(context.Background(), app, state, 0); err != nil {
				t.Fatal(err)
			}
			if got := content(t, app, program); got != "app 1.1.0" {
				t.Errorf("the app is %q after another try", got)
			}
		})
	}
}
