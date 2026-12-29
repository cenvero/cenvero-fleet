// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/cenvero/fleet/internal/fsx"
)

// RedactPlaceholder replaces every match of a redaction pattern in exec output.
const RedactPlaceholder = "***REDACTED***"

// defaultSecretPatterns are conservative, secret-ish defaults that callers may
// opt into via SetRedactDefaults(true). They aim to catch obvious credentials
// without being so broad that they mangle ordinary output. Like all output
// redaction they are a best-effort guard rail, not a guarantee: a value printed
// in a shape none of them knows still gets through.
var defaultSecretPatterns = []string{
	// Private keys run first, so a keyword match inside a key body (a base64
	// line ending in "token=") cannot split the block before it is masked.
	//
	// Match the WHOLE PEM block, not just the BEGIN line. Go's regexp is
	// line-oriented and `.` does not cross a newline without the `s` flag, so a
	// header-only pattern masks the header and lets the base64 key body through
	// verbatim — worse than no redaction, because it looks handled. `(?s)` makes
	// `.` span newlines and the non-greedy `.*?` stops at the first END line so
	// two concatenated keys are redacted separately rather than as one blob.
	`(?is)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`,
	// Fallback for a truncated/unterminated key (no END line): the block pattern
	// above cannot match, and masking only the header would leave the body, so
	// mask from the header to the end of the text. Ordering matters — the block
	// pattern runs first and consumes a complete key before this one is tried.
	`(?is)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*`,
	// keyword=value and keyword: value. The keyword may continue as part of a
	// longer name joined by '_', '.' or '-' (AWS_SECRET_ACCESS_KEY=,
	// SECRET_KEY=, GITHUB_TOKEN=, db.password=) and may be quoted ("password":
	// in JSON). A quoted value is masked up to its closing quote. An unquoted
	// value after '=' (an environment or shell assignment, which a command
	// line can carry with more after it) ends at whitespace; after ':' (a
	// config or header line) it runs to the end of the line, since such a
	// value can contain spaces (`password: a b`). Neither crosses a line
	// break, so an empty value (`secret:` in YAML, a `Password:` prompt)
	// leaves the next line alone.
	`(?i)(?:password|passwd|passphrase|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key)(?:[_.-][a-z0-9]+)*\\?["']?[ \t]*=[ \t]*(?:"(?:[^"\\\r\n]|\\.)*"|'[^'\r\n]*'|\S+)`,
	`(?i)(?:password|passwd|passphrase|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key)(?:[_.-][a-z0-9]+)*\\?["']?[ \t]*:[ \t]*(?:"(?:[^"\\\r\n]|\\.)*"|'[^'\r\n]*'|\S[^\r\n]*)`,
	`(?i)authorization:\s*bearer\s+\S+`,
	// High-specificity credential shapes. Each is narrow enough not to mangle
	// ordinary output: AWS key IDs have a fixed prefix+length, a JWT has three
	// base64url segments, and URL credentials require the `user:pass@` form.
	`\b(?:A3T[A-Z0-9]|AKIA|ASIA|ABIA|ACCA)[0-9A-Z]{16}\b`,
	`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`,
	`(?i)\b[a-z][a-z0-9+.-]*://[^\s:/@]+:[^\s/@]+@`,
	`(?i)\bbearer\s+[A-Za-z0-9._~+/-]{16,}={0,2}`,
}

// RedactStore holds output-redaction policy, persisted as a single JSON
// document at <configDir>/policy.json (0600). User patterns are compiled once
// on load/set; bad regexes are rejected at set-time with a clear error. It is a
// read/modify/write store opened from a config dir and kept off *App so it does
// not require touching app.go.
type RedactStore struct {
	path string

	mu           sync.RWMutex
	patterns     []string         // raw user patterns (source of truth)
	useDefaults  bool             // include defaultSecretPatterns when redacting
	compiled     []*regexp.Regexp // compiled user patterns
	compiledDefs []*regexp.Regexp // compiled defaults (lazy, cached)
}

// redactDocument is the on-disk JSON shape.
type redactDocument struct {
	RedactPatterns []string `json:"redact_patterns"`
	UseDefaults    bool     `json:"use_default_patterns"`
}

// NewRedactStore opens and loads a redact store rooted at configDir. If
// configDir is empty the default config dir is used. A missing or empty policy
// file yields an empty store (no error). A corrupt or uncompilable file yields
// an error so callers don't silently run with no redaction.
func NewRedactStore(configDir string) (*RedactStore, error) {
	if configDir == "" {
		configDir = DefaultConfigDir("")
	}
	s := &RedactStore{path: PolicyPath(configDir)}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// PolicyPath returns the on-disk location of the policy document for a config dir.
func PolicyPath(configDir string) string {
	return filepath.Join(configDir, "policy.json")
}

func (s *RedactStore) withWriteLock(fn func() error) error {
	return withAdvisoryFileLock(s.path+".lock", fn)
}

// load reads and compiles the policy document, replacing in-memory state.
func (s *RedactStore) load() error {
	doc, compiled, err := s.readDocument()
	if err != nil {
		return err
	}
	s.apply(doc, compiled)
	return nil
}

// readDocument reads and compiles the policy document on disk. A missing or
// empty file is an empty policy; a corrupt or uncompilable one is an error.
func (s *RedactStore) readDocument() (redactDocument, []*regexp.Regexp, error) {
	doc := redactDocument{}
	data, err := fsx.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return doc, nil, nil
		}
		return doc, nil, fmt.Errorf("read policy: %w", err)
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &doc); err != nil {
			return doc, nil, fmt.Errorf("decode policy: %w", err)
		}
	}
	compiled, err := compilePatterns(doc.RedactPatterns)
	if err != nil {
		return doc, nil, fmt.Errorf("policy %s: %w", s.path, err)
	}
	return doc, compiled, nil
}

// apply replaces the in-memory state with doc.
func (s *RedactStore) apply(doc redactDocument, compiled []*regexp.Regexp) {
	s.mu.Lock()
	s.patterns = append([]string(nil), doc.RedactPatterns...)
	s.compiled = compiled
	s.useDefaults = doc.UseDefaults
	s.mu.Unlock()
}

// compilePatterns compiles each pattern, returning a clear error naming the
// first bad regex. Empty patterns are skipped.
func compilePatterns(patterns []string) ([]*regexp.Regexp, error) {
	const maxPatternLen = 512
	compiled := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		if p == "" {
			continue
		}
		if len(p) > maxPatternLen {
			return nil, fmt.Errorf("invalid redact pattern %q: pattern too long (max %d)", p, maxPatternLen)
		}
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("invalid redact pattern %q: %w", p, err)
		}
		compiled = append(compiled, re)
	}
	return compiled, nil
}

// SetPatterns replaces the user redaction patterns. Bad regexes are rejected
// (nothing is persisted) with a clear error. Empty entries are dropped.
//
// The document is re-read under the write lock and only the patterns are
// changed, so a redact-defaults change another process made since this store
// was opened is kept rather than written back to its old value (FND-0238).
func (s *RedactStore) SetPatterns(patterns []string) error {
	cleaned := make([]string, 0, len(patterns))
	for _, p := range patterns {
		if p != "" {
			cleaned = append(cleaned, p)
		}
	}
	compiled, err := compilePatterns(cleaned)
	if err != nil {
		return err
	}
	return s.withWriteLock(func() error {
		doc, _, err := s.readDocument()
		if err != nil {
			return err
		}
		doc.RedactPatterns = cleaned
		if err := s.persist(doc.RedactPatterns, doc.UseDefaults); err != nil {
			return err
		}
		s.apply(doc, compiled)
		return nil
	})
}

// SetDefaults toggles redaction of the known secret-ish default patterns. Like
// SetPatterns it re-reads the document under the write lock and changes only
// its own field, so patterns another process just set are kept.
func (s *RedactStore) SetDefaults(enabled bool) error {
	return s.withWriteLock(func() error {
		doc, compiled, err := s.readDocument()
		if err != nil {
			return err
		}
		doc.UseDefaults = enabled
		if err := s.persist(doc.RedactPatterns, doc.UseDefaults); err != nil {
			return err
		}
		s.apply(doc, compiled)
		return nil
	})
}

// Patterns returns a copy of the configured user patterns.
func (s *RedactStore) Patterns() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.patterns...)
}

// DefaultsEnabled reports whether the secret-ish default patterns are active.
func (s *RedactStore) DefaultsEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.useDefaults
}

// Redact replaces every match of every active pattern with RedactPlaceholder.
// With no patterns configured it returns text unchanged.
func (s *RedactStore) Redact(text string) string {
	if text == "" {
		return text
	}
	s.mu.RLock()
	compiled := s.compiled
	useDefaults := s.useDefaults
	if useDefaults && s.compiledDefs == nil {
		s.mu.RUnlock()
		s.ensureDefaultsCompiled()
		s.mu.RLock()
	}
	defs := s.compiledDefs
	s.mu.RUnlock()

	for _, re := range compiled {
		text = re.ReplaceAllString(text, RedactPlaceholder)
	}
	if useDefaults {
		for _, re := range defs {
			text = re.ReplaceAllString(text, RedactPlaceholder)
		}
	}
	return text
}

// minMaskedLine is the length of the shortest line of a secret that is masked by
// itself: a shorter one would be found in ordinary text.
const minMaskedLine = 8

// SecretParts returns the values, secrets, and what else of them must not show:
// a program may print one without the space around it, and one with several
// lines, such as a private key, in part only, or in pieces that are looked
// through one by one.
func SecretParts(values []string) []string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, value)
		if !strings.Contains(value, "\n") {
			continue
		}
		parts = append(parts, strings.TrimSpace(value))
		for line := range strings.SplitSeq(value, "\n") {
			if line = strings.TrimSpace(line); len(line) >= minMaskedLine {
				parts = append(parts, line)
			}
		}
	}
	return parts
}

// MaskValues replaces every occurrence of the values, secrets that were given to
// a command, with RedactPlaceholder. See SecretParts.
func MaskValues(text string, values []string) string {
	values = slices.DeleteFunc(SecretParts(values), func(v string) bool { return v == "" })
	if len(values) == 0 {
		return text
	}
	// strings.Replacer tries the old strings in argument order at each
	// position, so the longest must come first.
	slices.SortStableFunc(values, func(a, b string) int { return len(b) - len(a) })
	pairs := make([]string, 0, len(values)*2)
	for _, v := range values {
		pairs = append(pairs, v, RedactPlaceholder)
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// RedactForAudit applies the configured output-redaction policy to text bound
// for the audit log (e.g. a staged command). If the policy cannot be loaded the
// text is withheld rather than written unredacted.
func RedactForAudit(configDir, text string) string {
	store, err := NewRedactStore(configDir)
	if err != nil || store == nil {
		return "[withheld: redaction policy unavailable]"
	}
	return store.Redact(text)
}

// ensureDefaultsCompiled lazily compiles the built-in default patterns once.
func (s *RedactStore) ensureDefaultsCompiled() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.compiledDefs != nil {
		return
	}
	// defaultSecretPatterns are constants known to compile; ignore the error.
	defs, _ := compilePatterns(defaultSecretPatterns)
	s.compiledDefs = defs
}

// persist writes the policy document atomically (0600).
func (s *RedactStore) persist(patterns []string, useDefaults bool) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	doc := redactDocument{RedactPatterns: patterns, UseDefaults: useDefaults}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("encode policy: %w", err)
	}
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".policy-*.json")
	if err != nil {
		return fmt.Errorf("write policy: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write policy: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write policy: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write policy: %w", err)
	}
	if err := fsx.Replace(tmpPath, s.path); err != nil {
		return fmt.Errorf("write policy: %w", err)
	}
	return nil
}
