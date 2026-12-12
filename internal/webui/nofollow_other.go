// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !unix

package webui

import "os"

// oNoFollow is a no-op on platforms without O_NOFOLLOW (e.g. windows, plan9).
// Local reads there are checked on the opened handle instead (see
// openLocalRegular): its identity must not be a protected file.
const oNoFollow = 0

// oNonBlock is a no-op here: these platforms have no FIFOs or devices at
// ordinary paths, and openLocalRegular checks the entry's type before opening.
const oNonBlock = 0

// fileID is unused here: file identities are compared with os.SameFile.
type fileID struct{}

// fileIdentity reports no identity, so identitySet falls back to os.SameFile
// (which Windows answers from the volume serial number and file index).
func fileIdentity(os.FileInfo) (fileID, bool) { return fileID{}, false }
