// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package guards makes changes that go back by themselves unless a person keeps
// them in time: `fleet guard`, `fleet confirm` and `fleet revert`, and the same
// for the apps, for which Keeper also finds out how each one ended. The timer
// and the undo are on the server (core/deadman.go).
package guards

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/pkg/proto"
)

// Exec is the minimal surface the guard engine needs from *core.App, so the
// pure flow can be unit-tested with a fake exec function instead of a live App.
type Exec interface {
	ExecCommand(server, command string) (proto.ExecResult, error)
}

// within runs commands that end with ctx.
type within struct {
	ctx context.Context
	app *core.App
}

func (w within) ExecCommand(server, command string) (proto.ExecResult, error) {
	return w.app.ExecCommandContext(w.ctx, server, command)
}

// arm, confirm, and revert are the pure flows: they build the remote command and
// run it through any Exec (an *App or a fake), so the logic is testable without
// a live controller.

func arm(x Exec, server, id, risky, revert string, secs int) (proto.ExecResult, error) {
	command, err := core.BuildGuardArmCommand(id, risky, revert, secs)
	if err != nil {
		return proto.ExecResult{}, err
	}
	return x.ExecCommand(server, command)
}

func confirm(x Exec, server, id string) (proto.ExecResult, error) {
	command, err := core.BuildGuardConfirmCommand(id)
	if err != nil {
		return proto.ExecResult{}, err
	}
	return x.ExecCommand(server, command)
}

func revert(x Exec, server, id, revertCmd string) (proto.ExecResult, error) {
	command, err := core.BuildGuardRevertCommand(id, revertCmd)
	if err != nil {
		return proto.ExecResult{}, err
	}
	return x.ExecCommand(server, command)
}

// Request is a change that is to go back by itself.
type Request struct {
	Server string
	// Command makes the change and Undo takes it back. Without an undo the
	// timer only logs a warning.
	Command, Undo string
	After         time.Duration
	Title         string // what it is, for people
}

// Prepare records a change before it is made, so that it can be confirmed and
// reverted even if making it fails partway. A request that cannot be carried out
// fails here.
func Prepare(app *core.App, req Request) (core.GuardRecord, error) {
	if req.After.Round(time.Second) <= 0 {
		return core.GuardRecord{}, errors.New("the time after which it goes back must be at least a second")
	}
	// Record the server under its own name, not however it was typed.
	server, err := app.GetServer(req.Server)
	if err != nil {
		return core.GuardRecord{}, err
	}
	store := core.NewGuardStore(app.ConfigDir)
	id, err := store.NextGuardID(server.Name)
	if err != nil {
		return core.GuardRecord{}, err
	}
	rec := core.GuardRecord{
		ID: id, Server: server.Name, Status: core.GuardPending, Title: req.Title,
		RevertCmd: strings.TrimSpace(req.Undo), RiskyCmd: req.Command, RevertAfter: req.After.String(),
		CreatedAt: time.Now().UTC(),
	}
	if _, err := core.BuildGuardArmCommand(id, req.Command, undoOf(rec), int(rec.After()/time.Second)); err != nil {
		return core.GuardRecord{}, err
	}
	if err := store.Put(rec); err != nil {
		return core.GuardRecord{}, err
	}
	return rec, nil
}

// undoOf is what the timer runs. The record stays honest about a change without
// an undo.
func undoOf(rec core.GuardRecord) string {
	if rec.RevertCmd == "" {
		return core.DefaultRevertCommand(rec.ID)
	}
	return rec.RevertCmd
}

// Arm starts the timer on the server and then runs command there, which is that
// of rec unless something else makes the change.
func Arm(ctx context.Context, app *core.App, rec core.GuardRecord, command string) (proto.ExecResult, error) {
	// Audit before running: the arm can run for a long time or kill the
	// session, and the risky command must be on record either way.
	_ = app.Audit("guard.arm.start", rec.Server, fmt.Sprintf("id=%s revert_after=%s command=%q revert_cmd=%q",
		rec.ID, rec.RevertAfter, core.RedactForAudit(app.ConfigDir, rec.RiskyCmd), core.RedactForAudit(app.ConfigDir, rec.RevertCmd)))
	result, err := arm(within{ctx, app}, rec.Server, rec.ID, command, undoOf(rec), int(rec.After()/time.Second))
	_ = app.Audit("guard.arm", rec.Server, armDetails(rec.ID, result, err))
	return result, err
}

// Confirm keeps a change: its timer does nothing any more.
func Confirm(ctx context.Context, app *core.App, rec core.GuardRecord) (proto.ExecResult, error) {
	_ = app.Audit("guard.confirm.start", rec.Server, "id="+rec.ID)
	result, err := confirm(within{ctx, app}, rec.Server, rec.ID)
	_ = app.Audit("guard.confirm", rec.Server, stateDetails(rec.ID, result, err))
	return result, err
}

// Revert takes a change back now.
func Revert(ctx context.Context, app *core.App, rec core.GuardRecord) (proto.ExecResult, error) {
	_ = app.Audit("guard.revert.start", rec.Server, fmt.Sprintf("id=%s revert_cmd=%q", rec.ID, core.RedactForAudit(app.ConfigDir, rec.RevertCmd)))
	result, err := revert(within{ctx, app}, rec.Server, rec.ID, rec.RevertCmd)
	_ = app.Audit("guard.revert", rec.Server, stateDetails(rec.ID, result, err))
	return result, err
}

// outcome renders how a remote guard command ended, for the audit log.
func outcome(result proto.ExecResult, err error) string {
	switch {
	case err != nil:
		return fmt.Sprintf("error=%q", err.Error())
	case result.TimedOut:
		return fmt.Sprintf("exit_code=%d timed_out=true", result.ExitCode)
	default:
		return fmt.Sprintf("exit_code=%d", result.ExitCode)
	}
}

// armDetails records whether the arm armed the revert ("no": the risky command
// did not run; "unknown": no report came back) and how it ended.
func armDetails(id string, result proto.ExecResult, err error) string {
	armed := "unknown"
	if method, reported := core.ParseGuardArm(result.Stdout); reported {
		armed = "no"
		if method != "" {
			armed = method
		}
	}
	return fmt.Sprintf("id=%s armed=%s %s", id, armed, outcome(result, err))
}

// stateDetails records the host state a confirm or revert reported.
func stateDetails(id string, result proto.ExecResult, err error) string {
	state := core.ParseGuardHostState(result.Stdout)
	if state == "" {
		state = "unreported"
	}
	return fmt.Sprintf("id=%s state=%s %s", id, state, outcome(result, err))
}

func succeeded(result proto.ExecResult) bool { return result.ExitCode == 0 && !result.TimedOut }

// AfterArm, AfterConfirm and AfterRevert return the status a change has after
// the server's answer, or "" when it is what it was.

func AfterArm(result proto.ExecResult) core.GuardStatus {
	if method, reported := core.ParseGuardArm(result.Stdout); reported && method == "" {
		return core.GuardFailed
	}
	return ""
}

func AfterConfirm(result proto.ExecResult) core.GuardStatus {
	switch core.ParseGuardHostState(result.Stdout) {
	case core.GuardHostConfirmed, core.GuardHostLegacy:
		if succeeded(result) {
			return core.GuardConfirmed
		}
	case core.GuardHostFired, core.GuardHostReverted:
		return core.GuardReverted
	case core.GuardHostAborted:
		return core.GuardFailed
	}
	return ""
}

func AfterRevert(result proto.ExecResult) core.GuardStatus {
	switch core.ParseGuardHostState(result.Stdout) {
	case core.GuardHostLegacy, core.GuardHostUnknown:
		if succeeded(result) {
			return core.GuardReverted
		}
	case core.GuardHostReverting, core.GuardHostFired, core.GuardHostReverted:
		// Also when its undo failed: the host holds the claim now, so neither
		// the timer nor another revert will run the undo again.
		return core.GuardReverted
	case core.GuardHostConfirmed:
		return core.GuardConfirmed
	case core.GuardHostAborted:
		return core.GuardFailed
	}
	return ""
}

// Shown is result as it may be shown: without the marker lines the host reports
// its state with, and passed through the redaction policy.
func Shown(configDir string, result proto.ExecResult) proto.ExecResult {
	redact := func(text string) string {
		if text == "" {
			return ""
		}
		return core.RedactForAudit(configDir, text)
	}
	result.Stdout = redact(core.StripGuardMarker(result.Stdout))
	result.Stderr = redact(result.Stderr)
	return result
}

// Message summarizes a remote result for an error: the exit code, a timeout,
// and the first output the command produced.
func Message(result proto.ExecResult) string {
	msg := strings.TrimSpace(result.Stderr)
	if msg == "" {
		msg = strings.TrimSpace(result.Stdout)
	}
	status := fmt.Sprintf("exit %d", result.ExitCode)
	if result.TimedOut {
		status += ", timed out"
	}
	if msg == "" {
		return status
	}
	return status + ": " + msg
}
