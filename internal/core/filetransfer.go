// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

const (
	// sshChannelWindowBytes mirrors the flow-control window golang.org/x/crypto
	// gives every SSH channel (64 packets x 32 KiB). It is not configurable, and
	// it is the ceiling on how many bytes one channel can have in flight before
	// it must stop and wait for the peer to acknowledge. Transfer defaults are
	// chosen against it.
	sshChannelWindowBytes = 2 * 1024 * 1024 // 2 MiB

	// transferChunkHeadroom is the part of the channel window a chunk leaves
	// free for its envelope. A chunk must fit in the window together with its
	// JSON header and frame lengths; if it overshoots by even a few bytes the
	// sender stalls until the receiver returns window credit, which
	// golang.org/x/crypto only does in batches of at least 96 KiB — a whole
	// extra round trip per chunk (measured at 100 ms RTT: 227 ms per 2 MiB chunk
	// versus 116 ms per 1920 KiB chunk).
	transferChunkHeadroom = 128 * 1024

	// DefaultParallelStreams is the number of concurrent fleet-rpc channels a
	// transfer uses when nothing else is configured.
	//
	// This is the main lever on a long link. Each channel has its own 2 MiB
	// window, so bytes in flight is streams x window and throughput on a
	// latency-bound path is roughly (streams x 2 MiB) / round-trip time. At the
	// previous default of 4 that capped a 100 ms path near 80 MB/s no matter how
	// much bandwidth was available; 8 channels double the ceiling for the same
	// total buffer memory, because the chunk size below halved.
	DefaultParallelStreams = 8

	// DefaultChunkSizeBytes is the raw chunk size for one file.read/file.write:
	// the channel window minus transferChunkHeadroom.
	//
	// A chunk larger than the window cannot be written in one go: the sender
	// fills the window, stalls, and waits for the peer to drain it, so an
	// oversized chunk buys no extra bytes in flight and only adds latency and
	// per-worker memory. Chunks travel as raw binary frames, so this is also the
	// true wire size.
	DefaultChunkSizeBytes = sshChannelWindowBytes - transferChunkHeadroom

	// maxEffectiveChunkBytes caps configured chunk sizes at transfer time for
	// the same reason: anything larger only stalls on the window. Larger
	// configured values (including the previous 2 MiB default, and the 8 MiB
	// the protocol allows) are still accepted and simply clamped.
	maxEffectiveChunkBytes = DefaultChunkSizeBytes

	// maxTransferChunks caps the number of chunks a single transfer may plan.
	// The chunk plan is sized from a size the *remote agent reports* (download)
	// or the local file (upload); without a ceiling a malicious/buggy agent that
	// reports an absurd size would make buildChunks allocate an unbounded slice
	// and OOM the controller. At the default chunk size this still permits a
	// ~480 GiB transfer, which is far beyond any realistic single-file move.
	maxTransferChunks = 1 << 18 // 262144
	// maxTransferFileBytes is a hard ceiling on a single transfer's size,
	// independent of chunk size, so a tiny chunk size can't be combined with a
	// huge reported size to slip past maxTransferChunks. 8 TiB.
	maxTransferFileBytes = int64(8) * 1024 * 1024 * 1024 * 1024
)

// transferRetryDelay is the backoff between per-chunk retry attempts. It
// mirrors the SSH reconnect delay in production and is lowered by tests.
var transferRetryDelay = sshReconnectDelay

// FileTransferOptions overrides the resolved per-server/global defaults for a
// single transfer. Zero fields inherit the resolved default.
type FileTransferOptions struct {
	Parallel  int
	ChunkSize int64
	RemoteDir string

	// SkipAudit makes a single-file download (DownloadFile,
	// DownloadFileContext) write no audit entry of its own, neither for
	// success nor for failure. Only for a caller that records the same
	// download itself: the web console downloads to a private temporary file
	// first, and an entry naming that file is noise. Uploads, copies and
	// recursive transfers ignore it.
	SkipAudit bool

	// Local, when set, opens the controller's folders a transfer writes in and
	// vets the files it reads, instead of the transfer using their paths
	// directly. The web console checks there what a path really led to.
	Local LocalAccess

	// MarkForeign has a download marked as coming from another computer, so that
	// the system asks before it runs it (fsx.MarkForeign). The web console and the
	// apps set it, where a file is opened with a click. The command line and synced
	// folders don't: scripts run what they have fetched, and nobody is there to ask.
	MarkForeign bool

	// localRoot/localRel are set only by recursive download and sync-pull
	// primitives. They confine remote-derived relative paths beneath a single
	// descriptor-backed local root: localDir, which the caller holds open.
	localRoot string
	localRel  string
	localDir  *os.Root

	// keepRemoteMode installs a download with the remote permission bits
	// exactly, instead of filtering them through the umask and dropping
	// group/other write. Only for files staged in a private directory to
	// be packed again (an archive must record the members' real modes).
	keepRemoteMode bool
}

// LocalAccess is the controller side of a transfer (see
// FileTransferOptions.Local).
type LocalAccess interface {
	// OpenParent opens the folder the file path is written in, creating it
	// when it is missing.
	OpenParent(path string) (*os.Root, error)
	// OpenTree opens the folder a tree is read from or written into. With
	// create it is made with perm when it is missing.
	OpenTree(path string, perm os.FileMode, create bool) (*os.Root, error)
	// CheckSource vets the file info, which is open and was opened as path,
	// before any of it is sent.
	CheckSource(path string, info os.FileInfo) error
}

// ProgressUpdate is emitted periodically during a transfer.
type ProgressUpdate struct {
	BytesDone     int64   `json:"bytes_done"`
	TotalBytes    int64   `json:"total_bytes"`
	RatePerSec    float64 `json:"rate_per_sec"`
	ActiveStreams int     `json:"active_streams"`
	Done          bool    `json:"done"`
	Err           string  `json:"error,omitempty"`
}

// ProgressFunc receives transfer progress. It may be nil. It can be called
// concurrently from worker goroutines, so implementations must be safe for that.
type ProgressFunc func(ProgressUpdate)

// effectiveFileTransferDefaults merges per-server overrides over the global
// runtime defaults over the hard-coded engine defaults. Chunk size is clamped
// to proto.MaxRawChunkBytes; the engine additionally clamps it to the channel
// window when a transfer runs (see resolveTransferOptions).
func (a *App) effectiveFileTransferDefaults(server ServerRecord) FileTransferDefaults {
	global := a.liveConfig().Runtime.FileTransfer
	out := FileTransferDefaults{
		RemoteDir:       firstNonEmptyString(server.FileTransfer.RemoteDir, global.RemoteDir),
		ParallelStreams: firstPositiveInt(server.FileTransfer.ParallelStreams, global.ParallelStreams, DefaultParallelStreams),
		ChunkSizeBytes:  firstPositiveInt64(server.FileTransfer.ChunkSizeBytes, global.ChunkSizeBytes, DefaultChunkSizeBytes),
	}
	if out.ChunkSizeBytes > proto.MaxRawChunkBytes {
		out.ChunkSizeBytes = proto.MaxRawChunkBytes
	}
	return out
}

// FileTransferDefaultsFor returns the merged (per-server over global over
// engine) file-transfer defaults for a server. Used by the CLI and web UI to
// display effective settings.
func (a *App) FileTransferDefaultsFor(serverName string) (FileTransferDefaults, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return FileTransferDefaults{}, err
	}
	return a.effectiveFileTransferDefaults(server), nil
}

// clampChunkSize bounds a configured chunk size to what fits in one SSH channel
// window with its envelope.
func clampChunkSize(size int64) int64 {
	if size <= 0 {
		return DefaultChunkSizeBytes
	}
	return min(size, maxEffectiveChunkBytes)
}

func (a *App) resolveTransferOptions(server ServerRecord, opts FileTransferOptions) FileTransferOptions {
	d := a.effectiveFileTransferDefaults(server)
	resolved := FileTransferOptions{
		Parallel:  firstPositiveInt(opts.Parallel, d.ParallelStreams),
		ChunkSize: clampChunkSize(firstPositiveInt64(opts.ChunkSize, d.ChunkSizeBytes)),
		RemoteDir: firstNonEmptyString(opts.RemoteDir, d.RemoteDir),
	}
	// A recursive directory transfer runs dirTransferConcurrency files at once
	// and each file may use `Parallel` channels, so the peak channel count is
	// the product. `parallel_streams` is operator-configurable with no upper
	// bound, so keep one file's share bounded; transferChannelBudget bounds the
	// total on the shared connection.
	if maxParallel := transport.MaxChannelsPerConn / dirTransferConcurrency; resolved.Parallel > maxParallel {
		resolved.Parallel = maxParallel
	}
	if server.Mode == transport.ModeReverse && !serverSupportsReverseMultiplex(server) {
		// An agent that cannot accept controller-opened channels leaves the hub
		// with one mutex-serialised channel, so parallel streams are impossible.
		// Transfers stay chunked, resumable and checksummed — just single-stream.
		resolved.Parallel = 1
	}
	return resolved
}

// serverSupportsReverseMultiplex reports whether a reverse agent accepts extra
// fleet-rpc channels opened by the controller, which is what allows a reverse
// transfer to run more than one stream.
func serverSupportsReverseMultiplex(server ServerRecord) bool {
	return slices.Contains(server.Capabilities, proto.CapabilityReverseMultiplex)
}

// ---- simple lightweight RPC browsing (one-shot, no channel pool) ----

// ListRemoteDir lists a directory on a managed server (hidden entries excluded).
func (a *App) ListRemoteDir(serverName, remotePath string) (proto.FileListResult, error) {
	return a.ListRemoteDirHidden(serverName, remotePath, false)
}

// RemoteMkdir creates a directory on a managed server.
func (a *App) RemoteMkdir(serverName, remotePath string) error {
	if err := a.validateRemoteTargetPath(serverName, remotePath); err != nil {
		return err
	}
	return a.simpleFileOp(serverName, proto.ActionFileMkdir, proto.FileMkdirPayload{Path: remotePath}, "file.mkdir", remotePath)
}

// RemoteDelete removes a file or directory on a managed server.
func (a *App) RemoteDelete(serverName, remotePath string, recursive bool) error {
	server, err := a.serverForPaths(context.Background(), serverName, remotePath)
	if err != nil {
		return err
	}
	if err := rejectDotComponents(TargetPathStyleForServer(server), remotePath); err != nil {
		return err
	}
	target := remotePath
	if recursive {
		target += " recursive=true"
	}
	return a.simpleFileOp(serverName, proto.ActionFileDelete, proto.FileDeletePayload{Path: remotePath, Recursive: recursive}, "file.delete", target)
}

// RemoteRename renames/moves a path on a managed server.
func (a *App) RemoteRename(serverName, from, to string) error {
	server, err := a.serverForPaths(context.Background(), serverName, from)
	if err != nil {
		return err
	}
	if err := rejectDotComponents(TargetPathStyleForServer(server), from); err != nil {
		return err
	}
	if err := a.validateRemoteTargetPath(serverName, to); err != nil {
		return err
	}
	if TargetPathStyleForServer(server).IsWindows() {
		if err := a.refuseFolderOverFile(serverName, from, to); err != nil {
			return err
		}
	}
	return a.renameRemote(serverName, from, to)
}

// refuseFolderOverFile refuses to rename a folder onto a file. Windows would
// replace the file with the folder, and it would be gone without a word; every
// other system refuses such a rename itself.
func (a *App) refuseFolderOverFile(serverName, from, to string) error {
	dst, err := a.StatRemoteFile(serverName, to)
	if err != nil || dst.Entry.IsDir {
		return nil // nothing there, or a folder: the rename itself decides
	}
	if src, err := a.StatRemoteFile(serverName, from); err != nil || !src.Entry.IsDir {
		return nil
	}
	return &remoteError{Code: errCodeRenameFailed, Message: fmt.Sprintf("cannot replace the file %s with the folder %s", to, from)}
}

func (a *App) renameRemote(serverName, from, to string) error {
	return a.simpleFileOp(serverName, proto.ActionFileRename, proto.FileRenamePayload{From: from, To: to}, "file.rename", from+" -> "+to)
}

func (a *App) validateRemoteTargetPath(serverName, target string) error {
	server, err := a.serverForPaths(context.Background(), serverName, target)
	if err != nil {
		return err
	}
	style := TargetPathStyleForServer(server)
	if err := rejectDotComponents(style, target); err != nil {
		return err
	}
	return ValidateTargetPath(style, target)
}

func (a *App) simpleFileOp(serverName, action string, payload any, auditAction, target string) error {
	server, err := a.GetServer(serverName)
	if err != nil {
		return err
	}
	resp, err := a.callRPC(server, proto.Envelope{Action: action, Payload: payload})
	if err == nil && resp.Error != nil {
		err = remoteErr(resp.Error)
	}
	if err != nil {
		// Attempts that fail (refused by the agent's file root, missing path,
		// unreachable) are audited too, not only successes.
		_ = a.AuditLog.Append(logs.AuditEntry{
			Action:   auditAction + ".failed",
			Target:   serverName,
			Operator: a.operator(),
			Details:  target + " error=" + err.Error(),
		})
		return err
	}
	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   auditAction,
		Target:   serverName,
		Operator: a.operator(),
		Details:  target,
	})
	return nil
}

// ---- errors ----

// remoteError is an error the agent reported for an RPC. Its text is the
// historical "code: message" form; the code stays inspectable so callers can
// react to specific conditions (an unsupported action on an older agent, a
// destination that turned out to be a directory).
type remoteError struct {
	Code    string
	Message string
}

func (e *remoteError) Error() string { return e.Code + ": " + e.Message }

func remoteErr(e *proto.Error) error {
	if e == nil {
		return nil
	}
	return &remoteError{Code: e.Code, Message: e.Message}
}

// remoteErrorCode returns the agent's error code for err, or "".
func remoteErrorCode(err error) string {
	var re *remoteError
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

const (
	errCodeUnsupportedAction = "unsupported_action"
	errCodeTargetIsDirectory = "target_is_directory"
	errCodeTransferBusy      = "transfer_busy"
	errCodeRenameFailed      = "rename_failed"
)

// transferBusyWait bounds how long an upload waits for a still-running
// finalize of the same transfer (see errCodeTransferBusy).
const (
	transferBusyWait = 2 * time.Minute
	transferBusyPoll = 250 * time.Millisecond
)

// ---- chunked / parallel / resumable transfers ----

type chunkSpec struct {
	offset int64
	length int64
}

// validateTransferSize bounds a transfer planned from total bytes at the given
// chunk size, rejecting an absurd (e.g. agent-reported) size before buildChunks
// is allowed to allocate a chunk plan from it. It guards against OOM from a
// malicious or buggy peer that reports a gigantic file size.
func validateTransferSize(total, chunkSize int64) error {
	if total < 0 {
		return fmt.Errorf("invalid negative file size %d", total)
	}
	if total > maxTransferFileBytes {
		return fmt.Errorf("file size %d exceeds the maximum supported single-file transfer size (%d bytes)", total, maxTransferFileBytes)
	}
	if chunkSize <= 0 {
		chunkSize = DefaultChunkSizeBytes
	}
	// Number of chunks == ceil(total/chunkSize); compute without overflow.
	if total > 0 && (total-1)/chunkSize+1 > maxTransferChunks {
		return fmt.Errorf("file would require more than %d chunks at chunk size %d; refusing to plan an unbounded transfer", maxTransferChunks, chunkSize)
	}
	return nil
}

func buildChunks(total, chunkSize int64) []chunkSpec {
	if chunkSize <= 0 {
		chunkSize = DefaultChunkSizeBytes
	}
	chunks := make([]chunkSpec, 0, total/chunkSize+1)
	for off := int64(0); off < total; off += chunkSize {
		length := chunkSize
		if off+length > total {
			length = total - off
		}
		chunks = append(chunks, chunkSpec{offset: off, length: length})
	}
	return chunks
}

// chunkChecksums pairs every chunk of a plan with the digest of its bytes.
func chunkChecksums(chunks []chunkSpec, digest func(i int) string) []proto.FileRangeChecksum {
	list := make([]proto.FileRangeChecksum, 0, len(chunks))
	for i, c := range chunks {
		list = append(list, proto.FileRangeChecksum{Offset: c.offset, Length: c.length, SHA256: digest(i)})
	}
	return list
}

// chunkListDigest is proto.ChunkListDigest over a chunk plan and its digests.
func chunkListDigest(total int64, chunks []chunkSpec, digests []string) (string, error) {
	return proto.ChunkListDigest(total, chunkChecksums(chunks, func(i int) string { return digests[i] }))
}

// serverSupportsBinaryFrames reports whether an agent has advertised that it can
// carry file chunks as raw binary frames rather than base64 inside JSON. The
// capability list is recorded from the agent's hello on every connect, so a
// fleet with mixed agent versions transparently uses the best encoding each one
// understands.
func serverSupportsBinaryFrames(server ServerRecord) bool {
	return slices.Contains(server.Capabilities, proto.CapabilityBinaryFrames)
}

// transferConn is the RPC surface for one transfer: a set of worker slots, each
// able to carry one RPC at a time. In direct mode every slot is a channel leased
// from the pooled SSH connection (see sessionpool_transfer.go); in reverse mode
// every slot calls through the reverse hub, which leases its own channel per
// call (or, for agents that cannot multiplex, a single serialised slot).
type transferConn struct {
	send    func(slot int, env proto.Envelope) (proto.Envelope, error)
	slots   func() int
	grow    func(n int)
	closeFn func()
	caps    []string
	// binaryFrames records whether the peer can carry chunks as raw binary
	// frames. Direct mode takes it from the pooled connection's live hello, so
	// the very first transfer to a freshly added server gets the fast encoding.
	binaryFrames bool
}

func (c *transferConn) supports(capability string) bool {
	return slices.Contains(c.caps, capability)
}

// openTransferConn prepares want worker slots to server. Callers size want to
// the work (never more slots than chunks), and may grow it later.
func (a *App) openTransferConn(server ServerRecord, want int) (*transferConn, error) {
	want = max(want, 1)
	if server.Mode == transport.ModeReverse {
		// The reverse hub has no per-transfer hello, so rely on the
		// capabilities recorded when the agent connected. Every optional RPC
		// still falls back if an agent turns out not to implement it.
		conn := &transferConn{
			caps:         server.Capabilities,
			binaryFrames: serverSupportsBinaryFrames(server),
			closeFn:      func() {},
		}
		if serverSupportsReverseMultiplex(server) {
			// Each worker calls independently; the hub leases a distinct
			// channel per concurrent call, so no serialisation is needed.
			var mu sync.Mutex
			n := want
			conn.send = func(_ int, env proto.Envelope) (proto.Envelope, error) { return a.callRPC(server, env) }
			conn.slots = func() int { mu.Lock(); defer mu.Unlock(); return n }
			conn.grow = func(m int) { mu.Lock(); n = max(n, m); mu.Unlock() }
			return conn, nil
		}
		// Older agent: one shared channel, so serialise explicitly.
		var mu sync.Mutex
		conn.send = func(_ int, env proto.Envelope) (proto.Envelope, error) {
			mu.Lock()
			defer mu.Unlock()
			return a.callRPC(server, env)
		}
		conn.slots = func() int { return 1 }
		conn.grow = func(int) {}
		return conn, nil
	}
	tc, err := a.leaseTransferChannels(server, want)
	if err != nil {
		return nil, err
	}
	var aliveMu sync.Mutex
	alive := make(map[*lease]bool)
	return &transferConn{
		send: func(slot int, env proto.Envelope) (proto.Envelope, error) {
			// A slot whose channel was retired dials a replacement first. If
			// that fails nothing was sent, which callRetry needs to know.
			l, err := tc.slotLease(slot)
			if err != nil {
				return proto.Envelope{}, transport.NotSent(err)
			}
			aliveMu.Lock()
			known := alive[l]
			aliveMu.Unlock()
			// A request that must not run twice cannot be re-sent if a pooled
			// connection that sat quiet turns out to be dead, so check it
			// first, as the pooled call path does. A failed probe sent
			// nothing.
			if !known && l.quiet > pooledProbeAfter && !transferResendable(env) {
				if perr := l.session().Probe(context.Background(), pooledProbeTimeout); perr != nil {
					tc.retire(slot, l)
					return proto.Envelope{}, transport.NotSent(perr)
				}
				known = true
			}
			resp, err := tc.call(slot, env)
			if err == nil || known {
				aliveMu.Lock()
				alive[l] = true
				aliveMu.Unlock()
			}
			return resp, err
		},
		slots:        tc.size,
		grow:         tc.grow,
		closeFn:      tc.close,
		caps:         tc.caps,
		binaryFrames: tc.supports(proto.CapabilityBinaryFrames),
	}, nil
}

// modeSet is the ModeSet flag for a file.put, file.open_write or
// file.finalize on c: set whenever the agent honours it, because the mode a
// transfer sends is always a real one, so 0 means permissions 0000.
func (c *transferConn) modeSet() bool { return c.supports(proto.CapabilityFileModeSet) }

// transferResendable reports whether callRetry may send a request again after
// a failure that may have reached the agent: reads; file.open_write, which the
// agent answers for an already-open transfer id by resuming it; and a
// file.edit with an EditID, which every agent that implements file.edit
// answers from its record of that edit instead of applying it again. A put,
// finalize or copy that may already have run is never sent twice.
func transferResendable(env proto.Envelope) bool {
	switch env.Action {
	case proto.ActionFileOpenWrite:
		return true
	case proto.ActionFileEdit:
		switch p := env.Payload.(type) {
		case *proto.FileEditPayload:
			return p != nil && p.EditID != ""
		case proto.FileEditPayload:
			return p.EditID != ""
		}
		return false
	}
	return safeToResend(env.Action)
}

// callRetry runs a request on slot with bounded retries. A broken channel is
// replaced by the slot between attempts. Only for calls that bracket the worker
// phase (open_write, probe, finalize, stat) or run on a slot no worker uses.
//
// A request is sent again only if it certainly never reached the agent, or if
// running it twice changes nothing (transferResendable), the same rule the
// pooled call path applies. Otherwise a lost reply returns an
// unconfirmedSendError: the agent may have run it (installed the file,
// applied the edit), and a second copy would at best fail spuriously.
func (c *transferConn) callRetry(slot int, env proto.Envelope) (proto.Envelope, error) {
	resendable := transferResendable(env)
	var resp proto.Envelope
	var err error
	for attempt := 0; attempt <= sshMaxRetries; attempt++ {
		if attempt > 0 {
			time.Sleep(transferRetryDelay)
		}
		resp, err = c.send(slot, env)
		if err == nil {
			return resp, nil
		}
		if !resendable && !transport.RequestNotSent(err) {
			return resp, &unconfirmedSendError{action: env.Action, err: err}
		}
	}
	return resp, err
}

// unconfirmedSendError is a request that reached the agent, or may have,
// whose reply was lost, so whether it ran is unknown.
type unconfirmedSendError struct {
	action string
	err    error
}

func (e *unconfirmedSendError) Error() string {
	return fmt.Sprintf("the connection dropped after %s was sent, so it may have run on the agent; check before retrying: %v", e.action, e.err)
}

func (e *unconfirmedSendError) Unwrap() error { return e.err }

func isUnconfirmedSend(err error) bool {
	var u *unconfirmedSendError
	return errors.As(err, &u)
}

// maxConfirmRanges is the most ranges one file.probe hashes.
const maxConfirmRanges = 65536

// confirmLanded reports whether target on the agent now holds exactly the file
// a put or finalize whose reply was lost was installing: total bytes made up of
// the chunks in want. A probe only reads, so asking is always safe; if the
// answer is yes the transfer succeeded, and otherwise it stays unconfirmed.
func (c *transferConn) confirmLanded(target string, total int64, want []proto.FileRangeChecksum) bool {
	if len(want) > maxConfirmRanges {
		return false
	}
	ranges := make([]proto.FileRange, 0, len(want))
	for _, w := range want {
		ranges = append(ranges, proto.FileRange{Offset: w.Offset, Length: w.Length})
	}
	res, err := decodeResult[proto.FileProbeResult](c.callRetry(0, proto.Envelope{
		Action:  proto.ActionFileProbe,
		Payload: proto.FileProbePayload{Path: target, Ranges: ranges},
	}))
	if err != nil || !res.Exists || res.CurrentSize != total {
		return false
	}
	got := make(map[int64]proto.FileRangeChecksum, len(res.RangeChecksums))
	for _, rc := range res.RangeChecksums {
		got[rc.Offset] = rc
	}
	for _, w := range want {
		rc, ok := got[w.Offset]
		if !ok || rc.Length != w.Length || w.SHA256 == "" || rc.SHA256 != w.SHA256 {
			return false
		}
	}
	return true
}

// statFollowing is file.stat of what path leads to. Agents have always
// answered file.stat for the target of a symlink; one that reports the link
// itself is asked again with a file.read that also returns metadata
// (CapabilityFileReadStat), which follows links as reading does.
// supportsReadStat is asked only then.
func statFollowing(path string, supportsReadStat func() bool, call func(proto.Envelope) (proto.Envelope, error)) (proto.FileStatResult, error) {
	st, err := decodeResult[proto.FileStatResult](call(proto.Envelope{Action: proto.ActionFileStat, Payload: proto.FileStatPayload{Path: path}}))
	if err != nil || !st.Entry.IsSymlink || !supportsReadStat() {
		return st, err
	}
	res, err := decodeResult[proto.FileReadResult](call(proto.Envelope{
		Action:  proto.ActionFileRead,
		Payload: proto.FileReadPayload{Path: path, Length: 1, Stat: true},
	}))
	if err != nil {
		return proto.FileStatResult{}, err
	}
	if res.Entry != nil {
		st.Entry = *res.Entry
	}
	return st, nil
}

// installedUnverifiedError is a transfer whose file was installed on the agent
// but whose reply does not confirm the bytes sent. The agent answers only after
// it has replaced the target, so the file stays there; saying so matters more
// than removing it, which could delete a file someone else wrote since.
type installedUnverifiedError struct {
	target string
	reason string
}

func (e *installedUnverifiedError) Error() string {
	return e.reason + "; a file was already installed at " + e.target + " and is unverified, so check it before using it"
}

// auditUnverifiedInstall records a transfer that failed after its file was
// installed. Other failures leave the target untouched.
func (a *App) auditUnverifiedInstall(action, target, details string, err error) {
	var unverified *installedUnverifiedError
	if !errors.As(err, &unverified) {
		return
	}
	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   action + ".failed",
		Target:   target,
		Operator: a.operator(),
		Details:  details + " error=" + err.Error(),
	})
}

func decodeResult[R any](resp proto.Envelope, err error) (R, error) {
	var zero R
	if err != nil {
		return zero, err
	}
	if resp.Error != nil {
		return zero, remoteErr(resp.Error)
	}
	out, derr := proto.DecodePayload[R](resp.Payload)
	if derr != nil {
		return zero, derr
	}
	// A chunk returned as a binary frame travels beside the JSON, not in it.
	proto.AttachBinary(&out, resp)
	return out, nil
}

// ---- buffers ----

// chunkBufPool recycles default-sized chunk buffers across workers and
// transfers. Allocating one per worker per transfer cost 16 MiB of garbage for
// every upload — even a 4 KiB one.
var chunkBufPool = sync.Pool{New: func() any {
	b := make([]byte, DefaultChunkSizeBytes)
	return &b
}}

// smallBufThreshold is below which a buffer is simply allocated to size.
const smallBufThreshold = 64 * 1024

// getChunkBuf returns a buffer of length n and a function that recycles it.
func getChunkBuf(n int64) ([]byte, func()) {
	if n > smallBufThreshold && n <= DefaultChunkSizeBytes {
		bufp := chunkBufPool.Get().(*[]byte)
		return (*bufp)[:n], func() { chunkBufPool.Put(bufp) }
	}
	return make([]byte, n), func() {}
}

// hashParallelism bounds concurrent local hashing for resume checks.
func hashParallelism(n int) int {
	return max(1, min(n, runtime.GOMAXPROCS(0), 8))
}

// hashFileChunks computes the SHA-256 of each chunk of f in parallel. A slot is
// left empty when its chunk cannot be read.
func hashFileChunks(f io.ReaderAt, chunks []chunkSpec, idx []int) map[int]string {
	out := make(map[int]string, len(idx))
	var mu sync.Mutex
	next := make(chan int)
	var wg sync.WaitGroup
	for range hashParallelism(len(idx)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 1<<20)
			for i := range next {
				c := chunks[i]
				h := sha256.New()
				n, err := io.CopyBuffer(h, io.NewSectionReader(f, c.offset, c.length), buf)
				if err != nil || n != c.length {
					continue
				}
				sum := hex.EncodeToString(h.Sum(nil))
				mu.Lock()
				out[i] = sum
				mu.Unlock()
			}
		}()
	}
	for _, i := range idx {
		next <- i
	}
	close(next)
	wg.Wait()
	return out
}

// ---- progress ----

type progressTracker struct {
	mu        sync.Mutex
	fn        ProgressFunc
	total     int64
	bytesDone int64
	active    int
	start     time.Time
}

func newProgressTracker(fn ProgressFunc, total int64) *progressTracker {
	return &progressTracker{fn: fn, total: total, start: time.Now()}
}

// reset forgets the bytes counted so far, for a transfer that starts over.
func (p *progressTracker) reset() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.bytesDone = 0
	p.mu.Unlock()
}

func (p *progressTracker) add(n int64) {
	p.mu.Lock()
	p.bytesDone += n
	p.mu.Unlock()
}

func (p *progressTracker) setActive(delta int) {
	p.mu.Lock()
	p.active += delta
	p.mu.Unlock()
}

func (p *progressTracker) emit(final bool, e error) {
	if p == nil || p.fn == nil {
		return
	}
	p.mu.Lock()
	bd, act := p.bytesDone, p.active
	p.mu.Unlock()
	var rate float64
	if elapsed := time.Since(p.start).Seconds(); elapsed > 0 {
		rate = float64(bd) / elapsed
	}
	upd := ProgressUpdate{BytesDone: bd, TotalBytes: p.total, RatePerSec: rate, ActiveStreams: act, Done: final}
	if e != nil {
		upd.Err = e.Error()
	}
	p.fn(upd)
}

// firstError records the first error of a worker group.
type firstError struct {
	mu  sync.Mutex
	err error
}

func (f *firstError) set(err error) {
	f.mu.Lock()
	if f.err == nil {
		f.err = err
	}
	f.mu.Unlock()
}

func (f *firstError) get() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

// ---- upload ----

// UploadFile uploads localPath to remotePath on serverName, chunked, parallel,
// checksummed, and resumable. remotePath may be empty (use the default remote
// dir + local base name) or end with "/" (treat as a directory). An existing
// remote directory is treated the same way: the file lands inside it, as with
// cp or scp.
func (a *App) UploadFile(serverName, localPath, remotePath string, opts FileTransferOptions, progress ProgressFunc) (proto.FileFinalizeResult, error) {
	return a.UploadFileContext(context.Background(), serverName, localPath, remotePath, opts, progress)
}

// UploadFileContext is UploadFile that stops once ctx is done: no further
// chunk is sent (one already on the wire completes first) and the partial
// remote file is kept for a later run to resume.
func (a *App) UploadFileContext(ctx context.Context, serverName, localPath, remotePath string, opts FileTransferOptions, progress ProgressFunc) (proto.FileFinalizeResult, error) {
	server, err := a.serverForPaths(ctx, serverName, remotePath)
	if err != nil {
		return proto.FileFinalizeResult{}, err
	}
	resolved := a.resolveTransferOptions(server, opts)
	style := TargetPathStyleForServer(server)
	if err := rejectDotComponents(style, remotePath); err != nil {
		return proto.FileFinalizeResult{}, err
	}
	target, err := resolveUploadRemotePath(style, resolved.RemoteDir, remotePath, localPath)
	if err != nil {
		return proto.FileFinalizeResult{}, err
	}
	if err := ValidateTargetPath(style, target); err != nil {
		return proto.FileFinalizeResult{}, err
	}

	lf, info, err := openUploadSource(localPath)
	if err != nil {
		return proto.FileFinalizeResult{}, err
	}
	defer lf.Close()
	if opts.Local != nil {
		if err := opts.Local.CheckSource(localPath, info); err != nil {
			return proto.FileFinalizeResult{}, err
		}
	}
	totalSize := info.Size()
	if err := validateTransferSize(totalSize, resolved.ChunkSize); err != nil {
		return proto.FileFinalizeResult{}, fmt.Errorf("refusing to upload %s: %w", localPath, err)
	}
	if totalSize == 0 {
		// Files under /proc (and some under /sys) are regular files that
		// report size 0 yet return data: uploading "size" bytes would replace
		// the remote file with an empty one.
		if err := requireSourceEnd(lf, localPath, totalSize); err != nil {
			return proto.FileFinalizeResult{}, err
		}
	}
	chunks := buildChunks(totalSize, resolved.ChunkSize)

	// Never open more streams than there are chunks to move.
	conn, err := a.openTransferConn(server, min(resolved.Parallel, max(len(chunks), 1)))
	if err != nil {
		return proto.FileFinalizeResult{}, err
	}
	defer conn.closeFn()

	up := &upload{
		ctx: ctx, app: a, conn: conn, server: server, lf: lf, info: info, localPath: localPath,
		chunks: chunks, progress: newProgressTracker(progress, totalSize),
	}
	if !conn.supports(proto.CapabilityFileChunkDigests) {
		// Older agents only notice a directory destination at the final rename,
		// after the whole file was sent. Look first (one round trip, only for
		// them) so the file goes inside the directory like cp/scp would.
		if st, err := decodeResult[proto.FileStatResult](conn.callRetry(0, proto.Envelope{Action: proto.ActionFileStat, Payload: proto.FileStatPayload{Path: target}})); err == nil && st.Entry.IsDir && !st.Entry.IsSymlink {
			if target, err = joinIntoDirectory(style, target, filepath.Base(localPath)); err != nil {
				return proto.FileFinalizeResult{}, err
			}
		}
	}
	result, err := up.run(target)
	if remoteErrorCode(err) == errCodeTargetIsDirectory {
		// The destination is an existing directory: the agent refused before
		// creating anything, so retry inside it.
		if target, err = joinIntoDirectory(style, target, filepath.Base(localPath)); err != nil {
			return proto.FileFinalizeResult{}, err
		}
		result, err = up.run(target)
	}
	if lostRenameRace(err) {
		// Older agents let a retried upload reopen the temp file of a
		// finalize that was still running (its reply lost with a killed
		// controller); that finalize then renamed the temp away underneath
		// us. Starting over once is cheap next to reporting a spurious
		// failure. Any other rename error (an immutable file, a mount point,
		// a locked file) would only come back after sending everything again.
		result, err = up.run(target)
	}
	if err != nil {
		a.auditUnverifiedInstall("file.upload", serverName, localPath+" -> "+target, err)
		up.progress.emit(false, err)
		return proto.FileFinalizeResult{}, err
	}
	up.progress.emit(true, nil)
	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   "file.upload",
		Target:   serverName,
		Operator: a.operator(),
		Details:  fmt.Sprintf("%s -> %s (%d bytes, sha256=%s)", localPath, target, totalSize, result.SHA256),
	})
	return result, nil
}

// lostRenameRace reports whether an agent's rename failed because the temp file
// was gone, by the operating system's text for it.
func lostRenameRace(err error) bool {
	var re *remoteError
	if !errors.As(err, &re) || re.Code != errCodeRenameFailed {
		return false
	}
	msg := strings.ToLower(re.Message)
	return strings.Contains(msg, "no such file") || strings.Contains(msg, "cannot find the")
}

type upload struct {
	ctx       context.Context
	app       *App
	conn      *transferConn
	server    ServerRecord
	lf        *os.File
	info      os.FileInfo
	localPath string
	chunks    []chunkSpec
	progress  *progressTracker
}

// context returns the upload's context (Background when none was given).
func (u *upload) context() context.Context {
	if u.ctx == nil {
		return context.Background()
	}
	return u.ctx
}

func (u *upload) run(target string) (proto.FileFinalizeResult, error) {
	if err := u.context().Err(); err != nil {
		return proto.FileFinalizeResult{}, err
	}
	u.progress.reset() // a second run sends everything again
	if len(u.chunks) <= 1 && u.conn.supports(proto.CapabilityFilePut) {
		res, err := u.put(target)
		if remoteErrorCode(err) != errCodeUnsupportedAction {
			return res, err
		}
		// Capabilities recorded for a reverse agent can be stale; fall back.
	}
	return u.chunked(target)
}

// put uploads a file that fits in one chunk with a single round trip.
func (u *upload) put(target string) (proto.FileFinalizeResult, error) {
	size := u.info.Size()
	buf, release := getChunkBuf(size)
	defer release()
	n, err := u.lf.ReadAt(buf, 0)
	if err != nil && err != io.EOF {
		return proto.FileFinalizeResult{}, fmt.Errorf("read local file: %w", err)
	}
	// A short read means the file shrank after it was stat'ed. The tail of buf
	// would then be whatever an earlier transfer left in the pooled buffer, and
	// the checksum (taken over buf) would vouch for it, so refuse instead.
	if int64(n) != size {
		return proto.FileFinalizeResult{}, fmt.Errorf("local file %s changed while uploading (read %d of %d bytes); try again", u.lf.Name(), n, size)
	}
	sum := sha256Hex(buf)
	env := proto.Envelope{Action: proto.ActionFilePut, Payload: &proto.FilePutPayload{
		Path: target, Mode: uint32(u.info.Mode().Perm()), ModeSet: u.conn.modeSet(), Data: buf, SHA256: sum,
	}}
	if u.conn.binaryFrames {
		env = proto.DetachBinary(env)
	}
	u.progress.setActive(1)
	res, err := decodeResult[proto.FileFinalizeResult](u.conn.callRetry(0, env))
	u.progress.setActive(-1)
	if isUnconfirmedSend(err) && u.conn.confirmLanded(target, size, chunkChecksums(u.chunks, func(int) string { return sum })) {
		// The reply was lost, but the file is there with exactly these bytes.
		res, err = proto.FileFinalizeResult{Path: target, Size: size, SHA256: sum}, nil
	}
	if err != nil {
		return proto.FileFinalizeResult{}, err
	}
	if res.SHA256 != sum || res.Size != size {
		return proto.FileFinalizeResult{}, &installedUnverifiedError{target: target, reason: fmt.Sprintf("remote file put verification failed: sent %d bytes sha256=%s, agent stored %d bytes sha256=%q", size, sum, res.Size, res.SHA256)}
	}
	u.progress.add(size)
	return res, nil
}

// chunked runs open_write / parallel writes / finalize.
func (u *upload) chunked(target string) (proto.FileFinalizeResult, error) {
	totalSize := u.info.Size()
	chunks := u.chunks
	// The transfer id ties the remote temp file to this transfer across
	// channels and across a resumed run. It is derived from the file's identity
	// rather than its content so it is available immediately: a modified file
	// gets a different mtime and therefore a different temp, and finalize still
	// verifies the assembled bytes, so a stale temp can never be silently
	// accepted.
	transferID := transferIDFor(target, totalSize, fileIdentity(u.info))

	// Hash the exact already-open source descriptor alongside the transfer: the
	// real SHA-256 of the contents is reported to the operator and verified by
	// agents without chunk digests. A single-chunk file needs no second pass.
	var hashJob *wholeFileHashJob
	if len(chunks) > 1 {
		hashJob = startWholeFileHash(u.lf, totalSize)
		defer hashJob.CancelAndWait()
	}

	openReq := proto.Envelope{Action: proto.ActionFileOpenWrite, Payload: proto.FileOpenWritePayload{
		Path:       target,
		TotalSize:  totalSize,
		Mode:       uint32(u.info.Mode().Perm()),
		ModeSet:    u.conn.modeSet(),
		TransferID: transferID,
	}}
	ow, err := decodeResult[proto.FileOpenWriteResult](u.conn.callRetry(0, openReq))
	// A previous attempt's finalize may still be running on the agent (its
	// reply was lost with the connection); wait for it rather than fail.
	for deadline := time.Now().Add(transferBusyWait); remoteErrorCode(err) == errCodeTransferBusy && time.Now().Before(deadline); {
		if cerr := sleepContext(u.context(), transferBusyPoll); cerr != nil {
			return proto.FileFinalizeResult{}, cerr
		}
		ow, err = decodeResult[proto.FileOpenWriteResult](u.conn.callRetry(0, openReq))
	}
	if err != nil {
		if remoteErrorCode(err) == errCodeTargetIsDirectory {
			return proto.FileFinalizeResult{}, err
		}
		return proto.FileFinalizeResult{}, fmt.Errorf("open remote file: %w", err)
	}

	digests := make([]string, len(chunks))
	jobs := make(chan int, len(chunks))
	candidates := resumeCandidates(chunks, ow.ResumeOffset)
	isCandidate := make(map[int]bool, len(candidates))
	for _, i := range candidates {
		isCandidate[i] = true
	}
	for i := range chunks {
		if !isCandidate[i] {
			jobs <- i
		}
	}
	var errs firstError
	var verifyWG sync.WaitGroup
	if len(candidates) == 0 {
		close(jobs)
	} else {
		// Verify the already-sent prefix while new data flows: the agent's
		// recorded chunk checksums (or, failing that, a parallel probe) are
		// compared with local hashes computed in parallel. Only chunks that do
		// not match are queued for sending.
		verifyWG.Add(1)
		go func() {
			defer verifyWG.Done()
			defer close(jobs)
			for _, i := range u.verifyPrefix(target, transferID, candidates, ow.Chunks, digests) {
				jobs <- i
			}
		}()
	}

	workers := u.conn.slots()
	var wg sync.WaitGroup
	for slot := range workers {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			var buf []byte
			release := func() {}
			defer func() { release() }()
			for idx := range jobs {
				if errs.get() != nil {
					continue // drain so the verifier never blocks
				}
				if err := u.context().Err(); err != nil {
					errs.set(err)
					continue
				}
				c := chunks[idx]
				if int64(cap(buf)) < c.length {
					release()
					buf, release = getChunkBuf(c.length)
				}
				u.progress.setActive(1)
				err := u.sendChunk(slot, target, transferID, c, buf[:c.length], &digests[idx])
				u.progress.setActive(-1)
				if err != nil {
					errs.set(err)
					continue
				}
				u.progress.add(c.length)
				u.progress.emit(false, nil)
			}
		}(slot)
	}
	wg.Wait()
	verifyWG.Wait()
	if err := errs.get(); err != nil {
		return proto.FileFinalizeResult{}, err
	}

	wholeSum := sha256Hex(nil)
	switch {
	case hashJob != nil:
		// On any network-bound transfer this finished long ago; on a fast
		// local link this is the only place its cost can show up.
		if wholeSum, err = hashJob.Wait(); err != nil {
			return proto.FileFinalizeResult{}, err
		}
	case len(chunks) == 1:
		wholeSum = digests[0]
	}

	final := proto.FileFinalizePayload{
		TransferID:  transferID,
		Path:        target,
		Mode:        uint32(u.info.Mode().Perm()),
		ModeSet:     u.conn.modeSet(),
		WholeSHA256: wholeSum,
		TotalSize:   totalSize,
	}
	// When the source did not change underneath us, every chunk was read from
	// the same bytes the whole-file hash saw, so the agent can check its chunk
	// records instead of re-reading the file. Otherwise (a file still being
	// appended to, say) the agent re-hashes, exactly as before.
	if now, err := u.lf.Stat(); err == nil && sameFileState(u.info, now) {
		if cd, err := chunkListDigest(totalSize, chunks, digests); err == nil {
			final.ChunkDigest = cd
		}
	}
	result, err := decodeResult[proto.FileFinalizeResult](u.conn.callRetry(0, proto.Envelope{Action: proto.ActionFileFinalize, Payload: final}))
	if isUnconfirmedSend(err) && u.conn.confirmLanded(target, totalSize, chunkChecksums(chunks, func(i int) string { return digests[i] })) {
		// The reply was lost after the agent installed the file: the target
		// holds exactly the bytes sent, so the upload succeeded.
		return proto.FileFinalizeResult{Path: target, Size: totalSize, SHA256: wholeSum}, nil
	}
	if err != nil {
		return proto.FileFinalizeResult{}, fmt.Errorf("finalize remote file: %w", err)
	}
	if result.ChunkDigest != "" && result.ChunkDigest != final.ChunkDigest {
		return proto.FileFinalizeResult{}, &installedUnverifiedError{target: target, reason: fmt.Sprintf("finalize remote file: agent verified chunk digest %s, expected %s", result.ChunkDigest, final.ChunkDigest)}
	}
	if result.SHA256 != wholeSum || result.Size != totalSize {
		return proto.FileFinalizeResult{}, &installedUnverifiedError{target: target, reason: fmt.Sprintf("finalize remote file: sent %d bytes sha256=%s, agent stored %d bytes sha256=%q", totalSize, wholeSum, result.Size, result.SHA256)}
	}
	return result, nil
}

// sameFileState reports whether an open file still looks as it did in before.
// Size and mtime alone miss a rewrite within the mtime's granularity or by a
// writer that restores the mtime (touch -r, cp -p); no ordinary call can set
// the change time, so it is compared too where the platform reports one.
func sameFileState(before, now os.FileInfo) bool {
	if now.Size() != before.Size() || !now.ModTime().Equal(before.ModTime()) {
		return false
	}
	then, ok := fileChangeTime(before)
	if !ok {
		return true
	}
	later, ok := fileChangeTime(now)
	return ok && later.Equal(then)
}

// fileChangeTime returns the inode change time (ctime) in info. Like
// ownedWithOneLink it reads the platform stat structure by field name, because
// this file is built for every platform. Windows reports none.
func fileChangeTime(info os.FileInfo) (time.Time, bool) {
	v := reflect.ValueOf(info.Sys())
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return time.Time{}, false
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return time.Time{}, false
	}
	for _, name := range []string{"Ctim", "Ctimespec"} {
		ts := v.FieldByName(name)
		if !ts.IsValid() || ts.Kind() != reflect.Struct {
			continue
		}
		sec, nsec := ts.FieldByName("Sec"), ts.FieldByName("Nsec")
		if sec.IsValid() && nsec.IsValid() && sec.CanInt() && nsec.CanInt() {
			return time.Unix(sec.Int(), nsec.Int()), true
		}
	}
	return time.Time{}, false
}

// sendChunk reads, hashes and writes one chunk, retrying on failure.
func (u *upload) sendChunk(slot int, target, transferID string, c chunkSpec, chunk []byte, digest *string) error {
	n, err := u.lf.ReadAt(chunk, c.offset)
	if err != nil && err != io.EOF {
		return fmt.Errorf("read local chunk: %w", err)
	}
	// A short read means the file shrank after it was stat'ed. The rest of
	// chunk would be whatever an earlier transfer left in the pooled buffer,
	// vouched for by a checksum taken over it, so refuse (as put does).
	if n != len(chunk) {
		return fmt.Errorf("local file %s changed while uploading (read %d of %d bytes at offset %d); try again", u.lf.Name(), n, len(chunk), c.offset)
	}
	sum := sha256Hex(chunk)
	*digest = sum
	var werr error
	for attempt := 0; attempt <= sshMaxRetries; attempt++ {
		if attempt > 0 {
			if err := sleepContext(u.context(), transferRetryDelay); err != nil {
				return err
			}
		}
		req := proto.Envelope{
			Action: proto.ActionFileWrite,
			Payload: &proto.FileWritePayload{
				TransferID: transferID,
				Path:       target,
				Offset:     c.offset,
				Data:       chunk,
				SHA256:     sum,
			},
		}
		if u.conn.binaryFrames {
			// Ship the chunk verbatim after the envelope instead of base64
			// inside it: no +33% inflation, no base64 pass, and no
			// multi-megabyte intermediate on either side.
			req = proto.DetachBinary(req)
		}
		_, werr = decodeResult[proto.FileWriteResult](u.conn.send(slot, req))
		if werr == nil {
			return nil
		}
	}
	return fmt.Errorf("write chunk at %d: %w", c.offset, werr)
}

// resumeCandidates returns the chunks lying entirely within an existing remote
// (or local) partial file of the given size.
func resumeCandidates(chunks []chunkSpec, existing int64) []int {
	if existing <= 0 {
		return nil
	}
	var out []int
	for i, c := range chunks {
		if c.offset+c.length <= existing {
			out = append(out, i)
		}
	}
	return out
}

// verifyPrefix decides which already-present chunks of a resumed upload can be
// skipped. It never trusts the remote size alone: a chunk is skipped only when
// the agent vouches for a checksum over exactly that range (a record of a
// verified write, or a fresh hash from a probe) that equals the local chunk's
// hash. It fills digests for skipped chunks and returns the ones to send.
func (u *upload) verifyPrefix(target, transferID string, candidates []int, records []proto.FileRangeChecksum, digests []string) []int {
	local := hashFileChunks(u.lf, u.chunks, candidates)
	remote := make(map[int64]proto.FileRangeChecksum, len(records))
	for _, r := range records {
		remote[r.Offset] = r
	}
	var resend, probe []int
	var ranges []proto.FileRange
	for _, i := range candidates {
		c := u.chunks[i]
		sum, ok := local[i]
		if !ok {
			resend = append(resend, i)
			continue
		}
		if r, ok := remote[c.offset]; ok && r.Length == c.length {
			if r.SHA256 == sum {
				u.markSkipped(i, sum, digests)
			} else {
				resend = append(resend, i)
			}
			continue
		}
		probe = append(probe, i)
		ranges = append(ranges, proto.FileRange{Offset: c.offset, Length: c.length})
	}
	if len(probe) > 0 {
		// Probe on a channel of its own so it runs alongside the workers.
		res, err := decodeResult[proto.FileProbeResult](u.app.callRPC(u.server, proto.Envelope{
			Action:  proto.ActionFileProbe,
			Payload: proto.FileProbePayload{Path: target, TransferID: transferID, Ranges: ranges},
		}))
		got := make(map[int64]proto.FileRangeChecksum)
		if err == nil {
			for _, rc := range res.RangeChecksums {
				got[rc.Offset] = rc
			}
		}
		for _, i := range probe {
			c := u.chunks[i]
			if rc, ok := got[c.offset]; ok && rc.Length == c.length && rc.SHA256 == local[i] {
				u.markSkipped(i, local[i], digests)
			} else {
				resend = append(resend, i)
			}
		}
	}
	return resend
}

func (u *upload) markSkipped(i int, sum string, digests []string) {
	digests[i] = sum
	u.progress.add(u.chunks[i].length)
	u.progress.emit(false, nil)
}

// ---- download ----

// DownloadFile downloads remotePath from serverName into localPath, chunked,
// parallel, checksummed, and resumable.
func (a *App) DownloadFile(serverName, remotePath, localPath string, opts FileTransferOptions, progress ProgressFunc) (proto.FileStatResult, error) {
	stat, _, err := a.downloadFile(context.Background(), serverName, remotePath, localPath, opts, progress)
	return stat, err
}

// DownloadFileContext is DownloadFile that stops once ctx is done: no further
// chunk is requested (one already on the wire completes first) and the partial
// local file is kept for a later run to resume.
func (a *App) DownloadFileContext(ctx context.Context, serverName, remotePath, localPath string, opts FileTransferOptions, progress ProgressFunc) (proto.FileStatResult, error) {
	stat, _, err := a.downloadFile(ctx, serverName, remotePath, localPath, opts, progress)
	return stat, err
}

// errRemoteChangedDuringDownload: the remote file was replaced or modified
// while its chunks were being read, so the assembled copy could mix versions.
var errRemoteChangedDuringDownload = errors.New("remote file changed while it was being downloaded; aborted to avoid saving a mixed copy (try again)")

// downloadFile is DownloadFile that also returns the SHA-256 of the installed
// file.
func (a *App) downloadFile(ctx context.Context, serverName, remotePath, localPath string, opts FileTransferOptions, progress ProgressFunc) (_ proto.FileStatResult, _ string, retErr error) {
	server, err := a.serverForPaths(ctx, serverName, remotePath)
	if err != nil {
		return proto.FileStatResult{}, "", err
	}
	resolved := a.resolveTransferOptions(server, opts)
	style := TargetPathStyleForServer(server)
	// Security: localPath is the operator-chosen destination (CLI/TUI argument,
	// or a web UI path vetted by cleanLocalTree and the protected-path guard);
	// recursive callers instead confine localRel beneath localRoot.
	if opts.localRoot != "" {
		if !safeRel(filepath.FromSlash(opts.localRel)) {
			return proto.FileStatResult{}, "", fmt.Errorf("refusing unsafe local destination %q", opts.localRel)
		}
		localPath = filepath.Join(opts.localRoot, filepath.FromSlash(opts.localRel))
	} else if localPath == "" {
		// The remote name becomes a local one: on a Windows controller a POSIX
		// name may hold '\' or 'C:', which would climb out or pick a drive.
		localPath = style.Base(remotePath)
		if err := ValidateTargetPathComponent(NativePathStyle(), localPath); err != nil {
			return proto.FileStatResult{}, "", fmt.Errorf("cannot save %q here: %w", localPath, err)
		}
	} else if dir, ok, err := localDirectory(localPath); err != nil {
		return proto.FileStatResult{}, "", err
	} else if ok {
		name := style.Base(remotePath)
		if err := ValidateTargetPathComponent(NativePathStyle(), name); err != nil {
			return proto.FileStatResult{}, "", fmt.Errorf("cannot save %q inside %s: %w", name, localPath, err)
		}
		localPath = filepath.Join(dir, name)
	}
	if err := ValidateTargetPath(NativePathStyle(), localPath); err != nil {
		return proto.FileStatResult{}, "", err
	}

	// Runs after the sidecar was closed (deferred below), so it knows whether
	// what was fetched so far is still on disk.
	var atomicDest *AtomicLocalFile
	defer func() {
		if retErr == nil || opts.SkipAudit {
			return
		}
		details := fmt.Sprintf("%s:%s -> %s", serverName, remotePath, localPath)
		if name := atomicDest.KeptPartial(); name != "" {
			details += " partial=" + filepath.Join(filepath.Dir(localPath), name)
		}
		_ = a.AuditLog.Append(logs.AuditEntry{
			Action:   "file.download.failed",
			Target:   serverName,
			Operator: a.operator(),
			Details:  details + " error=" + retErr.Error(),
		})
	}()

	conn, err := a.openTransferConn(server, 1)
	if err != nil {
		return proto.FileStatResult{}, "", err
	}
	defer conn.closeFn()

	stat, first, err := statAndFirstChunk(conn, remotePath, resolved.ChunkSize)
	if err != nil {
		return proto.FileStatResult{}, "", err
	}
	if err := requireRemoteRegular(stat.Entry, remotePath); err != nil {
		return proto.FileStatResult{}, "", err
	}
	totalSize := stat.Entry.Size
	// The size here is reported by the remote agent. Bound it before it sizes a
	// chunk plan, so a malicious/buggy agent can't trigger an unbounded
	// allocation (OOM) by claiming an absurd file size.
	if err := validateTransferSize(totalSize, resolved.ChunkSize); err != nil {
		return proto.FileStatResult{}, "", fmt.Errorf("refusing to download %s: %w", remotePath, err)
	}
	chunks := buildChunks(totalSize, resolved.ChunkSize)
	if first != nil && (len(chunks) == 0 || int64(len(first.Data)) != chunks[0].length || sha256Hex(first.Data) != first.SHA256) {
		first = nil // the file changed between stat and read, or the reply is off: fetch normally
	}

	// Assemble into a stable resumable sidecar, then atomically rename it over
	// the final directory entry. A planted final symlink is replaced, not opened;
	// confined callers additionally keep every intermediate lookup beneath their
	// descriptor-backed local root.
	downloadID := transferIDFor(serverName+":"+remotePath, totalSize, fmt.Sprintf("%d", stat.Entry.ModTime.UnixNano()))
	switch {
	case opts.localDir != nil:
		atomicDest, err = openAtomicLocalFileInRoot(opts.localDir, filepath.FromSlash(opts.localRel), downloadID, 0o600, false)
	case opts.Local != nil:
		var dir *os.Root
		if dir, err = opts.Local.OpenParent(localPath); err == nil {
			defer dir.Close()
			atomicDest, err = openAtomicLocalFileInRoot(dir, filepath.Base(localPath), downloadID, 0o600, false)
		}
	default:
		atomicDest, err = OpenAtomicLocalFile(localPath, downloadID, 0o600)
	}
	if err != nil {
		return proto.FileStatResult{}, "", fmt.Errorf("open local destination: %w", err)
	}
	defer atomicDest.CloseKeep()
	atomicDest.reapStaleSidecars(time.Now())
	dest := atomicDest.File()

	d := &download{ctx: ctx, conn: conn, remotePath: remotePath, dest: dest, chunks: chunks,
		digests: make([]string, len(chunks)), progress: newProgressTracker(progress, totalSize)}
	d.progress.emit(false, nil)
	var hasher *orderedFileHasher
	if len(chunks) > 1 {
		// The whole-file digest is computed from the assembled file as its
		// contiguous prefix completes, overlapping the transfer instead of
		// re-reading everything at the end.
		hasher = newOrderedFileHasher(dest, chunks)
		defer hasher.cancel()
	}
	d.hasher = hasher

	jobs := make(chan int, len(chunks))
	skip := make(map[int]bool)
	if first != nil {
		if _, err := dest.WriteAt(first.Data, 0); err != nil {
			return proto.FileStatResult{}, "", fmt.Errorf("write local chunk: %w", err)
		}
		d.chunkDone(0, first.SHA256)
		skip[0] = true
	}
	var candidates []int
	if info, err := dest.Stat(); err == nil {
		for _, i := range resumeCandidates(chunks, info.Size()) {
			if !skip[i] {
				candidates = append(candidates, i)
				skip[i] = true
			}
		}
	}
	for i := range chunks {
		if !skip[i] {
			jobs <- i
		}
	}
	if pending := len(chunks) - len(skip) + len(candidates); pending > 1 {
		conn.grow(min(resolved.Parallel, pending))
	}
	var verifyWG sync.WaitGroup
	if len(candidates) == 0 {
		close(jobs)
	} else {
		verifyWG.Add(1)
		go func() {
			defer verifyWG.Done()
			defer close(jobs)
			for _, i := range d.verifyPrefix(a, server, candidates) {
				jobs <- i
			}
		}()
	}

	var errs firstError
	var wg sync.WaitGroup
	for slot := range conn.slots() {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			for idx := range jobs {
				if errs.get() != nil {
					continue
				}
				if err := ctx.Err(); err != nil {
					errs.set(err)
					continue
				}
				d.progress.setActive(1)
				err := d.fetchChunk(slot, idx, conn.binaryFrames)
				d.progress.setActive(-1)
				if err != nil {
					errs.set(err)
					continue
				}
				d.progress.emit(false, nil)
			}
		}(slot)
	}
	wg.Wait()
	verifyWG.Wait()
	if err := errs.get(); err != nil {
		d.progress.emit(false, err)
		return proto.FileStatResult{}, "", err
	}
	// Trim any stale bytes from a previously larger local file.
	if err := dest.Truncate(totalSize); err != nil {
		return proto.FileStatResult{}, "", err
	}
	if err := dest.Sync(); err != nil {
		return proto.FileStatResult{}, "", err
	}

	// The digest of the fully assembled local file. It is recorded in the
	// audit trail and returned to callers (sync records it, and a caller that
	// already knows the expected digest can detect a substituted file). Nothing
	// here compares it with a digest from the agent.
	// SECURITY: it is computed over bytes supplied by the source agent; it is
	// NOT independent integrity against a compromised source (see the
	// per-chunk note in fetchChunk).
	wholeSum := sha256Hex(nil)
	switch {
	case hasher != nil:
		if wholeSum, err = hasher.wait(); err != nil {
			return proto.FileStatResult{}, "", fmt.Errorf("hash assembled file: %w", err)
		}
	case len(chunks) == 1:
		wholeSum = d.digests[0]
	}
	if fi, serr := dest.Stat(); serr == nil && fi.Size() != totalSize {
		return proto.FileStatResult{}, "", fmt.Errorf("assembled file size %d does not match expected %d", fi.Size(), totalSize)
	}
	if len(chunks) > 1 {
		// Each chunk was a separate read, and the agent opens the file anew
		// for each, so a file replaced or rewritten meanwhile yields a copy
		// that never existed on the server. Its size, mtime and, where the
		// agent has one, version must still be those the plan was built from.
		now, err := statFollowing(remotePath, func() bool { return conn.supports(proto.CapabilityFileReadStat) }, func(env proto.Envelope) (proto.Envelope, error) {
			return conn.callRetry(0, env)
		})
		if err != nil {
			return proto.FileStatResult{}, "", fmt.Errorf("re-check remote file: %w", err)
		}
		if now.Entry.Size != stat.Entry.Size || !now.Entry.ModTime.Equal(stat.Entry.ModTime) || now.Entry.Version != stat.Entry.Version || requireRemoteRegular(now.Entry, remotePath) != nil {
			// Its name was derived from the old size and mtime, so no later
			// run would resume it.
			_ = atomicDest.Abort()
			d.progress.emit(false, errRemoteChangedDuringDownload)
			return proto.FileStatResult{}, "", errRemoteChangedDuringDownload
		}
	}
	if opts.MarkForeign { // before the mode, which can take the right to write away
		fsx.MarkForeign(dest)
	}
	if stat.Entry.Mode != 0 {
		// Chmod ignores the umask, so filter the remote mode through it as cp
		// does, and never give group or others write access: a mode a remote
		// (or hostile) agent reports must not make the file writable by
		// other local users.
		mode := os.FileMode(stat.Entry.Mode).Perm()
		if !opts.keepRemoteMode {
			mode &^= localUmask() | 0o022
		}
		if err := dest.Chmod(mode); err != nil {
			return proto.FileStatResult{}, "", fmt.Errorf("set downloaded file mode: %w", err)
		}
	}
	if err := atomicDest.Commit(); err != nil {
		return proto.FileStatResult{}, "", fmt.Errorf("install local destination: %w", err)
	}
	d.progress.emit(true, nil)

	if !opts.SkipAudit {
		_ = a.AuditLog.Append(logs.AuditEntry{
			Action:   "file.download",
			Target:   serverName,
			Operator: a.operator(),
			Details:  fmt.Sprintf("%s:%s -> %s (%d bytes, sha256=%s)", serverName, remotePath, localPath, totalSize, wholeSum),
		})
	}
	return stat, wholeSum, nil
}

// localDirectory reports whether path is a directory a download should be
// placed inside, as cp and scp do. A symlink to a directory counts and is
// resolved, because the destination directory is later opened without following
// a final link. A symlink to anything else is a file name to replace.
func localDirectory(path string) (dir string, ok bool, err error) {
	// codeql[go/path-injection] operator-chosen controller path (a CLI/TUI argument, or a web UI path already vetted by cleanLocal and the protected-path guard), not attacker input
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", false, nil
	}
	// codeql[go/path-injection] operator-chosen controller path (a CLI/TUI argument, or a web UI path already vetted by cleanLocal and the protected-path guard), not attacker input
	if entry, err := os.Lstat(path); err == nil && entry.IsDir() {
		return path, true, nil
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false, fmt.Errorf("resolve local destination %s: %w", path, err)
	}
	return resolved, true, nil
}

// statAndFirstChunk learns what remotePath is. Agents with
// CapabilityFileReadStat answer with the metadata and the first chunk in one
// round trip — a small file is then already downloaded; older agents get a
// plain file.stat.
func statAndFirstChunk(conn *transferConn, remotePath string, chunkSize int64) (proto.FileStatResult, *proto.FileReadResult, error) {
	if conn.supports(proto.CapabilityFileReadStat) {
		res, err := decodeResult[proto.FileReadResult](conn.callRetry(0, proto.Envelope{
			Action: proto.ActionFileRead,
			Payload: proto.FileReadPayload{
				Path: remotePath, Offset: 0, Length: chunkSize, Binary: conn.binaryFrames, Stat: true,
			},
		}))
		if err == nil && res.Entry != nil {
			if res.Offset != 0 {
				return proto.FileStatResult{Entry: *res.Entry}, nil, nil
			}
			return proto.FileStatResult{Entry: *res.Entry}, &res, nil
		}
		if err != nil && remoteErrorCode(err) == "" {
			return proto.FileStatResult{}, nil, fmt.Errorf("stat remote file: %w", err)
		}
		// An agent error (e.g. reading a directory on an agent that ignored
		// Stat) is answered authoritatively by file.stat below.
	}
	stat, err := decodeResult[proto.FileStatResult](conn.callRetry(0, proto.Envelope{Action: proto.ActionFileStat, Payload: proto.FileStatPayload{Path: remotePath}}))
	if err != nil {
		return proto.FileStatResult{}, nil, fmt.Errorf("stat remote file: %w", err)
	}
	return stat, nil, nil
}

type download struct {
	ctx        context.Context
	conn       *transferConn
	remotePath string
	dest       *os.File
	chunks     []chunkSpec
	digests    []string
	progress   *progressTracker
	hasher     *orderedFileHasher
}

func (d *download) chunkDone(i int, sum string) {
	d.digests[i] = sum
	d.progress.add(d.chunks[i].length)
	if d.hasher != nil {
		d.hasher.markReady(i)
	}
}

func (d *download) fetchChunk(slot, idx int, binary bool) error {
	c := d.chunks[idx]
	var (
		res  proto.FileReadResult
		rerr error
	)
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	for attempt := 0; attempt <= sshMaxRetries; attempt++ {
		if attempt > 0 {
			if err := sleepContext(ctx, transferRetryDelay); err != nil {
				return err
			}
		}
		res, rerr = decodeResult[proto.FileReadResult](d.conn.send(slot, proto.Envelope{
			Action: proto.ActionFileRead,
			Payload: proto.FileReadPayload{
				Path: d.remotePath, Offset: c.offset, Length: c.length,
				// Ask for the bytes as a binary frame when the agent supports
				// it; older agents ignore the field and reply with base64
				// inside the envelope as before.
				Binary: binary,
			},
		}))
		// Reject a chunk whose payload is not exactly the range we asked for: a
		// short/over-long chunk would otherwise be written at c.offset and
		// silently corrupt the assembled file (and a huge one is an
		// allocation/DoS vector).
		if rerr == nil && int64(len(res.Data)) != c.length {
			rerr = fmt.Errorf("chunk length mismatch at %d: requested %d bytes, agent returned %d", c.offset, c.length, len(res.Data))
		}
		// SECURITY: this only confirms the chunk's bytes match the SHA the
		// *same agent* sent alongside them — it is a transport-corruption
		// check, NOT independent integrity: a fully-compromised SOURCE agent
		// can return wrong bytes with a matching SHA. The fleet-rpc channel is
		// host-key-pinned + encrypted, so a network MITM cannot alter chunks in
		// flight; the residual trust is in the source host itself.
		if rerr == nil && sha256Hex(res.Data) != res.SHA256 {
			rerr = fmt.Errorf("chunk checksum mismatch at %d", c.offset)
		}
		if rerr == nil {
			break
		}
	}
	if rerr == nil {
		if _, err := d.dest.WriteAt(res.Data, c.offset); err != nil {
			rerr = fmt.Errorf("write local chunk: %w", err)
		}
	}
	if rerr != nil {
		return fmt.Errorf("read chunk at %d: %w", c.offset, rerr)
	}
	d.chunkDone(idx, res.SHA256)
	return nil
}

// verifyPrefix checks which chunks of an existing local partial file already
// match the remote source (local hashes computed in parallel, remote ones via a
// probe the agent may also parallelise) and returns the ones to fetch.
func (d *download) verifyPrefix(a *App, server ServerRecord, candidates []int) []int {
	local := hashFileChunks(d.dest, d.chunks, candidates)
	ranges := make([]proto.FileRange, 0, len(candidates))
	for _, i := range candidates {
		ranges = append(ranges, proto.FileRange{Offset: d.chunks[i].offset, Length: d.chunks[i].length})
	}
	res, err := decodeResult[proto.FileProbeResult](a.callRPC(server, proto.Envelope{
		Action:  proto.ActionFileProbe,
		Payload: proto.FileProbePayload{Path: d.remotePath, Ranges: ranges},
	}))
	got := make(map[int64]proto.FileRangeChecksum)
	if err == nil {
		for _, rc := range res.RangeChecksums {
			got[rc.Offset] = rc
		}
	}
	var fetch []int
	for _, i := range candidates {
		c := d.chunks[i]
		if rc, ok := got[c.offset]; ok && rc.Length == c.length && local[i] != "" && rc.SHA256 == local[i] {
			d.chunkDone(i, local[i])
			d.progress.emit(false, nil)
			continue
		}
		fetch = append(fetch, i)
	}
	return fetch
}

// orderedFileHasher computes the SHA-256 of a file being assembled out of order,
// hashing each chunk as soon as every chunk before it is on disk.
type orderedFileHasher struct {
	f      io.ReaderAt
	chunks []chunkSpec

	mu      sync.Mutex
	cond    *sync.Cond
	ready   []bool
	stopped bool

	done chan struct{}
	sum  string
	err  error
}

func newOrderedFileHasher(f io.ReaderAt, chunks []chunkSpec) *orderedFileHasher {
	o := &orderedFileHasher{f: f, chunks: chunks, ready: make([]bool, len(chunks)), done: make(chan struct{})}
	o.cond = sync.NewCond(&o.mu)
	go o.run()
	return o
}

func (o *orderedFileHasher) markReady(i int) {
	o.mu.Lock()
	o.ready[i] = true
	o.mu.Unlock()
	o.cond.Broadcast()
}

func (o *orderedFileHasher) run() {
	defer close(o.done)
	h := sha256.New()
	buf := make([]byte, 1<<20)
	for i, c := range o.chunks {
		o.mu.Lock()
		for !o.ready[i] && !o.stopped {
			o.cond.Wait()
		}
		stopped := o.stopped
		o.mu.Unlock()
		if stopped {
			o.err = context.Canceled
			return
		}
		n, err := io.CopyBuffer(h, io.NewSectionReader(o.f, c.offset, c.length), buf)
		if err == nil && n != c.length {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			o.err = err
			return
		}
	}
	o.sum = hex.EncodeToString(h.Sum(nil))
}

func (o *orderedFileHasher) wait() (string, error) {
	<-o.done
	return o.sum, o.err
}

func (o *orderedFileHasher) cancel() {
	o.mu.Lock()
	o.stopped = true
	o.mu.Unlock()
	o.cond.Broadcast()
	<-o.done
}

// ---- small helpers ----

func resolveUploadRemotePath(style TargetPathStyle, remoteDir, remotePath, localPath string) (string, error) {
	base := filepath.Base(localPath)
	switch {
	case remotePath == "":
		if remoteDir == "" {
			return "", fmt.Errorf("remote path required: no default remote dir is configured (set one with 'fleet file defaults set' or pass an explicit remote path)")
		}
		return joinIntoDirectory(style, remoteDir, base)
	case style.HasTrailingSeparator(remotePath):
		return joinIntoDirectory(style, remotePath, base)
	default:
		return style.Clean(remotePath), nil
	}
}

// joinIntoDirectory places name, a file name that comes from another system
// (the controller's own file, or a file on a source server), inside dir on a
// destination with the given path style. name must be one component there
// (ValidateTargetPathComponent, the check UploadDir and CopyDir apply to every
// component). A POSIX name may contain '\' or a drive prefix such as "C:",
// which a Windows-style Join treats as separators or a volume: "..\..\x"
// would climb out of dir and "C:\Windows\x.dll" would replace it, and
// validating only the joined (already cleaned) result cannot see that.
func joinIntoDirectory(style TargetPathStyle, dir, name string) (string, error) {
	if err := ValidateTargetPathComponent(style, name); err != nil {
		return "", fmt.Errorf("cannot place %q inside %s: %w", name, dir, err)
	}
	target := style.Join(dir, name)
	if err := ValidateTargetPath(style, target); err != nil {
		return "", err
	}
	return target, nil
}

// openUploadSource opens a local file to upload. Only regular files can be
// uploaded: a transfer is planned from the size a stat reports, and pipes,
// devices and sockets report 0 (or nothing meaningful), so `upload /dev/stdin`
// would replace the remote file with an empty one and report success. The
// path is checked before it is opened, because opening a FIFO with no writer
// blocks, and the open itself does not block either, so a FIFO swapped in
// between is refused too.
func openUploadSource(localPath string) (*os.File, os.FileInfo, error) {
	// codeql[go/path-injection] operator-chosen controller path (a CLI/TUI argument, or a web UI path already vetted by cleanLocal and the protected-path guard), not attacker input
	before, err := fsx.StatPinned(localPath)
	if err != nil {
		return nil, nil, fmt.Errorf("open local file: %w", err)
	}
	if err := requireRegularSource(localPath, before); err != nil {
		return nil, nil, err
	}
	// codeql[go/path-injection] operator-chosen controller path (a CLI/TUI argument, or a web UI path already vetted by cleanLocal and the protected-path guard), not attacker input
	lf, err := os.OpenFile(localPath, os.O_RDONLY|nonBlockingOpenFlag(), 0) // #nosec G304 -- operator-supplied local path
	if err != nil {
		return nil, nil, fmt.Errorf("open local file: %w", err)
	}
	info, err := lf.Stat()
	if err != nil {
		_ = lf.Close()
		return nil, nil, err
	}
	if err := requireRegularSource(localPath, info); err != nil {
		_ = lf.Close()
		return nil, nil, err
	}
	if !os.SameFile(before, info) {
		_ = lf.Close()
		return nil, nil, fmt.Errorf("local file %s changed while it was being opened; try again", localPath)
	}
	return lf, info, nil
}

func requireRegularSource(localPath string, info os.FileInfo) error {
	switch {
	case info.IsDir():
		return fmt.Errorf("%s is a directory; recursive upload is not supported", localPath)
	case !info.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file (%s); only regular files can be uploaded, so save the data to a file first", localPath, describeFileType(info.Mode()))
	}
	return nil
}

func describeFileType(mode os.FileMode) string {
	switch {
	case mode&os.ModeNamedPipe != 0:
		return "a pipe"
	case mode&os.ModeCharDevice != 0:
		return "a character device"
	case mode&os.ModeDevice != 0:
		return "a device"
	case mode&os.ModeSocket != 0:
		return "a socket"
	default:
		return "type " + mode.Type().String()
	}
}

// requireSourceEnd refuses a source that still has data at offset size, the
// size its stat reported.
func requireSourceEnd(f io.ReaderAt, name string, size int64) error {
	var b [1]byte
	n, err := f.ReadAt(b[:], size)
	if n > 0 {
		return fmt.Errorf("local file %s holds more than the %d bytes its size reports (a special file such as one under /proc, or one being written); only regular files of known size can be uploaded, so copy it to a file first", name, size)
	}
	if err != nil && err != io.EOF {
		return fmt.Errorf("read local file: %w", err)
	}
	return nil
}

type wholeFileHashJob struct {
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
	res    struct {
		sum string
		err error
	}
}

// startWholeFileHash hashes a fixed section of the already-open upload source.
// SectionReader uses ReadAt, so it is safe alongside transfer workers and cannot
// be redirected by swapping the source path after UploadFile opened it.
func startWholeFileHash(file *os.File, size int64) *wholeFileHashJob {
	ctx, cancel := context.WithCancel(context.Background())
	job := &wholeFileHashJob{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer cancel()
		defer close(job.done)
		h := sha256.New()
		r := io.NewSectionReader(file, 0, size)
		buf := make([]byte, 1<<20)
		var hashed int64
		for {
			select {
			case <-ctx.Done():
				job.res.err = ctx.Err()
				return
			default:
			}
			n, err := r.Read(buf)
			if n > 0 {
				hashed += int64(n)
				if _, werr := h.Write(buf[:n]); werr != nil {
					job.res.err = fmt.Errorf("hash local file: %w", werr)
					return
				}
			}
			if err == io.EOF {
				if hashed != size {
					// The file shrank: this would be the digest of fewer
					// bytes than the transfer claims to send.
					job.res.err = fmt.Errorf("local file %s changed while uploading (hashed %d of %d bytes); try again", file.Name(), hashed, size)
					return
				}
				job.res.sum = hex.EncodeToString(h.Sum(nil))
				return
			}
			if err != nil {
				job.res.err = fmt.Errorf("hash local file: %w", err)
				return
			}
		}
	}()
	return job
}

func (j *wholeFileHashJob) Wait() (string, error) {
	<-j.done
	return j.res.sum, j.res.err
}

func (j *wholeFileHashJob) CancelAndWait() {
	if j == nil {
		return
	}
	j.once.Do(j.cancel)
	<-j.done
}

// fileIdentity is a cheap stand-in for "these bytes are the same bytes": size
// plus modification time at nanosecond resolution. It is used only to name the
// remote temp file for resume, never as an integrity check — finalize still
// verifies the assembled file.
func fileIdentity(info os.FileInfo) string {
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
}

func transferIDFor(remotePath string, size int64, wholeSum string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s|%d|%s", remotePath, size, wholeSum))
	return hex.EncodeToString(sum[:16])
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func firstPositiveInt(values ...int) int {
	for _, v := range values {
		if v > 0 {
			return v
		}
	}
	return 0
}

func firstPositiveInt64(values ...int64) int64 {
	for _, v := range values {
		if v > 0 {
			return v
		}
	}
	return 0
}
