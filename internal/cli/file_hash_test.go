// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

// #99: `file stat --sha256` adds the hash to the metadata, and `file view
// --sha-only` prints nothing else.
func TestFileHashes(t *testing.T) {
	content := "a\x00binary file\n"
	dir, fake := setupRecordingAgent(t, content, map[string]string{"web": "linux"})
	raw := sha256.Sum256([]byte(content))
	want := hex.EncodeToString(raw[:])

	out, _, _, err := runRoot(t, dir, "", "file", "stat", "web", "/srv/f", "--sha256")
	if err != nil {
		t.Fatal(err)
	}
	var stat struct {
		Path   string `json:"path"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	}
	if err := json.Unmarshal([]byte(out), &stat); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if stat.Path != "/srv/f" || stat.Size != int64(len(content)) || stat.SHA256 != want {
		t.Errorf("stat --sha256 = %+v, want sha256 %s", stat, want)
	}
	if out, _, _, err := runRoot(t, dir, "", "file", "stat", "web", "/srv/f"); err != nil || strings.Contains(out, "sha256") {
		t.Errorf("plain stat: %v\n%s", err, out)
	}
	if out, _, _, err := runRoot(t, dir, "", "file", "view", "web:/srv/f", "--sha-only"); err != nil || out != want+"\n" {
		t.Errorf("view --sha-only = %q, %v; want only %s", out, err, want)
	}
	for _, flag := range []string{"--json", "--lines=1:2"} {
		if _, _, _, err := runRoot(t, dir, "", "file", "view", "web:/srv/f", "--sha-only", flag); err == nil {
			t.Errorf("--sha-only with %s was accepted", flag)
		}
	}

	fake.dir = true
	out, _, _, err = runRoot(t, dir, "", "file", "stat", "web", "/srv", "--sha256")
	if err == nil || !strings.Contains(err.Error(), "/srv is a directory") || strings.TrimSpace(strings.Split(out, "Usage:")[0]) != "" {
		t.Errorf("stat --sha256 of a directory: %v\n%s", err, out)
	}
}
