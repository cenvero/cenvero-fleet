// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/cenvero/fleet/internal/core"
)

// A backup has the private keys, the secrets and the tokens of the config dir, so
// the Local source knows it as little as that, wherever it is.
func TestLocalSourceRefusesBackupsOfTheConfigDir(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	cfg := s.app.ConfigDir
	get := func(endpoint, path string) int {
		res, err := tokenGet(ts.URL + endpoint + "?" + url.Values{"t": {s.Token()}, "path": {path}}.Encode())
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		_, _ = io.Copy(io.Discard, res.Body)
		return res.StatusCode
	}
	usual, err := s.app.MakeBackup("", false)
	if err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir() // somebody's own, with more in it
	byHand, err := s.app.MakeBackup(folder, false)
	if err != nil {
		t.Fatal(err)
	}
	renamed := filepath.Join(t.TempDir(), "my copy.tgz")
	result, err := core.Backup(cfg, core.BackupOptions{OutputPath: renamed})
	if err != nil {
		t.Fatal(err)
	}
	core.RecordBackup(cfg, result, false)
	scheduled := t.TempDir()
	if err := s.app.SetBackupSchedule("day", 3, scheduled); err != nil {
		t.Fatal(err)
	}
	if err := NewPathGuard(s.app).Check(scheduled, true); !IsProtected(err) {
		t.Errorf("the folder of the schedule as a whole, before there is a backup in it: %v", err)
	}
	if err := NewPathGuard(s.app).Check(scheduled, false); err != nil {
		t.Errorf("a look into it: %v", err)
	}
	notListed := filepath.Join(scheduled, "fleet-backup-20260102-030405.tar.gz")
	aside := cfg + ".pre-restore-20260102T030405Z"
	kept := filepath.Join(aside, "keys", "id_ed25519")
	for _, file := range []string{notListed, kept, filepath.Join(folder, "photo.jpg"), filepath.Join(scheduled, "photo.jpg")} {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Link(byHand.File, link); err != nil {
		t.Logf("no hard link: %v", err)
		link = byHand.File
	}
	s.guardMu.Lock()
	s.guardAt = s.guardAt.Add(-guardTTL)
	s.guardIDsAt = s.guardIDsAt.Add(-identityTTL)
	s.guardMu.Unlock()

	outside := t.TempDir()
	for _, file := range []string{usual.File, byHand.File, renamed, notListed, kept, link} {
		for _, endpoint := range []string{"/api/read", "/api/download", "/api/checksum"} {
			if code := get(endpoint, file); code != http.StatusForbidden {
				t.Errorf("%s %s: %d", endpoint, file, code)
			}
		}
		for _, p := range []struct {
			endpoint string
			params   url.Values
		}{
			{"/api/copy", url.Values{"srcPath": {file}, "dstPath": {filepath.Join(outside, "stolen")}}},
			{"/api/mv", url.Values{"from": {file}, "name": {"moved.txt"}}},
			{"/api/write", url.Values{"path": {file}}},
			{"/api/rm", url.Values{"path": {file}}},
		} {
			if code, body := postAPI(t, s, ts.URL, p.endpoint, p.params, ts.URL); code != http.StatusForbidden {
				t.Errorf("POST %s %s: %d %s", p.endpoint, file, code, body)
			}
		}
		if _, err := os.Stat(file); err != nil {
			t.Error(err)
		}
	}
	for _, dir := range []string{core.BackupFolder(cfg), aside} {
		if code := get("/api/list", dir); code != http.StatusForbidden {
			t.Errorf("list %s: %d", dir, code)
		}
	}
	// A folder with a backup among other things opens, but is not copied, moved
	// or deleted as a whole.
	for _, dir := range []string{folder, scheduled} {
		if code := get("/api/list", dir); code != http.StatusOK {
			t.Errorf("list %s: %d", dir, code)
		}
		if code := get("/api/download", filepath.Join(dir, "photo.jpg")); code != http.StatusOK {
			t.Errorf("another file in %s: %d", dir, code)
		}
		for _, p := range []struct {
			endpoint string
			params   url.Values
		}{
			{"/api/copy", url.Values{"srcPath": {dir}, "dstPath": {filepath.Join(outside, "tree")}, "isDir": {"1"}}},
			{"/api/rm", url.Values{"path": {dir}, "recursive": {"1"}}},
		} {
			if code, body := postAPI(t, s, ts.URL, p.endpoint, p.params, ts.URL); code != http.StatusForbidden {
				t.Errorf("POST %s %s: %d %s", p.endpoint, dir, code, body)
			}
		}
		if _, err := s.LocalFolder(dir); !IsProtected(err) { // folders kept the same
			t.Errorf("LocalFolder %s: %v", dir, err)
		}
	}
	// One that is made this moment is on no list yet.
	next := filepath.Join(scheduled, "fleet-backup-20260103-030405.tar.gz")
	if err := os.WriteFile(next, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := get("/api/download", next); code != http.StatusForbidden {
		t.Errorf("a new backup: %d", code)
	}

	// What is about backups may have them, and nothing else of the controller's.
	for _, path := range []string{usual.File, byHand.File, scheduled, core.BackupFolder(cfg)} {
		if _, err := s.LocalBackupPath(path); err != nil {
			t.Errorf("LocalBackupPath %s: %v", path, err)
		}
	}
	for _, path := range []string{core.ConfigPath(cfg), kept} {
		if _, err := s.LocalBackupPath(path); !IsProtected(err) {
			t.Errorf("LocalBackupPath %s: %v", path, err)
		}
	}

	// Without the list it is not known where they are.
	if err := os.WriteFile(core.BackupsPath(cfg), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NewPathGuard(s.app).Check(outside, false); !IsProtected(err) {
		t.Errorf("without the list: %v", err)
	}
	s.guardMu.Lock()
	s.guardAt = s.guardAt.Add(-guardTTL)
	s.guardMu.Unlock()
	if err := s.pathGuard().check(outside); err != nil {
		t.Errorf("a console that has read the list before: %v", err)
	}
	if err := s.pathGuard().check(renamed); !IsProtected(err) {
		t.Errorf("a console that has read the list before opens a backup: %v", err)
	}
}
