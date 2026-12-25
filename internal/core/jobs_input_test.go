// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"os"
	"strings"
	"testing"
)

// #99: jobs run scripts and get variables. The script's copy goes when the
// job ends, and neither its text nor a variable is on a command line.
func TestJobRunsAScriptWithVariables(t *testing.T) {
	rig := newJobTrackingRig(t)
	for name, tc := range map[string]struct {
		input ExecInput
		run   string
		want  string
	}{
		"script":      {ExecInput{Script: []byte("echo \"$1|$WHO\"\nexit 4\n"), ScriptArgs: []string{"it's $1"}}, "", "it's $1|me"},
		"interpreter": {ExecInput{Script: []byte("#!/bin/sh -e\necho \"$1|$WHO\"; false; echo no"), ScriptArgs: []string{"a b"}}, "", "a b|me"},
		"login":       {ExecInput{Script: []byte("#!/bin/sh\necho \"$1|$WHO\"; exit 4"), ScriptArgs: []string{"a b"}, Shell: "sh", Login: true}, "", "a b|me"},
		"command":     {ExecInput{Shell: "sh", Login: true}, "echo \"x|$WHO\"; exit 4", "x|me"},
	} {
		tc.input.Env = map[string]string{"WHO": "me"}
		spec := JobSpec{Server: "box", Command: tc.run, Shown: "shown " + name, Input: tc.input, Secrets: []string{"WHO=@who"}}
		rec, delivery, err := rig.app.StartJob(context.Background(), spec)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if delivery != ExecEnvProcess || rec.Command != "shown "+name || len(rec.Secrets) != 1 {
			t.Errorf("%s: delivery %q, record %+v", name, delivery, rec)
		}
		rec, _ = rig.track(t, rec.ID)
		wantCode := 4
		if name == "interpreter" {
			wantCode = 1
		}
		_, out, err := rig.app.Jobs().Tail(rig.app.jobExec(context.Background()), rec.ID)
		if err != nil || strings.TrimSpace(out) != tc.want || rec.Status != JobDone || rec.ExitCode != wantCode {
			t.Errorf("%s: output %q, %v, record %+v; want %q and exit %d", name, out, err, rec, tc.want, wantCode)
		}
		if _, err := os.Stat(jobScriptFile(rec.Logfile)); !os.IsNotExist(err) {
			t.Errorf("%s: the script's copy is still there (%v)", name, err)
		}
	}
	launch := buildJobLaunch("", ExecInput{Script: []byte("echo TEXT"), Env: map[string]string{"WHO": "VALUE"}}, "/x/fleet-job-1-ab.log", "ab")
	if strings.Contains(launch, "TEXT") || strings.Contains(launch, "VALUE") {
		t.Errorf("the launch command holds the script or a variable: %s", launch)
	}
}

// The log sweep also takes the script a killed job left.
func TestJobLogSweepTakesScripts(t *testing.T) {
	t.Parallel()
	sweep := buildJobLogSweep(3, []string{"fleet-job-1-ab.log"})
	for _, want := range []string{"-name 'fleet-job-*.log.script'", "! -name 'fleet-job-1-ab.log.script'"} {
		if !strings.Contains(sweep, want) {
			t.Errorf("sweep lacks %s: %s", want, sweep)
		}
	}
}
