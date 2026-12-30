// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/fsx"
)

// What the console and the apps bring from a server is marked as such where the
// system knows such a mark, with all that is unpacked from it or copied. The
// command line does not mark anything.
func TestWhatComesFromAServerIsMarked(t *testing.T) {
	s, ts := newRemoteTestServer(t)
	there, here := remoteDir(t), remoteDir(t)
	if err := os.MkdirAll(filepath.Join(there, "site", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(there, "site", "sub", "run.sh"), []byte("#!/bin/sh\n"), 0o555); err != nil {
		t.Fatal(err)
	}
	writeTarGz(t, filepath.Join(there, "tools.tar.gz"), map[string]string{"tools/run.sh": "#!/bin/sh\n"})
	do := func(endpoint string, params url.Values) {
		t.Helper()
		code, body := postAPI(t, s, ts.URL, endpoint, params, ts.URL)
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", endpoint, code, body)
		}
		if endpoint == "/api/copy" {
			if snap := waitTransfer(t, s, body); snap.Error != "" {
				t.Fatalf("%s: %s", endpoint, snap.Error)
			}
		}
	}
	do("/api/copy", url.Values{"srcServer": {"web"}, "srcPath": {filepath.Join(there, "site")}, "dstPath": {filepath.Join(here, "site")}, "recursive": {"1"}})
	do("/api/copy", url.Values{"srcServer": {"web"}, "srcPath": {filepath.Join(there, "tools.tar.gz")}, "dstPath": {filepath.Join(here, "tools.tar.gz")}})
	do("/api/extract", url.Values{"path": {filepath.Join(here, "tools.tar.gz")}})
	do("/api/copy", url.Values{"srcPath": {filepath.Join(here, "site")}, "dstPath": {filepath.Join(here, "again")}, "recursive": {"1"}})
	if _, err := s.app.DownloadFile("web", filepath.Join(there, "site", "sub", "run.sh"), filepath.Join(here, "by-hand.sh"), core.FileTransferOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	marks, mac := runtime.GOOS == "darwin" || runtime.GOOS == "windows", runtime.GOOS == "darwin"
	for path, want := range map[string]bool{
		"site/sub/run.sh": marks, "tools.tar.gz": marks, "tools/run.sh": marks, "again/sub/run.sh": marks,
		"site": mac, "site/sub": mac, "tools": mac, "again/sub": mac,
		"by-hand.sh": false,
	} {
		file, err := os.Open(filepath.Join(here, filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		if got := fsx.IsForeign(file); got != want {
			t.Errorf("%s: marked is %v, want %v", path, got, want)
		}
		_ = file.Close()
	}
}
