// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package playbook

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const everything = `name: Release the shop
about: Takes one web server after the other.
hosts: role=web
inputs:
  version: {label: Version, default: "4.12"}
  channel: {label: Channel, choices: [stable, beta], default: stable}
  token: {label: Token, secret: deploy-token}
  name: {}
rollout:
  first: 1
  at_once: 25%
  stop_after: 1
  pause: 30s
on_fail: rollback
steps:
  - name: Install the web server
    package: {name: nginx, state: installed}
  - name: More software
    package: {name: [curl, jq], state: latest}
    when: role=web,env=prod
    systems: [linux]
  - name: Its configuration
    file: {to: /etc/nginx/conf.d/shop.conf, from: files/shop.conf, mode: "0644", values: true}
  - name: A note
    file:
      to: /srv/{{version}}/note.txt
      text: |
        Version {{version}} on {{server}}
          indented
  - name: Load the configuration
    service: {name: nginx, state: reloaded, at_boot: true}
    if_changed: [Its configuration, A note]
  - name: Migrate
    check: test -e /srv/shop/.migrated-$version
    apply: /srv/shop/migrate "$version"
    rollback: /srv/shop/migrate --back
    timeout: 5m
    retry: {times: 3, wait: 5s}
    ignore_failure: true
  - name: Updates
    updates: all
  - name: Restart
    restart: if_needed
  - name: It answers
    wait: {url: "http://{{server_address}}/health", status: 200, for: 2m}
  - name: It listens
    wait: {port: 443}
  - name: Look at it
    ask: Is the shop fine on the first server?
`

func TestParseEverything(t *testing.T) {
	pb, comments, err := Parse([]byte(everything))
	if err != nil || comments {
		t.Fatalf("%v, comments %v", err, comments)
	}
	if pb.Title != "Release the shop" || pb.Hosts != "role=web" || pb.OnFail != OnFailRollback || pb.Rollout != (Rollout{1, "25%", 1, "30s"}) || len(pb.Steps) != 11 {
		t.Errorf("%+v", pb)
	}
	if want := []Input{
		{Name: "version", Label: "Version", Default: "4.12", Choices: []string{}},
		{Name: "channel", Label: "Channel", Default: "stable", Choices: []string{"stable", "beta"}},
		{Name: "token", Label: "Token", Choices: []string{}, Secret: "deploy-token"},
		{Name: "name", Label: "name", Choices: []string{}, Required: true},
	}; !reflect.DeepEqual(pb.Inputs, want) {
		t.Errorf("inputs %+v", pb.Inputs)
	}
	for i, want := range []struct {
		kind, summary string
		undo          bool
	}{
		{KindPackage, "Installs nginx", true},
		{KindPackage, "Brings curl and jq up to date", true},
		{KindFile, "Puts files/shop.conf at /etc/nginx/conf.d/shop.conf", true},
		{KindFile, "Writes /srv/4.12/note.txt", true},
		{KindService, "Lets nginx read its settings again, and it starts with the server", true},
		{KindCommand, "Runs a command, unless it is done already", true},
		{KindUpdates, "Installs all updates", false},
		{KindRestart, "Restarts the server if it needs that", false},
		{KindWait, "Waits until http://‹address of the server›/health answers", false},
		{KindWait, "Waits until port 443 is in use", false},
		{KindAsk, "Asks: Is the shop fine on the first server?", false},
	} {
		if s := pb.Steps[i]; s.Kind != want.kind || pb.Summary(i) != want.summary || s.CanUndo() != want.undo {
			t.Errorf("step %d: %s, %q, undo %v; want %+v", i, s.Kind, pb.Summary(i), s.CanUndo(), want)
		}
	}
	if times, wait := pb.Steps[5].retry(); times != 3 || wait.Seconds() != 5 || !pb.Steps[5].optionOn("ignore_failure") {
		t.Errorf("options %+v", pb.Steps[5].Options)
	}
}

// Every file that was valid before there was more than commands still is, and
// means the same.
func TestParseFormerFiles(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		want []Step
	}{
		"plain":         {"name: p\nhosts: role=plesk\nsteps:\n  - name: a\n    check: c\n    apply: x\n    rollback: r\n", []Step{{Name: "a", Fields: map[string]any{"check": "c", "apply": "x", "rollback": "r"}}}},
		"markers":       {"# comment\n---\nname: p\nsteps:\n  - name: a\n    apply: x\n...\n", []Step{{Name: "a", Fields: map[string]any{"apply": "x"}}}},
		"other scalars": {"name: 12\nsteps:\n  - name: true\n    check: ~\n    apply: 5\n    rollback:\n", []Step{{Name: "true", Fields: map[string]any{"apply": "5"}}}},
		"anchors": {"name: p\nsteps:\n  - &a\n    name: a\n    apply: &x |\n      one\n      two\n  - <<: *a\n    name: b\n  - {name: c, apply: *x, check: '{{.Names}} {{nothing}}'}\n",
			[]Step{{Name: "a", Fields: map[string]any{"apply": "one\ntwo\n"}}, {Name: "b", Fields: map[string]any{"apply": "one\ntwo\n"}}, {Name: "c", Fields: map[string]any{"apply": "one\ntwo\n", "check": "{{.Names}} {{nothing}}"}}}},
		"the same name twice": {"name: p\nsteps:\n  - {name: a, apply: x}\n  - {name: a, apply: y}\n", []Step{{Name: "a", Fields: map[string]any{"apply": "x"}}, {Name: "a", Fields: map[string]any{"apply": "y"}}}},
	} {
		pb, _, err := Parse([]byte(tc.text))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for i := range tc.want {
			tc.want[i].Kind, tc.want[i].Options = KindCommand, map[string]any{}
		}
		if !reflect.DeepEqual(pb.Steps, tc.want) || pb.Runnable() != nil {
			t.Errorf("%s: %+v", name, pb.Steps)
		}
	}
	if _, _, err := Parse(nil); err == nil || !strings.Contains(err.Error(), "name is required") {
		t.Errorf("an empty playbook: %v", err)
	}
}

func TestProblems(t *testing.T) {
	step := func(s string) string { return "name: p\nsteps:\n  - name: one\n    apply: x\n  - name: two\n" + s }
	for name, tc := range map[string]struct {
		text, says, field string
		step, line        int
	}{
		"no name":             {"steps:\n  - name: a\n    apply: x\n", "name is required", "title", -1, 1},
		"no bracket":          {"name: x\nsteps: [\n", "something is missing", "", -1, 2},
		"two documents":       {"name: a\n---\nname: b\n", "more than one document", "", -1, 0},
		"unknown at the top":  {"name: p\nhost: x\n", `"host" is not known`, "host", -1, 2},
		"twice":               {"name: p\nname: q\n", "there twice", "", -1, 2},
		"a step without name": {"name: p\nsteps:\n  - apply: x\n", "no name", "name", 0, 3},
		"misspelled":          {step("    apply: y\n    chek: c\n"), `"chek" is not known`, "chek", 1, 7},
		"nothing to do":       {step(""), "does not say what to do", "kind", 1, 5},
		"only a check":        {step("    check: x\n"), "no command to run", "apply", 1, 5},
		"two kinds":           {step("    apply: y\n    updates: all\n"), "does one thing", "kind", 1, 7},
		"unknown field":       {step("    file: {to: /a, text: x, owned: me}\n"), `"owned" is not known`, "owned", 1, 6},
		"from and text":       {step("    file: {to: /a, text: x, from: b}\n"), "only one of from, text", "text", 1, 0},
		"neither":             {step("    file: {to: /a}\n"), "one of from, text", "from", 1, 0},
		"needs":               {step("    wait: {port: 80, status: 200}\n"), "only goes together with url", "status", 1, 0},
		"no whole path":       {step("    file: {to: etc/a, text: x}\n"), "not the whole path", "to", 1, 0},
		"a detour":            {step("    file: {to: /etc/../a, text: x}\n"), "not the whole path", "to", 1, 0},
		"a folder":            {step("    file: {to: /etc/, text: x}\n"), "not the whole path", "to", 1, 0},
		"out of the folder":   {step("    file: {to: /a, from: ../b}\n"), "in the playbook's folder", "from", 1, 0},
		"absolute":            {step("    file: {to: /a, from: /etc/passwd}\n"), "in the playbook's folder", "from", 1, 0},
		"backslash":           {step("    file: {to: /a, from: 'a\\..\\..\\b'}\n"), "in the playbook's folder", "from", 1, 0},
		"a drive":             {step("    file: {to: /a, from: 'C:b'}\n"), "in the playbook's folder", "from", 1, 0},
		"values in from":      {step("    file: {to: /a, from: 'files/{{server}}'}\n"), "cannot have values", "from", 1, 0},
		"mode":                {step("    file: {to: /a, text: x, mode: rw}\n"), "0644", "mode", 1, 0},
		"owner":               {step("    file: {to: /a, text: x, owner: 'a b'}\n"), "name of a user", "owner", 1, 0},
		"package":             {step("    package: {name: 'nginx; reboot'}\n"), "name of a package", "name", 1, 0},
		"package option":      {step("    package: --force\n"), "list of names and values", "", 1, 6},
		"state":               {step("    package: {name: a, state: there}\n"), "not one of installed", "state", 1, 6},
		"service option":      {step("    service: {name: --now, state: running}\n"), "name of a service", "name", 1, 0},
		"service nothing":     {step("    service: {name: nginx}\n"), "say what the service should be", "state", 1, 0},
		"port":                {step("    wait: {port: 70000}\n"), "not a port", "port", 1, 0},
		"url":                 {step("    wait: {url: \"http://a/$(reboot)\"}\n"), "not a web address", "url", 1, 0},
		"scheme":              {step("    wait: {url: 'file:///etc/passwd'}\n"), "not a web address", "url", 1, 0},
		"updates":             {step("    updates: some\n"), `only be "all"`, "what", 1, 6},
		"restart":             {step("    restart: maybe\n"), "not one of", "how", 1, 6},
		"no question":         {step("    ask: ''\n"), "question is missing", "question", 1, 0},
		"no such input":       {step("    ask: 'Is {{verson}} fine?'\n"), `no input "verson"`, "question", 1, 0},
		"half a name":         {step("    ask: 'Is {{version fine?'\n"), "without the name", "question", 1, 0},
		"tags":                {step("    apply: y\n    when: web\n"), "tag expression", "when", 1, 0},
		"a later step":        {step("    apply: y\n    if_changed: two\n"), "no earlier step", "if_changed", 1, 0},
		"system":              {step("    apply: y\n    systems: beos\n"), "not one of linux", "systems", 1, 7},
		"time":                {step("    apply: y\n    timeout: 5\n"), "not a time", "timeout", 1, 7},
		"a long time":         {step("    apply: y\n    timeout: 100h\n"), "24 hours", "timeout", 1, 7},
		"toggle":              {step("    apply: y\n    ignore_failure: maybe\n"), "neither true nor false", "ignore_failure", 1, 7},
		"retry":               {step("    apply: y\n    retry: {times: 0}\n"), "not a number", "retry", 1, 7},
		"rollout":             {"name: p\nrollout: {at_once: 0%}\n", "neither a number of servers", "rollout.at_once", -1, 2},
		"rollout key":         {"name: p\nrollout: {last: 1}\n", "not known", "rollout.last", -1, 2},
		"on_fail":             {"name: p\non_fail: cry\n", "neither stop nor rollback", "on_fail", -1, 2},
		"input PATH":          {"name: p\ninputs: {Path: {}}\n", "changes how programs", "inputs.0.name", -1, 2},
		"input LD_":           {"name: p\ninputs: {a: {}, LD_PRELOAD: {}}\n", "changes how programs", "inputs.1.name", -1, 2},
		"input server":        {"name: p\ninputs: {tag_role: {}}\n", "fills in itself", "inputs.0.name", -1, 2},
		"input name":          {"name: p\ninputs: {my-name: {}}\n", "cannot be the name", "inputs.0.name", -1, 2},
		"default":             {"name: p\ninputs: {a: {choices: [x], default: y}}\n", "not one of the choices", "inputs.0.default", -1, 2},
		"secret and default":  {"name: p\ninputs: {a: {secret: s, default: y}}\n", "neither a default", "inputs.0.secret", -1, 2},
		"input key":           {"name: p\ninputs: {a: {lable: s}}\n", "not known", "inputs.0.lable", -1, 2},
		"a secret elsewhere":  {"name: p\ninputs: {a: {secret: s}}\nsteps:\n  - name: q\n    ask: 'Is it {{a}}?'\n", "only be used in commands", "question", 0, 4},
		"merges itself":       {"name: p\nsteps:\n  - &a\n    name: x\n    <<: *a\n", "", "", 0, 0},
	} {
		_, _, err := Parse([]byte(tc.text))
		var p *Problem
		if !errors.As(err, &p) {
			t.Errorf("%s: accepted (%v)", name, err)
			continue
		}
		if !strings.Contains(p.Reason, tc.says) || p.Field != tc.field && tc.says != "" || p.Step != tc.step || tc.line != 0 && p.Line != tc.line {
			t.Errorf("%s: %q, field %q, step %d, line %d", name, p.Reason, p.Field, p.Step, p.Line)
		}
	}
	_, _, err := Parse([]byte(step("    apply: y\n    chek: c\n")))
	if got := err.Error(); !strings.HasPrefix(got, `playbook "p" step "two" (line 7): "chek" is not known`) {
		t.Errorf("for the command line: %s", got)
	}
	if pb, _, err := Parse([]byte("name: p\nsteps: []\n")); err != nil || pb.Runnable() == nil {
		t.Errorf("without steps: %v, %v", err, pb.Runnable())
	}
}

// What the editor gets, sent back unchanged, is the same playbook.
func TestWriteWhatWasRead(t *testing.T) {
	texts := map[string]string{"everything": everything}
	for _, s := range Starters() {
		texts[s.ID] = string(s.Text)
	}
	for name, text := range texts {
		pb, comments, err := Parse([]byte(text))
		if err != nil || comments {
			t.Fatalf("%s: %v, comments %v", name, err, comments)
		}
		data, err := json.Marshal(pb.Document())
		if err != nil {
			t.Fatal(err)
		}
		var d Document
		if err := json.Unmarshal(data, &d); err != nil {
			t.Fatal(err)
		}
		written, err := Write(d)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		again, _, err := Parse(written)
		if err != nil || !reflect.DeepEqual(again, pb) {
			t.Errorf("%s: %v\n%s", name, err, written)
		}
		if !strings.Contains(string(written), "\nsteps:\n  - name: ") {
			t.Errorf("%s is not written in blocks:\n%s", name, written)
		}
	}
}

func TestWriteFindsProblems(t *testing.T) {
	good := func() Document {
		return Document{Title: "T", Steps: []DocumentStep{{Name: "a", Kind: KindCommand, Fields: map[string]any{"apply": "true"}}, {Name: "b", Kind: KindFile, Fields: map[string]any{"to": "/a", "text": "x"}}}}
	}
	if _, err := Write(good()); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		change func(*Document)
		field  string
		step   int
	}{
		"title":            {func(d *Document) { d.Title = " " }, "title", -1},
		"on_fail":          {func(d *Document) { d.OnFail = "x" }, "on_fail", -1},
		"first":            {func(d *Document) { d.Rollout.First = -1 }, "rollout.first", -1},
		"at once":          {func(d *Document) { d.Rollout.AtOnce = "x" }, "rollout.at_once", -1},
		"input":            {func(d *Document) { d.Inputs = []Input{{Name: "a", Default: "x"}, {Name: "HOME"}} }, "inputs.1.name", -1},
		"input twice":      {func(d *Document) { d.Inputs = []Input{{Name: "a"}, {Name: "a"}} }, "inputs.1.name", -1},
		"kind":             {func(d *Document) { d.Steps[1].Kind = "magic" }, "kind", 1},
		"no name":          {func(d *Document) { d.Steps[1].Name = "" }, "name", 1},
		"to":               {func(d *Document) { d.Steps[1].Fields["to"] = "a" }, "to", 1},
		"no to":            {func(d *Document) { delete(d.Steps[1].Fields, "to") }, "to", 1},
		"unknown field":    {func(d *Document) { d.Steps[1].Fields["two"] = "a" }, "two", 1},
		"unknown option":   {func(d *Document) { d.Steps[0].Options = map[string]any{"wen": "a"} }, "wen", 0},
		"a list in a text": {func(d *Document) { d.Steps[1].Fields["to"] = []any{map[string]any{}} }, "to", 1},
		"timeout":          {func(d *Document) { d.Steps[0].Options = map[string]any{"timeout": "soon"} }, "timeout", 0},
		"retry": {func(d *Document) {
			d.Steps[0].Options = map[string]any{"retry": map[string]any{"times": 2.0, "wait": "x"}}
		}, "retry", 0},
	} {
		d := good()
		tc.change(&d)
		_, err := Write(d)
		var p *Problem
		if !errors.As(err, &p) || p.Field != tc.field || p.Step != tc.step {
			t.Errorf("%s: %+v", name, err)
		}
	}
}

// Texts of any kind survive being written.
func TestWriteKeepsTexts(t *testing.T) {
	for _, text := range []string{"a", "a\nb\n", "a\n\n\n", "\n a\n", "  a\nb", "a \nb", "\ta\n", "a: b # c\n- d", "'\"\\", "ä €\u2028x\n", "yes", "0755", "~", "---\na\n...\n", "a\n\tb\n", "\x07\nx", "{{version}}", "trailing \n", ""} {
		d := Document{Title: "T", Steps: []DocumentStep{{Name: "a", Kind: KindFile, Fields: map[string]any{"to": "/a", "text": text}}}}
		written, err := Write(d)
		if err != nil {
			t.Errorf("%q: %v", text, err)
			continue
		}
		if pb, _, err := Parse(written); err != nil || pb.Steps[0].text("text") != text {
			t.Errorf("%q came back as %q, %v\n%s", text, pb.Steps[0].text("text"), err, written)
		}
	}
	d := Document{Title: "T", Steps: []DocumentStep{{Name: "a", Kind: KindCommand, Fields: map[string]any{"apply": "one\r\ntwo\r\n"}}}}
	if written, err := Write(d); err != nil || strings.Contains(string(written), "\r") || !strings.Contains(string(written), "apply: |\n") {
		t.Errorf("a command from Windows: %v\n%q", err, written)
	}
}

func TestCatalogIsComplete(t *testing.T) {
	kinds, options := Catalog()
	for _, k := range kinds {
		if k.Title == "" || k.About == "" || len(k.Systems) == 0 || k.Fields == nil {
			t.Errorf("%+v", k)
		}
		for _, f := range k.Fields {
			if f.Title == "" || f.Kind == "" || f.Kind == fieldChoice && len(f.Choices) == 0 || f.OneOf != "" && !f.Optional {
				t.Errorf("%s: %+v", k.Kind, f)
			}
			if _, clash := field(options, f.ID); clash {
				t.Errorf("%s.%s is an option, too", k.Kind, f.ID)
			}
		}
		if k.scalar != "" && len(k.Fields) > 1 {
			t.Errorf("%s cannot be written as one value", k.Kind)
		}
	}
}

// A file that is not YAML gets a sentence for people, with the right line.
func TestNotYAML(t *testing.T) {
	const good = "name: p\nsteps:\n  - name: a\n    apply: x\n"
	for name, tc := range map[string]struct {
		text string
		line int
		says string
	}{
		"an open bracket":       {good + "  - name: b\n    package: {name: nginx\n    timeout: 5m\n", 6, "a bracket is not closed"},
		"not indented":          {good + "   - name: b\n     apply: y\n", 5, "not indented like the lines around it"},
		"a colon in a text":     {good + "  - name: b: c\n    apply: y\n", 5, "a text with a colon has to stand in quotes"},
		"a tab":                 {good + "  - name: b\n\tapply: y\n", 6, "not tabs"},
		"a sign":                {good + "  - name: @b\n    apply: y\n", 5, "has to stand in quotes"},
		"an open quote":         {good + "  - name: \"b\n    apply: y\n", 5, "a quote is not closed"},
		"no colon":              {good + "  - name: b\n    apply y\n    timeout: 5m\n", 6, "a colon is missing after a name"},
		"nothing it can expect": {good + "}\n", 5, "something is missing"},
	} {
		_, _, err := Parse([]byte(tc.text))
		var p *Problem
		if !errors.As(err, &p) || p.Hint == "" {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if tc.line != 0 && p.Line != tc.line || !strings.Contains(p.Sentence(), tc.says) || !strings.Contains(p.Sentence(), "cannot be read: ") || strings.Contains(p.Sentence(), p.Hint) || !strings.Contains(p.Error(), p.Hint) {
			t.Errorf("%s: %q, line %d (%s)", name, p.Sentence(), p.Line, p.Hint)
		}
	}
}
