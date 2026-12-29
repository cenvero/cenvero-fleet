// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/transport"
)

// Approval status values. A staged request is pending until an operator
// approves or rejects it, or until its TTL elapses (expired). `fleet approve`
// then runs the approved command and records its outcome: executed (exit 0) or
// failed (non-zero exit, blocked, or not runnable). An approval left in
// approved status was approved but its run never recorded an outcome (e.g. the
// approving process was killed).
const (
	ApprovalPending  = "pending"
	ApprovalApproved = "approved"
	ApprovalRejected = "rejected"
	ApprovalExpired  = "expired"
	ApprovalExecuted = "executed"
	ApprovalFailed   = "failed"
)

// DefaultApprovalTTL is used by Stage when the caller passes a non-positive ttl.
const DefaultApprovalTTL = time.Hour

// Approval is a single staged command awaiting an approve/reject decision.
// It is persisted to <configDir>/approvals.json as part of a JSON array.
type Approval struct {
	ID        string    `json:"id"`
	Server    string    `json:"server"`
	Command   string    `json:"command"`
	Status    string    `json:"status"`
	Requested time.Time `json:"requested"`
	Expires   time.Time `json:"expires"`

	// Additive fields (older binaries ignore them). Exec holds the exec options
	// the command was staged with; the rest record who asked, the decision and
	// the run.
	RequestedBy string        `json:"requested_by,omitempty"`
	Exec        *ApprovalExec `json:"exec,omitempty"`
	ApprovedAt  *time.Time    `json:"approved_at,omitempty"`
	ExecutedAt  *time.Time    `json:"executed_at,omitempty"`
	ExitCode    *int          `json:"exit_code,omitempty"`
	Error       string        `json:"error,omitempty"`

	// RequestedToken is the at-rest id (a hash, not the secret) of the token
	// the request was made with, and Target where the server name led at that
	// moment. Both are checked again before the command runs. ApprovedBy is
	// who released it.
	RequestedToken string `json:"requested_token,omitempty"`
	Target         string `json:"target,omitempty"`
	ApprovedBy     string `json:"approved_by,omitempty"`

	// Ansible is set on the request for an Ansible run, which has no single
	// server: Server is then ApprovalAnsibleServer and Command a description.
	Ansible *ApprovalRun `json:"ansible,omitempty"`
	// Playbook is the same for a run of one of Fleet's own playbooks, with
	// ApprovalPlaybookServer.
	Playbook *ApprovalRun `json:"playbook,omitempty"`
}

// ApprovalPlaybookServer is ApprovalAnsibleServer for Fleet's own playbooks.
const ApprovalPlaybookServer = "(playbook)"

// ApprovalAnsibleServer stands in for the server of an Ansible run's approval.
// It is not a valid server name, so an older fleet, which would take the
// request for a command, refuses to run it.
const ApprovalAnsibleServer = "(ansible)"

// ApprovalAnsible is an ApprovalRun of Ansible.
type ApprovalAnsible = ApprovalRun

// ApprovalRun is the run of a playbook an approval is for.
type ApprovalRun struct {
	RunID    string `json:"run_id"`
	Playbook string `json:"playbook"`
	// Title is what one of Fleet's own playbooks calls itself.
	Title string `json:"title,omitempty"`
	// Digest is the SHA-256 of the playbook's folder, or of one of Fleet's own
	// playbooks, the files it names and the tags of its servers; only that is
	// approved.
	Digest string `json:"digest"`
	// Targets maps the run's servers to where their names led when the run was
	// requested; see ApprovalTarget.
	Targets map[string]string `json:"targets"`
	Check   bool              `json:"check"`
	Options []string          `json:"options,omitempty"` // for display
	// Shown is what else decides what one of Fleet's own playbooks does, in
	// words.
	Shown []ApprovalDetail `json:"shown,omitempty"`
	// Request is what internal/ansible or internal/playbook runs once it is
	// approved.
	Request json.RawMessage `json:"request"`
}

// ApprovalDetail is one thing about a request, in words.
type ApprovalDetail struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// ApprovalOrigin says who staged a request and what the server name stood for.
type ApprovalOrigin struct {
	Operator  string // audit label of the requester
	TokenHash string // Token.Hash of the token used, "" without one
	Target    string // ApprovalTarget of the server
}

// ApprovalTarget describes where a server record leads, to notice that a name
// was given to another machine between the request and the approval.
func ApprovalTarget(server ServerRecord) string {
	if server.Mode != transport.ModeDirect {
		return string(server.Mode)
	}
	return string(server.Mode) + " " + net.JoinHostPort(server.Address, strconv.Itoa(cmp.Or(server.Port, 2222)))
}

// RequestStillValid reports why a staged request must not run any more: the
// token it was made with was revoked, or its server name now leads elsewhere.
// server is the record that name has now. Requests staged before fleet
// recorded these have nothing to check.
func (a Approval) RequestStillValid(tokens *TokenStore, server ServerRecord) error {
	if err := a.tokenStillValid(tokens); err != nil {
		return err
	}
	if now := ApprovalTarget(server); a.Target != "" && a.Target != now {
		return fmt.Errorf("server %q was %s when it was staged and is %s now", a.Server, a.Target, now)
	}
	return nil
}

func (a Approval) tokenStillValid(tokens *TokenStore) error {
	if a.RequestedToken == "" {
		return nil
	}
	token, active, err := tokens.byHash(a.RequestedToken)
	if err != nil {
		return fmt.Errorf("check the token that staged it: %w", err)
	}
	if !active {
		return errors.New("the token that staged it has been revoked")
	}
	if token.expired(time.Now()) != nil {
		return errors.New("the token that staged it has expired")
	}
	return nil
}

// PlaybookRun returns the run this approval is for, of either kind, or nil.
func (a Approval) PlaybookRun() *ApprovalRun { return cmp.Or(a.Ansible, a.Playbook) }

// RunStillValid is RequestStillValid for the run of a playbook, whose servers
// get looks up. It also says when the approval is not for a run.
func (a Approval) RunStillValid(tokens *TokenStore, get func(string) (ServerRecord, error)) error {
	run := a.PlaybookRun()
	if run == nil || len(run.Targets) == 0 {
		return errors.New("the request does not say which run it is for")
	}
	if err := a.tokenStillValid(tokens); err != nil {
		return err
	}
	for name, target := range run.Targets {
		server, err := get(name)
		if err != nil {
			return err
		}
		if now := ApprovalTarget(server); target != now {
			return fmt.Errorf("server %q was %s when it was staged and is %s now", name, target, now)
		}
	}
	return nil
}

// ApprovalExec records the `fleet exec` options a command was staged with, so
// `fleet approve` runs it exactly as it was requested. Secrets are stored only
// as VAR=@name references to the secret store — a literal secret value is never
// written to approvals.json (exec refuses --require-approval with one).
type ApprovalExec struct {
	Timeout        string   `json:"timeout,omitempty"`
	Retry          int      `json:"retry,omitempty"`
	Backoff        string   `json:"backoff,omitempty"`
	Guard          bool     `json:"guard,omitempty"`
	GuardWarn      bool     `json:"guard_warn,omitempty"`
	Confirm        bool     `json:"confirm,omitempty"`
	OnFail         string   `json:"on_fail,omitempty"`
	IdempotencyKey string   `json:"idempotency_key,omitempty"`
	Secrets        []string `json:"secrets,omitempty"`
	// Shell, Login and Env (NAME=VALUE) say how the command runs.
	Shell string   `json:"shell,omitempty"`
	Login bool     `json:"login,omitempty"`
	Env   []string `json:"env,omitempty"`
	// Script is the text of the script to run, as it was when the request was
	// staged, and ScriptArgs its arguments. The approval's Command then only
	// names it.
	Script     string   `json:"script,omitempty"`
	ScriptArgs []string `json:"script_args,omitempty"`
}

// Expired reports whether a still-pending approval has passed its expiry at the
// given moment. Already-decided approvals (approved/rejected/expired) are never
// re-classified.
func (a Approval) Expired(now time.Time) bool {
	return a.Status == ApprovalPending && !a.Expires.IsZero() && !now.Before(a.Expires)
}

// ApprovalStore is a small standalone JSON-backed store for staged command
// approvals. Read/modify/write operations are serialized by a cross-process
// advisory lock, while write publishes the document with an atomic rename.
type ApprovalStore struct {
	path string
	// now is injected so tests can control time; defaults to time.Now.
	now func() time.Time
	// entropy is injected so crypto/rand failures can be propagated and tested.
	entropy io.Reader
}

func (s *ApprovalStore) withWriteLock(fn func() error) error {
	return withAdvisoryFileLock(s.path+".lock", fn)
}

// NewApprovalStore opens (without reading) an approval store rooted at
// configDir. If configDir is empty the default config dir is used.
func NewApprovalStore(configDir string) *ApprovalStore {
	if configDir == "" {
		configDir = DefaultConfigDir("")
	}
	path := ApprovalsPath(configDir)
	return &ApprovalStore{path: path, now: time.Now, entropy: rand.Reader}
}

// ValidateApprovalServer reports whether server is a plain server name that is
// safe to stage and to pass on to `fleet exec` (letters, digits, '.', '_', '-';
// never starting with '-').
func ValidateApprovalServer(server string) error {
	if err := validateSafeName(server); err != nil {
		return fmt.Errorf("invalid server name for an approval: %w", err)
	}
	return nil
}

// ApprovalsPath returns the on-disk location of the approvals document.
func ApprovalsPath(configDir string) string {
	return filepath.Join(configDir, "approvals.json")
}

func (s *ApprovalStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *ApprovalStore) read() ([]Approval, error) {
	data, err := fsx.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read approvals: %w", err)
	}
	if len(data) == 0 {
		return nil, nil
	}
	var approvals []Approval
	if err := json.Unmarshal(data, &approvals); err != nil {
		return nil, fmt.Errorf("decode approvals: %w", err)
	}
	s.mergeExtras(approvals)
	return approvals, nil
}

// approvalExtras is the part of an Approval that fleet versions before the
// approval-run feature do not know. Those binaries rewrite approvals.json from
// their own struct (e.g. `approvals reject`) and silently drop unknown fields,
// which would make a later `fleet approve` run the command without its staged
// --timeout/--on-fail/secrets. The extras are therefore also kept in a sidecar
// (approvals-extra.json, which older binaries never touch) keyed by approval
// id, and merged back into any approval that lost them.
type approvalExtras struct {
	RequestedBy string        `json:"requested_by,omitempty"`
	Exec        *ApprovalExec `json:"exec,omitempty"`
	ApprovedAt  *time.Time    `json:"approved_at,omitempty"`
	ExecutedAt  *time.Time    `json:"executed_at,omitempty"`
	ExitCode    *int          `json:"exit_code,omitempty"`
	Error       string        `json:"error,omitempty"`

	RequestedToken string `json:"requested_token,omitempty"`
	Target         string `json:"target,omitempty"`
	ApprovedBy     string `json:"approved_by,omitempty"`

	Ansible  *ApprovalRun `json:"ansible,omitempty"`
	Playbook *ApprovalRun `json:"playbook,omitempty"`
}

func (e approvalExtras) empty() bool { return e == approvalExtras{} }

func (s *ApprovalStore) extrasPath() string {
	return strings.TrimSuffix(s.path, ".json") + "-extra.json"
}

// mergeExtras restores extras an older binary dropped. A missing or unreadable
// sidecar only means there is nothing to restore.
func (s *ApprovalStore) mergeExtras(approvals []Approval) {
	data, err := fsx.ReadFile(s.extrasPath())
	if err != nil || len(data) == 0 {
		return
	}
	var extras map[string]approvalExtras
	if json.Unmarshal(data, &extras) != nil {
		return
	}
	for i := range approvals {
		e, ok := extras[approvals[i].ID]
		if !ok {
			continue
		}
		a := &approvals[i]
		if a.RequestedBy == "" {
			a.RequestedBy = e.RequestedBy
		}
		if a.Exec == nil {
			a.Exec = e.Exec
		}
		if a.ApprovedAt == nil {
			a.ApprovedAt = e.ApprovedAt
		}
		if a.ExecutedAt == nil {
			a.ExecutedAt = e.ExecutedAt
		}
		if a.ExitCode == nil {
			a.ExitCode = e.ExitCode
		}
		a.Error = cmp.Or(a.Error, e.Error)
		a.RequestedToken = cmp.Or(a.RequestedToken, e.RequestedToken)
		a.Target = cmp.Or(a.Target, e.Target)
		a.ApprovedBy = cmp.Or(a.ApprovedBy, e.ApprovedBy)
		a.Ansible = cmp.Or(a.Ansible, e.Ansible)
		a.Playbook = cmp.Or(a.Playbook, e.Playbook)
	}
}

func (s *ApprovalStore) write(approvals []Approval) error {
	if approvals == nil {
		approvals = []Approval{}
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	extras := make(map[string]approvalExtras)
	for _, a := range approvals {
		e := approvalExtras{RequestedBy: a.RequestedBy, Exec: a.Exec, ApprovedAt: a.ApprovedAt,
			ExecutedAt: a.ExecutedAt, ExitCode: a.ExitCode, Error: a.Error,
			RequestedToken: a.RequestedToken, Target: a.Target, ApprovedBy: a.ApprovedBy, Ansible: a.Ansible, Playbook: a.Playbook}
		if !e.empty() {
			extras[a.ID] = e
		}
	}
	extraData, err := json.MarshalIndent(extras, "", "  ")
	if err != nil {
		return fmt.Errorf("encode approvals: %w", err)
	}
	// The sidecar first: the main file never references extras that were not
	// persisted.
	if err := writeFileAtomic(s.extrasPath(), ".approvals-extra-*.json", extraData); err != nil {
		return err
	}
	data, err := json.MarshalIndent(approvals, "", "  ")
	if err != nil {
		return fmt.Errorf("encode approvals: %w", err)
	}
	return writeFileAtomic(s.path, ".approvals-*.json", data)
}

// writeFileAtomic replaces path with data: temp file in the same dir -> chmod
// 0600 -> fsync -> rename.
func writeFileAtomic(path, pattern string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if n, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	} else if n != len(data) {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", filepath.Base(path), io.ErrShortWrite)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := fsx.Replace(tmpPath, path); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	return nil
}

// markExpired flips any pending-but-past-expiry approvals to expired in place
// and reports whether anything changed.
func markExpired(approvals []Approval, now time.Time) bool {
	changed := false
	for i := range approvals {
		if approvals[i].Expired(now) {
			approvals[i].Status = ApprovalExpired
			changed = true
		}
	}
	return changed
}

// newApprovalID returns a random 16-character hex id for an approval.
func newApprovalID(entropy io.Reader) (string, error) {
	if entropy == nil {
		entropy = rand.Reader
	}
	var b [8]byte
	if _, err := io.ReadFull(entropy, b[:]); err != nil {
		return "", fmt.Errorf("generate approval id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// Stage records a new pending approval for running command on server, expiring
// after ttl, and returns its generated id. A non-positive ttl uses
// DefaultApprovalTTL. Expired approvals are pruned to expired-status on the way.
func (s *ApprovalStore) Stage(server, command string, ttl time.Duration) (string, error) {
	return s.StageExec(server, command, ttl, nil, "")
}

// StageExec is Stage that also records the exec options (exec may be nil) the
// command must run with once approved, and who requested it.
func (s *ApprovalStore) StageExec(server, command string, ttl time.Duration, exec *ApprovalExec, requestedBy string) (string, error) {
	return s.StageRequest(server, command, ttl, exec, ApprovalOrigin{Operator: requestedBy})
}

// StageRequest is StageExec that also records what RequestStillValid checks
// when the request is approved.
func (s *ApprovalStore) StageRequest(server, command string, ttl time.Duration, exec *ApprovalExec, origin ApprovalOrigin) (string, error) {
	if strings.TrimSpace(server) == "" {
		return "", fmt.Errorf("server name is required")
	}
	// The server is later handed to `fleet exec` as an argument; a value that
	// is not a plain server name (e.g. "--all") must never be staged.
	if err := ValidateApprovalServer(server); err != nil {
		return "", err
	}
	if strings.TrimSpace(command) == "" {
		return "", fmt.Errorf("command is required")
	}
	return s.stage(Approval{Server: server, Command: command, Exec: exec, Target: origin.Target}, ttl, origin)
}

// StageAnsible records a new pending approval for an Ansible run.
func (s *ApprovalStore) StageAnsible(run ApprovalRun, ttl time.Duration, origin ApprovalOrigin) (string, error) {
	command := "ansible-playbook " + run.Playbook
	if run.Check {
		command += " --check"
	}
	return s.stage(Approval{Server: ApprovalAnsibleServer, Command: command, Ansible: &run}, ttl, origin)
}

// StagePlaybook is StageAnsible for one of Fleet's own playbooks.
func (s *ApprovalStore) StagePlaybook(run ApprovalRun, ttl time.Duration, origin ApprovalOrigin) (string, error) {
	command := "fleet run " + run.Playbook
	if run.Check {
		command += " --trial"
	}
	return s.stage(Approval{Server: ApprovalPlaybookServer, Command: command, Playbook: &run}, ttl, origin)
}

// MaxApprovalText bounds what a request is made of besides a script, in bytes.
// Whoever decides about it is shown all of that, never a part.
const MaxApprovalText = 128 << 10

// ErrApprovalTooLong: nobody could look through the request.
var ErrApprovalTooLong = fmt.Errorf("the request cannot be approved: its command, options, variables and inputs have more than %d KiB of text, which nobody could look through; put the text into a file that the command or the playbook uses", MaxApprovalText>>10)

// textSize is how much there is to read, besides a script.
func (a Approval) textSize() int {
	texts := []string{a.Command}
	if e := a.Exec; e != nil {
		texts = append(append(append(append(texts, e.OnFail, e.Shell, e.IdempotencyKey), e.Env...), e.ScriptArgs...), e.Secrets...)
	}
	if run := a.PlaybookRun(); run != nil {
		texts = append(texts, run.Options...)
		for _, d := range run.Shown {
			texts = append(texts, d.Label, d.Value)
		}
	}
	n := 0
	for _, text := range texts {
		n += len(text)
	}
	return n
}

// stage adds approval, with an id and its times filled in, as a pending one.
func (s *ApprovalStore) stage(approval Approval, ttl time.Duration, origin ApprovalOrigin) (string, error) {
	if ttl <= 0 {
		ttl = DefaultApprovalTTL
	}
	if approval.textSize() > MaxApprovalText {
		return "", ErrApprovalTooLong
	}
	err := s.withWriteLock(func() error {
		id, err := newApprovalID(s.entropy)
		if err != nil {
			return err
		}
		approvals, err := s.read()
		if err != nil {
			return err
		}
		now := s.clock()
		markExpired(approvals, now)
		approval.ID, approval.Status = id, ApprovalPending
		approval.Requested, approval.Expires = now.UTC(), now.UTC().Add(ttl)
		approval.RequestedBy, approval.RequestedToken = strings.TrimSpace(origin.Operator), origin.TokenHash
		return s.write(append(approvals, approval))
	})
	if err != nil {
		return "", err
	}
	return approval.ID, nil
}

// decide transitions a pending approval identified by id into status. It
// returns an error if the id is unknown or the approval is not pending (already
// approved, rejected, or expired).
func (s *ApprovalStore) decide(id, status, by string) (Approval, error) {
	var result Approval
	err := s.withWriteLock(func() error {
		approvals, err := s.read()
		if err != nil {
			return err
		}
		now := s.clock()
		// markExpired may flip pending->expired records as a side effect. Those
		// changes must be persisted even when this call ultimately returns an error.
		expiredChanged := markExpired(approvals, now)
		persistOnError := func(retErr error) error {
			if expiredChanged {
				if writeErr := s.write(approvals); writeErr != nil {
					return writeErr
				}
			}
			return retErr
		}
		idx := -1
		for i := range approvals {
			if approvals[i].ID == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			return persistOnError(fmt.Errorf("approval %q not found", id))
		}
		if approvals[idx].Status != ApprovalPending {
			return persistOnError(fmt.Errorf("approval %q is %s, not pending", id, approvals[idx].Status))
		}
		approvals[idx].Status = status
		if status == ApprovalApproved {
			at := now.UTC()
			approvals[idx].ApprovedAt = &at
			approvals[idx].ApprovedBy = by
		}
		if err := s.write(approvals); err != nil {
			return err
		}
		result = approvals[idx]
		return nil
	})
	return result, err
}

// RecordResult stores the outcome of running an approved command: executed for
// a clean exit 0, failed otherwise (runErr set, or a non-zero exitCode). Only an
// approval in approved status can take a result, so each approval runs — and is
// recorded — at most once.
func (s *ApprovalStore) RecordResult(id string, exitCode int, runErr error) (Approval, error) {
	var result Approval
	err := s.withWriteLock(func() error {
		approvals, err := s.read()
		if err != nil {
			return err
		}
		idx := -1
		for i := range approvals {
			if approvals[i].ID == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			return fmt.Errorf("approval %q not found", id)
		}
		if approvals[idx].Status != ApprovalApproved {
			return fmt.Errorf("approval %q is %s, not approved", id, approvals[idx].Status)
		}
		at := s.clock().UTC()
		code := exitCode
		approvals[idx].ExecutedAt = &at
		approvals[idx].ExitCode = &code
		approvals[idx].Status = ApprovalExecuted
		if runErr != nil || exitCode != 0 {
			approvals[idx].Status = ApprovalFailed
		}
		if runErr != nil {
			approvals[idx].Error = runErr.Error()
		}
		if err := s.write(approvals); err != nil {
			return err
		}
		result = approvals[idx]
		return nil
	})
	return result, err
}

// Approve marks a pending approval approved and returns the updated record.
func (s *ApprovalStore) Approve(id string) (Approval, error) {
	return s.ApproveBy(id, "")
}

// ApproveBy is Approve that also records who approved it.
func (s *ApprovalStore) ApproveBy(id, operator string) (Approval, error) {
	return s.decide(id, ApprovalApproved, strings.TrimSpace(operator))
}

// Reject marks a pending approval rejected and returns the updated record.
func (s *ApprovalStore) Reject(id string) (Approval, error) {
	return s.decide(id, ApprovalRejected, "")
}

// Get returns the approval with the given id. Pending-but-expired approvals are
// reported with status expired (and persisted so the on-disk state matches).
func (s *ApprovalStore) Get(id string) (Approval, error) {
	var result Approval
	err := s.withWriteLock(func() error {
		approvals, err := s.read()
		if err != nil {
			return err
		}
		if markExpired(approvals, s.clock()) {
			if err := s.write(approvals); err != nil {
				return err
			}
		}
		for _, approval := range approvals {
			if approval.ID == id {
				result = approval
				return nil
			}
		}
		return fmt.Errorf("approval %q not found", id)
	})
	return result, err
}

// List returns all approvals, newest request first, after flipping any expired
// pending requests to expired status (persisted so on-disk state matches).
func (s *ApprovalStore) List() ([]Approval, error) {
	var result []Approval
	err := s.withWriteLock(func() error {
		approvals, err := s.read()
		if err != nil {
			return err
		}
		if markExpired(approvals, s.clock()) {
			if err := s.write(approvals); err != nil {
				return err
			}
		}
		sort.SliceStable(approvals, func(i, j int) bool {
			return approvals[i].Requested.After(approvals[j].Requested)
		})
		result = approvals
		return nil
	})
	return result, err
}

// PruneExpired flips pending-but-past-expiry approvals to expired status and
// persists if anything changed. It returns the number of approvals expired.
func (s *ApprovalStore) PruneExpired() (int, error) {
	count := 0
	err := s.withWriteLock(func() error {
		approvals, err := s.read()
		if err != nil {
			return err
		}
		now := s.clock()
		for i := range approvals {
			if approvals[i].Expired(now) {
				approvals[i].Status = ApprovalExpired
				count++
			}
		}
		if count > 0 {
			return s.write(approvals)
		}
		return nil
	})
	return count, err
}
