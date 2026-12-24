// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/cenvero/fleet/internal/core"
	"github.com/spf13/cobra"
)

// newPolicyCommand builds `fleet policy` for managing controller output policy.
//
//	fleet policy set redact-pattern '<regex>' ['<regex>'...]
//	fleet policy set redact-defaults on|off
//	fleet policy show
//
// Redaction patterns are stored locally in the controller config dir
// (policy.json). They apply to the output of commands the operator runs (exec,
// job logs, run, guard), not to logs or files read from a server.
func newPolicyCommand(configDir *string) *cobra.Command {
	policyCmd := &cobra.Command{
		Use:   "policy",
		Short: "Manage controller output policy (e.g. redaction patterns)",
		Long: "Manage local controller output policy. Redaction patterns are regexes; every\n" +
			"match in the output of `fleet exec`, `job logs`, `run` and `guard` is replaced\n" +
			"with " + core.RedactPlaceholder + ". Output of `fleet logs`, `journal`, `ssh` and file commands is\n" +
			"shown as it is.\n\n" +
			"Each argument after redact-pattern is one pattern, taken whole: commas are\n" +
			"never split off, so a quantifier such as {20,40} stays part of its pattern.\n" +
			"Setting patterns replaces the stored list. Redaction is a best-effort guard\n" +
			"rail for output, not a security boundary.\n\n" +
			"Examples:\n" +
			"  fleet policy set redact-pattern 'AKIA[0-9A-Z]{16}'          # one pattern\n" +
			"  fleet policy set redact-pattern 'foo' 'bar=\\S+'            # two patterns\n" +
			"  fleet policy set redact-pattern 'token=[A-Za-z0-9]{20,40}'  # commas stay in it\n" +
			"  fleet policy set redact-pattern ''                          # clear all patterns\n" +
			"  fleet policy set redact-defaults on                         # also redact secret-ish defaults\n" +
			"  fleet policy show",
	}

	setCmd := &cobra.Command{
		Use:   "set <key> <value> [<value>...]",
		Short: "Set a policy value (redact-pattern, redact-defaults)",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runPolicySet(cmd, *configDir, args[0], args[1:])
		},
	}
	policyCmd.AddCommand(setCmd)

	policyCmd.AddCommand(&cobra.Command{
		Use:   "show",
		Short: "Show the current output policy",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runPolicyShow(cmd, *configDir)
		},
	})

	return policyCmd
}

// runPolicySet applies a policy key and its value(s) to the redact store.
func runPolicySet(cmd *cobra.Command, configDir, key string, values []string) error {
	store, err := core.NewRedactStore(configDir)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	key = strings.ToLower(strings.TrimSpace(key))
	if key != "redact-pattern" && key != "redact-patterns" && len(values) != 1 {
		return fmt.Errorf("%s takes one value, got %d", key, len(values))
	}
	switch key {
	case "redact-pattern", "redact-patterns":
		patterns, err := redactPatternArgs(values)
		if err != nil {
			return err
		}
		if err := store.SetPatterns(patterns); err != nil {
			return err
		}
		// Count only: a redaction pattern may itself be a literal secret.
		auditLocal(configDir, "policy.set", "controller", fmt.Sprintf("redact-patterns count=%d", len(patterns)))
		fmt.Fprintf(out, "redact patterns set (%d)\n", len(patterns))
		return nil
	case "redact-defaults":
		enabled, err := parseOnOff(values[0])
		if err != nil {
			return err
		}
		if err := store.SetDefaults(enabled); err != nil {
			return err
		}
		auditLocal(configDir, "policy.set", "controller", "redact-defaults "+onOff(enabled))
		fmt.Fprintf(out, "redact defaults %s\n", onOff(enabled))
		return nil
	default:
		return fmt.Errorf("unknown policy key %q (expected: redact-pattern, redact-defaults)", key)
	}
}

// runPolicyShow prints the configured patterns and defaults flag.
func runPolicyShow(cmd *cobra.Command, configDir string) error {
	store, err := core.NewRedactStore(configDir)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	patterns := store.Patterns()

	fmt.Fprintf(out, "redact-defaults: %s\n", onOff(store.DefaultsEnabled()))
	if len(patterns) == 0 {
		fmt.Fprintln(out, "redact-pattern: (none)")
		return nil
	}
	fmt.Fprintln(out, "redact-pattern:")
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "  #\tPATTERN"); err != nil {
		return err
	}
	for i, p := range patterns {
		if _, err := fmt.Fprintf(w, "  %d\t%s\n", i+1, p); err != nil {
			return err
		}
	}
	return w.Flush()
}

// redactPatternArgs turns the values of `policy set redact-pattern` into
// patterns: each value is one pattern, taken whole. Values used to be split
// on every comma, which cut a quantifier such as {20,40} into two fragments
// that compiled but never matched, while the command reported success
// (FND-0563). A single value with a comma that can only have meant that old
// list form (outside a {m,n} repeat, a [...] class and an escape) is refused,
// rather than silently given the new meaning. A single empty value clears
// the list.
func redactPatternArgs(values []string) ([]string, error) {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if p := strings.TrimSpace(v); p != "" {
			out = append(out, p)
		}
	}
	if len(values) == 1 && len(out) == 1 && hasListComma(out[0]) {
		return nil, fmt.Errorf("redact pattern %q contains a comma: patterns are no longer split on commas; give each pattern as its own argument (fleet policy set redact-pattern 'foo' 'bar'), and write a comma that belongs to the pattern as \\,", out[0])
	}
	return out, nil
}

// hasListComma reports whether a regex has a comma outside an escape, a
// character class and a {m,n} repeat.
func hasListComma(p string) bool {
	inClass, inRepeat := false, false
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case c == '\\':
			i++ // the next byte is escaped
		case inClass:
			if c == ']' {
				inClass = false
			}
		case c == '[':
			inClass = true
			// A ']' first in the class (or after '^') is a literal.
			if i+1 < len(p) && p[i+1] == '^' {
				i++
			}
			if i+1 < len(p) && p[i+1] == ']' {
				i++
			}
		case c == '{':
			inRepeat = true
		case c == '}':
			inRepeat = false
		case c == ',' && !inRepeat:
			return true
		}
	}
	return false
}

// splitPatterns splits a comma-separated pattern value, trimming whitespace and
// dropping empties. An empty value clears all patterns (returns nil). Only
// cmd-policy still uses it; redaction patterns are one per argument.
func splitPatterns(value string) []string {
	out := make([]string, 0)
	for _, p := range strings.Split(value, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseOnOff parses on/off/true/false/yes/no/1/0.
func parseOnOff(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "on", "true", "yes", "1", "enable", "enabled":
		return true, nil
	case "off", "false", "no", "0", "disable", "disabled":
		return false, nil
	default:
		return false, fmt.Errorf("invalid value %q: expected on or off", value)
	}
}

// onOff renders a bool as "on"/"off".
func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}
