// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func jobStoreWith(t *testing.T, jobs ...JobRecord) *JobStore {
	t.Helper()
	dir := t.TempDir()
	data, err := json.Marshal(jobsDocument{Counter: 9, Jobs: jobs})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(JobsPath(dir), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return NewJobStore(dir)
}

func TestAJobIsRecordedAsStopped(t *testing.T) {
	began := time.Now().UTC()
	store := jobStoreWith(t,
		JobRecord{ID: 1, Status: JobRunning, Strikes: 2},
		JobRecord{ID: 2, Status: JobDone, ExitCode: 143, Finished: began.Add(time.Second)}, // a probe was quicker
		JobRecord{ID: 3, Status: JobDone, ExitCode: 143, Finished: began.Add(-time.Hour)},
		JobRecord{ID: 4, Status: JobDone, ExitCode: 1, Finished: began.Add(time.Second)},
	)
	for id, want := range map[int]JobStatus{1: JobStopped, 2: JobStopped, 3: JobDone, 4: JobDone} {
		rec, err := store.Stopped(id, "ada (app)", began)
		if err != nil || rec.Status != want || (want == JobStopped) != (rec.StoppedBy == "ada (app)") || want == JobStopped && (rec.ExitCode != 0 || rec.Finished.IsZero()) {
			t.Errorf("job %d: %+v, %v", id, rec, err)
		}
		if kept, _ := store.Get(id); kept.Status != want {
			t.Errorf("job %d on disk: %+v", id, kept)
		}
	}
	// Nobody asks its server about it any more.
	if rec, err := store.Check(func(string, string) (string, int, error) { t.Error("the server was asked"); return "", 0, nil }, 1); err != nil || rec.Status != JobStopped {
		t.Errorf("%+v, %v", rec, err)
	}
	if n, err := store.Prune(time.Now().Add(time.Hour), nil); err != nil || n != 4 {
		t.Errorf("old ones are kept: %d, %v", n, err)
	}
}

func TestForgettingAJob(t *testing.T) {
	store := jobStoreWith(t, JobRecord{ID: 8, Server: "web-01", Status: JobRunning}, JobRecord{ID: 9, Server: "web-01", Status: JobDone, Logfile: "/var/tmp/it's.log"})
	if _, err := store.Remove(8); !errors.Is(err, ErrJobRunning) {
		t.Errorf("a running job: %v", err)
	}
	rec, err := store.Remove(9)
	if err != nil {
		t.Fatal(err)
	}
	ran := ""
	store.DeleteLog(func(server, command string) (string, int, error) { ran = server + ": " + command; return "", 0, nil }, rec)
	if !strings.HasPrefix(ran, `web-01: rm -f '/var/tmp/it'"'"'s.log'`) {
		t.Errorf("ran %q", ran)
	}
	if _, err := store.Remove(9); err == nil {
		t.Error("forgotten twice")
	}
	// Its number does not come back for another job.
	next, err := store.Start(func(string, string) (string, int, error) { return jobPIDPrefix + "4242\n", 0, nil }, "web-01", "true", "")
	if err != nil || next.ID != 10 {
		t.Errorf("the next job: %+v, %v", next, err)
	}
}
