// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"github.com/cenvero/fleet/internal/alerts"
	"github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/notify"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/pkg/proto"
)

var ErrNotInitialized = errors.New("cenvero fleet is not initialized")

type App struct {
	// firstContacts holds what WithKnownOS learned, by server and address.
	firstContacts sync.Map

	ConfigDir           string
	Config              Config
	ExecutablePath      string
	AuditLog            *logs.AuditLog
	Alerts              *alerts.Store
	Notifier            notify.Notifier
	BootstrapExecutor   BootstrapExecutor
	ControllerUpdater   func(context.Context, update.ApplyOptions) (update.ApplyResult, error)
	StateDB             *store.Store
	MetricsDB           *store.Store
	NetworkDialContext  func(context.Context, string, string) (net.Conn, error)
	ReverseRPC          func(string, proto.Envelope) (proto.Envelope, error)
	ReverseRPCContext   func(context.Context, string, proto.Envelope) (proto.Envelope, error)
	ReverseExecStream   func(context.Context, string, transport.ExecStreamSpec, transport.ExecStdio) (int, error)
	ReverseStatusLookup func(string) (ReverseSessionInfo, error)
	ReverseDisconnect   func(string) error

	// HostKeyChangedPrompt, when set, is consulted by the bootstrap flow when a
	// server's SSH host key no longer matches its pinned key (a re-keyed/rebuilt
	// host — or a MITM). Returning true re-pins the new key (after the operator
	// has verified it out of band) and lets the bootstrap continue; returning
	// false (or leaving this nil) keeps the fail-closed default of refusing the
	// changed key. The CLI sets this to an interactive y/N prompt on a terminal.
	HostKeyChangedPrompt func(host, oldFP, newFP string) bool
	// ExpectedHostKey is the fingerprint the operator has verified and given for that
	// server ("SHA256:…"), or "". It counts on the first contact as well.
	ExpectedHostKey string
	// HostKeyChangeUnseen says that HostKeyChangedPrompt takes any key without
	// anybody having looked at it.
	HostKeyChangeUnseen bool
	// InstallNote, when set, is told in a sentence or two when the installation of
	// an agent did not settle which key identifies it.
	InstallNote func(text string)

	// InstallProgress and UpdateProgress, when set, are told how far
	// AutoInstallAgent (see BootstrapRequest.Progress) and ApplyFleetUpdate
	// are: the stages of update.Apply, then UpdateAgents with the number of
	// agents done and in all.
	InstallProgress func(stage string)
	UpdateProgress  func(stage string, done, total int)
	// rotationProgress is KeyRotationOptions.Progress while a rotation runs.
	rotationProgress func(step KeyRotationStep, done, total int)

	// actingOperator attributes every audited action to a specific operator
	// (e.g. "token:<name>"). It is set PROGRAMMATICALLY by the CLI only after a
	// presented --token has been verified — never from the environment, which any
	// process could forge. Empty means "fall back to config/OS user".
	actingOperator string
	// auditSource, when set, names the front end this App acts for in the
	// audit log (see LocalView and operator).
	auditSource string

	// DaemonServices run beside the daemon's own loops: RunDaemon starts each
	// with its App once it has claimed its addresses, and cancels the context and waits a moment
	// for them when it stops. One that ends or panics does not end the daemon.
	DaemonServices []func(context.Context, *App)
	// daemonHub is the hub of the daemon this App runs, or views.
	daemonHub atomic.Pointer[ReverseHub]
	// sharesSessions is set on a LocalView: the connections are the daemon's.
	sharesSessions bool

	serverMu sync.RWMutex

	// sessions reuses live SSH connections across control RPCs instead of
	// handshaking per call. See sessionpool.go.
	sessions *sessionPool

	// alertPending counts poller observations of unchanged, still-firing
	// alerts that have not been persisted yet (see observeAlert).
	alertPendingMu sync.Mutex
	alertPending   map[string]int

	// notifications delivers webhook/Slack notifications asynchronously so a
	// slow endpoint never stalls the caller (see notify_queue.go).
	notificationsMu sync.Mutex
	notifications   *notifyDispatcher

	// agentSyncQ is the daemon's queue of agents that connected running an
	// older version (see agent_autosync.go); nil outside a daemon.
	agentSyncMu sync.Mutex
	agentSyncQ  *agentConnectSyncQueue

	// diskConfig caches config.toml as another process may have rewritten it
	// (see App.currentDiskCrypto and App.liveConfig); diskCryptoFile is the
	// file it was read from, to notice a replaced or changed config.
	diskCryptoMu   sync.Mutex
	diskCryptoFile os.FileInfo
	diskConfig     Config
}

// SetActingOperator records who is acting for audit attribution. The CLI calls
// this ONLY after successfully verifying the --token, passing a value it derives
// from the verified token (e.g. "token:<name>"). It deliberately has no env-var
// path: an attacker-settable environment variable must not be able to spoof the
// audit operator.
func (a *App) SetActingOperator(op string) {
	if a == nil {
		return
	}
	a.actingOperator = strings.TrimSpace(op)
}

// Open loads the controller at configDir. The config is decoded once per
// process and content (see LoadConfigShared), and the state/metrics databases
// are opened lazily: they connect — and check or migrate their schema — on
// first use, so commands that never touch them (server list, status, exec, ...)
// never pay for it. Database errors therefore surface at first use rather than
// here; only an invalid database configuration fails Open.
func Open(configDir string) (*App, error) {
	if configDir == "" {
		configDir = DefaultConfigDir("")
	}
	cfg, err := LoadConfigShared(ConfigPath(configDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) { // os.IsNotExist does not see through wrapping
			return nil, ErrNotInitialized
		}
		return nil, err
	}
	stateDB, err := store.OpenLazy(cfg.Database, store.WorkloadState)
	if err != nil {
		return nil, err
	}
	metricsDB, err := store.OpenLazy(cfg.Database, store.WorkloadMetrics)
	if err != nil {
		_ = stateDB.Close()
		return nil, err
	}
	executablePath, _ := os.Executable()
	app := &App{
		ConfigDir:      configDir,
		Config:         cfg,
		ExecutablePath: executablePath,
		AuditLog:       logs.NewAuditLog(filepath.Join(configDir, "logs", "_audit.log")),
		Alerts:         alerts.NewStore(filepath.Join(configDir, "alerts")),
		Notifier:       notify.NewDesktopNotifier(cfg.Runtime.DesktopNotifications),
		StateDB:        stateDB,
		MetricsDB:      metricsDB,
		sessions:       newSessionPool(),
	}
	// Passphrase-protected keys are recorded in config but the runtime connector
	// does not yet pass the passphrase through. That is reported by `fleet
	// errors` (see CollectNotices) and by the connection failure itself ("requires
	// a passphrase"), not printed on every Open, which put it in front of the
	// output of every command, `fleet ssh` and `fleet exec` included.
	return app, nil
}

// sharedConfig caches the last config this process decoded, keyed by the path
// and the file's exact bytes, so the CLI's pre-run checks and Open share one
// TOML decode (~0.3ms) per invocation. Keying on content (not mtime) means any
// change to the file — including one made by this process — is always seen.
var sharedConfig struct {
	sync.Mutex
	path string
	data []byte
	cfg  Config
}

// LoadConfigShared is LoadConfig, memoized per process on the file's content.
// Config holds only value fields, so each caller gets an independent copy.
func LoadConfigShared(path string) (Config, error) {
	data, err := fsx.ReadFile(path) // the controller's own config path
	if err != nil {
		return LoadConfig(path) // same error (and os.IsNotExist behaviour) as before
	}
	sharedConfig.Lock()
	if sharedConfig.path == path && sharedConfig.data != nil && bytes.Equal(sharedConfig.data, data) {
		cfg := sharedConfig.cfg
		sharedConfig.Unlock()
		return cfg, nil
	}
	sharedConfig.Unlock()
	cfg, err := LoadConfig(path)
	if err != nil {
		return cfg, err
	}
	// Only memoize if the file did not change while LoadConfig was reading it.
	if again, rerr := fsx.ReadFile(path); rerr == nil && bytes.Equal(again, data) { // same path as above
		sharedConfig.Lock()
		sharedConfig.path, sharedConfig.data, sharedConfig.cfg = path, data, cfg
		sharedConfig.Unlock()
	}
	return cfg, nil
}

func (a *App) Close() error {
	if a == nil {
		return nil
	}
	var firstErr error
	// Deliver notifications fired by this process (a CLI command or a stopping
	// daemon) before exiting; bounded so a dead endpoint cannot hang us.
	a.FlushNotifications(notifyFlushTimeout)
	if a.sharesSessions {
		daemonApps.Delete(a)
	} else {
		a.sessions.closeAllServers()
	}
	if a.StateDB != nil {
		if err := a.StateDB.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if a.MetricsDB != nil {
		if err := a.MetricsDB.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (a *App) Status() (Status, error) {
	servers, err := a.ListServers()
	if err != nil {
		return Status{}, err
	}
	fingerprints, err := crypto.Fingerprints(filepath.Join(a.ConfigDir, "keys"))
	if err != nil {
		return Status{}, err
	}
	return Status{
		Initialized:     true,
		ConfigDir:       a.ConfigDir,
		ProductName:     a.Config.ProductName,
		Version:         version.Version,
		DefaultMode:     a.Config.DefaultMode,
		Alias:           a.Config.Alias,
		ServerCount:     len(servers),
		Channel:         a.Config.Updates.Channel,
		Policy:          a.Config.Updates.Policy,
		DatabaseBackend: a.Config.Database.Backend,
		Fingerprints:    fingerprints,
	}, nil
}

func (a *App) UpdateChannel(channel string) error {
	channel = strings.ToLower(strings.TrimSpace(channel))
	if channel != "stable" && channel != "beta" {
		return fmt.Errorf("unknown update channel %q (want stable or beta)", channel)
	}
	// Only the channel is written, into config.toml as it is now: saving this
	// App's whole copy could undo a key migration or any other change made
	// since it was opened (see ModifyConfig).
	if _, err := ModifyConfig(a.ConfigDir, func(cfg *Config) error {
		cfg.Updates.Channel = channel
		return nil
	}); err != nil {
		return err
	}
	a.Config.Updates.Channel = channel
	return a.AuditLog.Append(logs.AuditEntry{
		Action:   "update.channel",
		Target:   channel,
		Operator: a.operator(),
	})
}

// DefaultAgentPort is the port new agents listen on.
func (a *App) DefaultAgentPort() int { return cmp.Or(a.liveConfig().Runtime.DefaultAgentPort, 2222) }

func (a *App) AddServer(record ServerRecord) error {
	if record.Name == "" {
		return fmt.Errorf("server name is required")
	}
	if err := validateSafeName(record.Name); err != nil {
		return fmt.Errorf("invalid server name: %w", err)
	}
	if err := validateServerAddress(record.Address); err != nil {
		return err
	}
	if err := validateServerUser(record.User); err != nil {
		return err
	}
	if record.Port == 0 {
		record.Port = a.DefaultAgentPort()
	}
	if record.Port < 1 || record.Port > 65535 {
		return fmt.Errorf("invalid agent port %d: must be 1-65535", record.Port)
	}
	if record.User == "" {
		record.User = "root"
	}
	if record.Mode == "" {
		record.Mode = a.Config.DefaultMode
		if record.Mode == transport.ModePerNode {
			record.Mode = transport.ModeDirect
		}
	}
	if record.CreatedAt.IsZero() {
		record.CreatedAt = time.Now().UTC()
	}
	record.UpdatedAt = time.Now().UTC()
	if err := a.writeNewServerFile(record); err != nil {
		return fmt.Errorf("create server record: %w", err)
	}
	return a.AuditLog.Append(logs.AuditEntry{
		Action:   "server.add",
		Target:   record.Name,
		Operator: a.operator(),
		Details:  fmt.Sprintf("mode=%s address=%s port=%d user=%s", record.Mode, record.Address, record.Port, record.User),
	})
}

// validateServerAddress accepts a host name or an IP address (an IPv6 address
// may carry a zone), the forms the transports dial. Anything else, such as a
// port, brackets, spaces or control characters, is refused: the address is
// shown in listings and written into audit entries. An empty address is left
// to the caller.
func validateServerAddress(address string) error {
	if address == "" {
		return nil
	}
	invalid := func(hint string) error {
		return fmt.Errorf("invalid server address %q: %s", address, hint)
	}
	if len(address) > 253 {
		return invalid("longer than 253 characters")
	}
	if ip, err := netip.ParseAddr(address); err == nil {
		if zone := ip.Zone(); zone != "" && !isHostLabel(zone) {
			return invalid("the IPv6 zone may contain only letters, digits, hyphens, underscores and dots")
		}
		return nil
	}
	if strings.ContainsAny(address, "[]:") {
		return invalid("give the host name or IP address alone; the agent port goes in --port")
	}
	labels := strings.Split(strings.TrimSuffix(address, "."), ".")
	for _, label := range labels {
		if !isHostLabel(label) || strings.HasPrefix(label, "-") {
			return invalid("want a host name (letters, digits, hyphens, underscores, dots) or an IP address")
		}
	}
	return nil
}

// isHostLabel reports whether s is one host-name label: 1-63 letters, digits,
// hyphens or underscores.
func isHostLabel(s string) bool {
	if s == "" || len(s) > 63 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// validateServerUser refuses a user name that could not be a login name and
// that would corrupt a listing or an audit entry: whitespace, control or
// format characters, invalid UTF-8 or a leading hyphen. An empty name is left
// to the caller's default.
func validateServerUser(user string) error {
	if user == "" {
		return nil
	}
	if len(user) > 256 || !utf8.ValidString(user) || strings.HasPrefix(user, "-") ||
		strings.ContainsFunc(user, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
		}) {
		return fmt.Errorf("invalid server user %q: a login name without spaces or control characters", user)
	}
	return nil
}

// UnreadableServerRecord is a file in the servers directory that ListServers
// skipped because it could not be read or decoded.
type UnreadableServerRecord struct {
	// Name is the server name the file is stored under.
	Name string
	// File is the file's path.
	File string
	Err  error
}

func (u UnreadableServerRecord) Error() string {
	return fmt.Sprintf("server record %s is unreadable: %v", filepath.Base(u.File), u.Err)
}

// ServerRecordDecodeError reports a server record that exists but cannot be
// decoded.
type ServerRecordDecodeError struct {
	Name string
	Err  error
}

func (e *ServerRecordDecodeError) Error() string {
	return fmt.Sprintf("load server %s: %v", e.Name, e.Err)
}

func (e *ServerRecordDecodeError) Unwrap() error { return e.Err }

// isServerRecordFile reports whether a servers/ directory entry is a server
// record. The writers' temporary files (.server-*.toml, .server-new-*.toml)
// and the lock file start with a dot, which no server name can.
func isServerRecordFile(entry os.DirEntry) bool {
	name := entry.Name()
	return !entry.IsDir() && filepath.Ext(name) == ".toml" && !strings.HasPrefix(name, ".")
}

// decodeServerFile reads one server record. A record written before record
// text was normalised may hold bytes that are not valid UTF-8, which the TOML
// decoder refuses outright; they can only be inside strings there, so they
// are read as U+FFFD instead of making the record unreadable.
//
// A record that names another server than its file does is an error too:
// saving it would write the other server's file.
func decodeServerFile(path string) (ServerRecord, error) {
	data, err := fsx.ReadFile(path) // path is a record inside the controller's own servers directory
	if err != nil {
		return ServerRecord{}, err
	}
	if !utf8.Valid(data) {
		data = bytes.ToValidUTF8(data, []byte("\uFFFD"))
	}
	var server ServerRecord
	if _, err := toml.Decode(string(data), &server); err != nil {
		return ServerRecord{}, err
	}
	if err := checkServerRecordName(path, &server); err != nil {
		return ServerRecord{}, err
	}
	expireLegacyEnrollSecret(&server, time.Now())
	return server, nil
}

// checkServerRecordName requires the record in path to name the server its
// file is called after. A record without a name takes the file's.
func checkServerRecordName(path string, server *ServerRecord) error {
	fileName := strings.TrimSuffix(filepath.Base(path), ".toml")
	if server.Name == "" {
		server.Name = fileName
		return nil
	}
	if server.Name == fileName {
		return nil
	}
	// On a file system that ignores case the same file can be asked for as
	// "Web" and hold "web".
	if strings.EqualFold(server.Name, fileName) && sameExistingFile(path, filepath.Join(filepath.Dir(path), server.Name+".toml")) {
		return nil
	}
	return fmt.Errorf("the file is called %s.toml but the record in it names server %q; set name = %q in it, or rename the file to match", fileName, safetext.Bound(server.Name, 100), fileName)
}

// legacyEnrollSecret reports whether the record holds a pending enrollment
// token minted before tokens carried their own expiry (see
// GenerateEnrollSecretTTL).
func legacyEnrollSecret(server ServerRecord) bool {
	if server.EnrollSecret == "" {
		return false
	}
	_, embedded := EnrollSecretExpiry(server.EnrollSecret)
	return !embedded
}

// expireLegacyEnrollSecret drops a pending token without an expiry of its own
// once the expiry stamped on its record (see stampEnrollSecretExpiry) has
// passed: every reader, the reverse listener among them, then sees no pending
// token, and the agent needs a new one from `fleet server enroll-token`.
func expireLegacyEnrollSecret(server *ServerRecord, now time.Time) {
	if legacyEnrollSecret(*server) && !server.EnrollSecretExpires.IsZero() && !now.Before(server.EnrollSecretExpires) {
		server.EnrollSecret = ""
	}
}

// stampEnrollSecretExpiry records on a server record when its pending
// enrollment token expires: the expiry a token carries, or, for a token
// minted before tokens carried one, DefaultEnrollSecretTTL from the first
// time this release writes the record. A record without a token has none.
func stampEnrollSecretExpiry(server *ServerRecord, now time.Time) {
	switch {
	case server.EnrollSecret == "":
		server.EnrollSecretExpires = time.Time{}
	case !legacyEnrollSecret(*server):
		expires, _ := EnrollSecretExpiry(server.EnrollSecret)
		server.EnrollSecretExpires = expires.UTC()
	case server.EnrollSecretExpires.IsZero():
		server.EnrollSecretExpires = now.Add(DefaultEnrollSecretTTL).UTC().Truncate(time.Second)
	}
}

// needsEnrollSecretStamp reports whether a record read from disk still holds
// a token from before tokens expired, with no expiry stamped yet.
func needsEnrollSecretStamp(server ServerRecord) bool {
	return legacyEnrollSecret(server) && server.EnrollSecretExpires.IsZero()
}

// stampLegacyEnrollSecrets gives each named record's token without an expiry
// one (see stampEnrollSecretExpiry), so tokens minted before tokens expired
// stop working DefaultEnrollSecretTTL after the first read by this release
// instead of never. Best effort, and never waits: when another fleet process
// holds the records lock the stamp is left to a later read.
func (a *App) stampLegacyEnrollSecrets(names []string) {
	if len(names) == 0 {
		return
	}
	_, _ = tryAdvisoryFileLockOnce(a.serverRecordsLockPath(), func() error {
		for _, name := range names {
			current, err := a.readServerRecord(name)
			if err != nil || !needsEnrollSecretStamp(current) {
				continue
			}
			_ = a.saveServerLocked(current, false)
		}
		return nil
	})
}

// tryAdvisoryFileLockOnce runs fn under the advisory lock at path if it can
// be taken right now, and reports whether fn ran.
func tryAdvisoryFileLockOnce(path string, fn func() error) (bool, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- fixed lock file inside the controller's own config dir
	if err != nil {
		return false, err
	}
	defer func() { _ = fsx.Unlock(file) }()
	acquired, err := fsx.TryLock(file)
	if err != nil || !acquired {
		return false, err
	}
	return true, fn()
}

// serverRecordWarnings receives one warning per unreadable server record per
// process; a variable so tests can capture it.
var (
	serverRecordWarnings   io.Writer = os.Stderr
	serverRecordWarnedMu   sync.Mutex
	serverRecordWarnedOnce = map[string]bool{}
)

func warnUnreadableServerRecords(problems []UnreadableServerRecord) {
	if len(problems) == 0 {
		return
	}
	serverRecordWarnedMu.Lock()
	defer serverRecordWarnedMu.Unlock()
	for _, problem := range problems {
		if serverRecordWarnedOnce[problem.File] {
			continue
		}
		serverRecordWarnedOnce[problem.File] = true
		fmt.Fprintf(serverRecordWarnings, "fleet: skipping %s; repair the file, or delete the record with 'fleet server remove %s --force'\n",
			safetext.Terminal(problem.Error(), false), safetext.Terminal(problem.Name, false))
	}
}

// ListServers returns every readable server record, sorted by name. A record
// that cannot be read is skipped, with a warning on stderr once per process,
// so that one damaged file does not hide the rest of the fleet. Callers that
// must see every server (key rotation, export) use ListServersStrict, and
// ListServerRecords returns the skipped records as well.
func (a *App) ListServers() ([]ServerRecord, error) {
	servers, problems, err := a.ListServerRecords()
	if err != nil {
		return nil, err
	}
	warnUnreadableServerRecords(problems)
	return servers, nil
}

// ListServersStrict is ListServers for callers that must act on every server:
// any unreadable record fails the whole listing.
func (a *App) ListServersStrict() ([]ServerRecord, error) {
	servers, problems, err := a.ListServerRecords()
	if err != nil {
		return nil, err
	}
	if len(problems) > 0 {
		errs := make([]error, 0, len(problems))
		for _, problem := range problems {
			errs = append(errs, problem)
		}
		return nil, errors.Join(errs...)
	}
	return servers, nil
}

// ListServerRecords returns the readable server records, sorted by name, and
// the records it could not read. A record removed while the listing runs is
// neither.
func (a *App) ListServerRecords() ([]ServerRecord, []UnreadableServerRecord, error) {
	servers, problems, err := a.listServerRecords()
	if err == nil {
		a.stampLegacyEnrollSecrets(legacyEnrollNames(servers))
	}
	return servers, problems, err
}

func (a *App) listServerRecords() ([]ServerRecord, []UnreadableServerRecord, error) {
	// Hold the lock for the entire operation — ReadDir + all file reads —
	// so a concurrent SaveServer/RemoveServer in this process cannot delete
	// or replace a file between the directory listing and the reads.
	a.serverMu.RLock()
	defer a.serverMu.RUnlock()

	entries, err := os.ReadDir(filepath.Join(a.ConfigDir, "servers"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("read servers directory: %w", err)
	}
	var servers []ServerRecord
	var problems []UnreadableServerRecord
	for _, entry := range entries {
		if !isServerRecordFile(entry) {
			continue
		}
		path := filepath.Join(a.ConfigDir, "servers", entry.Name())
		server, err := decodeServerFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// Removed (by another process) since ReadDir.
				continue
			}
			problems = append(problems, UnreadableServerRecord{
				Name: strings.TrimSuffix(entry.Name(), ".toml"),
				File: path,
				Err:  err,
			})
			continue
		}
		servers = append(servers, server)
	}
	slices.SortFunc(servers, func(a, b ServerRecord) int {
		return strings.Compare(a.Name, b.Name)
	})
	return servers, problems, nil
}

// legacyEnrollNames lists the records that still need an enrollment-token
// expiry stamped (see stampLegacyEnrollSecrets).
func legacyEnrollNames(servers []ServerRecord) []string {
	var names []string
	for _, server := range servers {
		if needsEnrollSecretStamp(server) {
			names = append(names, server.Name)
		}
	}
	return names
}

func (a *App) GetServer(name string) (ServerRecord, error) {
	if err := validateSafeName(name); err != nil {
		return ServerRecord{}, fmt.Errorf("server %q not found — server names are letters, digits, hyphens, underscores and dots", name)
	}
	server, err := a.readServerRecord(name)
	if err != nil {
		if os.IsNotExist(err) {
			if suggestion := a.suggestServer(name); suggestion != "" {
				return ServerRecord{}, fmt.Errorf("server %q not found — did you mean %q?", name, suggestion)
			}
			return ServerRecord{}, fmt.Errorf("server %q not found — run 'fleet server list' to see all servers", name)
		}
		return ServerRecord{}, &ServerRecordDecodeError{Name: name, Err: err}
	}
	if needsEnrollSecretStamp(server) {
		a.stampLegacyEnrollSecrets([]string{name})
	}
	return server, nil
}

// readServerRecord decodes one record (a safe name) as it is on disk now.
func (a *App) readServerRecord(name string) (ServerRecord, error) {
	path := filepath.Join(a.ConfigDir, "servers", name+".toml")
	a.serverMu.RLock()
	defer a.serverMu.RUnlock()
	return decodeServerFile(path)
}

// suggestServer returns the closest matching server name using simple edit distance.
func (a *App) suggestServer(name string) string {
	servers, err := a.ListServers()
	if err != nil || len(servers) == 0 {
		return ""
	}
	best := ""
	bestDist := len(name) + 1
	for _, s := range servers {
		// The edit distance is at least the length difference, so a name more
		// than 3 bytes longer or shorter than s.Name can never be suggested.
		// Skipping it also keeps editDistance's (len+1)*(len+1) table small
		// however long an unknown name the caller passes in.
		if len(name) > len(s.Name)+3 || len(s.Name) > len(name)+3 {
			continue
		}
		d := editDistance(name, s.Name)
		if d < bestDist && d <= 3 {
			bestDist = d
			best = s.Name
		}
	}
	return best
}

func editDistance(a, b string) int {
	la, lb := len(a), len(b)
	dp := make([][]int, la+1)
	for i := range dp {
		dp[i] = make([]int, lb+1)
		dp[i][0] = i
	}
	for j := 0; j <= lb; j++ {
		dp[0][j] = j
	}
	for i := 1; i <= la; i++ {
		for j := 1; j <= lb; j++ {
			if a[i-1] == b[j-1] {
				dp[i][j] = dp[i-1][j-1]
			} else {
				dp[i][j] = 1 + min3(dp[i-1][j], dp[i][j-1], dp[i-1][j-1])
			}
		}
	}
	return dp[la][lb]
}

func min3(a, b, c int) int {
	if a < b {
		if a < c {
			return a
		}
		return c
	}
	if b < c {
		return b
	}
	return c
}

// SaveServer writes a server record, ordered against every other record
// writer and removal by the records lock (across fleet processes).
//
// A record read from disk (one with UpdatedAt set) is saved only while the
// server still exists: saving a copy of a server removed since would bring it
// back (ErrServerRemoved). It is refused as well when another command has
// since re-pointed the server, that is, changed where or as whom it is
// reached, or its pending enrollment token, which saving the older copy would
// undo (ErrServerRecordConflict); the caller reads the record again. Other
// fields of the copy are written as they are, so callers that hold a copy
// across other work should prefer UpdateServer, which changes the record as
// it is on disk.
//
// The address, user and port of a record read from disk are checked as
// AddServer checks them when the caller changed them. A record without
// UpdatedAt is written as given, creating it if needed: AddServer is the way
// to add a server, and Import checks every record it writes.
func (a *App) SaveServer(server ServerRecord) error {
	if err := validateSafeName(server.Name); err != nil {
		return fmt.Errorf("server name: %w", err)
	}
	return withAdvisoryFileLock(a.serverRecordsLockPath(), func() error {
		return a.saveServerLocked(server, server.UpdatedAt.IsZero())
	})
}

// ErrServerRemoved reports a save of a server record that was removed after
// the caller read it.
var ErrServerRemoved = errors.New("the server was removed")

// ErrServerRecordConflict reports a save of a server record that another
// fleet command re-pointed after the caller read it.
var ErrServerRecordConflict = errors.New("the server record was changed by another fleet command since it was read; read it again and retry")

// errServerGone is returned by updateExistingServer when the record was
// removed before the update could be applied.
var errServerGone = ErrServerRemoved

// saveServerLocked is SaveServer for a caller that holds the records lock.
// mayCreate allows writing a record that does not exist.
func (a *App) saveServerLocked(server ServerRecord, mayCreate bool) error {
	disk, err := a.readServerRecord(server.Name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if !mayCreate {
			return fmt.Errorf("save server %s: %w", server.Name, ErrServerRemoved)
		}
	case err != nil:
		// The record on disk cannot be read; the caller's copy replaces it.
	case !server.UpdatedAt.IsZero():
		if disk.UpdatedAt.After(server.UpdatedAt) && serverRepointed(disk, server) {
			return fmt.Errorf("save server %s: %w", server.Name, ErrServerRecordConflict)
		}
		if err := validateServerTarget(server, &disk); err != nil {
			return err
		}
	}
	server.UpdatedAt = time.Now().UTC()
	return a.writeServerFile(server)
}

// serverRepointed reports whether two copies of a record differ in where or
// as whom the server is reached, or in its pending enrollment token.
func serverRepointed(x, y ServerRecord) bool {
	return x.Mode != y.Mode || x.Address != y.Address || x.Port != y.Port || x.User != y.User ||
		x.KeyPath != y.KeyPath || x.EnrollSecret != y.EnrollSecret
}

// validateServerTarget checks the address, user and port of a record as
// AddServer does: all of them for a new record (previous nil), otherwise
// only those that differ from previous, so a record stored by an older
// release keeps saving.
func validateServerTarget(server ServerRecord, previous *ServerRecord) error {
	if previous == nil || server.Address != previous.Address {
		if err := validateServerAddress(server.Address); err != nil {
			return err
		}
	}
	if previous == nil || server.User != previous.User {
		if err := validateServerUser(server.User); err != nil {
			return err
		}
	}
	if (previous == nil || server.Port != previous.Port) && (server.Port < 0 || server.Port > 65535) {
		return fmt.Errorf("invalid agent port %d: must be 1-65535", server.Port)
	}
	return nil
}

// UpdateServer applies mutate to the server's record as it is on disk now
// and saves it, under the records lock: nothing changed since the caller's
// last read is undone, and a server removed meanwhile is not brought back
// (ErrServerRemoved). An error from mutate saves nothing and is returned.
func (a *App) UpdateServer(name string, mutate func(*ServerRecord) error) error {
	var mutateErr error
	err := a.updateExistingServer(name, func(server *ServerRecord) bool {
		mutateErr = mutate(server)
		return mutateErr == nil
	})
	if mutateErr != nil {
		return mutateErr
	}
	if errors.Is(err, ErrServerRemoved) {
		return fmt.Errorf("server %q: %w", name, ErrServerRemoved)
	}
	return err
}

// serverRecordsLockPath orders background record updates against a removal,
// across fleet processes (a daemon polling while the CLI removes a server).
func (a *App) serverRecordsLockPath() string {
	return filepath.Join(a.ConfigDir, "servers", ".records.lock")
}

// updateExistingServer applies mutate to the record as it is on disk now and
// saves it, but only while the server still exists, and only if mutate
// reports a change. Background writers (connection observations, metrics
// polls, agent updates) use it instead of saving a copy they read earlier:
// that copy may be stale, so saving it would revert an edit made since, and
// if the server was removed meanwhile, saving it would bring the server back.
func (a *App) updateExistingServer(name string, mutate func(*ServerRecord) bool) error {
	if err := validateSafeName(name); err != nil {
		return err
	}
	return withAdvisoryFileLock(a.serverRecordsLockPath(), func() error {
		current, err := a.readServerRecord(name)
		if errors.Is(err, os.ErrNotExist) {
			return errServerGone
		}
		if err != nil {
			return &ServerRecordDecodeError{Name: name, Err: err}
		}
		if !mutate(&current) && !needsEnrollSecretStamp(current) {
			return nil
		}
		return a.saveServerLocked(current, false)
	})
}

// Bounds for the free text a server record keeps. Error text comes from
// targets and agents (a failing install's stderr, an RPC error quoting what an
// agent sent), so it is bounded and neutralised before it is stored: every
// listing decodes every record.
const (
	maxServerRecordErrorBytes = 2048
	maxServerRecordFieldBytes = 2048
)

// boundServerRecordError neutralises error text for a server record (see
// safetext.Terminal) and bounds it to maxServerRecordErrorBytes without
// splitting a character, marking a cut with "...". Applying it again changes
// nothing, so records saved on every poll stay stable.
func boundServerRecordError(text string, keepNewline bool) string {
	if text == "" {
		return ""
	}
	// Bound first so megabytes are not escaped only to be cut; escaping at
	// most quadruples a byte, so the kept text still fills the limit.
	text = safetext.Terminal(safetext.Bound(text, 4*maxServerRecordErrorBytes), keepNewline)
	if len(text) > maxServerRecordErrorBytes {
		text = safetext.Bound(text, maxServerRecordErrorBytes-3) + "..."
	}
	return text
}

// normaliseServerRecordText bounds and neutralises the free text a record
// carries from targets and agents before it is written.
func normaliseServerRecordText(server *ServerRecord) {
	server.Agent.LastError = boundServerRecordError(server.Agent.LastError, true)
	server.Observed.LastError = boundServerRecordError(server.Observed.LastError, false)
	observed := &server.Observed
	for _, field := range []*string{
		&observed.NodeName, &observed.AgentVersion, &observed.OS, &observed.System, &observed.Arch,
		&observed.Transport, &observed.FileRoot, &observed.HostKeyFingerprint,
		&observed.KeyExchange,
	} {
		*field = safetext.Bound(strings.ToValidUTF8(*field, "\uFFFD"), maxServerRecordFieldBytes)
	}
}

// encodeServerRecord writes server as TOML to w. The TOML encoder writes
// bytes that are not valid UTF-8 through unchanged, but the decoder refuses
// the whole file for one such byte, which would make the record unreadable.
// Such bytes can only be inside strings, so they are written as U+FFFD.
func encodeServerRecord(w io.Writer, server ServerRecord) error {
	normaliseServerRecordText(&server)
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(server); err != nil {
		return err
	}
	data := buf.Bytes()
	if !utf8.Valid(data) {
		data = bytes.ToValidUTF8(data, []byte("\uFFFD"))
	}
	_, err := w.Write(data)
	return err
}

func (a *App) writeServerFile(server ServerRecord) error {
	// The name becomes a path under servers/, so it must be a safe name. A
	// record from an import file or an older store must not be able to write
	// "../config.toml" or any other file in the config dir.
	if err := validateSafeName(server.Name); err != nil {
		return fmt.Errorf("server name: %w", err)
	}
	dir := filepath.Join(a.ConfigDir, "servers")
	path := filepath.Join(dir, server.Name+".toml")
	stampEnrollSecretExpiry(&server, time.Now())
	a.serverMu.Lock()
	defer a.serverMu.Unlock()
	// Atomic write: temp file → Chmod 0o600 → encode → close → rename.
	// This prevents a crash from leaving a half-written server record.
	tmp, err := os.CreateTemp(dir, ".server-*.toml")
	if err != nil {
		return fmt.Errorf("write server %s: %w", server.Name, err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after successful rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write server %s: %w", server.Name, err)
	}
	if err := encodeServerRecord(tmp, server); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write server %s: %w", server.Name, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write server %s: %w", server.Name, err)
	}
	if err := fsx.Replace(tmpPath, path); err != nil {
		return fmt.Errorf("write server %s: %w", server.Name, err)
	}
	return nil
}

// writeNewServerFile publishes a complete server record only when the name does
// not already exist. The hard-link step is atomic and fails if the destination
// exists, closing both same-process and cross-process check/write races without
// allowing `server add` to retarget an existing name. SaveServer intentionally
// continues to use writeServerFile for explicit updates.
func (a *App) writeNewServerFile(server ServerRecord) error {
	dir := filepath.Join(a.ConfigDir, "servers")
	path := filepath.Join(dir, server.Name+".toml")
	stampEnrollSecretExpiry(&server, time.Now())
	a.serverMu.Lock()
	defer a.serverMu.Unlock()

	tmp, err := os.CreateTemp(dir, ".server-new-*.toml")
	if err != nil {
		return fmt.Errorf("write server %s: %w", server.Name, err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write server %s: %w", server.Name, err)
	}
	if err := encodeServerRecord(tmp, server); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write server %s: %w", server.Name, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write server %s: %w", server.Name, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write server %s: %w", server.Name, err)
	}
	if err := os.Link(tmpPath, path); err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("server %q already exists; retry its agent setup with 'fleet server bootstrap %s', or remove it with 'fleet server remove %s --force' before adding it again", server.Name, server.Name, server.Name)
		}
		return fmt.Errorf("publish server %s: %w", server.Name, err)
	}
	return nil
}

// RemoveOptions controls how fleet server remove behaves when an agent is managed.
type RemoveOptions struct {
	// Force deletes the server record from the controller without attempting
	// agent teardown. Use when the server is unreachable or already gone.
	Force bool

	// OverrideSSH, when true, uses the login credentials below instead of
	// the ones stored at install time. Useful when credentials have changed.
	OverrideSSH   bool
	LoginUser     string
	LoginKey      string
	LoginPassword string
	LoginPort     int
}

func (a *App) RemoveServer(name string) error {
	return a.RemoveServerWithOptions(name, RemoveOptions{})
}

func (a *App) RemoveServerWithOptions(name string, opts RemoveOptions) error {
	server, err := a.GetServer(name)
	if err != nil {
		var decodeErr *ServerRecordDecodeError
		if !errors.As(err, &decodeErr) {
			return err
		}
		if !opts.Force {
			return fmt.Errorf("%w\n\n"+
				"  The record cannot be read, so its agent cannot be torn down from here.\n"+
				"  To delete the record without cleaning up the agent:\n"+
				"    fleet server remove %s --force",
				err, name)
		}
		return a.removeUnreadableServer(name)
	}
	// Never leave a pooled connection behind for a server being removed: the
	// record (and possibly its credentials) is about to disappear, and a cached
	// connection must not outlive it.
	defer a.dropPooledSession(name)
	// A teardown that completed but could not be audited does not stop the
	// removal; it is reported once the record is gone.
	var teardownAuditErr error
	auditOnly := func(err error) error {
		var auditErr *AgentTeardownAuditError
		if errors.As(err, &auditErr) {
			teardownAuditErr = err
			return nil
		}
		return err
	}
	if server.Agent.Managed && !opts.Force && !opts.OverrideSSH {
		// Prefer the agent's own authenticated connection: it needs no login
		// credentials, which may never have reached sshd (a password install
		// stores only the controller key, authorized for the agent alone).
		started, viaAgentErr := a.TeardownAgentViaConnection(context.Background(), server)
		viaAgentErr = auditOnly(viaAgentErr)
		if viaAgentErr != nil && started {
			// The host may be mid-teardown; an SSH retry could race it.
			return fmt.Errorf("agent teardown on %q failed: %w\n\n"+
				"  To remove the server record without cleaning up the agent:\n"+
				"    fleet server remove %s --force",
				name, viaAgentErr, name)
		}
		if viaAgentErr != nil {
			if sshErr := auditOnly(a.teardownAgentWithPassword(server, "")); sshErr != nil {
				return fmt.Errorf("agent teardown on %q failed over the fleet connection (%v) and over SSH: %w\n\n"+
					"  To remove the server record without cleaning up the agent:\n"+
					"    fleet server remove %s --force\n\n"+
					"  To retry with different SSH credentials:\n"+
					"    fleet server remove %s --via-ssh --login-user <user> [--login-key <path> | --login-password <pw>]",
					name, viaAgentErr, sshErr, name, name)
			}
		}
	}
	if server.Agent.Managed && !opts.Force && opts.OverrideSSH {
		// --via-ssh: tear down over SSH with the given credentials.
		if opts.LoginUser != "" {
			server.Agent.LoginUser = opts.LoginUser
		}
		if opts.LoginKey != "" {
			server.Agent.LoginKey = opts.LoginKey
		}
		if opts.LoginPassword != "" {
			// store temporarily so TeardownAgent can use it
			server.Agent.LoginKey = "" // prefer password when explicitly given
		}
		if opts.LoginPort > 0 {
			server.Agent.LoginPort = opts.LoginPort
		}
		if teardownErr := auditOnly(a.teardownAgentWithPassword(server, opts.LoginPassword)); teardownErr != nil {
			return fmt.Errorf("agent teardown on %q failed: %w\n\n"+
				"  To remove the server record without cleaning up the agent:\n"+
				"    fleet server remove %s --force\n\n"+
				"  To retry with different SSH credentials:\n"+
				"    fleet server remove %s --via-ssh --login-user <user> [--login-key <path> | --login-password <pw>]",
				name, teardownErr, name, name)
		}
	}
	pinNote, pinErr, err := a.deleteServerRecord(name, &server)
	if err != nil {
		return fmt.Errorf("remove server %s: %w", name, err)
	}
	forgetErr := a.forgetRemovedServer(name)

	details := "agent_managed=false"
	if server.Agent.Managed {
		if opts.Force {
			details = "agent_managed=true force=true (agent left running)"
		} else {
			details = "agent_managed=true teardown=ok"
		}
	}
	details += pinNote
	return errors.Join(teardownAuditErr, pinErr, forgetErr, a.AuditLog.Append(logs.AuditEntry{
		Action:   "server.remove",
		Target:   name,
		Operator: a.operator(),
		Details:  details,
	}))
}

// deleteServerRecord removes a server's record and the keys pinned for it.
// server is nil when the record cannot be read.
//
// The key a reverse agent is recognised by (keys/agents/<name>.pub) goes
// first, and the record is kept if it cannot be removed: left behind, it would
// let the removed agent attach to a later server of the same name without an
// enrollment token. The host-key pin goes last, and only if no other record
// uses the same address and port, because they share it. Failing to remove
// that one is hostKeyErr; it fails closed (a new host there is refused).
func (a *App) deleteServerRecord(name string, server *ServerRecord) (note string, hostKeyErr, err error) {
	// Under the records lock, so a background update in flight (a metrics
	// poll, a reconnect) cannot write the record back after it is removed.
	err = withAdvisoryFileLock(a.serverRecordsLockPath(), func() error {
		agentKey := filepath.Join(a.ConfigDir, "keys", "agents", name+".pub")
		pinned, readErr := fsx.ReadFile(agentKey) // a validated server name inside the controller's own config dir
		if err := os.Remove(agentKey); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove its agent's pinned key (the server was kept): %w", err)
		}
		if err := os.Remove(filepath.Join(a.ConfigDir, "servers", name+".toml")); err != nil {
			if readErr == nil {
				if restoreErr := os.WriteFile(agentKey, pinned, 0o600); restoreErr != nil { // #nosec G703 -- a validated server name inside the controller's own config dir
					return errors.Join(err, fmt.Errorf("restore its agent's pinned key: %w", restoreErr))
				}
			}
			return err
		}
		if server == nil || a.Config.Crypto.KnownHostsPath == "" || server.Address == "" {
			return nil
		}
		others, unreadable, err := a.listServerRecords()
		if err != nil || len(unreadable) > 0 {
			note = " host_key_pin=kept (another record could not be read and may use it)"
			return nil
		}
		for _, other := range others {
			if strings.EqualFold(other.Address, server.Address) && agentDialPort(other) == agentDialPort(*server) {
				note = " host_key_pin=kept (shared with " + other.Name + ")"
				return nil
			}
		}
		address := net.JoinHostPort(server.Address, strconv.Itoa(agentDialPort(*server)))
		if err := transport.RemoveKnownHost(a.Config.Crypto.KnownHostsPath, address); err != nil {
			hostKeyErr = fmt.Errorf("server %s was removed, but not the host key pinned for %s: %w", name, address, err)
		}
		return nil
	})
	return note, hostKeyErr, err
}

// agentDialPort is the port a direct connection to server uses.
func agentDialPort(server ServerRecord) int {
	if server.Port == 0 {
		return transport.DefaultAgentPort
	}
	return server.Port
}

// forgetRemovedServer drops what the controller keeps about a server beyond
// its record, once the record is gone, so a server added later under the
// same name starts clean: its alerts, metrics, tags and edit history, its
// presence (online/offline debounce) and metrics-replay budget state, and the
// daemon's live reverse session. The record and the agent's pinned key are
// removed first: an agent the daemon disconnects then cannot get back in,
// and the daemon's disconnect handling finds no record to write to. Only
// failing to close a live reverse session is reported; the rest is best
// effort.
func (a *App) forgetRemovedServer(name string) error {
	disconnectErr := a.disconnectRemovedReverseSession(name)
	a.forgetServerMonitoring(name)
	tags := NewTagStore(a.ConfigDir)
	if current := tags.GetTags(name); len(current) > 0 {
		clear := make(map[string]string, len(current))
		for key := range current {
			clear[key] = ""
		}
		_ = tags.SetTags(name, clear)
	}
	_ = os.RemoveAll(filepath.Join(a.editHistory().dir, hashName(name)))
	return disconnectErr
}

// disconnectRemovedReverseSession asks the daemon to close the reverse
// session it holds under a removed server's name. Without it, the removed
// host's agent stays connected (keepalives keep it up) and a server added
// again under that name is served by it until it disconnects. No daemon, or
// no session for the name, is the normal case.
func (a *App) disconnectRemovedReverseSession(name string) error {
	if a.ReverseDisconnect == nil {
		if held, err := advisoryLockHeld(daemonLockPath(a.ConfigDir)); err == nil && !held {
			return nil
		}
	}
	err := a.reverseDisconnect(name)
	if err == nil || strings.Contains(err.Error(), "is not connected") || strings.Contains(err.Error(), "daemon is not running") {
		return nil
	}
	return fmt.Errorf("server %s was removed, but the daemon could not close the reverse session it still holds for that name (%w); restart the daemon (`fleet stop`, then `fleet start`) before adding a server named %s again", name, err, name)
}

// removeUnreadableServer deletes a server record that exists but cannot be
// decoded (remove --force). Nothing in it can be trusted, so no agent
// teardown or known-hosts cleanup is attempted.
func (a *App) removeUnreadableServer(name string) error {
	defer a.dropPooledSession(name)
	if _, _, err := a.deleteServerRecord(name, nil); err != nil {
		return fmt.Errorf("remove server %s: %w", name, err)
	}
	forgetErr := a.forgetRemovedServer(name)
	return errors.Join(forgetErr, a.AuditLog.Append(logs.AuditEntry{
		Action:   "server.remove",
		Target:   name,
		Operator: a.operator(),
		Details:  "record_unreadable=true force=true (agent state unknown)",
	}))
}

// teardownAgentWithPassword is like TeardownAgent but accepts an optional
// password override (for --via-ssh flows where stored credentials are stale).
func (a *App) teardownAgentWithPassword(server ServerRecord, password string) error {
	if password != "" {
		// Temporarily override: clear stored key so bootstrap uses password auth.
		override := server
		override.Agent.LoginKey = ""
		return a.TeardownAgentWithPassword(override, password)
	}
	return a.TeardownAgent(server)
}

// ProbeAgent returns the hello of the agent that is live right now: over a
// fresh (unpooled) connection in direct mode — which also refreshes the
// recorded observation — or from the daemon's current session in reverse mode.
// Unlike the recorded Observed.AgentVersion, which an agent update records as
// soon as it is applied, this reflects the version actually running. It
// writes no audit entry, so it is cheap to poll.
func (a *App) ProbeAgent(ctx context.Context, name string) (proto.HelloPayload, error) {
	server, err := a.GetServer(name)
	if err != nil {
		return proto.HelloPayload{}, err
	}
	if server.Mode == transport.ModeReverse {
		info, err := a.reverseStatus(name)
		if err != nil {
			return proto.HelloPayload{}, err
		}
		if !info.Connected {
			return proto.HelloPayload{}, fmt.Errorf("reverse agent %s is not connected", name)
		}
		return info.Hello, nil
	}
	session, hello, err := a.openDirectSessionContext(ctx, server, false)
	if err != nil {
		return proto.HelloPayload{}, err
	}
	_ = session.Close()
	return hello, nil
}

func (a *App) ReconnectServer(name string, acceptNewHostKey bool) error {
	return a.ReconnectServerExpecting(name, acceptNewHostKey, "")
}

// ReconnectServerExpecting is ReconnectServer for an operator who verified the
// server's host key out of band: with acceptNewHostKey, a changed host key is
// re-pinned only when its SHA256 fingerprint is expectedFingerprint (empty
// accepts whatever key the server presents, as ReconnectServer does). The
// audit entry records what happened to the host key: known, pinned (first
// contact) or replaced.
func (a *App) ReconnectServerExpecting(name string, acceptNewHostKey bool, expectedFingerprint string) error {
	server, err := a.GetServer(name)
	if err != nil {
		return err
	}
	if server.Mode == transport.ModeReverse {
		info, err := a.reverseStatus(name)
		if err != nil {
			return err
		}
		event := proto.Envelope{
			Type:            proto.EnvelopeTypeEvent,
			ProtocolVersion: proto.CurrentProtocolVersion,
			Action:          "server.reconnect",
			Capabilities:    info.Hello.Capabilities,
			Payload:         info.Hello,
		}
		payload, _ := json.Marshal(event)
		return a.AuditLog.Append(logs.AuditEntry{
			Action:   "server.reconnect",
			Target:   name,
			Operator: a.operator(),
			Details:  fmt.Sprintf("reachable=true host_key=%s payload=%s", info.HostKeyFingerprint, string(payload)),
		})
	}
	session, hello, err := a.openDirectSessionDial(context.Background(), server, a.serverPrivateKeyPath(server), a.serverFallbackKeyPaths(server), directDialOptions{
		acceptNewHostKey: acceptNewHostKey,
		expectedHostKey:  strings.TrimSpace(expectedFingerprint),
	})
	if err != nil {
		return err
	}
	defer session.Close()

	event := proto.Envelope{
		Type:            proto.EnvelopeTypeEvent,
		ProtocolVersion: proto.CurrentProtocolVersion,
		Action:          "server.reconnect",
		Capabilities:    server.Capabilities,
		Payload:         hello,
	}
	payload, _ := json.Marshal(event)
	return a.AuditLog.Append(logs.AuditEntry{
		Action:   "server.reconnect",
		Target:   name,
		Operator: a.operator(),
		Details:  fmt.Sprintf("reachable=true host_key=%s host_key_outcome=%s payload=%s", session.HostKeyFingerprint, hostKeyOutcome(session), string(payload)),
	})
}

// hostKeyOutcome is what the dial did with the server's host key, for audit
// entries: known, pinned or replaced.
func hostKeyOutcome(session *transport.Session) string {
	if session == nil || session.HostKeyOutcome == "" {
		return "unknown"
	}
	return session.HostKeyOutcome
}

func (a *App) SetServerMode(name string, mode transport.Mode) error {
	if _, err := a.GetServer(name); err != nil {
		return err
	}
	if err := a.UpdateServer(name, func(server *ServerRecord) error {
		server.Mode = mode
		return nil
	}); err != nil {
		return err
	}
	return a.AuditLog.Append(logs.AuditEntry{
		Action:   "server.mode",
		Target:   name,
		Operator: a.operator(),
		Details:  string(mode),
	})
}

func (a *App) AddService(serverName, serviceName, logPath string, critical bool) error {
	if _, err := a.GetServer(serverName); err != nil {
		return err
	}
	if err := a.UpdateServer(serverName, func(server *ServerRecord) error {
		for i := range server.Services {
			if server.Services[i].Name == serviceName {
				server.Services[i].LogPath = logPath
				server.Services[i].Critical = critical
				server.Services[i].LastAction = "registered"
				return nil
			}
		}
		server.Services = append(server.Services, ServiceRecord{
			Name:       serviceName,
			LogPath:    logPath,
			Critical:   critical,
			LastAction: "registered",
		})
		return nil
	}); err != nil {
		return err
	}
	return a.AuditLog.Append(logs.AuditEntry{
		Action:   "service.add",
		Target:   serverName + "/" + serviceName,
		Operator: a.operator(),
		Details:  fmt.Sprintf("critical=%t", critical),
	})
}

// maxServicesOfServer is how many services a server may name.
const maxServicesOfServer = 20_000

func (a *App) ListTrackedServices(serverName string) ([]ServiceRecord, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return nil, err
	}
	return server.Services, nil
}

func (a *App) ListServices(serverName string) ([]ServiceRecord, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return nil, err
	}

	response, err := a.callRPC(server, proto.Envelope{
		Action: "service.list",
		Payload: map[string]any{
			"server": server.Name,
		},
	})
	if err != nil {
		return nil, err
	}
	if response.Error != nil {
		return nil, fmt.Errorf("%s: %s", response.Error.Code, response.Error.Message)
	}

	live, err := proto.DecodeList[[]proto.ServiceInfo](response.Payload, maxServicesOfServer)
	if err != nil {
		return nil, err
	}
	return mergeLiveServices(server.Services, live), nil
}

// ControlService starts, stops or restarts a service. confirmed says that somebody
// has agreed to what the command policy asks about.
func (a *App) ControlService(serverName, serviceName, action string, confirmed bool) error {
	server, err := a.GetServer(serverName)
	if err != nil {
		return err
	}
	if err := a.CheckCommands(confirmed, "systemctl "+action+" "+serviceName); err != nil {
		return err
	}

	response, err := a.callRPC(server, proto.Envelope{
		Action: "service.control",
		Payload: proto.ServiceActionPayload{
			Server:  serverName,
			Service: serviceName,
			Action:  action,
		},
	})
	if err != nil {
		return err
	}
	if response.Error != nil {
		return fmt.Errorf("%s: %s", response.Error.Code, response.Error.Message)
	}

	info, err := proto.DecodePayload[proto.ServiceInfo](response.Payload)
	if err != nil {
		return err
	}
	server.Services = upsertTrackedService(server.Services, serviceName, action, info)
	if err := a.updateExistingServer(server.Name, func(cur *ServerRecord) bool {
		cur.Services = upsertTrackedService(cur.Services, serviceName, action, info)
		return true
	}); err != nil {
		return err
	}
	return a.AuditLog.Append(logs.AuditEntry{
		Action:   "service." + action,
		Target:   serverName + "/" + serviceName,
		Operator: a.operator(),
		Details:  fmt.Sprintf("state=%s/%s", info.ActiveState, info.SubState),
	})
}

func (a *App) ReadServiceLogs(serverName, serviceName, search string, tailLines int, follow bool) (proto.LogReadResult, error) {
	return a.readServiceLogs(serverName, serviceName, search, tailLines, follow, true)
}

func (a *App) ReadCachedServiceLogs(serverName, serviceName, search string, tailLines int) (proto.LogReadResult, error) {
	if _, _, err := a.trackedService(serverName, serviceName); err != nil {
		return proto.LogReadResult{}, err
	}
	result, err := a.aggregatedLogs().Read(serverName, serviceName, search, tailLines)
	if err != nil {
		return proto.LogReadResult{}, err
	}
	if err := a.AuditLog.Append(logs.AuditEntry{
		Action:   "service.logs.cached",
		Target:   serverName + "/" + serviceName,
		Operator: a.operator(),
		Details:  fmt.Sprintf("path=%s lines=%d truncated=%t search=%q", result.Path, len(result.Lines), result.Truncated, search),
	}); err != nil {
		return proto.LogReadResult{}, err
	}
	return result, nil
}

func (a *App) readServiceLogs(serverName, serviceName, search string, tailLines int, follow bool, recordAudit bool) (proto.LogReadResult, error) {
	server, service, err := a.trackedService(serverName, serviceName)
	if err != nil {
		return proto.LogReadResult{}, err
	}
	if strings.TrimSpace(service.LogPath) == "" {
		return proto.LogReadResult{}, fmt.Errorf("service %q on %q does not have a tracked log path", serviceName, serverName)
	}

	response, err := a.callRPC(server, proto.Envelope{
		Action: "log.read",
		Payload: proto.LogReadPayload{
			Server:    serverName,
			Service:   serviceName,
			Path:      service.LogPath,
			Search:    search,
			TailLines: tailLines,
			Follow:    false,
		},
	})
	if err != nil {
		return proto.LogReadResult{}, err
	}
	if response.Error != nil {
		return proto.LogReadResult{}, fmt.Errorf("%s: %s", response.Error.Code, response.Error.Message)
	}

	result, err := proto.DecodePayload[proto.LogReadResult](response.Payload)
	if err != nil {
		return proto.LogReadResult{}, err
	}
	if strings.TrimSpace(search) == "" {
		if err := a.aggregatedLogs().AppendFrom(serverName, serviceName, result.Lines, logAppendSource(result)); err != nil {
			return proto.LogReadResult{}, err
		}
	}
	if recordAudit {
		if err := a.AuditLog.Append(logs.AuditEntry{
			Action:   "service.logs",
			Target:   serverName + "/" + serviceName,
			Operator: a.operator(),
			Details:  fmt.Sprintf("path=%s lines=%d truncated=%t search=%q follow=%t", result.Path, len(result.Lines), result.Truncated, search, follow),
		}); err != nil {
			return proto.LogReadResult{}, err
		}
	}
	return result, nil
}

func (a *App) ListPorts(serverName string) ([]int, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return nil, err
	}

	response, err := a.callRPC(server, proto.Envelope{
		Action: "port.list",
		Payload: map[string]any{
			"server": serverName,
		},
	})
	if err != nil {
		return nil, err
	}
	if response.Error != nil {
		return nil, fmt.Errorf("%s: %s", response.Error.Code, response.Error.Message)
	}

	ports, err := proto.DecodePayload[[]int](response.Payload)
	if err != nil {
		return nil, err
	}
	server.OpenPorts = append([]int(nil), ports...)
	slices.Sort(server.OpenPorts)
	if err := a.updateExistingServer(server.Name, func(cur *ServerRecord) bool {
		cur.OpenPorts = append([]int(nil), server.OpenPorts...)
		return true
	}); err != nil {
		return nil, err
	}
	return server.OpenPorts, nil
}

// SetPort opens or closes a port through the agent. Closing the direct agent's
// own port is refused by the agent-lockout gate (see SetPortGuarded).
func (a *App) SetPort(serverName string, port int, open bool) error {
	return a.SetPortGuarded(serverName, port, open, FirewallGuardOptions{})
}

// SetPortGuarded is SetPort with options.
func (a *App) SetPortGuarded(serverName string, port int, open bool, opts FirewallGuardOptions) error {
	server, err := a.GetServer(serverName)
	if err != nil {
		return err
	}
	if err := a.CheckCommands(opts.Confirmed, agentPortCommand(port, open)); err != nil {
		return err
	}
	return a.setPort(server, port, open, opts)
}

// agentPortCommand is what the agent runs to open or close a port, for the command
// policy.
func agentPortCommand(port int, open bool) string {
	if open {
		return "ufw allow " + strconv.Itoa(port)
	}
	return "ufw --force delete allow " + strconv.Itoa(port)
}

// agentFirewallCommand is agentPortCommand for switching the firewall on or off.
func agentFirewallCommand(enabled bool) string {
	if enabled {
		return "ufw --force enable"
	}
	return "ufw disable"
}

// agentRuleCommand is agentPortCommand for a rule.
func agentRuleCommand(rule string) string { return "ufw " + rule }

// setPort is SetPortGuarded once the command policy has let it through.
func (a *App) setPort(server ServerRecord, port int, open bool, opts FirewallGuardOptions) error {
	serverName := server.Name
	if !open {
		if err := a.firewallGate(server, "port.close", fmt.Sprintf("close port %d", port), opts, a.closeLockout(port)); err != nil {
			return err
		}
	}
	if opts.Before != nil {
		view, err := a.ReadFirewall(context.Background(), server.Name)
		if err != nil {
			return err
		}
		if undo, err := view.undoPort(PortSpec{Port: port, Proto: ProtoTCP}, open); err != nil || undo == "" {
			return err
		} else if err := opts.Before(undo); err != nil {
			return err
		}
	}

	state := "close"
	if open {
		state = "open"
	}
	unread, err := a.changeFirewall(server, proto.Envelope{
		Action: "port.set",
		Payload: proto.PortActionPayload{
			Server: serverName,
			Port:   port,
			Open:   open,
		},
	}, "port."+state, fmt.Sprintf("%s/%d", serverName, port), "")
	if err == nil && unread != "" && !open {
		// The agent checks after a close that no other rule still opens the
		// port. Without that check it must not be reported as closed.
		return fmt.Errorf("port %d may still be open: its own rules were deleted, but the firewall could not be read to check for others: %s", port, unread)
	}
	return err
}

// changeFirewall sends one firewall change, stores the state the agent
// answers with, and audits the change. Once the request may have reached the
// agent it is audited whatever comes back, with the outcome if that is not a
// plain success: the server's firewall may have changed.
//
// An agent that made the change but could not read the state afterwards
// answers firewall_status_failed. That is no error: the stored state is left
// for the next status read, and unread says why it could not be read.
func (a *App) changeFirewall(server ServerRecord, env proto.Envelope, action, target, details string) (unread string, err error) {
	outcome := ""
	response, err := a.callRPC(server, env)
	switch {
	case transport.RequestNotSent(err):
		return "", err
	case err != nil:
		outcome = "unknown, it may have run"
	case response.Error != nil && response.Error.Code == "firewall_status_failed":
		unread = response.Error.Message
		details = strings.TrimSpace(fmt.Sprintf("%s outcome=%q error=%q", details, "applied, but the state after it could not be read", boundServerRecordError(unread, false)))
	case response.Error != nil:
		err = fmt.Errorf("%s: %s", response.Error.Code, response.Error.Message)
		outcome = "the agent reported an error"
	default:
		var info proto.FirewallInfo
		if info, err = proto.DecodePayload[proto.FirewallInfo](response.Payload); err != nil {
			outcome = "the agent answered, but its reply could not be read"
			break
		}
		// Write into the current record: the copy read before the call may be stale
		// (or the server removed meanwhile, which must not bring it back).
		if err = a.updateExistingServer(server.Name, func(cur *ServerRecord) bool { applyFirewallInfo(cur, info); return true }); err != nil {
			outcome = "applied, but the server's record was not updated"
		}
	}
	if err != nil {
		details = strings.TrimSpace(fmt.Sprintf("%s outcome=%q error=%q", details, outcome, boundServerRecordError(err.Error(), false)))
	}
	if auditErr := a.AuditLog.Append(logs.AuditEntry{
		Action:   action,
		Target:   target,
		Operator: a.operator(),
		Details:  details,
	}); auditErr != nil {
		return unread, errors.Join(err, auditErr)
	}
	return unread, err
}

func (a *App) FirewallStatus(serverName string) (FirewallState, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return FirewallState{}, err
	}

	response, err := a.callRPC(server, proto.Envelope{
		Action: "firewall.status",
		Payload: map[string]any{
			"server": serverName,
		},
	})
	if err != nil {
		return FirewallState{}, err
	}
	if response.Error != nil {
		return FirewallState{}, fmt.Errorf("%s: %s", response.Error.Code, response.Error.Message)
	}

	info, err := proto.DecodePayload[proto.FirewallInfo](response.Payload)
	if err != nil {
		return FirewallState{}, err
	}
	applyFirewallInfo(&server, info)
	// Write into the current record: the copy read before the call may be stale
	// (or the server removed meanwhile, which must not bring it back).
	if err := a.updateExistingServer(server.Name, func(cur *ServerRecord) bool { applyFirewallInfo(cur, info); return true }); err != nil {
		return FirewallState{}, err
	}
	return server.Firewall, nil
}

// SetFirewall enables or disables the server's firewall through the agent.
// Enabling goes through the agent-lockout gate (see SetFirewallGuarded).
func (a *App) SetFirewall(serverName string, enabled bool) error {
	return a.SetFirewallGuarded(serverName, enabled, FirewallGuardOptions{})
}

// SetFirewallGuarded is SetFirewall with options. Before
// enabling it reads ufw's rules (including the ones pending while ufw is off)
// and refuses unless the agent connection survives.
func (a *App) SetFirewallGuarded(serverName string, enabled bool, opts FirewallGuardOptions) error {
	server, err := a.GetServer(serverName)
	if err != nil {
		return err
	}
	if err := a.CheckCommands(opts.Confirmed, agentFirewallCommand(enabled)); err != nil {
		return err
	}
	return a.setFirewall(server, enabled, opts)
}

// setFirewall is SetFirewallGuarded once the command policy has let it through.
func (a *App) setFirewall(server ServerRecord, enabled bool, opts FirewallGuardOptions) error {
	if enabled {
		if err := a.firewallGate(server, "firewall.enable", "enable the firewall", opts, func(link AgentLink) *AgentLockoutError {
			return enableLockout(link, a.ufwGuardState(link), FixPortOpenCommand(link.Server, link.Port))
		}); err != nil {
			return err
		}
	}

	actionName := "firewall.disable"
	if enabled {
		actionName = "firewall.enable"
	}
	_, err := a.changeFirewall(server, proto.Envelope{
		Action: actionName,
		Payload: map[string]any{
			"server": server.Name,
		},
	}, actionName, server.Name, "")
	return err
}

// AddFirewallRule adds a ufw rule through the agent. Rules that could block the
// agent connection are refused by the agent-lockout gate (see
// AddFirewallRuleGuarded).
func (a *App) AddFirewallRule(serverName, rule string) error {
	return a.AddFirewallRuleGuarded(serverName, rule, FirewallGuardOptions{})
}

// AddFirewallRuleGuarded is AddFirewallRule with options.
// Allow rules and rules on other ports pass without reading the host; a rule
// on the agent port, or one fleet cannot read, is refused; a broad block
// passes only once the agent port is allowed ahead of it.
func (a *App) AddFirewallRuleGuarded(serverName, rule string, opts FirewallGuardOptions) error {
	server, err := a.GetServer(serverName)
	if err != nil {
		return err
	}
	if err := a.CheckCommands(opts.Confirmed, agentRuleCommand(rule)); err != nil {
		return err
	}
	// An allow rule only opens traffic, so it needs no gate, not even a known
	// agent port.
	if impact, _ := classifyFirewallRule(rule, 0); impact == ruleOpens {
		return a.addFirewallRule(server, rule, opts)
	}
	if err := a.firewallGate(server, "firewall.rule.add", fmt.Sprintf("add firewall rule %q", rule), opts, func(link AgentLink) *AgentLockoutError {
		impact, why := classifyFirewallRule(rule, link.Port)
		var st *firewallGuardState
		if impact == ruleBlocksBroadly || (impact == ruleBlocksOther && !link.reverse()) {
			read := a.ufwGuardState(link)
			st = &read
		}
		// Behind port forwarding the agent listens on another port than the
		// record's, and that is the one the server's firewall filters: a rule
		// blocking it blocks the agent, and the fix opens that port.
		guarded := link
		if st != nil && st.recordPort != 0 && !link.reverse() {
			guarded.Port = st.agentPort
			if impact == ruleBlocksOther {
				impact, why = classifyFirewallRule(rule, guarded.Port)
			}
		}
		return ruleLockout(guarded, rule, impact, why, st, FixPortOpenCommand(link.Server, guarded.Port))
	}); err != nil {
		return err
	}
	return a.addFirewallRule(server, rule, opts)
}

// addFirewallRule sends a rule the gate has already passed.
func (a *App) addFirewallRule(server ServerRecord, rule string, opts FirewallGuardOptions) error {
	if opts.Before != nil {
		view, err := a.ReadFirewall(context.Background(), server.Name)
		if err != nil {
			return err
		}
		if undo, err := view.undoRule(rule); err != nil || undo == "" {
			return err
		} else if err := opts.Before(undo); err != nil {
			return err
		}
	}
	_, err := a.changeFirewall(server, proto.Envelope{
		Action: "firewall.add_rule",
		Payload: proto.FirewallRulePayload{
			Server: server.Name,
			Rule:   rule,
		},
	}, "firewall.rule.add", server.Name, rule)
	return err
}

// FirewallGuardOptions are the options of a change of a firewall. The zero value
// overrides nothing.
type FirewallGuardOptions struct {
	// Confirmed says that somebody has agreed to what the command policy asks about.
	Confirmed bool
	// ForceIHaveConsole skips a lockout refusal. Only a person with out-of-band
	// console access to the server should set it; every use is audit-logged.
	ForceIHaveConsole bool
	// Before, when set, is called right before the change, once nothing speaks
	// against it any more, with the command that takes it back when run on the
	// server. An error stops the change. When everything is so already, it is
	// not called and nothing is changed.
	Before func(undo string) error
}

// firewallGate runs the agent-lockout gate for one change to server. decide
// returns the refusal, if any. A refusal is audit-logged and returned unless
// opts overrides it; an override is audit-logged first, and without that
// record the change does not go ahead.
func (a *App) firewallGate(server ServerRecord, op, change string, opts FirewallGuardOptions, decide func(AgentLink) *AgentLockoutError) error {
	var refusal *AgentLockoutError
	if link, err := ResolveAgentLink(server); err != nil {
		refusal = &AgentLockoutError{Reason: err.Error(), Unskippable: true}
	} else {
		refusal = decide(link)
	}
	if refusal == nil {
		return nil
	}
	refusal.Server, refusal.Op = server.Name, op
	if refusal.Change == "" {
		refusal.Change = change
	}
	if !opts.ForceIHaveConsole || refusal.Unskippable {
		if err := a.AuditLockoutRefusal(refusal); err != nil {
			return fmt.Errorf("%w (and the refusal could not be audit-logged: %v)", refusal, err)
		}
		return refusal
	}
	if err := a.AuditLockoutOverride(refusal); err != nil {
		return fmt.Errorf("not using --force-i-have-console without an audit record: %w", err)
	}
	return nil
}

// AuditLockoutRefusal records a refusal by the agent-lockout gate.
func (a *App) AuditLockoutRefusal(refusal *AgentLockoutError) error {
	return a.AuditLog.Append(logs.AuditEntry{
		Action:   "firewall.lockout.refused",
		Target:   refusal.Server,
		Operator: a.operator(),
		Details:  fmt.Sprintf("op=%s reason=%q", refusal.Op, refusal.Reason),
	})
}

// AuditLockoutOverride records a --force-i-have-console use and the refusal it
// skipped.
func (a *App) AuditLockoutOverride(refusal *AgentLockoutError) error {
	return a.AuditLog.Append(logs.AuditEntry{
		Action:   "firewall.lockout.override",
		Target:   refusal.Server,
		Operator: a.operator(),
		Details:  fmt.Sprintf("op=%s override=force-i-have-console skipped=%q", refusal.Op, refusal.Reason),
	})
}

// FirewallExec runs firewall commands on serverName over shell.exec, with
// stderr appended to stdout so ruleset parsing and error messages see the
// backend's whole output.
func (a *App) FirewallExec(serverName string) FirewallExec {
	return a.firewallExec(context.Background(), serverName)
}

func (a *App) firewallExec(ctx context.Context, serverName string) FirewallExec {
	return func(command string) (string, int, error) {
		res, err := a.ExecCommandContext(ctx, serverName, command)
		if err != nil {
			return "", 0, err
		}
		out := res.Stdout
		if res.Stderr != "" {
			if out != "" {
				out += "\n"
			}
			out += res.Stderr
		}
		return out, res.ExitCode, nil
	}
}

// hostAgentLink is link with the port the agent listens on as the server sees
// it, which port forwarding can make differ from the record's (see
// hostAgentPort). When that cannot be read it is link unchanged.
func (a *App) hostAgentLink(link AgentLink) AgentLink {
	st := a.ufwGuardState(link)
	if st.recordPort != 0 && st.agentPort > 0 {
		link.Port = st.agentPort
	}
	return link
}

// ufwGuardState reads, without changing anything, the ufw state the agent's
// firewall manager drives. The firewall RPC's status shows no rules while ufw
// is inactive, so this uses the fw engine's read-only probe over shell.exec.
func (a *App) ufwGuardState(link AgentLink) firewallGuardState {
	engine := &FirewallEngine{AgentPort: link.Port, Server: link.Server, Mode: link.Mode, Exec: a.FirewallExec(link.Server)}
	dump, err := engine.dumpRuleset(FirewallBackendUFW)
	return parseGuardState(FirewallBackendUFW, dump, err, link.Port)
}

type ExecServerResult struct {
	Server string
	Result proto.ExecResult
	Error  error
}

func (a *App) ExecCommand(serverName, command string) (proto.ExecResult, error) {
	return a.ExecCommandContext(context.Background(), serverName, command)
}

func (a *App) ExecCommandContext(ctx context.Context, serverName, command string) (proto.ExecResult, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return proto.ExecResult{}, err
	}
	return a.execPayloadContext(ctx, server, proto.ExecPayload{Command: command})
}

// ExecEnvDelivery says how ExecCommandInputContext passed the
// environment variables.
type ExecEnvDelivery string

const (
	// ExecEnvNone: there were no variables.
	ExecEnvNone ExecEnvDelivery = ""
	// ExecEnvProcess: the agent set them on the process (exec.env); the
	// values were not on any command line.
	ExecEnvProcess ExecEnvDelivery = "process-environment"
	// ExecEnvShellExport: the agent does not support exec.env, so the values
	// were sent as an `export NAME='value';` prefix of the command, which
	// puts them on the agent's /bin/sh command line (visible to other users
	// of the server in its process list while the command runs).
	ExecEnvShellExport ExecEnvDelivery = "shell-export-prefix"
)

// refreshAgentCapabilities replaces the capabilities and OS on server (a
// copy) with what the agent's hello says now. On any failure the copy keeps
// what the record says.
func (a *App) refreshAgentCapabilities(ctx context.Context, server *ServerRecord) {
	_ = a.askAgent(ctx, server)
}

// askAgent is refreshAgentCapabilities that says why the agent could not be
// asked.
func (a *App) askAgent(ctx context.Context, server *ServerRecord) error {
	resp, err := a.callRPCContext(ctx, *server, proto.Envelope{
		Action:  "hello",
		Payload: map[string]any{"controller_id": a.Config.InstanceID},
	})
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return remoteErr(resp.Error)
	}
	hello, err := proto.DecodeHelloPayload(resp.Payload)
	if err != nil {
		return err
	}
	server.Capabilities = hello.Capabilities
	if strings.TrimSpace(hello.OS) != "" {
		server.Observed.OS = hello.OS
	}
	return nil
}

// serverForPaths is GetServer for an operation on paths of that server. How a
// path is read depends on the server's OS (see TargetPathStyleForServer), which
// the record holds only once the agent has answered for the first time. Before
// that C:\data would be refused, or taken for the name of one file. So when one
// of the paths looks like a Windows path and the OS is not known, the agent is
// asked first. The record it returns is a copy that has the answer.
func (a *App) serverForPaths(ctx context.Context, name string, paths ...string) (ServerRecord, error) {
	server, err := a.GetServer(name)
	if err != nil || strings.TrimSpace(server.Observed.OS) != "" || TargetPathStyleForServer(server).IsWindows() {
		return server, err
	}
	if !slices.ContainsFunc(paths, func(p string) bool {
		return strings.Contains(p, `\`) || TargetPathStyleForPath(p).IsWindows()
	}) {
		return server, nil
	}
	if err := a.askAgent(ctx, &server); err != nil {
		return ServerRecord{}, err
	}
	return server, nil
}

// firstContactWait bounds the wait for servers that were never reached, and
// firstContactAgain is when one that did not answer is asked again.
const (
	firstContactWait  = 3 * time.Second
	firstContactAgain = time.Minute
)

type firstContact struct {
	os string
	at time.Time
}

// WithKnownOS fills in the OS of the servers whose record does not have it yet,
// because nothing has reached them since they were added. A file manager needs
// it to know where such a server's files begin: / or C:\. The agents are asked
// side by side, for a short time and not over and over.
func (a *App) WithKnownOS(servers []ServerRecord) {
	ctx, cancel := context.WithTimeout(context.Background(), firstContactWait)
	defer cancel()
	slots := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for i := range servers {
		server := &servers[i]
		if strings.TrimSpace(server.Observed.OS) != "" || TargetPathStyleForServer(*server).IsWindows() {
			continue
		}
		key := fmt.Sprintf("%s\x00%s\x00%d", server.Name, server.Address, server.Port)
		if v, ok := a.firstContacts.Load(key); ok {
			if last := v.(firstContact); last.os != "" || time.Since(last.at) < firstContactAgain {
				server.Observed.OS = last.os
				continue
			}
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			_ = a.askAgent(ctx, server) // without an answer the record stays as it is
			a.firstContacts.Store(key, firstContact{os: server.Observed.OS, at: time.Now()})
		})
	}
	wg.Wait()
}

// execPayloadWithEnv builds the shell.exec payload for command + env, choosing
// the process-environment field or the POSIX export prefix (see
// ExecCommandInputContext).
func execPayloadWithEnv(server ServerRecord, command string, env map[string]string) (proto.ExecPayload, error) {
	if len(env) == 0 {
		return proto.ExecPayload{Command: command}, nil
	}
	names := make([]string, 0, len(env))
	for name := range env {
		if !validShellEnvName(name) {
			return proto.ExecPayload{}, fmt.Errorf("invalid environment variable name %q", name)
		}
		names = append(names, name)
	}
	slices.Sort(names)
	if slices.Contains(server.Capabilities, proto.CapabilityExecEnv) {
		return proto.ExecPayload{Command: command, Env: env}, nil
	}
	if strings.EqualFold(strings.TrimSpace(server.Observed.OS), "windows") {
		return proto.ExecPayload{}, fmt.Errorf("server %s runs an agent without environment support; update its agent to pass %s to a Windows command", server.Name, strings.Join(names, ", "))
	}
	var prefix strings.Builder
	for _, name := range names {
		prefix.WriteString("export ")
		prefix.WriteString(name)
		prefix.WriteString("=")
		prefix.WriteString(shellQuote(env[name]))
		prefix.WriteString("; ")
	}
	return proto.ExecPayload{Command: prefix.String() + command}, nil
}

func validShellEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r == '_':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

func (a *App) execPayloadContext(ctx context.Context, server ServerRecord, payload proto.ExecPayload) (proto.ExecResult, error) {
	response, err := a.callRPCContext(ctx, server, proto.Envelope{
		Action:  "shell.exec",
		Payload: payload,
	})
	if err != nil {
		return proto.ExecResult{}, err
	}
	if response.Error != nil {
		return proto.ExecResult{}, &AgentRefusedError{Code: response.Error.Code, Message: response.Error.Message}
	}
	return proto.DecodePayload[proto.ExecResult](response.Payload)
}

// AgentRefusedError is an agent's error answer to a request: the agent
// received it and declined (or failed before running anything that it
// reports as a result), as opposed to a connection that failed.
type AgentRefusedError struct {
	Code    string
	Message string
}

func (e *AgentRefusedError) Error() string { return e.Code + ": " + e.Message }

func (a *App) ExecCommandAll(command string) []ExecServerResult {
	servers, unreadable, err := a.ListServerRecords()
	if err != nil {
		return []ExecServerResult{{Error: err}}
	}
	results := make([]ExecServerResult, len(servers), len(servers)+len(unreadable))
	// Bounded: in reverse mode every call is one daemon control connection, and
	// the daemon drops connections beyond its limit (see DefaultFanoutLimit).
	ForEachLimit(len(servers), DefaultFanoutLimit, func(i int) {
		name := servers[i].Name
		result, err := a.ExecCommand(name, command)
		results[i] = ExecServerResult{Server: name, Result: result, Error: err}
	})
	// A server whose record cannot be read was not run on; say so rather
	// than leave it out of a fleet-wide result.
	for _, problem := range unreadable {
		results = append(results, ExecServerResult{Server: problem.Name, Error: problem})
	}
	return results
}

func (a *App) ListAlerts(server, severity string) ([]alerts.Alert, error) {
	return a.Alerts.ListFiltered(server, severity)
}

func (a *App) AckAlert(id string) error {
	if err := a.Alerts.Ack(id); err != nil {
		return err
	}
	return a.AuditLog.Append(logs.AuditEntry{
		Action:   "alert.ack",
		Target:   id,
		Operator: a.operator(),
	})
}

func (a *App) SuppressAlert(id string, duration time.Duration) error {
	if duration <= 0 {
		return fmt.Errorf("suppression duration must be positive")
	}
	until := time.Now().UTC().Add(duration)
	if err := a.Alerts.Suppress(id, until); err != nil {
		return err
	}
	return a.AuditLog.Append(logs.AuditEntry{
		Action:   "alert.suppress",
		Target:   id,
		Operator: a.operator(),
		Details:  until.Format(time.RFC3339),
	})
}

func (a *App) UnsuppressAlert(id string) error {
	if err := a.Alerts.Unsuppress(id); err != nil {
		return err
	}
	return a.AuditLog.Append(logs.AuditEntry{
		Action:   "alert.unsuppress",
		Target:   id,
		Operator: a.operator(),
	})
}

func (a *App) ListTemplates() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(a.ConfigDir, "templates"))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return names, nil
}

func (a *App) Backup(outputPath string) (string, error) {
	result, err := a.BackupDetailed(outputPath)
	if err != nil {
		return "", err
	}
	return result.OutputPath, nil
}

// BackupDetailed is Backup returning the whole result, including the SQLite
// databases configured outside the config directory (ExternalDatabases),
// which the operator should be told about.
func (a *App) BackupDetailed(outputPath string) (BackupResult, error) {
	return a.backupTo(outputPath, false)
}

// liveStores are the databases this App has open, for a consistent copy.
func (a *App) liveStores() map[store.Workload]*store.Store {
	return map[store.Workload]*store.Store{store.WorkloadState: a.StateDB, store.WorkloadMetrics: a.MetricsDB}
}

// Export returns the controller's config and server records, as `fleet
// config export` prints them. Secrets are left out: database DSN passwords
// are replaced by redactedSecret and pending enrollment tokens are dropped.
// Import keeps the importing controller's own values for both.
func (a *App) Export() (ConfigExport, error) {
	export, err := a.ExportWithSecrets()
	if err != nil {
		return ConfigExport{}, err
	}
	for i := range export.Servers {
		export.Servers[i] = export.Servers[i].WithoutEnrollSecret()
		export.Servers[i].EnrollSecretExpires = time.Time{}
	}
	export.Config.Database = redactDatabaseSecrets(export.Config.Database)
	return export, nil
}

// ExportWithSecrets is Export with the database passwords and the pending
// enrollment tokens left in, as `fleet config export --show-secrets` prints
// them: an export that another controller can import completely.
func (a *App) ExportWithSecrets() (ConfigExport, error) {
	// An export that silently left out a server would lose it on import.
	servers, err := a.ListServersStrict()
	if err != nil {
		return ConfigExport{}, err
	}
	return ConfigExport{Config: a.Config, Servers: servers}, nil
}

// redactedSecret replaces a secret in exported output.
const redactedSecret = "REDACTED"

// redactDatabaseSecrets returns db with the password of every DSN redacted.
func redactDatabaseSecrets(db store.DatabaseConfig) store.DatabaseConfig {
	db.Postgres.DSN = redactDSN(db.Postgres.DSN)
	db.MySQL.DSN = redactDSN(db.MySQL.DSN)
	db.MariaDB.DSN = redactDSN(db.MariaDB.DSN)
	return db
}

var dsnPasswordSetting = regexp.MustCompile(`(?i)\b(password|sslpassword|passwd|pwd)(\s*=\s*)('(?:[^'\\]|\\.)*'|[^\s;]*)`)

// redactDSN replaces the password in a database DSN with redactedSecret: in a
// URL ("postgres://user:pw@host/db"), in key=value settings ("host=h
// password=pw"), and in the Go MySQL form ("user:pw@tcp(host)/db"). A DSN
// without a password is returned as it is.
func redactDSN(dsn string) string {
	if dsn == "" {
		return ""
	}
	if strings.Contains(dsn, "://") {
		if u, err := url.Parse(dsn); err == nil {
			changed := false
			if _, has := u.User.Password(); has {
				u.User = url.UserPassword(u.User.Username(), redactedSecret)
				changed = true
			}
			q := u.Query()
			for key := range q {
				switch strings.ToLower(key) {
				case "password", "sslpassword", "passwd", "pwd":
					q.Set(key, redactedSecret)
					changed = true
				}
			}
			if !changed {
				return dsn
			}
			if len(q) > 0 {
				u.RawQuery = q.Encode()
			}
			return u.String()
		}
		// Unparseable: cut the user info out by hand.
		scheme, rest, _ := strings.Cut(dsn, "://")
		if at := strings.LastIndex(rest, "@"); at >= 0 {
			if colon := strings.Index(rest[:at], ":"); colon >= 0 {
				rest = rest[:colon+1] + redactedSecret + rest[at:]
			}
		}
		return scheme + "://" + dsnPasswordSetting.ReplaceAllString(rest, "${1}${2}"+redactedSecret)
	}
	if dsnPasswordSetting.MatchString(dsn) {
		return dsnPasswordSetting.ReplaceAllString(dsn, "${1}${2}"+redactedSecret)
	}
	// Go MySQL driver form: [user[:password]@][net[(addr)]]/dbname[?params].
	end := strings.LastIndex(dsn, "/")
	if end < 0 {
		end = len(dsn)
	}
	if at := strings.LastIndex(dsn[:end], "@"); at >= 0 {
		if colon := strings.Index(dsn[:at], ":"); colon >= 0 {
			return dsn[:colon+1] + redactedSecret + dsn[at:]
		}
	}
	return dsn
}

// importDSN is the DSN an import keeps: the imported one, unless it is an
// export's redacted copy of the DSN in use now, which is kept as it is. A
// redacted DSN for another database cannot be used and is refused.
func importDSN(imported, current, backend string) (string, error) {
	if !strings.Contains(imported, redactedSecret) || redactDSN(imported) != imported {
		return imported, nil
	}
	if imported == redactDSN(current) {
		return current, nil
	}
	return "", fmt.Errorf("import refused: the %s DSN in the export has its password redacted and names another database than the one in use; put the full DSN in the export file, or set it after the import with `fleet database shift`", backend)
}

func (a *App) Import(export ConfigExport) error {
	// Check every server record before writing anything, so a bad export is
	// refused as a whole instead of half-applied (config saved, then a
	// failure on the third server).
	seen := make(map[string]bool, len(export.Servers))
	for _, server := range export.Servers {
		if err := validateSafeName(server.Name); err != nil {
			return fmt.Errorf("import refused: server name: %w", err)
		}
		if seen[server.Name] {
			return fmt.Errorf("import refused: server %q appears twice", server.Name)
		}
		seen[server.Name] = true
		if err := validateServerTarget(server, nil); err != nil {
			return fmt.Errorf("import refused: server %q: %w", server.Name, err)
		}
	}
	imported := export.Config
	current := a.Config.Database
	var err error
	if imported.Database.Postgres.DSN, err = importDSN(imported.Database.Postgres.DSN, current.Postgres.DSN, "postgres"); err != nil {
		return err
	}
	if imported.Database.MySQL.DSN, err = importDSN(imported.Database.MySQL.DSN, current.MySQL.DSN, "mysql"); err != nil {
		return err
	}
	if imported.Database.MariaDB.DSN, err = importDSN(imported.Database.MariaDB.DSN, current.MariaDB.DSN, "mariadb"); err != nil {
		return err
	}
	// The crypto section names this controller's own key files, which an
	// export does not carry, and a key migration may have retired the key an
	// older export names: importing it could put the controller on a key no
	// agent accepts. It stays as it is on disk (see ModifyConfig).
	saved, err := ModifyConfig(a.ConfigDir, func(disk *Config) error {
		crypto := disk.Crypto
		*disk = imported
		disk.Crypto = crypto
		disk.ConfigDir = a.ConfigDir
		return nil
	})
	if err != nil {
		return err
	}
	if err := withAdvisoryFileLock(a.serverRecordsLockPath(), func() error {
		for _, server := range export.Servers {
			// An export carries no pending enrollment token; one pending
			// here stays.
			if existing, err := a.readServerRecord(server.Name); err == nil && server.EnrollSecret == "" {
				server.EnrollSecret, server.EnrollSecretExpires = existing.EnrollSecret, existing.EnrollSecretExpires
			}
			server.UpdatedAt = time.Now().UTC()
			if err := a.writeServerFile(server); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	a.Config = saved
	// Best-effort: the import is already applied; don't fail on audit log error.
	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   "config.import",
		Target:   a.ConfigDir,
		Operator: a.operator(),
	})
	return nil
}

func (a *App) AuditEntries() ([]logs.AuditEntry, error) {
	return a.AuditLog.ReadAll()
}

func (a *App) aggregatedLogs() *logs.ServiceStore {
	maxAge := logs.DefaultAggregatedLogMaxAge
	if a.Config.Runtime.AggregatedLogMaxAge != "" {
		if parsed, err := time.ParseDuration(a.Config.Runtime.AggregatedLogMaxAge); err == nil && parsed > 0 {
			maxAge = parsed
		}
	}
	return logs.NewServiceStore(
		a.Config.Runtime.AggregatedLogDir,
		a.Config.Runtime.AggregatedLogMaxSize,
		a.Config.Runtime.AggregatedLogMaxFiles,
		maxAge,
	)
}

func (a *App) trackedService(serverName, serviceName string) (ServerRecord, ServiceRecord, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return ServerRecord{}, ServiceRecord{}, err
	}
	for _, service := range server.Services {
		if service.Name == serviceName {
			return server, service, nil
		}
	}
	return ServerRecord{}, ServiceRecord{}, fmt.Errorf("service %q not found on %q", serviceName, serverName)
}

func applyFirewallInfo(server *ServerRecord, info proto.FirewallInfo) {
	server.Firewall.Enabled = info.Enabled
	server.Firewall.Rules = append([]string(nil), info.Rules...)
	server.OpenPorts = append([]int(nil), info.OpenPorts...)
	slices.Sort(server.OpenPorts)
}

func (a *App) callRPC(server ServerRecord, env proto.Envelope) (proto.Envelope, error) {
	return a.callRPCContext(context.Background(), server, env)
}

// lastSeenRefreshAge bounds how often a successful call rewrites a server's
// record just to refresh Observed.LastSeen: at most once per server per 30s,
// however busy the server is.
const lastSeenRefreshAge = 30 * time.Second

// callRPCContext performs one control RPC and, when the agent answered,
// refreshes the server's "last seen" (see noteServerSeen). Pooled and relayed
// calls never redial, so without this LastSeen froze at the last dial.
func (a *App) callRPCContext(ctx context.Context, server ServerRecord, env proto.Envelope) (proto.Envelope, error) {
	resp, err := a.callRPCContextRaw(ctx, server, env)
	if err == nil {
		a.noteServerSeen(server)
	}
	return resp, err
}

// noteServerSeen marks a server reachable and seen now, rewriting its record
// only when the stored LastSeen is older than lastSeenRefreshAge (or it is
// marked unreachable). It re-reads the record first so it never reverts fields
// that changed during the call (e.g. a redial's fresh hello).
func (a *App) noteServerSeen(server ServerRecord) {
	fresh := func(s ServerRecord) bool {
		return s.Observed.Reachable && time.Since(s.Observed.LastSeen) < lastSeenRefreshAge
	}
	if fresh(server) {
		return
	}
	_ = a.updateExistingServer(server.Name, func(current *ServerRecord) bool {
		if fresh(*current) {
			return false
		}
		current.Observed.Reachable = true
		current.Observed.LastSeen = time.Now().UTC()
		current.Observed.LastError = ""
		return true
	})
}

// noteServerUnreachable records a failed connection attempt on the server's
// current record (never on a stale copy, never bringing back a removed one).
// LastSeen stays: a failed attempt is no sighting.
func (a *App) noteServerUnreachable(name string, cause string) {
	_ = a.updateExistingServer(name, func(s *ServerRecord) bool {
		s.Observed.Reachable = false
		s.Observed.LastError = cause
		return true
	})
}

func (a *App) callRPCContextRaw(ctx context.Context, server ServerRecord, env proto.Envelope) (proto.Envelope, error) {
	if deadline, ok := ctx.Deadline(); ok {
		env.DeadlineUnixMilli = proto.DeadlineMillis(deadline)
	}
	// A record may say "per-server" or nothing instead of the mode in use.
	server.Mode = a.resolvedServerMode(server)
	switch server.Mode {
	case transport.ModeDirect:
		// With a daemon running, ride its warm pooled connection instead of
		// paying a full SSH setup in this process (see direct_relay.go). Every
		// policy check has already happened by the time a call gets here.
		if out, handled, err := a.tryDaemonDirectRelay(ctx, server, env); handled {
			return out, err
		}
		return a.callDirectPooledContext(ctx, server, env)
	case transport.ModeReverse:
		if a.ReverseRPCContext != nil {
			return a.ReverseRPCContext(ctx, server.Name, env)
		}
		if a.ReverseRPC != nil {
			return a.ReverseRPC(server.Name, env)
		}
		return a.callReverseControlContext(ctx, server.Name, env)
	default:
		return proto.Envelope{}, transport.NotSent(fmt.Errorf("transport mode %q is not implemented for live actions", server.Mode))
	}
}

// callDirectPooledContext runs one control RPC over a pooled SSH connection,
// dialing only when nothing reusable is cached.
func (a *App) callDirectPooledContext(ctx context.Context, server ServerRecord, env proto.Envelope) (proto.Envelope, error) {
	// Only a connection made for the target the record names now, with the
	// credentials in place now: one dialled before the server was re-pointed
	// (another address, port, user or key), or before the key or known_hosts
	// changed, is retired, not used.
	a.retireIdleOldCredentials(server)
	if l, ok := a.sessions.acquireTargetContext(ctx, server); ok {
		resendable := safeToResend(env.Action)
		// A request that must not run twice cannot be re-sent if the pooled
		// connection turns out to be dead, so check a connection that has
		// been quiet (an idle NAT mapping, a laptop sleep) before using it.
		// A failed probe sent nothing: discard the connection and dial.
		if !resendable && l.quiet > pooledProbeAfter {
			if err := l.session().Probe(ctx, pooledProbeTimeout); err != nil {
				if ctx.Err() != nil {
					l.release()
					return proto.Envelope{}, transport.NotSent(ctx.Err())
				}
				l.discard()
				return a.callDirectFreshContext(ctx, server, env)
			}
		}
		resp, err := l.session().Call(ctx, env)
		if err == nil || transport.SessionUsableAfterError(err) {
			l.release()
			return resp, err
		}
		l.discard()
		// The pooled connection failed. Sending the request again on a fresh
		// one is safe only if it never reached the agent, or if running it
		// twice changes nothing. Otherwise it may already have run (a dropped
		// connection while waiting for the reply), and a second send could
		// run a command, restart a service or change a firewall twice.
		if !transport.RequestNotSent(err) && !resendable {
			return proto.Envelope{}, fmt.Errorf("the connection to %s dropped after %s was sent, so it may have run; check before retrying: %w", server.Name, env.Action, err)
		}
		// The caller gave up; that is why the call failed, not the server.
		if ctxErr := ctx.Err(); ctxErr != nil {
			if errors.Is(err, ctxErr) {
				return proto.Envelope{}, err
			}
			return proto.Envelope{}, fmt.Errorf("%w: %w", ctxErr, err)
		}
	}
	return a.callDirectFreshContext(ctx, server, env)
}

// pooledProbeAfter is how long a pooled connection may sit unused before a
// request that must not run twice probes it first; pooledProbeTimeout bounds
// the probe. Variables so tests can shorten them.
var (
	pooledProbeAfter   = 10 * time.Second
	pooledProbeTimeout = 5 * time.Second
)

// callDirectFreshContext sends env on a newly dialled (or just published)
// pooled connection. A failure to connect means nothing was sent.
func (a *App) callDirectFreshContext(ctx context.Context, server ServerRecord, env proto.Envelope) (proto.Envelope, error) {
	l, err := a.dialPooledContext(ctx, server)
	if err != nil {
		return proto.Envelope{}, transport.NotSent(err)
	}
	resp, err := l.session().Call(ctx, env)
	if err != nil && !transport.SessionUsableAfterError(err) {
		l.discard()
		return proto.Envelope{}, err
	}
	l.release()
	return resp, err
}

// resendSafeActions only read state, so sending one again after a dropped
// connection cannot change anything twice.
var resendSafeActions = map[string]bool{
	"hello": true, "inventory": true, "service.list": true, "metrics.collect": true,
	"metrics.peek_queue": true, "log.read": true, "firewall.status": true, "port.list": true,
	proto.ActionFileList: true, proto.ActionFileStat: true, proto.ActionFileRead: true,
	proto.ActionFileProbe: true, proto.ActionFileTree: true, proto.ActionFileLook: true,
}

func safeToResend(action string) bool { return resendSafeActions[strings.ToLower(action)] }

// dialPooledContext establishes the pooled connection for a server, or borrows
// one that another caller established while this one was waiting.
func (a *App) dialPooledContext(ctx context.Context, server ServerRecord) (*lease, error) {
	dialing := a.sessions.dialLock(server.Name)
	if err := dialing.lock(ctx); err != nil {
		return nil, transport.NotSent(fmt.Errorf("waiting for another connection to %s to be set up: %w", server.Name, err))
	}
	defer dialing.unlock()

	// Re-check: whoever held the lock before us has just published a connection.
	if l, ok := a.sessions.acquireTargetContext(ctx, server); ok {
		return l, nil
	}
	// Connection setup (TCP, SSH handshake, channel open, hello) is bounded even
	// for a caller without a deadline: the dial lock is held across it, so a
	// peer that accepts TCP and then goes silent would otherwise stall every
	// caller queued behind it for this server.
	dialCtx := ctx
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		dialCtx, cancel = context.WithTimeout(ctx, pooledDialHelloTimeoutCap)
		defer cancel()
	}
	session, _, err := a.openDirectSessionContext(dialCtx, server, false)
	if err != nil {
		return nil, err
	}
	return a.sessions.adoptTarget(server, session), nil
}

// DisconnectPooledSessions closes every reused SSH connection without shutting
// the App down; the next call to a server redials. Useful when connections
// should not be held open across an idle period, and for tests that assert on an
// agent's connection lifecycle.
func (a *App) DisconnectPooledSessions() {
	if a == nil {
		return
	}
	a.sessions.disconnectAll()
}

// dropPooledSession discards any cached connection to a server. Call whenever
// the connection's identity or credentials change underneath us — a rotated key,
// a re-pinned host key, or a removed server — so the next call re-verifies from
// scratch instead of riding a connection authenticated with stale material.
func (a *App) dropPooledSession(serverName string) {
	if a == nil {
		return
	}
	a.sessions.evict(serverName)
}

// Operator is the identity audited actions are attributed to: the verified RBAC
// token (as "token:<name>") when one is in use, else the configured operator or
// the local user.
func (a *App) Operator() string { return a.operator() }

func (a *App) operator() string {
	return withAuditSource(a.operatorBase(), a.auditSource)
}

func (a *App) operatorBase() string {
	// A verified RBAC token sets actingOperator via SetActingOperator (the CLI
	// pre-run gate, AFTER it validates --token), so the audit log answers "which
	// token did what" (FL-030). This is a programmatic field, NOT an environment
	// variable: an attacker-settable env var must never be able to spoof the
	// audited operator.
	if a.actingOperator != "" {
		return a.actingOperator
	}
	if a.Config.Operator != "" {
		return a.Config.Operator
	}
	return localOperator()
}

// localOperator names the operating-system user this process runs as.
var localOperator = sync.OnceValue(func() string {
	name := ""
	if current, err := user.Current(); err == nil {
		name = current.Username
	}
	uid := os.Getuid()
	if uid < 0 || runtime.GOOS == "darwin" {
		// Windows and macOS always answer from the system.
		if name == "" {
			return "unknown"
		}
		return name
	}
	passwd, _ := os.ReadFile("/etc/passwd")
	return unixOperator(passwd, uid, name, os.Getenv("USER"))
})

// unixOperator is localOperator on other Unix systems. There a build without
// cgo, such as a release, reads only /etc/passwd, and for a user who is not in
// it os/user answers with $USER, which that user can set to anything. So a
// name that may come from there is not used; the numeric id is.
func unixOperator(passwd []byte, uid int, current, envUser string) string {
	id := strconv.Itoa(uid)
	for line := range strings.Lines(string(passwd)) {
		fields := strings.SplitN(strings.TrimSpace(line), ":", 4)
		if len(fields) == 4 && fields[2] == id && fields[0] != "" && !strings.HasPrefix(fields[0], "#") {
			return fields[0]
		}
	}
	if current != "" && current != envUser {
		return current
	}
	return "uid:" + id
}

func (a *App) serverPrivateKeyPath(server ServerRecord) string {
	if server.KeyPath != "" {
		return server.KeyPath
	}
	return filepath.Join(a.ConfigDir, "keys", a.Config.Crypto.PrimaryKey)
}

func (a *App) openDirectSessionContext(ctx context.Context, server ServerRecord, acceptNewHostKey bool) (*transport.Session, proto.HelloPayload, error) {
	return a.openDirectSessionWithKeysContext(ctx, server, a.serverPrivateKeyPath(server), a.serverFallbackKeyPaths(server), acceptNewHostKey)
}

// openDirectSessionWithKeyContext authenticates with exactly privateKeyPath and
// nothing else, which is what key rotation and migration need to prove that
// one particular key is accepted.
func (a *App) openDirectSessionWithKeyContext(ctx context.Context, server ServerRecord, privateKeyPath string, acceptNewHostKey bool) (*transport.Session, proto.HelloPayload, error) {
	return a.openDirectSessionWithKeysContext(ctx, server, privateKeyPath, nil, acceptNewHostKey)
}

func (a *App) openDirectSessionWithKeysContext(ctx context.Context, server ServerRecord, privateKeyPath string, fallbackKeyPaths []string, acceptNewHostKey bool) (*transport.Session, proto.HelloPayload, error) {
	session, hello, err := a.openDirectSessionDial(ctx, server, privateKeyPath, fallbackKeyPaths, directDialOptions{acceptNewHostKey: acceptNewHostKey})
	// Without a session, what the caller wanted to ask was not asked.
	return session, hello, transport.NotSent(err)
}

// directDialOptions controls how a direct dial treats the server's host key.
type directDialOptions struct {
	// acceptNewHostKey re-pins a host key that differs from the pinned one.
	acceptNewHostKey bool
	// expectedHostKey, when set with acceptNewHostKey, is the only SHA256
	// fingerprint a changed host key may be re-pinned to.
	expectedHostKey string
}

func (a *App) openDirectSessionDial(ctx context.Context, server ServerRecord, privateKeyPath string, fallbackKeyPaths []string, opts directDialOptions) (*transport.Session, proto.HelloPayload, error) {
	acceptNewHostKey := opts.acceptNewHostKey
	server.Mode = a.resolvedServerMode(server)
	if server.Mode != transport.ModeDirect {
		a.noteServerUnreachable(server.Name, fmt.Sprintf("mode %s is not implemented yet for live direct actions", server.Mode))
		return nil, proto.HelloPayload{}, fmt.Errorf("server %q is configured for %s mode; only direct mode is implemented right now", server.Name, server.Mode)
	}
	// Nothing is dialled for a caller that already gave up, and what follows
	// says nothing about the server once the caller cancels it.
	if err := ctx.Err(); err != nil {
		return nil, proto.HelloPayload{}, transport.NotSent(err)
	}
	noteUnreachable := func(err error) {
		if !errors.Is(ctx.Err(), context.Canceled) {
			a.noteServerUnreachable(server.Name, err.Error())
		}
	}

	target := transport.ServerTarget{
		Name:    server.Name,
		Address: server.Address,
		Port:    server.Port,
		Mode:    server.Mode,
		User:    server.User,
	}
	connector := transport.Connector{
		Mode:                 server.Mode,
		Username:             server.User,
		PrivateKeyPath:       privateKeyPath,
		ExtraPrivateKeyPaths: fallbackKeyPaths,
		KnownHostsPath:       a.Config.Crypto.KnownHostsPath,
		AcceptNewHostKey:     acceptNewHostKey,
		NetworkDialContext:   a.NetworkDialContext,
	}
	if acceptNewHostKey {
		connector.ExpectedHostKeyFingerprint = opts.expectedHostKey
	}

	session, err := connector.DialContext(ctx, target)
	if err != nil {
		noteUnreachable(err)
		return nil, proto.HelloPayload{}, err
	}

	// A host key pinned on first contact, or replaced on the operator's
	// say-so, changes what fleet trusts for this server: record it.
	if outcome := session.HostKeyOutcome; outcome == "pinned" || outcome == "replaced" {
		_ = a.AuditLog.Append(logs.AuditEntry{
			Action:   "server.host_key." + outcome,
			Target:   server.Name,
			Operator: a.operator(),
			Details:  fmt.Sprintf("address=%s port=%d host_key=%s", server.Address, server.Port, session.HostKeyFingerprint),
		})
	}

	hello, err := session.Hello(ctx, a.Config.InstanceID)
	if err != nil {
		_ = session.Close()
		noteUnreachable(err)
		return nil, proto.HelloPayload{}, err
	}

	server.Capabilities = hello.Capabilities
	server.Observed = ServerObservation{
		Reachable:          true,
		LastSeen:           time.Now().UTC(),
		LastError:          "",
		NodeName:           hello.NodeName,
		AgentVersion:       hello.AgentVersion,
		OS:                 hello.OS,
		System:             hello.System,
		Arch:               hello.Arch,
		Transport:          hello.Transport,
		FileRoot:           hello.FileRoot,
		HostKeyFingerprint: session.HostKeyFingerprint,
		KeyExchange:        session.KeyExchange,
	}
	observed, capabilities := server.Observed, server.Capabilities
	_ = a.updateExistingServer(server.Name, func(s *ServerRecord) bool {
		s.Capabilities = capabilities
		s.Observed = observed
		return true
	})

	// An older agent is updated on connect only by the daemon's agent
	// auto-sync: once per server per AgentAutoSyncInterval, under
	// updates.policy and the auto-sync switch (agentAutoUpdateGate), with the
	// canary gate of a sync run. Any other process (a CLI command, a probe,
	// a key rotation) leaves it to the daemon or the background helper's
	// hourly sync instead of starting an unbounded update of its own that
	// would die with the process.
	a.queueConnectedAgentSync(server.Name, hello.AgentVersion)

	return session, hello, nil
}

func mergeLiveServices(tracked []ServiceRecord, live []proto.ServiceInfo) []ServiceRecord {
	lookup := make(map[string]ServiceRecord, len(tracked))
	for _, record := range tracked {
		lookup[record.Name] = record
	}

	merged := make([]ServiceRecord, 0, len(live))
	now := time.Now().UTC()
	for _, service := range live {
		record := ServiceRecord{
			Name:        service.Name,
			LoadState:   service.LoadState,
			ActiveState: service.ActiveState,
			SubState:    service.SubState,
			Description: service.Description,
			ObservedAt:  now,
		}
		if trackedRecord, ok := lookup[service.Name]; ok {
			record.LogPath = trackedRecord.LogPath
			record.Critical = trackedRecord.Critical
			record.LastAction = trackedRecord.LastAction
		}
		merged = append(merged, record)
	}
	return merged
}

func upsertTrackedService(services []ServiceRecord, serviceName, action string, info proto.ServiceInfo) []ServiceRecord {
	now := time.Now().UTC()
	for i := range services {
		if services[i].Name == serviceName {
			services[i].LastAction = action
			services[i].LoadState = info.LoadState
			services[i].ActiveState = info.ActiveState
			services[i].SubState = info.SubState
			services[i].Description = info.Description
			services[i].ObservedAt = now
			return services
		}
	}
	return append(services, ServiceRecord{
		Name:        serviceName,
		LastAction:  action,
		LoadState:   info.LoadState,
		ActiveState: info.ActiveState,
		SubState:    info.SubState,
		Description: info.Description,
		ObservedAt:  now,
	})
}
