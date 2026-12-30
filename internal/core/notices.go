// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/version"
	"golang.org/x/crypto/ssh"
)

// A Notice is something about the controller that needs the operator's
// attention but is not the outcome of the command being run: an update is
// available, a config migration is pending, a background task failed.
// Ordinary commands (fleet ssh, fleet exec, …) no longer print these while
// they run, where they got in the way of the output and of scripts; `fleet
// errors` lists them, and bare `fleet` and `fleet status` say how many there
// are.
//
// Notices are derived from state the controller already keeps (the update
// check cache, config.toml, the agent-sync state, the daemon lock), never
// stored, so one goes away by itself once its cause is fixed and none can be
// dismissed while its cause remains. A command's own failure is never a
// notice: it is still reported by that command.
type Notice struct {
	ID       string `json:"id"`
	Severity string `json:"severity"` // "info", "warning" or "error"
	Title    string `json:"title"`
	Detail   string `json:"detail,omitempty"`
	// Fix is the command that resolves it, when there is one.
	Fix string `json:"fix,omitempty"`
}

// Notice severities, most to least urgent.
const (
	NoticeError   = "error"
	NoticeWarning = "warning"
	NoticeInfo    = "info"
)

// CollectNotices returns what needs attention for the controller in
// configDir, most urgent first. It reads only local state, except that the
// update check may refresh its cached manifest (at most every 10 minutes, the
// same cache the update notice always used). It never fails: a source it
// cannot read contributes nothing.
func CollectNotices(configDir string) []Notice {
	if !IsInitialized(configDir) {
		return nil
	}
	cfg, err := LoadConfigShared(ConfigPath(configDir))
	if err != nil {
		return []Notice{{
			ID: "config-unreadable", Severity: NoticeError,
			Title:  "config.toml cannot be read",
			Detail: safetext.Bound(safetext.Terminal(err.Error(), false), 300),
			Fix:    "fleet config validate",
		}}
	}
	var notices []Notice

	if key := filepath.Join(configDir, "keys", cfg.Crypto.PrimaryKey); cfg.Crypto.PassphraseProtected && cfg.Crypto.PrimaryKey != "" && keyNeedsPassphrase(key) {
		notices = append(notices, Notice{
			ID: "passphrase-keys", Severity: NoticeError,
			Title:  "The controller key is passphrase-protected, which Fleet does not support yet",
			Detail: "Connections to servers fail until the key can be used without a passphrase. Removing it asks for the current passphrase" + newPassphrasePrompt(runtime.GOOS) + ".",
			Fix:    removePassphraseCommand(runtime.GOOS, key),
		})
	}

	if latest := UpdateAvailable(configDir, cfg.ManifestURL, cfg.Updates.Channel, cfg.Updates.Policy); latest != "" {
		notices = append(notices, Notice{
			ID: "update-available", Severity: NoticeWarning,
			Title: fmt.Sprintf("Cenvero Fleet %s is available (you have %s)", latest, version.Canonical(version.Version)),
			Fix:   UpgradeCommand(),
		})
	}

	// An install that has never been asked (its init version predates the
	// question) and still has a classical controller key is told once, here,
	// to re-select. Answering — either way — settles it.
	if !cfg.Crypto.PostQuantumKey() && cfg.Crypto.Algorithm != "" && cfg.InitVersion < keyAlgorithmInitVersion {
		notices = append(notices, Notice{
			ID: "key-algorithm", Severity: NoticeWarning,
			Title:  fmt.Sprintf("The controller key (%s) is not post-quantum — re-select the key algorithm", safetext.Bound(safetext.Terminal(cfg.Crypto.Algorithm, false), 40)),
			Detail: "A post-quantum key (ML-DSA-44 + Ed25519) is now the default. Choosing it generates the new key and starts a key rotation; the current key keeps working throughout.",
			Fix:    "fleet adjust-init",
		})
	}
	// data/key-rotation.json exists from the start of a rotation until it
	// finishes, so this is also shown while one runs.
	if KeyRotationInterrupted(configDir) {
		detail := "data/key-rotation.json records a 'fleet key rotate' run that has not finished. If none is running now, it was interrupted, and some servers may still authorize both the old and the new key: run 'fleet key rotate' to finish it or roll it back (it does that before anything else). Until then the move to the post-quantum key does not start or continue, and adjust-init's switch to it and direct-mode agent installs on a post-quantum controller are refused."
		switch {
		case interruptedRotationBlocker(configDir, cfg.Crypto) != nil:
			// The same check resumeKeyRotation makes: it fails closed, and the
			// migration refuses while the journal exists.
			detail = "data/key-rotation.json records a 'fleet key rotate' run that has not finished, and it cannot be finished or rolled back safely as things are (the controller key configuration changed since it started, or the journal cannot be read). Neither it nor the key migration can go on: 'fleet key rotate' refuses to resume, and the key migration refuses while the rotation is unfinished. This needs manual repair: 'fleet key rotate' changes nothing and says why (when the key configuration changed, also where the rotation's keys are and the steps to take). Delete no key file."
		case cfg.Crypto.PreviousPrimaryKey != "":
			detail = "data/key-rotation.json records a 'fleet key rotate' run that has not finished, and the classical key " + safetext.Bound(safetext.Terminal(cfg.Crypto.PreviousPrimaryKey, false), 60) + " was recorded as the previous key since (an agent install on a post-quantum controller does that). Run 'fleet key rotate': it finishes or rolls back the rotation, leaving that key as it is and still offered. Then the move to the post-quantum key goes on and retires the classical key once every agent accepts the post-quantum key alone. If a server logs in only with the classical key (an agent too old for the post-quantum key), the rotation keeps failing without changing that key until the agent is updated ('fleet sync-agent')."
		}
		notices = append(notices, Notice{
			ID: "key-rotation", Severity: NoticeError,
			Title:  "A controller key rotation has not finished",
			Detail: detail,
			Fix:    "fleet key rotate",
		})
	}
	if cfg.Crypto.PreviousPrimaryKey != "" {
		notices = append(notices, Notice{
			ID: "key-migration", Severity: NoticeWarning,
			Title:  "The move to the post-quantum controller key is not finished",
			Detail: keyMigrationHeldUp(configDir, cfg.Crypto.PreviousPrimaryKey, time.Now()) + "The previous key is still offered to servers and authorized on them. Update the agents of the servers still pending ('fleet sync-agent') or fix their errors; the migration continues by itself (the background helper re-runs it hourly, or run 'fleet key migrate') and retires the previous key as soon as every server has the new one. Installing a direct-mode agent on a post-quantum controller also installs a classical key next to the post-quantum one and records it as the previous key until that agent is shown to accept the post-quantum key alone, so this notice can appear after an install and then clears by itself.",
			Fix:    "fleet key migrate",
		})
	}
	if current, known := BackupHasCurrentKey(configDir); known && !current {
		notices = append(notices, Notice{
			ID: "backup-old-key", Severity: NoticeWarning,
			Title:  "The newest backup has a key that your servers no longer accept",
			Detail: "The controller key was changed after that backup was made. It would bring back your servers and settings, but could not sign in to the servers. Make a new one and keep it in a safe place.",
			Fix:    "fleet backup",
		})
	}
	if names := classicalKEXServers(configDir); len(names) > 0 {
		shown := names
		if len(shown) > 8 {
			shown = shown[:8]
		}
		detail := strings.Join(shown, ", ")
		if len(names) > len(shown) {
			detail += fmt.Sprintf(" and %d more", len(names)-len(shown))
		}
		notices = append(notices, Notice{
			ID: "classical-key-exchange", Severity: NoticeWarning,
			Title:  fmt.Sprintf("%d server(s) last connected without post-quantum key exchange", len(names)),
			Detail: "Their agents predate it, so those sessions could be decrypted later by a quantum attacker who records them now. Update the agents: " + detail,
			Fix:    "fleet sync-agent",
		})
	}

	if cfg.Database.PlaintextPossible() {
		// The DSN holds a password, so it is not shown.
		setting, option := "database."+string(cfg.Database.Backend)+".dsn", "tls=true"
		if cfg.Database.Backend == store.BackendPostgres {
			option = "sslmode=verify-full"
		}
		notices = append(notices, Notice{
			ID: "database-tls", Severity: NoticeWarning,
			Title:  "The connection to the controller database does not require encryption",
			Detail: fmt.Sprintf("The database is on another machine and %s in config.toml does not require TLS, so the controller's state, and possibly the database password, can cross the network in the clear. Once the database server has a certificate this machine trusts, add %s to it.", setting, option),
		})
	}

	if hint := AdjustInitHint(cfg); hint != "" {
		notices = append(notices, Notice{
			ID: "adjust-init", Severity: NoticeWarning,
			Title:  "The controller config needs updating",
			Detail: hint,
			Fix:    "fleet adjust-init",
		})
	}

	if state := ReadAgentSyncState(configDir); state.LastFailed > 0 {
		names := make([]string, 0, len(state.LastFailedNames))
		for _, n := range state.LastFailedNames {
			names = append(names, safetext.Bound(safetext.Terminal(n, false), 64))
		}
		detail := fmt.Sprintf("%d server(s) could not be brought to this controller's agent version", state.LastFailed)
		if len(names) > 0 {
			detail += ": " + strings.Join(names, ", ")
		}
		notices = append(notices, Notice{
			ID: "agent-sync-failed", Severity: NoticeWarning,
			Title:  "The last automatic agent sync failed for some servers",
			Detail: detail + ". Log: " + AgentSyncLogPath(configDir),
			Fix:    "fleet sync-agent auto status",
		})
	}

	notices = append(notices, helperNotices(configDir)...)

	notices = append(notices, olderProcessNotices(configDir)...)

	if n := reverseServerCount(configDir, cfg); n > 0 && daemonMissing(DaemonStatus(configDir, cfg.Runtime.ControlAddress)) {
		notices = append(notices, Notice{
			ID: "daemon-needed", Severity: NoticeInfo,
			Title:  fmt.Sprintf("%d reverse-mode server(s) need the controller daemon, which is not running", n),
			Detail: "Reverse-mode agents connect to the daemon; until it runs, commands for them fail.",
			Fix:    "fleet start",
		})
	}

	return notices
}

// NotificationsMissing says what is wrong right now that no notification
// target exists to report: servers that are offline and alerts that nobody has
// acknowledged or suppressed. Both are 0 once a target is configured, or when
// that cannot be told. Like CollectNotices it reads only local files.
func NotificationsMissing(configDir string) (offline, openAlerts int) {
	targets, err := NewNotifyStore(configDir).List()
	if err != nil || len(targets) > 0 {
		return 0, 0
	}
	dir := filepath.Join(configDir, "servers")
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if !isServerRecordFile(entry) {
			continue
		}
		s, err := decodeServerFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		// A server nobody has tried to reach yet is pending, not offline.
		if !s.Observed.Reachable && !s.Observed.LastSeen.IsZero() {
			offline++
		}
	}
	list, _ := alerts.NewStore(filepath.Join(configDir, "alerts")).List("")
	now := time.Now()
	for _, alert := range list {
		if alert.AcknowledgedAt == nil && (alert.SuppressedUntil == nil || !alert.SuppressedUntil.After(now)) {
			openAlerts++
		}
	}
	return offline, openAlerts
}

// daemonMissing reports whether the daemon is known not to run, as opposed to
// "cannot tell".
func daemonMissing(s DaemonState) bool { return !s.Running && s.Unknown == "" }

// olderProcessNotices points out a daemon and a background console that still
// run another release than this binary: an update replaces the file, not the
// processes started from it, so they go on without its fixes.
func olderProcessNotices(configDir string) []Notice {
	var out []Notice
	add := func(id, severity, what, other, detail, fix string) {
		if other == "" {
			return
		}
		out = append(out, Notice{
			ID: id, Severity: severity,
			Title:  fmt.Sprintf("The %s still runs fleet %s, not %s", what, safetext.Bound(safetext.Terminal(other, false), 60), version.Version),
			Detail: detail,
			Fix:    fix,
		})
	}
	add("daemon-version", NoticeWarning, "controller daemon", DaemonStatus(configDir, "").OtherVersion(),
		"It keeps running the release it was started from until it is restarted. If a service manager runs it, restart it there.",
		"fleet stop && fleet start")
	add("console-version", NoticeInfo, "background web console", ReadConsole(configDir).OtherVersion(),
		"It keeps running the release it was started from until it is stopped. Stopping it ends the commands and shells running in it.",
		"fleet console stop")
	return out
}

// removePassphraseCommand is the command that removes the passphrase from the
// private key at path, ready to paste: the default config directories on macOS
// and Windows contain spaces, so the path is quoted for the system's shell.
// On Windows it leaves the new passphrase to ssh-keygen's prompt, because
// cmd.exe and PowerShell do not agree on how to write an empty argument.
func removePassphraseCommand(goos, path string) string {
	if goos == "windows" {
		return `ssh-keygen -p -f "` + path + `"` // a Windows path cannot contain a double quote
	}
	return "ssh-keygen -p -N '' -f " + shellQuote(path)
}

// newPassphrasePrompt says what to answer when the command above also asks
// for a new passphrase.
func newPassphrasePrompt(goos string) string {
	if goos == "windows" {
		return ", then for a new one: press Enter twice to leave the key without one"
	}
	return ""
}

// helperNotices reports the background helper's problems: a failed start
// that no successful start has followed, and tasks whose last run failed.
func helperNotices(configDir string) []Notice {
	status, err := ReadHelperStatus(configDir)
	if err != nil {
		return nil
	}
	clean := func(s string) string { return safetext.Bound(safetext.Terminal(s, false), 300) }
	var out []Notice
	if status.LastLaunchError != "" && status.LastLaunchErrorAt.After(status.StartedAt) && !HelperRunning(configDir) {
		out = append(out, Notice{
			ID: "helper-not-running", Severity: NoticeError,
			Title:  "The background helper could not start, so jobs are not tracked and agents are not synced",
			Detail: clean(status.LastLaunchError) + ". Log: " + HelperLogPath(configDir),
			Fix:    "fleet helper restart",
		})
	}
	names := make([]string, 0, len(status.Tasks))
	for name := range status.Tasks {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		task := status.Tasks[name]
		if task.LastResult != HelperResultError {
			continue
		}
		out = append(out, Notice{
			ID: "helper-task-" + safetext.Bound(safetext.Terminal(name, false), 40), Severity: NoticeWarning,
			Title:  fmt.Sprintf("The background %q task failed its last run", clean(name)),
			Detail: clean(task.LastError),
			Fix:    "fleet helper status",
		})
	}
	return out
}

// keyNeedsPassphrase reports whether the private key at path is encrypted.
// A key that is missing or unreadable is not reported here: connecting
// reports that itself.
func keyNeedsPassphrase(path string) bool {
	data, err := fsx.ReadFile(path) // the controller's own key, inside its config dir
	if err != nil {
		return false
	}
	_, err = ssh.ParseRawPrivateKey(data)
	var missing *ssh.PassphraseMissingError
	return errors.As(err, &missing)
}

// classicalKEXServers names the servers whose last session negotiated a
// key exchange that is not post-quantum, reading the records directly (no App,
// no database) the way ListServerRecords does: writers' temporary files are
// skipped, and an unreadable record is left out here (ListServers reports it).
// A server never seen by this release has no recorded key exchange and is not
// listed.
func classicalKEXServers(configDir string) []string {
	dir := filepath.Join(configDir, "servers")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if !isServerRecordFile(entry) {
			continue
		}
		s, err := decodeServerFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		if kex := s.Observed.KeyExchange; kex != "" && !transport.IsPostQuantumKEX(kex) {
			names = append(names, safetext.Bound(safetext.Terminal(s.Name, false), 64))
		}
	}
	slices.Sort(names)
	return names
}

// reverseServerCount counts servers that reach the controller in reverse
// mode, reading the records directly (no App, no database), like shell
// completion does.
func reverseServerCount(configDir string, cfg Config) int {
	dir := filepath.Join(configDir, "servers")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".toml" {
			continue
		}
		var s ServerRecord
		if _, err := decodeTOMLFile(filepath.Join(dir, entry.Name()), &s); err != nil {
			continue
		}
		mode := s.Mode
		if mode == "" || mode == transport.ModePerNode {
			mode = cfg.DefaultMode
		}
		if mode == transport.ModeReverse {
			n++
		}
	}
	return n
}
