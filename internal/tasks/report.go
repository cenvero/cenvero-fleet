// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tasks

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/osname"
	"github.com/cenvero/fleet/internal/safetext"
)

// States of a task on one server, as far as its output decides them.
const (
	Done   = "done"
	Failed = "failed"
	// Refused means that nothing was done, on purpose.
	Refused = "refused"
)

// Text is the value of a task that finds out one thing.
type Text struct {
	Text string `json:"text"`
}

// Updates is the value of check-updates (what is ready) and install-updates
// (what was installed).
type Updates struct {
	Count int `json:"count"`
	// Security counts those that close a security hole; nil when the system
	// does not say.
	Security *int `json:"security"`
	// RestartNeeded says that the system wants a restart now.
	RestartNeeded bool     `json:"restart_needed"`
	Names         []string `json:"names"`
	// Packages are the same as Names, of check-updates.
	Packages []Package `json:"packages,omitempty"`
}

// Package is an update that is ready, with the version that would be installed
// when the system says it.
type Package struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// Sizes is the value of disk-space, largest entry first.
type Sizes struct {
	Path  string `json:"path"`
	Total int64  `json:"total"`
	Items []Size `json:"items"`
}

// Size is one file or folder.
type Size struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	Folder bool   `json:"folder"`
}

// Output is what a command printed and how it ended.
type Output struct {
	Stdout   string
	Stderr   string
	ExitCode int
	TimedOut bool
}

// Result is what a task came to on one server.
type Result struct {
	State   string
	Summary string // one short sentence for a person
	Value   any    // Text, Updates, Sizes or nil
	Details string // the technical text
}

const (
	maxNames   = 200
	maxItems   = 12
	maxText    = 200
	maxDetails = 16 << 10
)

// Sentences that several tasks use.
const (
	NeedsRoot     = "Needs an agent that runs as root"
	NeedsAdmin    = "Needs an agent that runs as administrator"
	TookTooLong   = "It took too long and was stopped"
	noManager     = "No package manager that fleet knows"
	noSources     = "The update servers could not be reached"
	notAllSources = "No updates found, but not all update servers answered"
)

// Read says what the output of a task's command means.
func Read(task, goos string, params map[string]string, out Output) Result {
	r := parseReport(out.Stdout)
	res := Result{State: Failed, Details: Details(r.rest + "\n" + out.Stderr)}
	switch {
	case r.fields["error"] == "root":
		res.State, res.Summary = Refused, needsRoot(goos)
	case r.fields["error"] == "manager" || (r.has("manager") && r.fields["manager"] == ""):
		res.Summary = noManager
	case r.fields["error"] == "folder":
		res.Summary = "There is no such folder"
	case r.fields["busy"] != "":
		res.State, res.Summary = Refused, "Something is being installed there right now"
	default:
		switch task {
		case CheckUpdates:
			readCheck(&res, goos, r, out)
		case InstallUpdates:
			if goos == "windows" && !r.has("installed") { // what psInstall itself says
				if res.Summary = "The installation could not be started there"; r.has("started") {
					res.State, res.Summary = Done, "Started"
				}
				break
			}
			readInstall(&res, goos, r, out)
		case Compare:
			readCompare(&res, params["what"], r, out)
		case DiskSpace:
			readSizes(&res, goos, r, out)
		case Restart:
			if out.ExitCode == 0 {
				res.State = Done
			} else {
				res.Summary = Reason(out.Stdout+out.Stderr, "It could not be restarted")
			}
		}
	}
	return res
}

func needsRoot(goos string) string {
	if goos == "windows" {
		return NeedsAdmin
	}
	return NeedsRoot
}

// report is the output of a script, taken apart: the "fleet:NAME=VALUE" lines,
// and the lines between them by the name of the last one without a value
// ("fleet:list").
type report struct {
	fields   map[string]string
	sections map[string][]string
	updates  []string // the values of all update= lines
	done     []string // ... done=
	sizes    []string // ... size=
	packages []string // ... package=
	rest     string   // everything that is no fleet: line
}

func (r report) has(field string) bool { _, ok := r.fields[field]; return ok }

func parseReport(stdout string) report {
	r := report{fields: map[string]string{}, sections: map[string][]string{}}
	section, rest := "", []string{}
	for line := range strings.Lines(stdout) {
		line = strings.TrimRight(line, "\r\n")
		note, ok := strings.CutPrefix(line, "fleet:")
		if !ok {
			rest = append(rest, line)
			r.sections[section] = append(r.sections[section], line)
			continue
		}
		name, value, field := strings.Cut(note, "=")
		switch {
		case !field:
			section = name
			r.sections[section] = []string{}
		case name == "update":
			r.updates = append(r.updates, value)
		case name == "done":
			r.done = append(r.done, value)
		case name == "size":
			r.sizes = append(r.sizes, value)
		case name == "package":
			r.packages = append(r.packages, value)
		case name == "listed" && section == "after":
			r.fields["after-listed"] = value
		default:
			r.fields[name] = value
		}
	}
	r.rest = strings.Join(rest, "\n")
	return r
}

// Details bounds technical text: its beginning, and more of its end, where the
// errors are.
func Details(s string) string {
	s = middleOut(strings.TrimSpace(strings.ToValidUTF8(s, "�")))
	// A server can write anything: nothing of it drives a terminal or turns the order of
	// the letters around. That makes it longer, so it is cut again.
	return middleOut(safetext.Terminal(strings.ReplaceAll(s, "\r\n", "\n"), true))
}

func middleOut(s string) string {
	if len(s) <= maxDetails {
		return s
	}
	const head = maxDetails / 4
	return strings.ToValidUTF8(s[:head], "") + "\n…\n" + strings.ToValidUTF8(s[len(s)-(maxDetails-head):], "")
}

// ---- updates ----

type pending struct {
	names    []string
	versions map[string]string // of names, as far as they are known
	security *int
	// held are updates the package manager keeps back.
	held int
}

var (
	aptInst = regexp.MustCompile(`^Inst (\S+)`)
	aptConf = regexp.MustCompile(`^Conf (\S+)`)
	aptLine = regexp.MustCompile(`^Inst (\S+) (?:\[([^\]]*)\] )?\(([^)]*)`)
	aptHeld = regexp.MustCompile(`(?m)^\d+ upgraded, .* and (\d+) not upgraded`)
	rpmLine = regexp.MustCompile(`^(\S+)\.(x86_64|noarch|i[3-6]86|aarch64|armv7hl|ppc64le|ppc64|s390x|riscv64|src)\s+(\S+)\s+(\S+)$`)
	// yum breaks a line that is too long after the name or the version.
	rpmStart  = regexp.MustCompile(`^\S+\.(x86_64|noarch|i[3-6]86|aarch64|armv7hl|ppc64le|ppc64|s390x|riscv64|src)(\s+\S+)?$`)
	pacLine   = regexp.MustCompile(`^(\S+) \S+ -> (\S+)( \[.*\])?$`)
	apkLine   = regexp.MustCompile(`^(\S+)-(\d\S*-r\d+)\s+<\s+(\S+)`)
	macLabel  = regexp.MustCompile(`^\s*\* (?:Label: )?(.+?)\s*$`)
	macTitle  = regexp.MustCompile(`^\s+(?:Title: )?(.+?)(?:, Version: |\s*\(|, \d+K)`)
	macNumber = regexp.MustCompile(`, Version: ([^,\s]+)`)
	aptFailed = regexp.MustCompile(`(?m)^[WE]: (Failed to fetch|Some index files failed)`)
)

func parseList(manager string, lines, security []string, advisories bool) pending {
	p := pending{versions: map[string]string{}}
	switch manager {
	case "apt":
		n := 0
		unpacked := map[string]bool{}
		for _, line := range lines {
			if m := aptInst.FindStringSubmatch(line); m != nil {
				unpacked[m[1]] = true
			}
			// Without a version in [] it is a new package that an update needs.
			if m := aptLine.FindStringSubmatch(line); m != nil && m[2] != "" {
				p.names = append(p.names, m[1])
				p.versions[m[1]], _, _ = strings.Cut(m[3], " ")
				if strings.Contains(m[3], "-security") || strings.Contains(m[3], "Debian-Security:") {
					n++
				}
			}
		}
		// Set up without being unpacked: an installation that was not finished.
		for _, line := range lines {
			if m := aptConf.FindStringSubmatch(line); m != nil && !unpacked[m[1]] {
				p.names = append(p.names, m[1])
			}
		}
		p.security = &n
		if m := aptHeld.FindStringSubmatch(strings.Join(lines, "\n")); m != nil {
			p.held, _ = strconv.Atoi(m[1])
		}
	case "dnf", "yum":
		p.names, p.versions = parseRPM(lines)
		if advisories {
			names, _ := parseRPM(security)
			n := len(names)
			p.security = &n
		}
	case "zypper":
		for _, row := range tableRows(lines, "Name", "Available Version") {
			name, version := row[0], row[1]
			if have, twice := p.versions[name]; !twice {
				p.names = append(p.names, name)
				p.versions[name] = version
			} else if have == "" {
				p.versions[name] = version
			}
		}
		maps.DeleteFunc(p.versions, func(_, version string) bool { return version == "" })
		patches, closing := map[string]bool{}, map[string]bool{}
		for _, row := range tableRows(security, "Name", "Category") {
			patches[row[0]] = true
			if row[1] == "security" {
				closing[row[0]] = true
			}
		}
		if len(patches) > 0 {
			n := len(closing)
			p.security = &n
		}
	case "pacman":
		for _, line := range lines {
			if m := pacLine.FindStringSubmatch(line); m != nil {
				if m[3] != "" {
					p.held++
					continue
				}
				p.names, p.versions[m[1]] = append(p.names, m[1]), m[2]
			}
		}
	case "apk":
		for _, line := range lines {
			if m := apkLine.FindStringSubmatch(line); m != nil {
				p.names, p.versions[m[1]] = append(p.names, m[1]), m[3]
			}
		}
	case "softwareupdate":
		p.names, p.versions = parseMac(lines)
	}
	if len(p.names) == 0 && p.security == nil {
		p.security = new(int) // of no updates, none is for security
	}
	return p
}

// parseRPM reads what dnf and yum print: "NAME.ARCH VERSION REPOSITORY". What
// follows "Obsoleting Packages" repeats packages.
func parseRPM(lines []string) (names []string, versions map[string]string) {
	versions = map[string]string{}
	carried := ""
	for _, line := range lines {
		if strings.HasPrefix(line, "Obsoleting Packages") {
			break
		}
		line = strings.TrimSpace(line)
		if carried != "" {
			line, carried = carried+" "+line, ""
		}
		if m := rpmLine.FindStringSubmatch(line); m != nil {
			if _, twice := versions[m[1]]; !twice {
				names, versions[m[1]] = append(names, m[1]), m[3]
			}
		} else if rpmStart.MatchString(line) {
			carried = line
		}
	}
	return names, versions
}

// tableRows reads two columns of a table as zypper prints it, of the rows that
// have something in the first one. The second is "" where there is none.
func tableRows(lines []string, name, other string) (rows [][2]string) {
	var head []string
	first, second := -1, -1
	for _, line := range lines {
		cells := strings.Split(line, "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if slices.Contains(cells, name) {
			head, first, second = cells, slices.Index(cells, name), slices.Index(cells, other)
			continue
		}
		if head == nil || len(cells) != len(head) || cells[first] == "" {
			continue
		}
		row := [2]string{cells[first]}
		if second >= 0 {
			row[1] = cells[second]
		}
		rows = append(rows, row)
	}
	return rows
}

// parseMac reads `softwareupdate -l`. macOS 10.15 and later put the readable
// title on the line after the label.
func parseMac(lines []string) (names []string, versions map[string]string) {
	versions = map[string]string{}
	labelled := false
	for _, line := range lines {
		if m := macLabel.FindStringSubmatch(line); m != nil {
			names, labelled = append(names, m[1]), true
			continue
		}
		if m := macTitle.FindStringSubmatch(line); m != nil && labelled {
			names[len(names)-1] = m[1]
			if v := macNumber.FindStringSubmatch(line); v != nil {
				versions[m[1]] = v[1]
			}
		}
		labelled = false
	}
	return names, versions
}

func (r report) pending(section string) pending {
	if r.fields["manager"] == "windows" {
		n := 0
		var p pending
		for _, update := range r.updates {
			kind, title, _ := strings.Cut(update, " ")
			p.names = append(p.names, title)
			if kind == "s" {
				n++
			}
		}
		p.security = &n
		return p
	}
	return parseList(r.fields["manager"], r.sections[section], r.sections["security"], r.has("advisories"))
}

// asked says whether the update servers were asked: all of them, some, or, with
// a sentence that says why, none.
func (r report) asked(goos string) (all bool, problem string) {
	refreshed := strings.Join(r.sections["refresh"], "\n")
	switch r.fields["refreshed"] {
	case "", "0":
		return !(r.fields["manager"] == "apt" && aptFailed.MatchString(refreshed)), ""
	case strconv.Itoa(notRoot):
		return false, needsRoot(goos)
	}
	return false, Reason(refreshed, noSources)
}

func value(p pending, restart bool) Updates {
	return Updates{Count: len(p.names), Security: p.security, RestartNeeded: restart, Names: append([]string{}, p.names[:min(len(p.names), maxNames)]...)}
}

func readCheck(res *Result, goos string, r report, out Output) {
	if out.TimedOut {
		res.Summary = TookTooLong
		return
	}
	if r.fields["listed"] != "0" {
		// Some package managers cannot even look without an administrator.
		_, problem := r.asked(goos)
		if problem == needsRoot(goos) || (r.fields["root"] == "0" && strings.Contains(strings.ToLower(r.rest+out.Stderr+strings.Join(r.sections["refresh"], "\n")), "permission denied")) {
			res.State, res.Summary = Refused, needsRoot(goos)
			return
		}
		res.Summary = Reason(r.rest+out.Stderr, "The updates could not be listed")
		return
	}
	p, restart := r.pending("list"), r.fields["restart"] == "1"
	all, problem := r.asked(goos)
	n := len(p.names)
	if n == 0 && !all {
		res.Summary = cmp.Or(problem, notAllSources)
		if problem == needsRoot(goos) {
			res.State = Refused
		}
		return
	}
	ready := value(p, restart)
	for _, name := range ready.Names {
		ready.Packages = append(ready.Packages, Package{Name: name, Version: p.versions[name]})
	}
	res.State, res.Value = Done, ready
	switch {
	case n == 0 && p.held > 0:
		res.Summary = "Up to date, " + count(p.held, "update") + " held back"
	case n == 0:
		res.Summary = "Up to date"
	default:
		res.Summary = count(n, "update")
		if !all {
			res.Summary = "At least " + res.Summary
		}
		if p.security != nil && *p.security > 0 {
			res.Summary += ", " + strconv.Itoa(*p.security) + " for security"
		}
	}
	if restart {
		res.Summary += ", restart needed"
	}
}

func readInstall(res *Result, goos string, r report, out Output) {
	before := r.pending("list")
	restart := r.fields["restart"] == "1" || strings.Contains(r.rest, "requires that you restart")
	installed := before
	left := 0
	if r.fields["manager"] == "windows" {
		installed.names = r.done
		left = len(before.names) - len(r.done)
	} else if r.fields["after-listed"] == "0" {
		after := r.pending("after")
		left = len(after.names)
		installed.names = notAmong(before.names, after.names)
	} else if out.ExitCode != 0 {
		installed.names = nil // nobody knows
	}
	if len(installed.names) != len(before.names) {
		installed.security = nil
		if len(installed.names) == 0 {
			installed.security = new(int)
		}
	}
	n, wanted := len(installed.names), len(before.names)
	res.Value = value(installed, restart)
	switch {
	case out.ExitCode != 0 || (r.has("installed") && r.fields["installed"] != "0"):
		res.Summary = Reason(strings.Join(append(r.sections["install"], out.Stderr), "\n"), "The updates could not be installed")
		if n > 0 {
			res.Summary = fmt.Sprintf("Stopped by an error after %d of %s", n, count(wanted, "update"))
		}
		return
	case wanted == 0:
		if all, problem := r.asked(goos); !all {
			res.Summary, res.Value = cmp.Or(problem, notAllSources), nil
			return
		}
		res.Summary = "Already up to date"
	case n == 0:
		res.Summary = "None of the " + count(wanted, "update") + " could be installed"
		if wanted == 1 {
			res.Summary = "The update could not be installed"
		}
		return
	default:
		res.Summary = count(n, "update") + " installed"
		if left > 0 {
			res.Summary += ", " + strconv.Itoa(left) + " left"
		}
	}
	res.State = Done
	if restart {
		res.Summary += ", restart needed"
	}
}

// notAmong returns those of names that are not among others.
func notAmong(names, others []string) []string {
	there := make(map[string]bool, len(others))
	for _, name := range others {
		there[name] = true
	}
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return there[name] })
}

// Installing returns how many updates an installation that still runs has
// before it. ok is false until it has found out.
func Installing(goos, output string) (n int, ok bool) {
	r := parseReport(output)
	if _, begun := r.sections["install"]; !begun {
		return 0, false
	}
	return len(r.pending("list").names), true
}

// What the package managers print while they install. The first one counts what
// it unpacks and what it sets up, the others say how far they are.
var (
	aptAll  = regexp.MustCompile(`(?m)^(\d+) upgraded, (\d+) newly installed`)
	aptStep = regexp.MustCompile(`(?m)^(?:Unpacking|Setting up) `)
	// dnf4 and yum; those that verify count from the beginning again.
	rpmStep = regexp.MustCompile(`(?m)^\s*(?:Upgrading|Updating|Installing|Cleanup|Erasing|Obsoleting|Removing)\s*:.*\s(\d+)/(\d+)\s*$`)
	// dnf5 counts downloads the same way before "Running transaction".
	dnf5Step = regexp.MustCompile(`(?m)^\[\s*(\d+)/\s*(\d+)\] `)
	// zypper, pacman and apk.
	pairStep = regexp.MustCompile(`(?mi)^\(\s*(\d+)/\s*(\d+)\) (?:installing|upgrading|reinstalling|replacing|purging)\b`)
)

// InstallProgress returns how much of an installation that still runs is done,
// from 0 to 1. ok is false when the package manager does not say.
func InstallProgress(output string) (part float64, ok bool) {
	if _, after, found := strings.Cut(output, "\nfleet:install\n"); found {
		output = after
	} else if strings.Contains(output, "fleet:list\n") {
		return 0, false // it only looks so far
	}
	share := func(done, all int) (float64, bool) {
		if all <= 0 {
			return 0, false
		}
		return min(float64(done)/float64(all), 1), true
	}
	if m := aptAll.FindStringSubmatchIndex(output); m != nil {
		upgraded, _ := strconv.Atoi(output[m[2]:m[3]])
		added, _ := strconv.Atoi(output[m[4]:m[5]])
		return share(len(aptStep.FindAllString(output[m[1]:], -1)), 2*(upgraded+added))
	}
	steps := rpmStep.FindAllStringSubmatch(output, -1)
	if _, after, found := strings.Cut(output, "Running transaction"); found && len(steps) == 0 {
		steps = dnf5Step.FindAllStringSubmatch(after, -1)
	}
	if len(steps) == 0 {
		steps = pairStep.FindAllStringSubmatch(output, -1)
	}
	if len(steps) == 0 {
		return 0, false
	}
	last := steps[len(steps)-1]
	done, _ := strconv.Atoi(last[1])
	all, _ := strconv.Atoi(last[2])
	return share(done, all)
}

// OlderInstall reports whether the output of WindowsUpdateState is about an
// installation from before the one that was begun that long ago.
func OlderInstall(output string, begun time.Duration) bool {
	age, err := strconv.ParseInt(parseReport(output).fields["age"], 10, 64)
	return err == nil && time.Duration(age)*time.Second > begun+time.Minute
}

// count writes a number of things.
func count(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return strconv.Itoa(n) + " " + thing + "s"
}

// ---- compare, disk space ----

func readCompare(res *Result, what string, r report, out Output) {
	if out.TimedOut || out.ExitCode != 0 {
		res.Summary = "It could not be found out"
		return
	}
	text := r.fields["text"]
	if what == "system" {
		switch {
		case r.has("mac"):
			text = osname.Mac(r.fields["mac"])
		case r.has("windows"):
			text = osname.Windows(r.fields["windows"])
		default:
			text = osname.Linux(r.rest, osname.DebianVersion(r.rest, r.fields["debian"]))
		}
	}
	text, _ = cut(strings.TrimSpace(text), maxText)
	if text == "" {
		if what != "package" {
			res.Summary = "It could not be found out"
			return
		}
		text = "Not installed"
	}
	res.State, res.Summary, res.Value = Done, text, Text{Text: text}
}

func cut(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	return strings.ToValidUTF8(s[:max], ""), true
}

func readSizes(res *Result, goos string, r report, out Output) {
	root := r.fields["path"]
	if root == "" {
		res.Summary = "The disks could not be read"
		return
	}
	v := Sizes{Path: root, Items: []Size{}}
	counted := false
	if goos == "windows" {
		for _, line := range r.sizes {
			f := strings.SplitN(line, " ", 3)
			if n, err := strconv.ParseInt(f[min(1, len(f)-1)], 10, 64); err == nil && len(f) == 3 {
				v.Items = append(v.Items, Size{Path: f[2], Bytes: n, Folder: f[0] == "d"})
			}
		}
		v.Total, _ = strconv.ParseInt(r.fields["total"], 10, 64)
		counted = r.has("total")
	} else {
		for line := range strings.SplitSeq(r.rest, "\n") {
			line, file := strings.CutPrefix(line, "f")
			kb, name, ok := strings.Cut(line, "\t")
			n, err := strconv.ParseInt(kb, 10, 64)
			if !ok || err != nil || name == "" {
				continue
			}
			if name = path.Clean(name); name == root {
				v.Total, counted = n<<10, true
				continue
			}
			v.Items = append(v.Items, Size{Path: name, Bytes: n << 10, Folder: !file})
		}
	}
	slices.SortStableFunc(v.Items, func(a, b Size) int { return cmp.Compare(b.Bytes, a.Bytes) })
	if !counted {
		for _, item := range v.Items {
			v.Total += item.Bytes
		}
	}
	v.Items = v.Items[:min(len(v.Items), maxItems)]
	res.Details = Details(out.Stderr) // the rest is the value
	if !counted && len(v.Items) == 0 {
		res.Summary = "It could not be counted"
		if out.TimedOut {
			res.Summary = TookTooLong
		}
		return
	}
	res.State, res.Value = Done, v
	res.Summary = Bytes(v.Total) + " in " + v.Path
	switch {
	case !counted:
		res.Summary = "More than " + res.Summary + ", it took too long to count all"
	case strings.Contains(out.Stderr, "ermission denied"):
		res.Summary += ", without folders fleet may not read"
	}
}

// Bytes is a size as the systems' file managers show it.
func Bytes(n int64) string {
	if n < 1000 {
		return strconv.FormatInt(n, 10) + " bytes"
	}
	size, unit := float64(n)/1000, 0
	for size >= 999.5 && unit < 3 {
		size, unit = size/1000, unit+1
	}
	digits := 1
	if size >= 99.95 {
		digits = 0
	}
	return strings.TrimSuffix(strconv.FormatFloat(size, 'f', digits, 64), ".0") + " " + [...]string{"KB", "MB", "GB", "TB"}[unit]
}

// ReadBootID returns what identifies the present start of a system, or "".
func ReadBootID(stdout string) string {
	id, _ := cut(parseReport(stdout).fields["boot"], maxText)
	return id
}

// SameBoot reports whether two results of ReadBootID mean the same start.
// Windows computes the time it started from its clock, which may have been set
// meanwhile.
func SameBoot(a, b string) bool {
	x, errX := strconv.ParseInt(a, 10, 64)
	y, errY := strconv.ParseInt(b, 10, 64)
	if errX == nil && errY == nil {
		return max(x-y, y-x) <= 5
	}
	return a == b
}

// reasons are the errors of programs that can be said in plain words.
var reasons = []struct {
	in  *regexp.Regexp
	out string
}{
	{regexp.MustCompile(`No space left on device|don't have enough free space|not enough free disk space|Disk Requirements`), "The disk is full"},
	{regexp.MustCompile(`Could not get lock|Unable to acquire the dpkg|unable to lock database|Unable to lock database|System management is locked|holding the yum lock|Another app is currently holding`), "Something is being installed there right now"},
	{regexp.MustCompile(`Temporary failure resolving|Could not resolve|Failed to fetch|Failed to download metadata|Cannot (download|retrieve)|failed to synchronize|failed to retrieve|Can't connect to the Apple|Valid metadata not found|temporary error \(try again later\)`), noSources},
	{regexp.MustCompile(`(?i)unmet dependencies|unresolvable|conflicting requests|nothing provides|could not satisfy dependencies`), "The updates do not fit together; someone has to look at it"},
	{regexp.MustCompile(`(?i)you (must|need to) be root|must be run as root|superuser privileges|are you root|a password is required|Interactive authentication required|Access denied|Authorization failed|Root privileges are required`), NeedsRoot},
}

// Reason says in plain words why something failed, or otherwise when the text
// has nothing that is known.
func Reason(text, otherwise string) string {
	for _, r := range reasons {
		if r.in.MatchString(text) {
			return r.out
		}
	}
	return otherwise
}
