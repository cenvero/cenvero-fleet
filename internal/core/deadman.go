// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
)

// FL-001 dead-man's-switch.
//
// `fleet guard` runs a risky command on a server and arms a DETACHED, server-side
// timer that runs an undo ("revert") script after a deadline UNLESS an operator
// confirms in time. This is the classic safeguard for changes that can lock you
// out (firewall, sshd, network): if the change is good you `fleet confirm <id>`;
// if you get locked out the timer reverts automatically with no controller round
// trip required, because the timer lives entirely on the server.
//
// The design touches no proto/agent code: everything is expressed as ordinary
// shell run through App.ExecCommand. The arm command writes the revert script to
// a per-guard directory under the agent's state dir, arms the timer, checks that
// the timer is really live, and only THEN runs the risky command, so a session
// that dies during the risky command (Ctrl-C, a lost channel, the agent's exec
// limit) still leaves the revert armed. The timer is, in order of preference, a
// persistent systemd timer (survives a reboot: it fires revert-after seconds
// after boot), a transient `systemd-run --on-active` timer, or a detached
// `setsid` sleep. The last two do not survive a reboot and the arm says so.
//
// The revert script, `fleet confirm` and `fleet revert` race for one atomic
// claim on the host (a symlink whose target names the winner: fired, confirmed,
// reverted or aborted), so a confirm that arrives after the revert has fired is
// reported as too late instead of as a success, and the undo never runs twice.
//
// Guard records live in <configDir>/guards.json (a small JSON store, same shape
// as tags.go) so `confirm`/`revert` can find the server and the revert command
// without re-typing them. Change-ids are derived from the server name plus an
// incrementing counter (NOT random, NOT time) so they are deterministic and
// charset-safe for use in unit names and paths. The counter is allocated under
// an advisory file lock, and the host refuses an id it has already seen.

// GuardStatus is the lifecycle state of a guard.
type GuardStatus string

const (
	GuardPending   GuardStatus = "pending"
	GuardConfirmed GuardStatus = "confirmed"
	GuardReverted  GuardStatus = "reverted"
	// GuardFailed marks a guard whose arm failed before the risky command ran:
	// nothing was changed and no revert is armed.
	GuardFailed GuardStatus = "failed"
)

// GuardRecord is one armed dead-man's-switch, persisted in guards.json.
type GuardRecord struct {
	ID          string      `json:"id"`
	Server      string      `json:"server"`
	Status      GuardStatus `json:"status"`
	RevertCmd   string      `json:"revertCmd"`
	RiskyCmd    string      `json:"riskyCmd,omitempty"`
	RevertAfter string      `json:"revertAfter,omitempty"`
	// Title says what the change is, for the apps, and Problem what went wrong
	// with it.
	Title     string    `json:"title,omitempty"`
	Problem   string    `json:"problem,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// After is how long after its beginning the change goes back, in the whole
// seconds the server counts.
func (r GuardRecord) After() time.Duration {
	d, _ := time.ParseDuration(r.RevertAfter)
	return d.Round(time.Second)
}

// guardsDocument is the on-disk JSON shape: a per-server counter (so ids are
// deterministic and incrementing) plus the guard records keyed by id.
type guardsDocument struct {
	Counters map[string]int          `json:"counters"`
	Guards   map[string]*GuardRecord `json:"guards"`
}

// GuardStore is a small standalone JSON store for guard records, modeled on
// TagStore in tags.go. It is kept off *App so it does not require touching
// app.go, and it is opened from a config dir.
type GuardStore struct {
	path string
	mu   sync.Mutex
}

// NewGuardStore opens (without reading) a guard store rooted at configDir. If
// configDir is empty the default config dir is used.
func NewGuardStore(configDir string) *GuardStore {
	if configDir == "" {
		configDir = DefaultConfigDir("")
	}
	return &GuardStore{path: GuardsPath(configDir)}
}

// GuardsPath returns the on-disk location of the guards document for a config dir.
func GuardsPath(configDir string) string {
	return filepath.Join(configDir, "guards.json")
}

// withLock serializes a read-modify-write of guards.json across processes
// (every CLI invocation opens its own store, so s.mu alone serializes nothing).
func (s *GuardStore) withLock(fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return withAdvisoryFileLock(s.path+".lock", fn)
}

func (s *GuardStore) read() (guardsDocument, error) {
	doc := guardsDocument{Counters: map[string]int{}, Guards: map[string]*GuardRecord{}}
	data, err := fsx.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return doc, nil
		}
		return doc, fmt.Errorf("read guards: %w", err)
	}
	if len(data) == 0 {
		return doc, nil
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return doc, fmt.Errorf("decode guards: %w", err)
	}
	if doc.Counters == nil {
		doc.Counters = map[string]int{}
	}
	if doc.Guards == nil {
		doc.Guards = map[string]*GuardRecord{}
	}
	return doc, nil
}

func (s *GuardStore) write(doc guardsDocument) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("encode guards: %w", err)
	}
	// Atomic write: temp file in the same dir -> chmod 0600 -> rename.
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".guards-*.json")
	if err != nil {
		return fmt.Errorf("write guards: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write guards: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write guards: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write guards: %w", err)
	}
	if err := fsx.Replace(tmpPath, s.path); err != nil {
		return fmt.Errorf("write guards: %w", err)
	}
	return nil
}

// guardIDPattern restricts a change-id to a strict charset so it is safe to embed
// in a systemd unit name and a /run/fleet-guard-<id>.sh path with no quoting
// surprises. Ids we generate are always of this shape; ids accepted from the CLI
// are validated against it before use.
var guardIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,80}$`)

// ValidateGuardID checks a change-id against the allowed charset.
func ValidateGuardID(id string) error {
	if !guardIDPattern.MatchString(id) {
		return fmt.Errorf("invalid guard id %q (use letters, digits, '.', '_', '-'; max 80 chars)", id)
	}
	if strings.Contains(id, "..") {
		return fmt.Errorf("invalid guard id %q (must not contain '..')", id)
	}
	return nil
}

// guardIDSlug reduces a server name to the guard-id charset. Server names are
// already restricted (validateSafeName), but we sanitize defensively so the
// derived id is always pattern-safe even if naming rules ever loosen.
func guardIDSlug(server string) string {
	var b strings.Builder
	for _, r := range server {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	slug := b.String()
	// Collapse any run of dots so a name like "web/../01" cannot yield a slug
	// containing ".." (which ValidateGuardID rejects and which is unsafe in a path).
	for strings.Contains(slug, "..") {
		slug = strings.ReplaceAll(slug, "..", ".")
	}
	slug = strings.Trim(slug, "-.")
	if slug == "" {
		slug = "server"
	}
	return slug
}

// NextGuardID derives the next change-id for a server: "<slug>-<counter>". The
// counter is incremented and persisted so ids are deterministic and unique per
// server without using randomness or wall-clock time. The read-modify-write runs
// under the store's file lock, so concurrent invocations never get the same id.
func (s *GuardStore) NextGuardID(server string) (string, error) {
	if server == "" {
		return "", fmt.Errorf("server name is required")
	}
	var id string
	err := s.withLock(func() error {
		doc, err := s.read()
		if err != nil {
			return err
		}
		slug := guardIDSlug(server)
		// Skip any id that already exists (e.g. records imported or restored) so we
		// never collide with a live guard.
		for {
			doc.Counters[slug]++
			candidate := fmt.Sprintf("%s-%d", slug, doc.Counters[slug])
			if _, exists := doc.Guards[candidate]; !exists {
				if err := s.write(doc); err != nil {
					return err
				}
				id = candidate
				return nil
			}
		}
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// Put inserts or replaces a guard record (stamping UpdatedAt).
func (s *GuardStore) Put(rec GuardRecord) error {
	if err := ValidateGuardID(rec.ID); err != nil {
		return err
	}
	return s.withLock(func() error {
		doc, err := s.read()
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if rec.CreatedAt.IsZero() {
			rec.CreatedAt = now
		}
		rec.UpdatedAt = now
		copy := rec
		doc.Guards[rec.ID] = &copy
		return s.write(doc)
	})
}

// Get returns the guard record for an id (ok=false if not found).
func (s *GuardStore) Get(id string) (GuardRecord, bool) {
	rec, ok, _ := s.Look(id)
	return rec, ok
}

// Look is Get for a caller that has to tell a record that is not there from one
// that cannot be read, such as while another process saves the file on Windows.
func (s *GuardStore) Look(id string) (rec GuardRecord, ok bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.read()
	if err != nil {
		return GuardRecord{}, false, err
	}
	if found := doc.Guards[id]; found != nil {
		return *found, true, nil
	}
	return GuardRecord{}, false, nil
}

// SetStatus updates the status of a guard record. It returns an error if the id
// is unknown.
func (s *GuardStore) SetStatus(id string, status GuardStatus) error {
	return s.Update(id, func(rec *GuardRecord) { rec.Status = status })
}

// Update changes a guard record. It returns an error if the id is unknown.
func (s *GuardStore) Update(id string, change func(*GuardRecord)) error {
	return s.withLock(func() error {
		doc, err := s.read()
		if err != nil {
			return err
		}
		rec, ok := doc.Guards[id]
		if !ok || rec == nil {
			return fmt.Errorf("guard %q not found", id)
		}
		change(rec)
		rec.UpdatedAt = time.Now().UTC()
		return s.write(doc)
	})
}

// List returns all guard records sorted by id.
func (s *GuardStore) List() ([]GuardRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.read()
	if err != nil {
		return nil, err
	}
	out := make([]GuardRecord, 0, len(doc.Guards))
	for _, rec := range doc.Guards {
		if rec != nil {
			out = append(out, *rec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Markers the guard commands print as the FIRST line of their stdout, so the
// controller can tell what happened on the host whatever exit status the
// operator's risky or revert command returns.
const (
	guardMarkerArmed    = "fleet-guard:armed:"
	guardMarkerNotArmed = "fleet-guard:not-armed"
	guardMarkerState    = "fleet-guard:state:"
	guardMarkerAge      = "fleet-guard:age:"
)

// The ways an arm can schedule the revert, best first.
const (
	// GuardMethodSystemdTimer is a persistent systemd timer: it survives a
	// reboot and then fires revert-after seconds after boot.
	GuardMethodSystemdTimer = "systemd-timer"
	// GuardMethodSystemdRun is a transient systemd-run timer, lost on reboot.
	GuardMethodSystemdRun = "systemd-run"
	// GuardMethodSetsid is a detached background sleep, lost on reboot and
	// when the agent's service is stopped or restarted.
	GuardMethodSetsid = "setsid"
)

// GuardHostState is the claim a guard holds on its host, as the confirm and
// revert commands report it.
type GuardHostState string

const (
	// GuardHostConfirmed: an operator confirmed; the revert will not run.
	GuardHostConfirmed GuardHostState = "confirmed"
	// GuardHostFired: the timer already ran the revert.
	GuardHostFired GuardHostState = "fired"
	// GuardHostReverted: `fleet revert` already ran the undo.
	GuardHostReverted GuardHostState = "reverted"
	// GuardHostAborted: the arm failed and the risky command never ran.
	GuardHostAborted GuardHostState = "aborted"
	// GuardHostReverting: this `fleet revert` won the claim and runs the undo.
	GuardHostReverting GuardHostState = "reverting"
	// GuardHostLegacy: the guard was armed by an older fleet that kept no
	// claim on the host, so whether its revert already ran cannot be known.
	GuardHostLegacy GuardHostState = "legacy"
	// GuardHostArmed: the timer has not fired and nobody has decided. Only
	// BuildGuardStateCommand reports it.
	GuardHostArmed GuardHostState = "armed"
	// GuardHostUnknown: the host has no state for the guard.
	GuardHostUnknown GuardHostState = "unknown"
)

// guardFirstLine returns the first line of a guard command's stdout.
func guardFirstLine(stdout string) string {
	line, _, _ := strings.Cut(stdout, "\n")
	return strings.TrimSpace(line)
}

// ParseGuardArm reads the arm command's report: the method that armed the
// revert (reported=true, method set), an arm that failed before the risky
// command ran (reported=true, method empty), or no report at all (the arm was
// cut off, so whether a revert is armed is unknown).
func ParseGuardArm(stdout string) (method string, reported bool) {
	line := guardFirstLine(stdout)
	if line == guardMarkerNotArmed {
		return "", true
	}
	if m, ok := strings.CutPrefix(line, guardMarkerArmed); ok && m != "" {
		return m, true
	}
	return "", false
}

// ParseGuardHostState reads the state the confirm or revert command reported,
// or "" when it reported none.
func ParseGuardHostState(stdout string) GuardHostState {
	if s, ok := strings.CutPrefix(guardFirstLine(stdout), guardMarkerState); ok && s != "" {
		return GuardHostState(s)
	}
	return ""
}

// StripGuardMarker removes the report line from a guard command's stdout, so
// only the operator's own command output is shown.
func StripGuardMarker(stdout string) string {
	if strings.HasPrefix(guardFirstLine(stdout), "fleet-guard:") {
		_, rest, _ := strings.Cut(stdout, "\n")
		return rest
	}
	return stdout
}

// guardLayout is where a guard keeps its state on the host. Tests point it at a
// temp dir; production uses defaultGuardLayout.
type guardLayout struct {
	// stateDir holds one directory per guard (revert script, claim, pid). It
	// is persistent so a guard armed with a persistent timer still has its
	// script and claim after a reboot.
	stateDir string
	// unitDir is where persistent systemd timer units are written.
	unitDir string
	// legacyDir is where guards armed by older fleet versions kept their
	// script and .ok sentinel, so confirm and revert still handle them.
	legacyDir string
}

var defaultGuardLayout = guardLayout{
	stateDir:  defaultStateDir + "/guards",
	unitDir:   "/etc/systemd/system",
	legacyDir: "/run",
}

// guardUnit returns the systemd unit name for a guard id. Ids are charset-safe
// (ValidateGuardID), so these paths need no further quoting when used as
// literals, but callers still shell-quote them.
func guardUnit(id string) string { return "fleet-guard-" + id }

func (l guardLayout) dir(id string) string    { return l.stateDir + "/" + id }
func (l guardLayout) script(id string) string { return l.dir(id) + "/revert.sh" }
func (l guardLayout) claim(id string) string  { return l.dir(id) + "/state" }
func (l guardLayout) pid(id string) string    { return l.dir(id) + "/pid" }
func (l guardLayout) unitFile(id, suffix string) string {
	return l.unitDir + "/" + guardUnit(id) + suffix
}
func (l guardLayout) legacyScript(id string) string {
	return l.legacyDir + "/fleet-guard-" + id + ".sh"
}
func (l guardLayout) legacyOK(id string) string { return l.legacyDir + "/fleet-guard-" + id + ".ok" }

// cancelTimers is shell that disarms every timer an arm may have created. It is
// best effort: the claim already makes a late revert a no-op, so this only
// stops a persistent unit from firing (as a no-op) at every boot. A setsid
// sleeper is left to expire rather than killed by a pid that may have been
// reused.
func (l guardLayout) cancelTimers(id string) string {
	unit := shellQuote(guardUnit(id) + ".timer")
	svc := shellQuote(l.unitFile(id, ".service"))
	tmr := shellQuote(l.unitFile(id, ".timer"))
	return "if [ -e " + tmr + " ] || [ -e " + svc + " ]; then\n" +
		"  systemctl disable --now " + unit + " >/dev/null 2>&1\n" +
		"  rm -f " + tmr + " " + svc + "\n" +
		"  systemctl daemon-reload >/dev/null 2>&1\n" +
		"fi\n" +
		"systemctl stop " + unit + " >/dev/null 2>&1\n"
}

// BuildGuardArmCommand builds the remote shell command that arms a guard. In
// order, it:
//
//  1. claims a fresh per-guard directory (an id the host has seen before is
//     refused, so a stale or concurrent guard is never overwritten);
//  2. writes the revert script to a temp file, checks its content hash (or,
//     with no sha256sum, its size), and renames it into place;
//  3. arms the revert: a persistent systemd timer, else a transient
//     systemd-run timer, else a setsid sleep; and checks the timer is live;
//  4. prints "fleet-guard:armed:<method>" and only THEN runs the risky command.
//
// A failure in steps 1-3 prints "fleet-guard:not-armed", exits non-zero and
// never runs the risky command. Because the revert is live before the risky
// command starts, a session killed during the risky command still leaves it
// armed. The command exits with the risky command's status.
//
// Every interpolated value (id, script body, risky command, delay) is
// shell-quoted. The risky command runs via `sh -c <quoted>` so the operator can
// pass a full command line.
func BuildGuardArmCommand(id, riskyCmd, revertScript string, revertSeconds int) (string, error) {
	return defaultGuardLayout.armCommand(id, riskyCmd, revertScript, revertSeconds)
}

func (l guardLayout) armCommand(id, riskyCmd, revertScript string, revertSeconds int) (string, error) {
	if err := ValidateGuardID(id); err != nil {
		return "", err
	}
	if revertSeconds <= 0 {
		return "", fmt.Errorf("revert delay must be a positive number of seconds")
	}
	if strings.TrimSpace(riskyCmd) == "" {
		return "", fmt.Errorf("a risky command is required")
	}
	if strings.TrimSpace(revertScript) == "" {
		return "", fmt.Errorf("a revert command is required")
	}

	dir := shellQuote(l.dir(id))
	script := shellQuote(l.script(id))
	tmp := shellQuote(l.script(id) + ".tmp")
	claim := shellQuote(l.claim(id))
	pid := shellQuote(l.pid(id))
	unit := guardUnit(id)
	timer := shellQuote(unit + ".timer")
	svcPath := shellQuote(l.unitFile(id, ".service"))
	tmrPath := shellQuote(l.unitFile(id, ".timer"))
	secs := strconv.Itoa(revertSeconds)

	// The revert script body is written verbatim inside a quoted heredoc (below),
	// so the only way a crafted revert command could break out is by containing a
	// line that exactly equals the heredoc delimiter. Reject that so the heredoc
	// is unbreakable. (The delimiter is a fixed, unlikely token.)
	const delim = "FLEET_GUARD_EOF"
	for _, line := range strings.Split(revertScript, "\n") {
		if strings.TrimRight(line, "\r") == delim {
			return "", fmt.Errorf("revert command must not contain a line equal to %q", delim)
		}
	}

	// The revert script. Run by a timer it first takes the claim as "fired"; if
	// a confirm or revert already holds the claim it does nothing, so it never
	// undoes a confirmed change and never runs twice (a persistent timer that
	// fires again after a reboot is a no-op). It then only disables a
	// persistent timer, so it is not started again at boot: it does not stop
	// units or reload systemd from inside the service the timer started.
	// `fleet revert` takes the claim and disarms the timers itself, then runs
	// the script with --now.
	body := "#!/bin/sh\n" +
		"# fleet guard " + id + ": automatic revert\n" +
		"if [ \"${1:-}\" != --now ]; then\n" +
		"  ln -s " + string(GuardHostFired) + " " + claim + " 2>/dev/null || exit 0\n" +
		"  if [ -e " + tmrPath + " ]; then\n" +
		"    systemctl disable " + timer + " >/dev/null 2>&1\n" +
		"  fi\n" +
		"fi\n" +
		"set --\n" +
		revertScript + "\n"
	sum := sha256.Sum256([]byte(body))

	serviceUnit := "[Unit]\nDescription=fleet guard " + id + " automatic revert\n\n" +
		"[Service]\nType=oneshot\nExecStart=/bin/sh " + l.script(id) + "\n"
	timerUnit := "[Unit]\nDescription=fleet guard " + id + " automatic revert timer\n\n" +
		"[Timer]\nOnActiveSec=" + secs + "\nAccuracySec=1s\n\n" +
		"[Install]\nWantedBy=timers.target\n"

	setsidJob := "echo $$ > " + pid + "; sleep " + secs + "; exec sh " + script

	// The guard's own files are private, but the operator's commands (the
	// risky command, and the revert when the setsid job runs it) keep the
	// caller's umask.
	cmd := "fg_umask=$(umask)\n" +
		"umask 077\n" +
		"fg_refuse() { echo '" + guardMarkerNotArmed + "'; echo \"fleet-guard: $1; the risky command was NOT run\" >&2; exit 1; }\n" +
		// Once the directory is ours, a failed arm also takes the claim as
		// "aborted", so a timer that was half set up can never fire.
		"fg_fail() { ln -s " + string(GuardHostAborted) + " " + claim + " 2>/dev/null; fg_refuse \"$1\"; }\n" +
		"mkdir -p " + shellQuote(l.stateDir) + " || fg_refuse 'cannot create the guard state directory'\n" +
		"mkdir " + dir + " 2>/dev/null || fg_refuse 'guard id " + id + " was already used on this host'\n" +
		// Write the revert script through a quoted heredoc so $, `, \ in the
		// body are passed through literally. `|| ...` on the heredoc's command
		// line checks the write itself.
		"cat > " + tmp + " <<'" + delim + "' || fg_fail 'failed to write the revert script'\n" +
		body + delim + "\n" +
		"if command -v sha256sum >/dev/null 2>&1; then\n" +
		"  fg_sum=$(sha256sum < " + tmp + ") || fg_fail 'failed to hash the revert script'\n" +
		"  [ \"${fg_sum%% *}\" = '" + hex.EncodeToString(sum[:]) + "' ] || fg_fail 'the revert script on disk does not match what was sent'\n" +
		"else\n" +
		"  [ \"$(( $(wc -c < " + tmp + ") ))\" -eq " + strconv.Itoa(len(body)) + " ] || fg_fail 'the revert script on disk does not match what was sent'\n" +
		"fi\n" +
		"chmod 700 " + tmp + " || fg_fail 'failed to chmod the revert script'\n" +
		"mv -f " + tmp + " " + script + " || fg_fail 'failed to install the revert script'\n" +
		"sync " + script + " " + dir + " 2>/dev/null || sync 2>/dev/null\n" +
		"umask \"$fg_umask\"\n" +
		// 1. A persistent systemd timer: enabled, so it is started again at
		// boot and fires revert-after seconds later.
		"fg_method=\n" +
		"if command -v systemctl >/dev/null 2>&1; then\n" +
		"  if { printf '%s' " + shellQuote(serviceUnit) + " > " + svcPath + " &&\n" +
		"    printf '%s' " + shellQuote(timerUnit) + " > " + tmrPath + " &&\n" +
		"    chmod 644 " + svcPath + " " + tmrPath + "; } 2>/dev/null &&\n" +
		"    systemctl daemon-reload >/dev/null 2>&1 &&\n" +
		"    systemctl enable --now " + timer + " >/dev/null 2>&1 &&\n" +
		"    systemctl is-active --quiet " + timer + " >/dev/null 2>&1; then\n" +
		"    fg_method=" + GuardMethodSystemdTimer + "\n" +
		"  else\n" +
		indent(l.cancelTimers(id), "    ") +
		"  fi\n" +
		"fi\n" +
		// 2. A transient systemd-run timer.
		"if [ -z \"$fg_method\" ] && command -v systemd-run >/dev/null 2>&1; then\n" +
		"  if systemd-run --on-active=" + shellQuote(secs) + " --unit=" + shellQuote(unit) +
		" /bin/sh " + script + " >/dev/null 2>&1 &&\n" +
		"    systemctl is-active --quiet " + timer + " >/dev/null 2>&1; then\n" +
		"    fg_method=" + GuardMethodSystemdRun + "\n" +
		"  else\n" +
		"    systemctl stop " + timer + " >/dev/null 2>&1\n" +
		"  fi\n" +
		"fi\n" +
		// 3. A detached setsid sleep, in its own session so a kill of this
		// shell's process group does not reach it. It writes its pid once it
		// runs; the arm waits (bounded) for that before trusting it.
		"if [ -z \"$fg_method\" ] && command -v setsid >/dev/null 2>&1; then\n" +
		"  setsid sh -c " + shellQuote(setsidJob) + " " + shellQuote(unit) + " </dev/null >/dev/null 2>&1 &\n" +
		"  fg_i=0\n" +
		"  while [ ! -s " + pid + " ] && [ \"$fg_i\" -lt 50 ]; do\n" +
		"    sleep 0.1 2>/dev/null || sleep 1\n" +
		"    fg_i=$((fg_i + 1))\n" +
		"  done\n" +
		"  if [ -s " + pid + " ] && kill -0 \"$(cat " + pid + ")\" 2>/dev/null; then\n" +
		"    fg_method=" + GuardMethodSetsid + "\n" +
		"  fi\n" +
		"fi\n" +
		"[ -n \"$fg_method\" ] || fg_fail 'could not arm the automatic revert (no working systemd timer, systemd-run or setsid)'\n" +
		"echo \"" + guardMarkerArmed + "$fg_method\"\n" +
		"case $fg_method in\n" +
		"  " + GuardMethodSystemdRun + ") echo 'fleet-guard: warning: the revert timer is transient and is lost if the host reboots before the deadline' >&2 ;;\n" +
		"  " + GuardMethodSetsid + ") echo 'fleet-guard: warning: the revert is a background process and is lost if the host reboots or the agent restarts before the deadline' >&2 ;;\n" +
		"esac\n" +
		// Only now, with the revert armed, run the risky command. Its exit
		// status is the command's exit status.
		"sh -c " + shellQuote(riskyCmd) + "\n"
	return cmd, nil
}

// indent prefixes every line of s with prefix.
func indent(s, prefix string) string {
	lines := strings.SplitAfter(s, "\n")
	var b strings.Builder
	for _, line := range lines {
		if line != "" {
			b.WriteString(prefix + line)
		}
	}
	return b.String()
}

// guardClaimedState is shell, run after this command failed to take the claim,
// that reports who holds it and exits non-zero.
func (l guardLayout) guardClaimedState(id string, messages map[GuardHostState]string) string {
	claim := shellQuote(l.claim(id))
	out := "fg_state=$(readlink " + claim + " 2>/dev/null)\n" +
		"echo \"" + guardMarkerState + "${fg_state:-" + string(GuardHostUnknown) + "}\"\n" +
		"case $fg_state in\n"
	for _, state := range []GuardHostState{GuardHostConfirmed, GuardHostFired, GuardHostReverted, GuardHostAborted} {
		if msg, ok := messages[state]; ok {
			out += "  " + string(state) + ") echo " + shellQuote("fleet-guard: "+msg) + " >&2 ;;\n"
		}
	}
	return out + "  *) echo 'fleet-guard: cannot read the state of guard " + id + "' >&2 ;;\n" +
		"esac\n" +
		"exit 3\n"
}

// BuildGuardConfirmCommand builds the remote shell command that confirms a
// guard. It takes the host claim as "confirmed" and disarms the timers, and
// reports "fleet-guard:state:confirmed". If the revert already fired (or the
// guard was reverted or never armed) it reports that state and exits non-zero,
// so a confirm that comes too late is never reported as a success. A guard
// armed by an older fleet (script and .ok sentinel in /run) is confirmed the
// old way and reported as "legacy".
func BuildGuardConfirmCommand(id string) (string, error) {
	return defaultGuardLayout.confirmCommand(id)
}

func (l guardLayout) confirmCommand(id string) (string, error) {
	if err := ValidateGuardID(id); err != nil {
		return "", err
	}
	claim := shellQuote(l.claim(id))
	unitTimer := shellQuote(guardUnit(id) + ".timer")
	return "if [ -d " + shellQuote(l.dir(id)) + " ]; then\n" +
		"  if ln -s " + string(GuardHostConfirmed) + " " + claim + " 2>/dev/null; then\n" +
		indent(l.cancelTimers(id), "    ") +
		"    echo '" + guardMarkerState + string(GuardHostConfirmed) + "'\n" +
		"    exit 0\n" +
		"  fi\n" +
		"  if [ \"$(readlink " + claim + " 2>/dev/null)\" = " + string(GuardHostConfirmed) + " ]; then\n" +
		"    echo '" + guardMarkerState + string(GuardHostConfirmed) + "'\n" +
		"    exit 0\n" +
		"  fi\n" +
		indent(l.guardClaimedState(id, map[GuardHostState]string{
			GuardHostFired:    "too late: the automatic revert already ran, so the change was undone",
			GuardHostReverted: "the change was already reverted with fleet revert",
			GuardHostAborted:  "the guard never armed, so the risky command never ran",
		}), "  ") +
		"elif [ -e " + shellQuote(l.legacyScript(id)) + " ]; then\n" +
		"  echo '" + guardMarkerState + string(GuardHostLegacy) + "'\n" +
		"  touch " + shellQuote(l.legacyOK(id)) + " || exit 1\n" +
		"  systemctl stop " + unitTimer + " 2>/dev/null || true\n" +
		"  exit 0\n" +
		"else\n" +
		"  echo '" + guardMarkerState + string(GuardHostUnknown) + "'\n" +
		"  echo 'fleet-guard: this host has no state for guard " + id + " (it never armed here, or its state was removed)' >&2\n" +
		"  exit 3\n" +
		"fi\n", nil
}

// BuildGuardStateCommand builds the remote shell command that only looks: it
// reports "fleet-guard:state:<who holds the claim, or armed>", and in a second
// line "fleet-guard:age:<seconds>" for how long the timer has been running by the
// server's own clock. After a reboot that is the time since then, as a
// persistent timer starts again at boot (and another is lost).
func BuildGuardStateCommand(id string) (string, error) { return defaultGuardLayout.stateCommand(id) }

func (l guardLayout) stateCommand(id string) (string, error) {
	if err := ValidateGuardID(id); err != nil {
		return "", err
	}
	state := func(s GuardHostState) string { return "echo '" + guardMarkerState + string(s) + "'\n" }
	return "if [ -d " + shellQuote(l.dir(id)) + " ]; then\n" +
		"  fg_state=$(readlink " + shellQuote(l.claim(id)) + " 2>/dev/null)\n" +
		"  echo \"" + guardMarkerState + "${fg_state:-" + string(GuardHostArmed) + "}\"\n" +
		"  fg_from=$(stat -c %Y " + shellQuote(l.script(id)) + " 2>/dev/null || stat -f %m " + shellQuote(l.script(id)) + " 2>/dev/null) || exit 0\n" +
		"  fg_now=$(date +%s)\n" +
		"  if [ -r /proc/uptime ] && read -r fg_up fg_idle < /proc/uptime; then\n" +
		"    fg_boot=$((fg_now - ${fg_up%%.*}))\n" +
		"    if [ \"$fg_boot\" -gt \"$fg_from\" ]; then fg_from=$fg_boot; fi\n" +
		"  fi\n" +
		"  echo \"" + guardMarkerAge + "$((fg_now - fg_from))\"\n" +
		"elif [ -e " + shellQuote(l.legacyScript(id)) + " ]; then\n" +
		"  " + state(GuardHostLegacy) +
		"else\n" +
		"  " + state(GuardHostUnknown) +
		"fi\n" +
		"exit 0\n", nil
}

// ParseGuardAge reads how long the timer has been running, from the answer to
// BuildGuardStateCommand.
func ParseGuardAge(stdout string) (age time.Duration, ok bool) {
	for line := range strings.Lines(stdout) {
		if text, found := strings.CutPrefix(strings.TrimSpace(line), guardMarkerAge); found {
			seconds, err := strconv.ParseInt(text, 10, 32)
			return time.Duration(seconds) * time.Second, err == nil
		}
	}
	return 0, false
}

// BuildGuardRevertCommand builds the remote shell command that reverts NOW. It
// takes the host claim as "reverted" (reported as "reverting"), disarms the
// timers and runs the revert script, exiting with the undo's status. If the
// timer already fired, or the guard was already reverted, confirmed or never
// armed, it reports that state, runs nothing and exits non-zero, so the undo
// never runs twice. A guard armed by an older fleet is reverted the old way
// ("legacy"). If the host has no state for the guard at all ("unknown"), the
// stored revert command, when there is one, is run as a fallback.
func BuildGuardRevertCommand(id, revertCmd string) (string, error) {
	return defaultGuardLayout.revertCommand(id, revertCmd)
}

func (l guardLayout) revertCommand(id, revertCmd string) (string, error) {
	if err := ValidateGuardID(id); err != nil {
		return "", err
	}
	script := shellQuote(l.script(id))
	unitTimer := shellQuote(guardUnit(id) + ".timer")
	legacyScript := shellQuote(l.legacyScript(id))
	legacyOK := shellQuote(l.legacyOK(id))
	fallback := strings.TrimSpace(revertCmd)
	runFallback := "  echo 'fleet-guard: no revert script and no stored revert command for guard " + id + "' >&2\n" +
		"  exit 3\n"
	if fallback != "" {
		runFallback = "  sh -c " + shellQuote(fallback) + "\n" +
			"  exit $?\n"
	}
	return "if [ -d " + shellQuote(l.dir(id)) + " ]; then\n" +
		"  if ln -s " + string(GuardHostReverted) + " " + shellQuote(l.claim(id)) + " 2>/dev/null; then\n" +
		"    echo '" + guardMarkerState + string(GuardHostReverting) + "'\n" +
		indent(l.cancelTimers(id), "    ") +
		"    if [ -e " + script + " ]; then\n" +
		"      sh " + script + " --now\n" +
		"      exit $?\n" +
		"    fi\n" +
		indent(runFallback, "  ") +
		"  fi\n" +
		indent(l.guardClaimedState(id, map[GuardHostState]string{
			GuardHostFired:     "the automatic revert already ran; not running the undo again",
			GuardHostReverted:  "the change was already reverted; not running the undo again",
			GuardHostConfirmed: "the change was confirmed on the host; refusing to revert it",
			GuardHostAborted:   "the guard never armed, so the risky command never ran; nothing to revert",
		}), "  ") +
		"elif [ -e " + legacyScript + " ]; then\n" +
		// The old layout: stop the timer, clear the sentinel the old script
		// checks so the undo really runs, then set it again so a setsid
		// fallback that is still sleeping becomes a no-op.
		"  echo '" + guardMarkerState + string(GuardHostLegacy) + "'\n" +
		"  systemctl stop " + unitTimer + " 2>/dev/null || true\n" +
		"  rm -f " + legacyOK + "\n" +
		"  sh " + legacyScript + "\n" +
		"  fg_rc=$?\n" +
		"  touch " + legacyOK + "\n" +
		"  exit $fg_rc\n" +
		"else\n" +
		"  echo '" + guardMarkerState + string(GuardHostUnknown) + "'\n" +
		runFallback +
		"fi\n", nil
}

// DefaultRevertCommand is used when the operator arms a guard without giving an
// explicit --revert-cmd. It does nothing but print a loud warning to the server's
// system log, so the operator is reminded that no automatic undo was configured.
func DefaultRevertCommand(id string) string {
	msg := "fleet-guard " + id + ": no --revert-cmd was provided; nothing to revert automatically"
	return "echo " + shellQuote(msg) + " | logger -t fleet-guard 2>/dev/null || echo " + shellQuote(msg)
}
