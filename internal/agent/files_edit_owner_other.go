// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !unix

package agent

import "os"

// editsSetOwner: a file has no owner, group and permissions as an edit could
// set them here, so Edit refuses that before anything below is asked.
const editsSetOwner = false

func ownedAs(os.FileInfo, newAttributes) bool { return true }

func giveNewFile(*os.Root, string, *os.File, newAttributes) *RPCError { return unknownOwner("") }

func lookupUser(name string) (int64, *RPCError)  { return 0, unknownOwner(name) }
func lookupGroup(name string) (int64, *RPCError) { return 0, unknownOwner(name) }

func unknownOwner(name string) *RPCError {
	return &RPCError{Code: "unknown_user", Message: "there is no user or group " + quotedPath(name) + " that a file can be given to"}
}
