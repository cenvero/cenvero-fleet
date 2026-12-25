// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// sizeChannel records the window sizes it is sent.
type sizeChannel struct {
	ssh.Channel
	sizes chan windowSize
}

func (c sizeChannel) SendRequest(name string, _ bool, payload []byte) (bool, error) {
	var p windowChangePayload
	if name == "window-change" && ssh.Unmarshal(payload, &p) == nil {
		c.sizes <- windowSize{p.Columns, p.Rows}
	}
	return true, nil
}

// #97: a size that changed while the session was being set up is sent at once,
// every later change follows, and nothing is sent for a size the server has or
// one that cannot be read.
func TestWatchWindowResize(t *testing.T) {
	t.Parallel()
	var now atomic.Value
	now.Store(windowSize{216, 60}) // it was 80x24 when the terminal was opened
	ch := sizeChannel{sizes: make(chan windowSize, 8)}
	changed, done, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		watchWindowResize(ch, windowSize{80, 24}, func() windowSize { return now.Load().(windowSize) }, changed, done)
	}()
	want := func(size windowSize) {
		t.Helper()
		select {
		case got := <-ch.sizes:
			if got != size {
				t.Fatalf("sent %v, want %v", got, size)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("size %v was not sent", size)
		}
	}
	want(windowSize{216, 60})
	changed <- struct{}{} // unchanged
	now.Store(windowSize{})
	changed <- struct{}{} // not known
	now.Store(windowSize{120, 40})
	changed <- struct{}{}
	want(windowSize{120, 40})
	close(done)
	<-ended
	if n := len(ch.sizes); n != 0 {
		t.Fatalf("%d more sizes were sent", n)
	}
}
