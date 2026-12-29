// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package fsx

import (
	"os"
	"time"
)

// readPatience is how long a reader waits for a file that is just being replaced.
// That takes a moment only. "Access is denied" is mostly a lasting refusal, so
// refusedPatience is short.
const (
	readPatience    = time.Second
	refusedPatience = 100 * time.Millisecond
)

// ReadFile is os.ReadFile for files that Replace puts in place, such as the
// settings and the records of the servers. On Windows nobody can open a file in the
// moment in which another process replaces it. Whoever took that for an answer
// would say that a server does not exist.
func ReadFile(path string) ([]byte, error) {
	return Patiently(func() ([]byte, error) { return os.ReadFile(path) }) // #nosec G304 -- the path is the caller's, as with os.ReadFile
}

// Patiently reads something and tries it again for a moment while another process
// has the file for itself. On other systems than Windows that never happens.
func Patiently[T any](read func() (T, error)) (T, error) {
	pause := 2 * time.Millisecond
	for began := time.Now(); ; {
		got, err := read()
		if err == nil || !heldOpen(err) {
			return got, err
		}
		patience := readPatience
		if refused(err) {
			patience = refusedPatience
		}
		if time.Since(began) > patience {
			return got, err
		}
		time.Sleep(pause)
		pause = min(2*pause, 50*time.Millisecond)
	}
}
