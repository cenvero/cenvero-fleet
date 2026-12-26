// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"strconv"
	"strings"

	"golang.org/x/sys/windows/registry"

	"github.com/cenvero/fleet/internal/osname"
)

// systemName is the readable name of the system, "" when it has none.
func systemName() string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer key.Close()
	name, _, err := key.GetStringValue("ProductName")
	if err != nil {
		return ""
	}
	// Windows 11 still calls itself Windows 10 there.
	if build, _, err := key.GetStringValue("CurrentBuildNumber"); err == nil {
		if n, err := strconv.Atoi(build); err == nil && n >= 22000 {
			name = strings.Replace(name, "Windows 10", "Windows 11", 1)
		}
	}
	return osname.Windows(name)
}
