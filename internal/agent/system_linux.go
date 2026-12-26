// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"os"

	"github.com/cenvero/fleet/internal/osname"
)

// systemName is the readable name of the system, "" when it has none.
func systemName() string {
	for _, path := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		if text, err := os.ReadFile(path); err == nil { // #nosec G304 -- one of two fixed paths
			return osname.Linux(string(text), "")
		}
	}
	return ""
}
