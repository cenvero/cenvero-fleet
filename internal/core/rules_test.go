// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestRulesAreSavedTogether(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	empty, err := ReadRules(dir)
	if err != nil {
		t.Fatal(err)
	}
	rules := Rules{Never: []string{" rm -rf / ", "", "rm -rf /"}, Ask: []string{"reboot"}, Hide: []string{`pin=\d+`}, HideUsual: true}
	if before, err := SaveRules(dir, rules, &empty); err != nil || !before.equal(empty) {
		t.Fatalf("%+v, %v", before, err)
	}
	got, err := ReadRules(dir)
	if err != nil || !slices.Equal(got.Never, []string{"rm -rf /"}) || !got.equal(rules) {
		t.Fatalf("%+v, %v", got, err)
	}
	// The stores of the command line see the same.
	commands, _ := NewCmdPolicyStore(dir)
	if ok, pattern := commands.MatchDeny("sudo rm -rf /"); !ok || pattern != "rm -rf /" {
		t.Errorf("the command line does not know the rule: %q", pattern)
	}
	output, _ := NewRedactStore(dir)
	if text := output.Redact("pin=1234"); strings.Contains(text, "1234") {
		t.Errorf("shown: %q", text)
	}
	// Somebody was faster, or a pattern is broken: nothing is written.
	if _, err := SaveRules(dir, Rules{}, &empty); !errors.Is(err, ErrRulesChanged) {
		t.Errorf("rules that were changed meanwhile: %v", err)
	}
	if _, err := SaveRules(dir, Rules{Hide: []string{"("}}, nil); err == nil {
		t.Error("a broken pattern was taken")
	}
	if now, _ := ReadRules(dir); !now.equal(rules) {
		t.Errorf("%+v", now)
	}
	for command, want := range map[string]string{"rm -rf / --no-preserve-root": "never rm -rf /", "reboot": "ask reboot", "uptime": "allow "} {
		if result, rule := got.Try(command); result+" "+rule != want {
			t.Errorf("%s: %s %s, want %s", command, result, rule, want)
		}
	}
}

func TestBrokenRulesAreNotTakenForNone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(CmdPolicyPath(dir), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rules, err := ReadRules(dir); err == nil {
		t.Errorf("read %+v", rules)
	}
	if _, err := SaveRules(dir, Rules{HideUsual: true}, nil); err == nil {
		t.Error("a file that cannot be read was replaced")
	}
}

func TestTagGroups(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	none, err := TagGroups(dir)
	if err != nil || none == nil || len(none) != 0 {
		t.Fatalf("%v, %v", none, err)
	}
	groups := []TagGroup{{Name: "Shop", Expr: "app=shop", Color: "blue"}, {Name: "All of production", Expr: "env=prod", Color: "#a0b1c2"}}
	if err := SetTagGroups(dir, groups, &none); err != nil {
		t.Fatal(err)
	}
	if got, err := TagGroups(dir); err != nil || !slices.Equal(got, groups) {
		t.Errorf("%v, %v", got, err)
	}
	if err := SetTagGroups(dir, nil, &none); !errors.Is(err, ErrGroupsChanged) {
		t.Errorf("groups that were changed meanwhile: %v", err)
	}
	for _, bad := range []TagGroup{{Expr: "a=b"}, {Name: "x"}, {Name: "x", Expr: "=b"}, {Name: "a\nb", Expr: "a=b"}, {Name: "x", Expr: "a=b", Color: "url(x)"}, groups[0]} {
		if err := SetTagGroups(dir, append(slices.Clone(groups), bad), nil); err == nil {
			t.Errorf("%+v was taken", bad)
		}
	}
	if got, _ := TagGroups(dir); !slices.Equal(got, groups) {
		t.Errorf("%v", got)
	}
}
