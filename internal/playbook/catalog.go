// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package playbook

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cenvero/fleet/internal/tasks"
)

// Kinds of steps.
const (
	KindCommand = "command"
	KindPackage = "package"
	KindService = "service"
	KindFile    = "file"
	KindUpdates = "updates"
	KindRestart = "restart"
	KindWait    = "wait"
	KindAsk     = "ask"
)

// Kinds of fields, which say how an editor asks for them.
const (
	fieldText     = "text"
	fieldList     = "list" // of texts
	fieldLong     = "long" // several lines
	fieldCommand  = "command"
	fieldChoice   = "choice"
	fieldToggle   = "toggle"
	fieldNumber   = "number"
	fieldDuration = "duration" // "5m"
	fieldPath     = "path"     // on the server
	fieldFile     = "file"     // in the playbook's folder
	fieldService  = "service"
	fieldSteps    = "steps" // names of earlier steps
	fieldTags     = "tags"  // a tag expression
	fieldRetry    = "retry" // {"times": 3, "wait": "5s"}
)

// StepKind describes one kind of step: the file format, the editor and the
// checks all follow it.
type StepKind struct {
	Kind    string   `json:"kind"`
	Title   string   `json:"title"`
	About   string   `json:"about"`
	Systems []string `json:"systems"`
	// Undo says what undoing does, and is empty when nothing can be undone.
	Undo   string  `json:"undo"`
	Fields []Field `json:"fields"`

	// scalar is the field whose value a file has right behind the kind
	// ("restart: always"), without naming the field.
	scalar string
}

// Field is something a step or its options can say.
type Field struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	About    string   `json:"about,omitempty"`
	Kind     string   `json:"kind"`
	Optional bool     `json:"optional"`
	Default  any      `json:"default,omitempty"`
	Choices  []Choice `json:"choices,omitempty"`
	// OneOf: of the fields with the same value exactly one is filled in.
	OneOf string `json:"one_of,omitempty"`
	// Needs: only together with that other field.
	Needs string `json:"needs,omitempty"`

	// fills says that {{name}} in the value is replaced.
	fills bool
}

// Choice is one of the values a field can have.
type Choice struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

var (
	allSystems = []string{"linux", "darwin", "windows"}
	linuxOnly  = []string{"linux"}
)

var stepKinds = []StepKind{
	{
		Kind: KindPackage, Title: "Software", About: "Installs, updates or removes a package.", Systems: linuxOnly,
		Undo: "Fleet removes it again if this step installed it.",
		Fields: []Field{
			{ID: "name", Title: "Package", Kind: fieldList, fills: true},
			{ID: "state", Title: "It should be", Kind: fieldChoice, Optional: true, Default: "installed", Choices: []Choice{{"installed", "Installed"}, {"latest", "Up to date"}, {"removed", "Removed"}}},
		},
	},
	{
		Kind: KindFile, Title: "File", About: "Puts a file on the server, or changes the one that is there.", Systems: allSystems,
		Undo: "The former file comes back. If there was none, the new one is deleted.",
		Fields: []Field{
			{ID: "to", Title: "Where on the server", Kind: fieldPath, fills: true},
			{ID: "from", Title: "File to copy", Kind: fieldFile, Optional: true, OneOf: "source"},
			{ID: "text", Title: "Its text", Kind: fieldLong, Optional: true, OneOf: "source"},
			{ID: "values", Title: "Fill in the values", About: "Puts the values of the run in place of names such as {{version}} in the file.", Kind: fieldToggle, Optional: true},
			{ID: "mode", Title: "Permissions", About: "For example 0644. Not on Windows.", Kind: fieldText, Optional: true, fills: true},
			{ID: "owner", Title: "Owner", About: "Not on Windows.", Kind: fieldText, Optional: true, fills: true},
			{ID: "group", Title: "Group", About: "Not on Windows.", Kind: fieldText, Optional: true, fills: true},
		},
	},
	{
		Kind: KindService, Title: "Service", About: "Starts, stops or restarts a service.", Systems: []string{"linux", "windows"},
		Undo: "The service goes back to the state it was in.",
		Fields: []Field{
			{ID: "name", Title: "Service", Kind: fieldService, fills: true},
			{ID: "state", Title: "It should be", Kind: fieldChoice, Optional: true, Choices: []Choice{{"running", "Running"}, {"stopped", "Stopped"}, {"restarted", "Restarted"}, {"reloaded", "Told to read its settings again"}}},
			{ID: "at_boot", Title: "Start with the server", Kind: fieldToggle, Optional: true},
		},
	},
	{
		Kind: KindCommand, Title: "Command", About: "Runs a command of your own.", Systems: allSystems,
		Undo: "Fleet runs the command you gave for undoing it.",
		Fields: []Field{
			{ID: "apply", Title: "Command", Kind: fieldCommand},
			{ID: "check", Title: "Is it done already?", About: "When this command succeeds, the step is left out.", Kind: fieldCommand, Optional: true},
			{ID: "rollback", Title: "Undo it with", Kind: fieldCommand, Optional: true},
		},
	},
	{
		Kind: KindUpdates, Title: "Updates", About: "Installs the updates the system has ready.", Systems: allSystems,
		Fields: []Field{}, scalar: "what",
	},
	{
		Kind: KindRestart, Title: "Restart", About: "Restarts the server and goes on once it is back.", Systems: allSystems, scalar: "how",
		Fields: []Field{{ID: "how", Title: "Restart", Kind: fieldChoice, Optional: true, Default: "if_needed", Choices: []Choice{{"if_needed", "If it is needed"}, {"always", "Always"}}}},
	},
	{
		Kind: KindWait, Title: "Wait", About: "Goes on once something answers.", Systems: allSystems,
		Fields: []Field{
			{ID: "port", Title: "A port of the server is in use", Kind: fieldNumber, Optional: true, OneOf: "what", fills: true},
			{ID: "url", Title: "A web address answers, asked from the server", Kind: fieldText, Optional: true, OneOf: "what", fills: true},
			{ID: "command", Title: "A command succeeds", Kind: fieldCommand, Optional: true, OneOf: "what"},
			{ID: "status", Title: "With the status", About: "Without one, everything below 400 is good.", Kind: fieldNumber, Optional: true, Needs: "url"},
			{ID: "for", Title: "At most", Kind: fieldDuration, Optional: true, Default: "1m"},
		},
	},
	{
		Kind: KindAsk, Title: "Ask", About: "Stops until a person says that it may go on.", Systems: allSystems, scalar: "question",
		Fields: []Field{{ID: "question", Title: "Question", Kind: fieldText, fills: true}},
	},
}

var stepOptions = []Field{
	{ID: "when", Title: "Only on servers with", Kind: fieldTags, Optional: true},
	{ID: "systems", Title: "Only on", Kind: fieldList, Optional: true, Choices: []Choice{{"linux", "Linux"}, {"darwin", "macOS"}, {"windows", "Windows"}}},
	{ID: "if_changed", Title: "Only if one of these changed something", Kind: fieldSteps, Optional: true},
	{ID: "timeout", Title: "Give up after", Kind: fieldDuration, Optional: true},
	{ID: "retry", Title: "Try again", Kind: fieldRetry, Optional: true},
	{ID: "ignore_failure", Title: "Go on even if it fails", Kind: fieldToggle, Optional: true},
}

// Catalog lists what a step can be, in the order of display, and the options
// every step has.
func Catalog() (kinds []StepKind, options []Field) { return stepKinds, stepOptions }

func kindOf(kind string) (StepKind, bool) {
	i := slices.IndexFunc(stepKinds, func(k StepKind) bool { return k.Kind == kind })
	if i < 0 {
		return StepKind{}, false
	}
	return stepKinds[i], true
}

func field(fields []Field, id string) (Field, bool) {
	i := slices.IndexFunc(fields, func(f Field) bool { return f.ID == id })
	if i < 0 {
		return Field{}, false
	}
	return fields[i], true
}

// CanUndo reports whether Fleet can take back what the step does.
func (s Step) CanUndo() bool {
	switch s.Kind {
	case KindCommand:
		return s.text("rollback") != ""
	case KindPackage:
		return s.text("state") != "removed"
	case KindService, KindFile:
		return true
	}
	return false
}

// summary says in one short sentence what a step does. show makes the texts of
// the file readable.
func (s Step) summary(show func(string) string) string {
	list := func(id string) string { return show(andList(s.list(id))) }
	text := func(id string) string { return show(s.text(id)) }
	switch s.Kind {
	case KindCommand:
		if s.text("check") != "" {
			return "Runs a command, unless it is done already"
		}
		return "Runs a command"
	case KindPackage:
		switch s.text("state") {
		case "latest":
			return "Brings " + list("name") + " up to date"
		case "removed":
			return "Removes " + list("name")
		}
		return "Installs " + list("name")
	case KindService:
		name := text("name")
		boot := ""
		if at, given := s.toggle("at_boot"); given {
			boot = " does not start with the server"
			if at {
				boot = " starts with the server"
			}
		}
		what := map[string]string{"running": "Starts " + name + " if it does not run", "stopped": "Stops " + name, "restarted": "Restarts " + name, "reloaded": "Lets " + name + " read its settings again"}[s.text("state")]
		switch {
		case what == "":
			return "Makes sure that " + name + boot
		case boot != "":
			return what + ", and it" + boot
		}
		return what
	case KindFile:
		if from := s.text("from"); from != "" {
			return "Puts " + show(from) + " at " + text("to")
		}
		return "Writes " + text("to")
	case KindUpdates:
		return "Installs all updates"
	case KindRestart:
		if s.text("how") == "always" {
			return "Restarts the server and waits until it is back"
		}
		return "Restarts the server if it needs that"
	case KindWait:
		switch {
		case s.text("port") != "":
			return "Waits until port " + text("port") + " is in use"
		case s.text("url") != "":
			return "Waits until " + text("url") + " answers"
		}
		return "Waits until a command succeeds"
	case KindAsk:
		return "Asks: " + text("question")
	}
	return ""
}

// andList writes "a, b and c".
func andList(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// systemTitles writes systems as people know them.
func systemTitles(systems []string) string {
	titles := make([]string, len(systems))
	for i, goos := range systems {
		titles[i] = tasks.SystemTitle(goos)
	}
	return andList(titles)
}

func count(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}
