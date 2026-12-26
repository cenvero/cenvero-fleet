// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// Rules are the command policy (cmd-policy.json) and the output policy
// (policy.json) together, as the apps show them.
type Rules struct {
	// Never and Ask are the deny and the confirm patterns.
	Never []string `json:"never"`
	Ask   []string `json:"ask"`
	// Hide are the redaction patterns, and HideUsual the defaults for what
	// usually is a secret.
	Hide      []string `json:"hide"`
	HideUsual bool     `json:"hide_usual"`
}

const (
	maxRules      = 500
	maxRuleLength = 512
)

// ErrRulesChanged: the rules are not what the caller took them for.
var ErrRulesChanged = errors.New("the rules were changed meanwhile")

func tidyRules(list []string) []string {
	out := []string{}
	for _, rule := range cleanPatterns(list) {
		if !slices.Contains(out, rule) {
			out = append(out, rule)
		}
	}
	return out
}

func (r Rules) equal(other Rules) bool {
	return slices.Equal(tidyRules(r.Never), tidyRules(other.Never)) && slices.Equal(tidyRules(r.Ask), tidyRules(other.Ask)) &&
		slices.Equal(tidyRules(r.Hide), tidyRules(other.Hide)) && r.HideUsual == other.HideUsual
}

// Check says what is wrong with rules somebody wrote.
func (r Rules) Check() error {
	for _, list := range [][]string{r.Never, r.Ask, r.Hide} {
		if len(list) > maxRules {
			return fmt.Errorf("there can be at most %d rules of a kind", maxRules)
		}
		if slices.ContainsFunc(list, func(rule string) bool { return len(rule) > maxRuleLength }) {
			return fmt.Errorf("a rule can have at most %d characters", maxRuleLength)
		}
	}
	_, err := compilePatterns(r.Hide)
	return err
}

// ReadRules returns the rules as they are on disk.
func ReadRules(configDir string) (Rules, error) {
	commands, err := NewCmdPolicyStore(configDir)
	if err != nil {
		return Rules{}, err
	}
	output, err := NewRedactStore(configDir)
	if err != nil {
		return Rules{}, err
	}
	return Rules{Never: tidyRules(commands.DenyPatterns()), Ask: tidyRules(commands.ConfirmPatterns()), Hide: tidyRules(output.Patterns()), HideUsual: output.DefaultsEnabled()}, nil
}

// SaveRules replaces the rules and returns those from before. With previous,
// nothing is written when they are others by now. The two files are written one
// after the other, the one that hides first.
func SaveRules(configDir string, rules Rules, previous *Rules) (before Rules, err error) {
	if err := rules.Check(); err != nil {
		return Rules{}, err
	}
	output, err := NewRedactStore(configDir)
	if err != nil {
		return Rules{}, err
	}
	commands, err := NewCmdPolicyStore(configDir)
	if err != nil {
		return Rules{}, err
	}
	// Everybody who writes one of the files takes its lock, so nobody comes
	// between the comparison and the writing.
	err = output.withWriteLock(func() error {
		return withAdvisoryFileLock(commands.path+".lock", func() error {
			shown, _, err := output.readDocument()
			if err != nil {
				return err
			}
			policy, err := readCmdPolicy(commands.path)
			if err != nil {
				return err
			}
			before = Rules{Never: tidyRules(policy.DenyPatterns), Ask: tidyRules(policy.ConfirmPatterns), Hide: tidyRules(shown.RedactPatterns), HideUsual: shown.UseDefaults}
			if previous != nil && !before.equal(*previous) {
				return ErrRulesChanged
			}
			if before.equal(rules) {
				return nil
			}
			if err := output.persist(tidyRules(rules.Hide), rules.HideUsual); err != nil {
				return err
			}
			data, err := json.MarshalIndent(cmdPolicyDocument{DenyPatterns: tidyRules(rules.Never), ConfirmPatterns: tidyRules(rules.Ask)}, "", "  ")
			if err == nil {
				err = writeFileAtomic(commands.path, ".cmd-policy-*.json", data)
			}
			if err != nil { // all or nothing
				return errors.Join(err, output.persist(before.Hide, before.HideUsual))
			}
			return nil
		})
	})
	return before, err
}

// Try says what the rules do with a command: "never" or "ask" with the pattern
// that decides, or "allow".
func (r Rules) Try(command string) (result, rule string) {
	if matched, pattern := matchAny(command, cleanPatterns(r.Never)); matched {
		return "never", pattern
	}
	if matched, pattern := matchAny(command, cleanPatterns(r.Ask)); matched {
		return "ask", pattern
	}
	return "allow", ""
}
