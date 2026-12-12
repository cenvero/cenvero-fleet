// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package webui

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// FND-0651: terminal input over maxTermInputBytes is refused with 413 and the
// session keeps working.
func TestTerminalInputSizeLimit(t *testing.T) {
	s, base, _ := newTermServer(t)
	id := openTerm(t, s, base, "web")
	tr := followTerm(t, s, base, id)
	tr.waitFor(t, "ready on web (tty=true)")
	if code, body := termPost(t, s, base, "/api/term/input", url.Values{"id": {id}}, strings.Repeat("a", maxTermInputBytes+1)); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("input over the limit: %d %s, want 413", code, body)
	}
	if code, body := termPost(t, s, base, "/api/term/input", url.Values{"id": {id}}, "after the limit\r"); code != http.StatusNoContent {
		t.Fatalf("input after a refused one: %d %s", code, body)
	}
	tr.waitFor(t, "got:after the limit")
}
