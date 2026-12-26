// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package osname makes the readable name of a system, such as "Debian 13" or
// "macOS 26.2", from what the system says about itself.
package osname

import (
	"bufio"
	"regexp"
	"strings"
)

// Linux reads the text of /etc/os-release. version replaces the version there
// when it is not empty: Debian has its point release in a file of its own.
func Linux(osRelease, version string) string {
	fields := map[string]string{}
	for lines := bufio.NewScanner(strings.NewReader(osRelease)); lines.Scan(); {
		key, value, ok := strings.Cut(strings.TrimSpace(lines.Text()), "=")
		if ok && fields[key] == "" {
			fields[key] = strings.Trim(value, `"'`)
		}
	}
	name := strings.TrimSuffix(fields["NAME"], " GNU/Linux")
	if name == "Fedora Linux" {
		name = "Fedora"
	}
	if name == "" {
		return clean(fields["PRETTY_NAME"])
	}
	if name == "Arch Linux" {
		return name // it has no versions, only the day an image was made
	}
	if version = strings.TrimSpace(version); version == "" {
		version = fields["VERSION_ID"]
	}
	return clean(name + " " + version)
}

// DebianVersion returns the text of /etc/debian_version when that is a release
// number such as "13.2" of the Debian osRelease is about, else "". The systems
// made from Debian have the file too.
func DebianVersion(osRelease, version string) string {
	version = strings.TrimSpace(version)
	if !debianID.MatchString(osRelease) || !releaseNumber.MatchString(version) {
		return ""
	}
	return version
}

var (
	debianID       = regexp.MustCompile(`(?m)^ID="?debian"?$`)
	releaseNumber  = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)
	windowsEdition = regexp.MustCompile(` (Standard|Datacenter|Essentials|Foundation|Enterprise|Pro|Home|Education)\b.*$`)
)

// Mac names a macOS version.
func Mac(version string) string { return clean("macOS " + version) }

// Windows shortens the name Windows has for itself ("Microsoft Windows Server
// 2025 Standard") by the maker and the edition.
func Windows(caption string) string {
	caption = strings.TrimPrefix(clean(caption), "Microsoft ")
	return clean(windowsEdition.ReplaceAllString(caption, ""))
}

// clean puts text from a system on one line of bounded length.
func clean(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f }), " ")
	if len(s) > 80 {
		s = strings.ToValidUTF8(s[:80], "")
	}
	return s
}
