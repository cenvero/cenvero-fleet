// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package playbook

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
	"github.com/cenvero/fleet/internal/serverwork"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/internal/transport"
)

// auditFile is what changes of files by a step are in the audit log as.
const auditFile = "playbook.file"

// content is what the file of a step has to contain on this server. secret
// says that a secret is in it.
func (d *doer) content() (data []byte, secret bool, err error) {
	data = []byte(d.step.text("text"))
	if from := d.step.text("from"); from != "" {
		data = d.r.p.files[from]
	}
	if on, _ := d.step.toggle("values"); !on {
		return data, false, nil
	}
	values := map[string]string{}
	for name, value := range d.s.values {
		values[name] = value
	}
	for name, value := range d.r.secrets {
		values[name] = value
	}
	for _, m := range placeholder.FindAllSubmatch(data, -1) {
		if _, ok := d.r.secrets[string(m[1])]; ok {
			secret = true
		}
	}
	filled, missing := fill(string(data), values)
	if missing != "" {
		return nil, false, errors.New(d.s.without(missing))
	}
	return []byte(filled), secret, nil
}

// file puts a file on the server. It is written beside the old one and takes
// its place in one piece, so there is never half a file, and it keeps the old
// one's owner and permissions unless the step names others.
func (d *doer) file() outcome {
	to, owner, group := d.step.text("to"), d.step.text("owner"), d.step.text("group")
	if d.s.goos == "windows" && d.step.text("mode")+owner+group != "" {
		return impossible("Permissions, owner and group cannot be set on Windows")
	}
	data, secret, err := d.content()
	if err != nil {
		return impossible(err.Error())
	}
	var mode uint32
	if text := d.step.text("mode"); text != "" {
		n, _ := strconv.ParseUint(text, 8, 32)
		mode = uint32(n)
	}
	app := d.r.e.app
	look, err := app.EditRemoteFile(d.s.name, core.EditRequest{Path: to, Replace: true, Content: data, DryRun: true})
	if core.EditErrorCode(err) == "not_found" {
		return d.newFile(to, data, mode, secret)
	}
	if err != nil {
		return d.fileFailure(err, false)
	}
	setMode := mode != 0 && look.Mode&0o7777 != mode
	setOwner := false
	if owner != "" && owner != look.Owner || group != "" && group != look.Group {
		same, failure := d.sameNumbers(to, look.Owner, owner, look.Group, group)
		if failure != nil {
			return *failure
		}
		setOwner = !same
	}
	diff := look.Diff
	if look.DiffTruncated {
		diff += "\n…"
	}
	var parts, would []string
	if look.Changed {
		parts, would = append(parts, "Replaced the file"), append(would, "replace the file")
	}
	if setMode {
		parts = append(parts, fmt.Sprintf("changed its permissions from %04o to %04o", look.Mode&0o7777, mode))
		would = append(would, fmt.Sprintf("change its permissions from %04o to %04o", look.Mode&0o7777, mode))
	}
	if setOwner {
		parts, would = append(parts, "gave it to "+ownerName(owner, group)), append(would, "give it to "+ownerName(owner, group))
	}
	if len(parts) == 0 {
		return ok("Already as it should be")
	}
	if d.trial {
		o := changed("Would " + andList(would))
		o.diff = diff
		return o
	}
	if d.ctx.Err() != nil {
		return d.stopped()
	}

	was := former{path: to, mode: look.Mode & 0o7777, owner: look.Owner, group: look.Group, sum: look.NewSHA256}
	if look.Changed {
		var before bytes.Buffer
		if _, err := app.CatRemoteFile(d.s.name, to, &before); err != nil {
			return d.fileFailure(err, false)
		}
		if digestOf(before.Bytes()) != look.OldSHA256 {
			return failed("Something else is changing this file at the moment", "")
		}
		if err := was.keep(d.r, before.Bytes()); err != nil {
			return failed("The former file could not be kept, so nothing was changed", err.Error())
		}
	}
	var o outcome
	fail := func(err error, changedSomething bool) outcome {
		f := d.fileFailure(err, look.Changed)
		if changedSomething {
			f.back = was.back(d)
		}
		f.diff = diff
		return f
	}
	touched := false
	if narrow := look.Mode & 0o7777 & mode; setMode && look.Changed && narrow != look.Mode&0o7777 {
		// What others must not read any more is not shown to them for a moment.
		if err := app.ChmodPath(d.s.name, to, fmt.Sprintf("%04o", narrow|look.Mode&0o200)); err != nil {
			return fail(err, false)
		}
		touched, was.chmod = true, true
	}
	if look.Changed {
		if _, err := app.EditRemoteFile(d.s.name, core.EditRequest{Path: to, Replace: true, Content: data, BaseSHA256: look.OldSHA256, AuditAs: auditFile}); err != nil {
			f := fail(err, touched)
			if f.unsure {
				was.written = true
				f.back = was.back(d) // which looks first
			}
			return f
		}
		touched, was.written = true, true
	}
	if setOwner {
		if failure := d.setOwner(owner, group, to); failure != nil {
			o = *failure
			if touched {
				o.back = was.back(d)
			}
			o.diff = diff
			return o
		}
		touched, was.chown = true, true
	}
	if setMode || was.chown && mode != 0 { // a new owner takes special permissions away
		if err := app.ChmodPath(d.s.name, to, fmt.Sprintf("%04o", mode)); err != nil {
			return fail(err, touched)
		}
		was.chmod = true
	}
	message := andList(parts)
	o = changed(strings.ToUpper(message[:1]) + message[1:])
	o.diff, o.back = diff, was.back(d)
	return o
}

// newFile makes a file that is not there yet.
func (d *doer) newFile(to string, data []byte, mode uint32, secret bool) outcome {
	owner, group := d.step.text("owner"), d.step.text("group")
	if mode == 0 {
		if mode = 0o644; secret { // nobody said so, but a secret is not for everybody
			mode = 0o600
		}
	}
	first := mode
	if owner+group != "" {
		first = mode & 0o600 // until it belongs to the right one
	}
	app := d.r.e.app
	folder := to[:max(strings.LastIndexAny(to, `/\`), 0)]
	if d.s.goos == "windows" || folder == "" {
		folder += to[len(folder) : len(folder)+1] // C:\ and / are folders with it
	}
	if _, err := app.StatRemoteFile(d.s.name, folder); core.EditErrorCode(err) != "" {
		if d.trial && d.s.wouldChange {
			return changed("Would make the file, once a step before this one has made its folder")
		}
		return failed("There is no folder for "+to, err.Error())
	} else if err != nil {
		return d.fileFailure(err, false)
	}
	request := core.EditRequest{Path: to, Replace: true, Create: true, Content: data, Mode: max(first, 0o200), DryRun: true, AuditAs: auditFile}
	look, err := app.EditRemoteFile(d.s.name, request)
	if err != nil {
		return d.fileFailure(err, false)
	}
	diff := look.Diff
	if look.DiffTruncated {
		diff += "\n…"
	}
	if d.trial {
		o := changed("Would make the file")
		o.diff = diff
		return o
	}
	if d.ctx.Err() != nil {
		return d.stopped()
	}
	request.DryRun = false
	was := former{path: to, isNew: true, written: true, sum: digestOf(data)}
	if _, err := app.EditRemoteFile(d.s.name, request); err != nil {
		o := d.fileFailure(err, true)
		if o.unsure {
			o.back = was.back(d)
		}
		return o
	}
	o := changed("Made the file")
	if owner+group != "" {
		if failure := d.setOwner(owner, group, to); failure != nil {
			o = *failure
			o.back = was.back(d)
			return o
		}
		o.message += " and gave it to " + ownerName(owner, group)
	}
	if first != mode || request.Mode != first {
		if err := app.ChmodPath(d.s.name, to, fmt.Sprintf("%04o", mode)); err != nil {
			o = d.fileFailure(err, false)
		}
	}
	o.back, o.diff = was.back(d), diff
	return o
}

func ownerName(owner, group string) string {
	if owner != "" && group != "" {
		return owner + " and the group " + group
	}
	return cmp.Or(owner, "the group "+group)
}

// sameNumbers reports whether a file belongs to an owner and a group that are
// given as numbers, although the agent says their names.
func (d *doer) sameNumbers(to, isOwner, owner, isGroup, group string) (bool, *outcome) {
	number := func(is, wanted string) bool { return is == wanted || wanted == "" || isNumber(wanted) }
	if !number(isOwner, owner) || !number(isGroup, group) {
		return false, nil
	}
	ctx, cancel := d.attempt()
	defer cancel()
	a := d.own(ctx, tasks.OwnerNumbers(to), "look whose "+to+" is")
	if a.err != nil {
		o := d.notBegun(a)
		return false, &o
	}
	user, team, _ := strings.Cut(strings.TrimSpace(a.Stdout), " ")
	return (owner == "" || owner == isOwner || owner == user) && (group == "" || group == isGroup || group == team), nil
}

func isNumber(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }

func (d *doer) setOwner(owner, group, to string) *outcome {
	ctx, cancel := d.attempt()
	defer cancel()
	a := d.own(ctx, tasks.SetOwner(owner, group, to), "give "+to+" to "+ownerName(owner, group))
	switch {
	case a.err != nil:
		return &a.failure
	case a.ExitCode != 0:
		o := problem("It could not be given to "+ownerName(owner, group), output(a.ExecResult))
		if strings.Contains(a.Stderr, "invalid") || strings.Contains(a.Stderr, "unknown") || strings.Contains(a.Stderr, "illegal") {
			o.message = "There is no " + strings.Replace(ownerName(owner, group), " and the group ", " or no group ", 1) + " on the server"
		}
		return &o
	}
	return nil
}

// fileFailure says in plain words why a file could not be read or written.
// writing: it may have been written although there was no answer.
func (d *doer) fileFailure(err error, writing bool) outcome {
	o := failed("The file could not be written", err.Error())
	switch code := core.EditErrorCode(err); code {
	case "permission_denied", "not_permitted":
		o.message = "The agent may not write this file"
	case "not_regular":
		o.message = "There is something at this place that is not a file"
	case "file_too_large":
		o.message = "The file there is too large to be replaced"
	case "hard_linked":
		o.message = "The file there has several names (hard links), so it is left alone"
	case "edit_conflict", "exists":
		o.message = "Something else is changing this file at the moment"
	case "cannot_replace":
		o.message = "The file is of a kind that cannot be replaced there"
	case "no_space":
		o.message = "The disk is full"
	case "":
		switch {
		case errors.Is(err, core.ErrEditUnsupported):
			return impossible("Needs a newer agent")
		case transport.RequestNotSent(err), !writing && serverwork.WhyNoAnswer(err.Error()) == serverwork.NoAnswer:
			o.status, o.message = runs.StatusUnreachable, serverwork.WhyNoAnswer(err.Error())
		case serverwork.WhyNoAnswer(err.Error()) == serverwork.NoAnswer:
			o.message, o.unsure = "The connection was lost, so it is not known whether the file was written", true
		}
	default:
		text := err.Error()
		if reason := tasks.Reason(text, ""); reason != "" && !strings.Contains(reason, "update") {
			o.message = reason
		} else if strings.Contains(text, "ermission denied") || strings.Contains(text, "not permitted") {
			o.message = "The agent may not write there"
		}
	}
	return o
}

// former is a file as it was before a step.
type former struct {
	path         string
	isNew        bool   // there was none
	kept         string // where its content is kept on this computer
	mode         uint32
	owner, group string
	sum          string // of what the step wrote
	// What the step did to it.
	written, chown, chmod bool
}

// keep saves the content in the run's folder, which only the user can read.
// It is deleted when the run has ended; the undo history of `fleet file edit`
// has it as well.
func (f *former) keep(r *running, data []byte) (err error) {
	f.kept, err = r.keepFile(data)
	return err
}

// back returns the function that brings the former file back. A file that was
// changed by something else since is left alone.
func (f former) back(d *doer) func(context.Context) runs.Undo {
	return func(ctx context.Context) runs.Undo {
		app := d.r.e.app
		undoFailed := func(err error) runs.Undo {
			message := d.fileFailure(err, false).message
			if core.EditErrorCode(err) == "edit_conflict" {
				message = "it was changed by something else since, so it was left alone"
			}
			return runs.Undo{Status: runs.UndoFailed, Message: "The former file could not be brought back: " + message, Detail: err.Error()}
		}
		if f.isNew {
			// An edit that changes nothing checks that it is still the same file.
			_, err := app.EditRemoteFile(d.s.name, core.EditRequest{Path: f.path, Replace: true, BaseSHA256: f.sum, DryRun: true})
			switch code := core.EditErrorCode(err); {
			case code == "not_found":
				return runs.Undo{Status: runs.Undone, Message: "The new file is gone"}
			case code == "edit_conflict":
				return runs.Undo{Status: runs.UndoFailed, Message: "The new file was changed by something else since, so it was left alone", Detail: err.Error()}
			case err != nil:
				return undoFailed(err)
			}
			if err := app.RemoteDelete(d.s.name, f.path, false); err != nil {
				return runs.Undo{Status: runs.UndoFailed, Message: "The new file could not be deleted", Detail: err.Error()}
			}
			return runs.Undo{Status: runs.Undone, Message: "Deleted the new file again"}
		}
		if f.written {
			data, err := d.r.keptFile(f.kept)
			if err != nil {
				return undoFailed(err)
			}
			// When it is not known whether the step wrote it, it may still be
			// the former one.
			now, err := app.EditRemoteFile(d.s.name, core.EditRequest{Path: f.path, Replace: true, Content: data, DryRun: true})
			if err == nil && now.Changed {
				_, err = app.EditRemoteFile(d.s.name, core.EditRequest{Path: f.path, Replace: true, Content: data, BaseSHA256: f.sum, AuditAs: auditFile})
			}
			if err != nil {
				return undoFailed(err)
			}
		}
		if f.chown && f.owner != "" {
			if failure := d.setOwner(f.owner, f.group, f.path); failure != nil {
				return runs.Undo{Status: runs.UndoFailed, Message: "The former file is back, but not its owner", Detail: failure.detail + failure.stderr}
			}
		}
		if f.chmod || f.chown {
			if err := app.ChmodPath(d.s.name, f.path, fmt.Sprintf("%04o", f.mode)); err != nil {
				return runs.Undo{Status: runs.UndoFailed, Message: "The former file is back, but not its permissions", Detail: err.Error()}
			}
		}
		return runs.Undo{Status: runs.Undone, Message: "Brought the former file back"}
	}
}
