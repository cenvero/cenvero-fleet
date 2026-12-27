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

// file puts a file on the server. The agent writes it beside the old one, gives
// it its owner and its permissions there, and puts it in place in one piece. So
// there is never half a file, nor one that the wrong people may read, and it
// keeps the old one's owner and permissions unless the step names others.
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
	edit := core.EditRequest{Path: to, Replace: true, Content: data, Owner: owner, Group: group, Mode: mode, SetMode: mode != 0, AuditAs: auditFile}
	look, err := app.EditRemoteFile(d.s.name, trial(edit))
	if errors.Is(err, core.ErrEditAttributesUnsupported) {
		// An agent up to v2.7 can put the file there when it has them already.
		edit.Owner, edit.Group, edit.Mode, edit.SetMode = "", "", 0, false
		look, err = app.EditRemoteFile(d.s.name, trial(edit))
		look.OwnerChanged = owner != "" && owner != look.Owner || group != "" && group != look.Group
		look.ModeChanged = mode != 0 && look.Mode&0o7777 != mode
		if err == nil && (look.OwnerChanged || look.ModeChanged) {
			return impossible(oldAgentAttributes)
		}
	}
	if core.EditErrorCode(err) == "not_found" {
		return d.newFile(to, data, mode, secret)
	}
	if err != nil {
		return d.fileFailure(err, false)
	}
	diff := look.Diff
	if look.DiffTruncated {
		diff += "\n…"
	}
	var parts, would []string
	if look.Changed {
		parts, would = append(parts, "Replaced the file"), append(would, "replace the file")
	}
	if look.ModeChanged {
		parts = append(parts, fmt.Sprintf("changed its permissions from %04o to %04o", look.Mode&0o7777, mode))
		would = append(would, fmt.Sprintf("change its permissions from %04o to %04o", look.Mode&0o7777, mode))
	}
	if look.OwnerChanged {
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

	// The path without the links in it, which may lead elsewhere by the time of
	// an undo.
	was := former{path: look.Path, mode: look.Mode & 0o7777, owner: look.Owner, group: look.Group, sum: look.NewSHA256}
	before := data
	if look.Changed {
		var now bytes.Buffer
		if _, err := app.CatRemoteFile(d.s.name, to, &now); err != nil {
			return d.fileFailure(err, false)
		}
		if before = now.Bytes(); digestOf(before) != look.OldSHA256 {
			return failed("Something else is changing this file at the moment", "")
		}
	}
	if err := was.keep(d.r, before); err != nil {
		return failed("The former file could not be kept, so nothing was changed", err.Error())
	}
	edit.BaseSHA256 = look.OldSHA256
	done, err := app.EditRemoteFile(d.s.name, edit)
	if err != nil {
		o := d.fileFailure(err, true)
		if o.unsure {
			o.back = was.back(d) // which looks first
		}
		o.diff = diff
		return o
	}
	was.path = done.Path
	message := andList(parts)
	o := changed(strings.ToUpper(message[:1]) + message[1:])
	o.diff, o.back = diff, was.back(d)
	return o
}

// oldAgentAttributes: chown and chmod as commands of their own would work on
// whatever has the file's name by then, so there is no other way.
const oldAgentAttributes = "Needs a newer agent: this one cannot set the owner or the permissions of a file safely"

// trial is edit without doing it.
func trial(edit core.EditRequest) core.EditRequest {
	edit.DryRun = true
	return edit
}

// newFile makes a file that is not there yet.
func (d *doer) newFile(to string, data []byte, mode uint32, secret bool) outcome {
	owner, group := d.step.text("owner"), d.step.text("group")
	edit := core.EditRequest{Path: to, Replace: true, Create: true, Content: data, Owner: owner, Group: group, Mode: mode, SetMode: mode != 0, AuditAs: auditFile}
	if mode == 0 {
		if edit.Mode = 0o644; secret { // nobody said so, but a secret is not for everybody
			edit.Mode = 0o600
		}
		edit.SetMode = owner+group != ""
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
	look, err := app.EditRemoteFile(d.s.name, trial(edit))
	if errors.Is(err, core.ErrEditAttributesUnsupported) {
		// An agent up to v2.7 can only give a new file ordinary permissions.
		if owner+group != "" || edit.Mode&^0o777 != 0 {
			return impossible(oldAgentAttributes)
		}
		edit.SetMode = false
		look, err = app.EditRemoteFile(d.s.name, trial(edit))
	}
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
	was := former{path: look.Path, isNew: true, sum: digestOf(data)}
	done, err := app.EditRemoteFile(d.s.name, edit)
	if err != nil {
		o := d.fileFailure(err, true)
		if o.unsure {
			o.back = was.back(d)
		}
		return o
	}
	was.path = done.Path
	o := changed("Made the file")
	if owner+group != "" {
		o.message += " and gave it to " + ownerName(owner, group)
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
	case "unknown_user":
		o.message = "There is no user " + d.step.text("owner") + " on the server"
	case "unknown_group":
		o.message = "There is no group " + d.step.text("group") + " on the server"
	case "cannot_set_owner":
		o.message = "The agent may not give a file to " + ownerName(d.step.text("owner"), d.step.text("group"))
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
		if code == "invalid_path" && strings.Contains(text, "symlink") {
			o.message = "The path leads through a link that another user can change, so name the real path instead"
		} else if reason := tasks.Reason(text, ""); reason != "" && !strings.Contains(reason, "update") {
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
	owner, group string // "" on Windows
	sum          string // of what the step wrote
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
			switch core.EditErrorCode(err) {
			case "edit_conflict":
				message = "it was changed by something else since, so it was left alone"
			case "unknown_user", "unknown_group":
				message = "whom it belonged to is not known on the server any more"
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
		data, err := d.r.keptFile(f.kept)
		if err != nil {
			return undoFailed(err)
		}
		// The content goes back together with whom it belonged to and who could
		// read it, whoever has made a file of this name since.
		edit := core.EditRequest{Path: f.path, Replace: true, Content: data, AuditAs: auditFile}
		if f.owner != "" {
			edit.Owner, edit.Group, edit.Mode, edit.SetMode = f.owner, f.group, f.mode, true
		}
		// When it is not known whether the step wrote it, it may still be the
		// former one.
		now, err := app.EditRemoteFile(d.s.name, trial(edit))
		if errors.Is(err, core.ErrEditAttributesUnsupported) {
			// Such an agent has not changed them either.
			edit.Owner, edit.Group, edit.Mode, edit.SetMode = "", "", 0, false
			if now, err = app.EditRemoteFile(d.s.name, trial(edit)); err == nil && (now.Owner != f.owner || now.Group != f.group) {
				return runs.Undo{Status: runs.UndoFailed, Message: "The former file could not be brought back: it belongs to somebody else now, so it was left alone"}
			}
		}
		if err == nil && now.Applied() {
			edit.BaseSHA256 = f.sum
			_, err = app.EditRemoteFile(d.s.name, edit)
		}
		if err != nil {
			return undoFailed(err)
		}
		return runs.Undo{Status: runs.Undone, Message: "Brought the former file back"}
	}
}
