// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/transport"
)

type streamed struct {
	code        int
	err         error
	out, errOut string
}

func streamExec(t *testing.T, app *App, server string, spec transport.ExecStreamSpec, stdin io.Reader) streamed {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var out, errOut bytes.Buffer
	code, err := app.StreamExec(ctx, server, spec, 0, transport.ExecStdio{Stdin: stdin, Stdout: &out, Stderr: &errOut})
	return streamed{code: code, err: err, out: out.String(), errOut: errOut.String()}
}

// checkStreamedExec runs the commands every kind of connection must get right.
