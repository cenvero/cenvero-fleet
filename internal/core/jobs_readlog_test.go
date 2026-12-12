// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"strings"
	"testing"
)

// The completion marker never shows, even when a read ends in the middle of
// it; such a partial marker (or the newline that may begin one) is read again
// next time instead.
func TestStreamJobLogHoldsBackAPartialMarker(t *testing.T) {
	const nonce = "abc123"
	marker := jobExitMarker + nonce + ":"
	cases := []struct {
		data, out string
		consumed  int
		saw       bool
	}{
		{"line\n", "line", 4, false},
		{"line\n\n" + marker[:4], "line\n", 5, false},
		{"line\n\n" + marker + "0", "line\n", 5, false},
		{"line\n\n" + marker + "0\n", "line\n", len("line\n\n" + marker + "0\n"), true},
		{"a\n" + marker + "x\nb\n", "a\n" + marker + "x\nb", len("a\n" + marker + "x\nb"), false},
		{"progress 50%", "progress 50%", 12, false},
	}
	for _, tc := range cases {
		out, consumed, saw := streamJobLog(tc.data, nonce)
		if out != tc.out || consumed != tc.consumed || saw != tc.saw {
			t.Errorf("streamJobLog(%q) = %q, %d, %v; want %q, %d, %v", tc.data, out, consumed, saw, tc.out, tc.consumed, tc.saw)
		}
	}
	// Read piece by piece, the stream is the log without its marker.
	log := "first\nsecond\n\n" + marker + "3\n"
	var shown strings.Builder
	pos := 0
	for step := 1; pos < len(log); {
		end := min(pos+step, len(log))
		out, consumed, _ := streamJobLog(log[pos:end], nonce)
		shown.WriteString(out)
		if consumed == 0 {
			step++
			continue
		}
		pos += consumed
		step = 1
	}
	if got := shown.String(); got != stripExitMarker(log, nonce) {
		t.Fatalf("streamed %q, want %q", got, stripExitMarker(log, nonce))
	}
}

func TestParseJobLogReply(t *testing.T) {
	chunk, sent, data, err := parseJobLogReply("motd\n" + jobLogHeader + "100:40:3\nabc")
	if err != nil || chunk.Size != 100 || chunk.Start != 40 || sent != 3 || data != "abc" {
		t.Fatalf("got %+v %d %q %v", chunk, sent, data, err)
	}
	if chunk, _, _, err := parseJobLogReply(jobLogHeader + "nolog\n"); err != nil || !chunk.Missing {
		t.Fatalf("missing log: %+v %v", chunk, err)
	}
	for _, bad := range []string{"", "nothing\n", jobLogHeader + "x:1:1\n", jobLogHeader + "1:1\n", jobLogHeader + "-1:0:0\n"} {
		if _, _, _, err := parseJobLogReply(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}
