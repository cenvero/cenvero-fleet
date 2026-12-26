// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tasks

import (
	"slices"
	"strings"
)

// FailedServices is the command that lists the services of a server that have
// failed; ReadFailedServices reads it. Without systemd it lists none.
const FailedServices = shPrelude + `if has systemctl && [ -d /run/systemd/system ]; then
  systemctl list-units --type=service --state=failed --plain --no-legend --no-pager | while read -r u rest; do say "failed=$u"; done
  say services=1
fi
`

// ReadFailedServices returns their names. ok is false when the server does not
// say.
func ReadFailedServices(stdout string) (units []string, ok bool) {
	for line := range strings.Lines(stdout) {
		line = strings.TrimSpace(line)
		if unit, found := strings.CutPrefix(line, "fleet:failed="); found && ValidUnit(unit) {
			units = append(units, unit)
		}
		ok = ok || line == "fleet:services=1"
	}
	return units, ok
}

// NewlyFailed returns those of now that were not among before.
func NewlyFailed(before, now []string) []string {
	return slices.DeleteFunc(slices.Clone(now), func(unit string) bool { return slices.Contains(before, unit) })
}
