// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// listing is a server that lists what the test says.
type listing struct {
	agent.FileManager
	names []string
}

func (l *listing) List(_ context.Context, p proto.FileListPayload) (proto.FileListResult, error) {
	res := proto.FileListResult{Path: p.Path, LeftOut: 7}
	for _, name := range l.names {
		res.Entries = append(res.Entries, proto.FileEntry{Name: name, Path: "/srv/x", Size: 5, Type: proto.FileEntryTypeRegular})
	}
	return res, nil
}

// Tree has the controller list folder by folder.
func (l *listing) Tree(context.Context, proto.FileTreePayload) (proto.FileTreeResult, error) {
	return proto.FileTreeResult{Truncated: true}, nil
}

// An entry with a name that can't be the name of a file is only counted, and a
// folder with one is never treated as if all of it were known.
func TestOnlyNamesOfFilesAreListed(t *testing.T) {
	s, ts := newTestServer(t)
	pub, err := os.ReadFile(filepath.Join(s.app.ConfigDir, "keys", "id_ed25519.pub"))
	if err != nil {
		t.Fatal(err)
	}
	authorized := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(authorized, pub, 0o600); err != nil {
		t.Fatal(err)
	}
	files := &listing{FileManager: agent.NewFileManager()}
	server := agent.Server{Mode: transport.ModeDirect, HostKeyPath: filepath.Join(t.TempDir(), "agent_host_key"), AuthorizedKeysPath: authorized, FileManager: files}
	s.app.NetworkDialContext = func(context.Context, string, string) (net.Conn, error) {
		client, other := testutil.NewBufferedConnPair("127.0.0.1:40200", "127.0.0.1:2222")
		go func() { _ = server.ServeConn(other) }()
		return client, nil
	}
	t.Cleanup(s.app.DisconnectPooledSessions)

	usual := []string{"notes.txt", ".env", "two words", "..config", "Größe.txt"}
	for _, c := range []struct {
		os         string
		good, odd  []string
		shownFirst string
	}{
		{"linux", append([]string{`back\slash`, "a:b"}, usual...), []string{"a/b", "/a", "..", ".", "", "a\x00b"}, "a/b"},
		{"windows", usual, []string{`a\b`, "a/b", "C:a", ".."}, `a\b`},
	} {
		name := "on-" + c.os
		if err := s.app.AddServer(core.ServerRecord{Name: name, Address: "127.0.0.1", Port: 2222, Mode: transport.ModeDirect, User: "cenvero-agent", Observed: core.ServerObservation{OS: c.os}}); err != nil {
			t.Fatal(err)
		}
		// Connecting tells the controller the real system of this machine.
		if _, err := s.app.ListRemoteDirHidden(name, "/", true); err != nil {
			t.Fatal(err)
		}
		if record, err := s.app.GetServer(name); err != nil {
			t.Fatal(err)
		} else if record.Observed.OS != c.os {
			record.Observed.OS = c.os
			if err := s.app.SaveServer(record); err != nil {
				t.Fatal(err)
			}
		}
		files.names = append(append([]string{}, c.odd...), c.good...)
		dir := "/srv"
		if c.os == "windows" {
			dir = `C:\srv`
		}
		res, err := tokenGet(ts.URL + "/api/list?" + url.Values{"server": {name}, "path": {dir}, "t": {s.Token()}}.Encode())
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		var folder proto.FileListResult
		if err := json.Unmarshal(body, &folder); err != nil {
			t.Fatalf("%s: %v\n%s", c.os, err, body)
		}
		got := entryNames(folder.Entries)
		for _, want := range c.good {
			if !got[want] {
				t.Errorf("%s: %q is missing", c.os, want)
			}
		}
		if len(got) != len(c.good) || folder.LeftOut != len(c.odd) || len(folder.LeftOutNames) == 0 || folder.LeftOutNames[0] != c.shownFirst {
			t.Errorf("%s: %d entries and %d left out (%q), want %d and %d", c.os, len(got), folder.LeftOut, folder.LeftOutNames, len(c.good), len(c.odd))
		}
		if _, err := s.app.DownloadDir(name, dir, filepath.Join(t.TempDir(), "copy"), core.FileTransferOptions{}, nil); err == nil || !strings.Contains(err.Error(), "a file can't have") {
			t.Errorf("%s: a folder was copied although a part of it is not known: %v", c.os, err)
		}
	}
}

// A path on a server is taken as it is or not at all, like one on this computer
// (TestLocalMutationsRefuseDotComponents).
func TestRemoteChangesRefuseDotComponents(t *testing.T) {
	s, ts := newRemoteTestServer(t)
	root := remoteDir(t)
	kept := filepath.Join(root, "kept.txt")
	if err := os.WriteFile(kept, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	sep := string(filepath.Separator)
	dotted, dir := root+sep+"a"+sep+".."+sep+"kept.txt", root+sep+"a"+sep+".."
	for _, c := range []struct {
		endpoint string
		params   url.Values
	}{
		{"/api/copy", url.Values{"srcServer": {"web"}, "srcPath": {kept}, "dstServer": {"web"}, "dstPath": {dir + sep + "new.txt"}}},
		{"/api/copy", url.Values{"srcServer": {"web"}, "srcPath": {dotted}, "dstServer": {"web"}, "dstPath": {root + sep + "new.txt"}}},
		{"/api/copy", url.Values{"srcServer": {""}, "srcPath": {kept}, "dstServer": {"web"}, "dstPath": {dir + sep + "new.txt"}}},
		{"/api/move", url.Values{"srcServer": {"web"}, "srcPath": {kept}, "dstServer": {"web"}, "dstPath": {dir + sep + "new.txt"}}},
		{"/api/mv", url.Values{"server": {"web"}, "from": {dotted}, "name": {"new.txt"}}},
		{"/api/mv", url.Values{"server": {"web"}, "from": {kept}, "to": {dir + sep + "new.txt"}}},
		{"/api/rm", url.Values{"server": {"web"}, "path": {dotted}}},
		{"/api/chmod", url.Values{"server": {"web"}, "path": {dotted}, "mode": {"600"}}},
		{"/api/duplicate", url.Values{"server": {"web"}, "path": {dotted}}},
		{"/api/write", url.Values{"server": {"web"}, "path": {dotted}}},
		{"/api/extract", url.Values{"server": {"web"}, "path": {dir + sep + "a.zip"}}},
		{"/api/mkdir", url.Values{"server": {"web"}, "dir": {dir}, "name": {"new.txt"}}},
		{"/api/touch", url.Values{"server": {"web"}, "dir": {dir}, "name": {"new.txt"}}},
		{"/api/upload", url.Values{"server": {"web"}, "dir": {dir}, "name": {"new.txt"}}},
		{"/api/compress", url.Values{"server": {"web"}, "dir": {dir}, "name": {"kept.txt"}, "archive": {"new.txt"}, "format": {"zip"}}},
	} {
		code, body := postAPI(t, s, ts.URL, c.endpoint, c.params, ts.URL)
		if code != http.StatusBadRequest || !strings.Contains(body, "components are not allowed") {
			t.Errorf("POST %s %v: %d %s, want 400", c.endpoint, c.params, code, body)
		}
	}
	if data, err := os.ReadFile(kept); err != nil || string(data) != "kept" {
		t.Errorf("the file was changed: %q, %v", data, err)
	}
	if left, _ := os.ReadDir(root); len(left) != 2 {
		t.Errorf("something was written: %v", left)
	}
}
