// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !unix

package agent

import (
	"os"

	"github.com/spf13/cobra"

	"github.com/cenvero/fleet/pkg/proto"
)

// editsSetOwner: a file has no owner, group and permissions as an edit could set
// them here, nor is there a timer that could take an edit back, so Edit refuses
// both before anything below is asked.
const editsSetOwner = false

const keptEditsFolder = ""

func (m *fileManager) undoCommand(string) ([]string, *RPCError) { return nil, unknownOwner("") }

func (m *fileManager) keepEdit(proto.FileEditPayload, string, *os.File, os.FileInfo, []byte) *RPCError {
	return unknownOwner("")
}

func (m *fileManager) forgetEdit(string) {}

func newUndoEditCommand() *cobra.Command { return nil }

func ownedAs(os.FileInfo, newAttributes) bool { return true }

func giveNewFile(*os.Root, string, *os.File, newAttributes) *RPCError { return unknownOwner("") }

func lookupUser(name string) (int64, *RPCError)  { return 0, unknownOwner(name) }
func lookupGroup(name string) (int64, *RPCError) { return 0, unknownOwner(name) }

func unknownOwner(name string) *RPCError {
	return &RPCError{Code: "unknown_user", Message: "there is no user or group " + quotedPath(name) + " that a file can be given to"}
}
