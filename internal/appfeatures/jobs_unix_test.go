// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package appfeatures

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
)

func jobDaemon(t *testing.T) (*daemon, *shells) {
	t.Helper()
	// Made first, so that its folder goes away after the daemon has stopped.
	s := newShells(t, map[string]string{})
	d := newDaemon(t)
	d.server("web-01")
	d.server("win-01", func(r *core.ServerRecord) { r.Observed.OS = "windows" })
	d.play(s.answer)
	t.Cleanup(d.cleanJobs)
	return d, s
}

func (d *daemon) record(id any) core.JobRecord {
	d.t.Helper()
	rec, err := core.NewJobStore(d.core.ConfigDir).Get(int(id.(float64)))
	if err != nil {
		d.t.Fatal(err)
	}
	return rec
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func TestAJobFromStartToEnd(t *testing.T) {
	d, _ := jobDaemon(t)
	if err := core.NewSecretStore(d.core.ConfigDir).Set("db", "hunter2-secret"); err != nil {
		t.Fatal(err)
	}
	const command = `echo "first line"; echo "the password is $PW"; sleep 300 & wait`
	job := d.post("jobs/start", m{"server": "web-01", "name": "Import", "command": command, "secrets": []string{"PW=@db"}})["job"].(m)
	other := d.post("jobs/start", m{"server": "web-01", "command": "sleep 300"})["job"].(m)
	defer func() { _ = syscall.Kill(-d.record(other["id"]).PID, syscall.SIGKILL) }()
	rec := d.record(job["id"])
	if job["status"] != "running" || job["name"] != "Import" || rec.Nonce == "" || rec.PID == 0 {
		t.Fatalf("%v, %+v", job, rec)
	}
	all, _ := json.Marshal(d.get("jobs/list"))
	for _, secret := range []string{rec.Nonce, rec.Logfile, "hunter2", "nonce", "logfile", `"pid"`} {
		if strings.Contains(string(all), secret) {
			t.Errorf("the list gives %q away: %s", secret, all)
		}
	}
	if glance := d.get("glance")["jobs"].(m); glance["running"] != 2.0 || glance["failed_today"] != 0.0 {
		t.Errorf("%v", glance)
	}
	if now := list(d.get("now"), "items"); len(now) != 2 || now[1]["kind"] != "job" || now[1]["title"] != "Import" || now[1]["id"] != fmt.Sprint(job["id"]) || now[1]["state"] != "running" {
		t.Errorf("%v", now)
	}

	id := fmt.Sprint(job["id"])
	text, after := "", 0.0
	d.stream("jobs/stream?id="+id, func(e event) bool {
		if e.name == "chunk" {
			text += e.data["text"].(string)
			after = e.data["after"].(float64)
		}
		return strings.Contains(text, "password")
	})
	// Also the last line is there at once, though nothing follows it.
	if strings.TrimSuffix(text, "\n") != "first line\nthe password is "+core.RedactPlaceholder {
		t.Errorf("the output: %q", text)
	}
	d.refused("POST", "jobs/forget?id="+id, nil, 409, "conflict")

	stopped := d.post("jobs/stop?id="+id, nil)["job"].(m)
	if stopped["status"] != "stopped" || !strings.HasSuffix(stopped["stopped_by"].(string), "(app)") || stopped["finished"] == nil {
		t.Errorf("%v", stopped)
	}
	if alive(rec.PID) || !alive(d.record(other["id"]).PID) {
		t.Errorf("stopped one alive: %t, the other: %t", alive(rec.PID), alive(d.record(other["id"]).PID))
	}
	d.refused("POST", "jobs/stop?id="+id, nil, 409, "conflict")
	// Whoever reads on from where it broke off gets only what is new, and the end.
	events := d.stream(fmt.Sprintf("jobs/stream?id=%s&after=%d", id, int(after)), nil)
	if len(events) != 1 || events[0].name != "done" || events[0].data["job"].(m)["status"] != "stopped" {
		t.Errorf("%v", events)
	}

	if _, err := os.Stat(rec.Logfile); err != nil {
		t.Fatal(err)
	}
	d.post("jobs/forget?id="+id, nil)
	d.refused("GET", "jobs/job?id="+id, nil, 404, "not-found")
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(rec.Logfile); errors.Is(err, fs.ErrNotExist) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("its log is still on the server")
		}
	}
}

func TestTheEndOfAJob(t *testing.T) {
	d, s := jobDaemon(t)
	job := d.post("jobs/start", m{"server": "web-01", "command": "printf 'no newline'; exit 3"})["job"].(m)
	events := d.stream("jobs/stream?id="+fmt.Sprint(job["id"]), nil)
	last := events[len(events)-1]
	if done, _ := last.data["job"].(m); last.name != "done" || done["status"] != "done" || done["exit_code"] != 3.0 || events[0].data["text"] != "no newline" {
		t.Errorf("%v", events)
	}
	if glance := d.get("glance")["jobs"].(m); glance["failed_today"] != 1.0 {
		t.Errorf("%v", glance)
	}

	// Whoever only has the list open learns of the end, too.
	job = d.post("jobs/start", m{"server": "web-01", "command": "exit 4"})["job"].(m)
	d.until("jobs/list", func(a m) bool {
		newest := list(a, "jobs")[0]
		return newest["id"] == job["id"] && newest["status"] == "done" && newest["exit_code"] == 4.0
	})

	// While the server is away the stream waits, and says so once.
	job = d.post("jobs/start", m{"server": "web-01", "command": "echo here; sleep 300"})["job"].(m)
	defer func() { _ = syscall.Kill(-d.record(job["id"]).PID, syscall.SIGKILL) }()
	s.away("web-01", true)
	d.stream("jobs/stream?id="+fmt.Sprint(job["id"]), func(e event) bool {
		if e.name == "offline" {
			if e.data["message"] != "No answer" {
				t.Errorf("%v", e.data)
			}
			s.away("web-01", false)
		}
		return e.name == "chunk"
	})
	s.away("web-01", true)
	d.refused("POST", "jobs/stop?id="+fmt.Sprint(job["id"]), nil, 502, "failed")
	if rec := d.record(job["id"]); rec.Status != core.JobRunning || !alive(rec.PID) {
		t.Errorf("nobody could stop it: %+v", rec)
	}
}

func TestJobsThatAreRefused(t *testing.T) {
	d, _ := jobDaemon(t)
	d.refused("POST", "jobs/start", m{"server": "web-01", "command": " "}, 400, "bad-request")
	d.refused("POST", "jobs/start", m{"server": "nope", "command": "true"}, 404, "unknown-server")
	d.refused("POST", "jobs/start", m{"server": "win-01", "command": "dir"}, 501, "unsupported")
	if e := d.refused("POST", "jobs/start", m{"server": "web-01", "command": "true", "secrets": []string{"PW=hunter2"}}, 400, "bad-request"); strings.Contains(fmt.Sprint(e), "hunter2") {
		t.Errorf("a value comes back: %v", e)
	}
	d.refused("POST", "jobs/start", m{"server": "web-01", "command": "true", "secrets": []string{"PW=@nope"}}, 400, "bad-request")
	d.rule(ask("reboot"))
	d.refused("POST", "jobs/start", m{"server": "web-01", "command": "reboot"}, 409, "confirm-required")
	d.rule(deny("reboot"))
	d.refused("POST", "jobs/start", m{"server": "web-01", "command": "reboot", "confirmed": true}, 403, "blocked")
	if jobs := d.get("jobs/list")["jobs"].([]any); len(jobs) != 0 {
		t.Errorf("%v", jobs)
	}
	d.refused("GET", "jobs/stream?id=1", nil, 404, "not-found")
	d.refused("GET", "jobs/job?id=x", nil, 400, "bad-request")

	// Updates that are being installed are not broken off.
	data, _ := json.Marshal(m{"counter": 1, "jobs": []core.JobRecord{{ID: 1, Server: "web-01", Command: "x", Task: tasks.InstallUpdates, PID: 1 << 22, Nonce: "ab", Status: core.JobRunning, Started: time.Now()}}})
	if err := os.WriteFile(core.JobsPath(d.core.ConfigDir), data, 0o600); err != nil {
		t.Fatal(err)
	}
	d.refused("POST", "jobs/stop?id=1", nil, 409, "conflict")
	if job := d.get("jobs/job?id=1")["job"].(m); job["name"] != "Install updates" {
		t.Errorf("%v", job)
	}
}
