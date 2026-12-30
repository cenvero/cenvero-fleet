// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package fsx

import (
	"io"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// The mark is a second stream of the file. Zone 3 is the internet.
const (
	marks      = true
	zoneStream = ":Zone.Identifier"
	zoneMark   = "[ZoneTransfer]\r\nZoneId=3\r\n"
)

func markForeign(f *os.File) {
	if path := zonePath(f); path != "" {
		_ = os.WriteFile(path, []byte(zoneMark), 0o600)
	}
}

func isForeign(f *os.File) bool {
	path := zonePath(f)
	if path == "" {
		return false
	}
	zone, err := os.Open(path) // #nosec G304 -- a stream of the file that is open
	if err != nil {
		return false
	}
	defer zone.Close()
	text, _ := io.ReadAll(io.LimitReader(zone, 4096))
	for line := range strings.Lines(string(text)) {
		if id, ok := strings.CutPrefix(strings.TrimSpace(line), "ZoneId="); ok {
			return id == "3" || id == "4" // the internet, or a place known as bad
		}
	}
	return false
}

// zonePath is where the stream of an open file is, or "".
func zonePath(f *os.File) string {
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return "" // Windows looks at the files, not at the folders
	}
	path, err := HandlePath(windows.Handle(f.Fd()))
	if err != nil {
		return ""
	}
	return path + zoneStream
}
