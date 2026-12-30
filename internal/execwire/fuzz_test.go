// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package execwire

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"
)

// Both sides read frames of the other one. Broken ones end the call, soon and without
// a panic, and never give out more than was sent.
func FuzzFrames(f *testing.F) {
	f.Add([]byte{0, 0, 0, 0, 0})
	f.Add([]byte{1, 0, 0, 0, 1, 'x', 2, 0, 0, 0, 4, 0, 0, 0, 1})
	f.Add([]byte{3, 0xff, 0xff, 0xff, 0xff})
	for k := range byte(12) {
		f.Add([]byte{k, 0, 0, 0, 4, 0, 0, 1, 0, k, 0, 0, 0, 0})
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			var out bytes.Buffer
			_, _ = Run(bytes.NewReader(data), io.Discard, Stdio{Stdin: bytes.NewReader(nil), Stdout: &out, Stderr: &out})
			if out.Len() > len(data) {
				t.Errorf("%d bytes came out of %d", out.Len(), len(data))
			}
			_, _ = Serve(context.Background(), bytes.NewReader(data), io.Discard, func(_ context.Context, stdio Stdio) (int, error) {
				n, _ := io.Copy(io.Discard, stdio.Stdin)
				if n > int64(len(data)) {
					t.Errorf("%d bytes of input came out of %d", n, len(data))
				}
				return 0, nil
			})
		}()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatalf("it does not end: %x", data)
		}
	})
}
