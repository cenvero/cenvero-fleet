// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ansible

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
)

// minimumCore is the first ansible-core whose ssh connection has a transfer
// method that needs nothing but ssh.
var minimumCore = [2]int{2, 12}

const (
	jsonCallback = "ansible.posix.jsonl"
	probeTimeout = 60 * time.Second
	// probeAge is how long what was found out about an installation is believed.
	probeAge = 24 * time.Hour
)

// Installation is an ansible-playbook that can be used.
type Installation struct {
	Path    string `json:"path"`
	Version string `json:"version"`
	Origin  string `json:"origin"` // "fleet" or "system"
	// Structured: the callback that prints JSON lines is there. Without it the
	// ordinary output is read.
	Structured bool `json:"structured"`
}

var (
	// ErrNotInstalled: there is no usable ansible-playbook.
	ErrNotInstalled = errors.New("no ansible-playbook was found: `fleet ansible install` sets Ansible up for Fleet only, or install it yourself (https://docs.ansible.com)")
	// ErrUnsupported: this system cannot run Ansible.
	ErrUnsupported = errors.New("playbooks cannot be run from Windows, which is a limitation of Ansible itself: run Fleet in WSL to use them on this computer")
)

func supported() bool { return runtime.GOOS != "windows" }

// environment is the private environment `fleet ansible install` made. The
// document next to it names the current one, as an environment cannot be moved.
type environment struct {
	Dir     string `json:"dir"`
	Version string `json:"version"`
	Python  string `json:"python"`
}

func (e *Engine) environmentFile() string { return filepath.Join(e.dir, "environment.json") }

func (e *Engine) privateEnvironment() (environment, bool) {
	data, err := fsx.ReadFile(e.environmentFile())
	if err != nil {
		return environment{}, false
	}
	var env environment
	if json.Unmarshal(data, &env) != nil || filepath.Dir(env.Dir) != e.dir {
		return environment{}, false
	}
	return env, isFile(env.program("ansible-playbook"))
}

func (env environment) program(name string) string { return filepath.Join(env.Dir, "bin", name) }

// searchPath is PATH with the folders package managers use. A daemon started by
// the system does not get the PATH of the user's shell.
func searchPath() []string {
	dirs := filepath.SplitList(os.Getenv("PATH"))
	more := []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin"}
	if home, err := os.UserHomeDir(); err == nil {
		more = append(more, filepath.Join(home, ".local", "bin"))
	}
	for _, dir := range more {
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return slices.DeleteFunc(dirs, func(dir string) bool { return !filepath.IsAbs(dir) })
}

func findProgram(name string) string {
	for _, dir := range searchPath() {
		path := filepath.Join(dir, name)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return path
		}
	}
	return ""
}

// place is where a program of Ansible is started. Every one of them, even one
// that only says its version, obeys the ansible.cfg of that folder and loads
// what is named in it. So for a run that somebody else has asked for, nothing
// is started in the project's folder: only in the copy of it that is what was
// approved.
type place struct {
	dir string
	// original is the folder that dir is a copy of, "" when dir is no copy.
	original string
}

// environment is childEnvironment for this place. What the user's own settings
// name in the project is meant in the copy.
func (at place) environment(set map[string]string) []string {
	env := childEnvironment(set)
	if at.original == "" {
		return env
	}
	for i, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		setting, own := strings.CutPrefix(name, "ANSIBLE_")
		if _, given := set[name]; given || !own && name != "PATH" && name != "PYTHONPATH" || harmlessPaths[strings.ToLower(setting)] {
			continue
		}
		paths := filepath.SplitList(value)
		for j, path := range paths {
			if rel, ok := within(at.original, path); ok {
				paths[j] = filepath.Join(at.dir, rel)
			}
		}
		env[i] = name + "=" + strings.Join(paths, string(filepath.ListSeparator))
	}
	return env
}

// within returns where in dir a path is that Ansible is given in a setting,
// which may begin with ~ or have variables in it. A relative path is none, as
// it means something else for each place.
func within(dir, path string) (rel string, ok bool) {
	if path = expanded(path); !filepath.IsAbs(path) {
		return "", false
	}
	real := func(path string) string {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		return filepath.Clean(path)
	}
	for _, spelling := range [][2]string{{dir, path}, {real(dir), path}, {real(dir), real(path)}} {
		if rel, err := filepath.Rel(spelling[0], spelling[1]); err == nil && filepath.IsLocal(rel) {
			return rel, true
		}
	}
	return "", false
}

// expanded puts the values of variables, and of ~, into a path as Ansible does.
func expanded(path string) string {
	path = os.ExpandEnv(strings.TrimSpace(path))
	if rest, home := strings.CutPrefix(path, "~"); home && (rest == "" || rest[0] == '/') {
		folder, _ := os.UserHomeDir()
		path = folder + rest
	}
	return path
}

// asking says whether what is known of an installation from earlier is enough.
type asking int

const (
	askIfUnknown asking = iota
	askAgain
	// askOnce neither looks at what is known nor adds to it: for a place that
	// is there for one run only.
	askOnce
)

// find locates ansible-playbook: the private environment if the user has asked
// for one, else what is on the PATH. at is where it will run, which decides
// what collections it sees.
func (e *Engine) find(ctx context.Context, at place, how asking) (Installation, error) {
	if !supported() {
		return Installation{}, ErrUnsupported
	}
	found := Installation{Origin: "system", Path: findProgram("ansible-playbook")}
	if env, ok := e.privateEnvironment(); ok {
		found = Installation{Origin: "fleet", Path: env.program("ansible-playbook")}
	}
	if found.Path == "" {
		return Installation{}, ErrNotInstalled
	}
	if at.original != "" {
		if _, inside := within(at.original, found.Path); inside {
			return Installation{}, fmt.Errorf("%s is in the playbook's folder, where an approval cannot cover it. `fleet ansible install` sets Ansible up for Fleet only", found.Path)
		}
	}
	probed, err := e.probe(ctx, found.Path, at, how)
	if err != nil {
		return Installation{}, err
	}
	found.Version, found.Structured = probed.Version, probed.Structured
	if version := parseVersion(found.Version); version[0] < minimumCore[0] || version[0] == minimumCore[0] && version[1] < minimumCore[1] {
		return Installation{}, fmt.Errorf("%s is Ansible %s; at least ansible-core %d.%d is needed. `fleet ansible install` sets up a current one for Fleet only", found.Path, found.Version, minimumCore[0], minimumCore[1])
	}
	return found, nil
}

func parseVersion(version string) (parts [2]int) {
	for i, part := range strings.SplitN(version, ".", 3) {
		if i < 2 {
			parts[i], _ = strconv.Atoi(part)
		}
	}
	return parts
}

// probe is what running an ansible-playbook told about it. Starting it takes
// about half a second, so the answer is kept.
type probe struct {
	Key        string    `json:"key"`
	At         time.Time `json:"at"`
	Version    string    `json:"version"`
	Structured bool      `json:"structured"`
}

const maxProbes = 32

var versionPattern = regexp.MustCompile(`^ansible-playbook (?:\[core )?([0-9]+\.[0-9]+[^\s\]]*)`)

func (e *Engine) probe(ctx context.Context, path string, at place, how asking) (probe, error) {
	info, err := os.Stat(path)
	if err != nil {
		return probe{}, err
	}
	key := strings.Join([]string{path, info.ModTime().UTC().String(), strconv.FormatInt(info.Size(), 10), at.dir,
		os.Getenv("ANSIBLE_CONFIG"), os.Getenv("ANSIBLE_COLLECTIONS_PATH"), os.Getenv("ANSIBLE_COLLECTIONS_PATHS")}, "\n")
	cache := filepath.Join(e.dir, "probes.json")
	var known []probe
	if data, err := fsx.ReadFile(cache); err == nil { // a file in the config dir
		_ = json.Unmarshal(data, &known)
	}
	if how == askIfUnknown {
		for _, p := range known {
			if p.Key == key && time.Since(p.At) < probeAge && time.Since(p.At) >= 0 {
				return p, nil
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, errOut, err := runIn(ctx, at, path, "--version")
	if err != nil {
		return probe{}, fmt.Errorf("%s does not work: %s", path, firstLine(errOut, err.Error()))
	}
	match := versionPattern.FindStringSubmatch(out)
	if match == nil {
		return probe{}, fmt.Errorf("%s does not look like Ansible: it calls itself %q", path, firstLine(out, ""))
	}
	p := probe{Key: key, At: time.Now().UTC(), Version: match[1]}
	// ansible-doc describes a plugin only if Ansible can find it.
	doc := filepath.Join(filepath.Dir(path), "ansible-doc")
	if !isFile(doc) {
		doc = findProgram("ansible-doc")
	}
	if doc != "" {
		out, _, err := runIn(ctx, at, doc, "--type", "callback", "--json", jsonCallback)
		var described map[string]struct {
			Doc json.RawMessage `json:"doc"`
		}
		p.Structured = err == nil && json.Unmarshal([]byte(out), &described) == nil && len(described[jsonCallback].Doc) > 0
	}
	if how == askOnce {
		return p, nil
	}
	known = slices.DeleteFunc(known, func(old probe) bool { return old.Key == key })
	known = append([]probe{p}, known...)
	known = known[:min(len(known), maxProbes)]
	if os.MkdirAll(e.dir, 0o700) == nil {
		_ = writePrivate(cache, mustJSON(known)) // only a cache
	}
	return p, nil
}

// writePrivate replaces a file that only the user may read.
func writePrivate(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return fsx.Replace(tmp.Name(), path)
}

// runIn runs a helper program of Ansible or Python and returns its output.
func runIn(ctx context.Context, at place, path string, args ...string) (stdout, stderr string, err error) {
	cmd := exec.CommandContext(ctx, path, args...) // #nosec G204 -- the user's ansible or python, with fixed arguments
	cmd.Dir = at.dir
	cmd.Env = at.environment(nil)
	cmd.WaitDelay = time.Second
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

func firstLine(text, otherwise string) string {
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return otherwise
}

// childEnvironment is the environment Ansible gets: the user's own, so that all
// of their settings apply, with a complete PATH, without Fleet's token, and
// with set.
func childEnvironment(set map[string]string) []string {
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if _, replaced := set[name]; replaced || name == "PATH" || name == "FLEET_TOKEN" {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "PATH="+strings.Join(searchPath(), string(filepath.ListSeparator)))
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		env = append(env, name+"="+set[name])
	}
	return env
}
