// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
)

// FND-0550: replica names come from the server; printing one must never send
// its escape sequences or bidi controls to the operator's terminal.
func TestSyncPrinterNeutralisesServerControlledText(t *testing.T) {
	var out bytes.Buffer
	p := newSyncPrinter(&out, core.SyncFromLocal)
	hostile := "evil\x1b]0;pwned\x07\u202etxt.exe"
	for _, e := range []core.SyncEvent{
		{Kind: core.SyncCopy, Path: hostile},
		{Kind: core.SyncDelete, Path: hostile},
		{Kind: core.SyncSkip, Path: hostile, Message: "symlink \x1b[2J"},
		{Kind: core.SyncError, Path: hostile, Err: errors.New("delete_failed: remove " + hostile)},
		{Kind: core.SyncError, Err: errors.New("scan \x1b[2J")},
		{Kind: core.SyncHeld, Message: "refusing \x9b2J"},
		{Kind: core.SyncNotice, Message: "resolves to \x1b[31m/etc"},
	} {
		p.event(e)
	}
	got := out.String()
	for _, bad := range []string{"\x1b", "\x07", "\u202e", "\u009b"} {
		if strings.Contains(got, bad) {
			t.Fatalf("printer wrote %q raw:\n%q", bad, got)
		}
	}
	if !strings.Contains(got, "evil\\x1b]0;pwned\\x07\\u202etxt.exe") {
		t.Fatalf("escaped path missing:\n%q", got)
	}
	if p.copied != 1 || p.deleted != 1 {
		t.Fatalf("counts copied=%d deleted=%d", p.copied, p.deleted)
	}
}

func TestSyncPrinterMarksDryRun(t *testing.T) {
	var out bytes.Buffer
	p := newSyncPrinter(&out, core.SyncFromRemote)
	p.event(core.SyncEvent{Kind: core.SyncCopy, Path: "a.txt", DryRun: true})
	p.event(core.SyncEvent{Kind: core.SyncDelete, Path: "b.txt", DryRun: true})
	p.event(core.SyncEvent{Kind: core.SyncPass})
	want := "↓ a.txt  (dry run)\n✗ b.txt  (dry run)\n"
	if out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
}
