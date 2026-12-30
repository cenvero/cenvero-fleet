// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ansible

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
	"github.com/cenvero/fleet/internal/safetext"
)

// Engine runs playbooks for one config dir. What it shares with the engine for
// Fleet's own playbooks is in the Keeper.
type Engine struct {
	*runs.Keeper
	app *core.App
	dir string // <config dir>/data/ansible
	// fleet is the binary Ansible calls back, and stream reaches a server.
	fleet  string
	stream streamer
}

// New returns an engine. source says where its runs come from.
func New(app *core.App, source string) (*Engine, error) {
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.EvalSymlinks(executable)
	}
	if err != nil {
		return nil, fmt.Errorf("find the fleet program: %w", err)
	}
	k := runs.NewKeeper(app, source, "ansible", "ansible", false)
	return &Engine{Keeper: k, app: app, dir: k.Dir, fleet: executable, stream: app.StreamExec}, nil
}

// Plan is a request that has been looked at: what it would do, where.
type Plan struct {
	Request  Request
	Project  string
	Name     string
	Config   string
	Servers  []string
	Digest   string
	Note     string // why there is no digest
	Warnings []string
	Confirm  string // why the policy wants a confirmation, "" if it does not

	project   project
	inventory Inventory
}

// Plan resolves a request and applies the command policy to it. A run the
// policy forbids is a *DeniedError.
func (e *Engine) Plan(req Request) (*Plan, error) {
	proj, err := openProject(req.Playbook)
	if err != nil {
		return nil, err
	}
	if err := req.check(); err != nil {
		return nil, err
	}
	req.Playbook = proj.playbook
	servers, err := ResolveServers(e.app, req)
	if err != nil {
		return nil, err
	}
	inv, err := BuildInventory(e.app, servers)
	if err != nil {
		return nil, err
	}
	p := &Plan{Request: req, Project: proj.dir, Name: proj.name, Config: proj.config, Servers: servers, project: proj, inventory: inv, Warnings: []string{}}
	if p.Confirm, err = e.checkPolicy(proj, req, proj.playbook); err != nil {
		return nil, err
	}
	if p.Digest, err = digest(req, proj, false, theirOwn); err != nil {
		p.Digest, p.Note = "", err.Error()
	}
	for _, server := range inv.Unsupported {
		p.Warnings = append(p.Warnings, server.Server+" cannot run playbooks: "+server.Reason)
	}
	for _, server := range inv.Servers {
		if server.Vars["ansible_shell_type"] != nil {
			p.Warnings = append(p.Warnings, server.Name+" is a Windows server: modules run there, but copying files to it does not work")
		}
	}
	if _, prompts, ok := readPlays(proj.playbook); !ok {
		p.Warnings = append(p.Warnings, proj.name+" does not look like a playbook")
	} else if prompts {
		p.Warnings = append(p.Warnings, "the playbook asks for variables (vars_prompt), but nobody can answer during a run: pass them with -e, or their defaults are used")
	}
	return p, nil
}

func (r *Request) check() error {
	for _, value := range append([]string{r.Limit, r.BecomeUser, r.StartAt, r.VaultPasswordFile}, slices.Concat(r.Tags, r.SkipTags, r.ExtraVars)...) {
		if strings.ContainsRune(value, 0) {
			return errors.New("an option contains a NUL byte")
		}
	}
	if r.Forks < 0 || r.Forks > 500 {
		return errors.New("forks must be between 1 and 500")
	}
	if r.Verbosity < 0 || r.Verbosity > 6 {
		return errors.New("verbosity must be between 0 and 6")
	}
	for i, vars := range r.ExtraVars {
		if strings.TrimSpace(vars) == "" {
			return errors.New("empty extra variables")
		}
		// Relative to where the user is, not to where Ansible will run.
		if file, ok := strings.CutPrefix(vars, "@"); ok {
			path, err := filepath.Abs(file)
			if err != nil {
				return err
			}
			if !isFile(path) {
				return fmt.Errorf("there is no file %s with extra variables", file)
			}
			r.ExtraVars[i] = "@" + path
		}
	}
	if r.VaultPasswordFile != "" {
		path, err := filepath.Abs(r.VaultPasswordFile)
		if err != nil {
			return err
		}
		if !isFile(path) {
			return fmt.Errorf("there is no vault password file %s", r.VaultPasswordFile)
		}
		r.VaultPasswordFile = path
	}
	return nil
}

// options are the request's options as on ansible-playbook's command line,
// without the ones Run has fields for.
func (r Request) options() []string {
	args := []string{}
	add := func(flag string, values ...string) {
		for _, value := range values {
			if value != "" {
				args = append(args, flag, value)
			}
		}
	}
	add("--limit", r.Limit)
	add("--tags", strings.Join(r.Tags, ","))
	add("--skip-tags", strings.Join(r.SkipTags, ","))
	add("-e", r.ExtraVars...)
	if r.Become {
		args = append(args, "--become")
	}
	add("--become-user", r.BecomeUser)
	if r.Forks > 0 {
		add("--forks", strconv.Itoa(r.Forks))
	}
	add("--start-at-task", r.StartAt)
	add("--vault-password-file", r.VaultPasswordFile)
	if r.Verbosity > 0 {
		args = append(args, "-"+strings.Repeat("v", r.Verbosity))
	}
	return args
}

// asked are all options, for whoever has to approve the run.
func (r Request) asked() []string {
	args := r.options()
	if r.Diff {
		args = append(args, "--diff")
	}
	if r.Pipelining {
		args = append(args, "--pipelining")
	}
	if r.BecomePasswordSecret != "" {
		args = append(args, "--become-pass-secret", r.BecomePasswordSecret)
	}
	if r.VaultPasswordSecret != "" {
		args = append(args, "--vault-pass-secret", r.VaultPasswordSecret)
	}
	return args
}

// checkPolicy applies the command policy to what can be judged beforehand: the
// run as a command line, and the text of the playbook itself, which is read
// from file. What roles and modules do is not in there; that is what approvals
// and the digest are for.
func (e *Engine) checkPolicy(proj project, req Request, file string) (confirm string, err error) {
	policy, err := core.NewCmdPolicyStore(e.app.ConfigDir)
	if err != nil {
		return "", &DeniedError{Reason: "refusing to run: the command policy could not be loaded: " + err.Error()}
	}
	data, err := os.ReadFile(file) // #nosec G304 -- the playbook, or the copy of it that runs
	if err != nil {
		return "", err
	}
	line := append([]string{"fleet", "ansible", "run", proj.playbook}, req.options()...)
	if req.Check {
		line = append(line, "--check")
	}
	for _, text := range []string{strings.Join(line, " "), string(data)} {
		if denied, pattern := policy.MatchDeny(text); denied {
			return "", &DeniedError{Reason: fmt.Sprintf("%s is blocked by the command policy's deny pattern %q", proj.name, pattern)}
		}
		if needs, pattern := policy.MatchConfirm(text); needs && confirm == "" {
			confirm = fmt.Sprintf("%s matches the command policy's confirm pattern %q", proj.name, pattern)
		}
	}
	return confirm, nil
}

// digest covers the project folder and the files with extra variables that are
// given beside it, which read returns. whole is for an approval: see
// project.digest.
func digest(req Request, proj project, whole bool, read func(i int, file string) ([]byte, error)) (string, error) {
	digest, err := proj.digest("", whole)
	if err != nil {
		return "", err
	}
	for i, vars := range req.ExtraVars {
		if file, ok := strings.CutPrefix(vars, "@"); ok {
			data, err := read(i, file)
			if err != nil {
				return "", err
			}
			digest = hashStrings(digest, file, string(data))
		}
	}
	return digest, nil
}

func theirOwn(_ int, file string) ([]byte, error) { return readSmall(file) }

// newRun fills in what is known of a run before it starts.
func (e *Engine) newRun(p *Plan, clean func(string) string) (Run, error) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	id, err := runs.NewID(now)
	if err != nil {
		return Run{}, err
	}
	options := p.Request.options()
	for i := range options {
		options[i] = bound(safetext.Terminal(clean(options[i]), false), maxNameBytes)
	}
	return Run{
		ID: id, Playbook: p.Request.Playbook, Name: p.Name, Project: p.Project, Digest: p.Digest, DigestNote: p.Note,
		Servers: p.Servers, Check: p.Request.Check, Diff: p.Request.Diff, Options: options,
		RequestedBy: e.app.Operator(), Source: e.Source, CreatedAt: now, Recap: []Recap{},
	}, nil
}

// Library returns the registered folders and their playbooks.
func (e *Engine) Library() ([]Folder, error) {
	paths, err := e.Keeper.Library.Folders()
	if err != nil {
		return nil, err
	}
	last := e.LastRuns()
	folders := []Folder{}
	for _, path := range paths {
		folder := scan(path)
		for i := range folder.Playbooks {
			folder.Playbooks[i].LastRun = last[folder.Playbooks[i].Path]
		}
		folders = append(folders, folder)
	}
	return folders, nil
}

// AddFolder registers a folder of playbooks.
func (e *Engine) AddFolder(path string) (string, error) {
	path, err := e.Keeper.Library.Add(path)
	if err == nil {
		_ = e.app.Audit("ansible.library.add", path, "")
	}
	return path, err
}

// RemoveFolder forgets a folder; its files stay.
func (e *Engine) RemoveFolder(path string) (string, error) {
	path, err := e.Keeper.Library.Remove(path)
	if err == nil {
		_ = e.app.Audit("ansible.library.remove", path, "")
	}
	return path, err
}

// InLibrary reports whether a playbook is in a registered folder.
func (e *Engine) InLibrary(playbook string) (bool, error) { return e.Keeper.Library.Contains(playbook) }

// Inventory describes the servers of a request.
func (e *Engine) Inventory(req Request) (Inventory, error) {
	names, err := ResolveServers(e.app, req)
	if err != nil {
		return Inventory{}, err
	}
	return BuildInventory(e.app, names)
}

// --- approval ---

// What a run was requested with is kept in the run's own folder: the project, and
// beside it the files with extra variables.
const keptProject = "project"

// keptVars is the name of one of these. The ending tells Ansible the format.
func keptVars(i int, file string) string { return fmt.Sprintf("vars-%d%s", i, filepath.Ext(file)) }

// keep copies what the request is made of into dir.
func keep(req Request, proj project, dir string) (digested string, notCovered []string, err error) {
	if _, inside := within(proj.dir, dir); inside {
		return "", nil, errors.New("the controller's own folder is in the playbook's folder; keep the playbook in a folder of its own")
	}
	folder := filepath.Join(dir, keptProject)
	if err := os.Mkdir(folder, 0o700); err != nil {
		return "", nil, err
	}
	if _, err := proj.digest(folder, true); err != nil {
		return "", nil, err
	}
	if notCovered, err = proj.standsAlone(folder); err != nil {
		return "", nil, err
	}
	for i, vars := range req.ExtraVars {
		if file, ok := strings.CutPrefix(vars, "@"); ok {
			data, err := readSmall(file)
			if err != nil {
				return "", nil, err
			}
			if err := writeNew(filepath.Join(dir, keptVars(i, file)), data); err != nil {
				return "", nil, err
			}
		}
	}
	digested, err = digestKept(req, dir)
	return digested, notCovered, err
}

func digestKept(req Request, dir string) (string, error) {
	return digest(req, project{dir: filepath.Join(dir, keptProject)}, true, func(i int, file string) ([]byte, error) {
		return readSmall(filepath.Join(dir, keptVars(i, file)))
	})
}

// Stage records a run that waits for approval. Its content is copied now, and the
// approval is for that copy, and for the servers' tags and groups.
func (e *Engine) Stage(p *Plan, origin core.ApprovalOrigin) (Run, error) {
	if !supported() {
		return Run{}, ErrUnsupported
	}
	if p.Request.BecomePassword != "" || p.Request.VaultPassword != "" {
		return Run{}, errors.New("a typed password is not stored, so a run that waits for approval cannot have one; put it into Fleet's secret store (`fleet secret set`) and name it there")
	}
	if file := p.Request.VaultPasswordFile; file != "" && !p.project.contains(file) {
		return Run{}, errors.New("the vault password file is not in the playbook's folder, so an approval would not cover it; put the password into Fleet's secret store (`fleet secret set`) and name it there")
	}
	clean, err := runs.Redactor(e.app.ConfigDir)
	if err != nil {
		return Run{}, err
	}
	run, err := e.newRun(p, clean)
	if err != nil {
		return Run{}, err
	}
	// Whoever decides sees all of it, however long it is and whatever is in it.
	asked := p.Request.asked()
	for i := range asked {
		asked[i] = clean(asked[i])
	}
	run.Options = p.Request.options()
	for i := range run.Options {
		run.Options[i] = safetext.Terminal(clean(run.Options[i]), false)
	}
	request := p.Request
	request.Servers, request.Group, request.All = p.Servers, "", false
	return e.Keeper.Stage(run, func(run *Run, dir string, store *core.ApprovalStore, targets map[string]string) (string, error) {
		digest, notCovered, err := keep(request, p.project, dir)
		if err != nil {
			return "", fmt.Errorf("the run cannot be approved: %w", err)
		}
		p.Digest, p.Note = digest, ""
		run.Digest, run.DigestNote = digest, ""
		shown := []core.ApprovalDetail{}
		for _, setting := range notCovered {
			shown = append(shown, core.ApprovalDetail{Label: "Not covered, as it is somewhere else", Value: setting})
		}
		return store.StageAnsible(core.ApprovalRun{
			RunID: run.ID, Playbook: run.Playbook, Digest: p.inventory.covered(digest), Targets: targets, Check: run.Check, Options: asked, Shown: shown, Request: mustJSON(request),
		}, core.DefaultApprovalTTL, origin)
	})
}

// Detail is the Keeper's, and for a run that waits also what will run.
func (e *Engine) Detail(id string) (Detail, error) {
	d, err := e.Keeper.Detail(id)
	if err != nil || d.State != StateWaiting {
		return d, err
	}
	if d.Requested, err = e.Requested(id); errors.Is(err, runs.ErrNoCopy) {
		err = nil // approving it says so
	}
	return d, err
}

// Requested says what a run that waits for approval will run.
func (e *Engine) Requested(id string) (*runs.Requested, error) {
	run, err := e.Get(id)
	if err != nil {
		return nil, err
	}
	dir, err := e.Copy(id)
	if err != nil {
		return nil, err
	}
	asked, err := e.Asked(run)
	if err != nil {
		return nil, err
	}
	var req Request
	if err := json.Unmarshal(asked.Request, &req); err != nil {
		return nil, fmt.Errorf("read the staged run: %w", err)
	}
	r, err := e.Keeper.Requested(dir, keptProject+"/"+run.Name)
	if err != nil {
		return nil, err
	}
	now, err := digest(req, project{dir: run.Project}, true, theirOwn)
	if r.Changed = err != nil || now != run.Digest; err != nil {
		r.ChangedNote = err.Error()
	}
	return r, nil
}

// Approve releases a waiting run and starts it: the copy that was made when it was
// requested. Whoever can still write to the project's folder has no part in what
// runs, and nothing at all is started before the copy is known to be the one that
// was asked for.
func (e *Engine) Approve(ctx context.Context, id string, each func(Event)) (*ActiveRun, error) {
	run, asked, err := e.Waiting(id)
	if err != nil {
		return nil, err
	}
	dir, err := e.Copy(id)
	if err != nil {
		return nil, err
	}
	var req Request
	if err := json.Unmarshal(asked.Request, &req); err != nil {
		return nil, fmt.Errorf("read the staged run: %w", err)
	}
	folder := filepath.Join(dir, keptProject)
	proj := project{dir: run.Project, playbook: run.Playbook, name: run.Name}
	own := ""
	if isFile(filepath.Join(folder, "ansible.cfg")) {
		own = filepath.Join(folder, "ansible.cfg")
	}
	proj.config = settingsBesides(own)
	digest, err := digestKept(req, dir)
	if err != nil {
		return nil, fmt.Errorf("the run cannot be approved: %w", err)
	}
	servers, err := ResolveServers(e.app, req)
	if err != nil {
		return nil, err
	}
	inventory, err := BuildInventory(e.app, servers)
	if err != nil {
		return nil, err
	}
	switch covered := inventory.covered(digest) == asked.Digest; {
	case !covered && digest == run.Digest:
		return nil, fmt.Errorf("the tags of its servers have changed since the run of %s was requested, so the request is no longer valid; reject it and request the run again", run.Name)
	case !covered:
		return nil, fmt.Errorf("the copy of %s that was made for the request has changed since, so the request is no longer valid; reject it and request the run again", run.Name)
	}
	// The policy may have changed since; a confirmation is part of approving.
	if _, err := e.checkPolicy(proj, req, filepath.Join(folder, filepath.FromSlash(run.Name))); err != nil {
		return nil, err
	}
	// So may the user's own settings.
	if _, err := proj.standsAlone(folder); err != nil {
		return nil, fmt.Errorf("the run cannot be approved: %w", err)
	}
	for i, vars := range req.ExtraVars {
		if file, ok := strings.CutPrefix(vars, "@"); ok {
			req.ExtraVars[i] = "@" + filepath.Join(dir, keptVars(i, file))
		}
	}
	at := place{dir: folder, original: run.Project}
	found, err := e.find(ctx, at, askOnce)
	if err != nil {
		return nil, err // before the approval is used up
	}
	if run, err = e.Keeper.Approve(run); err != nil {
		return nil, err
	}
	plan := &Plan{Request: req, Project: run.Project, Name: run.Name, Config: proj.config, Servers: servers, Digest: digest, project: proj, inventory: inventory}
	active, err := e.launch(ctx, plan, run, launchOptions{at: at, found: found, each: each, ended: func(final Run) { e.Outcome(final, nil) }})
	if err != nil {
		e.Forget(run.ID)
		e.Outcome(run, err)
	}
	return active, err
}
