// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cenvero/fleet/internal/logs"
)

// jobLogPruneInterval is how often the daemon reaps expired job logs.
const jobLogPruneInterval = 1 * time.Hour

// PruneJobLogs deletes job logs older than the configured retention, on BOTH
// sides:
//   - the controller's tracked job records (jobs.json) and each one's remote
//     /var/tmp/fleet-job-*.log (via rm -f), and
//   - any ORPHANED fleet-job logs still sitting in /var/tmp on managed servers
//     (an mtime sweep, so logs from a re-installed controller are cleaned too).
//
// It is best-effort and idempotent: unreachable servers are skipped, and when
// retention is 0/"off"/"never" it does nothing. Returns how many controller
// records were removed.
func (a *App) PruneJobLogs(ctx context.Context) (int, error) {
	return a.pruneJobLogs(ctx, a.Config.JobLogRetentionDuration())
}

func (a *App) pruneJobLogs(ctx context.Context, retention time.Duration) (int, error) {
	if retention <= 0 {
		return 0, nil // pruning disabled
	}
	cutoff := time.Now().Add(-retention).UTC()
	exec := func(server, command string) (string, int, error) {
		res, err := a.ExecCommandContext(ctx, server, command)
		if err != nil {
			return "", 0, err
		}
		return res.Stdout, res.ExitCode, nil
	}

	store := NewJobStore(a.ConfigDir)
	removed, pruneErr := store.Prune(cutoff, exec)

	// Orphan sweep: delete fleet-job logs older than the window that no record
	// references. `find -mtime +N` counts whole 24h periods; round the window UP
	// to days so we never sweep a file that is still inside the retention window.
	days := int((retention + 24*time.Hour - time.Nanosecond) / (24 * time.Hour))
	if days < 1 {
		days = 1
	}
	// A log is old by its mtime, but a running job may stay quiet for longer
	// than that (a long sleep, or output written elsewhere): the logs of the
	// jobs still running are never swept. Without a readable job list nothing
	// is swept at all.
	jobs, err := store.List()
	if err != nil {
		return removed, errors.Join(pruneErr, err)
	}
	var running []string
	for _, j := range jobs {
		if j.Status == JobRunning && j.Logfile != "" {
			running = append(running, filepath.Base(j.Logfile))
		}
	}
	servers, _ := a.ListServers()
	if err := a.sweepOrphanJobLogs(ctx, servers, buildJobLogSweep(days, running)); err != nil {
		return removed, err
	}

	if removed > 0 {
		_ = a.AuditLog.Append(logs.AuditEntry{
			Action:   "job.logs.pruned",
			Target:   "controller",
			Operator: a.operator(),
			Details:  fmt.Sprintf("removed %d job record(s) older than %s", removed, retention),
		})
	}
	return removed, pruneErr
}

// buildJobLogSweep builds the orphan sweep run on each server: it deletes
// fleet-job logs (and the scripts of killed jobs) in /var/tmp not modified for more than days, except the
// logs named in keep (the controller's running jobs) and any log whose job
// still runs on the server. A log's name carries its job's nonce, and the
// job's wrapper carries "FLEETEXIT:<nonce>:" in its command line for as long
// as it runs, so a job another controller started, or one whose record is
// gone, is spared too. Where the server cannot tell (no /proc, no ps), only
// the names in keep are spared, as the sweep has always deleted the rest.
func buildJobLogSweep(days int, keep []string) string {
	perFile := `for f do n=${f##*-}; n=${n%.script}; n=${n%.log}; ` +
		`case $n in ''|*[!0-9a-f]*) ;; *) ` +
		`if [ -r /proc/self/cmdline ]; then grep -qsa -e "[F]LEETEXIT:$n:" /proc/[0-9]*/cmdline && continue; ` +
		`elif p=$(ps -A -ww -o args= 2>/dev/null) && [ -n "$p" ]; then printf '%s\n' "$p" | grep -qs -e "[F]LEETEXIT:$n:" && continue; fi ;; esac; ` +
		`rm -f -- "$f"; done`
	var b strings.Builder
	fmt.Fprintf(&b, "find %s -maxdepth 1 \\( -name 'fleet-job-*.log' -o -name 'fleet-job-*.log.script' \\) -type f -mtime +%d", shellQuote(jobLogDir), days)
	for _, name := range keep {
		b.WriteString(" ! -name " + shellQuote(name) + " ! -name " + shellQuote(jobScriptFile(name)))
	}
	b.WriteString(" -exec sh -c " + shellQuote(perFile) + " sh {} \\; 2>/dev/null || true")
	return b.String()
}

// jobSweepCursor is where the next orphan sweep starts in the (sorted) server
// list. The sweep runs under a time budget, and it used to start at the first
// server every run and check the budget only between servers, so on a large or
// slow fleet the late servers were never swept. Each run now resumes where the
// previous one stopped; a new process starts at a random offset.
var jobSweepCursor = func() *atomic.Int64 {
	var c atomic.Int64
	c.Store(rand.Int63()) // #nosec G404 -- load spreading, not security
	return &c
}()

// sweepOrphanJobLogs runs the sweep command on every server, starting at the
// rotating cursor and stopping as soon as ctx (the pruner's budget) expires —
// including in the middle of a slow server's call. It returns ctx.Err() when it
// had to stop early; the next run continues from the first server not swept.
func (a *App) sweepOrphanJobLogs(ctx context.Context, servers []ServerRecord, sweep string) error {
	n := len(servers)
	if n == 0 {
		return nil
	}
	start := int(jobSweepCursor.Load() % int64(n))
	if start < 0 {
		start += n
	}
	done := 0
	defer func() { jobSweepCursor.Store(int64((start + done) % n)) }()
	for ; done < n; done++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		srv := servers[(start+done)%n]
		_, _ = a.ExecCommandContext(ctx, srv.Name, sweep) // best-effort; unreachable servers skipped
		if err := ctx.Err(); err != nil {
			return err // this server's sweep was cut short: retry it first next time
		}
	}
	return nil
}

// runJobLogPruner runs the job-log pruner once at startup and then on a ticker
// while the daemon is alive, so expired job logs are reaped on both the
// controller and the managed servers without any operator action.
//
// The retention is read from the config file on every run, not taken from
// the config the daemon started with: `fleet config set job-log-retention`
// changes the file only, and a running daemon kept pruning at the old window
// (or, started with pruning off, never pruned at all). A config that cannot
// be read skips the run.
func (a *App) runJobLogPruner(ctx context.Context) {
	prune := func() {
		retention, ok := a.currentJobLogRetention()
		if !ok || retention <= 0 {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		_, _ = a.pruneJobLogs(cctx, retention)
	}
	prune()
	ticker := time.NewTicker(jobLogPruneInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			prune()
		}
	}
}

// currentJobLogRetention reads job-log-retention from the config file as it
// is now. ok is false when the file cannot be read.
func (a *App) currentJobLogRetention() (time.Duration, bool) {
	cfg, err := LoadConfigShared(ConfigPath(a.ConfigDir))
	if err != nil {
		return 0, false
	}
	return cfg.JobLogRetentionDuration(), true
}
