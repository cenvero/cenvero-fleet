// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/cenvero/fleet/pkg/proto"
)

// #98: "path must be absolute" did not say which path arrived, so an operator
// could not see that their shell had rewritten it.
func TestNotAbsoluteErrorsNameThePath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fm := NewFileManager()
	// Not absolute on any system, and with a terminal escape in it.
	const sent = "Program Files/Git/etc/\x1b[2Jhosts"
	const shown = `"Program Files/Git/etc/\x1b[2Jhosts"`
	long := strings.Repeat("a", 5000)
	for name, call := range map[string]func(path string) error{
		"stat":  func(p string) error { _, err := fm.Stat(ctx, proto.FileStatPayload{Path: p}); return err },
		"mkdir": func(p string) error { _, err := fm.Mkdir(ctx, proto.FileMkdirPayload{Path: p}); return err },
		"delete": func(p string) error {
			_, err := fm.Delete(ctx, proto.FileDeletePayload{Path: p})
			return err
		},
		"edit": func(p string) error { _, err := resolveEditTarget(p); return rpcAsError(err) },
		"log": func(p string) error {
			_, err := defaultLogReader().Read(ctx, proto.LogReadPayload{Path: p})
			return err
		},
	} {
		err := call(sent)
		if err == nil || !strings.Contains(err.Error(), "must be absolute") || !strings.Contains(err.Error(), shown) {
			t.Errorf("%s: %v, want the path shown as %s", name, err, shown)
		}
		if err := call(long); err == nil || len(err.Error()) > 1000 {
			t.Errorf("%s: an endless path was not shortened (%d bytes)", name, len(err.Error()))
		}
	}
}

// rpcAsError keeps a nil *RPCError from becoming a non-nil error.
func rpcAsError(err *RPCError) error {
	if err == nil {
		return nil
	}
	return err
}
