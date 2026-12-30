// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package playbook is Fleet's own playbooks: files with steps that are done on
// servers one after the other, and can be undone. It needs nothing installed,
// neither here nor on a server.
//
// file.go reads the files and write.go writes them, both as catalog.go
// describes the steps. plan.go decides what a run would do, engine.go runs it,
// and the kinds of steps are in step_*.go. Package api serves the apps.
package playbook

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
)

const (
	maxFileSize = 4 << 20
	maxNodes    = 200_000 // of a file, with everything its aliases repeat
	maxNameSize = 200
	maxWait     = 24 * time.Hour
	maxRetries  = 100
)

// What happens when a step fails.
const (
	OnFailStop     = "stop"
	OnFailRollback = "rollback"
)

// Playbook is a parsed file.
type Playbook struct {
	Title string
	About string
	// Hosts is a tag expression: the servers a run is for when it names none.
	Hosts   string
	OnFail  string // OnFailStop, OnFailRollback, or "" when the file does not say
	Inputs  []Input
	Rollout Rollout
	Steps   []Step
}

// Input is a value that is asked for before a run.
type Input struct {
	Name    string   `json:"name"`
	Label   string   `json:"label"`
	About   string   `json:"about"`
	Default string   `json:"default"`
	Choices []string `json:"choices"`
	// Required: a run cannot do without a value.
	Required bool `json:"required"`
	// Secret names the value in Fleet's secret store. Nobody is asked for it
	// then, and it is never shown.
	Secret string `json:"secret"`
}

// Rollout says in which groups the servers are taken. What is not said is zero.
type Rollout struct {
	First     int    `json:"first"`
	AtOnce    string `json:"at_once"` // "3" or "25%"
	StopAfter int    `json:"stop_after"`
	Pause     string `json:"pause"`
}

// Step is one step. Fields and Options hold what the catalog lists for its
// kind: string, []string, bool, or Retry. What the file does not say is not in
// them, except for fields that have a default.
type Step struct {
	Name    string
	Kind    string
	Fields  map[string]any
	Options map[string]any
}

// Retry says how often a step that failed is tried again.
type Retry struct {
	Times int    `json:"times"`
	Wait  string `json:"wait"`
}

// Files are the files beside the playbook that its steps name.
func (pb Playbook) Files() []string {
	files := []string{}
	for _, s := range pb.Steps {
		if from := s.text("from"); from != "" && !slices.Contains(files, from) {
			files = append(files, from)
		}
	}
	return files
}

func (s Step) text(id string) string { v, _ := s.Fields[id].(string); return v }

func (s Step) list(id string) []string { v, _ := s.Fields[id].([]string); return v }

func (s Step) toggle(id string) (value, given bool) { value, given = s.Fields[id].(bool); return }

func (s Step) option(id string) string { v, _ := s.Options[id].(string); return v }

func (s Step) optionList(id string) []string { v, _ := s.Options[id].([]string); return v }

func (s Step) optionOn(id string) bool { v, _ := s.Options[id].(bool); return v }

func (s Step) retry() (times int, wait time.Duration) {
	r, ok := s.Options["retry"].(Retry)
	if !ok {
		return 0, 0
	}
	return r.Times, duration(r.Wait)
}

// duration reads a duration that has been checked.
func duration(text string) time.Duration { d, _ := time.ParseDuration(text); return d }

// Problem is what is wrong with a playbook, and where.
type Problem struct {
	Title string // of the playbook, once it is known
	Step  int    // from 0; -1 for the playbook itself
	Name  string // of the step
	Field string // the field, or option, of the step, or as in "rollout.first"
	Line  int
	// Reason is a sentence for a person.
	Reason string
	// Hint is what the YAML parser said, when the file is not even YAML.
	Hint string
}

func (p *Problem) Error() string {
	where := "playbook"
	if p.Title != "" {
		where += fmt.Sprintf(" %q", p.Title)
	}
	switch {
	case p.Step >= 0 && p.Name != "":
		where += fmt.Sprintf(" step %q", p.Name)
	case p.Step >= 0:
		where += fmt.Sprintf(" step %d", p.Step+1)
	}
	if p.Line > 0 {
		where += fmt.Sprintf(" (line %d)", p.Line)
	}
	if p.Hint != "" {
		return where + " cannot be read: " + p.Reason + " (" + p.Hint + ")"
	}
	return where + ": " + p.Reason
}

// Parse reads a playbook and checks everything that can be checked without the
// files it names. What it does not know is an error: a misspelled "check" or
// "rollback" would leave a step without its guard or its undo, and nothing
// would say so. comments reports whether the file has comments.
//
// A playbook without steps is one that somebody is still writing: it is
// returned, and Runnable says what is missing.
func Parse(data []byte) (pb Playbook, comments bool, err error) {
	if len(data) > maxFileSize {
		return Playbook{}, false, &Problem{Step: -1, Reason: "the file is too large for a playbook"}
	}
	var doc, more yaml.Node
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return Playbook{}, false, syntaxProblem(data, err)
	}
	if err := dec.Decode(&more); err == nil {
		return Playbook{}, false, &Problem{Step: -1, Line: more.Line, Reason: "the file holds more than one document; put each playbook in its own file"}
	} else if !errors.Is(err, io.EOF) {
		return Playbook{}, false, syntaxProblem(data, err)
	}
	r := &reader{step: -1}
	defer func() {
		// The reader gives up where it finds a problem, wherever it is.
		if problem, ok := recover().(*Problem); ok {
			problem.Title = r.pb.Title
			pb, err = r.pb, problem
		} else if problem != nil {
			panic(problem)
		}
	}()
	root := &yaml.Node{Kind: yaml.MappingNode, Line: 1}
	if len(doc.Content) > 0 {
		root = doc.Content[0]
	}
	r.playbook(root)
	return r.pb, hasComments(&doc), nil
}

var yamlLine = regexp.MustCompile(`^yaml: (?:line (\d+): )?`)

// Bounds on the files that are searched for the line of an error: each line means
// reading the file up to there once more.
const (
	maxSearchedLines = 500
	maxSearchedBytes = 8 << 20 // read in all
)

// brokenLine finds the line from which on a file cannot be read. The parser
// often names the line where the list or the block begins that has the mistake.
func brokenLine(data []byte, otherwise int) int {
	lines := strings.SplitAfter(string(data), "\n")
	if len(lines) > maxSearchedLines || len(lines)*len(data) > maxSearchedBytes {
		return otherwise
	}
	for n := len(lines); n > 0; n-- {
		var node yaml.Node
		if err := yaml.Unmarshal([]byte(strings.Join(lines[:n-1], "")), &node); err == nil {
			return n
		}
	}
	return otherwise
}

func syntaxProblem(data []byte, err error) error {
	p := &Problem{Step: -1}
	text := err.Error()
	if m := yamlLine.FindStringSubmatch(text); m != nil {
		p.Line, _ = strconv.Atoi(m[1])
		text = text[len(m[0]):]
	}
	p.Line = brokenLine(data, p.Line)
	p.Hint, p.Reason = text, "something is missing or not indented like the lines around it"
	for _, usual := range usualMistakes {
		if strings.Contains(text, usual.says) {
			p.Reason = usual.means
			break
		}
	}
	return p
}

// usualMistakes are what is most often behind an error of the YAML parser.
var usualMistakes = []struct{ says, means string }{
	{"cannot start any token", "a text that begins with a sign such as @, % or ` has to stand in quotes, and lines are indented with spaces, not tabs"},
	{"found a tab", "lines have to be indented with spaces, not tabs"},
	{"mapping values are not allowed", "a text with a colon has to stand in quotes, or something is wrong with the line before"},
	{"could not find expected ':'", "a colon is missing after a name"},
	{"found unexpected end of stream", "a quote is not closed"},
	{"expected ',' or", "a bracket is not closed, or a comma is missing"},
	{"unknown anchor", "it refers with * to something that has no name; a text that begins with * has to stand in quotes"},
}

func hasComments(n *yaml.Node) bool {
	return n.HeadComment+n.LineComment+n.FootComment != "" || slices.ContainsFunc(n.Content, hasComments)
}

// Runnable reports what keeps a playbook that Parse returned from being run.
func (pb Playbook) Runnable() error {
	if len(pb.Steps) == 0 {
		return &Problem{Title: pb.Title, Step: -1, Field: "steps", Reason: "it has no steps yet"}
	}
	return nil
}

// Load reads a playbook file that can be run.
func Load(file string) (Playbook, []byte, error) {
	data, err := readFile(file)
	if err != nil {
		return Playbook{}, nil, err
	}
	pb, _, err := Parse(data)
	if err == nil {
		err = pb.Runnable()
	}
	return pb, data, err
}

// Check is Load that also looks at the files the playbook names and at its
// tag expression.
func Check(file, configDir string) (Playbook, error) {
	pb, _, err := Load(file)
	if err == nil {
		err = pb.checkFiles(file, configDir)
	}
	if err == nil && pb.Hosts != "" && core.CheckTagExpr(pb.Hosts) != nil {
		err = &Problem{Title: pb.Title, Step: -1, Field: "hosts", Reason: fmt.Sprintf("%q is not a tag expression; write it like role=web", pb.Hosts)}
	}
	return pb, err
}

func readFile(file string) ([]byte, error) {
	info, err := os.Stat(file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("there is no playbook %s", file)
	case err != nil:
		return nil, fmt.Errorf("read playbook: %w", err)
	case !info.Mode().IsRegular():
		return nil, fmt.Errorf("%s is not a playbook file", file)
	case info.Size() > maxFileSize:
		return nil, fmt.Errorf("%s is too large for a playbook", file)
	}
	data, err := os.ReadFile(file) // #nosec G304 -- reading the playbook the user chose is what this does
	if err != nil {
		return nil, fmt.Errorf("read playbook: %w", err)
	}
	return data, nil
}

// reader turns the YAML tree into a Playbook. It panics with a *Problem.
type reader struct {
	pb    Playbook
	step  int
	name  string
	nodes int
}

func (r *reader) fail(n *yaml.Node, field, format string, args ...any) {
	line := 0
	if n != nil {
		line = n.Line
	}
	panic(&Problem{Step: r.step, Name: r.name, Field: field, Line: line, Reason: fmt.Sprintf(format, args...)})
}

type pair struct{ key, value *yaml.Node }

// resolve follows an alias.
func (r *reader) resolve(n *yaml.Node, field string) *yaml.Node {
	for n.Kind == yaml.AliasNode {
		if r.nodes++; r.nodes > maxNodes {
			r.fail(n, field, "it repeats itself too often")
		}
		n = n.Alias
	}
	return n
}

// mapping returns the entries of a mapping, merged ones ("<<") included.
func (r *reader) mapping(n *yaml.Node, field, what string) []pair {
	n = r.resolve(n, field)
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		return nil
	}
	if n.Kind != yaml.MappingNode {
		r.fail(n, field, "%s has to be a list of names and values", what)
	}
	var pairs, merged []pair
	there := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if r.nodes++; r.nodes > maxNodes {
			r.fail(n, field, "it repeats itself too often")
		}
		key, value := r.resolve(n.Content[i], field), n.Content[i+1]
		if key.Tag == "!!merge" {
			from := []*yaml.Node{value}
			if list := r.resolve(value, field); list.Kind == yaml.SequenceNode {
				from = list.Content
			}
			for _, m := range from {
				merged = append(merged, r.mapping(m, field, what)...)
			}
			continue
		}
		if key.Kind != yaml.ScalarNode {
			r.fail(key, field, "%s has something that is not a name before a colon", what)
		}
		if there[key.Value] {
			r.fail(key, field, "%q is there twice", key.Value)
		}
		there[key.Value] = true
		pairs = append(pairs, pair{key, value})
	}
	for _, m := range merged {
		if !there[m.key.Value] {
			there[m.key.Value] = true
			pairs = append(pairs, m)
		}
	}
	return pairs
}

func (r *reader) sequence(n *yaml.Node, field, what string) []*yaml.Node {
	n = r.resolve(n, field)
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		r.fail(n, field, "%s has to be a list", what)
	}
	return n.Content
}

// scalar is the text of a single value. As in every playbook so far, a number
// or a word like true is taken as it is written.
func (r *reader) scalar(n *yaml.Node, field string) string {
	n = r.resolve(n, field)
	if n.Kind != yaml.ScalarNode {
		r.fail(n, field, "%s has to be a single value", last(field))
	}
	if n.Tag == "!!null" {
		return ""
	}
	if strings.ContainsRune(n.Value, 0) || !utf8.ValidString(n.Value) {
		r.fail(n, field, "%s has characters that are not text", last(field))
	}
	return n.Value
}

func (r *reader) number(n *yaml.Node, field string) int {
	text := r.scalar(n, field)
	v, err := strconv.Atoi(text)
	if err != nil || v < 1 || v > 1_000_000 {
		r.fail(n, field, "%q is not a number from 1 on", text)
	}
	return v
}

func (r *reader) toggle(n *yaml.Node, field string) bool {
	switch text := r.scalar(n, field); strings.ToLower(text) {
	case "true", "yes", "on":
		return true
	case "false", "no", "off":
		return false
	default:
		r.fail(n, field, "%q is neither true nor false", text)
	}
	return false
}

func (r *reader) duration(n *yaml.Node, field string) string {
	text := strings.TrimSpace(r.scalar(n, field))
	d, err := time.ParseDuration(text)
	switch {
	case err != nil:
		r.fail(n, field, "%q is not a time; write it like 30s, 5m or 1h30m", text)
	case d <= 0 || d > maxWait:
		r.fail(n, field, "%q is not a time between a moment and 24 hours", text)
	}
	return text
}

// line is a text of one line.
func (r *reader) line(n *yaml.Node, field string) string {
	text := strings.TrimSpace(r.scalar(n, field))
	if strings.ContainsFunc(text, unicode.IsControl) {
		r.fail(n, field, "%s has to be on one line", last(field))
	}
	return text
}

func last(field string) string { return field[strings.LastIndexByte(field, '.')+1:] }

func (r *reader) unknown(key *yaml.Node, known []string) {
	r.fail(key, key.Value, "%q is not known here; there is %s", key.Value, strings.Join(known, ", "))
}

func (r *reader) playbook(root *yaml.Node) {
	var steps, onFail *yaml.Node
	hasSteps := false
	pairs := r.mapping(root, "", "a playbook")
	for _, p := range pairs {
		if p.key.Value == "name" {
			// v1 took any text; one is cut only where it is shown.
			r.pb.Title = strings.TrimSpace(r.scalar(p.value, "title"))
		}
	}
	for _, p := range pairs {
		switch p.key.Value {
		case "name":
		case "about":
			r.pb.About = strings.TrimSpace(r.scalar(p.value, "about"))
		case "hosts":
			r.pb.Hosts = strings.TrimSpace(r.scalar(p.value, "hosts"))
		case "inputs":
			r.inputs(p.value)
		case "rollout":
			r.rollout(p.value)
		case "on_fail":
			onFail = p.value
			if r.pb.OnFail = r.line(p.value, "on_fail"); r.pb.OnFail != "" && r.pb.OnFail != OnFailStop && r.pb.OnFail != OnFailRollback {
				r.fail(onFail, "on_fail", "%q is neither %s nor %s", r.pb.OnFail, OnFailStop, OnFailRollback)
			}
		case "steps":
			steps, hasSteps = p.value, true
		default:
			r.unknown(p.key, []string{"name", "about", "hosts", "inputs", "rollout", "on_fail", "steps"})
		}
	}
	if r.pb.Title == "" {
		r.fail(root, "title", "the playbook's name is required")
	}
	if hasSteps {
		for i, n := range r.sequence(steps, "steps", "steps") {
			r.step, r.name = i, ""
			r.readStep(n)
		}
		r.step, r.name = -1, ""
	}
}

func (r *reader) inputs(n *yaml.Node) {
	for i, p := range r.mapping(n, "inputs", "inputs") {
		at := fmt.Sprintf("inputs.%d.", i)
		in := Input{Name: p.key.Value, Choices: []string{}}
		if why := badInputName(in.Name); why != "" {
			r.fail(p.key, at+"name", "%s", why)
		}
		required := (*bool)(nil)
		hasDefault := false
		for _, f := range r.mapping(p.value, at+"name", "the input "+in.Name) {
			switch f.key.Value {
			case "label":
				in.Label = r.line(f.value, at+"label")
			case "about":
				in.About = strings.TrimSpace(r.scalar(f.value, at+"about"))
			case "default":
				in.Default, hasDefault = r.scalar(f.value, at+"default"), true
			case "choices":
				for _, c := range r.sequence(f.value, at+"choices", "choices") {
					in.Choices = append(in.Choices, r.scalar(c, at+"choices"))
				}
			case "required":
				v := r.toggle(f.value, at+"required")
				required = &v
			case "secret":
				in.Secret = r.line(f.value, at+"secret")
				if err := core.ValidateSecretName(in.Secret); err != nil {
					r.fail(f.value, at+"secret", "%q is not the name of a secret", in.Secret)
				}
			default:
				p := &Problem{Step: -1, Field: at + f.key.Value, Line: f.key.Line, Reason: fmt.Sprintf("%q is not known here; there is label, about, default, choices, required, secret", f.key.Value)}
				panic(p)
			}
		}
		if in.Label == "" {
			in.Label = in.Name
		}
		if in.Secret != "" && (hasDefault || len(in.Choices) > 0) {
			r.fail(p.key, at+"secret", "%s comes from Fleet's secret store, so it has neither a default nor choices", in.Name)
		}
		if in.Default != "" && len(in.Choices) > 0 && !slices.Contains(in.Choices, in.Default) {
			r.fail(p.key, at+"default", "%q is not one of the choices", in.Default)
		}
		// An empty value in a command can do harm, so it has to be wanted.
		in.Required = in.Secret == "" && !hasDefault
		if required != nil {
			in.Required = *required && in.Secret == ""
		}
		r.pb.Inputs = append(r.pb.Inputs, in)
	}
}

var atOncePattern = regexp.MustCompile(`^([1-9][0-9]{0,5}|(100|[1-9][0-9]?)%)$`)

// ValidAtOnce reports whether text is a number or a share of servers.
func ValidAtOnce(text string) bool { return atOncePattern.MatchString(text) }

func (r *reader) rollout(n *yaml.Node) {
	for _, p := range r.mapping(n, "rollout", "rollout") {
		switch at := "rollout." + p.key.Value; p.key.Value {
		case "first":
			r.pb.Rollout.First = r.number(p.value, at)
		case "at_once":
			if r.pb.Rollout.AtOnce = r.line(p.value, at); !ValidAtOnce(r.pb.Rollout.AtOnce) {
				r.fail(p.value, at, "%q is neither a number of servers nor a share such as 25%%", r.pb.Rollout.AtOnce)
			}
		case "stop_after":
			r.pb.Rollout.StopAfter = r.number(p.value, at)
		case "pause":
			r.pb.Rollout.Pause = r.duration(p.value, at)
		default:
			panic(&Problem{Step: -1, Field: at, Line: p.key.Line, Reason: fmt.Sprintf("%q is not known here; there is first, at_once, stop_after, pause", p.key.Value)})
		}
	}
}

func (r *reader) readStep(n *yaml.Node) {
	step := Step{Fields: map[string]any{}, Options: map[string]any{}}
	pairs := r.mapping(n, "", "a step")
	for _, p := range pairs {
		if p.key.Value == "name" {
			step.Name = strings.TrimSpace(r.scalar(p.value, "name"))
			r.name = step.Name
		}
	}
	if step.Name == "" {
		r.fail(n, "name", "the step has no name")
	}
	kind := StepKind{}
	setKind := func(key *yaml.Node, name string) {
		if kind.Kind != "" && kind.Kind != name {
			r.fail(key, "kind", "a step does one thing, and this one has both %s and %s; make two steps of it", kind.Kind, name)
		}
		kind, _ = kindOf(name)
	}
	command, _ := kindOf(KindCommand)
	for _, p := range pairs {
		key := p.key.Value
		if key == "name" {
			continue
		}
		if f, ok := field(stepOptions, key); ok {
			if v := r.value(p.value, f); v != nil {
				step.Options[key] = v
			}
			continue
		}
		if f, ok := field(command.Fields, key); ok { // written without "command:", as ever
			setKind(p.key, KindCommand)
			if v := r.value(p.value, f); v != nil {
				step.Fields[key] = v
			}
			continue
		}
		k, ok := kindOf(key)
		if !ok || key == KindCommand {
			known := []string{"name", "apply", "check", "rollback"}
			for _, k := range stepKinds {
				if k.Kind != KindCommand {
					known = append(known, k.Kind)
				}
			}
			for _, o := range stepOptions {
				known = append(known, o.ID)
			}
			r.unknown(p.key, known)
		}
		setKind(p.key, key)
		if k.scalar != "" {
			r.scalarKind(&step, k, p.value)
			continue
		}
		for _, f := range r.mapping(p.value, "", key) {
			known, ok := field(k.Fields, f.key.Value)
			if !ok {
				ids := make([]string, len(k.Fields))
				for i := range k.Fields {
					ids[i] = k.Fields[i].ID
				}
				r.unknown(f.key, ids)
			}
			if v := r.value(f.value, known); v != nil {
				step.Fields[known.ID] = v
			}
		}
	}
	if kind.Kind == "" {
		r.fail(n, "kind", "the step does not say what to do; a command goes behind apply")
	}
	step.Kind = kind.Kind
	r.checkStep(n, &step, kind)
	r.pb.Steps = append(r.pb.Steps, step)
}

func (r *reader) scalarKind(step *Step, k StepKind, n *yaml.Node) {
	if k.Kind == KindUpdates {
		if text := r.line(n, k.scalar); text != "all" {
			r.fail(n, k.scalar, "updates can only be \"all\"")
		}
		return
	}
	f := k.Fields[0]
	if v := r.value(n, f); v != nil {
		step.Fields[f.ID] = v
	}
}

// value reads a field as its kind wants it, or returns nil for nothing.
func (r *reader) value(n *yaml.Node, f Field) any {
	switch f.Kind {
	case fieldList, fieldSteps:
		list := []string{}
		if n = r.resolve(n, f.ID); n.Kind == yaml.ScalarNode {
			if text := r.line(n, f.ID); text != "" {
				list = append(list, text)
			}
		} else {
			for _, item := range r.sequence(n, f.ID, f.ID) {
				if text := r.line(item, f.ID); text != "" && !slices.Contains(list, text) {
					list = append(list, text)
				}
			}
		}
		if len(list) == 0 {
			return nil
		}
		for _, text := range list {
			r.choice(n, f, text)
		}
		return list
	case fieldToggle:
		if r.scalar(n, f.ID) == "" {
			return nil
		}
		return r.toggle(n, f.ID)
	case fieldRetry:
		retry := Retry{Times: 1, Wait: "5s"}
		pairs := r.mapping(n, f.ID, "retry")
		if len(pairs) == 0 {
			return nil
		}
		for _, p := range pairs {
			switch p.key.Value {
			case "times":
				if retry.Times = r.number(p.value, f.ID); retry.Times > maxRetries {
					r.fail(p.value, f.ID, "a step can be tried again at most %d times", maxRetries)
				}
			case "wait":
				retry.Wait = r.duration(p.value, f.ID)
			default:
				r.fail(p.key, f.ID, "%q is not known here; there is times, wait", p.key.Value)
			}
		}
		return retry
	case fieldLong:
		// An empty file is one, too.
		if n = r.resolve(n, f.ID); n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
			return nil
		}
		return r.scalar(n, f.ID)
	case fieldCommand:
		if text := r.scalar(n, f.ID); strings.TrimSpace(text) != "" {
			return text
		}
		return nil
	case fieldDuration:
		if r.scalar(n, f.ID) == "" {
			return nil
		}
		return r.duration(n, f.ID)
	}
	text := r.line(n, f.ID)
	if text == "" {
		return nil
	}
	r.choice(n, f, text)
	return text
}

func (r *reader) choice(n *yaml.Node, f Field, text string) {
	if len(f.Choices) == 0 || slices.ContainsFunc(f.Choices, func(c Choice) bool { return c.ID == text }) {
		return
	}
	ids := make([]string, len(f.Choices))
	for i := range f.Choices {
		ids[i] = f.Choices[i].ID
	}
	r.fail(n, f.ID, "%q is not one of %s", text, strings.Join(ids, ", "))
}

// checkStep checks what the fields of a step say together.
func (r *reader) checkStep(n *yaml.Node, step *Step, kind StepKind) {
	oneOf := map[string][]string{}
	for _, f := range kind.Fields {
		_, given := step.Fields[f.ID]
		if f.OneOf != "" {
			if _, ok := oneOf[f.OneOf]; !ok {
				oneOf[f.OneOf] = nil
			}
			if given {
				oneOf[f.OneOf] = append(oneOf[f.OneOf], f.ID)
			}
		}
		switch {
		case !given && f.Default != nil:
			step.Fields[f.ID] = f.Default
		case !given && !f.Optional && f.ID == "apply":
			r.fail(n, f.ID, "the step has no command to run (apply)")
		case !given && !f.Optional:
			r.fail(n, f.ID, "%s is missing", f.ID)
		case given && f.Needs != "":
			if _, ok := step.Fields[f.Needs]; !ok {
				r.fail(n, f.ID, "%s only goes together with %s", f.ID, f.Needs)
			}
		}
	}
	for group, given := range oneOf {
		var ids []string
		for _, f := range kind.Fields {
			if f.OneOf == group {
				ids = append(ids, f.ID)
			}
		}
		switch len(given) {
		case 0:
			r.fail(n, ids[0], "one of %s has to be there", strings.Join(ids, ", "))
		case 1:
		default:
			r.fail(n, given[1], "only one of %s can be there", strings.Join(ids, ", "))
		}
	}
	for _, f := range kind.Fields {
		if f.fills {
			for _, text := range append(step.list(f.ID), step.text(f.ID)) {
				if err := r.pb.checkNames(text, false); err != nil {
					r.fail(n, f.ID, "%v", err)
				}
			}
		}
	}
	// What has no names to fill in can be checked right now.
	if id, err := step.checkValues(func(s string) (string, bool) { return s, !strings.Contains(s, "{{") }); err != nil {
		r.fail(n, id, "%v", err)
	}
	if on, _ := step.toggle("values"); on {
		if err := r.pb.checkNames(step.text("text"), true); err != nil {
			r.fail(n, "text", "%v", err)
		}
	}
	if from := step.text("from"); from != "" {
		if err := checkFrom(from); err != nil {
			r.fail(n, "from", "%v", err)
		}
	}
	if _, given := step.toggle("at_boot"); step.Kind == KindService && !given && step.text("state") == "" {
		r.fail(n, "state", "say what the service should be: a state, at_boot, or both")
	}
	if when := step.option("when"); when != "" {
		if err := core.CheckTagExpr(when); err != nil {
			r.fail(n, "when", "%q is not a tag expression; write it like role=web", when)
		}
	}
	for _, name := range step.optionList("if_changed") {
		if !slices.ContainsFunc(r.pb.Steps, func(s Step) bool { return s.Name == name }) {
			r.fail(n, "if_changed", "there is no earlier step %q", name)
		}
	}
}

// checkFrom refuses paths that leave the playbook's folder. Links are looked
// at when the file is read.
func checkFrom(from string) error {
	switch {
	case strings.Contains(from, "{{"):
		return errors.New("the name of the file cannot have values in it, because an approval has to cover the file")
	case strings.Contains(from, `\`), strings.HasPrefix(from, "/"), path.Clean(from) != from || from == ".", !fs.ValidPath(from), len(from) > 2 && from[1] == ':':
		return fmt.Errorf("%q has to be a file in the playbook's folder, written like files/shop.conf", from)
	}
	return nil
}

var (
	modePattern = regexp.MustCompile(`^0?[0-7]{3,4}$`)
	userPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}\$?$`)
)

// checkValues checks the values of a step as they are after fill, which
// reports whether it could fill in all names. It returns the field with the
// problem.
func (s Step) checkValues(fill func(string) (string, bool)) (field string, err error) {
	check := func(id string, good func(string) bool, format string) {
		if err != nil {
			return
		}
		for _, text := range append(slices.Clone(s.list(id)), s.text(id)) {
			if text == "" {
				continue
			}
			if value, ok := fill(text); ok && !good(value) {
				field, err = id, fmt.Errorf(format, value)
				return
			}
		}
	}
	switch s.Kind {
	case KindPackage:
		check("name", tasks.ValidPackage, "%q is not the name of a package")
	case KindService:
		check("name", tasks.ValidUnit, "%q is not the name of a service")
	case KindFile:
		check("to", func(p string) bool {
			return tasks.ValidPath(p) && !strings.HasSuffix(p, "/") && !strings.HasSuffix(p, `\`)
		}, "%q is not the whole path of a file on the server")
		check("mode", func(m string) bool { return modePattern.MatchString(m) && strings.Trim(m, "0") != "" }, "%q are not permissions; write them like 0644")
		check("owner", userPattern.MatchString, "%q is not the name of a user")
		check("group", userPattern.MatchString, "%q is not the name of a group")
	case KindWait:
		check("port", func(p string) bool { n, err := strconv.Atoi(p); return err == nil && n > 0 && n < 65536 }, "%q is not a port from 1 to 65535")
		check("url", validURL, "%q is not a web address; write it like http://localhost/health")
		check("status", func(p string) bool { n, err := strconv.Atoi(p); return err == nil && n >= 100 && n < 600 }, "%q is not a status from 100 to 599")
	}
	return field, err
}

// validURL accepts what needs no quoting anywhere.
func validURL(text string) bool {
	if strings.ContainsFunc(text, func(r rune) bool { return r <= ' ' || r > '~' || strings.ContainsRune("\"'`\\<>^{}|$", r) }) {
		return false
	}
	u, err := url.Parse(text)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != ""
}

// shortName bounds a name where it is shown.
func shortName(name string) string {
	name = strings.Join(strings.Fields(name), " ")
	if r := []rune(name); len(r) > maxNameSize {
		return string(r[:maxNameSize]) + "…"
	}
	return name
}
