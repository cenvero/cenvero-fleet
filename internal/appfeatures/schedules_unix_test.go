// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package appfeatures

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/pkg/proto"
)

const crontabProgram = `f="$BOX/crontab"
case "$1" in
-l) [ -s "$f" ] && exec cat "$f"; echo "no crontab for ada" >&2; exit 1 ;;
-r) rm -f "$f" ;;
-) cat >"$f.new" && mv "$f.new" "$f" ;;
esac`

const byHand = "MAILTO=ada\n*/5 * * * * /usr/local/bin/check --all\n"

func scheduleDaemon(t *testing.T) (*daemon, *shells) {
	t.Helper()
	// Made first, so that its folder goes away after the daemon has stopped.
	s := newShells(t, map[string]string{"crontab": crontabProgram})
	d := newDaemon(t)
	for _, name := range []string{"web-01", "db-01", "far-01"} {
		d.server(name)
	}
	d.server("win-01", func(r *core.ServerRecord) { r.Observed.OS = "windows" })
	s.write("web-01", "crontab", byHand)
	s.away("far-01", true)
	d.play(s.answer)
	return d, s
}

func settled(answer m) bool { return answer["refreshing"] == false }

func byName(answer m, server, name string) m {
	for _, s := range list(answer, "schedules") {
		if s["server"] == server && s["name"] == name {
			return s
		}
	}
	return nil
}

func TestSchedulesOfManyServers(t *testing.T) {
	d, s := scheduleDaemon(t)
	first := d.get("schedules/list")
	if first["refreshing"] != true || len(list(first, "schedules")) != 0 {
		t.Errorf("the first look does not wait: %v", first)
	}
	if glance := d.get("glance"); glance["schedules"] != nil && first["refreshing"] == true && glance["schedules"].(m)["total"] == nil {
		t.Errorf("%v", glance["schedules"])
	}
	all := d.until("schedules/list", settled)
	check := byName(all, "web-01", "check")
	if check == nil || check["managed"] != false || check["words"] != "Every 5 minutes" || check["schedule"] != "*/5 * * * *" || check["command"] != "/usr/local/bin/check --all" || len(check["next"].([]any)) != 3 {
		t.Errorf("%v", check)
	}
	rows := map[any]m{}
	for _, row := range list(all, "servers") {
		rows[row["server"]] = row
	}
	if len(rows) != 4 || rows["web-01"]["as_of"] == nil || rows["web-01"]["error"] != nil || rows["db-01"]["as_of"] == nil || rows["far-01"]["error"] != "No answer" || rows["far-01"]["as_of"] != nil || rows["win-01"]["error"] != "Not available on Windows servers yet" {
		t.Errorf("%v", rows)
	}

	backup := m{"servers": []string{"web-01", "db-01"}, "name": "backup", "schedule": "0 2 * * *", "command": "tar czf /b/$(date +%F).tgz /srv"}
	d.post("schedules/save", backup)
	now := d.get("schedules/list")
	for _, server := range []string{"web-01", "db-01"} {
		saved := byName(now, server, "backup")
		if saved == nil || saved["managed"] != true || saved["words"] != "Every day at 02:00" || saved["command"] != backup["command"] {
			t.Errorf("on %s: %v", server, saved)
		}
	}
	if text := s.read("web-01", "crontab"); !strings.HasPrefix(text, byHand) || !strings.Contains(text, `$(date +\%F)`) {
		t.Errorf("the crontab: %q", text)
	}
	glance := d.get("glance")["schedules"].(m)
	if glance["total"] != 3.0 || glance["servers"] != 2.0 || glance["next"].(m)["name"] != "check" || glance["as_of"] == nil {
		t.Errorf("%v", glance)
	}

	// Where a server does not answer, it says so and the others have it.
	backup["servers"], backup["schedule"] = []string{"web-01", "far-01"}, "0 3 * * *"
	if e := d.refused("POST", "schedules/save", backup, 502, "failed"); e["message"] != "Saved on 1 of 2 servers. Not on far-01 (No answer)" {
		t.Errorf("%v", e)
	}
	if got := byName(d.get("schedules/list"), "web-01", "backup"); got["schedule"] != "0 3 * * *" {
		t.Errorf("%v", got)
	}
	d.refused("POST", "schedules/save", m{"server": "win-01", "name": "x", "schedule": "@daily", "command": "x"}, 501, "unsupported")
	d.refused("POST", "schedules/save", m{"server": "far-01", "name": "x", "schedule": "@daily", "command": "x"}, 502, "failed")

	// A daemon that starts shows what the last one knew, before any server answers.
	d.stop()
	again := startDaemon(t, d.core)
	if got := byName(again.get("schedules/list"), "web-01", "backup"); got == nil || got["words"] != "Every day at 03:00" {
		t.Errorf("after a restart: %v", got)
	}
}

func TestAScheduleThatChangedMeanwhile(t *testing.T) {
	d, s := scheduleDaemon(t)
	save := func(more m) m {
		body := m{"server": "web-01", "name": "backup", "schedule": "0 2 * * *", "command": "/opt/backup"}
		for key, value := range more {
			body[key] = value
		}
		return body
	}
	d.post("schedules/save", save(m{"previous": nil}))
	d.refused("POST", "schedules/save", save(m{"previous": nil}), 409, "exists")
	was := m{"name": "backup", "schedule": "0 2 * * *", "command": "/opt/backup", "server": "web-01", "words": "Every day at 02:00", "managed": true}

	other := strings.Replace(s.read("web-01", "crontab"), "/opt/backup", "/opt/backup --full", 1)
	s.write("web-01", "crontab", other)
	d.refused("POST", "schedules/save", save(m{"previous": was, "schedule": "0 4 * * *"}), 409, "conflict")
	d.refused("POST", "schedules/remove", m{"server": "web-01", "name": "backup", "previous": was}, 409, "conflict")
	if got := s.read("web-01", "crontab"); got != other {
		t.Errorf("somebody else's change is gone: %q", got)
	}
	// The app is shown what is there now.
	now := d.until("schedules/list", func(a m) bool {
		got := byName(a, "web-01", "backup")
		return got != nil && got["command"] == "/opt/backup --full"
	})
	d.post("schedules/save", save(m{"previous": byName(now, "web-01", "backup"), "name": "nightly"}))
	if got := s.read("web-01", "crontab"); strings.Contains(got, "fleet:backup") || !strings.Contains(got, "fleet:nightly") || !strings.HasPrefix(got, byHand) {
		t.Errorf("a new name: %q", got)
	}
	d.refused("POST", "schedules/remove", m{"server": "web-01", "name": "backup"}, 404, "not-found")
	d.post("schedules/remove", m{"server": "web-01", "name": "nightly"})
	if got := s.read("web-01", "crontab"); got != byHand {
		t.Errorf("after the last one is removed: %q", got)
	}

	// Several at once do not undo each other.
	var wg sync.WaitGroup
	codes := make([]int, 6)
	for i := range codes {
		wg.Go(func() {
			codes[i], _ = d.send("POST", "schedules/save", save(m{"name": fmt.Sprintf("job-%d", i)}))
		})
	}
	wg.Wait()
	text := s.read("web-01", "crontab")
	for i, code := range codes {
		if there := strings.Contains(text, fmt.Sprintf("# >>> fleet:job-%d >>>", i)); code != 200 || !there {
			t.Errorf("job-%d: %d, there: %t", i, code, there)
		}
	}
	if !strings.HasPrefix(text, byHand) {
		t.Errorf("%q", text)
	}
}

func TestWhatAScheduleHasToBe(t *testing.T) {
	d, s := scheduleDaemon(t)
	for _, change := range []m{{"schedule": "0 25 * * *"}, {"schedule": "0 0 30 2 *"}, {"schedule": "whenever"}, {"name": "a b"}, {"name": "../x"}, {"command": ""}, {"command": "a\nb"}, {"previous": 7}} {
		body := m{"server": "web-01", "name": "x", "schedule": "@daily", "command": "x"}
		for key, value := range change {
			body[key] = value
		}
		d.refused("POST", "schedules/save", body, 400, "bad-request")
	}
	d.refused("POST", "schedules/save", m{"servers": []string{"web-01", "nope"}, "name": "x", "schedule": "@daily", "command": "x"}, 400, "unknown-server")
	d.refused("GET", "schedules/preview?schedule=61+*+*+*+*", nil, 400, "bad-request")
	preview := d.get("schedules/preview?schedule=30+4+*+*+0")
	if next := preview["next"].([]any); preview["words"] != "Every Sunday at 04:30" || len(next) != 3 {
		t.Errorf("%v", preview)
	}
	// What is not known is left out: a sentence that would be too long, and the
	// time zone of no server.
	odd := d.get("schedules/preview?schedule=0+4+13+*+5")
	if _, words := odd["words"]; words || len(odd["next"].([]any)) != 3 {
		t.Errorf("%v", odd)
	}
	if _, zone := odd["zone"]; zone {
		t.Errorf("%v", odd)
	}

	body := m{"server": "web-01", "name": "clean", "schedule": "@daily", "command": "rm -rf /srv/tmp"}
	d.rule(deny("rm -rf"))
	d.refused("POST", "schedules/save", body, 403, "blocked")
	body["confirmed"] = true
	d.refused("POST", "schedules/save", body, 403, "blocked")
	d.rule(ask("rm -rf"))
	delete(body, "confirmed")
	e := d.refused("POST", "schedules/save", body, 409, "confirm-required")
	if conditions := list(e, "conditions"); len(conditions) != 2 || conditions[1]["value"] != "rm -rf /srv/tmp" || conditions[1]["code"] != true {
		t.Errorf("%v", e)
	}
	if got := s.read("web-01", "crontab"); got != byHand {
		t.Errorf("written without a yes: %q", got)
	}
	body["confirmed"] = true
	d.post("schedules/save", body)

	// Running it now asks for the same.
	d.refused("POST", "schedules/run", m{"server": "web-01", "name": "clean"}, 409, "confirm-required")
	d.rule(nil)
	s.write("web-01", "crontab", "GREETING=hello\n@daily echo \"$GREETING from $BOX\" >\"$BOX/out\"\n")
	d.refused("POST", "schedules/run", m{"server": "web-01", "name": "clean"}, 404, "not-found")
	job := d.post("schedules/run", m{"server": "web-01", "name": "echo"})["job"].(m)
	if job["name"] != "echo" || job["status"] != "running" {
		t.Errorf("%v", job)
	}
	for end := time.Now().Add(20 * time.Second); !strings.HasPrefix(s.read("web-01", "out"), "hello from "); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the crontab's variables are missing: %q", s.read("web-01", "out"))
		}
	}
	d.cleanJobs()
}

// cleanJobs deletes the logs of the jobs a test ran.
func (d *daemon) cleanJobs() {
	jobs, _ := core.NewJobStore(d.core.ConfigDir).List()
	for _, j := range jobs {
		_ = os.Remove(j.Logfile)
	}
}

// With 300 servers that do not answer, nobody waits, and few are asked at once.
func TestNobodyWaitsForSlowServers(t *testing.T) {
	d := newDaemon(t)
	for i := range 300 {
		d.server(fmt.Sprintf("srv-%03d", i))
	}
	var asking, most atomic.Int32
	release := make(chan struct{})
	d.play(func(ctx context.Context, _, _ string) (proto.ExecResult, error) {
		n := asking.Add(1)
		defer asking.Add(-1)
		for {
			if old := most.Load(); n <= old || most.CompareAndSwap(old, n) {
				break
			}
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return proto.ExecResult{}, ctx.Err()
	})
	began := time.Now()
	if got := d.get("schedules/list?refresh=1"); got["refreshing"] != true {
		t.Errorf("%v", got["refreshing"])
	}
	d.get("glance")
	d.get("now")
	if took := time.Since(began); took > 8*time.Second { // a server has 10
		t.Errorf("somebody waited: %s", took)
	}
	for asking.Load() < askAtOnce {
		time.Sleep(time.Millisecond)
	}
	close(release)
	d.until("schedules/list", settled)
	if most.Load() != askAtOnce {
		t.Errorf("%d servers were asked at once", most.Load())
	}
}
