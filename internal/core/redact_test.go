// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"os"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/testutil"
)

func defaultsEnabledStore(t *testing.T) *RedactStore {
	t.Helper()
	s, err := NewRedactStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewRedactStore: %v", err)
	}
	if err := s.SetDefaults(true); err != nil {
		t.Fatalf("SetDefaults: %v", err)
	}
	return s
}

// The regression this guards: the default pattern used to match only the
// `-----BEGIN ... KEY-----` header. Go's regexp is line-oriented, so the base64
// body and END line passed through verbatim while the output *looked* redacted.
func TestRedactMasksEntirePrivateKeyBlock(t *testing.T) {
	s := defaultsEnabledStore(t)

	const body = "MIIEowIBAAKCAQEAxSecretKeyMaterialThatMustNeverBeEmitted"
	input := "before\n" +
		"-----BEGIN RSA PRIVATE KEY-----\n" +
		body + "\n" +
		"AnotherLineOfKeyMaterial\n" +
		"-----END RSA PRIVATE KEY-----\n" +
		"after\n"

	got := s.Redact(input)

	if strings.Contains(got, body) {
		t.Errorf("private key body leaked through redaction:\n%s", got)
	}
	if strings.Contains(got, "AnotherLineOfKeyMaterial") {
		t.Errorf("private key body leaked through redaction:\n%s", got)
	}
	if strings.Contains(got, "-----END RSA PRIVATE KEY-----") {
		t.Errorf("END line leaked through redaction:\n%s", got)
	}
	if !strings.Contains(got, RedactPlaceholder) {
		t.Errorf("expected placeholder in output, got:\n%s", got)
	}
	// Surrounding output must survive — redaction should not swallow the stream.
	if !strings.Contains(got, "before") || !strings.Contains(got, "after") {
		t.Errorf("redaction removed surrounding output:\n%s", got)
	}
}

// A key with no END line must be masked from its header on: the block
// pattern cannot match, and masking only the header left the body (FND-0237).
func TestRedactMasksTruncatedPrivateKeyHeader(t *testing.T) {
	s := defaultsEnabledStore(t)
	got := s.Redact("before\n-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmU\ntruncated")
	for _, leaked := range []string{"BEGIN OPENSSH PRIVATE KEY", "b3BlbnNzaC1rZXktdjEAAAAABG5vbmU", "truncated"} {
		if strings.Contains(got, leaked) {
			t.Errorf("truncated key: %q not redacted: %q", leaked, got)
		}
	}
	if !strings.HasPrefix(got, "before\n") {
		t.Errorf("output before the key was lost: %q", got)
	}
}

// Two concatenated keys must be redacted as two blocks, not merged into one
// span that swallows whatever sits between them.
func TestRedactHandlesTwoKeysNonGreedily(t *testing.T) {
	s := defaultsEnabledStore(t)
	input := "-----BEGIN EC PRIVATE KEY-----\naaa\n-----END EC PRIVATE KEY-----\n" +
		"MIDDLE-MARKER\n" +
		"-----BEGIN EC PRIVATE KEY-----\nbbb\n-----END EC PRIVATE KEY-----\n"
	got := s.Redact(input)
	if !strings.Contains(got, "MIDDLE-MARKER") {
		t.Errorf("non-greedy match failed; text between keys was swallowed:\n%s", got)
	}
	if strings.Contains(got, "aaa") || strings.Contains(got, "bbb") {
		t.Errorf("key material leaked:\n%s", got)
	}
}

func TestRedactDefaultCredentialShapes(t *testing.T) {
	s := defaultsEnabledStore(t)
	cases := []struct {
		name   string
		input  string
		secret string
	}{
		{"aws access key id", "key=AKIAIOSFODNN7EXAMPLE done", "AKIAIOSFODNN7EXAMPLE"},
		{"jwt", "auth eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dBjftJeZ4CVPmB92K27uhbUJU1p1r_wW1gFWFOEjXk done", "eyJhbGciOiJIUzI1NiJ9"},
		{"url credentials", "https://admin:hunter2@example.com/path", "hunter2"},
		{"bare bearer token", "Bearer abcdef0123456789abcdef", "abcdef0123456789abcdef"},
		{"password assignment", "password: supersecretvalue", "supersecretvalue"},
		// FND-0237: forms the keyword patterns let through.
		{"aws secret access key", "AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "wJalrXUtnFEMI"},
		{"aws credentials file", "aws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "wJalrXUtnFEMI"},
		{"django secret key", "SECRET_KEY=django-insecure-abc123", "django-insecure-abc123"},
		{"prefixed password", "DB_PASSWORD=s3cr3t-db", "s3cr3t-db"},
		{"prefixed token", "export GITHUB_TOKEN=ghp_abcdefABCDEF0123456789", "ghp_abcdefABCDEF0123456789"},
		{"dotted key", "spring.datasource.password=hunter2x", "hunter2x"},
		{"json password", `{"user": "bob", "password": "hunter2x"}`, "hunter2x"},
		{"json api key", `{"api_key":"k-123456"}`, "k-123456"},
		{"escaped json", `"{\"password\": \"hunter2x\"}"`, "hunter2x"},
		{"quoted with spaces", `password: "correct horse battery"`, "battery"},
		{"single quoted", `token='abc def'`, "def"},
		{"multi-word value", "password: hunter 2x", "2x"},
		{"unterminated quote", `password="hunter2x`, "hunter2x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := s.Redact(tc.input)
			if strings.Contains(got, tc.secret) {
				t.Errorf("%s leaked: %q", tc.name, got)
			}
		})
	}
}

// Redaction must be off unless explicitly enabled, and must not mangle ordinary
// output when it is on.
func TestRedactDefaultsOffAndNoFalsePositives(t *testing.T) {
	off, err := NewRedactStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewRedactStore: %v", err)
	}
	const plain = "password: hunter2"
	if got := off.Redact(plain); got != plain {
		t.Errorf("defaults should be off until enabled, got %q", got)
	}

	s := defaultsEnabledStore(t)
	ordinary := "total 24\ndrwxr-xr-x 2 root root 4096 Jan  1 00:00 etc\nhttps://example.com/path?a=1\nCPU 12%\n" +
		"-rw------- 1 root root  612 Jan  1 00:00 secret.txt\n" +
		"● sshd.service - OpenSSH server daemon\n     Loaded: loaded (/usr/lib/systemd/system/sshd.service; enabled)\n     Active: active (running) since Mon 2026-01-05 10:00:00 UTC\n" +
		"level=info msg=\"request done\" key=foo status=200 max_tokens=100\n" +
		"secrets: 3\ntokens: 12\nsecretary: Alice\n"
	if got := s.Redact(ordinary); got != ordinary {
		t.Errorf("ordinary output was mangled:\ngot:  %q\nwant: %q", got, ordinary)
	}
}

// Redact also runs over the command text written to the audit log, so an
// assignment's value ends at whitespace and the command after it stays
// readable; and no keyword pattern reaches past the end of its line.
func TestRedactKeepsWhatFollowsAValue(t *testing.T) {
	s := defaultsEnabledStore(t)
	cases := []struct{ input, secret, kept string }{
		{"PGPASSWORD=x9secret psql -c 'drop table t'", "x9secret", "psql -c 'drop table t'"},
		{"export TOKEN=abc123; systemctl restart app", "abc123", "systemctl restart app"},
		{"secret:\n  name: app-config\nnext", "", "  name: app-config\nnext"},
		{"Password:\nshell output", "", "\nshell output"},
	}
	for _, tc := range cases {
		got := s.Redact(tc.input)
		if tc.secret != "" && strings.Contains(got, tc.secret) {
			t.Errorf("Redact(%q) = %q: value leaked", tc.input, got)
		}
		if !strings.Contains(got, tc.kept) {
			t.Errorf("Redact(%q) = %q: lost %q", tc.input, got, tc.kept)
		}
	}
}

// A JSON value stops at its closing quote: the rest of the line stays.
func TestRedactQuotedValueKeepsTheRestOfTheLine(t *testing.T) {
	s := defaultsEnabledStore(t)
	got := s.Redact(`{"password": "hunter2x", "user": "bob"}`)
	if strings.Contains(got, "hunter2x") || !strings.Contains(got, `"user": "bob"`) {
		t.Errorf("got %q, want the password masked and the user kept", got)
	}
}

// Every built-in pattern must compile: ensureDefaultsCompiled drops them all,
// silently, if one does not.
func TestRedactDefaultPatternsCompile(t *testing.T) {
	compiled, err := compilePatterns(defaultSecretPatterns)
	if err != nil {
		t.Fatal(err)
	}
	if len(compiled) != len(defaultSecretPatterns) {
		t.Fatalf("compiled %d of %d default patterns", len(compiled), len(defaultSecretPatterns))
	}
}

// FND-0796: operator patterns set with SetPatterns redact, persist, and are
// loaded again by a new store; they apply with the defaults off.
func TestRedactUserPatternsRedactAndReload(t *testing.T) {
	dir := t.TempDir()
	s, err := NewRedactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetPatterns([]string{`internal-[0-9]{4}`, "", `acme-secret`}); err != nil {
		t.Fatalf("SetPatterns: %v", err)
	}
	if got := s.Patterns(); len(got) != 2 {
		t.Fatalf("Patterns = %q, want the 2 non-empty ones", got)
	}
	const input = "id internal-1234 and acme-secret, but not internal-12"
	const want = "id " + RedactPlaceholder + " and " + RedactPlaceholder + ", but not internal-12"
	if got := s.Redact(input); got != want {
		t.Fatalf("Redact = %q, want %q", got, want)
	}
	reloaded, err := NewRedactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.DefaultsEnabled() {
		t.Fatal("defaults on although never enabled")
	}
	if got := reloaded.Redact(input); got != want {
		t.Fatalf("reloaded Redact = %q, want %q", got, want)
	}
	if info, err := os.Stat(PolicyPath(dir)); err != nil || !testutil.PermIs(info, 0o600) {
		t.Fatalf("policy.json: %v, mode %v; want 0600", err, info)
	}
}

// FND-0796: a bad or over-long pattern is refused and nothing is written.
func TestRedactSetPatternsRejectsBadRegex(t *testing.T) {
	dir := t.TempDir()
	s, err := NewRedactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetPatterns([]string{"keep-me"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]string{{"ok", "("}, {strings.Repeat("a", 513)}} {
		if err := s.SetPatterns(bad); err == nil {
			t.Fatalf("SetPatterns(%.20q) succeeded, want a refusal", bad)
		}
	}
	reloaded, err := NewRedactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Patterns(); len(got) != 1 || got[0] != "keep-me" {
		t.Fatalf("after refused sets, patterns = %q, want [keep-me]", got)
	}
	if got := s.Patterns(); len(got) != 1 || got[0] != "keep-me" {
		t.Fatalf("in memory after refused sets, patterns = %q, want [keep-me]", got)
	}
}

// FND-0796: a corrupt or uncompilable policy.json is an error, so a caller
// never runs as if no redaction were configured; and a setter does not write
// over it.
func TestRedactCorruptPolicyIsAnError(t *testing.T) {
	for label, content := range map[string]string{
		"bad json":  `{"redact_patterns": [`,
		"bad regex": `{"redact_patterns": ["("], "use_default_patterns": true}`,
	} {
		t.Run(label, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(PolicyPath(dir), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := NewRedactStore(dir); err == nil {
				t.Fatal("NewRedactStore loaded a corrupt policy.json without an error")
			}
		})
	}

	dir := t.TempDir()
	s, err := NewRedactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	const corrupt = `{"redact_patterns": [`
	if err := os.WriteFile(PolicyPath(dir), []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDefaults(true); err == nil {
		t.Fatal("SetDefaults wrote over a corrupt policy.json")
	}
	if err := s.SetPatterns([]string{"x"}); err == nil {
		t.Fatal("SetPatterns wrote over a corrupt policy.json")
	}
	if data, _ := os.ReadFile(PolicyPath(dir)); string(data) != corrupt {
		t.Fatalf("policy.json changed: %q", data)
	}
}

// FND-0238: SetPatterns and SetDefaults wrote back the other field as this
// store loaded it, undoing a change another process made in between.
func TestRedactSettersKeepConcurrentChanges(t *testing.T) {
	dir := t.TempDir()
	a, err := NewRedactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewRedactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	// b turns the defaults on; a, opened before, then sets a pattern.
	if err := b.SetDefaults(true); err != nil {
		t.Fatal(err)
	}
	if err := a.SetPatterns([]string{"from-a"}); err != nil {
		t.Fatal(err)
	}
	got, err := NewRedactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.DefaultsEnabled() {
		t.Fatal("SetPatterns turned redact-defaults back off")
	}
	if !a.DefaultsEnabled() {
		t.Fatal("a did not pick up the defaults it re-read")
	}
	// The mirror case: b, still holding no patterns, turns the defaults off.
	if err := b.SetDefaults(false); err != nil {
		t.Fatal(err)
	}
	got, err = NewRedactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p := got.Patterns(); len(p) != 1 || p[0] != "from-a" {
		t.Fatalf("SetDefaults dropped the pattern another store set: %q", p)
	}
	if got.DefaultsEnabled() {
		t.Fatal("SetDefaults(false) did not stick")
	}
	if p := b.Patterns(); len(p) != 1 || p[0] != "from-a" {
		t.Fatalf("b did not pick up the patterns it re-read: %q", p)
	}
}
