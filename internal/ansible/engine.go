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
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/safetext"
)

// Sources of a run.
const (
	SourceCLI = "cli"
	SourceApp = "app"
)

// Engine runs playbooks for one config dir.
type Engine struct {
	app     *core.App
	source  string
	dir     string // <config dir>/data/ansible
	runs    store
	library library
	// fleet is the binary Ansible calls back, and stream reaches a server.
	fleet  string
	stream streamer

	mu     sync.Mutex
	active map[string]*ActiveRun
	closed bool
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
	dir := filepath.Join(app.ConfigDir, "data", "ansible")
	return &Engine{app: app, source: source, dir: dir, runs: newStore(app.ConfigDir), library: library{path: filepath.Join(dir, "library.json")},
		fleet: executable, stream: app.StreamExec, active: map[string]*ActiveRun{}}, nil
}

// ConfirmError: the command policy wants the run to be confirmed.
type ConfirmError struct{ Reason string }

func (e *ConfirmError) Error() string { return e.Reason }

// DeniedError: the command policy forbids the run.
type DeniedError struct{ Reason string }

func (e *DeniedError) Error() string { return e.Reason }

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
	if p.Confirm, err = e.checkPolicy(proj, req); err != nil {
		return nil, err
	}
	if p.Digest, err = e.digest(&p.Request, proj, "", false); err != nil {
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

// checkPolicy applies the command policy to what can be judged beforehand: the
// run as a command line, and the text of the playbook itself. What roles and
// modules do is not in there; that is what approvals and the digest are for.
func (e *Engine) checkPolicy(proj project, req Request) (confirm string, err error) {
	policy, err := core.NewCmdPolicyStore(e.app.ConfigDir)
	if err != nil {
		return "", &DeniedError{Reason: "refusing to run: the command policy could not be loaded: " + err.Error()}
	}
	data, err := os.ReadFile(proj.playbook)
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
// given beside it. With into set all of them are copied there, and the request
// is changed to use the copies. whole is for an approval: see project.digest.
func (e *Engine) digest(req *Request, proj project, into string, whole bool) (string, error) {
	digest, err := proj.digest(into, whole)
	if err != nil {
		return "", err
	}
	for i, vars := range req.ExtraVars {
		file, ok := strings.CutPrefix(vars, "@")
		if !ok {
			continue
		}
		data, err := readSmall(file)
		if err != nil {
			return "", err
		}
		digest = hashStrings(digest, file, string(data))
		if into != "" {
			// Its name keeps its ending, which tells Ansible the format.
			file = filepath.Join(into, fmt.Sprintf(".fleet-vars-%d%s", i, filepath.Ext(file)))
			if err := os.WriteFile(file, data, 0o600); err != nil {
				return "", err
			}
			req.ExtraVars[i] = "@" + file
		}
	}
	return digest, nil
}

// redactor returns the function that all texts of a run go through. Without a
// readable policy nothing runs.
func (e *Engine) redactor(secrets ...string) (func(string) string, error) {
	policy, err := core.NewRedactStore(e.app.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("refusing to run: the output-redaction policy could not be loaded (fix or remove %s): %w", core.PolicyPath(e.app.ConfigDir), err)
	}
	secrets = slices.DeleteFunc(secrets, func(s string) bool { return len(s) < 4 })
	return func(text string) string {
		for _, secret := range secrets {
			text = strings.ReplaceAll(text, secret, core.RedactPlaceholder)
		}
		return policy.Redact(text)
	}, nil
}

// newRun fills in what is known of a run before it starts.
func (e *Engine) newRun(p *Plan, clean func(string) string) (Run, error) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	id, err := newRunID(now)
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
		RequestedBy: e.app.Operator(), Source: e.source, CreatedAt: now, Recap: []Recap{},
	}, nil
}

// Get returns a run, and Detail everything about it.
func (e *Engine) Get(id string) (Run, error) {
	run, err := e.runs.get(id)
	if err != nil {
		return Run{}, err
	}
	return e.withApproval(run), nil
}

// Detail returns a run with its plays, tasks and results.
func (e *Engine) Detail(id string) (Detail, error) {
	run, err := e.Get(id)
	if err != nil {
		return Detail{}, err
	}
	events, err := e.runs.events(id, 0)
	if err != nil {
		return Detail{}, err
	}
	return fold(run, events), nil
}

// List returns up to limit runs, newest first, older than the run before (when
// set) and of one playbook (when set). more: there are others.
func (e *Engine) List(limit int, before, playbook string) (runs []Run, more bool, err error) {
	ids, err := e.runs.ids()
	if err != nil {
		return nil, false, err
	}
	runs = []Run{}
	for _, id := range ids {
		if before != "" && id >= before {
			continue
		}
		run, err := e.Get(id)
		if err != nil || playbook != "" && run.Playbook != playbook {
			continue // one that is just being made or removed
		}
		if len(runs) == limit {
			return runs, true, nil
		}
		runs = append(runs, run)
	}
	return runs, false, nil
}

// Follow calls each with the run's events after seq until it has ended.
func (e *Engine) Follow(ctx context.Context, id string, after int, each func(Event) error, idle func() error) error {
	run, err := e.Get(id)
	if err != nil {
		return err
	}
	if run.State == StateRejected || run.State == StateExpired {
		return each(Event{Seq: after + 1, At: time.Now().UTC(), Type: EventRun, Run: &run})
	}
	return e.runs.follow(ctx, id, after, each, idle)
}

// ErrNotStoppable: the run has ended already.
var ErrNotStoppable = errors.New("the run has already ended")

// Cancel stops a run, whichever fleet process runs it, or withdraws one that
// waits for approval. It does not wait for the end.
func (e *Engine) Cancel(id string) (Run, error) {
	run, err := e.Get(id)
	if err != nil {
		return Run{}, err
	}
	switch run.State {
	case StateRunning:
		_ = e.app.Audit("ansible.cancel", run.Name, "run="+id)
		return run, e.runs.requestCancel(id)
	case StateWaiting:
		if err := e.Reject(id); err != nil {
			return Run{}, err
		}
		return e.Get(id)
	}
	return Run{}, ErrNotStoppable
}

// Library returns the registered folders and their playbooks.
func (e *Engine) Library() ([]Folder, error) {
	doc, err := e.library.read()
	if err != nil {
		return nil, err
	}
	last := map[string]*LastRun{}
	if runs, _, err := e.List(keepRuns, "", ""); err == nil {
		for _, run := range slices.Backward(runs) {
			last[run.Playbook] = &LastRun{ID: run.ID, State: run.State, Check: run.Check, CreatedAt: run.CreatedAt}
		}
	}
	folders := []Folder{}
	for _, path := range doc.Folders {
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
	path, err := e.library.add(path)
	if err == nil {
		_ = e.app.Audit("ansible.library.add", path, "")
	}
	return path, err
}

// RemoveFolder forgets a folder; its files stay.
func (e *Engine) RemoveFolder(path string) (string, error) {
	path, err := e.library.remove(path)
	if err == nil {
		_ = e.app.Audit("ansible.library.remove", path, "")
	}
	return path, err
}

// InLibrary reports whether a playbook is in a registered folder.
func (e *Engine) InLibrary(playbook string) (bool, error) { return e.library.contains(playbook) }

// Inventory describes the servers of a request.
func (e *Engine) Inventory(req Request) (Inventory, error) {
	names, err := ResolveServers(e.app, req)
	if err != nil {
		return Inventory{}, err
	}
	return BuildInventory(e.app, names)
}

// --- approval ---

// Stage records a run that waits for approval. The approval is for the content
// the project has now.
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
	digest, err := e.digest(&p.Request, p.project, "", true)
	if err != nil {
		return Run{}, fmt.Errorf("the run cannot be approved: %w", err)
	}
	p.Digest, p.Note = digest, ""
	clean, err := e.redactor()
	if err != nil {
		return Run{}, err
	}
	run, err := e.newRun(p, clean)
	if err != nil {
		return Run{}, err
	}
	run.State = StateWaiting
	targets := map[string]string{}
	for _, name := range p.Servers {
		server, err := e.app.GetServer(name)
		if err != nil {
			return Run{}, err
		}
		targets[name] = core.ApprovalTarget(server)
	}
	request := p.Request
	request.Servers, request.Group, request.All = p.Servers, "", false
	run.ApprovalID, err = core.NewApprovalStore(e.app.ConfigDir).StageAnsible(core.ApprovalAnsible{
		RunID: run.ID, Playbook: run.Playbook, Digest: digest, Targets: targets, Check: run.Check, Options: run.Options, Request: mustJSON(request),
	}, core.DefaultApprovalTTL, origin)
	if err != nil {
		return Run{}, err
	}
	if err := e.runs.create(run.ID); err != nil {
		return Run{}, err
	}
	if err := e.runs.write(run); err != nil {
		return Run{}, err
	}
	log, err := e.runs.openLog(run, nil)
	if err != nil {
		return Run{}, err
	}
	log.update(true, func(*Run) {})
	log.close()
	e.runs.prune()
	return run, e.app.Audit("ansible.stage", strings.Join(run.Servers, ","), runDetails(run)+" approval="+run.ApprovalID)
}

// withApproval gives a waiting run the state its approval has.
func (e *Engine) withApproval(run Run) Run {
	if run.State != StateWaiting {
		return run
	}
	approval, err := core.NewApprovalStore(e.app.ConfigDir).Get(run.ApprovalID)
	switch {
	case err != nil:
		run.State, run.Error = StateExpired, "its approval request is gone"
	case approval.Status == core.ApprovalRejected:
		run.State = StateRejected
	case approval.Status == core.ApprovalExpired:
		run.State = StateExpired
	case approval.Status == core.ApprovalFailed || approval.Status == core.ApprovalExecuted:
		run.State, run.Error = StateError, approval.Error
	}
	return run
}

// Approve releases a waiting run and starts it. The run's files are copied to a
// private folder and run from there, so what is approved is what runs. approver
// is who decides, "" for the engine's operator.
func (e *Engine) Approve(ctx context.Context, id string, each func(Event)) (*ActiveRun, error) {
	run, err := e.Get(id)
	if err != nil {
		return nil, err
	}
	if run.State != StateWaiting {
		return nil, fmt.Errorf("the run is %s, not waiting for approval", run.State)
	}
	approvals := core.NewApprovalStore(e.app.ConfigDir)
	approval, err := approvals.Get(run.ApprovalID)
	if err != nil {
		return nil, err
	}
	if err := approval.AnsibleStillValid(core.NewTokenStore(e.app.ConfigDir), e.app.GetServer); err != nil {
		return nil, fmt.Errorf("the run cannot be approved any more: %w", err)
	}
	var req Request
	if err := json.Unmarshal(approval.Ansible.Request, &req); err != nil {
		return nil, fmt.Errorf("read the staged run: %w", err)
	}
	// The policy may have changed since; a confirmation is part of approving.
	plan, err := e.Plan(req)
	if err != nil {
		return nil, err
	}
	if _, err := e.find(ctx, plan.Project, false); err != nil {
		return nil, err // before the approval is used up
	}
	copied, err := os.MkdirTemp(e.runs.path(run.ID), "project-")
	if err != nil {
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			_ = os.RemoveAll(copied)
		}
	}()
	digest, err := e.digest(&plan.Request, plan.project, copied, true)
	if err != nil {
		return nil, fmt.Errorf("the run cannot be approved: %w", err)
	}
	if digest != approval.Ansible.Digest {
		return nil, fmt.Errorf("%s has changed since the run was requested, so the request is no longer valid; reject it and request the run again", plan.Project)
	}
	if approval, err = approvals.ApproveBy(approval.ID, e.app.Operator()); err != nil {
		return nil, err
	}
	_ = e.app.Audit("ansible.approve", strings.Join(run.Servers, ","), runDetails(run)+" approval="+approval.ID)
	run.ApprovedBy = approval.ApprovedBy
	active, err := e.launch(ctx, plan, run, launchOptions{
		copied: copied, each: each,
		ended: func(final Run) {
			code, runErr := 0, error(nil)
			if final.ExitCode != nil {
				code = *final.ExitCode
			}
			if final.State != StateSucceeded {
				runErr = errors.New(final.State + suffix(": ", final.Error))
			}
			_, _ = approvals.RecordResult(approval.ID, code, runErr)
		},
	})
	if err != nil {
		_, _ = approvals.RecordResult(approval.ID, -1, err)
		return nil, err
	}
	started = true
	return active, nil
}

// Reject refuses a waiting run.
func (e *Engine) Reject(id string) error {
	run, err := e.Get(id)
	if err != nil {
		return err
	}
	if run.State != StateWaiting {
		return fmt.Errorf("the run is %s, not waiting for approval", run.State)
	}
	if _, err := core.NewApprovalStore(e.app.ConfigDir).Reject(run.ApprovalID); err != nil {
		return err
	}
	return e.app.Audit("ansible.reject", strings.Join(run.Servers, ","), runDetails(run)+" approval="+run.ApprovalID)
}

func suffix(separator, text string) string {
	if text == "" {
		return ""
	}
	return separator + text
}

// runDetails describes a run for the audit log.
func runDetails(run Run) string {
	details := fmt.Sprintf("run=%s source=%s playbook=%q", run.ID, run.Source, run.Playbook)
	if run.Digest != "" {
		details += " sha256=" + run.Digest
	} else {
		details += fmt.Sprintf(" sha256=none (%s)", run.DigestNote)
	}
	details += fmt.Sprintf(" check=%t", run.Check)
	if len(run.Options) > 0 {
		details += fmt.Sprintf(" options=%q", strings.Join(run.Options, " "))
	}
	return details
}

// Changes notices changes that any fleet process made.
type Changes struct {
	engine  *Engine
	runs    string
	library time.Time
}

// Changes returns a watcher that knows the present state.
func (e *Engine) Changes() *Changes {
	c := &Changes{engine: e}
	c.Look()
	return c
}

// Look reports what has changed since the last look: whether runs were added,
// removed or got another state, and whether the library is another.
func (c *Changes) Look() (runs, library bool) {
	var state strings.Builder
	if list, _, err := c.engine.List(20, "", ""); err == nil {
		for _, run := range list {
			state.WriteString(run.ID + run.State + "\n")
		}
	}
	runs = state.String() != c.runs
	c.runs = state.String()
	if info, err := os.Stat(c.engine.library.path); err == nil {
		library = !info.ModTime().Equal(c.library)
		c.library = info.ModTime()
	}
	return runs, library
}
