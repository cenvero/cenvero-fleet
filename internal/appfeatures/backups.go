// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"cmp"
	"errors"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
)

// backupPatience is how long a request waits for a backup. A larger one goes on,
// and the list has it in the end.
const backupPatience = 25 * time.Second

func backupsFeature(ensureHelper func(configDir string)) appapi.Extension {
	var making atomic.Bool
	ended := make(chan struct{}, 1) // has room for the one that can be made
	return appapi.Extension{
		Feature: "backups",
		Register: func(r *appapi.Registrar) error {
			app := r.App()
			r.Watch("backups", core.BackupsPath(app.ConfigDir))
			r.ShowGlanceAs("backup", func() any {
				index, err := core.ReadBackups(app.ConfigDir)
				if err != nil {
					return nil
				}
				out := struct {
					Last  time.Time `json:"last,omitzero"`
					Bytes int64     `json:"bytes,omitempty"`
					Error string    `json:"error,omitempty"`
				}{Error: index.Schedule.Error}
				if len(index.Backups) > 0 {
					out.Last, out.Bytes = index.Backups[0].Created, index.Backups[0].Bytes
				}
				return out
			})
			r.ShowNow(func() []appapi.NowItem {
				if !making.Load() {
					return nil
				}
				return []appapi.NowItem{{ID: "backup", Kind: "install", Title: "Making a backup", State: appapi.NowRunning}}
			})
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, _ *http.Request) {
				index, err := core.ReadBackups(app.ConfigDir)
				if err != nil {
					r.Failed(w, err)
					return
				}
				type schedule struct {
					Every  string    `json:"every"`
					Keep   int       `json:"keep"`
					Folder string    `json:"folder"`
					Next   time.Time `json:"next,omitzero"`
					Error  string    `json:"error,omitempty"`
				}
				s := index.Schedule
				shown := schedule{Every: s.Every, Keep: cmp.Or(s.Keep, core.DefaultBackupsKept), Folder: cmp.Or(s.Folder, core.BackupFolder(app.ConfigDir)), Error: r.Redact(s.Error)}
				if at, due := s.Next(index.Backups); due {
					if now := time.Now(); at.Before(now) {
						at = now
					}
					shown.Next = at.UTC()
				}
				appapi.WriteJSON(w, map[string]any{"backups": index.Backups, "schedule": shown, "making": making.Load()})
			})
			// folder reads the folder of a request, "" for the usual one.
			folder := func(w http.ResponseWriter, given string) (string, bool) {
				if given == "" {
					return "", true
				}
				path, err := r.BackupPath(given)
				if err != nil {
					folderFailed(r, w, err)
				}
				return path, err == nil
			}
			r.Handle(http.MethodPost, "/make", func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					Folder string `json:"folder"`
				}
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				where, valid := folder(w, body.Folder)
				if !valid {
					return
				}
				if !making.CompareAndSwap(false, true) {
					conflict(w, "a backup is being made already", "")
					return
				}
				type result struct {
					record core.BackupRecord
					err    error
				}
				made := make(chan result, 1)
				ended <- struct{}{}
				go func() {
					record, err := app.MakeBackup(where, false)
					making.Store(false)
					<-ended
					made <- result{record, err}
					r.Notify("backups", "now", "glance")
				}()
				r.Notify("backups", "now")
				select {
				case got := <-made:
					if got.err != nil {
						appapi.WriteError(w, http.StatusInternalServerError, "failed", "The backup could not be made", r.Redact(got.err.Error()))
						return
					}
					appapi.WriteJSON(w, map[string]any{"backup": got.record})
				case <-time.After(backupPatience):
					appapi.WriteJSON(w, map[string]any{"making": true})
				}
			})
			r.Handle(http.MethodPost, "/remove", func(w http.ResponseWriter, req *http.Request) {
				switch err := app.RemoveBackup(req.URL.Query().Get("file")); {
				case errors.Is(err, core.ErrNoBackup):
					notFound(w, err.Error())
				case err != nil:
					r.Failed(w, err)
				default:
					r.Notify("backups", "glance")
					ok(w)
				}
			})
			r.Handle(http.MethodGet, "/check", func(w http.ResponseWriter, req *http.Request) {
				file, err := r.BackupPath(req.URL.Query().Get("file"))
				if err != nil {
					folderFailed(r, w, err)
					return
				}
				contents, err := core.CheckBackup(file)
				if err != nil {
					appapi.WriteError(w, http.StatusBadRequest, "bad-request", "This is no backup that can be restored", r.Redact(err.Error()))
					return
				}
				appapi.WriteJSON(w, contents)
			})
			r.Handle(http.MethodPost, "/schedule", func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					Every  string `json:"every"`
					Keep   int    `json:"keep"`
					Folder string `json:"folder"`
				}
				if !appapi.ReadJSON(w, req, &body) {
					return
				}
				where, valid := folder(w, body.Folder)
				if !valid {
					return
				}
				if where == filepath.Clean(core.BackupFolder(app.ConfigDir)) {
					where = ""
				}
				if err := app.SetBackupSchedule(body.Every, cmp.Or(body.Keep, core.DefaultBackupsKept), where); err != nil {
					badRequest(w, r.Redact(err.Error()))
					return
				}
				// It is the background helper that makes them, whether or not the
				// daemon runs.
				ensureHelper(app.ConfigDir)
				r.Notify("backups")
				ok(w)
			})
			return nil
		},
		Busy: func() int {
			if making.Load() {
				return 1
			}
			return 0
		},
		Close: func() { // after the one that is being made
			ended <- struct{}{}
			<-ended
		},
	}
}
