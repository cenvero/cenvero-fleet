// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package playbook

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/serverwork"
	"github.com/cenvero/fleet/internal/tasks"
)

// maxInput bounds the value of one input, which goes into the environment of
// every command.
const maxInput = 32 << 10

// Engine runs Fleet's own playbooks for one config dir.
type Engine struct {
	*runs.Keeper
	app *core.App
	// Notify, when set, is called when a run got another state.
	Notify func()

	saving sync.Mutex
	times  serverwork.Times
	// answerLimit is how long a question waits for its answer.
	answerLimit time.Duration
}

// New returns an engine. source says where its runs come from.
func New(app *core.App, source string) *Engine {
	e := &Engine{Keeper: runs.NewKeeper(app, source, "playbooks", "playbook", true), app: app, times: serverwork.DefaultTimes, answerLimit: 24 * time.Hour}
	e.Stamp = e.libraryStamp
	return e
}

// Request is what `fleet run` and the apps ask for. It is also what an approval
// holds, so nothing secret is in it.
type Request struct {
	Playbook string `json:"playbook"`
	// The targets: named servers, the servers matching a tag expression, or all
	// of them. Without any it is the playbook's own hosts.
	Servers []string `json:"servers,omitempty"`
	Group   string   `json:"group,omitempty"`
	All     bool     `json:"all,omitempty"`
	// Check: nothing is changed; the run says what would be.
	Check  bool              `json:"check,omitempty"`
	Inputs map[string]string `json:"inputs,omitempty"`
	OnFail string            `json:"on_fail,omitempty"` // wins over the playbook's
	AtOnce string            `json:"at_once,omitempty"` // so does this
	// Yes answers every question in advance.
	Yes bool `json:"yes,omitempty"`
	// Confirmed: what the command policy wants to be confirmed is. Plan says
	// in Confirm what that is; whoever starts the run asks.
	Confirmed bool `json:"-"`
}

// Plan is a request that has been looked at: what it would do, where.
type Plan struct {
	Request  Request
	Playbook Playbook
	Name     string // of the file
	Project  string // its folder
	Servers  []string
	Digest   string
	Warnings []string
	Confirm  string // why the policy wants a confirmation, "" if it does not

	text    string // of the playbook
	files   map[string][]byte
	values  map[string]string // of the inputs, secrets aside
	targets []*target
}

// target is a server of a run.
type target struct {
	name    string
	goos    string // "" until it is known
	address string
	tags    map[string]string
	values  map[string]string // for {{names}}
	env     map[string]string // for commands: the inputs
	extra   map[string]string // for commands that name them: server, tags
}

// Resolve picks the servers of a request.
func (e *Engine) resolve(req Request, pb Playbook) ([]string, error) {
	servers, err := e.app.ListServers()
	if err != nil {
		return nil, err
	}
	known := make([]string, 0, len(servers))
	for _, s := range servers {
		known = append(known, s.Name)
	}
	ways := 0
	for _, given := range []bool{len(req.Servers) > 0, strings.TrimSpace(req.Group) != "", req.All} {
		if given {
			ways++
		}
	}
	if ways > 1 {
		return nil, errors.New("name servers, give a tag expression, or ask for all servers, but only one of these")
	}
	var names []string
	group, source := strings.TrimSpace(req.Group), "the group"
	switch {
	case len(req.Servers) > 0:
		for _, name := range req.Servers {
			if !slices.Contains(known, name) {
				return nil, fmt.Errorf("unknown server %q", name)
			}
			names = append(names, name)
		}
	case req.All:
		if names = known; len(names) == 0 {
			return nil, errors.New("there are no servers")
		}
	default:
		if group == "" {
			group, source = pb.Hosts, "the playbook's hosts"
		}
		if group == "" {
			return nil, errors.New("no target specified: name a server, a group or all, or set hosts in the playbook")
		}
		if names, err = core.NewTagStore(e.app.ConfigDir).ServersMatching(group, known); err != nil {
			return nil, err
		}
		if len(names) == 0 {
			return nil, fmt.Errorf("%s %q matched no servers", source, group)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// Plan resolves a request, reads all files it needs into memory, and applies
// the command policy to it. A run the policy forbids is a *runs.DeniedError.
// What it returns is what Start runs, whatever becomes of the files.
func (e *Engine) Plan(req Request) (*Plan, error) { return e.plan(req, e.app.ConfigDir) }

// plan is Plan. Without a configDir the files of the playbook may be the
// controller's own.
func (e *Engine) plan(req Request, configDir string) (*Plan, error) {
	file, err := filepath.Abs(req.Playbook)
	if err != nil {
		return nil, err
	}
	req.Playbook = file
	pb, data, err := Load(file)
	if err != nil {
		return nil, err
	}
	p := &Plan{Request: req, Playbook: pb, Name: filepath.Base(file), Project: filepath.Dir(file), Warnings: []string{}}
	if req.OnFail != "" {
		if req.OnFail != OnFailStop && req.OnFail != OnFailRollback {
			return nil, fmt.Errorf("%q is neither %s nor %s", req.OnFail, OnFailStop, OnFailRollback)
		}
		p.Playbook.OnFail = req.OnFail
	}
	if req.AtOnce != "" {
		if !ValidAtOnce(req.AtOnce) {
			return nil, fmt.Errorf("%q is neither a number of servers nor a share such as 25%%", req.AtOnce)
		}
		p.Playbook.Rollout.AtOnce = req.AtOnce
	}
	if p.files, err = pb.readFiles(file, configDir); err != nil {
		return nil, err
	}
	p.Digest, p.text = digest(data, p.files), string(data)
	if p.values, err = pb.inputValues(req.Inputs); err != nil {
		return nil, err
	}
	// What is written in the playbook itself is judged first, wherever it
	// should run.
	everywhere := &target{goos: "linux", env: p.values, values: p.values}
	written := *p
	written.targets, written.Playbook.Steps = []*target{everywhere}, slices.DeleteFunc(slices.Clone(pb.Steps), func(s Step) bool { return s.Kind != KindCommand })
	for i := range written.Playbook.Steps {
		written.Playbook.Steps[i].Options = nil // it may be for any server
	}
	confirm, err := e.checkPolicy(&written)
	if err != nil {
		return nil, err
	}
	if confirm != "" && !req.Confirmed {
		// Said before what else may be missing, as for every command.
		if _, err := e.resolve(req, pb); err != nil {
			return nil, &runs.ConfirmError{Reason: confirm}
		}
	}
	if err := e.checkSecrets(pb); err != nil {
		return nil, err
	}
	if p.Servers, err = e.resolve(req, pb); err != nil {
		return nil, err
	}
	if err := e.addTargets(p); err != nil {
		return nil, err
	}
	if p.Confirm, err = e.checkPolicy(p); err != nil {
		return nil, err
	}
	p.warn()
	return p, nil
}

// inputValues are the values of a run's inputs: what was given, else the
// defaults. Secrets are not among them.
func (pb Playbook) inputValues(given map[string]string) (map[string]string, error) {
	names := make([]string, 0, len(given))
	for name := range given {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		in, ok := pb.input(name)
		switch {
		case !ok:
			return nil, fmt.Errorf("the playbook has no input %q", name)
		case in.Secret != "":
			return nil, fmt.Errorf("%s comes from Fleet's secret store (%s), so it cannot be given here", in.Label, in.Secret)
		}
	}
	values := map[string]string{}
	for _, in := range pb.Inputs {
		if in.Secret != "" {
			continue
		}
		value, ok := given[in.Name]
		if !ok {
			value = in.Default
		}
		switch {
		case value == "" && in.Required:
			return nil, fmt.Errorf("%s is missing", in.Label)
		case strings.ContainsRune(value, 0):
			return nil, fmt.Errorf("%s has characters that are not text", in.Label)
		case len(value) > maxInput:
			return nil, fmt.Errorf("%s is too long", in.Label)
		case len(in.Choices) > 0 && !slices.Contains(in.Choices, value) && !(value == "" && !in.Required):
			return nil, fmt.Errorf("%s: %q is not one of %s", in.Label, value, strings.Join(in.Choices, ", "))
		}
		values[in.Name] = value
	}
	return values, nil
}

// SecretNames are the secrets a playbook takes from Fleet's store.
func (pb Playbook) SecretNames() []string {
	names := []string{}
	for _, in := range pb.Inputs {
		if in.Secret != "" && !slices.Contains(names, in.Secret) {
			names = append(names, in.Secret)
		}
	}
	return names
}

func (e *Engine) checkSecrets(pb Playbook) error {
	needed := pb.SecretNames()
	if len(needed) == 0 {
		return nil
	}
	known, err := e.Secrets()
	if err != nil {
		return err
	}
	for _, name := range needed {
		if !slices.Contains(known, name) {
			return fmt.Errorf("there is no secret %q in Fleet's secret store; add it with `fleet secret set %s`", name, name)
		}
	}
	return nil
}

// secrets reads the values. A short one could not be told from ordinary text
// in what commands print, so it could not be hidden there.
func (e *Engine) secrets(pb Playbook) (map[string]string, error) {
	store := core.NewSecretStore(e.app.ConfigDir)
	values := map[string]string{}
	for _, in := range pb.Inputs {
		if in.Secret == "" {
			continue
		}
		value, err := store.Get(in.Secret)
		if err != nil {
			return nil, fmt.Errorf("secret %q: %w", in.Secret, err)
		}
		if len(strings.TrimSpace(value)) < runs.MinSecret {
			return nil, fmt.Errorf("the secret %q is shorter than %d characters, so it could not be hidden in what commands print", in.Secret, runs.MinSecret)
		}
		values[in.Name] = value
	}
	return values, nil
}

var notInNames = regexp.MustCompile(`[^A-Za-z0-9_]`)

// addTargets fills in the values of each server and checks the steps with them,
// so that a run does not fail in the middle for a reason known before.
func (e *Engine) addTargets(p *Plan) error {
	tags := core.NewTagStore(e.app.ConfigDir).AllTags()
	for _, name := range p.Servers {
		record, err := e.app.GetServer(name)
		if err != nil {
			return err
		}
		t := &target{name: name, goos: strings.ToLower(strings.TrimSpace(record.Observed.OS)), address: record.Address, tags: tags[name], values: map[string]string{}, env: map[string]string{}, extra: map[string]string{nameServer: name}}
		for name, value := range p.values {
			t.values[name], t.env[name] = value, value
		}
		t.values[nameServer] = name
		if record.Address != "" {
			t.values[nameAddress], t.extra[nameAddress] = record.Address, record.Address
		}
		for key, value := range t.tags {
			t.values[tagPrefix+key] = value
			t.extra[tagPrefix+notInNames.ReplaceAllString(key, "_")] = value
		}
		p.targets = append(p.targets, t)
		for i, step := range p.Playbook.Steps {
			if why := t.leftOut(step); why != "" {
				continue
			}
			fail := func(field, reason string) error {
				return &Problem{Title: p.Playbook.Title, Step: i, Name: step.Name, Field: field, Reason: fmt.Sprintf("on %s, %s", name, reason)}
			}
			if _, field, err := t.fillIn(step); err != nil {
				return fail(field, err.Error())
			}
			if on, _ := step.toggle("values"); on {
				content := step.text("text")
				if from := step.text("from"); from != "" {
					content = string(p.files[from])
				}
				if _, missing := fill(content, t.values); missing != "" {
					if in, ok := p.Playbook.input(missing); !ok || in.Secret == "" {
						return fail("values", t.without(missing))
					}
				}
			}
		}
	}
	return nil
}

// without says that a server has no value for a name.
func (t *target) without(name string) string {
	switch {
	case name == nameAddress:
		return "Fleet does not know the address, so {{server_address}} cannot be filled in"
	case strings.HasPrefix(name, tagPrefix):
		return fmt.Sprintf("there is no tag %q, so {{%s}} cannot be filled in", strings.TrimPrefix(name, tagPrefix), name)
	}
	return fmt.Sprintf("there is no value for {{%s}}", name)
}

// fillIn returns the step as it is for one server: with values in place of the
// names, and checked. What the steps are given goes through here only.
func (t *target) fillIn(step Step) (filled Step, badField string, err error) {
	kind, _ := kindOf(step.Kind)
	fields := map[string]any{}
	for id, value := range step.Fields {
		fields[id] = value
		if f, _ := field(kind.Fields, id); !f.fills {
			continue
		}
		var missing string
		switch v := value.(type) {
		case string:
			fields[id], missing = fill(v, t.values)
		case []string:
			list := []string{}
			for _, item := range v {
				one, without := fill(item, t.values)
				if without != "" {
					missing = without
				}
				// One input may name several.
				if step.Kind == KindPackage {
					list = append(list, strings.FieldsFunc(one, func(r rune) bool { return r == ' ' || r == ',' })...)
				} else {
					list = append(list, one)
				}
			}
			fields[id] = list
		}
		if missing != "" {
			return step, id, errors.New(t.without(missing))
		}
	}
	filled = step
	filled.Fields = fields
	if id, err := filled.checkValues(func(s string) (string, bool) { return s, true }); err != nil {
		return step, id, err
	}
	for _, f := range kind.Fields {
		empty := filled.text(f.ID) == "" && len(filled.list(f.ID)) == 0
		if _, given := step.Fields[f.ID]; given && empty && f.fills {
			return step, f.ID, fmt.Errorf("%s is empty", f.ID)
		}
	}
	return filled, "", nil
}

// leftOut says why a step is not for a server, or "". A system that is not
// known yet leaves nothing out.
func (t *target) leftOut(step Step) string {
	if when := step.option("when"); when != "" && !t.matches(when) {
		return "Only for servers with " + when
	}
	if systems := step.optionList("systems"); len(systems) > 0 && t.goos != "" && !slices.Contains(systems, t.goos) {
		return "Not for " + tasks.SystemTitle(t.goos)
	}
	return ""
}

func (t *target) matches(expr string) bool {
	for condition := range strings.SplitSeq(expr, ",") {
		key, value, ok := strings.Cut(condition, "=")
		if got, there := t.tags[strings.TrimSpace(key)]; ok && (!there || got != strings.TrimSpace(value)) {
			return false
		}
	}
	return true
}

// variables are the environment of a command: the inputs always, and what
// Fleet knows of the server when the command names it.
func (t *target) variables(command string) map[string]string {
	env := map[string]string{}
	for name, value := range t.env {
		env[name] = value
	}
	for name, value := range t.extra {
		if named(command, name) {
			env[name] = value
		}
	}
	return env
}

// named reports whether a command uses a variable: $name, ${name}, %name% or
// $env:name.
func named(command, name string) bool {
	return regexp.MustCompile(`(?:\$\{?#?!?|%|\$env:)` + regexp.QuoteMeta(name) + `\b`).MatchString(command)
}

// checkPolicy applies the command policy to everything the run may do: each
// command with its undo, and for the other steps both the scripts they come
// down to and a line that says what they do.
func (e *Engine) checkPolicy(p *Plan) (confirm string, err error) {
	policy, err := core.NewCmdPolicyStore(e.app.ConfigDir)
	if err != nil {
		return "", &runs.DeniedError{Reason: "refusing to run: the command policy could not be loaded: " + err.Error()}
	}
	seen := map[string]bool{}
	for _, t := range p.targets {
		for _, step := range p.Playbook.Steps {
			if t.leftOut(step) != "" {
				continue
			}
			filled, _, err := t.fillIn(step)
			if err != nil {
				return "", err
			}
			for _, text := range filled.judged(t) {
				if seen[text] {
					continue
				}
				seen[text] = true
				if denied, pattern := policy.MatchDeny(text); denied {
					return "", &runs.DeniedError{Reason: fmt.Sprintf("playbook step %q: command blocked by cmd-policy deny pattern %q", step.Name, pattern)}
				}
				if needs, pattern := policy.MatchConfirm(text); needs && confirm == "" {
					confirm = fmt.Sprintf("playbook step %q: command matches cmd-policy confirm pattern %q", step.Name, pattern)
				}
			}
		}
	}
	return confirm, nil
}

// expanded is a command with the values of its variables in it. Only the
// policy sees it: what runs has them in its environment.
func (t *target) expanded(command string) string {
	for name, value := range t.variables(command) {
		for _, form := range []string{"${" + name + "}", "%" + name + "%"} {
			command = strings.ReplaceAll(command, form, value)
		}
		command = regexp.MustCompile(`\$(env:)?`+regexp.QuoteMeta(name)+`\b`).ReplaceAllLiteralString(command, value)
	}
	return command
}

// warn collects what somebody should know before the run.
func (p *Plan) warn() {
	asks := slices.ContainsFunc(p.Playbook.Steps, func(s Step) bool { return s.Kind == KindAsk })
	if asks && !p.Request.Check && !p.Request.Yes {
		p.Warnings = append(p.Warnings, "it stops and asks before it goes on")
	}
	for _, step := range p.Playbook.Steps {
		kind, _ := kindOf(step.Kind)
		for _, t := range p.targets {
			if t.goos != "" && t.leftOut(step) == "" && !slices.Contains(kind.Systems, t.goos) {
				p.Warnings = append(p.Warnings, fmt.Sprintf("%s will fail on %s: Fleet cannot do this on %s", shortName(step.Name), t.name, tasks.SystemTitle(t.goos)))
			}
		}
	}
	if len(p.Warnings) > 20 {
		p.Warnings = append(p.Warnings[:20], "and more")
	}
}

// Asks reports whether the run will stop for an answer.
func (p *Plan) Asks() bool {
	return !p.Request.Check && !p.Request.Yes && slices.ContainsFunc(p.Playbook.Steps, func(s Step) bool {
		return s.Kind == KindAsk && slices.ContainsFunc(p.targets, func(t *target) bool { return t.leftOut(s) == "" })
	})
}

// groups splits the servers into the groups that are taken one after the
// other. A trial changes nothing, so it need not be careful.
func (p *Plan) groups() [][]*target {
	rollout, rest := p.Playbook.Rollout, p.targets
	size := 1
	if share, ok := strings.CutSuffix(rollout.AtOnce, "%"); ok {
		percent, _ := strconv.Atoi(share)
		size = max(len(rest)*percent/100, 1)
	} else if n, err := strconv.Atoi(rollout.AtOnce); err == nil {
		size = max(n, 1)
	}
	first := rollout.First
	if p.Request.Check {
		first, size = 0, max(size, 10)
	}
	var groups [][]*target
	if first > 0 {
		first = min(first, len(rest))
		groups, rest = append(groups, rest[:first]), rest[first:]
	}
	for len(rest) > 0 {
		n := min(size, len(rest))
		groups, rest = append(groups, rest[:n]), rest[n:]
	}
	return groups
}

// maxKeptValue bounds what the record of a run has of the value of an input.
const maxKeptValue = 1000

// newRun fills in what is known of a run before it starts. whole: long values
// are not cut, as somebody has to decide about the run.
func (e *Engine) newRun(p *Plan, clean func(string) string, whole bool) (runs.Run, error) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	id, err := runs.NewID(now)
	if err != nil {
		return runs.Run{}, err
	}
	show := func(s string) string {
		s = safetext.Terminal(clean(s), true)
		if cut := safetext.Bound(s, maxKeptValue); !whole && cut != s {
			return cut + "…"
		}
		return s
	}
	inputs := []runs.Input{}
	options := []string{}
	for _, in := range p.Playbook.Inputs {
		value := "from " + in.Secret
		if in.Secret == "" {
			value = show(p.values[in.Name])
			options = append(options, "--set", in.Name+"="+strings.ReplaceAll(value, "\n", `\n`))
		}
		inputs = append(inputs, runs.Input{Label: show(in.Label), Value: value})
	}
	if p.Request.OnFail != "" {
		options = append(options, "--on-fail", p.Request.OnFail)
	}
	if p.Request.AtOnce != "" {
		options = append(options, "--at-once", p.Request.AtOnce)
	}
	if p.Request.Yes {
		options = append(options, "--yes")
	}
	run := runs.Run{
		ID: id, Playbook: p.Request.Playbook, Name: p.Name, Project: p.Project, Digest: p.Digest,
		Servers: p.Servers, Check: p.Request.Check, Options: options, RequestedBy: e.app.Operator(), Source: e.Source,
		CreatedAt: now, Recap: []runs.Recap{}, Title: shortName(show(p.Playbook.Title)), OnFail: OnFailStop, Inputs: inputs,
	}
	if p.Playbook.OnFail != "" {
		run.OnFail = p.Playbook.OnFail
	}
	for _, server := range p.Servers {
		run.Recap = append(run.Recap, runs.Recap{Server: server})
	}
	return run, nil
}
