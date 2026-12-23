// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
)

// TestNotifySigningSecret: the secret comes from a file or standard input and
// no notify command prints it.
func TestNotifySigningSecret(t *testing.T) {
	const secret = "a-long-enough-signing-secret"
	dir := t.TempDir()
	if _, err := core.Initialize(core.InitOptions{ConfigDir: dir, Alias: "fleet", DefaultMode: "direct", CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: "notify-only"}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "hook-secret")
	if err := os.WriteFile(file, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(stdin string, args ...string) (string, error) {
		cmd := newNotifyCommand(&dir)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetIn(strings.NewReader(stdin))
		cmd.SetArgs(args)
		err := cmd.Execute()
		if strings.Contains(out.String(), secret) {
			t.Fatalf("%v printed the secret:\n%s", args, out.String())
		}
		return out.String(), err
	}
	for i, c := range []struct{ stdin, path string }{{"", file}, {secret + "\n", "-"}} {
		url := "https://example.com/hook" + strings.Repeat("x", i)
		if _, err := run(c.stdin, "add", "webhook", url, "--on", "alert", "--signing-secret-file", c.path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := run("", "add", "webhook", "https://example.com/plain", "--on", "alert"); err != nil {
		t.Fatal(err)
	}
	targets, err := core.NewNotifyStore(dir).List()
	if err != nil || len(targets) != 3 || targets[0].Secret != secret || targets[1].Secret != secret || targets[2].Secret != "" {
		t.Fatalf("stored targets are wrong (%d, %v)", len(targets), err)
	}
	out, err := run("", "list")
	if err != nil || !strings.Contains(out, "SIGNED") || strings.Count(out, "yes") != 2 {
		t.Fatalf("list = %v\n%s", err, out)
	}
	if _, err := run("tiny\n", "add", "webhook", "https://example.com/other", "--on", "alert", "--signing-secret-file", "-"); err == nil {
		t.Fatal("a short secret was accepted")
	}
	if _, err := run("", "rm", "0"); err != nil {
		t.Fatal(err)
	}
}
