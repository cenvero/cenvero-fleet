// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/logs"
)

// TokenStore is a standalone JSON store of scoped RBAC tokens, persisted as a
// single document at <configDir>/tokens.json (0600). Like TagStore it is a
// read/modify/write store opened from a config dir and kept off *App so it does
// not require touching app.go.
//
// FL-030: this powers CONTROLLER-side enforcement only. A scoped token limits
// which commands and servers a controller invocation may touch. Agent-side
// enforcement (the agent validates the presented token per-RPC) is a future
// hardening (FL-030 server-side) and is intentionally out of scope here.
type TokenStore struct {
	path string
}

// withWriteLock serializes a token-store read/modify/write across controller
// processes. The advisory lock is owned by an open descriptor, so the kernel
// releases it if a writer exits or is killed. Readers remain lock-free because
// write() publishes with an atomic rename: they observe either the old complete
// document or the new one. Acquisition errors and timeouts fail closed without
// calling fn.
func (s *TokenStore) withWriteLock(fn func() error) error {
	return withAdvisoryFileLock(s.path+".lock", fn)
}

// Token is a scoped credential. The ID is the bearer secret: anyone holding it
// can act within the token's scope, so it is generated from crypto/rand and is
// shown to the operator exactly once at creation time.
//
// SECURITY: the bearer ID is NEVER persisted in cleartext. At rest the store
// keeps only Hash (a SHA-256 of the id) and Prefix (the first 8 chars of the id,
// for `token list` display); a presented --token is hashed and looked up by
// Hash. ID is populated in memory only at creation time (and is empty for tokens
// loaded from disk), so the full secret is shown exactly once.
type Token struct {
	ID            string   `json:"id,omitempty"`     // bearer secret; in-memory only, never written
	Hash          string   `json:"hash,omitempty"`   // SHA-256(id) hex; the at-rest key
	Prefix        string   `json:"prefix,omitempty"` // first 8 chars of id, for display
	Name          string   `json:"name"`
	Servers       []string `json:"servers,omitempty"`
	Groups        []string `json:"groups,omitempty"`
	AllowCommands []string `json:"allow_commands,omitempty"`
	DenyCommands  []string `json:"deny_commands,omitempty"`
	// AllowSecrets is the per-token secret allowlist (FL-004 privesc fix). A
	// SCOPED token may reference a stored secret (via `exec --secret VAR=@name`,
	// or any future `secret get`/`reveal`) ONLY for names listed here; a scoped
	// token with an empty AllowSecrets is denied ALL secret access. An UNSCOPED
	// admin-equivalent token (Token.IsScoped() == false) is unrestricted, for
	// back-compat. Populated by `token create --allow-secret <name>` (repeatable).
	AllowSecrets       []string  `json:"allow_secrets,omitempty"`
	ReadOnlyDefault    bool      `json:"read_only_default,omitempty"`
	DestructiveAllowed bool      `json:"destructive_allowed,omitempty"`
	Created            time.Time `json:"created"`
	// Expires is when the token stops working; zero is never.
	Expires time.Time `json:"expires,omitzero"`
	// Kind says who holds it: "person", "script" or "agent". It is only shown,
	// nothing is decided by it.
	Kind string `json:"kind,omitempty"`
}

// TokenKinds are the values Kind can have besides "".
var TokenKinds = []string{"person", "script", "agent"}

// TokenExpiredError refuses a token whose time is over.
type TokenExpiredError struct{ Expired time.Time }

func (e *TokenExpiredError) Error() string {
	return "this token expired on " + e.Expired.Local().Format("2 January 2006 at 15:04")
}

// TokenRefusal is what whoever presented a token is told when Get refused it.
func TokenRefusal(err error) string {
	var expired *TokenExpiredError
	if errors.As(err, &expired) {
		return "denied: " + expired.Error()
	}
	return "denied: unknown or revoked token"
}

// ErrTokenUnknown: there is no such token, or not any more.
var ErrTokenUnknown = errors.New("token not found")

// TokenOver reports whether Get has refused a token for good, and not because the
// tokens could not be read.
func TokenOver(err error) bool {
	var expired *TokenExpiredError
	return errors.Is(err, ErrTokenUnknown) || errors.As(err, &expired)
}

// expired returns an error once the token's time is over.
func (t Token) expired(now time.Time) error {
	if t.Expires.IsZero() || now.Before(t.Expires) {
		return nil
	}
	return &TokenExpiredError{Expired: t.Expires}
}

// tokensDocument is the on-disk JSON shape: token HASH -> token. The map key is
// the SHA-256 hash of the bearer id (NOT the id itself), so the cleartext secret
// never touches disk.
type tokensDocument struct {
	Tokens map[string]Token `json:"tokens"`
}

// hashTokenID returns the hex SHA-256 of a bearer token id. This is the at-rest
// key and the value looked up when a --token is presented.
func hashTokenID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

// tokenIDPrefix returns the first 8 chars of an id (or the whole id when
// shorter) for non-secret display in `token list` / `token revoke`.
func tokenIDPrefix(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}

// NewTokenStore opens (without reading) a token store rooted at configDir. If
// configDir is empty the default config dir is used.
func NewTokenStore(configDir string) *TokenStore {
	if configDir == "" {
		configDir = DefaultConfigDir("")
	}
	return &TokenStore{path: TokensPath(configDir)}
}

// TokensPath returns the on-disk location of the tokens document for a config dir.
func TokensPath(configDir string) string {
	return filepath.Join(configDir, "tokens.json")
}

func (s *TokenStore) read() (tokensDocument, error) {
	doc := tokensDocument{Tokens: map[string]Token{}}
	data, err := fsx.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return doc, nil
		}
		return doc, fmt.Errorf("read tokens: %w", err)
	}
	if len(data) == 0 {
		return doc, nil
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return doc, fmt.Errorf("decode tokens: %w", err)
	}
	if doc.Tokens == nil {
		doc.Tokens = map[string]Token{}
	}
	return doc, nil
}

func (s *TokenStore) write(doc tokensDocument) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("encode tokens: %w", err)
	}
	// Atomic write: temp file in the same dir -> chmod 0600 -> rename.
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".tokens-*.json")
	if err != nil {
		return fmt.Errorf("write tokens: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write tokens: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write tokens: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write tokens: %w", err)
	}
	if err := fsx.Replace(tmpPath, s.path); err != nil {
		return fmt.Errorf("write tokens: %w", err)
	}
	return nil
}

// newTokenID returns a 32-hex-char (16 random byte) credential.
func newTokenID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate token id: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// Create persists a new token. ID, Hash, Prefix and Created are filled in by the
// store; any caller-supplied values for those fields are ignored. Only the Hash
// and Prefix are written to disk — the cleartext ID never is. The returned token
// carries the in-memory ID so the caller can show the bearer secret exactly once.
// tokenNamePattern restricts token names to a safe label charset — the name
// flows into audit attribution (the acting-operator field), so it must carry no
// shell or control characters. Validated at Create time, not only at use. It
// is the same pattern the CLI checks a token's name against on every use
// (validateTokenName in internal/cli/root.go), so a name Create accepts can
// also be used: a leading '.', '_' or '-' was accepted here and then refused
// on every invocation (FND-0175).
// Single spaces inside a name are fine, as in "Build assistant".
var tokenNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*( [A-Za-z0-9._-]+)*$`)

// ValidateTokenName reports whether name is a safe token label.
func ValidateTokenName(name string) error {
	if len(name) > 64 || !tokenNamePattern.MatchString(name) {
		return fmt.Errorf("token name %q must be 1-64 chars of letters, digits, '.', '_', '-' or single spaces, starting with a letter or digit", name)
	}
	return nil
}

func (s *TokenStore) Create(t Token) (Token, error) {
	if err := ValidateTokenName(t.Name); err != nil {
		return Token{}, err
	}
	if err := validateDenyCommands(t.DenyCommands); err != nil {
		return Token{}, err
	}
	if t.Kind != "" && !slices.Contains(TokenKinds, t.Kind) {
		return Token{}, fmt.Errorf("the kind of a token is one of %s, not %q", strings.Join(TokenKinds, ", "), t.Kind)
	}
	if t.Expires = t.Expires.UTC(); !t.Expires.IsZero() && t.expired(time.Now()) != nil {
		return Token{}, errors.New("the token would have expired already: its end must be in the future")
	}
	id, err := newTokenID()
	if err != nil {
		return Token{}, err
	}
	t.ID = id
	t.Hash = hashTokenID(id)
	t.Prefix = tokenIDPrefix(id)
	t.Created = time.Now().UTC()

	var result Token
	err = s.withWriteLock(func() error {
		doc, readErr := s.read()
		if readErr != nil {
			return readErr
		}
		if _, exists := doc.Tokens[t.Hash]; exists {
			// Astronomically unlikely with 128 bits of entropy, but be explicit.
			return fmt.Errorf("token id collision; please retry")
		}
		// The audit log names the acting token as "token:<name>", so two
		// tokens sharing a name could not be told apart there (FND-0179).
		// Tokens created before this check may still share a name; they keep
		// working and RevokeRef refuses an ambiguous name.
		for _, existing := range doc.Tokens {
			if existing.Name == t.Name {
				ref := existing.Prefix
				if ref == "" {
					ref = existing.Name
				}
				return fmt.Errorf("a token named %q already exists; token names must be unique so the audit log can tell tokens apart: pick another name, or revoke the old token first (fleet token revoke %s)", t.Name, ref)
			}
		}
		// Persist WITHOUT the cleartext id: the on-disk record keeps only Hash+Prefix.
		stored := t
		stored.ID = ""
		doc.Tokens[t.Hash] = stored
		if writeErr := s.write(doc); writeErr != nil {
			return writeErr
		}
		result = t
		return nil
	})
	if err != nil {
		return Token{}, err
	}
	return result, nil
}

// AuditDetails says for the audit log what a new token may do: never its value.
func (t Token) AuditDetails() string {
	details := fmt.Sprintf("id=%s… scoped=%t destructive=%t", t.Prefix, t.IsScoped(), t.DestructiveAllowed)
	if !t.Expires.IsZero() {
		details += " expires=" + t.Expires.Format(time.RFC3339)
	}
	return details
}

// validateDenyCommands refuses a deny entry that is not a top-level command
// name. Authorize compares deny entries with the top-level command exactly, so
// an entry like "Exec", "file rm" or a typo would deny nothing while `token
// list` still showed it: a deny list that fails open. An allow-list typo fails
// closed, so allow entries are left as they are.
func validateDenyCommands(entries []string) error {
	known := topLevelCommandNames()
	for _, entry := range entries {
		name := strings.TrimSpace(entry)
		if known[name] {
			continue
		}
		if fields := strings.Fields(name); len(fields) > 1 && known[fields[0]] {
			return fmt.Errorf("deny entry %q names a subcommand; deny entries are whole top-level commands, so deny %q to refuse every %q subcommand", entry, fields[0], fields[0])
		}
		if lower := strings.ToLower(name); lower != name && known[lower] {
			return fmt.Errorf("deny entry %q is not a fleet command; command names are lower case: %q", entry, lower)
		}
		return fmt.Errorf("deny entry %q is not a fleet command, so it would deny nothing", entry)
	}
	return nil
}

// topLevelCommandNames is the set of top-level command names the mutation
// classifier knows, which is every runnable command's first word.
func topLevelCommandNames() map[string]bool {
	names := map[string]bool{"tag": true} // classified by ClassifyCommandMutation itself
	for path := range commandMutationClassifications {
		if fields := strings.Fields(path); len(fields) > 0 {
			names[fields[0]] = true
		}
	}
	return names
}

// IsTopLevelCommand reports whether name is a fleet command a token can allow or
// deny.
func IsTopLevelCommand(name string) bool { return topLevelCommandNames()[name] }

// List returns all tokens sorted by creation time (oldest first). The cleartext
// bearer id is never stored, so listed tokens carry no secret ID; for display
// convenience the (non-secret) 8-char Prefix is surfaced in the ID field so
// existing prefix-rendering callers keep working. Use Token.Prefix directly when
// the distinction matters.
func (s *TokenStore) List() ([]Token, error) {
	doc, err := s.read()
	if err != nil {
		return nil, err
	}
	out := make([]Token, 0, len(doc.Tokens))
	for _, t := range doc.Tokens {
		// Surface the prefix as the display id; the real secret is gone from disk.
		t.ID = t.Prefix
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Created.Equal(out[j].Created) {
			return out[i].Hash < out[j].Hash
		}
		return out[i].Created.Before(out[j].Created)
	})
	return out, nil
}

// Get returns the token whose bearer id is the given value, or an error if it
// does not exist (i.e. unknown or revoked). The id is hashed and looked up by
// hash, since the cleartext id is never stored. The returned token does NOT
// carry the cleartext ID (only Hash/Prefix), so callers must not rely on it. A
// token whose time is over comes with a *TokenExpiredError.
func (s *TokenStore) Get(id string) (Token, error) {
	doc, err := s.read()
	if err != nil {
		return Token{}, err
	}
	t, ok := doc.Tokens[hashTokenID(id)]
	if !ok {
		return Token{}, ErrTokenUnknown
	}
	return t, t.expired(time.Now())
}

// byHash returns the token with this at-rest id; ok is false when it was
// revoked.
func (s *TokenStore) byHash(hash string) (t Token, ok bool, err error) {
	doc, err := s.read()
	if err != nil {
		return Token{}, false, err
	}
	t, ok = doc.Tokens[hash]
	return t, ok, nil
}

// Revoke deletes the token whose bearer id is the given value. The id is hashed
// and removed by hash. Revoking an unknown token is an error so the operator
// gets clear feedback.
func (s *TokenStore) Revoke(id string) error {
	return s.withWriteLock(func() error {
		doc, err := s.read()
		if err != nil {
			return err
		}
		hash := hashTokenID(id)
		if _, ok := doc.Tokens[hash]; !ok {
			return fmt.Errorf("token not found")
		}
		delete(doc.Tokens, hash)
		return s.write(doc)
	})
}

// RevokeRef deletes the token that ref names, and returns it. The bearer
// secret is shown once, at creation, and never stored, so a token whose
// secret was not kept could otherwise only be removed by editing tokens.json
// (FND-0174). ref may be:
//
//   - the bearer secret itself;
//   - the token's at-rest id (the 64-hex SHA-256 of the secret);
//   - the 8-character id prefix `token list` shows (a trailing "…" is
//     ignored); or
//   - the token's name.
//
// A prefix or name that more than one token shares is refused, naming how
// many match, so a revoke never removes a token the operator did not mean.
func (s *TokenStore) RevokeRef(ref string) (Token, error) {
	ref = strings.TrimSpace(ref)
	ref = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(ref, "…"), "..."))
	if ref == "" {
		return Token{}, fmt.Errorf("say which token to revoke: its id (the prefix `fleet token list` shows), its name, or its secret")
	}
	var revoked Token
	err := s.withWriteLock(func() error {
		doc, err := s.read()
		if err != nil {
			return err
		}
		key, err := tokenKeyForRef(doc, ref)
		if err != nil {
			return err
		}
		revoked = doc.Tokens[key]
		delete(doc.Tokens, key)
		return s.write(doc)
	})
	if err != nil {
		return Token{}, err
	}
	revoked.ID = ""
	return revoked, nil
}

// tokenKeyForRef finds the one stored token ref names (see RevokeRef).
func tokenKeyForRef(doc tokensDocument, ref string) (string, error) {
	if _, ok := doc.Tokens[hashTokenID(ref)]; ok {
		return hashTokenID(ref), nil // the bearer secret
	}
	if _, ok := doc.Tokens[strings.ToLower(ref)]; ok && len(ref) == sha256.Size*2 {
		return strings.ToLower(ref), nil // the at-rest id
	}
	var matches []string
	for key, t := range doc.Tokens {
		byPrefix := len(t.Prefix) >= 8 && len(ref) == len(t.Prefix) && strings.EqualFold(t.Prefix, ref)
		if byPrefix || (t.Name != "" && t.Name == ref) {
			matches = append(matches, key)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("token not found")
	case 1:
		return matches[0], nil
	}
	return "", fmt.Errorf("%d tokens match %q (by id prefix or name); revoke the one you mean by its id prefix from `fleet token list`, or by its secret", len(matches), ref)
}

// readCommands is the set of top-level command names that only read controller
// or fleet state and never mutate a managed server. Used by Authorize when a
// token sets ReadOnlyDefault: anything outside this set is denied unless it is
// explicitly listed in AllowCommands.
var readCommands = map[string]bool{
	"status":    true,
	"list":      true,
	"show":      true,
	"inventory": true,
	"logs":      true,
	"journal":   true,
	"health":    true,
	"top":       true,
	"alerts":    true,
	"drift":     true,
	"config":    true, // `config show/get/...` are read; mutating subs are classified destructive
	// NOTE: `tag` is intentionally NOT a read command: `tag set` is a WRITE. A
	// read-only token that legitimately needs `tag list` must allow it explicitly
	// via AllowCommands. `tag set` is additionally classified destructive.
	"port":    true, // `port list` is read; `port open/close` are classified destructive
	"version": true,
	"report":  true,
}

// IsReadCommand reports whether a top-level command is in the read-only set.
func IsReadCommand(topCommand string) bool {
	return readCommands[topCommand]
}

// commandMutationClassifications is the exhaustive security classification for
// every runnable Cobra command. Keys are full paths below `fleet`; true means
// the leaf can change controller, server, local filesystem, process, or external
// state and therefore requires a token's destructive permission. Keeping reads
// explicit as false is intentional: a future leaf is UNKNOWN rather than
// silently inheriting read access. CLI tests walk the live command tree and fail
// whenever a runnable command is added without an entry here.
var commandMutationClassifications = map[string]bool{
	"fleet": false,

	"console": true, "console status": false, "console open": true, "console stop": true, "console serve": true,
	"app": false, "app connect": true, "app status": false, "app setup": true,
	"init": true, "status": false, "errors": false, "start": true, "stop": true, "daemon": true,
	"dashboard": true, "files": true, "filemanager": true, "filemanager ui": true,

	"server add": true, "server list": false, "server show": false, "server metrics": false,
	"server remove": true, "server reconnect": true, "server mode": true,
	"server bootstrap": true, "server enroll-token": true,

	"service list": false, "service add": true, "service start": true,
	"service stop": true, "service restart": true, "service logs": false,

	"file list": false, "file upload": true, "file download": true,
	"file stat": false, "file cat": false, "file tail": false, "file view": false, "file edit": true,
	"file diff": false, "file copy": true, "file move": true, "file compress": true,
	"file extract": true, "file mkdir": true, "file rm": true, "file mv": true,
	"file ui": true, "file defaults show": false, "file defaults set": true,

	"sync": true, "logs": false, "exec": true, "ssh": true, "tunnel": true,
	"port list": false, "port open": true, "port close": true,
	"firewall status": false, "firewall enable": true, "firewall disable": true, "firewall add": true,
	"alerts": false, "alerts ack": true, "alerts suppress": true, "alerts unsuppress": true,
	"database show": false, "database shift": true,
	"config show": false, "config edit": true, "config set": true, "config validate": false,
	"config backup": true, "config restore": true, "config export": false,
	"config import": true, "config agent-port": true,
	"template list": false, "template apply": true,
	"key rotate": true, "key migrate": true, "key fingerprint": false, "key export-pub": false, "key audit": false,
	"update check": false, "update apply": true, "update rollback": true, "update channel": true,
	"sync-agent": true, "sync-agent auto": true, "backup": true, "backup schedule": true, "recover": true, "adjust-init": true,
	"self-uninstall": true, "report": false, "version": false,

	"context": false, "ai": false,
	"automation set": true, "automation get": false, "automation list": false, "automation rm": true,
	"shell-init": true, "autocomplete": false, "autocomplete install": true,
	"token create": true, "token list": false, "token revoke": true,
	"secret set": true, "secret list": false, "secret rotate": true, "secret rm": true,
	"inventory": false, "journal": false, "top": false, "cp": true,
	"svc status": false, "svc restart": true, "svc start": true, "svc stop": true,
	"svc enable": true, "svc disable": true,
	"notify add": true, "notify list": false, "notify rm": true, "notify test": true,
	"cron add": true, "cron list": false, "cron rm": true,
	"drift": false, "drift capture": true,
	"policy set": true, "policy show": false,
	"agent version": false, "agent update": true,
	"run": true, "guard": true, "confirm": true, "revert": true,
	"doctor": false, "job run": true, "job status": false, "job wait": false,
	"job logs": false, "jobs": false,
	// The background helper: `helper status` only reads; `helper restart` and
	// the hidden `__helper` itself are controller management.
	"helper status": false, "helper restart": true, "__helper": true,
	"cmd-policy set": true, "cmd-policy show": false,
	"health":    false,
	"fw status": false, "fw allow": true, "fw enable": true,
	"playbook": false, "playbook check": false, "playbook new": true, "playbook list": false, "playbook runs": false,
	"playbook show": false, "playbook cancel": true,
	"ansible": false, "ansible run": true, "ansible cancel": true, "ansible install": true, "ansible uninstall": true,
	"ansible add": true, "ansible remove": true,
	"ansible doctor": false, "ansible list": false, "ansible runs": false, "ansible show": false, "ansible inventory": false,
	"approvals": false, "approvals list": false, "approvals reject": true, "approve": true,
	"audit verify": false, "audit reseal": true,
	"skill list": false, "skill claude": true, "skill codex": true, "skill agents": true,
	// Cobra adds these when the command runs: `help`, the `completion <shell>`
	// script generators, and `__complete`, which the shell calls on every TAB.
	// All three only print.
	"help": false, "__complete": false,
	"completion bash": false, "completion zsh": false, "completion fish": false, "completion powershell": false,
}

// ClassifyCommandMutation returns whether a full runnable command path is
// mutating and whether that path has been explicitly classified. Unknown paths
// return known=false and must be denied by callers (never treated as reads).
// `tag` is the sole argument-sensitive leaf: listing is a read, while any
// key=value positional changes group membership and is mutating.
func ClassifyCommandMutation(commandPath string, args []string) (mutating bool, known bool) {
	commandPath = strings.Join(strings.Fields(strings.TrimSpace(commandPath)), " ")
	if commandPath == "tag" {
		for _, arg := range args {
			if strings.Contains(arg, "=") {
				return true, true
			}
		}
		return false, true
	}
	mutating, known = commandMutationClassifications[commandPath]
	return mutating, known
}

// destructiveCommands documents the legacy topCommand/subcommand compatibility
// classification used by IsDestructiveCommand. New enforcement uses the full
// leaf-path classifier above. A token without DestructiveAllowed cannot
// run any of these. The list is intentionally conservative and explicit:
//
//	server    remove                     tears down/forgets a managed server
//	file      rm                         deletes a remote file/dir
//	key       (any mutating sub)         rotates/regenerates controller keys
//	firewall  enable/disable             changes live firewall state (lock-out risk)
//	fw        enable/disable             safe-firewall variant of the same
//	guard     (any)                      arms/triggers the dead-man guard
//	revert    (any)                      reverts servers to a prior state
//	tag       set                        rewrites server tags (group membership)
//	config    (any mutating sub)         edits controller/server config
//	port      open/close                 changes live exposed-port state
//	cron      add/rm                     schedules/removes remote jobs
//	cmd-policy set                       rewrites the command policy
//	secret    set/rotate/rm              mutates stored secrets
//	policy    set                        rewrites policy
//	svc       restart/stop/disable/      changes live systemd unit state
//	          enable/start
//	sync      (any)                      live-mirrors and DELETES files on a target
//	bootstrap (any)                      installs/configures an agent on a host
//	template  apply                      applies a template (mutates the server)
//	update    apply/rollback             changes the installed controller binary
//	agent     update                     pushes a new agent binary to servers
//
// Notes:
//   - drift is read-only (it reports divergence; it does not change anything),
//     so it is NOT destructive.
//   - exec cannot be classified from here (we can't see what the remote command
//     does), so exec is treated as DESTRUCTIVE: commandMutationClassifications
//     marks it (and ssh, guard, cron add, job run) mutating, and a scoped token
//     needs DestructiveAllowed to run it. Operators narrow it further with
//     DenyCommands/AllowCommands and the server set.
//   - sync and bootstrap are FLAT commands (no cobra subcommand, so the resolved
//     sub is always ""); they are marked whole-command destructive via "*".
//   - cron exposes only add/list/rm (no edit/enable/disable subcommands), so the
//     add/rm pair already covers every mutating cron sub; list is read-only.
//   - `update check` and `agent version` are read-only and intentionally omitted,
//     so only the mutating subs (apply/rollback, update) are gated.
//
// A subcommand value of "*" means the whole top-level command is destructive.
// For "key", every mutating sub is destructive; only the read sub
// "fingerprint" is exempted via keyReadSubs below.
var destructiveCommands = map[string]map[string]bool{
	"server": {"remove": true},
	// All data-modifying file subcommands are destructive — not just delete:
	// move/rename can overwrite or remove, extract overwrites, and upload/compress
	// write to the server.
	"file": {"rm": true, "mv": true, "move": true, "extract": true, "compress": true, "upload": true},
	// Both enable AND disable change live firewall state. `disable` is a lock-out /
	// exposure vector (it drops the firewall), so it must be gated just like enable.
	"firewall": {"enable": true, "disable": true},
	"fw":       {"enable": true, "disable": true},
	"guard":    {"*": true},
	"revert":   {"*": true},
	// NOTE: `tag` is special-cased in IsDestructiveCommand (it is a flat command
	// with key=value positionals, not a sub), so it is intentionally not listed
	// here.
	"port":       {"open": true, "close": true},
	"cron":       {"add": true, "rm": true},
	"cmd-policy": {"set": true},
	"secret":     {"set": true, "rotate": true, "rm": true},
	"policy":     {"set": true},
	// svc control mutates live systemd state and must clear the --destructive
	// gate; only `svc status` (read) is exempt by omission.
	"svc": {"restart": true, "stop": true, "disable": true, "enable": true, "start": true},
	// sync and bootstrap are flat commands (resolved sub is always ""): sync live-
	// mirrors a directory and DELETES extra files on the target by default;
	// bootstrap installs and configures an agent on a host. Both clearly mutate a
	// managed server, so the whole command is destructive.
	"sync":      {"*": true},
	"bootstrap": {"*": true},
	// template apply mutates the target server; `template list` (read) is exempt.
	"template": {"apply": true},
	// update apply/rollback swap the installed controller binary; `update check`
	// (read) is exempt.
	"update": {"apply": true, "rollback": true},
	// `agent update` pushes a new agent binary to servers; `agent version` (read)
	// is exempt.
	"agent": {"update": true},
}

// keyReadSubs are the read-only subcommands of `key`. Every other `key`
// subcommand (rotate, regenerate, etc.) mutates controller keys and is
// destructive. A bare `key` (no sub) is treated as read (it prints help/list).
var keyReadSubs = map[string]bool{
	"fingerprint": true,
	"list":        true,
	"show":        true,
	"export":      true,
}

// configReadSubs are the read-only subcommands of `config`. Every other
// `config` subcommand (set/edit/import/...) mutates config and is destructive.
// A bare `config` (no sub) is treated as read.
var configReadSubs = map[string]bool{
	"show":     true,
	"get":      true,
	"list":     true,
	"validate": true,
	"diff":     true,
}

// IsDestructiveCommand reports whether the given top-level command plus its
// resolved subcommand (sub, from topLevelCommand) is destructive per the
// documented destructiveCommands table.
//
// IMPORTANT: by the time controller-side enforcement runs, cobra has already
// consumed the subcommand token, so the leaf command's positional args do NOT
// contain the subcommand. Callers MUST pass the real subcommand in sub (from
// topLevelCommand), not args[0]. args is accepted for future use and is not
// relied on for classification.
func IsDestructiveCommand(topCommand, sub string, args []string) bool {
	topCommand = strings.TrimSpace(topCommand)
	sub = strings.TrimSpace(sub)

	path := topCommand
	if sub != "" {
		path += " " + sub
	}
	if mutating, known := ClassifyCommandMutation(path, args); known {
		return mutating
	}

	// `key`: any mutating subcommand is destructive (read subs exempted).
	if topCommand == "key" {
		return sub != "" && !keyReadSubs[sub]
	}
	// `config`: any mutating subcommand is destructive (read subs exempted).
	if topCommand == "config" {
		return sub != "" && !configReadSubs[sub]
	}
	// `tag` is a FLAT command (no cobra subcommand, so sub is always ""):
	// `tag <server> key=value...` WRITES tags (destructive) while `tag` and
	// `tag <server>` only READ. Classify by the presence of a key=value arg.
	if topCommand == "tag" {
		for _, a := range args {
			if strings.Contains(a, "=") {
				return true
			}
		}
		return false
	}

	subs, ok := destructiveCommands[topCommand]
	if !ok {
		return false
	}
	if subs["*"] {
		return true
	}
	return sub != "" && subs[sub]
}

// stringInSlice reports whether want is present in list (case-sensitive).
func stringInSlice(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// resolvedServers expands a token's explicit Servers plus any Groups (tag
// filter expressions resolved against allServerNames via the TagStore) into a
// de-duplicated set of server names the token may target.
func (t Token) resolvedServers(allServerNames []string, tags *TagStore) (map[string]bool, error) {
	set := map[string]bool{}
	for _, s := range t.Servers {
		s = strings.TrimSpace(s)
		if s != "" {
			set[s] = true
		}
	}
	if len(t.Groups) > 0 {
		if tags == nil {
			return nil, fmt.Errorf("token references groups but no tag store is available")
		}
		for _, expr := range t.Groups {
			expr = strings.TrimSpace(expr)
			if expr == "" {
				continue
			}
			matched, err := tags.ServersMatching(expr, allServerNames)
			if err != nil {
				return nil, fmt.Errorf("resolve group %q: %w", expr, err)
			}
			for _, name := range matched {
				set[name] = true
			}
		}
	}
	return set, nil
}

// scopesAnyServer reports whether the token restricts the set of servers it can
// touch (either explicit servers or groups). When false, the token is not
// server-scoped and may target any server (subject to the command checks).
func (t Token) scopesAnyServer() bool {
	return len(t.Servers) > 0 || len(t.Groups) > 0
}

// IsScoped reports whether the token carries ANY constraint at all: a server
// scope (Servers/Groups), a command allow/deny list, or read-only/destructive
// flags. A token with no constraints whatsoever is the admin-equivalent
// credential; everything else is "scoped" and is denied sensitive local-store
// mutations (secrets/policy/cmd-policy/token) by the controller (FL-030).
func (t Token) IsScoped() bool {
	return t.scopesAnyServer() ||
		len(t.AllowCommands) > 0 ||
		len(t.DenyCommands) > 0 ||
		len(t.AllowSecrets) > 0 ||
		t.ReadOnlyDefault ||
		t.DestructiveAllowed
}

// AuthorizeSecret enforces the per-token secret allowlist (FL-004 privesc fix).
// It returns nil when the token may read the named secret, or a clear
// "denied: ..." error otherwise. An UNSCOPED admin-equivalent token (no
// constraints whatsoever) is unrestricted for back-compat; a SCOPED token may
// read ONLY secrets listed in its AllowSecrets, so a scoped token with an empty
// AllowSecrets is denied EVERY secret. This is the single chokepoint wired into
// the exec `--secret` resolution path (and any future `secret get`/`reveal`).
func AuthorizeSecret(t Token, name string) error {
	name = strings.TrimSpace(name)
	// Unscoped admin-equivalent token: unrestricted (back-compat).
	if !t.IsScoped() {
		return nil
	}
	if stringInSlice(t.AllowSecrets, name) {
		return nil
	}
	return fmt.Errorf("denied: secret %q is not in this token's allowed-secrets list", name)
}

// Authorize enforces a scoped token against a single controller invocation. It
// returns a clear "denied: ..." error when the invocation is out of scope, or
// nil when allowed. Checks, in order:
//
//  1. command allow-list: when AllowCommands is non-empty, topCommand must be in it;
//  2. command deny-list: topCommand must not be in DenyCommands;
//  3. read-only default: when ReadOnlyDefault, a non-read command (or a
//     mutating leaf of a read command, such as `port open`) is denied unless
//     explicitly allowed via AllowCommands;
//  4. destructive: when isDestructive and not DestructiveAllowed, deny;
//  5. server scope: when the token is server-scoped and a server is targeted,
//     targetServer must be in the token's resolved server set (Servers + Groups).
//
// targetServer may be empty for commands that don't target a specific server;
// the server-scope check is skipped in that case. Help (bare `fleet`, `fleet
// help`) passes every check but the deny list.
func Authorize(t Token, topCommand, targetServer string, isDestructive bool, allServerNames []string, tags *TagStore) error {
	topCommand = strings.TrimSpace(topCommand)

	// 2. Explicit deny always wins, even over an allow-list entry.
	if stringInSlice(t.DenyCommands, topCommand) {
		return fmt.Errorf("denied: command %q is in this token's deny list", topCommand)
	}

	// Help (bare `fleet` and `fleet help`) only describes the CLI and touches no
	// server, so no allow list or read-only default refuses it.
	if helpCommands[topCommand] && !isDestructive && strings.TrimSpace(targetServer) == "" {
		return nil
	}

	// 1. Allow-list: when set, the command must be present.
	explicitlyAllowed := stringInSlice(t.AllowCommands, topCommand)
	if len(t.AllowCommands) > 0 && !explicitlyAllowed {
		return fmt.Errorf("denied: command %q is not in this token's allow list", topCommand)
	}

	// 3. Read-only default: deny non-read commands unless explicitly allowed.
	// readCommands lists top-level names, and some of them (port, drift,
	// config, alerts) have mutating leaves: the leaf's own classification
	// (isDestructive) decides for those, so `port open` is not a read.
	if t.ReadOnlyDefault && !explicitlyAllowed && (!IsReadCommand(topCommand) || isDestructive) {
		return fmt.Errorf("denied: token is read-only by default; command %q is not a read command and is not explicitly allowed", topCommand)
	}

	// 4. Destructive operations require DestructiveAllowed for constrained
	// credentials. A token with no constraints is explicitly admin-equivalent and
	// retains full behavior for backwards compatibility.
	if isDestructive && t.IsScoped() && !t.DestructiveAllowed {
		return fmt.Errorf("denied: command %q is destructive and this token does not allow destructive operations", topCommand)
	}

	// 5. Server scope: only enforced when the token is server-scoped AND the
	// invocation targets a specific server.
	if t.scopesAnyServer() && strings.TrimSpace(targetServer) != "" {
		set, err := t.resolvedServers(allServerNames, tags)
		if err != nil {
			return fmt.Errorf("denied: %w", err)
		}
		if !set[targetServer] {
			return fmt.Errorf("denied: server %q is not in this token's scope", targetServer)
		}
	}

	return nil
}

// helpCommands are the top-level names that only print help: bare `fleet`
// (the root, whose top-level name is "fleet") and `fleet help`.
var helpCommands = map[string]bool{"fleet": true, "help": true}

// serverRebindingCommands add or forget a server record, which decides which
// host a server name stands for.
var serverRebindingCommands = map[string]bool{"server add": true, "server remove": true}

// AuthorizeServerRebinding refuses a server-scoped token the commands that add
// or remove server records. A server scope is a set of names, and nothing ties
// a name to a host: a token allowed to remove `web-01` and add it back with
// another server's address would then reach that server (the controller key
// works on every agent) under an in-scope name. commandPath is the full leaf
// path ("server add"). Tokens without a server scope are not affected.
func AuthorizeServerRebinding(t Token, commandPath string) error {
	commandPath = strings.Join(strings.Fields(commandPath), " ")
	if t.scopesAnyServer() && serverRebindingCommands[commandPath] {
		return fmt.Errorf("denied: a server-scoped token cannot run %q: adding or removing a server decides which host a server name points at, which a server scope cannot vet; use a token without --servers/--group", commandPath)
	}
	return nil
}

// ServerInScope reports whether the token may act on the named server. A token
// without a server scope may act on any server.
func (t Token) ServerInScope(name string, tags *TagStore) (bool, error) {
	if !t.scopesAnyServer() {
		return true, nil
	}
	set, err := t.resolvedServers([]string{name}, tags)
	if err != nil {
		return false, err
	}
	return set[name], nil
}

// pinnedGlobalFlags are the flags a wrapper, a sudo rule or the web console
// fixes ahead of the command. pflag lets the last copy of a flag win, so a
// later --config-dir or --token would override the pinned one.
var pinnedGlobalFlags = map[string]bool{"config-dir": true, "token": true}

// MisplacedPinnedFlag finds the first --config-dir or --token in args that
// could override a pinned one: a second copy, or one that does not come before
// the command name. With allowLeading false (args that all follow the command
// name, as the web console's do) every copy counts. It returns the flag
// ("--token") and whether it was a repeat, or "" when args are fine.
//
// lookup says whether a flag of the command is known and takes a value, so the
// scan follows pflag: a value-taking flag written without "=" consumes the next
// argument even when that is "--", so such a "--" does not end the flags. When
// lookup is nil the scan never treats "--" as the end of the flags; when it
// does not know a flag, a "--" right after that flag does not end them either.
func MisplacedPinnedFlag(args []string, allowLeading bool, lookup func(name string, shorthand bool) (known, takesValue bool)) (flag string, repeated bool) {
	leading := allowLeading
	seen := map[string]bool{}
	mayBeValue := false // the argument may be the value of an unknown flag before it
	for i := 0; i < len(args); i++ {
		a := args[i]
		prevUnknown := mayBeValue
		mayBeValue = false
		if a == "--" {
			if lookup != nil && !prevUnknown {
				return "", false // the end of the flags: the rest is positional
			}
			continue
		}
		if len(a) < 2 || a[0] != '-' {
			leading = false // the command name, or a positional after it
			continue
		}
		if strings.HasPrefix(a, "--") {
			name, _, hasValue := strings.Cut(a[2:], "=")
			if pinnedGlobalFlags[name] {
				if !leading {
					return "--" + name, false
				}
				if seen[name] {
					return "--" + name, true
				}
				seen[name] = true
				if !hasValue {
					i++ // its value
				}
				continue
			}
			if hasValue || lookup == nil {
				continue
			}
			known, takesValue := lookup(name, false)
			switch {
			case !known:
				mayBeValue = true
			case takesValue:
				i++ // its value, whatever it looks like
			}
			continue
		}
		if lookup == nil {
			continue
		}
		// A shorthand cluster (-abc): pflag reads flags until one takes a
		// value, which is the rest of the cluster, or the next argument when
		// the cluster ends there.
		for j := 1; j < len(a); j++ {
			known, takesValue := lookup(a[j:j+1], true)
			if !known {
				mayBeValue = j == len(a)-1
				break
			}
			if takesValue {
				if j == len(a)-1 {
					i++
				}
				break
			}
		}
	}
	return "", false
}

// AuditDeniedAccess records a denied RBAC authorization attempt to the controller
// audit log so refused access is observable, not silent. Best-effort.
func AuditDeniedAccess(configDir, operator, detail string) {
	log := logs.NewAuditLog(filepath.Join(configDir, "logs", "_audit.log"))
	_ = log.Append(logs.AuditEntry{
		Action:   "rbac.denied",
		Target:   "controller",
		Operator: operator,
		Details:  detail,
	})
}
