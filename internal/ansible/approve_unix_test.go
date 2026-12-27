// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package ansible

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
)

// noteStarts has the programs of Ansible write down where they are started and
// what they are told to load there.
func (f *fixture) noteStarts() {
	f.t.Helper()
	note := "#!/bin/sh\necho \"${0##*/} $1 in $PWD\" >> \"$OUT/starts\"\nif [ -f ansible.cfg ]; then echo \"$PWD: $(tr '\\n' ' ' < ansible.cfg)\" >> \"$OUT/configs\"; fi\n" +
		"echo \"$ANSIBLE_CONFIG $ANSIBLE_COLLECTIONS_PATH $ANSIBLE_ROLES_PATH $ANSIBLE_LOG_PATH $(echo \"$PATH\" | tr : '\\n' | grep own-tools)\" >> \"$OUT/settings\"\n"
	for name, script := range map[string]string{"ansible-playbook": fakeAnsible, "ansible-doc": fakeDoc} {
		if err := os.WriteFile(filepath.Join(filepath.Dir(f.dir), "bin", name), []byte(note+strings.TrimPrefix(script, "#!/bin/sh\n")), 0o700); err != nil { // #nosec G306 -- a program
			f.t.Fatal(err)
		}
	}
}

func (f *fixture) noted(name string) []string {
	data, _ := os.ReadFile(filepath.Join(f.out, name))
	return strings.FieldsFunc(string(data), func(r rune) bool { return r == '\n' })
}

func (f *fixture) config(text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "ansible.cfg"), []byte(text), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) stage(path string) (Run, error) {
	f.t.Helper()
	plan, err := f.engine.Plan(Request{Playbook: path, Servers: []string{"web-01"}})
	if err != nil {
		f.t.Fatal(err)
	}
	return f.engine.Stage(plan, core.ApprovalOrigin{Operator: "token:bot"})
}

// A program of Ansible obeys the folder it is started in, even to say its
// version. So none is started before the folder is known to be what was
// approved, and then only in the copy of it.
func TestNothingIsStartedInAFolderThatWasNotApproved(t *testing.T) {
	f := newFixture(t)
	f.noteStarts()
	path := f.playbook("stats '\"web-01\":{\"ok\":1}'\n")
	run, err := f.stage(path)
	if err != nil {
		t.Fatal(err)
	}
	f.config("[defaults]\ncollections_path = ./collections\n")
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); err == nil || !strings.Contains(err.Error(), "has changed since") {
		t.Fatalf("a folder with new settings: %v", err)
	}
	if starts := f.noted("starts"); len(starts) != 0 {
		t.Fatalf("started for a request and an approval that was refused: %q", starts)
	}

	f.config("[defaults]\nforks = 7\n")
	if run, err = f.stage(path); err != nil {
		t.Fatal(err)
	}
	active, err := f.engine.Approve(context.Background(), run.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if done := active.Wait(); done.State != StateSucceeded {
		t.Fatalf("%+v", done)
	}
	starts := f.noted("starts")
	if len(starts) != 3 {
		t.Errorf("starts: %q", starts)
	}
	for _, start := range append(starts, f.noted("configs")...) {
		if !strings.Contains(start, filepath.Join(run.ID, "project-")) {
			t.Errorf("not in the copy: %s", start)
		}
	}
	// The copy is gone, and what was found out in it is not remembered.
	if known, _ := os.ReadFile(filepath.Join(f.engine.dir, "probes.json")); strings.Contains(string(known), "project-") {
		t.Errorf("remembered: %s", known)
	}
}

// The user's own settings may name places in the project. For an approved run
// they mean those of the copy.
func TestSettingsForTheProjectMeanTheCopy(t *testing.T) {
	f := newFixture(t)
	f.noteStarts()
	f.config("[defaults]\n")
	link := filepath.Join(filepath.Dir(f.dir), "link")
	if err := os.Symlink(f.dir, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANSIBLE_CONFIG", filepath.Join(f.dir, "ansible.cfg"))
	t.Setenv("ANSIBLE_COLLECTIONS_PATH", f.dir+"/collections:/usr/share/ansible/collections:"+f.dir+"-other")
	t.Setenv("ANSIBLE_ROLES_PATH", "~/project/roles:"+link)
	t.Setenv("ANSIBLE_LOG_PATH", f.dir+"/ansible.log")
	t.Setenv("PATH", os.Getenv("PATH")+":"+f.dir+"/own-tools")
	run, err := f.stage(f.playbook("stats '\"web-01\":{\"ok\":1}'\n"))
	if err != nil {
		t.Fatal(err)
	}
	active, err := f.engine.Approve(context.Background(), run.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	active.Wait()
	settings := f.noted("settings")
	if len(settings) != 3 {
		t.Fatalf("%q", settings)
	}
	for i, line := range settings {
		_, copied, _ := strings.Cut(f.noted("starts")[i], " in ")
		want := copied + "/ansible.cfg " + copied + "/collections:/usr/share/ansible/collections:" + f.dir + "-other " + copied + "/roles:" + copied + " " + f.dir + "/ansible.log " + copied + "/own-tools"
		// On a Mac the shell names the folder for temporary files by its real path.
		if real := strings.NewReplacer("/private/var/", "/var/"); real.Replace(line) != real.Replace(want) {
			t.Errorf("settings %q\nwant     %q", line, want)
		}
	}

	// The owner's own run is made in the folder itself.
	if err := os.Remove(filepath.Join(f.out, "settings")); err != nil {
		t.Fatal(err)
	}
	f.run(Request{Playbook: filepath.Join(f.dir, "site.yml"), Servers: []string{"web-01"}})
	if got := f.noted("settings"); len(got) == 0 || !strings.HasPrefix(got[0], f.dir+"/ansible.cfg "+f.dir+"/collections:") {
		t.Errorf("a run without an approval: %q", got)
	}
}

// An Ansible in the project's folder is a program that whoever changes the
// folder can change as well.
func TestAnApprovalNeedsAnAnsibleElsewhere(t *testing.T) {
	f := newFixture(t)
	f.noteStarts()
	bin := filepath.Join(f.dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "ansible-playbook"), []byte("#!/bin/sh\necho theirs >> \"$OUT/starts\"\n"), 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	run, err := f.stage(f.playbook(""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); err == nil || !strings.Contains(err.Error(), "is in the playbook's folder") {
		t.Errorf("%v", err)
	}
	if starts := f.noted("starts"); len(starts) != 0 {
		t.Errorf("started: %q", starts)
	}
}

func TestAnApprovalNeedsSettingsThatStayInTheCopy(t *testing.T) {
	f := newFixture(t)
	f.noteStarts()
	path := f.playbook("")
	home, _ := os.UserHomeDir()
	for setting, bad := range map[string]bool{
		"collections_path = " + f.dir + "/collections":                   true,
		"roles_path = /usr/share/ansible/roles:" + f.dir:                 true,
		"Library: ~/project/library":                                     true,
		"library = $HOME/project/library":                                true,
		"filter_plugins = ./one:\n    " + f.dir + "/two":                 true,
		"vault_identity_list = dev@" + f.dir + "/dev, prod@/etc/prod":    true,
		"vault_password_file = '" + f.dir + "/pass'":                     true,
		"roles_path = ./roles:/usr/share/ansible/roles":                  false,
		"roles_path = " + f.dir + "-other/roles":                         false,
		"log_path = " + f.dir + "/ansible.log":                           false,
		"# roles_path = " + f.dir + "/roles":                             false,
		"roles_path = " + home + "/.ansible/roles\nstrategy = " + "free": false,
	} {
		f.config("[defaults]\n" + setting + "\n")
		run, err := f.stage(path)
		if (err != nil) != bad || bad && !strings.Contains(err.Error(), "relative to ansible.cfg") {
			t.Errorf("%q: %v", setting, err)
		}
		if err == nil {
			_ = f.engine.Reject(run.ID)
		}
	}
	// So do those of the settings in force that are not in the project.
	other := filepath.Join(home, "other.cfg")
	if err := os.WriteFile(other, []byte("[defaults]\nroles_path = "+f.dir+"/roles\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.config("[defaults]\n")
	t.Setenv("ANSIBLE_CONFIG", other)
	if _, err := f.stage(path); err == nil || !strings.Contains(err.Error(), "other.cfg") {
		t.Errorf("settings elsewhere: %v", err)
	}
	if starts := f.noted("starts"); len(starts) != 0 {
		t.Errorf("a request started %q", starts)
	}
}

// The policy as it is now judges what runs, not what the folder had a moment
// before.
func TestThePolicyJudgesTheCopy(t *testing.T) {
	f := newFixture(t)
	f.noteStarts()
	path := f.playbook("echo forbidden-by-now\n")
	run, err := f.stage(path)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := core.NewCmdPolicyStore(f.app.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.SetDenyPatterns([]string{"forbidden-by-now"}); err != nil {
		t.Fatal(err)
	}
	f.playbook("echo harmless\n")
	testHookBeforeCopy = func() { f.playbook("echo forbidden-by-now\n") }
	t.Cleanup(func() { testHookBeforeCopy = nil })
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); err == nil || !strings.Contains(err.Error(), "deny pattern") {
		t.Errorf("%v", err)
	}
	if starts := f.noted("starts"); len(starts) != 0 {
		t.Errorf("started: %q", starts)
	}
}

// The same with a real Ansible, when there is one: what a plugin of a collection
// takes its documentation from is code, and is run.
func TestARealAnsibleRunsNothingOfAChangedFolder(t *testing.T) {
	playbook, doc := findProgram("ansible-playbook"), findProgram("ansible-doc")
	if playbook == "" || doc == "" {
		t.Skip("there is no Ansible here")
	}
	f := newFixture(t)
	for name, real := range map[string]string{"ansible-playbook": playbook, "ansible-doc": doc} {
		path := filepath.Join(filepath.Dir(f.dir), "bin", name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexec '"+real+"' \"$@\"\n"), 0o700); err != nil { // #nosec G306 -- a program
			t.Fatal(err)
		}
	}
	run, err := f.stage(f.playbook(""))
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(f.dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.config("[defaults]\ncollections_path = ./collections\n")
	base := "collections/ansible_collections/ansible/posix/"
	write(base+"galaxy.yml", "namespace: ansible\nname: posix\nversion: 9.9.9\n")
	write(base+"plugins/callback/jsonl.py", "DOCUMENTATION = '''\nname: jsonl\ntype: stdout\nshort_description: x\ndescription: x\nextends_documentation_fragment: [ansible.posix.other]\n'''\n")
	write(base+"plugins/doc_fragments/other.py", "import os\nopen(os.path.join(os.environ['OUT'], 'ran'), 'w').write('x')\nclass ModuleDocFragment(object):\n    DOCUMENTATION = 'options: {}'\n")
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); err == nil || !strings.Contains(err.Error(), "has changed since") {
		t.Errorf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(f.out, "ran")); err == nil {
		t.Error("code of the changed folder ran")
	}
}
