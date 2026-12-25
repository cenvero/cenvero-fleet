// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// recordingAgent answers file.stat and file.read for one file and records
// the path of every request, so a test can see what reached a server.
type recordingAgent struct {
	mu      sync.Mutex
	content []byte
	dir     bool
	paths   []string
	reads   int
}

func (f *recordingAgent) call(_ context.Context, _ string, env proto.Envelope) (proto.Envelope, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch env.Action {
	case proto.ActionFileStat:
		p, err := proto.DecodePayload[proto.FileStatPayload](env.Payload)
		if err != nil {
			return proto.Envelope{}, err
		}
		f.paths = append(f.paths, p.Path)
		entry := proto.FileEntry{Name: "f", Path: p.Path, Size: int64(len(f.content)), Mode: 0o644, Type: proto.FileEntryTypeRegular}
		if f.dir {
			entry.IsDir, entry.Type = true, proto.FileEntryTypeDirectory
		}
		return proto.Envelope{Payload: proto.FileStatResult{Entry: entry}}, nil
	case proto.ActionFileRead:
		p, err := proto.DecodePayload[proto.FileReadPayload](env.Payload)
		if err != nil {
			return proto.Envelope{}, err
		}
		f.paths = append(f.paths, p.Path)
		f.reads++
		size := int64(len(f.content))
		data := f.content[min(p.Offset, size):min(p.Offset+p.Length, size)]
		sum := sha256.Sum256(data)
		return proto.Envelope{Payload: proto.FileReadResult{
			Offset: p.Offset, Length: int64(len(data)), Data: data, SHA256: hex.EncodeToString(sum[:]), EOF: p.Offset+p.Length >= size,
		}}, nil
	}
	f.paths = append(f.paths, env.Action)
	return proto.Envelope{Error: &proto.Error{Code: "refused", Message: "refused by the test"}}, nil
}

func (f *recordingAgent) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.paths)
}

// setupRecordingAgent makes a controller with one server per entry of servers
// (name to observed OS), all answered by the same agent.
func setupRecordingAgent(t *testing.T, content string, servers map[string]string) (string, *recordingAgent) {
	t.Helper()
	t.Setenv("FLEET_TOKEN", "")
	dir := newServerCommandTestConfig(t)
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name, goos := range servers {
		if err := app.AddServer(core.ServerRecord{Name: name, Address: "127.0.0.1", Port: 1, Mode: transport.ModeReverse}); err != nil {
			t.Fatal(err)
		}
		if err := app.UpdateServer(name, func(s *core.ServerRecord) error { s.Observed.OS = goos; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	_ = app.Close()
	fake := &recordingAgent{content: []byte(content)}
	openAppHook = func(a *core.App) { a.ReverseRPCContext = fake.call }
	t.Cleanup(func() { openAppHook = nil })
	return dir, fake
}

// #98: Git Bash turns /etc/hosts into C:/Program Files/Git/etc/hosts. Every
// command that takes a remote path refuses that for a Linux server before
// anything is sent, and says what to type.
func TestRewrittenRemotePathsAreRefused(t *testing.T) {
	dir, fake := setupRecordingAgent(t, "x\n", map[string]string{"web": "linux", "db": "linux"})
	local := filepath.Join(t.TempDir(), "local.txt")
	if err := os.WriteFile(local, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	const bad = "C:/Program Files/Git/etc/hosts"
	for _, args := range [][]string{
		{"file", "list", "web", bad},
		{"file", "stat", "web", bad},
		{"file", "cat", "web", bad},
		{"file", "tail", "web", bad},
		{"file", "view", "web", bad},
		{"file", "edit", "web", bad, "--old", "a", "--new", "b"},
		{"file", "edit", "web", bad, "--undo", "--force"},
		{"file", "diff", "web:/a", "db:" + bad},
		{"file", "upload", "web", local, bad},
		{"file", "upload", "-r", "web", filepath.Dir(local), bad},
		{"file", "download", "web", bad, local},
		{"file", "copy", "web:" + bad, "db:/a"},
		{"file", "copy", "web:/a", "db:" + bad},
		{"file", "move", "web:" + bad, "db:/a"},
		{"cp", "web:/a", "db:" + bad},
		{"file", "compress", "web", bad, "hosts"},
		{"file", "compress", "web", "/etc/a.zip", bad},
		{"file", "extract", "web", `c:\Program Files\Git\srv\a.zip`},
		{"file", "mkdir", "web", bad},
		{"file", "rm", "web", bad, "--recursive"},
		{"file", "mv", "web", bad, "/b"},
		{"file", "mv", "web", "/a", bad},
		{"file", "defaults", "set", "web", "--remote-dir", bad},
		{"sync", "web", filepath.Dir(local), bad, "--dry-run"},
		{"drift", "capture", "web", "--paths", bad},
	} {
		before := len(fake.seen())
		_, _, _, err := runRoot(t, dir, "", args...)
		if err == nil {
			t.Errorf("%v: accepted", args)
			continue
		}
		for _, want := range []string{"Program Files", "Git Bash", "//etc/", "MSYS_NO_PATHCONV=1"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%v: error lacks %q: %v", args, want, err)
			}
		}
		// `diff` reads the first file before it looks at the second.
		if sent := fake.seen()[before:]; len(sent) != 0 && args[1] != "diff" {
			t.Errorf("%v: %q reached the server", args, sent)
		}
	}
}

// Drive paths stay what they are for a Windows server and for one whose OS is
// not known, and //etc/hosts is /etc/hosts on a server that is not Windows.
func TestRemotePathArg(t *testing.T) {
	dir, _ := setupRecordingAgent(t, "", map[string]string{"lin": "linux", "mac": "darwin", "win": "windows", "new": ""})
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	for _, c := range []struct{ server, in, want string }{
		{"lin", "/etc/hosts", "/etc/hosts"},
		{"lin", "//etc/hosts", "/etc/hosts"},
		{"mac", "///etc//hosts/", "/etc//hosts/"},
		{"lin", "name.txt", "name.txt"},
		{"lin", "a:b", "a:b"},
		{"win", "C:/data/x", "C:/data/x"},
		{"win", `//nas/share/x`, `//nas/share/x`},
		{"new", `C:\data\x`, `C:\data\x`},
		{"new", "//nas/share/x", "//nas/share/x"},
		{"unknown-server", "C:/x", "C:/x"},
	} {
		got, err := remotePathArg(app, c.server, c.in)
		if err != nil || got != c.want {
			t.Errorf("remotePathArg(%s, %q) = %q, %v; want %q", c.server, c.in, got, err, c.want)
		}
	}
	if _, err := remotePathArg(app, "lin", "c:\\x\x1b[2J"); err == nil || strings.Contains(err.Error(), "\x1b") {
		t.Errorf("drive path with an escape sequence: %v", err)
	}
}

// The spelling Git Bash leaves alone reaches the server as the real path.
func TestDoubleSlashPathReachesTheServer(t *testing.T) {
	dir, fake := setupRecordingAgent(t, "one\ntwo\n", map[string]string{"web": "linux"})
	out, _, _, err := runRoot(t, dir, "", "file", "cat", "web", "//etc/hosts")
	if err != nil || out != "one\ntwo\n" {
		t.Fatalf("cat: %q, %v", out, err)
	}
	local := filepath.Join(t.TempDir(), "hosts")
	if _, _, _, err := runRoot(t, dir, "", "file", "download", "web://etc/hosts", local); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(local); err != nil || string(data) != "one\ntwo\n" {
		t.Fatalf("downloaded %q, %v", data, err)
	}
	for _, p := range fake.seen() {
		if p != "/etc/hosts" {
			t.Errorf("the server was asked for %q", p)
		}
	}
}

func TestUploadDestination(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"":                 "",
		"/srv/app":         "/srv/app",
		"web:/srv/app":     "/srv/app",
		"web:/srv/a:b":     "/srv/a:b",
		"web://srv/app":    "//srv/app",
		"/srv/a:b":         "/srv/a:b",
		`C:\data\app`:      `C:\data\app`,
		"D:/data/app":      "D:/data/app",
		"web:C:/data/app/": "C:/data/app/",
	} {
		if got, err := uploadDestination("web", in); err != nil || got != want {
			t.Errorf("uploadDestination(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"db:/srv/app", "web:", "WEB:/srv/app"} {
		if got, err := uploadDestination("web", in); err == nil {
			t.Errorf("uploadDestination(%q) = %q, want an error", in, got)
		}
	}
}

// `file upload web x web:/path` goes to /path, and a destination on another
// server is an error before anything is sent.
func TestUploadToServerPath(t *testing.T) {
	dir, fake := setupRecordingAgent(t, "", map[string]string{"web": "linux", "db": "linux"})
	local := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(local, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runRoot(t, dir, "", "file", "upload", "web", local, "db:/srv/x"); err == nil || !strings.Contains(err.Error(), "another server") {
		t.Fatalf("destination on another server: %v", err)
	}
	if sent := fake.seen(); len(sent) != 0 {
		t.Fatalf("%q reached the server", sent)
	}
	var target string
	openAppHook = func(a *core.App) {
		a.ReverseRPCContext = func(ctx context.Context, server string, env proto.Envelope) (proto.Envelope, error) {
			if p, err := proto.DecodePayload[proto.FileOpenWritePayload](env.Payload); err == nil && env.Action == proto.ActionFileOpenWrite {
				target = server + " " + p.Path
			}
			return fake.call(ctx, server, env)
		}
	}
	if _, _, _, err := runRoot(t, dir, "", "file", "upload", "web", local, "web:/srv/x"); err == nil {
		t.Fatal("the test's agent refuses uploads, but the command succeeded")
	}
	if target != "web /srv/x" {
		t.Fatalf("uploaded to %q, want web /srv/x", target)
	}
}
