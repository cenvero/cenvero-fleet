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
	"github.com/cenvero/fleet/internal/runs"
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

// What was requested is what is shown and what runs, whatever becomes of the folder
// meanwhile. A program of Ansible obeys the folder it is started in, even to say its
// version, so none is started before somebody has approved the copy, and then only
// in it.
func TestTheCopyIsShownAndRuns(t *testing.T) {
	f := newFixture(t)
	f.noteStarts()
	f.config("[defaults]\nforks = 7\ninterpreter_python = /opt/python\n")
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("tasks.txt", "requested\n")
	write("vars.yml", "a: 1\n")
	if err := os.Symlink("tasks.txt", filepath.Join(f.dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	const script = "cat link.txt > \"$OUT/used\"\nstats '\"web-01\":{\"ok\":1}'\n"
	plan, err := f.engine.Plan(Request{Playbook: f.playbook(script), Servers: []string{"web-01"}, ExtraVars: []string{"@" + filepath.Join(f.dir, "vars.yml")}})
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.engine.Stage(plan, core.ApprovalOrigin{Operator: "token:bot"})
	if err != nil {
		t.Fatal(err)
	}
	approval, err := core.NewApprovalStore(f.app.ConfigDir).Get(run.ApprovalID)
	if err != nil || len(approval.Ansible.Shown) != 1 || approval.Ansible.Shown[0].Value != "interpreter_python = /opt/python" {
		t.Errorf("what is somewhere else: %+v, %v", approval.Ansible, err)
	}
	shown := func() *runs.Requested {
		t.Helper()
		d, err := f.engine.Detail(run.ID)
		if err != nil || d.Requested == nil {
			t.Fatalf("%+v, %v", d, err)
		}
		return d.Requested
	}
	r := shown()
	var files []string
	for _, file := range r.Files {
		files = append(files, file.Path+file.Link)
	}
	if r.Changed || !strings.HasSuffix(r.Playbook, script) || strings.Join(files, " ") != "project/ansible.cfg project/link.txttasks.txt project/tasks.txt project/vars.yml vars-0.yml" || r.Files[2].Bytes != 10 {
		t.Errorf("%+v", r)
	}

	f.config("[defaults]\ncollections_path = ./collections\n")
	write("tasks.txt", "something else\n")
	if r := shown(); !r.Changed || r.ChangedNote != "" {
		t.Errorf("the folder is another one now: %+v", r)
	}
	if starts := f.noted("starts"); len(starts) != 0 {
		t.Fatalf("started for a request: %q", starts)
	}
	active, err := f.engine.Approve(context.Background(), run.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if done := active.Wait(); done.State != StateSucceeded {
		t.Fatalf("%+v", done)
	}
	if used := f.wrote("used"); used != "requested\n" {
		t.Errorf("used %q", used)
	}
	starts := f.noted("starts")
	if len(starts) != 3 {
		t.Errorf("starts: %q", starts)
	}
	for _, start := range append(starts, f.noted("configs")...) {
		if !strings.Contains(start, filepath.Join(run.ID, "requested", "project")) || strings.Contains(start, "collections_path") {
			t.Errorf("not in the copy: %s", start)
		}
	}
	// The copy is gone, and what was found out in it is not remembered.
	if _, err := f.engine.Copy(run.ID); err == nil {
		t.Error("the copy is still there")
	}
	if known, _ := os.ReadFile(filepath.Join(f.engine.dir, "probes.json")); strings.Contains(string(known), "requested") {
		t.Errorf("remembered: %s", known)
	}
}

// The text of a link decides whether it stays in the copy: what is there at the
// moment can be something else later.
func TestAnApprovalNeedsLinksThatStayInTheCopy(t *testing.T) {
	f := newFixture(t)
	path := f.playbook("")
	for _, dir := range []string{"roles/deep/er", "elsewhere"} {
		if err := os.MkdirAll(filepath.Join(f.dir, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../..", filepath.Join(f.dir, "roles/deep/top")); err != nil {
		t.Fatal(err)
	}
	up := strings.Repeat("../", 40)
	for link, good := range map[string]bool{
		"er": true, "../../elsewhere": true, "not-there": true, "top/roles": true,
		"../../../project": false, "../../../not-there": false, up + strings.TrimPrefix(f.dir, "/") + "/elsewhere": false, f.dir + "/elsewhere": false,
		"top/../out/not-there": false, // its text stays inside, but not the way that top leads
	} {
		name := filepath.Join(f.dir, "roles/deep/link")
		if err := os.Symlink(link, name); err != nil {
			t.Fatal(err)
		}
		run, err := f.stage(path)
		if (err == nil) != good || !good && !strings.Contains(err.Error(), "roles/deep/link is a link that leads out") {
			t.Errorf("%q: %v", link, err)
		}
		if err == nil {
			_ = f.engine.Reject(run.ID)
		}
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	if left, err := os.ReadDir(f.engine.Runs.Dir); err != nil || len(left) != 4 {
		t.Errorf("a request that was refused left something behind: %v, %v", left, err)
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
		"roles_path = {{CWD}}/roles:sub/../roles":                        false,
		"roles_path = {{CWD}}/../project/roles":                          true,
		"library = ../project/library":                                   true,
		"library = ../not-there":                                         true,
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

// The policy as it is now judges what runs, not what the folder has by now.
func TestThePolicyJudgesTheCopy(t *testing.T) {
	f := newFixture(t)
	f.noteStarts()
	run, err := f.stage(f.playbook("echo forbidden-by-now\n"))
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
	if _, err := f.engine.Approve(context.Background(), run.ID, nil); err == nil || !strings.Contains(err.Error(), "deny pattern") {
		t.Errorf("%v", err)
	}
	if starts := f.noted("starts"); len(starts) != 0 {
		t.Errorf("started: %q", starts)
	}
	if _, err := f.engine.Copy(run.ID); err != nil {
		t.Errorf("the request still waits, but its copy is gone: %v", err)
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
	active, err := f.engine.Approve(context.Background(), run.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	active.Wait()
	if _, err := os.Stat(filepath.Join(f.out, "ran")); err == nil {
		t.Error("code of the changed folder ran")
	}
}
