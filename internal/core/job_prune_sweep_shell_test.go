// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package core

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

// The orphan sweep deleted every fleet-job log older than the retention by
// mtime, so a running job that had been quiet that long lost its log and was
// then marked lost. It now spares the logs of the controller's running jobs
// and of any job whose wrapper still runs on the server.
func TestJobLogSweepSparesRunningJobs(t *testing.T) {
	app := newFanoutTestApp(t, 1)
	app.Config.Runtime.JobLogRetention = "7d"
	dir := t.TempDir()
	oldDir := jobLogDir
	jobLogDir = dir
	t.Cleanup(func() { jobLogDir = oldDir })
	// Run each command in a real shell, aimed at the temp dir: never at this
	// machine's /var/tmp.
	app.ReverseRPCContext = func(ctx context.Context, _ string, env proto.Envelope) (proto.Envelope, error) {
		payload, err := proto.DecodePayload[proto.ExecPayload](env.Payload)
		if err != nil {
			return proto.Envelope{}, err
		}
		command := strings.ReplaceAll(payload.Command, "/var/tmp", dir)
		out, _ := exec.CommandContext(ctx, "/bin/sh", "-c", command).Output() // #nosec G204 -- test runs the sweep it builds
		return proto.Envelope{Payload: proto.ExecResult{Stdout: string(out)}}, nil
	}

	const (
		tracked = "0123456789abcdef0123456789abcde1" // a running job of this controller
		live    = "0123456789abcdef0123456789abcde2" // no record, but its wrapper runs
		orphan  = "0123456789abcdef0123456789abcde3" // no record, nothing runs it
		fresh   = "0123456789abcdef0123456789abcde4" // inside the retention window
	)
	path := func(id int, nonce string) string { return JobLogfile(id, nonce) }
	if err := NewJobStore(app.ConfigDir).write(jobsDocument{Counter: 1, Jobs: []JobRecord{{
		ID: 1, Server: fanoutServerName(0), Logfile: path(1, tracked), Nonce: tracked, Status: JobRunning, Started: time.Now().Add(-40 * 24 * time.Hour),
	}}}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	for id, nonce := range map[int]string{1: tracked, 2: live, 3: orphan, 4: fresh} {
		if err := os.WriteFile(path(id, nonce), []byte("quiet\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if nonce != fresh {
			if err := os.Chtimes(path(id, nonce), old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	wrapper := exec.Command("/bin/sh", "-c", "sleep 30; true", jobExitMarker+live+":") // two commands: sh does not exec into sleep
	if err := wrapper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wrapper.Process.Kill(); _ = wrapper.Wait() })
	time.Sleep(100 * time.Millisecond)

	if _, err := app.PruneJobLogs(context.Background()); err != nil {
		t.Fatal(err)
	}
	for id, nonce := range map[int]string{1: tracked, 2: live, 4: fresh} {
		if _, err := os.Stat(path(id, nonce)); err != nil {
			t.Errorf("log %s was swept: %v", filepath.Base(path(id, nonce)), err)
		}
	}
	if _, err := os.Stat(path(3, orphan)); !os.IsNotExist(err) {
		t.Errorf("the orphaned log was not swept: %v", err)
	}
}
