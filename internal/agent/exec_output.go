// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"io"
	"os"
	"sync/atomic"
	"time"
)

// shellDrainWait is how long the terminal of a session whose shell has exited
// must sit with nothing to read before the session ends anyway. A job the
// shell left running (`cmd &`, then `exit`) keeps the terminal open; the
// client still gets the shell's exit status. Output still being delivered to
// a slow client is never cut off.
const shellDrainWait = 500 * time.Millisecond

// waitDrained waits until a terminal or pipe whose command has exited has
// nothing left to read. It returns true when done closes (its reader reached the
// end), and false when the reader has waited in one read for the whole of idle
// and waiting finds nothing there either: something still holds it open but
// writes nothing. Output still flowing, or still being delivered to a slow
// client, is waited for.
//
// reads is counted up before and after every read. Seeing the same odd number
// at both ends of a period means that one read lasted all of it. (Asking only
// whether a read is waiting now took one that had just begun, after a slow
// delivery, for an idle terminal, and cut the output off.) On a busy machine a
// reader may also not get to run for that long, hence waiting.
func waitDrained(done <-chan struct{}, reads *atomic.Uint64, idle time.Duration, waiting func() bool) bool {
	last := reads.Load()
	for {
		timer := time.NewTimer(idle)
		select {
		case <-done:
			timer.Stop()
			return true
		case <-timer.C:
		}
		now := reads.Load()
		if now == last && now%2 == 1 && !waiting() {
			return false
		}
		last = now
	}
}

// forwardedOutput is one of a command's output streams on its way to the client.
//
// Its pipe is not one that os/exec makes: that would either be waited for as
// long as anything the command left behind holds it open, or be closed while a
// slow client is still being sent the last output.
type forwardedOutput struct {
	from  *os.File
	reads atomic.Uint64 // see waitDrained
	done  chan struct{}
}

// forwardOutput copies from to w until its end. After a failed write it keeps
// reading, so a command that is being ended is not stuck writing.
func forwardOutput(w io.Writer, from *os.File) *forwardedOutput {
	f := &forwardedOutput{from: from, done: make(chan struct{})}
	go func() {
		defer close(f.done)
		buf := make([]byte, 64*1024)
		failed := false
		for {
			f.reads.Add(1)
			n, err := from.Read(buf)
			f.reads.Add(1)
			if n > 0 && !failed {
				_, werr := w.Write(buf[:n])
				failed = werr != nil
			}
			if err != nil {
				return
			}
		}
	}()
	return f
}

// drain returns once the client has been sent all output of a command that has
// exited.
func (f *forwardedOutput) drain() {
	if !waitDrained(f.done, &f.reads, shellDrainWait, func() bool { return hasInput(f.from) }) {
		_ = f.from.Close() // held open by something the command left behind
		<-f.done
	}
}
