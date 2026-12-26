// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/ansible"
	"github.com/cenvero/fleet/internal/core"
	"github.com/spf13/cobra"
)

func TestScopedAnsibleRequest(t *testing.T) {
	configDir := newServerCommandTestConfig(t)
	app, err := openApp(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	for _, name := range []string{"web-01", "db-01"} {
		if err := app.AddServer(core.ServerRecord{Name: name, Address: "192.0.2.1", Mode: "direct", Port: 2222, User: "cenvero-agent"}); err != nil {
			t.Fatal(err)
		}
	}
	token, err := core.NewTokenStore(configDir).Create(core.Token{Name: "bot", Servers: []string{"web-01"}, DestructiveAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_TOKEN", token.ID)
	playbook := filepath.Join(t.TempDir(), "site.yml")
	if err := os.WriteFile(playbook, []byte("- hosts: all\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{Use: "run"}
	for name, tc := range map[string]struct {
		req  ansible.Request
		says string
	}{
		"in scope":        {ansible.Request{Playbook: playbook, Servers: []string{"web-01"}}, ""},
		"another server":  {ansible.Request{Playbook: playbook, Servers: []string{"db-01"}}, "not in this token's scope"},
		"every server":    {ansible.Request{Playbook: playbook, All: true}, "not in this token's scope"},
		"a secret":        {ansible.Request{Playbook: playbook, Servers: []string{"web-01"}, BecomePasswordSecret: "pw"}, "allowed-secrets"},
		"fleet's own":     {ansible.Request{Playbook: core.TokensPath(configDir), Servers: []string{"web-01"}}, "denied"},
		"fleet's as vars": {ansible.Request{Playbook: playbook, Servers: []string{"web-01"}, ExtraVars: []string{"@" + core.TokensPath(configDir)}}, "denied"},
	} {
		err := scopedAnsibleRequest(cmd, configDir, app, token, tc.req)
		if (err == nil) != (tc.says == "") || err != nil && !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if runtime.GOOS == "windows" {
		return // staging says that Ansible does not run there
	}
	// What the token may ask for is only ever staged.
	root := NewRootCommand()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"--config-dir", configDir, "ansible", "run", playbook, "--servers", "web-01"})
	if err := root.Execute(); err != nil || !strings.Contains(out.String(), "needs an operator's approval") {
		t.Fatalf("%v\n%s", err, out.String())
	}
	approvals, err := core.NewApprovalStore(configDir).List()
	if err != nil || len(approvals) != 1 || approvals[0].Ansible == nil || approvals[0].RequestedToken != token.Hash {
		t.Fatalf("%+v, %v", approvals, err)
	}
}

func TestAnsiblePrinter(t *testing.T) {
	var out bytes.Buffer
	p := newAnsiblePrinter(&out)
	for _, e := range []ansible.Event{
		{Play: &ansible.Play{Name: "Web"}},
		{Task: &ansible.Task{Name: "meta"}},
		{Task: &ansible.Task{Name: "copy it"}},
		{Result: &ansible.Result{Server: "web-01", Status: ansible.StatusChanged, Stdout: "not shown", Diff: "-a\n+b\n"}},
		{Result: &ansible.Result{Server: "web-02", Status: ansible.StatusFailed, Message: "no room", Stderr: "why"}},
	} {
		p.event(e)
	}
	want := "\nPLAY Web\n\nTASK copy it\n  changed     web-01\n      -a\n      +b\n  FAILED      web-02\n      no room\n      why\n"
	if out.String() != want {
		t.Fatalf("%q\nwant %q", out.String(), want)
	}
}
