// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package core

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runJobLaunch runs the launcher in a real shell, with a setsid on PATH also
// where the system has none (macOS).
func runJobLaunch(t *testing.T, command, logfile string) (string, error) {
	t.Helper()
	bin := t.TempDir()
	if _, err := exec.LookPath("setsid"); err != nil {
		if err := os.WriteFile(filepath.Join(bin, "setsid"), []byte("#!/bin/sh\nexec \"$@\"\n"), 0o700); err != nil { // #nosec G306 -- test fake
			t.Fatal(err)
		}
	}
	cmd := exec.Command("/bin/sh", "-c", buildJobLaunch(command, logfile, "0123abcd")) // #nosec G204 -- test runs the launcher it builds
	cmd.Env = append(os.Environ(), "PATH="+os.Getenv("PATH")+":"+bin)
	out, err := cmd.Output()
	return string(out), err
}

// FND-0494: the job's log is a file the launcher made itself. Whatever another
// user planted at the path is neither followed nor written to, and no job runs.
func TestJobLaunchRefusesAPlantedLogfile(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	ran := filepath.Join(dir, "ran")
	for name, plant := range map[string]func(path string) error{
		"a file":                     func(p string) error { return os.WriteFile(p, []byte("mine"), 0o600) },
		"a link to a file":           func(p string) error { return os.Symlink(victim, p) },
		"a link to nothing":          func(p string) error { return os.Symlink(filepath.Join(dir, "new"), p) },
		"a link to a device":         func(p string) error { return os.Symlink(os.DevNull, p) },
		"a directory in its place":   func(p string) error { return os.Mkdir(p, 0o700) },
		"nothing (a missing parent)": func(p string) error { return os.Remove(filepath.Dir(p)) },
	} {
		sub, err := os.MkdirTemp(dir, "jobs")
		if err != nil {
			t.Fatal(err)
		}
		log := filepath.Join(sub, "fleet-job-1-0123abcd.log")
		if err := plant(log); err != nil {
			t.Fatal(err)
		}
		out, err := runJobLaunch(t, "echo ran > "+ran, log)
		if err == nil || parseJobPID(out) != 0 || !strings.Contains(launchFailure(out, 3), "could not create the job's log file") {
			t.Errorf("%s: launched: %q, %v", name, out, err)
		}
	}
	if data, _ := os.ReadFile(victim); string(data) != "precious" {
		t.Errorf("the linked file now holds %q", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "new")); err == nil {
		t.Error("a file was created through the link")
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("a job ran without its log")
	}
}

func TestJobLaunchCreatesAPrivateLog(t *testing.T) {
	log := filepath.Join(t.TempDir(), "fleet-job-1-0123abcd.log")
	out, err := runJobLaunch(t, "echo hello; exit 4", log)
	if err != nil || parseJobPID(out) == 0 {
		t.Fatalf("launch: %q, %v", out, err)
	}
	info, err := os.Stat(log) // there as soon as the launcher has returned
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("log = %v, %v", info, err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		data, _ := os.ReadFile(log)
		if code, done := parseExit(string(data), "0123abcd"); done {
			if code != 4 || !strings.HasPrefix(string(data), "hello\n") {
				t.Fatalf("log = %q", data)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the job did not finish; log = %q", data)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// FND-0495: a failed job's command leaves this machine only through the output
// redaction policy, and not at all when that policy cannot be read.
func TestJobFailedNotificationIsRedacted(t *testing.T) {
	bodies := make(chan string, 4)
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- string(body)
	}))
	defer hook.Close()
	dir := t.TempDir()
	if err := NewNotifyStore(dir).Add(NotifyTarget{Name: "hook", Kind: NotifyKindWebhook, URL: hook.URL, AllowInternal: true, Events: []string{NotifyEventJobFailed}}); err != nil {
		t.Fatal(err)
	}
	policy, err := NewRedactStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.SetPatterns([]string{`hunter\d+`}); err != nil {
		t.Fatal(err)
	}
	rec := JobRecord{ID: 3, Server: "web-01", Command: "curl -u admin:hunter2 https://example.com", Status: JobDone, ExitCode: 7}
	fire := func() string {
		t.Helper()
		NewJobStore(dir).fireJobFailed(rec)
		select {
		case body := <-bodies:
			return body
		case <-time.After(20 * time.Second):
			t.Fatal("no notification")
			return ""
		}
	}
	if body := fire(); strings.Contains(body, "hunter2") || !strings.Contains(body, "example.com") || !strings.Contains(body, "exit 7") {
		t.Fatalf("notification = %s", body)
	}
	if err := os.WriteFile(policy.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if body := fire(); strings.Contains(body, "curl") || !strings.Contains(body, "job 3 on web-01 failed") {
		t.Fatalf("notification without a readable policy = %s", body)
	}
}
