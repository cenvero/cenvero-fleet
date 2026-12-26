// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/pkg/proto"
)

// scriptedGuardHost is an in-process agent for server "web" that answers each
// guard command with the next scripted result and records what it was sent.
type scriptedGuardHost struct {
	mu       sync.Mutex
	replies  []guardReply
	commands []string
}

type guardReply struct {
	result proto.ExecResult
	err    error
}

func (h *scriptedGuardHost) call(_ context.Context, _ string, env proto.Envelope) (proto.Envelope, error) {
	payload, err := proto.DecodePayload[proto.ExecPayload](env.Payload)
	if err != nil {
		return proto.Envelope{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.commands = append(h.commands, payload.Command)
	if len(h.replies) == 0 {
		return proto.Envelope{}, errors.New("test: no scripted reply")
	}
	reply := h.replies[0]
	h.replies = h.replies[1:]
	if reply.err != nil {
		return proto.Envelope{}, reply.err
	}
	return proto.Envelope{Payload: reply.result}, nil
}

func (h *scriptedGuardHost) reply(results ...guardReply) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.replies = append(h.replies, results...)
}

func setupGuardCLI(t *testing.T) (string, *scriptedGuardHost) {
	t.Helper()
	dir, _ := setupExecFanout(t, map[string]fakeExecBehavior{"web": {}}, nil)
	host := &scriptedGuardHost{}
	openAppHook = func(a *core.App) { a.ReverseRPCContext = host.call }
	return dir, host
}

func guardStatus(t *testing.T, dir, id string) core.GuardStatus {
	t.Helper()
	rec, ok := core.NewGuardStore(dir).Get(id)
	if !ok {
		t.Fatalf("guard %s not recorded", id)
	}
	return rec.Status
}

func requireGuardAudit(t *testing.T, dir, action string, details ...string) {
	t.Helper()
	for _, e := range cliAudit(t, dir, action) {
		ok := e.Target == "web" && e.Operator != ""
		for _, d := range details {
			ok = ok && strings.Contains(e.Details, d)
		}
		if ok {
			return
		}
	}
	t.Errorf("missing audit %s with %q; have %+v", action, details, cliAudit(t, dir, action))
}

var guardArgs = []string{"guard", "web", "--revert-after", "1m", "--revert-cmd", "ufw disable", "ufw", "enable"}

// FND-0596: guard and confirm write an audit entry before they run and one
// with the outcome; the host's report line is not shown as command output.
func TestGuardCLIArmAndConfirmAreAudited(t *testing.T) {
	dir, host := setupGuardCLI(t)
	host.reply(guardReply{result: proto.ExecResult{Stdout: "fleet-guard:armed:systemd-timer\nrisky output\n"}})
	r := runExecFleet(t, dir, guardArgs...)
	if r.err != nil {
		t.Fatalf("guard: %v\n%s", r.err, r.combined)
	}
	for _, want := range []string{"risky output", "guard armed: id=web-1 server=web", "method=systemd-timer", "fleet confirm web-1"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("guard output missing %q:\n%s", want, r.stdout)
		}
	}
	if strings.Contains(r.combined, "fleet-guard:armed") {
		t.Errorf("the report line should not be printed:\n%s", r.combined)
	}
	if len(host.commands) != 1 || !strings.Contains(host.commands[0], "sh -c 'ufw enable'") {
		t.Fatalf("unexpected commands: %q", host.commands)
	}
	requireGuardAudit(t, dir, "guard.arm.start", "id=web-1", `command="ufw enable"`, `revert_cmd="ufw disable"`, "revert_after=1m0s")
	requireGuardAudit(t, dir, "guard.arm", "id=web-1", "armed=systemd-timer", "exit_code=0")

	host.reply(guardReply{result: proto.ExecResult{Stdout: "fleet-guard:state:confirmed\n"}})
	r = runExecFleet(t, dir, "confirm", "web-1")
	if r.err != nil || !strings.Contains(r.stdout, "guard web-1 confirmed on web") {
		t.Fatalf("confirm: err=%v\n%s", r.err, r.combined)
	}
	if got := guardStatus(t, dir, "web-1"); got != core.GuardConfirmed {
		t.Errorf("status = %s, want confirmed", got)
	}
	requireGuardAudit(t, dir, "guard.confirm.start", "id=web-1")
	requireGuardAudit(t, dir, "guard.confirm", "id=web-1", "state=confirmed", "exit_code=0")
}

// FND-0452: a failed risky command leaves the revert armed. The CLI fails, but
// still prints the guard id and how to confirm or revert it, and says the
// revert is armed.
func TestGuardCLIFailedRiskyCommandShowsTheArmedGuard(t *testing.T) {
	dir, host := setupGuardCLI(t)
	host.reply(guardReply{result: proto.ExecResult{Stdout: "fleet-guard:armed:setsid\n", Stderr: "ufw: boom\n", ExitCode: 2}})
	r := runExecFleet(t, dir, guardArgs...)
	if r.err == nil {
		t.Fatalf("a failed risky command must fail the guard command:\n%s", r.combined)
	}
	if !strings.Contains(r.err.Error(), "IS armed") || !strings.Contains(r.err.Error(), "fleet confirm web-1") {
		t.Errorf("error should say the revert is armed and how to confirm: %v", r.err)
	}
	for _, want := range []string{"guard armed: id=web-1", "fleet confirm web-1", "fleet revert web-1"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("output missing %q:\n%s", want, r.stdout)
		}
	}
	if got := guardStatus(t, dir, "web-1"); got != core.GuardPending {
		t.Errorf("status = %s, want pending", got)
	}
	requireGuardAudit(t, dir, "guard.arm", "armed=setsid", "exit_code=2")
}

// FND-0452: an arm that could not arm the revert did not run the risky
// command; that is reported as such, and the guard is marked failed so it
// cannot be confirmed or reverted.
func TestGuardCLINotArmedMarksTheGuardFailed(t *testing.T) {
	dir, host := setupGuardCLI(t)
	host.reply(guardReply{result: proto.ExecResult{
		Stdout:   "fleet-guard:not-armed\n",
		Stderr:   "fleet-guard: could not arm the automatic revert; the risky command was NOT run\n",
		ExitCode: 1,
	}})
	r := runExecFleet(t, dir, guardArgs...)
	if r.err == nil || !strings.Contains(r.err.Error(), "risky command was NOT run") {
		t.Fatalf("guard should fail as not armed: %v\n%s", r.err, r.combined)
	}
	if got := guardStatus(t, dir, "web-1"); got != core.GuardFailed {
		t.Errorf("status = %s, want failed", got)
	}
	requireGuardAudit(t, dir, "guard.arm", "armed=no", "exit_code=1")
	if r = runExecFleet(t, dir, "confirm", "web-1"); r.err == nil || len(host.commands) != 1 {
		t.Errorf("a failed guard must not be confirmed (err=%v, commands=%d)", r.err, len(host.commands))
	}
}

// FND-0448: when the session is lost while arming, the revert may be armed;
// the CLI says so, prints the id, and keeps the guard pending.
func TestGuardCLILostSessionKeepsTheGuardPending(t *testing.T) {
	dir, host := setupGuardCLI(t)
	host.reply(guardReply{err: errors.New("channel closed")})
	r := runExecFleet(t, dir, guardArgs...)
	if r.err == nil {
		t.Fatal("a lost session must fail the guard command")
	}
	if !strings.Contains(r.stderr, "may be armed") || !strings.Contains(r.stdout, "fleet confirm web-1") {
		t.Errorf("should say the revert may be armed and print the id:\n%s", r.combined)
	}
	if got := guardStatus(t, dir, "web-1"); got != core.GuardPending {
		t.Errorf("status = %s, want pending", got)
	}
	requireGuardAudit(t, dir, "guard.arm.start", "id=web-1")
	requireGuardAudit(t, dir, "guard.arm", "armed=unknown", "channel closed")
}

// FND-0449: a confirm after the revert fired fails and records the guard as
// reverted, not confirmed.
func TestGuardCLIConfirmAfterTheRevertFiredFails(t *testing.T) {
	dir, host := setupGuardCLI(t)
	host.reply(
		guardReply{result: proto.ExecResult{Stdout: "fleet-guard:armed:systemd-timer\n"}},
		guardReply{result: proto.ExecResult{Stdout: "fleet-guard:state:fired\n", Stderr: "fleet-guard: too late\n", ExitCode: 3}},
	)
	if r := runExecFleet(t, dir, guardArgs...); r.err != nil {
		t.Fatalf("guard: %v", r.err)
	}
	r := runExecFleet(t, dir, "confirm", "web-1")
	if r.err == nil || !strings.Contains(r.err.Error(), "too late") {
		t.Fatalf("confirm after the fire must fail as too late: %v\n%s", r.err, r.combined)
	}
	if strings.Contains(r.stdout, "auto-revert cancelled") {
		t.Errorf("must not claim the revert was cancelled:\n%s", r.stdout)
	}
	if got := guardStatus(t, dir, "web-1"); got != core.GuardReverted {
		t.Errorf("status = %s, want reverted", got)
	}
	requireGuardAudit(t, dir, "guard.confirm", "state=fired", "exit_code=3")
}

// `fleet revert` after the timer fired runs nothing and succeeds; an undo that
// fails is reported and the guard is not left pending for a second run.
func TestGuardCLIRevertOutcomes(t *testing.T) {
	dir, host := setupGuardCLI(t)
	host.reply(
		guardReply{result: proto.ExecResult{Stdout: "fleet-guard:armed:systemd-timer\n"}},
		guardReply{result: proto.ExecResult{Stdout: "fleet-guard:state:fired\n", ExitCode: 3}},
	)
	if r := runExecFleet(t, dir, guardArgs...); r.err != nil {
		t.Fatalf("guard: %v", r.err)
	}
	r := runExecFleet(t, dir, "revert", "web-1")
	if r.err != nil || !strings.Contains(r.stdout, "already ran") {
		t.Fatalf("revert after the fire: err=%v\n%s", r.err, r.combined)
	}
	if got := guardStatus(t, dir, "web-1"); got != core.GuardReverted {
		t.Errorf("status = %s, want reverted", got)
	}
	requireGuardAudit(t, dir, "guard.revert.start", "id=web-1", `revert_cmd="ufw disable"`)
	requireGuardAudit(t, dir, "guard.revert", "state=fired")

	host.reply(
		guardReply{result: proto.ExecResult{Stdout: "fleet-guard:armed:systemd-timer\n"}},
		guardReply{result: proto.ExecResult{Stdout: "fleet-guard:state:reverting\n", Stderr: "ufw: failed\n", ExitCode: 5}},
	)
	if r := runExecFleet(t, dir, guardArgs...); r.err != nil {
		t.Fatalf("guard: %v", r.err)
	}
	r = runExecFleet(t, dir, "revert", "web-2")
	if r.err == nil || !strings.Contains(r.err.Error(), "exit 5") || !strings.Contains(r.err.Error(), "will not be run again") {
		t.Fatalf("a failed undo must be reported: %v", r.err)
	}
	if got := guardStatus(t, dir, "web-2"); got != core.GuardReverted {
		t.Errorf("status = %s, want reverted", got)
	}
	requireGuardAudit(t, dir, "guard.revert", "id=web-2", "state=reverting", "exit_code=5")
}
