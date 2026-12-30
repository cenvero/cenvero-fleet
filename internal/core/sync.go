// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/pkg/proto"
)

// DefaultSyncInterval is how often the writer side is re-scanned for changes.
const DefaultSyncInterval = time.Second

// Mirror-deletion safety rails. Without SyncOptions.AllowMassDelete a pass
// deletes nothing when the writer is empty, when it would delete more than
// syncMaxDeletesPerPass replica entries, or when it would delete more than half
// of the replica entries it knows about (once at least syncMassDeleteMinimum
// entries are involved, so small trees can still lose a file or two). The
// deletions are held back, reported once, and re-evaluated on every pass.
const (
	syncMaxDeletesPerPass = 100
	syncMassDeleteMinimum = 10
)

// SyncDirection selects which side is the authoritative writer (source of truth).
// The other side becomes a read-only replica that mirrors the writer.
type SyncDirection string

const (
	// SyncFromLocal makes the local directory the writer and the server the
	// replica (push).
	SyncFromLocal SyncDirection = "local"
	// SyncFromRemote makes the server directory the writer and the local
	// directory the replica (pull).
	SyncFromRemote SyncDirection = "remote"
)

// SyncOptions configures a live mirror.
type SyncOptions struct {
	Interval time.Duration // re-scan interval (default 1s)
	// NoDelete never deletes anything on the replica: replica-only entries are
	// kept, and a path whose kind differs (a writer file where the replica has a
	// directory, or the reverse) is reported and skipped.
	NoDelete bool
	// AllowMassDelete lifts the per-pass deletion safety rails (empty writer,
	// more than syncMaxDeletesPerPass deletions, more than half of the replica).
	AllowMassDelete bool
	// DryRun runs a single pass that reports what would be copied and deleted
	// without changing either side, then returns nil.
	DryRun   bool
	Parallel int           // parallel streams per file copy
	From     SyncDirection // which side is the writer; default local
	// AllowHeld, when set, is asked in a pass whose held deletions are those of
	// the last SyncHeld event: true lets them through this once.
	AllowHeld func() bool
	// BeforeChange, when set, is asked before a pass changes anything. An error
	// ends the sync with it: what may be read or written can have changed since it
	// began.
	BeforeChange func() error
	// Local is as in FileTransferOptions: it opens the local folder every time
	// something in it is listed or changed, and vets the files that are read.
	Local LocalAccess
	// MaxErrorWait, when set, lets the time between two attempts grow up to it
	// while they fail.
	MaxErrorWait time.Duration
}

// SyncEventKind classifies a sync event.
type SyncEventKind string

const (
	SyncCopy   SyncEventKind = "copy"   // a file was propagated writer -> replica
	SyncDelete SyncEventKind = "delete" // a replica file absent on the writer was removed
	SyncReady  SyncEventKind = "ready"  // initial mirror complete, now watching
	SyncError  SyncEventKind = "error"
	// SyncSkip reports a path sync leaves alone: a symlink, a type conflict
	// under NoDelete, or a replica directory that holds entries sync never
	// touches. Each path is reported once.
	SyncSkip SyncEventKind = "skip"
	// SyncHeld reports deletions refused by a safety rail (Count entries). It is
	// reported again only when the held set changes.
	SyncHeld SyncEventKind = "held"
	// SyncNotice carries information that is neither a change nor an error.
	SyncNotice SyncEventKind = "notice"
	// SyncWork says that a pass has Count files and folders to compare or to
	// copy. Each of them ends in a SyncCopy, SyncSame or SyncError.
	SyncWork SyncEventKind = "work"
	// SyncSame reports a file whose content is the same on both sides.
	SyncSame SyncEventKind = "same"
	// SyncPass marks the end of a scan pass, with Count deletions held back.
	// Callers may ignore it.
	SyncPass SyncEventKind = "pass"
)

// SyncEvent is reported to the caller as the sync runs.
type SyncEvent struct {
	Kind    SyncEventKind
	Path    string // relative path within the synced directory
	Bytes   int64
	Err     error
	Message string // SyncSkip, SyncHeld, SyncNotice: what happened and why
	Reason  string // SyncHeld: why alone
	Count   int    // SyncHeld, SyncPass: how many deletions are held back
	Files   int    // SyncPass: how many files the writer has; -1 when it could not be read
	DryRun  bool   // SyncCopy, SyncDelete: would happen; nothing was changed
}

type fileKind uint8

const (
	fileKindRegular fileKind = iota
	fileKindDirectory
)

type fileMeta struct {
	kind        fileKind
	modUnixNano int64
	size        int64
}

func (m fileMeta) isDir() bool { return m.kind == fileKindDirectory }

// syncScan is one side's snapshot. skipped lists the entries sync never touches
// (symlinks, .git metadata and names that are not valid UTF-8, by relative
// path, with the reason); root is the
// directory the agent actually listed, for remote scans.
type syncScan struct {
	entries map[string]fileMeta
	skipped map[string]string
	root    string
}

const (
	syncSkipSymlink = "symlink (not followed)"
	syncSkipVCS     = ".git metadata"
	// The request that would copy or delete it carries the path as JSON text,
	// which cannot hold such a name: it would act on another file, or none.
	syncSkipName = "name is not valid UTF-8 (rename it to sync it)"
)

// errSyncAbsent is returned by a syncPlan.remove whose target was already gone:
// the replica is in the wanted state, so the delete counts as done.
var errSyncAbsent = errors.New("already absent")

// syncPlan abstracts the writer/replica sides so one loop drives both push and
// pull.
type syncPlan struct {
	scanWriter         func() (syncScan, error)
	scanReplica        func() (syncScan, error)
	copy               func(rel string, meta fileMeta) (int64, error) // writer -> replica
	remove             func(rel string, meta fileMeta) error          // delete on replica
	ensureReplicaDir   func() error
	transientCopyError func(error) bool
	// same reports whether the replica already holds the writer's content for
	// a regular file of equal size. nil, an error or false means copy.
	same func(rel string, meta fileMeta) (bool, error)
	// probeCase reports whether the replica's filesystem folds case. nil
	// means the replica's case behaviour is already set in caseInsensitive.
	probeCase func() (bool, error)
	// replicaAbsent reports whether the replica root does not exist yet
	// (used by a dry run, which must not create it).
	replicaAbsent func() bool
	// caseInsensitive is shared with the plan's closures; nil means
	// case-sensitive.
	caseInsensitive *bool
}

func (p syncPlan) foldsCase() bool { return p.caseInsensitive != nil && *p.caseInsensitive }

// fold returns the key under which the replica stores rel.
func (p syncPlan) fold(rel string) string {
	if p.foldsCase() {
		return strings.ToLower(rel)
	}
	return rel
}

// syncPending tracks state carried between passes. copies and deletes failed
// after a successful writer scan and force another attempt even when the
// source metadata does not change again. The rest is kept deliberately and
// does not keep the scan interval short.
type syncPending struct {
	copies  map[string]struct{}
	deletes map[string]fileMeta
	// deferred: writer entries whose copy waits for a removal or a conflict at
	// that path (or an ancestor) to clear.
	deferred map[string]struct{}
	// held: deletions refused by a safety rail.
	held map[string]fileMeta
	// conflicts: replica entries kept although the writer has the same path
	// with the other kind (NoDelete, or a kept directory). Their writer paths
	// and descendants are not copied.
	conflicts map[string]fileMeta
	// untouchable: folded replica paths the scan skipped (symlinks, .git).
	untouchable map[string]struct{}
	// kept: folded replica directories that contain an untouchable entry and
	// so can never be emptied.
	kept map[string]struct{}
	// reported: skip messages already delivered.
	reported map[string]struct{}
}

func newSyncPending() *syncPending {
	return &syncPending{
		copies:      make(map[string]struct{}),
		deletes:     make(map[string]fileMeta),
		deferred:    make(map[string]struct{}),
		held:        make(map[string]fileMeta),
		conflicts:   make(map[string]fileMeta),
		untouchable: make(map[string]struct{}),
		kept:        make(map[string]struct{}),
		reported:    make(map[string]struct{}),
	}
}

// reportOnce delivers a SyncSkip for rel the first time key is seen.
func (p *syncPending) reportOnce(events func(SyncEvent), key, rel, message string) {
	if _, done := p.reported[key]; done {
		return
	}
	p.reported[key] = struct{}{}
	events(SyncEvent{Kind: SyncSkip, Path: rel, Message: message})
}

// noteReplicaSkips records replica entries the scan left out so they, and the
// directories holding them, are never deleted or overwritten.
func (p *syncPending) noteReplicaSkips(plan syncPlan, skipped map[string]string, events func(SyncEvent)) {
	for _, rel := range slices.Sorted(maps.Keys(skipped)) {
		key := plan.fold(rel)
		p.untouchable[key] = struct{}{}
		for dir := path.Dir(key); dir != "."; dir = path.Dir(dir) {
			p.kept[dir] = struct{}{}
		}
		if why := skipped[rel]; why != syncSkipVCS {
			p.reportOnce(events, "replica:"+rel, rel, "replica "+why)
		}
	}
}

// SyncDir keeps two directories mirrored, live, until ctx is cancelled.
//
// One side is the writer (source of truth, chosen by opts.From) and the other is
// a read-only replica. The writer is pushed to the replica once, then re-scanned
// every Interval: files that are new or differ are copied to the replica
// (overriding it), and — unless NoDelete is set — replica files that do not exist
// on the writer are removed, so the replica becomes an exact mirror. Symlinks
// are never followed and .git metadata is skipped on both sides. Deletions are
// held back by the safety rails described at syncMaxDeletesPerPass unless
// AllowMassDelete is set. It returns ctx.Err() when stopped, or nil after the
// single pass of a DryRun.
func (a *App) SyncDir(ctx context.Context, serverName, localDir, remoteDir string, opts SyncOptions, events func(SyncEvent)) error {
	if events == nil {
		events = func(SyncEvent) {}
	}
	server, err := a.serverForPaths(ctx, serverName, remoteDir)
	if err != nil {
		return err
	}
	style := TargetPathStyleForServer(server)
	// Refuse "." and ".." BEFORE cleaning: a mirror deletes replica extras, so
	// `…/files/x/..` must be an error, never a quiet mirror of the parent. (The
	// agent refuses such paths too, but only sees the cleaned path from here.)
	if err := rejectDotComponents(style, remoteDir); err != nil {
		return err
	}
	localDir = filepath.Clean(localDir)
	remoteDir = style.Clean(remoteDir)
	interval := opts.Interval
	if interval <= 0 {
		interval = DefaultSyncInterval
	}
	pull := opts.From == SyncFromRemote
	replicaStyle := style

	plan := a.makeSyncPlan(ctx, serverName, localDir, remoteDir, opts, pull, style)
	if pull {
		if err := ValidateTargetPath(NativePathStyle(), localDir); err != nil {
			return err
		}
		replicaStyle = NativePathStyle()
		if opts.DryRun {
			// The probe writes a temporary file; a dry run assumes the
			// platform default instead.
			*plan.caseInsensitive = runtime.GOOS == "windows" || runtime.GOOS == "darwin"
		} else {
			*plan.caseInsensitive, err = LocalPathCaseInsensitive(localDir)
			if err != nil {
				return err
			}
		}
		plan.probeCase = nil
	} else {
		if err := ValidateTargetPath(style, remoteDir); err != nil {
			return err
		}
		// Writer is local; it must exist.
		info, err := os.Stat(localDir)
		if err != nil {
			return fmt.Errorf("local directory: %w", err)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", localDir)
		}
		if opts.DryRun || style.IsWindows() {
			// A dry run must not create the remote probe; Windows folds case.
			*plan.caseInsensitive = style.IsWindows()
			plan.probeCase = nil
		}
	}
	if opts.DryRun {
		plan = dryRunSyncPlan(plan)
		inner := events
		events = func(e SyncEvent) {
			if e.Kind == SyncCopy || e.Kind == SyncDelete {
				e.DryRun = true
			}
			inner(e)
		}
	}

	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   "file.sync.start",
		Target:   serverName,
		Operator: a.operator(),
		Details:  syncAuditDetails(serverName, localDir, remoteDir, opts),
	})
	stopAudit := func() {
		_ = a.AuditLog.Append(logs.AuditEntry{
			Action:   "file.sync.stop",
			Target:   serverName,
			Operator: a.operator(),
			Details:  syncAuditDetails(serverName, localDir, remoteDir, opts),
		})
	}

	var refused error
	if check := opts.BeforeChange; check != nil {
		opts.BeforeChange = func() error {
			refused = check()
			return refused
		}
	}
	prev := map[string]fileMeta{}
	pending := newSyncPending()
	first := true
	ready := false
	rootNoticed := false
	noticeRoot := func(resolved string) {
		if rootNoticed || resolved == "" || style.Clean(resolved) == remoteDir {
			return
		}
		if style.IsWindows() && strings.EqualFold(style.Clean(resolved), remoteDir) {
			return
		}
		rootNoticed = true
		events(SyncEvent{Kind: SyncNotice, Message: fmt.Sprintf("the server resolves %s to %s; the mirror is applied there", remoteDir, resolved)})
	}
	wait, troubled := interval, time.Duration(0)
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		scanStart := time.Now()
		scan, err := plan.scanWriter()
		writer := scan.entries
		scanDur := time.Since(scanStart)
		// Anything to do (or retry) keeps the scan at the configured interval;
		// a quiet tree is re-scanned progressively less often.
		active := err != nil || first || !sameTree(writer, prev) || pending.outstanding()
		if err == nil {
			if pull {
				noticeRoot(scan.root)
			}
			for _, rel := range slices.Sorted(maps.Keys(scan.skipped)) {
				if why := scan.skipped[rel]; why != syncSkipVCS {
					pending.reportOnce(events, "writer:"+rel, rel, why)
				}
			}
			if plan.probeCase != nil {
				// Probe the replica once, before it is validated against or
				// written to. A failed probe aborts the pass and is retried.
				var folds bool
				if folds, err = plan.probeCase(); err != nil {
					err = fmt.Errorf("probe replica case sensitivity: %w", err)
				} else {
					*plan.caseInsensitive = folds
					plan.probeCase = nil
				}
			}
		}
		if err == nil {
			err = validateTreeForStyleCase(writer, replicaStyle, plan.foldsCase())
		}
		if err != nil {
			// A local writer can legitimately delete a file while WalkDir is
			// inspecting it. Abort this entire scan (never reconcile a partial
			// tree) and retry on the next tick, but do not surface normal source
			// churn as an operational failure.
			if pull || !errors.Is(err, os.ErrNotExist) {
				events(SyncEvent{Kind: SyncError, Err: err})
			}
			if opts.DryRun {
				stopAudit()
				return err
			}
		} else {
			var replica map[string]fileMeta
			if first {
				// Re-create and re-scan the replica until the entire initial
				// reconciliation succeeds. This avoids declaring readiness
				// prematurely and retries transient mkdir, copy, and delete failures.
				if err = plan.ensureReplicaDir(); err != nil {
					events(SyncEvent{Kind: SyncError, Err: fmt.Errorf("create replica directory: %w", err)})
				} else {
					var rscan syncScan
					rscan, err = plan.scanReplica()
					if err != nil {
						events(SyncEvent{Kind: SyncError, Err: err})
					} else {
						replica = rscan.entries
						if !pull {
							noticeRoot(rscan.root)
						}
						pending.noteReplicaSkips(plan, rscan.skipped, events)
					}
				}
				if err != nil && opts.DryRun {
					stopAudit()
					return err
				}
			}
			if err == nil {
				complete := syncReconcile(ctx, writer, replica, prev, first, opts, plan, pending, events)
				if refused != nil {
					stopAudit()
					return refused
				}
				prev = writer
				if opts.DryRun {
					stopAudit()
					return nil
				}
				if first && complete {
					first = false
				}
				// Ready means the initial mirror is in place: every operation
				// succeeded and no deletion is held back by a safety rail.
				if !first && !ready && len(pending.held) == 0 {
					events(SyncEvent{Kind: SyncReady})
					ready = true
				}
			}
		}
		pass := SyncEvent{Kind: SyncPass, Count: len(pending.held), Files: -1}
		if writer != nil {
			pass.Files = 0
			for _, meta := range writer {
				if !meta.isDir() {
					pass.Files++
				}
			}
		}
		events(pass)
		select {
		case <-ctx.Done():
			stopAudit()
			return ctx.Err()
		case <-timer.C:
		}
		wait = nextSyncWait(interval, wait, active || pending.outstanding(), scanDur)
		if opts.MaxErrorWait > 0 && (err != nil || pending.outstanding()) {
			troubled = min(max(2*troubled, interval), opts.MaxErrorWait)
			wait = max(wait, troubled)
		} else {
			troubled = 0
		}
		timer.Reset(wait)
	}
}

// dryRunSyncPlan turns every replica mutation of p into a no-op that reports
// success, and treats a replica root that does not exist yet as empty.
func dryRunSyncPlan(p syncPlan) syncPlan {
	p.copy = func(_ string, meta fileMeta) (int64, error) { return meta.size, nil }
	p.remove = func(string, fileMeta) error { return nil }
	p.ensureReplicaDir = func() error { return nil }
	p.transientCopyError = nil
	scanReplica, absent := p.scanReplica, p.replicaAbsent
	p.scanReplica = func() (syncScan, error) {
		scan, err := scanReplica()
		if err != nil && absent != nil && absent() {
			return syncScan{entries: map[string]fileMeta{}}, nil
		}
		return scan, err
	}
	return p
}

// syncIdleCeiling is the longest a quiet sync waits between scans (unless the
// configured interval is itself longer).
const syncIdleCeiling = 5 * time.Second

// nextSyncWait picks the delay before the next writer scan. Any change or
// outstanding retry resets it to the configured interval; each quiet scan
// doubles it up to eight intervals (at most syncIdleCeiling). It never lets
// scanning take more than about a third of the time, so a huge tree is not
// re-walked back to back.
func nextSyncWait(base, current time.Duration, active bool, scanDur time.Duration) time.Duration {
	if active {
		current = base
	} else {
		ceiling := max(base, min(8*base, syncIdleCeiling))
		current = min(max(current, base)*2, ceiling)
	}
	return max(current, 2*scanDur)
}

// sameTree reports whether two writer snapshots are identical.
func sameTree(a, b map[string]fileMeta) bool {
	if len(a) != len(b) {
		return false
	}
	for rel, meta := range a {
		if other, ok := b[rel]; !ok || other != meta {
			return false
		}
	}
	return true
}

func (p *syncPending) outstanding() bool {
	return len(p.copies) > 0 || len(p.deletes) > 0
}

func (a *App) makeSyncPlan(ctx context.Context, serverName, localDir, remoteDir string, opts SyncOptions, pull bool, style TargetPathStyle) syncPlan {
	xfer := FileTransferOptions{Parallel: opts.Parallel, Local: opts.Local}
	caseInsensitive := new(bool)
	if pull {
		openReplica := func(create bool) (*os.Root, error) {
			if opts.Local != nil {
				return opts.Local.OpenTree(localDir, 0o750, create)
			}
			if !create {
				return os.OpenRoot(localDir)
			}
			return openVerifiedLocalDir(localDir, 0o750)
		}
		return syncPlan{
			scanWriter: func() (syncScan, error) { return a.scanRemoteForSync(serverName, remoteDir) },
			scanReplica: func() (syncScan, error) {
				return scanLocalFor(opts.Local, localDir, true)
			},
			copy: func(rel string, meta fileMeta) (int64, error) {
				localRel := filepath.FromSlash(rel)
				if _, err := SafeLocalJoin(localDir, localRel); err != nil {
					return 0, err
				}
				root, err := openReplica(true)
				if err != nil {
					return 0, err
				}
				defer root.Close()
				if meta.isDir() {
					return 0, root.MkdirAll(localRel, 0o750)
				}
				remotePath := style.Join(remoteDir, rel)
				confined := xfer
				confined.localRoot = localDir
				confined.localRel = rel
				confined.localDir = root
				res, err := a.DownloadFileContext(ctx, serverName, remotePath, "", confined, nil)
				return res.Entry.Size, err
			},
			remove: func(rel string, _ fileMeta) error {
				localRel := filepath.FromSlash(rel)
				if _, err := SafeLocalJoin(localDir, localRel); err != nil {
					return err
				}
				root, err := openReplica(true)
				if err != nil {
					return err
				}
				defer root.Close()
				err = root.Remove(localRel)
				if errors.Is(err, fs.ErrNotExist) {
					return errSyncAbsent
				}
				return err
			},
			ensureReplicaDir: func() error {
				root, err := openReplica(true)
				if err != nil {
					return err
				}
				return root.Close()
			},
			same: func(rel string, meta fileMeta) (bool, error) {
				root, err := openReplica(false)
				if err != nil {
					return false, err
				}
				defer root.Close()
				f, err := root.Open(filepath.FromSlash(rel))
				if err != nil {
					return false, err
				}
				defer f.Close()
				return a.remoteFileMatches(serverName, style.Join(remoteDir, rel), f, meta.size)
			},
			replicaAbsent: func() bool {
				_, err := os.Lstat(localDir)
				return errors.Is(err, fs.ErrNotExist)
			},
			caseInsensitive: caseInsensitive,
		}
	}
	return syncPlan{
		scanWriter: func() (syncScan, error) {
			scan, err := scanLocalFor(opts.Local, localDir, true)
			if err != nil && errors.Is(err, fs.ErrNotExist) {
				// Entries vanishing mid-walk are normal churn (retried quietly);
				// a writer root that is gone is not.
				if _, serr := os.Stat(localDir); serr != nil {
					return scan, fmt.Errorf("writer directory %s is unavailable: %v", localDir, serr)
				}
			}
			return scan, err
		},
		scanReplica: func() (syncScan, error) { return a.scanRemoteForSync(serverName, remoteDir) },
		copy: func(rel string, meta fileMeta) (int64, error) {
			remotePath := style.Join(remoteDir, rel)
			if meta.isDir() {
				return 0, a.RemoteMkdir(serverName, remotePath)
			}
			res, err := a.UploadFileContext(ctx, serverName, filepath.Join(localDir, filepath.FromSlash(rel)), remotePath, xfer, nil)
			return res.Size, err
		},
		remove: func(rel string, _ fileMeta) error {
			target := style.Join(remoteDir, rel)
			err := a.RemoteDelete(serverName, target, false)
			if err != nil && a.remotePathAbsent(serverName, style, target, *caseInsensitive) {
				return errSyncAbsent
			}
			return err
		},
		ensureReplicaDir:   func() error { return a.RemoteMkdir(serverName, remoteDir) },
		transientCopyError: func(err error) bool { return errors.Is(err, os.ErrNotExist) },
		same: func(rel string, meta fileMeta) (bool, error) {
			path := filepath.Join(localDir, filepath.FromSlash(rel))
			f, err := os.Open(path) // #nosec G304 -- a file inside the operator-chosen writer directory
			if err != nil {
				return false, err
			}
			defer f.Close()
			if opts.Local != nil {
				info, err := f.Stat()
				if err == nil {
					err = opts.Local.CheckSource(path, info)
				}
				if err != nil {
					return false, err
				}
			}
			return a.remoteFileMatches(serverName, style.Join(remoteDir, rel), f, meta.size)
		},
		probeCase: func() (bool, error) { return a.remoteDirCaseInsensitive(serverName, style, remoteDir) },
		replicaAbsent: func() bool {
			return a.remotePathAbsent(serverName, style, remoteDir, style.IsWindows())
		},
		caseInsensitive: caseInsensitive,
	}
}

// syncProbeBatch bounds how many ranges one file.probe call asks the agent to
// hash.
const syncProbeBatch = 1024

// remoteFileMatches reports whether the remote regular file holds exactly the
// size bytes of local. The agent hashes its copy range by range (file.probe),
// so equal content costs no transfer. Any range the agent does not answer
// counts as a difference.
func (a *App) remoteFileMatches(serverName, remotePath string, local *os.File, size int64) (bool, error) {
	info, err := local.Stat()
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() != size {
		return false, nil
	}
	server, err := a.GetServer(serverName)
	if err != nil {
		return false, err
	}
	chunks := buildChunks(size, proto.MaxRawChunkBytes)
	for start := 0; start < len(chunks); start += syncProbeBatch {
		batch := chunks[start:min(start+syncProbeBatch, len(chunks))]
		idx := make([]int, len(batch))
		ranges := make([]proto.FileRange, len(batch))
		for i, c := range batch {
			idx[i] = i
			ranges[i] = proto.FileRange{Offset: c.offset, Length: c.length}
		}
		res, err := decodeResult[proto.FileProbeResult](a.callRPC(server, proto.Envelope{
			Action:  proto.ActionFileProbe,
			Payload: proto.FileProbePayload{Path: remotePath, Ranges: ranges},
		}))
		if err != nil {
			return false, err
		}
		if !res.Exists || res.CurrentSize != size {
			return false, nil
		}
		remote := make(map[int64]proto.FileRangeChecksum, len(res.RangeChecksums))
		for _, rc := range res.RangeChecksums {
			remote[rc.Offset] = rc
		}
		localSums := hashFileChunks(local, batch, idx)
		for i, c := range batch {
			rc, ok := remote[c.offset]
			if !ok || rc.Length != c.length || localSums[i] == "" || rc.SHA256 != localSums[i] {
				return false, nil
			}
		}
	}
	return true, nil
}

// remotePathAbsent reports whether p is confirmed missing on the server: its
// parent lists without it, or the parent is itself absent. An unanswered
// listing is not a confirmation.
func (a *App) remotePathAbsent(serverName string, style TargetPathStyle, p string, caseInsensitive bool) bool {
	parent := style.Dir(p)
	if parent == p || parent == "." || parent == "" {
		return false
	}
	res, err := a.ListRemoteDirHidden(serverName, parent, true)
	if err != nil {
		return a.remotePathAbsent(serverName, style, parent, caseInsensitive)
	}
	if res.Complete() != nil {
		return false
	}
	name := style.Base(p)
	for _, e := range res.Entries {
		got := e.RawName()
		if got == "" {
			got = style.Base(e.Path)
		}
		if got == name || (caseInsensitive && strings.EqualFold(got, name)) {
			return false
		}
	}
	return true
}

// remoteDirCaseInsensitive probes whether the server's filesystem at dir folds
// case: it creates a randomly named lower-case directory in the nearest
// existing directory, looks it up in upper case, and removes it again.
func (a *App) remoteDirCaseInsensitive(serverName string, style TargetPathStyle, dir string) (bool, error) {
	if style.IsWindows() {
		return true, nil
	}
	for {
		st, err := a.StatRemoteFile(serverName, dir)
		if err == nil && (st.Entry.IsDir || st.Entry.Type == proto.FileEntryTypeDirectory) {
			break
		}
		parent := style.Dir(dir)
		if parent == dir || parent == "." || parent == "" {
			if err == nil {
				err = fmt.Errorf("%s is not a directory", dir)
			}
			return false, fmt.Errorf("no existing remote directory to probe for %s: %w", dir, err)
		}
		dir = parent
	}
	id, err := randomLocalTransferID()
	if err != nil {
		return false, err
	}
	name := ".fleet-case-probe-" + id
	probe := style.Join(dir, name)
	if err := a.RemoteMkdir(serverName, probe); err != nil {
		return false, err
	}
	defer func() { _ = a.RemoteDelete(serverName, probe, false) }()
	if _, err := a.StatRemoteFile(serverName, style.Join(dir, strings.ToUpper(name))); err == nil {
		return true, nil
	}
	// The upper-case name is missing. Make sure that is not just an
	// unreachable server before calling the filesystem case-sensitive.
	if _, err := a.StatRemoteFile(serverName, probe); err != nil {
		return false, err
	}
	return false, nil
}

// syncReconcile copies new/changed writer entries to the replica and (unless
// NoDelete) removes replica entries that the writer no longer has. Deletions
// run child-before-parent; directory creation runs parent-before-child; regular
// files transfer only after their parent directories exist. It returns true
// when every operation selected for this pass succeeded; deletions held back by
// a safety rail and conflicts skipped under NoDelete are reported through
// events and do not make the pass incomplete. A writer entry whose copy was
// dropped because the source vanished is taken out of writer (or reset to its
// prev metadata), so the caller's next prev never claims it reached the
// replica.
func syncReconcile(ctx context.Context, writer, replica, prev map[string]fileMeta, first bool, opts SyncOptions, plan syncPlan, pending *syncPending, events func(SyncEvent)) bool {
	complete := true
	base := prev
	if first {
		base = replica
	}
	fold := plan.fold
	writerByFold := make(map[string]string, len(writer))
	for rel := range writer {
		writerByFold[fold(rel)] = rel
	}
	// lookupWriter finds the writer entry stored at rel on the replica, which
	// may differ in case on a case-insensitive replica.
	lookupWriter := func(rel string) (fileMeta, bool) {
		if meta, ok := writer[rel]; ok {
			return meta, true
		}
		if w, ok := writerByFold[fold(rel)]; ok {
			return writer[w], true
		}
		return fileMeta{}, false
	}

	// Paths whose writer version never reached the replica (blocked by a
	// conflict, a held or failed removal, or an entry sync leaves alone) must
	// not be judged from prev, which describes the writer, not the replica.
	conflictsAtStart := maps.Clone(pending.conflicts)
	deferredAtStart := maps.Clone(pending.deferred)

	// Settle state carried from earlier passes against this writer snapshot.
	for rel, meta := range pending.deletes {
		if current, ok := writer[rel]; (ok && current.kind == meta.kind) || opts.NoDelete {
			delete(pending.deletes, rel)
		}
	}
	for rel, meta := range pending.held {
		if current, ok := writer[rel]; (ok && current.kind == meta.kind) || opts.NoDelete {
			delete(pending.held, rel)
		}
	}
	for rel, meta := range pending.conflicts {
		current, ok := lookupWriter(rel)
		if ok && current.kind != meta.kind {
			continue
		}
		delete(pending.conflicts, rel)
		if ok {
			// The writer matches the replica's kind again: bring its content over.
			pending.deferred[writerByFold[fold(rel)]] = struct{}{}
		}
	}
	addConflict := func(rel string, replicaMeta fileMeta, message string) {
		pending.conflicts[rel] = replicaMeta
		pending.reportOnce(events, "conflict:"+rel, rel, message)
	}

	// Remove absent entries and type conflicts before creating replacements.
	// A complete writer scan is a prerequisite for calling syncReconcile, so an
	// incomplete scan can never turn an omitted path into a deletion.
	removeSet := make(map[string]fileMeta, len(pending.deletes)+len(pending.held))
	if !opts.NoDelete {
		maps.Copy(removeSet, pending.deletes)
		maps.Copy(removeSet, pending.held)
	}
	for rel, old := range base {
		current, exists := writer[rel]
		if exists && current.kind == old.kind {
			continue
		}
		if _, ok := conflictsAtStart[rel]; ok {
			continue
		}
		if _, ok := pending.untouchable[fold(rel)]; ok {
			continue
		}
		if _, ok := deferredAtStart[rel]; ok && !first {
			continue
		}
		if opts.NoDelete {
			// Never delete: keep replica extras, and skip a path whose kind
			// differs from the writer's (also under a case-only difference).
			if current, ok := lookupWriter(rel); ok && current.kind != old.kind {
				addConflict(rel, old, syncConflictMessage(current, old)+"; kept (--no-delete)")
			}
			continue
		}
		if _, kept := pending.kept[fold(rel)]; kept && old.isDir() {
			if exists {
				addConflict(rel, old, syncConflictMessage(current, old)+"; the directory holds .git or a symlink that sync leaves alone, so it is kept")
			} else {
				pending.reportOnce(events, "kept:"+rel, rel, "kept: holds .git or a symlink that sync leaves alone")
			}
			continue
		}
		removeSet[rel] = old
	}

	// Safety rails: an empty writer or a mass deletion is held back whole.
	if n := len(removeSet); n > 0 && !opts.AllowMassDelete {
		known := len(removeSet)
		for rel := range base {
			if _, ok := removeSet[rel]; !ok {
				known++
			}
		}
		reason := syncMassDeleteReason(n, len(writer), known)
		if reason != "" && !opts.DryRun && opts.AllowHeld != nil && maps.Equal(removeSet, pending.held) && opts.AllowHeld() {
			reason = ""
		}
		if reason != "" {
			if opts.DryRun {
				events(SyncEvent{Kind: SyncHeld, Count: n, Reason: reason, Message: fmt.Sprintf("a real run would refuse these %d deletions: %s; pass --allow-mass-delete to allow them", n, reason)})
			} else {
				if !maps.Equal(removeSet, pending.held) {
					events(SyncEvent{Kind: SyncHeld, Count: n, Reason: reason, Message: fmt.Sprintf("refusing to delete %d replica entries: %s; nothing was deleted (pass --allow-mass-delete to allow it, or --dry-run to review)", n, reason)})
				}
				pending.held = removeSet
				clear(pending.deletes)
				removeSet = nil
			}
		}
	}
	if removeSet != nil {
		clear(pending.held)
	}
	mayChange := func(n int) bool {
		return n == 0 || opts.DryRun || opts.BeforeChange == nil || opts.BeforeChange() == nil
	}
	if !mayChange(len(removeSet)) {
		return false
	}
	for _, rel := range sortedMetaKeys(removeSet, true) {
		if ctx.Err() != nil {
			complete = false
			break
		}
		meta := removeSet[rel]
		err := plan.remove(rel, meta)
		if errors.Is(err, errSyncAbsent) {
			delete(pending.deletes, rel)
			continue
		}
		if err != nil {
			pending.deletes[rel] = meta
			complete = false
			events(SyncEvent{Kind: SyncError, Path: rel, Err: err})
			continue
		}
		delete(pending.deletes, rel)
		events(SyncEvent{Kind: SyncDelete, Path: rel})
	}

	// A writer entry is blocked while its replica path (or an ancestor) still
	// holds something sync did not, or may not, remove.
	failed := make(map[string]struct{}, len(pending.deletes))
	for rel := range pending.deletes {
		failed[fold(rel)] = struct{}{}
	}
	skipped := make(map[string]struct{}, len(pending.held)+len(pending.conflicts)+len(pending.untouchable))
	for rel := range pending.held {
		skipped[fold(rel)] = struct{}{}
	}
	for rel := range pending.conflicts {
		skipped[fold(rel)] = struct{}{}
	}
	maps.Copy(skipped, pending.untouchable)
	blockedBy := func(rel string) (failedDelete, skip bool) {
		for key := fold(rel); key != "."; key = path.Dir(key) {
			if _, ok := failed[key]; ok {
				failedDelete = true
			}
			if _, ok := skipped[key]; ok {
				skip = true
			}
		}
		return failedDelete, skip
	}

	// Create directories first (parents before children), then transfer
	// regular files. Type-conflict removals that failed remain pending and
	// block replacing that exact path.
	var dirs, files []string
	verify := make(map[string]bool)
	for _, rel := range sortedMetaKeys(writer, false) {
		meta := writer[rel]
		_, retry := pending.copies[rel]
		_, deferred := pending.deferred[rel]
		needCopy := retry || deferred
		check := false
		if first {
			r, ok := replica[rel]
			switch {
			case !ok || r.kind != meta.kind:
				needCopy = true
			case meta.isDir():
			case r.size != meta.size:
				needCopy = true
			case !needCopy && meta.size > 0:
				// Same size proves nothing (mtimes are not preserved): compare
				// the content before trusting the replica's copy.
				check = true
			}
		} else {
			old, ok := prev[rel]
			needCopy = needCopy || !ok || old != meta
		}
		if !needCopy && !check {
			continue
		}
		if failedDelete, skip := blockedBy(rel); failedDelete || skip {
			pending.deferred[rel] = struct{}{}
			if failedDelete {
				complete = false
			}
			if _, linked := pending.untouchable[fold(rel)]; linked {
				pending.reportOnce(events, "untouchable:"+rel, rel, "the replica has a symlink or .git entry here; not replaced")
			}
			continue
		}
		delete(pending.deferred, rel)
		if meta.isDir() {
			dirs = append(dirs, rel)
		} else {
			files = append(files, rel)
			verify[rel] = check
		}
	}
	var mu sync.Mutex // guards pending, complete, dropped and event delivery
	var dropped []string
	copyOne := func(rel string) {
		if ctx.Err() != nil {
			mu.Lock()
			complete = false
			mu.Unlock()
			return
		}
		meta := writer[rel]
		if verify[rel] && plan.same != nil {
			if same, err := plan.same(rel, meta); err == nil && same {
				mu.Lock()
				events(SyncEvent{Kind: SyncSame, Path: rel, Bytes: meta.size})
				mu.Unlock()
				return
			}
		}
		bytes, err := plan.copy(rel, meta)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			complete = false
			if plan.transientCopyError != nil && plan.transientCopyError(err) {
				delete(pending.copies, rel)
				dropped = append(dropped, rel)
				return
			}
			pending.copies[rel] = struct{}{}
			if ctx.Err() == nil { // a copy cut short by stopping sync is not a failure
				events(SyncEvent{Kind: SyncError, Path: rel, Err: err})
			}
			return
		}
		delete(pending.copies, rel)
		events(SyncEvent{Kind: SyncCopy, Path: rel, Bytes: bytes})
	}
	if !mayChange(len(dirs) + len(files)) {
		return false
	}
	if n := len(dirs) + len(files); n > 0 {
		events(SyncEvent{Kind: SyncWork, Count: n})
	}
	if len(dirs) == 1 {
		copyOne(dirs[0])
	} else {
		_ = forEachDirLevel(dirs, func(rel string) error { copyOne(rel); return nil })
	}
	// Files are independent of each other once their directories exist, so
	// they move concurrently like a directory transfer (each copy still uses
	// the parallel chunk engine over the pooled connection).
	sem := make(chan struct{}, dirTransferConcurrency)
	var wg sync.WaitGroup
	for _, rel := range files {
		if len(files) == 1 {
			copyOne(rel)
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(rel string) {
			defer wg.Done()
			defer func() { <-sem }()
			copyOne(rel)
		}(rel)
	}
	wg.Wait()

	// A source file that vanished before its copy never reached the replica in
	// this version: keep the previous snapshot's view of it so the next pass
	// neither deletes a path that was never created nor forgets an old copy.
	for _, rel := range dropped {
		if old, ok := prev[rel]; ok && !first {
			writer[rel] = old
		} else {
			delete(writer, rel)
		}
	}

	// A source path deleted while its copy was pending should be removed from
	// the replica, not copied from a path that no longer exists.
	for rel := range pending.copies {
		if _, ok := writer[rel]; !ok {
			delete(pending.copies, rel)
		}
	}
	for rel := range pending.deferred {
		if _, ok := writer[rel]; !ok {
			delete(pending.deferred, rel)
		}
	}
	return complete
}

// syncMassDeleteReason explains why deleting n of known replica entries while
// the writer has writerEntries is held back, or returns "" to allow it.
func syncMassDeleteReason(n, writerEntries, known int) string {
	switch {
	case writerEntries == 0:
		return "the writer directory is empty"
	case n > syncMaxDeletesPerPass:
		return fmt.Sprintf("more than %d deletions in one pass", syncMaxDeletesPerPass)
	case n >= syncMassDeleteMinimum && 2*n > known:
		return fmt.Sprintf("more than half of the %d replica entries", known)
	}
	return ""
}

func syncConflictMessage(writerMeta, replicaMeta fileMeta) string {
	kind := func(m fileMeta) string {
		if m.isDir() {
			return "a directory"
		}
		return "a file"
	}
	return "type conflict: the writer has " + kind(writerMeta) + " where the replica has " + kind(replicaMeta)
}

// sortedMetaKeys orders directories parent-before-child and before regular
// files for creation/copy. With deepestFirst it reverses that safety order so
// files and child directories are removed before their parents.
func sortedMetaKeys(entries map[string]fileMeta, deepestFirst bool) []string {
	out := make([]string, 0, len(entries))
	for rel := range entries {
		out = append(out, rel)
	}
	depth := func(rel string) int { return strings.Count(rel, "/") }
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		ad, bd := depth(a), depth(b)
		if ad != bd {
			if deepestFirst {
				return ad > bd
			}
			return ad < bd
		}
		if entries[a].isDir() != entries[b].isDir() {
			if deepestFirst {
				return !entries[a].isDir()
			}
			return entries[a].isDir()
		}
		return a < b
	})
	return out
}

// scanLocalDir returns every regular file and directory under root. Symlinks
// and special files fail the entire scan so callers never operate on a partial
// writer snapshot. Hidden entries are included.
func scanLocalDir(root string) (map[string]fileMeta, error) {
	scan, err := scanLocalTree(root, false)
	return scan.entries, err
}

// scanLocalTree is scanLocalDir with the sync rules when forSync is set:
// symlinks below root and names that are not valid UTF-8 are recorded in
// skipped instead of failing the scan (and never followed), and .git entries
// are skipped without being descended into.
func scanLocalTree(root string, forSync bool) (syncScan, error) {
	return scanTree(root, forSync, func(entry fs.WalkDirFunc) error {
		return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			rel, relErr := filepath.Rel(root, p)
			if relErr != nil {
				return fmt.Errorf("resolve relative path for %s: %w", p, relErr)
			}
			return entry(filepath.ToSlash(rel), d, err)
		})
	})
}

// scanLocalFor is scanLocalTree of the folder that local opens, if there is one.
func scanLocalFor(local LocalAccess, path string, forSync bool) (syncScan, error) {
	if local == nil {
		return scanLocalTree(path, forSync)
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return syncScan{}, fmt.Errorf("refusing symlink in recursive tree: %s", path)
	}
	dir, err := local.OpenTree(path, 0, false)
	if err != nil {
		return syncScan{}, err
	}
	defer dir.Close()
	return scanTree(path, forSync, func(entry fs.WalkDirFunc) error { return fs.WalkDir(dir.FS(), ".", entry) })
}

// scanTree collects what walk finds in the folder root. It is given the paths
// relative to it, with slashes.
func scanTree(root string, forSync bool, walk func(entry fs.WalkDirFunc) error) (syncScan, error) {
	out := map[string]fileMeta{}
	skipped := map[string]string{}
	err := walk(func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		p := filepath.Join(root, filepath.FromSlash(rel))
		if forSync && rel != "." {
			badName := !utf8.ValidString(d.Name())
			if badName || isVCSName(d.Name()) || d.Type()&os.ModeSymlink != 0 {
				if badName {
					skipped[rel] = syncSkipName
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				key, err := cleanRelativeKey(rel)
				if err != nil {
					return fmt.Errorf("resolve safe relative path for %s: %w", p, err)
				}
				if isVCSName(d.Name()) {
					skipped[key] = syncSkipVCS
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				skipped[key] = syncSkipSymlink
				return nil
			}
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink in recursive tree: %s", p)
		}
		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("stat %s: %w", p, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink in recursive tree: %s", p)
		}
		if rel == "." {
			if !info.IsDir() {
				return fmt.Errorf("%s is not a directory", root)
			}
			return nil
		}
		key, err := cleanRelativeKey(rel)
		if err != nil {
			return fmt.Errorf("resolve safe relative path for %s: %w", p, err)
		}
		if info.IsDir() {
			out[key] = fileMeta{kind: fileKindDirectory}
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing non-regular file in recursive tree: %s", p)
		}
		out[key] = fileMeta{kind: fileKindRegular, modUnixNano: info.ModTime().UnixNano(), size: info.Size()}
		return nil
	})
	if err != nil {
		return syncScan{}, err
	}
	return syncScan{entries: out, skipped: skipped}, nil
}

// isVCSName reports whether a path component is git metadata, which sync never
// copies or deletes.
func isVCSName(name string) bool { return strings.EqualFold(name, ".git") }

// vcsComponent reports whether any component of the relative key is .git, and
// whether it is the last one.
func vcsComponent(key string) (found, last bool) {
	parts := strings.Split(key, "/")
	for i, part := range parts {
		if isVCSName(part) {
			return true, i == len(parts)-1
		}
	}
	return false, false
}

// cleanRelativeKey validates the internal slash-separated relative-key form.
// Callers normalize their actual separator first (filepath.ToSlash locally;
// TargetPathStyle.Relative remotely). A remaining backslash is therefore a
// literal POSIX filename character that Windows cannot represent faithfully in
// a mixed-target transfer; reject it instead of silently turning it into a
// directory separator.
func cleanRelativeKey(value string) (string, error) {
	if value == "" || strings.ContainsAny(value, "\\\x00\n\r") {
		return "", fmt.Errorf("unsafe or non-portable relative path %q", value)
	}
	if !utf8.ValidString(value) {
		return "", fmt.Errorf("the name %q is not valid UTF-8, so it cannot be copied; rename it first", value)
	}
	if strings.HasPrefix(value, "/") || TargetPathWindows.IsAbs(value) {
		return "", fmt.Errorf("unsafe relative path %q", value)
	}
	for _, part := range strings.Split(value, "/") {
		if part == ".." {
			return "", fmt.Errorf("unsafe relative path %q", value)
		}
	}
	clean := path.Clean(value)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("unsafe relative path %q", value)
	}
	return clean, nil
}

// validateTreeForStyle verifies that every slash-neutral relative entry can be
// represented injectively on the destination. It runs before destination roots
// or directories are created, preventing partial copies when a POSIX source has
// names that collide or are invalid on a Windows target.
func validateTreeForStyle(entries map[string]fileMeta, style TargetPathStyle) error {
	return validateTreeForStyleCase(entries, style, style.IsWindows())
}

func validateTreeForLocalDestination(entries map[string]fileMeta, destination string) error {
	caseInsensitive, err := LocalPathCaseInsensitive(destination)
	if err != nil {
		return err
	}
	return validateTreeForStyleCase(entries, NativePathStyle(), caseInsensitive)
}

// validateTreeForLocalRoot is validateTreeForLocalDestination for an opened
// destination folder.
func validateTreeForLocalRoot(entries map[string]fileMeta, dest *os.Root) error {
	caseInsensitive, err := LocalRootCaseInsensitive(dest)
	if err != nil {
		return err
	}
	return validateTreeForStyleCase(entries, NativePathStyle(), caseInsensitive)
}

func validateTreeForStyleCase(entries map[string]fileMeta, style TargetPathStyle, caseInsensitive bool) error {
	// Some native POSIX-syntax filesystems (notably default macOS APFS) resolve
	// components case-insensitively. Track implicit prefixes when either the path
	// style or the concrete destination filesystem folds case.
	normalized := make(map[string]string, len(entries))
	metaByKey := make(map[string]fileMeta, len(entries))
	for rel, meta := range entries {
		clean, err := cleanRelativeKey(rel)
		if err != nil {
			return fmt.Errorf("invalid relative path %q: %w", rel, err)
		}
		parts := strings.Split(clean, "/")
		for _, part := range parts {
			if err := ValidateTargetPathComponent(style, part); err != nil {
				return fmt.Errorf("destination cannot represent %q: %w", rel, err)
			}
		}
		for i := range parts {
			prefix := strings.Join(parts[:i+1], "/")
			key := prefix
			if caseInsensitive {
				key = strings.ToLower(key)
			}
			if previous, exists := normalized[key]; exists && previous != prefix {
				return fmt.Errorf("destination path collision between %q and %q", previous, prefix)
			}
			normalized[key] = prefix
		}
		key := clean
		if caseInsensitive {
			key = strings.ToLower(key)
		}
		metaByKey[key] = meta
	}
	for key := range metaByKey {
		parts := strings.Split(key, "/")
		for i := 1; i < len(parts); i++ {
			ancestor := strings.Join(parts[:i], "/")
			if ancestorMeta, exists := metaByKey[ancestor]; exists && !ancestorMeta.isDir() {
				return fmt.Errorf("destination path %q conflicts with file %q", normalized[key], normalized[ancestor])
			}
		}
	}
	return nil
}

// maxRemoteScanDepth and maxRemoteScanFiles bound a recursive remote listing so
// a malicious or malformed agent cannot exhaust the controller's stack/memory
// with a self-referential or enormous directory tree.
const (
	maxRemoteScanDepth = 64
	maxRemoteScanFiles = 1_000_000
)

func requireRemoteRegular(entry proto.FileEntry, remotePath string) error {
	kind, err := remoteEntryKind(entry)
	if err != nil {
		return err
	}
	if kind != fileKindRegular {
		return fmt.Errorf("%s is a directory", remotePath)
	}
	return nil
}

func remoteEntryKind(entry proto.FileEntry) (fileKind, error) {
	if entry.Type == "" {
		return 0, fmt.Errorf("refusing unclassified remote entry %s: agent must be updated to report file types", entry.Path)
	}
	if entry.IsSymlink || entry.Type == proto.FileEntryTypeSymlink {
		return 0, fmt.Errorf("refusing symlink in recursive remote tree: %s", entry.Path)
	}
	switch entry.Type {
	case proto.FileEntryTypeDirectory:
		return fileKindDirectory, nil
	case proto.FileEntryTypeRegular:
		return fileKindRegular, nil
	case proto.FileEntryTypeOther:
		return 0, fmt.Errorf("refusing special file in recursive remote tree: %s", entry.Path)
	default:
		return 0, fmt.Errorf("refusing unknown remote entry type %q for %s", entry.Type, entry.Path)
	}
}

// scanRemoteDir recursively lists a remote directory tree as relpath ->
// metadata. Listing errors, symlinks, and unsafe entries fail the entire scan so
// a partial writer tree can never be mistaken for deletions. Hidden entries are
// always included. The walk is bounded in depth and total entries; the agent is
// not trusted to be honest about its tree.
func (a *App) scanRemoteDir(serverName, root string) (map[string]fileMeta, error) {
	scan, err := a.scanRemote(serverName, root, false)
	return scan.entries, err
}

// scanRemoteForSync is scanRemoteDir with the sync rules: symlinks are recorded
// in skipped instead of failing the scan (and never descended into), and .git
// entries are skipped.
func (a *App) scanRemoteForSync(serverName, root string) (syncScan, error) {
	return a.scanRemote(serverName, root, true)
}

func (a *App) scanRemote(serverName, root string, forSync bool) (syncScan, error) {
	server, err := a.serverForPaths(context.Background(), serverName, root)
	if err != nil {
		return syncScan{}, err
	}
	style := TargetPathStyleForServer(server)
	// Unknown capabilities (a server never reached yet) are worth one try.
	if len(server.Capabilities) == 0 || slices.Contains(server.Capabilities, proto.CapabilityFileTree) {
		// One round trip for the whole tree. A tree too large for one reply,
		// or an agent that turns out not to implement it, falls back to
		// listing directory by directory below.
		scan, handled, err := a.scanRemoteTree(server, style, root, forSync)
		if handled {
			return scan, err
		}
	}

	rootRes, err := a.ListRemoteDirHidden(serverName, root, true)
	if err != nil {
		return syncScan{}, fmt.Errorf("list remote sync root %s: %w", root, err)
	}
	if err := rootRes.Complete(); err != nil {
		return syncScan{}, err
	}
	resolvedRoot := rootRes.Path
	if resolvedRoot == "" {
		resolvedRoot = root
	}
	resolvedRoot = style.Clean(resolvedRoot)
	scan := syncScan{entries: map[string]fileMeta{}, skipped: map[string]string{}, root: resolvedRoot}
	out := scan.entries

	// Breadth first, listing every directory of a level concurrently: a deep
	// tree used to cost one serial round trip per directory on every scan.
	level := rootRes.Entries
	for depth := 0; len(level) > 0; depth++ {
		if depth > maxRemoteScanDepth {
			return syncScan{}, fmt.Errorf("remote directory tree exceeds maximum depth %d", maxRemoteScanDepth)
		}
		var subdirs []string
		for _, e := range level {
			if len(out) >= maxRemoteScanFiles {
				return syncScan{}, fmt.Errorf("remote directory tree exceeds maximum of %d entries", maxRemoteScanFiles)
			}
			isDir, err := addRemoteEntry(&scan, style, resolvedRoot, e, forSync)
			if err != nil {
				return syncScan{}, err
			}
			if isDir {
				subdirs = append(subdirs, e.Path)
			}
		}
		listings := make([][]proto.FileEntry, len(subdirs))
		sem := make(chan struct{}, dirTransferConcurrency)
		var wg sync.WaitGroup
		var errs firstError
		for i, dir := range subdirs {
			wg.Add(1)
			sem <- struct{}{}
			go func(i int, dir string) {
				defer wg.Done()
				defer func() { <-sem }()
				sub, err := a.ListRemoteDirHidden(serverName, dir, true)
				if err == nil {
					err = sub.Complete()
				}
				if err != nil {
					errs.set(fmt.Errorf("list remote sync directory %s: %w", dir, err))
					return
				}
				listings[i] = sub.Entries
			}(i, dir)
		}
		wg.Wait()
		if err := errs.get(); err != nil {
			return syncScan{}, err
		}
		level = nil
		for _, entries := range listings {
			level = append(level, entries...)
		}
	}
	return scan, nil
}

// invalidUTF8Prefix cuts rel after its first component that is not valid
// UTF-8, so a directory with such a name is skipped as one entry.
func invalidUTF8Prefix(rel string) string {
	end := 0
	for part := range strings.SplitSeq(rel, "/") {
		end += len(part)
		if !utf8.ValidString(part) {
			break
		}
		end++ // the slash
	}
	return rel[:min(end, len(rel))]
}

// addRemoteEntry validates one remote entry and records it under its safe
// relative key. It reports whether the entry is a directory to descend into.
// With forSync, .git entries (and anything below one), symlinks and names that
// are not valid UTF-8 are recorded in scan.skipped instead.
func addRemoteEntry(scan *syncScan, style TargetPathStyle, resolvedRoot string, e proto.FileEntry, forSync bool) (bool, error) {
	out := scan.entries
	rel, err := style.Relative(resolvedRoot, e.RawPath())
	if err != nil {
		return false, fmt.Errorf("remote path %q is outside scan root %q: %w", e.RawPath(), resolvedRoot, err)
	}
	if forSync && !utf8.ValidString(rel) {
		scan.skipped[invalidUTF8Prefix(rel)] = syncSkipName
		return false, nil
	}
	key, err := cleanRelativeKey(rel)
	if err != nil {
		return false, fmt.Errorf("remote path %q is not safely representable: %w", e.RawPath(), err)
	}
	if forSync {
		if found, last := vcsComponent(key); found {
			if last {
				scan.skipped[key] = syncSkipVCS
			}
			return false, nil
		}
		if e.IsSymlink || e.Type == proto.FileEntryTypeSymlink {
			scan.skipped[key] = syncSkipSymlink
			return false, nil
		}
	}
	kind, err := remoteEntryKind(e)
	if err != nil {
		return false, err
	}
	if kind == fileKindDirectory {
		out[key] = fileMeta{kind: fileKindDirectory}
		return true, nil
	}
	out[key] = fileMeta{kind: fileKindRegular, modUnixNano: e.ModTime.UnixNano(), size: e.Size}
	return false, nil
}

// scanRemoteTree scans root with one file.tree call. handled is false when the
// caller should fall back to per-directory listing (a truncated tree, or an
// agent that does not implement file.tree after all).
func (a *App) scanRemoteTree(server ServerRecord, style TargetPathStyle, root string, forSync bool) (syncScan, bool, error) {
	resp, err := a.callRPC(server, proto.Envelope{
		Action:  proto.ActionFileTree,
		Payload: proto.FileTreePayload{Path: root, ShowHidden: true, MaxEntries: maxTreeScanEntries, MaxDepth: maxRemoteScanDepth},
	})
	if err != nil {
		return syncScan{}, true, fmt.Errorf("list remote sync root %s: %w", root, err)
	}
	if resp.Error != nil {
		if resp.Error.Code == errCodeUnsupportedAction {
			return syncScan{}, false, nil
		}
		return syncScan{}, true, fmt.Errorf("list remote sync root %s: %w", root, remoteErr(resp.Error))
	}
	tree, err := proto.DecodePayload[proto.FileTreeResult](resp.Payload)
	if err != nil {
		return syncScan{}, true, err
	}
	if tree.Truncated {
		return syncScan{}, false, nil
	}
	resolvedRoot := tree.Path
	if resolvedRoot == "" {
		resolvedRoot = root
	}
	resolvedRoot = style.Clean(resolvedRoot)
	scan := syncScan{entries: make(map[string]fileMeta, len(tree.Entries)), skipped: map[string]string{}, root: resolvedRoot}
	for _, e := range tree.Entries {
		if len(scan.entries) >= maxRemoteScanFiles {
			return syncScan{}, true, fmt.Errorf("remote directory tree exceeds maximum of %d entries", maxRemoteScanFiles)
		}
		if _, err := addRemoteEntry(&scan, style, resolvedRoot, e, forSync); err != nil {
			return syncScan{}, true, err
		}
	}
	// The agent bounds depth itself; never trust that alone.
	for key := range scan.entries {
		if strings.Count(key, "/") > maxRemoteScanDepth {
			return syncScan{}, true, fmt.Errorf("remote directory tree exceeds maximum depth %d", maxRemoteScanDepth)
		}
	}
	return scan, true, nil
}

// maxTreeScanEntries is how many entries scanRemoteDir asks file.tree for; a
// bigger tree is listed per directory instead.
const maxTreeScanEntries = 50_000

func syncAuditDetails(server, localDir, remoteDir string, opts SyncOptions) string {
	dir := "local->remote"
	if opts.From == SyncFromRemote {
		dir = "remote->local"
	}
	details := fmt.Sprintf("%s (%s) %s:%s", localDir, dir, server, remoteDir)
	if opts.NoDelete {
		details += " no-delete"
	}
	if opts.AllowMassDelete {
		details += " allow-mass-delete"
	}
	if opts.DryRun {
		details += " dry-run"
	}
	return details
}

// SyncSummary returns a one-line "writer → replica" banner for the CLI.
func SyncSummary(server, localDir, remoteDir string, from SyncDirection) string {
	local := localDir
	remote := server + ":" + strings.TrimRight(remoteDir, "/")
	if from == SyncFromRemote {
		return remote + "  →  " + local + "   (server is the writer)"
	}
	return local + "  →  " + remote + "   (local is the writer)"
}
