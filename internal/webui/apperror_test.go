// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// What a handler says about an error reaches the app, wherever it is.
func TestAppErrorKeepsWhereAMistakeIs(t *testing.T) {
	for body, want := range map[string]string{
		`{"error":{"code":"bad-playbook","message":"no","hint":"so","step":0,"field":"to"}}`: `{"error":{"code":"bad-playbook","message":"no","hint":"so","step":0,"field":"to"}}`,
		`{"error":{"code":"bad-playbook","message":"no","field":"inputs.0.name"}}`:           `{"error":{"code":"bad-playbook","message":"no","field":"inputs.0.name"}}`,
		`{"error":"plain"}`: `{"error":{"code":"bad-request","message":"plain"}}`,
		"text":              `{"error":{"code":"bad-request","message":"text"}}`,
	} {
		recorder := httptest.NewRecorder()
		w := &appErrorWriter{ResponseWriter: recorder}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(body))
		w.finish()
		if got := strings.TrimSpace(recorder.Body.String()); got != want {
			t.Errorf("%s: %s", body, got)
		}
	}
}
