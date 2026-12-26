// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package tasks knows how the things the apps offer as buttons are done on a
// server: which command does it, and what its output means in words for a
// person. It contacts nothing itself; internal/appapi runs the commands.
package tasks

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The tasks.
const (
	CheckUpdates   = "check-updates"
	InstallUpdates = "install-updates"
	Restart        = "restart"
	Service        = "service"
	Compare        = "compare"
	DiskSpace      = "disk-space"
	OpenPort       = "open-port"
	ClosePort      = "close-port"
)

// Kinds of parameters.
const (
	KindService = "service"
	KindText    = "text"
	KindPort    = "port"
	KindChoice  = "choice"
	KindPath    = "path"
)

// Kinds of values.
const (
	ValueNone    = "none"
	ValueText    = "text"
	ValueUpdates = "updates"
	ValueSizes   = "sizes"
)

// Task is one entry of the catalog.
type Task struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	About string `json:"about"`
	// Confirm is what the user must agree to each time, when set.
	Confirm string   `json:"confirm,omitempty"`
	Systems []string `json:"systems"`
	Params  []Param  `json:"params"`
	Value   string   `json:"value"`
	// Done and Failed are how the history names a run that worked, and one
	// that did not.
	Done   string `json:"-"`
	Failed string `json:"-"`
	// Reads says that the task changes nothing.
	Reads bool `json:"-"`
}

// Param is a parameter of a task.
type Param struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Kind     string   `json:"kind"`
	Optional bool     `json:"optional"`
	Choices  []Choice `json:"choices,omitempty"`
}

// Choice is one of the values a parameter can have.
type Choice struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

var (
	allSystems = []string{"linux", "darwin", "windows"}
	// The agent manages services and the firewall on Linux only.
	linuxOnly = []string{"linux"}
	portParam = []Param{{ID: "port", Title: "Port", Kind: KindPort}}
)

var catalog = []Task{
	{
		ID: CheckUpdates, Title: "Look for updates", About: "Finds out which updates are ready. Nothing is installed.",
		Systems: allSystems, Params: []Param{}, Value: ValueUpdates, Reads: true,
		Done: "Looked for updates", Failed: "Looking for updates failed",
	},
	{
		ID: InstallUpdates, Title: "Install updates", About: "Installs what the system has ready.",
		Confirm: "Services may restart while updates are installed. Once it has begun on a server, it cannot be stopped.",
		Systems: allSystems, Params: []Param{}, Value: ValueUpdates,
		Done: "Installed updates", Failed: "Installing updates failed",
	},
	{
		ID: Restart, Title: "Restart", About: "Restarts the whole computer and waits until it is back.",
		Confirm: "Everything that runs on the server stops until it is back.",
		Systems: allSystems, Params: []Param{}, Value: ValueNone,
		Done: "Restarted the server", Failed: "Restarting the server failed",
	},
	{
		ID: Service, Title: "Start or stop a service", About: "Starts, stops or restarts one service.",
		Systems: linuxOnly, Value: ValueNone,
		Params: []Param{
			{ID: "unit", Title: "Service", Kind: KindService},
			{ID: "action", Title: "Action", Kind: KindChoice, Choices: []Choice{{"start", "Start"}, {"stop", "Stop"}, {"restart", "Restart"}}},
		},
	},
	{
		ID: Compare, Title: "Compare", About: "Shows the same detail of several servers side by side.",
		Systems: allSystems, Value: ValueText, Reads: true,
		Params: []Param{
			{ID: "what", Title: "What", Kind: KindChoice, Choices: []Choice{
				{"system", "System version"}, {"kernel", "Kernel"}, {"timezone", "Time zone"}, {"agent", "Fleet agent"}, {"package", "An installed program"},
			}},
			{ID: "name", Title: "Name of the program", Kind: KindText, Optional: true},
		},
		Done: "Compared servers", Failed: "Comparing servers failed",
	},
	{
		ID: DiskSpace, Title: "Disk space", About: "Finds the largest files and folders.",
		Systems: allSystems, Params: []Param{{ID: "path", Title: "Folder", Kind: KindPath, Optional: true}}, Value: ValueSizes, Reads: true,
		Done: "Looked at the disk space", Failed: "Looking at the disk space failed",
	},
	{
		ID: OpenPort, Title: "Open a port", About: "Lets others reach a port of the server.",
		Systems: linuxOnly, Params: portParam, Value: ValueNone,
	},
	{
		ID: ClosePort, Title: "Close a port", About: "Stops others from reaching a port of the server.",
		Confirm: "What listens on this port can no longer be reached from outside.",
		Systems: linuxOnly, Params: portParam, Value: ValueNone,
	},
}

// Catalog lists the tasks in the order of display.
func Catalog() []Task { return slices.Clone(catalog) }

// Find returns the task with that id.
func Find(id string) (Task, bool) {
	i := slices.IndexFunc(catalog, func(t Task) bool { return t.ID == id })
	if i < 0 {
		return Task{}, false
	}
	return catalog[i], true
}

// On reports whether the task works on a system, by its GOOS. A system that is
// not known yet counts as one where it does.
func (t Task) On(goos string) bool { return goos == "" || slices.Contains(t.Systems, goos) }

// SystemTitle is the name of a system as people know it.
func SystemTitle(goos string) string {
	switch goos {
	case "darwin":
		return "macOS"
	case "windows":
		return "Windows"
	case "linux":
		return "Linux"
	}
	return "this system"
}

// CheckParams returns the parameters of a run in the form the commands take
// them, or what is wrong with them.
func (t Task) CheckParams(given map[string]string) (map[string]string, error) {
	params := map[string]string{}
	for _, p := range t.Params {
		value := strings.TrimSpace(given[p.ID])
		if value == "" {
			if !p.Optional {
				return nil, fmt.Errorf("%s is missing", p.ID)
			}
			continue
		}
		if err := p.check(&value); err != nil {
			return nil, fmt.Errorf("%s: %w", p.ID, err)
		}
		params[p.ID] = value
	}
	for _, name := range slices.Sorted(maps.Keys(given)) {
		if !slices.ContainsFunc(t.Params, func(p Param) bool { return p.ID == name }) {
			return nil, fmt.Errorf("%s has no parameter %q", t.ID, name)
		}
	}
	if t.ID == Compare {
		switch {
		case params["what"] == "package" && params["name"] == "":
			return nil, errors.New("name is missing: which program should be compared?")
		case params["what"] != "package":
			delete(params, "name")
		}
	}
	return params, nil
}

func (p Param) check(value *string) error {
	switch p.Kind {
	case KindChoice:
		if !slices.ContainsFunc(p.Choices, func(c Choice) bool { return c.ID == *value }) {
			return fmt.Errorf("%q is not one of the choices", *value)
		}
	case KindService:
		if !ValidUnit(*value) {
			return fmt.Errorf("%q is not the name of a service", *value)
		}
	case KindText:
		if !validProgram(*value) {
			return fmt.Errorf("%q is not the name of a program", *value)
		}
	case KindPort:
		number, protocol, _ := strings.Cut(*value, "/")
		port, err := strconv.ParseUint(number, 10, 16)
		if err != nil || port == 0 {
			return fmt.Errorf("%q is not a port: give a number from 1 to 65535, with /udp behind it for UDP", *value)
		}
		if protocol = strings.ToLower(protocol); protocol == "" {
			protocol = "tcp"
		}
		if protocol != "tcp" && protocol != "udp" {
			return fmt.Errorf("%q is neither tcp nor udp", protocol)
		}
		*value = strconv.FormatUint(port, 10) + "/" + protocol
	case KindPath:
		return checkPath(value)
	}
	return nil
}

// ValidUnit accepts the names systemd units and Windows services have. None
// can be taken for an option or for more than one word of a command.
func ValidUnit(unit string) bool {
	return validName(unit, 256, ".-_@:")
}

// validProgram accepts the names of packages. Those of Windows programs have
// spaces and brackets; no name holds a wildcard.
func validProgram(name string) bool { return validName(name, 128, ".-_@:+~ ()") }

func validName(name string, length int, others string) bool {
	if name == "" || len(name) > length || name[0] == '-' {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune(others, r):
		default:
			return false
		}
	}
	return true
}

// checkPath accepts an absolute path of any system and tidies it.
func checkPath(value *string) error {
	p := *value
	if len(p) > 1024 || !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl) {
		return errors.New("this path cannot be used")
	}
	if windowsPath(p) {
		p = strings.ReplaceAll(p, "/", `\`)
		if strings.ContainsAny(p[2:], `<>:"|?*`) {
			return errors.New("this path cannot be used")
		}
		if p = strings.TrimRight(p, `\`); len(p) == 2 {
			p += `\`
		}
		*value = p
		return nil
	}
	if p[0] != '/' {
		return errors.New("give the whole path, from / on")
	}
	*value = path.Clean(p)
	return nil
}

func windowsPath(p string) bool {
	return len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') && (p[0] >= 'A' && p[0] <= 'Z' || p[0] >= 'a' && p[0] <= 'z')
}
