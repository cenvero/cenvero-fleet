// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/appsock"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/webui"
)

// What is typed in a shell cannot be checked, so any rule for commands, also one
// that only asks first, keeps every shell closed: `fleet ssh` and the terminals of
// the console and the apps, which say why and what to do.
func TestRulesForCommandsKeepShellsClosed(t *testing.T) {
	dir, fake := setupExecFanout(t, map[string]fakeExecBehavior{"srv-01": {}}, nil)
	launch := webTerminalLauncher(dir, "")
	open := func() error {
		_, err := launch(context.Background(), "srv-01")
		return err
	}
	if err := open(); err != nil {
		t.Fatalf("without rules: %v", err)
	}
	policy, err := core.NewCmdPolicyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	refused := func(name, why string) {
		t.Helper()
		res := runExecFleet(t, dir, "ssh", "srv-01")
		for from, err := range map[string]error{"fleet ssh": res.err, "a terminal": open()} {
			var blocked *webui.TerminalBlockedError
			if !errors.As(err, &blocked) || !strings.Contains(blocked.Message, why) || blocked.Hint == "" || strings.Contains(err.Error(), "\n") {
				t.Errorf("%s, %s: %v", name, from, err)
			}
		}
	}
	if err := policy.SetConfirmPatterns([]string{"reboot"}); err != nil {
		t.Fatal(err)
	}
	refused("a rule that asks first", "0 that never run, 1 that ask first")
	if err := errors.Join(policy.SetConfirmPatterns(nil), policy.SetDenyPatterns([]string{"mkfs"})); err != nil {
		t.Fatal(err)
	}
	refused("a rule for what never runs", "1 that never run, 0 that ask first")
	if err := os.WriteFile(core.CmdPolicyPath(dir), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("rules that cannot be read", "cannot be read")
	if n := fake.calls.Load(); n != 0 {
		t.Errorf("the server was asked %d times", n)
	}

	if !webui.TerminalSupported() {
		return
	}
	// The apps can recognise it.
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if err := app.AddServer(core.ServerRecord{Name: "near", Address: "192.0.2.4", Port: 2222, Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	web, err := newAppWebUI(NewRootCommand(), app)
	if err != nil {
		t.Fatal(err)
	}
	web.ForApp(t.Context(), nil)
	answer := httptest.NewRecorder()
	web.AppHandler(nil).ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/api/term/open?server=near", nil).WithContext(webui.AppConnContext(t.Context(), &appsock.Conn{})))
	var body struct{ Error webui.AppError }
	if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if answer.Code != http.StatusForbidden || body.Error.Code != "blocked" || body.Error.Hint == "" {
		t.Errorf("the app got %d %s", answer.Code, answer.Body)
	}
}
