// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"fmt"
	"strings"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/safetext"
)

// remotePathArg prepares a path on server that was given on the command line,
// before anything is sent. Git Bash (MSYS) rewrites arguments that look like
// POSIX paths: /etc/hosts reaches fleet as C:/Program Files/Git/etc/hosts. On a
// server known to run something other than Windows that path is refused here,
// with what to type instead. The original is not guessed back, because the
// command may delete or overwrite what it names.
//
// //etc/hosts, which Git Bash leaves alone, is the same file as /etc/hosts
// there. It becomes that spelling, so it also finds the edits recorded for
// /etc/hosts.
//
// A path for a Windows server, or one whose OS is not known yet, is passed on
// as it is: a drive path is right there, and //host/share is a UNC path.
func remotePathArg(app *core.App, server, p string) (string, error) {
	record, err := app.GetServer(server)
	if err != nil {
		return p, nil // the command itself reports a server it cannot find
	}
	goos := strings.TrimSpace(record.Observed.OS)
	if goos == "" || core.TargetPathStyleForOS(goos).IsWindows() {
		return p, nil
	}
	if isDrivePath(p) {
		return "", fmt.Errorf("%q is a Windows path, but %s runs %s, so nothing was sent. Git Bash rewrites arguments that start with a slash: "+gitBashAdvice,
			p, server, safetext.Terminal(goos, false))
	}
	if strings.HasPrefix(p, "//") {
		p = "/" + strings.TrimLeft(p, "/")
	}
	return p, nil
}

// gitBashAdvice is how to get a remote path past Git Bash unchanged.
const gitBashAdvice = "write two (//etc/hosts), set MSYS_NO_PATHCONV=1 for the command, or, where it takes one, give the path as server:/etc/hosts"

// isDrivePath reports whether p starts with a drive letter, a colon and a
// slash (either kind).
func isDrivePath(p string) bool {
	return len(p) >= 3 && isDriveLetter(p[:1]) && p[1] == ':' && (p[2] == '/' || p[2] == '\\')
}

func isDriveLetter(s string) bool {
	return len(s) == 1 && (s[0] >= 'a' && s[0] <= 'z' || s[0] >= 'A' && s[0] <= 'Z')
}

// uploadDestination reads the [remote] argument of `file upload`, which may
// name the server again (server:/path, as in `file download` and `cp`): Git
// Bash then converts the local path and leaves the remote one alone. It has to
// be the server the upload goes to. Anything else with a colon is a plain path:
// a drive (C:/data) or a file name that holds a colon (/srv/a:b).
func uploadDestination(server, remote string) (string, error) {
	named, _, ok := strings.Cut(remote, ":")
	if !ok || named == "" || isDriveLetter(named) || strings.ContainsAny(named, `/\`) {
		return remote, nil
	}
	named, p, err := parseServerPath(remote)
	if err != nil {
		return "", err
	}
	if named != server {
		return "", fmt.Errorf("the destination %q names another server than %s, the one to upload to", remote, server)
	}
	return p, nil
}
