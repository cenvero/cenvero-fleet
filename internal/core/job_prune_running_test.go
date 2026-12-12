// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"testing"
	"time"
)

// The daemon's pruner took the retention from the config it started with, so
// `fleet config set job-log-retention` (which only changes the file) did not
// stop a running daemon from deleting at the old window, and a daemon started
// with pruning off never pruned. Each run now reads the file.
func TestJobLogPrunerReadsTheRetentionEachRun(t *testing.T) {
	for _, tc := range []struct {
		name, inMemory, onDisk string
		kept                   bool
	}{
		{"turned off after start", "7d", "0", true},
		{"turned on after start", "0", "7d", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := newImportTestApp(t)
			cfg := app.Config
			cfg.Runtime.JobLogRetention = tc.onDisk
			if err := SaveConfig(ConfigPath(app.ConfigDir), cfg); err != nil {
				t.Fatal(err)
			}
			app.Config.Runtime.JobLogRetention = tc.inMemory
			store := NewJobStore(app.ConfigDir)
			old := time.Now().Add(-30 * 24 * time.Hour).UTC()
			if err := store.write(jobsDocument{Counter: 1, Jobs: []JobRecord{{
				ID: 1, Server: "gone", Logfile: "/var/tmp/fleet-job-1-x.log", Status: JobDone, Started: old, Finished: old,
			}}}); err != nil {
				t.Fatal(err)
			}
			// A cancelled context: the startup run happens, then the loop ends.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			app.runJobLogPruner(ctx)
			jobs, err := store.List()
			if err != nil {
				t.Fatal(err)
			}
			if kept := len(jobs) == 1; kept != tc.kept {
				t.Fatalf("job record kept = %v, want %v (retention %q in the file, %q when started)", kept, tc.kept, tc.onDisk, tc.inMemory)
			}
		})
	}
}
