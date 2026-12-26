// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package playbook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"
)

// Document is a playbook as the apps' editor has it.
type Document struct {
	Title   string          `json:"title"`
	About   string          `json:"about"`
	Hosts   string          `json:"hosts"`
	OnFail  string          `json:"on_fail"`
	Inputs  []Input         `json:"inputs"`
	Rollout DocumentRollout `json:"rollout"`
	Steps   []DocumentStep  `json:"steps"`
}

// DocumentRollout is a Rollout whose at_once may be written as a number, too.
type DocumentRollout struct {
	First     int    `json:"first"`
	AtOnce    Text   `json:"at_once"`
	StopAfter int    `json:"stop_after"`
	Pause     string `json:"pause"`
}

// DocumentStep is a step in it. Summary and Undo are only for reading.
type DocumentStep struct {
	Name    string         `json:"name"`
	Kind    string         `json:"kind"`
	Summary string         `json:"summary"`
	Undo    bool           `json:"undo"`
	Fields  map[string]any `json:"fields"`
	Options map[string]any `json:"options"`
}

// Text is a JSON string, or a number taken as it is written.
type Text string

func (t *Text) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*t = Text(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(data, &n); err != nil {
		return err
	}
	*t = Text(n)
	return nil
}

// Document returns the playbook for the editor.
func (pb Playbook) Document() Document {
	d := Document{Title: pb.Title, About: pb.About, Hosts: pb.Hosts, OnFail: pb.OnFail, Inputs: slices.Clone(pb.Inputs), Steps: []DocumentStep{},
		Rollout: DocumentRollout{First: pb.Rollout.First, AtOnce: Text(pb.Rollout.AtOnce), StopAfter: pb.Rollout.StopAfter, Pause: pb.Rollout.Pause}}
	if d.OnFail == "" {
		d.OnFail = OnFailStop
	}
	if d.Inputs == nil {
		d.Inputs = []Input{}
	}
	for i, s := range pb.Steps {
		kind, _ := kindOf(s.Kind)
		fields := maps.Clone(s.Fields)
		for _, f := range kind.Fields {
			if value, ok := fields[f.ID].(string); ok && f.Kind == fieldNumber {
				if n, err := strconv.Atoi(value); err == nil {
					fields[f.ID] = n
				}
			}
		}
		options := maps.Clone(s.Options)
		if options["if_changed"] == nil {
			options["if_changed"] = []string{}
		}
		d.Steps = append(d.Steps, DocumentStep{Name: s.Name, Kind: s.Kind, Summary: pb.Summary(i), Undo: s.CanUndo(), Fields: fields, Options: options})
	}
	return d
}

// Write returns the text of a playbook file. What is wrong with the document
// is a *Problem, found by reading that text again: so nothing is written that
// cannot be read, and nothing that says something else.
func Write(d Document) ([]byte, error) {
	root := mapping()
	put(root, "name", oneLine(d.Title))
	put(root, "about", unixLines(d.About))
	put(root, "hosts", strings.TrimSpace(d.Hosts))
	if len(d.Inputs) > 0 {
		inputs := mapping()
		for i, in := range d.Inputs {
			if slices.ContainsFunc(d.Inputs[:i], func(other Input) bool { return other.Name == in.Name }) {
				return nil, &Problem{Title: d.Title, Step: -1, Field: fmt.Sprintf("inputs.%d.name", i), Reason: fmt.Sprintf("there is another input %q", in.Name)}
			}
			add(inputs, in.Name, writeInput(in))
		}
		add(root, "inputs", inputs)
	}
	rollout := mapping()
	putNumber(rollout, "first", d.Rollout.First)
	if n, err := strconv.Atoi(string(d.Rollout.AtOnce)); err == nil && n > 0 {
		putNumber(rollout, "at_once", n)
	} else {
		put(rollout, "at_once", oneLine(string(d.Rollout.AtOnce)))
	}
	putNumber(rollout, "stop_after", d.Rollout.StopAfter)
	put(rollout, "pause", oneLine(d.Rollout.Pause))
	if len(rollout.Content) > 0 {
		add(root, "rollout", rollout)
	}
	if d.OnFail != OnFailStop {
		put(root, "on_fail", oneLine(d.OnFail))
	}
	steps := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for i, s := range d.Steps {
		n, problem := writeStep(s)
		if problem != nil {
			problem.Title, problem.Step, problem.Name = d.Title, i, s.Name
			return nil, problem
		}
		steps.Content = append(steps.Content, n)
	}
	if len(d.Steps) == 0 {
		steps.Style = yaml.FlowStyle
	}
	add(root, "steps", steps)

	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := encoder.Encode(root); err != nil {
		return nil, &Problem{Title: d.Title, Step: -1, Reason: "it cannot be written as a file: " + err.Error()}
	}
	_ = encoder.Close()
	pb, _, err := Parse(out.Bytes())
	if err != nil {
		if problem, ok := err.(*Problem); ok {
			problem.Line = 0 // of a file nobody has seen
		}
		return nil, err
	}
	// The long texts have to come out as they went in.
	for i, step := range d.Steps {
		for id, value := range step.Fields {
			given, isText := value.(string)
			if read, ok := pb.Steps[i].Fields[id].(string); isText && ok && strings.Contains(given, "\n") && read != unixLines(given) {
				return nil, &Problem{Title: d.Title, Step: i, Name: step.Name, Field: id, Reason: "this text cannot be kept in a file"}
			}
		}
	}
	return out.Bytes(), nil
}

func mapping() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"} }

func add(m *yaml.Node, key string, value *yaml.Node) {
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
}

// put adds a text, unless it is empty. What could be taken for something else
// than a text is quoted by the encoder.
func put(m *yaml.Node, key, value string) {
	if value != "" {
		add(m, key, scalarNode(value))
	}
}

func putNumber(m *yaml.Node, key string, n int) {
	if n != 0 {
		add(m, key, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(n)})
	}
}

// scalarNode writes a text of several lines as a block, if a block can hold it
// without any subtlety.
func scalarNode(value string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
	if !strings.Contains(value, "\n") {
		return n
	}
	n.Style = yaml.LiteralStyle
	lines := strings.Split(value, "\n")
	if lines[0] == "" || strings.ContainsAny(lines[0][:1], " \t") || strings.HasSuffix(value, "\n\n") ||
		slices.ContainsFunc(lines, func(l string) bool { return strings.TrimRight(l, " \t") != l }) ||
		strings.ContainsFunc(value, func(r rune) bool { return r != '\n' && r != '\t' && !unicode.IsPrint(r) }) {
		n.Style = yaml.DoubleQuotedStyle
	}
	return n
}

// oneLine and unixLines take out what an editor of another system puts in.
func oneLine(s string) string   { return strings.TrimSpace(unixLines(s)) }
func unixLines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

func writeInput(in Input) *yaml.Node {
	n := mapping()
	if in.Label != in.Name {
		put(n, "label", oneLine(in.Label))
	}
	put(n, "about", unixLines(in.About))
	if len(in.Choices) > 0 {
		choices := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
		for _, c := range in.Choices {
			choices.Content = append(choices.Content, scalarNode(c))
		}
		add(n, "choices", choices)
	}
	if in.Secret != "" {
		put(n, "secret", oneLine(in.Secret))
		return n
	}
	hasDefault := in.Default != "" || !in.Required
	if hasDefault {
		add(n, "default", scalarNode(in.Default))
	}
	if in.Required && hasDefault {
		add(n, "required", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
	}
	return n
}

func writeStep(s DocumentStep) (*yaml.Node, *Problem) {
	n := mapping()
	put(n, "name", oneLine(s.Name))
	kind, ok := kindOf(s.Kind)
	if !ok {
		return nil, &Problem{Field: "kind", Reason: fmt.Sprintf("there is no kind of step %q", s.Kind)}
	}
	fields, problem := writeFields(kind.Fields, s.Fields)
	if problem != nil {
		return nil, problem
	}
	switch {
	case kind.Kind == KindCommand:
		n.Content = append(n.Content, fields.Content...)
	case kind.Kind == KindUpdates:
		put(n, kind.Kind, "all")
	case kind.scalar != "":
		value := scalarNode("")
		if len(fields.Content) > 0 {
			value = fields.Content[1]
		} else if text, ok := kind.Fields[0].Default.(string); ok {
			value = scalarNode(text)
		}
		add(n, kind.Kind, value)
	default:
		add(n, kind.Kind, fields)
	}
	options, problem := writeFields(stepOptions, s.Options)
	if problem != nil {
		return nil, problem
	}
	n.Content = append(n.Content, options.Content...)
	return n, nil
}

// writeFields writes what is filled in, in the order of the catalog.
func writeFields(fields []Field, values map[string]any) (*yaml.Node, *Problem) {
	for _, id := range slices.Sorted(maps.Keys(values)) {
		if _, ok := field(fields, id); !ok {
			return nil, &Problem{Field: id, Reason: fmt.Sprintf("%q is not known here", id)}
		}
	}
	n := mapping()
	for _, f := range fields {
		value := values[f.ID]
		if s, ok := value.(string); ok {
			if f.Kind != fieldCommand && f.Kind != fieldLong {
				s = oneLine(s)
			} else if s = unixLines(s); f.Kind == fieldCommand && strings.TrimSpace(s) == "" {
				s = ""
			}
			// An empty text is a file without content, when nothing else is.
			if s == "" && (f.Kind != fieldLong || filledIn(values["from"])) || value == f.Default {
				continue
			}
			add(n, f.ID, scalarNode(s))
			continue
		}
		if off, isToggle := value.(bool); isToggle && !off && f.ID != "at_boot" { // for all others the same as nothing
			continue
		}
		written, ok := writeValue(value)
		if !ok {
			return nil, &Problem{Field: f.ID, Reason: "this is not a value it can have"}
		}
		if written != nil {
			add(n, f.ID, written)
		}
	}
	return n, nil
}

func filledIn(value any) bool { s, _ := value.(string); return s != "" }

// writeValue writes anything but a text, or returns nil for nothing.
func writeValue(value any) (n *yaml.Node, ok bool) {
	switch v := value.(type) {
	case nil:
		return nil, true
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(v)}, true
	case int:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(v)}, true
	case float64:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatFloat(v, 'f', -1, 64)}, true
	case []string:
		list := make([]any, len(v))
		for i := range v {
			list[i] = v[i]
		}
		return writeValue(list)
	case []any:
		n = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			if s = oneLine(s); s != "" {
				n.Content = append(n.Content, scalarNode(s))
			}
		}
		switch len(n.Content) {
		case 0:
			return nil, true
		case 1:
			return n.Content[0], true
		}
		return n, true
	case Retry:
		return writeValue(map[string]any{"times": v.Times, "wait": v.Wait})
	case map[string]any: // retry
		n = mapping()
		n.Style = yaml.FlowStyle
		for _, key := range slices.Sorted(maps.Keys(v)) {
			item := v[key]
			if s, isText := item.(string); isText {
				put(n, key, oneLine(s))
				continue
			}
			written, ok := writeValue(item)
			if !ok {
				return nil, false
			}
			if written != nil {
				add(n, key, written)
			}
		}
		if len(n.Content) == 0 {
			return nil, true
		}
		return n, true
	}
	return nil, false
}
