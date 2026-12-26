// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"os"
	"regexp"

	"github.com/cenvero/fleet/internal/osname"
)

var productVersion = regexp.MustCompile(`<key>ProductVersion</key>\s*<string>([0-9.]+)</string>`)

// systemName is the readable name of the system, "" when it has none.
func systemName() string {
	text, err := os.ReadFile("/System/Library/CoreServices/SystemVersion.plist")
	if err != nil {
		return ""
	}
	if m := productVersion.FindSubmatch(text); m != nil {
		return osname.Mac(string(m[1]))
	}
	return ""
}
