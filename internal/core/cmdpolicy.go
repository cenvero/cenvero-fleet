// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/cenvero/fleet/internal/fsx"
)

// CmdPolicyStore holds the dangerous-command policy: a list of deny patterns
// (commands matching these are blocked outright) and a list of confirm patterns
// (commands matching these require explicit operator confirmation). It is
// persisted as a single JSON document at <configDir>/cmd-policy.json (0600).
//
// This is intentionally a SEPARATE file from policy.json (used by the
// output-redaction RedactStore) so the two policies never clobber each other.
//
// Patterns use simple substring + glob matching (see matchPattern): a pattern
// with no '*' or '?' metacharacters matches when it appears anywhere in the
// command (substring); a pattern containing '*'/'?' is treated as an UNANCHORED
// glob that matches when it occurs anywhere in the command (substring-glob),
// consistent with the plain-substring behaviour. This matters for a DENY list:
// a dangerous fragment must block the command wherever it appears, not only when
// it spans the whole command line. Matching is case-sensitive. Spacing and shell
// quoting do not matter: `rm  -rf "/"`, `'rm' -rf /` and `sh -c 'rm -rf /'` all
// match "rm -rf /". Examples:
//
//	rm -rf /        substring: blocks any command containing "rm -rf /"
//	mkfs            substring: blocks any command containing "mkfs"
//	rm -rf /*       glob: blocks "cd /tmp && rm -rf /etc", "rm -rf /var", etc.
//	of=/dev/sd*     glob: blocks "dd if=/dev/zero of=/dev/sda", "sudo dd of=/dev/sdb1 bs=1M", etc.
//
// The policy is a guard rail against mistakes, not a security boundary: it
// sees only the command's text, so a command written to get past it (other
// flag spellings or order such as `rm -fr /`, variables, command substitution,
// a script uploaded and run, a value passed in the environment) is not caught.
// A pattern is a fragment of text, so "dd of=/dev/sd*" needs "of=" right after
// "dd " and does not match "dd if=/dev/zero of=/dev/sda"; deny the fragment
// that matters ("of=/dev/sd*") instead.
//
// The store is a read/modify/write store opened from a config dir and kept off
// *App so it does not require touching app.go. CheckCommandPolicy is how a
// command is held to it.
type CmdPolicyStore struct {
	path string

	mu      sync.RWMutex
	deny    []string
	confirm []string
}

// cmdPolicyDocument is the on-disk JSON shape.
type cmdPolicyDocument struct {
	DenyPatterns    []string `json:"deny_patterns"`
	ConfirmPatterns []string `json:"confirm_patterns"`
}

// NewCmdPolicyStore opens and loads a command-policy store rooted at configDir.
// If configDir is empty the default config dir is used. A missing policy file
// yields an empty store (no error). A file that is empty, not JSON or has none
// of the policy's keys yields an error, so a crash, a typo or a truncated copy
// never silently means "no command policy".
func NewCmdPolicyStore(configDir string) (*CmdPolicyStore, error) {
	if configDir == "" {
		configDir = DefaultConfigDir("")
	}
	s := &CmdPolicyStore{path: CmdPolicyPath(configDir)}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// CmdPolicyPath returns the on-disk location of the command-policy document for
// a config dir. It is deliberately distinct from PolicyPath (policy.json).
func CmdPolicyPath(configDir string) string {
	return filepath.Join(configDir, "cmd-policy.json")
}

// load reads the policy document, replacing in-memory state.
func (s *CmdPolicyStore) load() error {
	doc, err := readCmdPolicy(s.path)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.deny = cleanPatterns(doc.DenyPatterns)
	s.confirm = cleanPatterns(doc.ConfirmPatterns)
	s.mu.Unlock()
	return nil
}

// readCmdPolicy reads the policy document at path; a missing file is an empty
// policy.
func readCmdPolicy(path string) (cmdPolicyDocument, error) {
	var doc cmdPolicyDocument
	data, err := fsx.ReadFile(path) // cmd-policy.json in the config dir
	if os.IsNotExist(err) {
		return doc, nil
	}
	if err != nil {
		return doc, fmt.Errorf("read cmd policy: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return doc, errors.New("decode cmd policy: the file is empty")
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return doc, fmt.Errorf("decode cmd policy: %w", err)
	}
	_, deny := keys["deny_patterns"]
	_, confirm := keys["confirm_patterns"]
	if !deny && !confirm {
		return doc, errors.New(`decode cmd policy: the file has neither "deny_patterns" nor "confirm_patterns"`)
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return doc, fmt.Errorf("decode cmd policy: %w", err)
	}
	return doc, nil
}

// cleanPatterns trims whitespace and drops empty entries, preserving order.
func cleanPatterns(patterns []string) []string {
	cleaned := make([]string, 0, len(patterns))
	for _, p := range patterns {
		if t := trimSpace(p); t != "" {
			cleaned = append(cleaned, t)
		}
	}
	return cleaned
}

// trimSpace is a tiny local helper so this file does not pull in strings just
// for TrimSpace; it trims ASCII spaces and tabs from both ends.
func trimSpace(s string) string {
	start := 0
	for start < len(s) && (s[start] == ' ' || s[start] == '\t' || s[start] == '\n' || s[start] == '\r') {
		start++
	}
	end := len(s)
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t' || s[end-1] == '\n' || s[end-1] == '\r') {
		end--
	}
	return s[start:end]
}

// SetDenyPatterns replaces the deny patterns and persists. Empty entries are
// dropped. Passing nil or an all-empty slice clears the deny list.
func (s *CmdPolicyStore) SetDenyPatterns(patterns []string) error {
	return s.update(func(doc *cmdPolicyDocument) { doc.DenyPatterns = cleanPatterns(patterns) })
}

// SetConfirmPatterns replaces the confirm patterns and persists. Empty entries
// are dropped. Passing nil or an all-empty slice clears the confirm list.
func (s *CmdPolicyStore) SetConfirmPatterns(patterns []string) error {
	return s.update(func(doc *cmdPolicyDocument) { doc.ConfirmPatterns = cleanPatterns(patterns) })
}

// update applies change to the policy as it is on disk now, under a lock every
// fleet process takes, so setting one list never puts back an old copy of the
// other. The in-memory policy follows only once the file is written.
func (s *CmdPolicyStore) update(change func(*cmdPolicyDocument)) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	return withAdvisoryFileLock(s.path+".lock", func() error {
		doc, err := readCmdPolicy(s.path)
		if err != nil {
			return err
		}
		change(&doc)
		doc.DenyPatterns, doc.ConfirmPatterns = cleanPatterns(doc.DenyPatterns), cleanPatterns(doc.ConfirmPatterns)
		data, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return fmt.Errorf("encode cmd policy: %w", err)
		}
		if err := writeFileAtomic(s.path, ".cmd-policy-*.json", data); err != nil {
			return err
		}
		s.mu.Lock()
		s.deny, s.confirm = doc.DenyPatterns, doc.ConfirmPatterns
		s.mu.Unlock()
		return nil
	})
}

// DenyPatterns returns a copy of the configured deny patterns.
func (s *CmdPolicyStore) DenyPatterns() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.deny...)
}

// ConfirmPatterns returns a copy of the configured confirm patterns.
func (s *CmdPolicyStore) ConfirmPatterns() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.confirm...)
}

// MatchDeny reports whether the command matches any deny pattern, returning the
// first matching pattern. The main loop blocks execution when this returns true.
func (s *CmdPolicyStore) MatchDeny(command string) (bool, string) {
	s.mu.RLock()
	patterns := s.deny
	s.mu.RUnlock()
	return matchAny(command, patterns)
}

// MatchConfirm reports whether the command matches any confirm pattern,
// returning the first matching pattern. The main loop requires --confirm when
// this returns true (and the command is not already denied).
func (s *CmdPolicyStore) MatchConfirm(command string) (bool, string) {
	s.mu.RLock()
	patterns := s.confirm
	s.mu.RUnlock()
	return matchAny(command, patterns)
}

// PolicyError is a refusal by the command policy.
type PolicyError struct {
	Pattern string
	// Confirm says that the command runs once somebody has confirmed it.
	Confirm bool
	// Command is the command it is about, when it is known.
	Command string
	// Reason is why every command is refused: the policy cannot be read.
	Reason string
}

func (e *PolicyError) Error() string {
	switch {
	case e.Reason != "":
		return e.Reason
	case e.Confirm:
		return fmt.Sprintf("command matches cmd-policy confirm pattern %q — pass --confirm to run it", e.Pattern)
	}
	return fmt.Sprintf("command blocked by cmd-policy deny pattern %q", e.Pattern)
}

// CheckCommandPolicy holds commands to the policy of a controller. The error is a
// *PolicyError. confirmed lifts what the policy asks about, and never what it
// denies. A policy that cannot be read refuses everything. Of several commands, one
// that is denied counts more than one that is asked about.
func CheckCommandPolicy(configDir string, confirmed bool, commands ...string) error {
	policy, err := NewCmdPolicyStore(configDir)
	if err != nil {
		return &PolicyError{Reason: fmt.Sprintf("refusing to run: the command policy could not be loaded (fix or remove %s): %v", CmdPolicyPath(configDir), err)}
	}
	for _, command := range commands {
		if denied, pattern := policy.MatchDeny(command); denied {
			return &PolicyError{Pattern: pattern, Command: command}
		}
	}
	for _, command := range commands {
		if needs, pattern := policy.MatchConfirm(command); needs && !confirmed {
			return &PolicyError{Pattern: pattern, Confirm: true, Command: command}
		}
	}
	return nil
}

// CheckCommands is CheckCommandPolicy for this controller. What changes a service or a
// firewall calls it, whoever asked for the change.
func (a *App) CheckCommands(confirmed bool, commands ...string) error {
	return CheckCommandPolicy(a.ConfigDir, confirmed, commands...)
}

// matchAny returns the first pattern in patterns that matches command.
func matchAny(command string, patterns []string) (bool, string) {
	for _, p := range patterns {
		if matchPattern(command, p) {
			return true, p
		}
	}
	return false, ""
}

// matchPattern matches command against a single pattern. A pattern containing
// any glob metacharacter ('*' or '?') is treated as an UNANCHORED glob: it
// matches when it occurs anywhere in command (substring-glob), the same as a
// plain pattern is a substring. Otherwise it is a plain substring match (the
// pattern appears anywhere in command). Matching is case-sensitive.
//
// Anchoring a deny glob to the whole command would fail open: a deny pattern
// like "rm -rf /*" would not block "cd /tmp && rm -rf /etc" because the whole
// command does not match the glob. Substring-glob keeps the deny list reliable.
//
// The raw text is tried first, so nothing that matched before stops matching.
// Then the pattern, with its spacing and quoting normalised the same way, is
// tried against the command as the shell splits it into words (see
// commandForms): extra spaces or tabs, quotes and backslashes around words,
// and the command line of an `sh -c '...'` no longer let a matching command
// past the policy.
func matchPattern(command, pattern string) bool {
	if pattern == "" {
		return false
	}
	if matchText(command, pattern) {
		return true
	}
	normalized := joinShellTokens(shellTokens(pattern), true)
	if normalized == "" {
		return false
	}
	for _, form := range commandForms(command, 0) {
		if matchText(form, normalized) {
			return true
		}
	}
	return false
}

// matchText is the plain match: substring, or substring-glob when pattern has
// glob metacharacters.
func matchText(text, pattern string) bool {
	if hasGlobMeta(pattern) {
		return globMatchSubstring(pattern, text)
	}
	return strings.Contains(text, pattern)
}

// maxCommandNesting bounds how deep commandForms looks into words that are
// command lines themselves (sh -c '...').
const maxCommandNesting = 3

// commandForms returns the forms of command that a normalised pattern is
// matched against: its shell words joined by single spaces, as a whole and
// for each simple command between ; & | && || and newlines, and the same for
// every word that is itself a command line (the argument of `sh -c`, say).
func commandForms(command string, depth int) []string {
	tokens := shellTokens(command)
	if len(tokens) == 0 {
		return nil
	}
	forms := []string{joinShellTokens(tokens, true)}
	start := 0
	for i := 0; i <= len(tokens); i++ {
		if i < len(tokens) && !tokens[i].op {
			continue
		}
		if i > start && (start > 0 || i < len(tokens)) {
			forms = append(forms, joinShellTokens(tokens[start:i], false))
		}
		start = i + 1
	}
	if depth < maxCommandNesting {
		for _, t := range tokens {
			if !t.op && strings.ContainsAny(t.text, " \t\n;&|") {
				forms = append(forms, commandForms(t.text, depth+1)...)
			}
		}
	}
	return forms
}

// shellToken is a word of a command line after quote removal, or (op) a
// control operator: ; & | && || ( ) or a newline.
type shellToken struct {
	text string
	op   bool
}

// joinShellTokens joins tokens with single spaces; operators are kept only
// with withOps.
func joinShellTokens(tokens []shellToken, withOps bool) string {
	parts := make([]string, 0, len(tokens))
	for _, t := range tokens {
		if t.op && !withOps {
			continue
		}
		parts = append(parts, t.text)
	}
	return strings.Join(parts, " ")
}

// shellTokens splits a command line the way a POSIX shell does before it
// expands anything: on blanks and control operators, removing quotes and
// backslashes. Nothing is expanded ($VAR, $(...), globs stay as written). An
// unterminated quote runs to the end. It is only for matching patterns, never
// for running anything.
func shellTokens(s string) []shellToken {
	var tokens []shellToken
	var word strings.Builder
	inWord := false
	flush := func() {
		if inWord {
			tokens = append(tokens, shellToken{text: word.String()})
			word.Reset()
			inWord = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case ' ', '\t', '\r':
			flush()
		case '\n':
			flush()
			tokens = append(tokens, shellToken{text: ";", op: true})
		case ';', '&', '|', '(', ')':
			flush()
			op := string(c)
			if (c == '&' || c == '|' || c == ';') && i+1 < len(s) && s[i+1] == c {
				op += string(c)
				i++
			}
			tokens = append(tokens, shellToken{text: op, op: true})
		case '\'':
			inWord = true
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				word.WriteString(s[i+1:])
				i = len(s)
				break
			}
			word.WriteString(s[i+1 : i+1+end])
			i += end + 1
		case '"':
			inWord = true
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("$`\"\\\n", s[i+1]) >= 0 {
					i++
					if s[i] == '\n' {
						continue
					}
				}
				word.WriteByte(s[i])
			}
		case '\\':
			if i+1 < len(s) {
				i++
				if s[i] == '\n' {
					continue
				}
				inWord = true
				word.WriteByte(s[i])
			}
		default:
			inWord = true
			word.WriteByte(c)
		}
	}
	flush()
	return tokens
}

// hasGlobMeta reports whether pattern uses glob metacharacters.
func hasGlobMeta(pattern string) bool {
	for i := 0; i < len(pattern); i++ {
		if pattern[i] == '*' || pattern[i] == '?' {
			return true
		}
	}
	return false
}

// globMatchSubstring reports whether pattern matches any substring of name —
// i.e. an UNANCHORED glob: '*' matches any run of characters (including none),
// '?' exactly one byte, and the text around the match does not matter. So a
// deny/confirm glob fires wherever its dangerous fragment appears in the
// command, not only when it spans the whole command line.
//
// The pieces between the stars only have to occur in order, so taking the
// first occurrence of each is enough: no backtracking, and a command that
// does not match costs one pass over it per piece.
func globMatchSubstring(pattern, name string) bool {
	for piece := range strings.SplitSeq(pattern, "*") {
		i := indexPiece(name, piece)
		if i < 0 {
			return false
		}
		name = name[i+len(piece):]
	}
	return true
}

// indexPiece is strings.Index for a piece in which '?' matches any byte.
func indexPiece(s, piece string) int {
	if !strings.Contains(piece, "?") {
		return strings.Index(s, piece)
	}
	for i := 0; i+len(piece) <= len(s); i++ {
		j := 0
		for j < len(piece) && (piece[j] == '?' || piece[j] == s[i+j]) {
			j++
		}
		if j == len(piece) {
			return i
		}
	}
	return -1
}
