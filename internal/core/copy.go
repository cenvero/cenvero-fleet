// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/pkg/proto"
)

// ListRemoteDirHidden lists a directory on a managed server, optionally including
// hidden (dot) entries. ListRemoteDir calls it with showHidden=false.
func (a *App) ListRemoteDirHidden(serverName, remotePath string, showHidden bool) (proto.FileListResult, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return proto.FileListResult{}, err
	}
	if remotePath == "" {
		server.FileTransfer.RemoteDir = a.effectiveFileTransferDefaults(server).RemoteDir
		remotePath = InitialRemotePath(server)
	}
	style := TargetPathStyleForServer(server)
	var out proto.FileListResult
	seen := make(map[string]bool)
	cursor := ""
	for page := 0; ; page++ {
		// Ask for pages: an agent that pages answers a directory too large
		// for one reply page by page instead of failing with list_too_large;
		// older agents ignore the fields and list everything at once.
		resp, err := a.callRPC(server, proto.Envelope{
			Action:  proto.ActionFileList,
			Payload: proto.FileListPayload{Path: remotePath, ShowHidden: showHidden, Limit: listPageLimit, Cursor: cursor},
		})
		if err != nil {
			return proto.FileListResult{}, err
		}
		if resp.Error != nil {
			return proto.FileListResult{}, remoteErr(resp.Error)
		}
		res, err := proto.DecodePayload[proto.FileListResult](resp.Payload)
		if err != nil {
			return proto.FileListResult{}, err
		}
		if page == 0 {
			out.Path, out.CaseInsensitive = res.Path, res.CaseInsensitive
		}
		for _, e := range res.Entries {
			// A name created between pages can be listed twice.
			key := e.RawName()
			if seen[key] {
				continue
			}
			seen[key] = true
			if err := errors.Join(checkListedName(style, key), checkListedName(style, e.Name)); err != nil {
				leaveOut(&out, key)
				continue
			}
			out.Entries = append(out.Entries, e)
		}
		if !res.More {
			break
		}
		// Never return part of a directory: sync would act on it as complete.
		if res.Cursor == "" || res.Cursor == cursor || len(seen) > maxListedEntries {
			return proto.FileListResult{}, fmt.Errorf("list %s: the agent's paged listing did not advance or exceeded %d entries", remotePath, maxListedEntries)
		}
		cursor = res.Cursor
	}
	sortListEntries(out.Entries)
	if out.Entries == nil {
		out.Entries = []proto.FileEntry{}
	}
	return out, nil
}

// leaveOut notes a name that is not passed on as an entry. The first few are kept,
// short and without anything that would change how they are shown.
func leaveOut(res *proto.FileListResult, name string) {
	const names, length = 5, 120
	res.LeftOut++
	if len(res.LeftOutNames) < names {
		res.LeftOutNames = append(res.LeftOutNames, safetext.Terminal(safetext.Bound(name, length), false))
	}
}

const (
	// listPageLimit is the most entries one file.list page may carry (the
	// agent's own cap), so an ordinary directory is still one round trip.
	listPageLimit = 10_000
	// maxListedEntries bounds a whole paged listing.
	maxListedEntries = 1 << 20
)

// sortListEntries puts entries in the order of an unpaged listing
// (directories first, then by case-folded name); pages arrive in byte order.
func sortListEntries(entries []proto.FileEntry) {
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.IsDir != b.IsDir {
			return a.IsDir
		}
		if la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name); la != lb {
			return la < lb
		}
		return a.RawName() < b.RawName()
	})
}

// CopyFile copies a single file from one server to another. Within one server
// an agent with CapabilityFileCopy copies it locally, so no byte crosses the
// network. Otherwise the bytes are relayed through the controller as a
// pipeline — each chunk is read from the source and written to the destination
// while later chunks are still in flight, without a controller-side temp file.
// Works for any server mode. Progress is reported as a single 0..100% bar
// across both legs. An existing destination directory receives the file
// inside it, as with cp.
func (a *App) CopyFile(srcServer, srcPath, dstServer, dstPath string, opts FileTransferOptions, progress ProgressFunc) (proto.FileFinalizeResult, error) {
	dstRecord, err := a.serverForPaths(context.Background(), dstServer, dstPath)
	if err != nil {
		return proto.FileFinalizeResult{}, err
	}
	dstStyle := TargetPathStyleForServer(dstRecord)
	if err := ValidateTargetPath(dstStyle, dstPath); err != nil {
		return proto.FileFinalizeResult{}, err
	}
	if err := rejectDotComponents(dstStyle, dstPath); err != nil {
		return proto.FileFinalizeResult{}, err
	}
	srcRecord, err := a.serverForPaths(context.Background(), srcServer, srcPath)
	if err != nil {
		return proto.FileFinalizeResult{}, err
	}
	if srcServer == dstServer {
		res, handled, err := a.copyOnServer(srcRecord, srcPath, dstPath, progress)
		if handled {
			return res, err
		}
	}
	return a.relayCopy(srcRecord, srcPath, dstRecord, dstPath, opts, progress)
}

// copyOnServer asks the agent to copy srcPath to dstPath itself. handled is
// false when the agent cannot, and the caller should relay instead.
func (a *App) copyOnServer(server ServerRecord, srcPath, dstPath string, progress ProgressFunc) (proto.FileFinalizeResult, bool, error) {
	conn, err := a.openTransferConn(server, 1)
	if err != nil {
		return proto.FileFinalizeResult{}, true, err
	}
	defer conn.closeFn()
	if !conn.supports(proto.CapabilityFileCopy) {
		return proto.FileFinalizeResult{}, false, nil
	}
	style := TargetPathStyleForServer(server)
	call := func(to string) (proto.FileFinalizeResult, error) {
		return decodeResult[proto.FileFinalizeResult](conn.callRetry(0, proto.Envelope{
			Action:  proto.ActionFileCopy,
			Payload: proto.FileCopyPayload{From: srcPath, To: to},
		}))
	}
	target := dstPath
	res, err := call(target)
	if remoteErrorCode(err) == errCodeTargetIsDirectory {
		joined, verr := joinIntoDirectory(style, dstPath, style.Base(srcPath))
		if verr != nil {
			return proto.FileFinalizeResult{}, true, verr
		}
		target = joined
		res, err = call(target)
	}
	if remoteErrorCode(err) == errCodeUnsupportedAction {
		return proto.FileFinalizeResult{}, false, nil
	}
	if err != nil {
		return proto.FileFinalizeResult{}, true, err
	}
	if res.SHA256 == "" {
		err := &installedUnverifiedError{target: target, reason: "copy integrity check failed: agent returned no digest for " + target}
		a.auditUnverifiedInstall("file.copy", server.Name+" -> "+server.Name, fmt.Sprintf("%s:%s -> %s:%s", server.Name, srcPath, server.Name, target), err)
		return res, true, err
	}
	if progress != nil {
		total := max(res.Size, 1)
		progress(ProgressUpdate{BytesDone: total, TotalBytes: total, Done: true})
	}
	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   "file.copy",
		Target:   server.Name + " -> " + server.Name,
		Operator: a.operator(),
		Details:  fmt.Sprintf("%s:%s -> %s:%s (%d bytes, sha256=%s)", server.Name, srcPath, server.Name, target, res.Size, res.SHA256),
	})
	return res, true, nil
}

// relayCopy streams a file from one server to another through the controller.
func (a *App) relayCopy(src ServerRecord, srcPath string, dst ServerRecord, dstPath string, opts FileTransferOptions, progress ProgressFunc) (proto.FileFinalizeResult, error) {
	srcOpts := a.resolveTransferOptions(src, opts)
	dstOpts := a.resolveTransferOptions(dst, opts)
	chunkSize := min(srcOpts.ChunkSize, dstOpts.ChunkSize)
	parallel := min(srcOpts.Parallel, dstOpts.Parallel)

	srcConn, err := a.openTransferConn(src, 1)
	if err != nil {
		return proto.FileFinalizeResult{}, err
	}
	defer srcConn.closeFn()
	stat, first, err := statAndFirstChunk(srcConn, srcPath, chunkSize)
	if err != nil {
		return proto.FileFinalizeResult{}, fmt.Errorf("stat source: %w", err)
	}
	if err := requireRemoteRegular(stat.Entry, srcPath); err != nil {
		return proto.FileFinalizeResult{}, err
	}
	size := stat.Entry.Size
	if err := validateTransferSize(size, chunkSize); err != nil {
		return proto.FileFinalizeResult{}, fmt.Errorf("refusing to copy %s: %w", srcPath, err)
	}
	chunks := buildChunks(size, chunkSize)
	if first != nil && (len(chunks) == 0 || int64(len(first.Data)) != chunks[0].length || sha256Hex(first.Data) != first.SHA256) {
		first = nil
	}
	streams := min(parallel, max(len(chunks), 1))
	dstConn, err := a.openTransferConn(dst, streams)
	if err != nil {
		return proto.FileFinalizeResult{}, err
	}
	defer dstConn.closeFn()
	srcConn.grow(streams)

	// Progress counts each byte once, when it has been read from the source
	// AND written to the destination, so a copy reports the file's own size
	// (not the read plus the write).
	total := max(size, 1)
	r := &relay{
		srcConn: srcConn, dstConn: dstConn, srcPath: srcPath, chunks: chunks, first: first, size: size,
		mode: relayMode(stat.Entry.Mode), progress: newProgressTracker(progress, total),
	}
	srcStyle := TargetPathStyleForServer(src)
	dstStyle := TargetPathStyleForServer(dst)
	target := dstPath
	if !dstConn.supports(proto.CapabilityFileChunkDigests) {
		// Older agents only notice a directory destination at the final rename.
		if st, err := decodeResult[proto.FileStatResult](dstConn.callRetry(0, proto.Envelope{Action: proto.ActionFileStat, Payload: proto.FileStatPayload{Path: target}})); err == nil && st.Entry.IsDir && !st.Entry.IsSymlink {
			if target, err = joinIntoDirectory(dstStyle, dstPath, srcStyle.Base(srcPath)); err != nil {
				return proto.FileFinalizeResult{}, err
			}
		}
	}
	res, relaySum, err := r.run(target)
	if remoteErrorCode(err) == errCodeTargetIsDirectory {
		// The source name was chosen by whoever can write on the source
		// host; it must stay one component of the destination directory.
		if target, err = joinIntoDirectory(dstStyle, dstPath, srcStyle.Base(srcPath)); err != nil {
			return proto.FileFinalizeResult{}, err
		}
		res, relaySum, err = r.run(target)
	}
	if err == nil {
		err = checkRelayed(target, res, size, relaySum)
	} else {
		err = fmt.Errorf("relay copy: %w", err)
	}
	if err != nil {
		a.auditUnverifiedInstall("file.copy", src.Name+" -> "+dst.Name, fmt.Sprintf("%s:%s -> %s:%s", src.Name, srcPath, dst.Name, target), err)
		return res, err
	}
	r.progress.mu.Lock()
	r.progress.bytesDone = total
	r.progress.mu.Unlock()
	r.progress.emit(true, nil)
	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   "file.copy",
		Target:   src.Name + " -> " + dst.Name,
		Operator: a.operator(),
		Details:  fmt.Sprintf("%s:%s -> %s:%s (%d bytes, sha256=%s)", src.Name, srcPath, dst.Name, target, size, relaySum),
	})
	return res, nil
}

// checkRelayed compares the destination's reply with what was relayed.
//
// The check that protects the copy is the destination agent's own: before it
// installs the file it compares every chunk with the source's checksum, and
// the assembled file with either its record of those chunks (ChunkDigest) or a
// fresh hash (agents without that). This one runs after the file was
// installed, so it cannot keep a bad file out, and with ChunkDigest the SHA256
// in the reply is the one the controller sent. It catches a destination that
// stored something else and says so, or does not say. A destination that is
// itself malicious can report whatever it likes.
func checkRelayed(target string, res proto.FileFinalizeResult, size int64, relaySum string) error {
	reason := ""
	switch {
	case res.SHA256 == "":
		reason = fmt.Sprintf("relay integrity check failed: destination returned no finalize digest (cannot confirm %d bytes hashed %s landed intact)", size, relaySum)
	case res.SHA256 != relaySum:
		reason = fmt.Sprintf("relay integrity check failed: source bytes hashed %s but destination finalized %s", relaySum, res.SHA256)
	case res.Size != size:
		reason = fmt.Sprintf("relay integrity check failed: relayed %d bytes but destination finalized %d", size, res.Size)
	default:
		return nil
	}
	return &installedUnverifiedError{target: target, reason: reason}
}

// relayMode is the mode a relayed copy is installed with: the source's
// permission bits without group and other write. The destination agent applies
// it with fchmod, which ignores its umask, and every non-read-only file on a
// Windows source reports 0666, so passing the bits through would leave copied
// files writable by every local user on the destination.
func relayMode(sourceMode uint32) os.FileMode {
	return os.FileMode(sourceMode).Perm() &^ 0o022
}

type relay struct {
	srcConn, dstConn *transferConn
	srcPath          string
	chunks           []chunkSpec
	first            *proto.FileReadResult
	size             int64
	mode             os.FileMode
	progress         *progressTracker
}

// run relays the file to target and returns the destination's finalize result
// and the SHA-256 of the bytes relayed.
func (r *relay) run(target string) (proto.FileFinalizeResult, string, error) {
	// A retry into a directory starts the count over.
	r.progress.reset()
	if len(r.chunks) <= 1 && r.dstConn.supports(proto.CapabilityFilePut) {
		res, sum, err := r.put(target)
		if remoteErrorCode(err) != errCodeUnsupportedAction {
			return res, sum, err
		}
	}
	return r.chunked(target)
}

func (r *relay) readChunk(slot, idx int) (proto.FileReadResult, error) {
	if idx == 0 && r.first != nil {
		return *r.first, nil
	}
	c := r.chunks[idx]
	var res proto.FileReadResult
	var err error
	for attempt := 0; attempt <= sshMaxRetries; attempt++ {
		if attempt > 0 {
			time.Sleep(transferRetryDelay)
		}
		res, err = decodeResult[proto.FileReadResult](r.srcConn.send(slot, proto.Envelope{
			Action:  proto.ActionFileRead,
			Payload: proto.FileReadPayload{Path: r.srcPath, Offset: c.offset, Length: c.length, Binary: r.srcConn.binaryFrames},
		}))
		if err == nil && int64(len(res.Data)) != c.length {
			err = fmt.Errorf("chunk length mismatch at %d: requested %d bytes, source returned %d", c.offset, c.length, len(res.Data))
		}
		if err == nil {
			return res, nil
		}
	}
	return res, fmt.Errorf("read source chunk at %d: %w", c.offset, err)
}

func (r *relay) put(target string) (proto.FileFinalizeResult, string, error) {
	var data []byte
	sum := sha256Hex(nil)
	if len(r.chunks) == 1 {
		res, err := r.readChunk(0, 0)
		if err != nil {
			return proto.FileFinalizeResult{}, "", err
		}
		data, sum = res.Data, res.SHA256
	}
	env := proto.Envelope{Action: proto.ActionFilePut, Payload: &proto.FilePutPayload{
		Path: target, Mode: uint32(r.mode), ModeSet: r.dstConn.modeSet(), Data: data, SHA256: sum,
	}}
	if r.dstConn.binaryFrames {
		env = proto.DetachBinary(env)
	}
	res, err := decodeResult[proto.FileFinalizeResult](r.dstConn.callRetry(0, env))
	if isUnconfirmedSend(err) && r.dstConn.confirmLanded(target, r.size, chunkChecksums(r.chunks, func(int) string { return sum })) {
		// The reply was lost, but the destination holds exactly these bytes.
		res, err = proto.FileFinalizeResult{Path: target, Size: r.size, SHA256: sum}, nil
	}
	if err != nil {
		return proto.FileFinalizeResult{}, "", err
	}
	r.progress.add(r.size)
	return res, sum, nil
}

func (r *relay) chunked(target string) (proto.FileFinalizeResult, string, error) {
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return proto.FileFinalizeResult{}, "", err
	}
	transferID := hex.EncodeToString(idBytes[:])
	ow, err := decodeResult[proto.FileOpenWriteResult](r.dstConn.callRetry(0, proto.Envelope{Action: proto.ActionFileOpenWrite, Payload: proto.FileOpenWritePayload{
		Path: target, TotalSize: r.size, Mode: uint32(r.mode), ModeSet: r.dstConn.modeSet(), TransferID: transferID,
	}}))
	if err != nil {
		return proto.FileFinalizeResult{}, "", err
	}
	// A relay's temp file is keyed by a random id, so it can never be resumed:
	// discard it on any failure instead of leaving it beside the destination.
	finalized := false
	defer func() {
		if !finalized {
			r.discard(target, transferID, ow.TempPath)
		}
	}()

	digests := make([]string, len(r.chunks))
	whole := newOrderedHasher()
	jobs := make(chan int, len(r.chunks))
	for i := range r.chunks {
		jobs <- i
	}
	close(jobs)
	var errs firstError
	fail := func(err error) {
		errs.set(err)
		whole.abort()
	}
	var wg sync.WaitGroup
	for slot := range min(r.srcConn.slots(), r.dstConn.slots()) {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			for idx := range jobs {
				if errs.get() != nil {
					return
				}
				data, sum, err := r.moveChunk(slot, target, transferID, idx)
				if err != nil {
					fail(err)
					return
				}
				digests[idx] = sum
				r.progress.add(r.chunks[idx].length)
				r.progress.emit(false, nil)
				// Hash the relayed bytes in file order for the end-to-end
				// check; a chunk waits here only for the chunks before it.
				if !whole.feed(idx, data) {
					return
				}
			}
		}(slot)
	}
	wg.Wait()
	if err := errs.get(); err != nil {
		return proto.FileFinalizeResult{}, "", err
	}
	relaySum := whole.sum()
	final := proto.FileFinalizePayload{
		TransferID: transferID, Path: target, Mode: uint32(r.mode), ModeSet: r.dstConn.modeSet(), WholeSHA256: relaySum, TotalSize: r.size,
	}
	if cd, err := chunkListDigest(r.size, r.chunks, digests); err == nil {
		final.ChunkDigest = cd
	}
	res, err := decodeResult[proto.FileFinalizeResult](r.dstConn.callRetry(0, proto.Envelope{Action: proto.ActionFileFinalize, Payload: final}))
	if isUnconfirmedSend(err) && r.dstConn.confirmLanded(target, r.size, chunkChecksums(r.chunks, func(i int) string { return digests[i] })) {
		// The reply was lost after the destination installed the file.
		finalized = true
		return proto.FileFinalizeResult{Path: target, Size: r.size, SHA256: relaySum}, relaySum, nil
	}
	if err != nil {
		return proto.FileFinalizeResult{}, relaySum, fmt.Errorf("finalize destination: %w", err)
	}
	finalized = true // the agent removes its temp file on every finalize failure
	if res.ChunkDigest != "" && res.ChunkDigest != final.ChunkDigest {
		return res, relaySum, &installedUnverifiedError{target: target, reason: fmt.Sprintf("relay integrity check failed: destination verified chunk digest %s, expected %s", res.ChunkDigest, final.ChunkDigest)}
	}
	return res, relaySum, nil
}

// moveChunk reads one chunk from the source and writes it to the destination
// with the source's checksum, which the destination verifies before writing.
func (r *relay) moveChunk(slot int, target, transferID string, idx int) ([]byte, string, error) {
	c := r.chunks[idx]
	var werr error
	for attempt := 0; attempt <= sshMaxRetries; attempt++ {
		if attempt > 0 {
			time.Sleep(transferRetryDelay)
		}
		res, err := r.readChunk(slot, idx)
		if err != nil {
			return nil, "", err
		}
		req := proto.Envelope{Action: proto.ActionFileWrite, Payload: &proto.FileWritePayload{
			TransferID: transferID, Path: target, Offset: c.offset, Data: res.Data, SHA256: res.SHA256,
		}}
		if r.dstConn.binaryFrames {
			req = proto.DetachBinary(req)
		}
		_, werr = decodeResult[proto.FileWriteResult](r.dstConn.send(slot, req))
		if werr == nil {
			return res.Data, res.SHA256, nil
		}
		if idx == 0 {
			r.first = nil // re-read rather than resend a chunk the destination refused
		}
	}
	return nil, "", fmt.Errorf("write destination chunk at %d: %w", c.offset, werr)
}

// discard removes an abandoned relay temp file on the destination.
func (r *relay) discard(target, transferID, tempPath string) {
	if r.dstConn.supports(proto.CapabilityFileChunkDigests) {
		// TotalSize -1 and a bogus digest make sure no agent could ever treat
		// this as a request to install the file.
		_, _ = r.dstConn.send(0, proto.Envelope{Action: proto.ActionFileFinalize, Payload: proto.FileFinalizePayload{
			TransferID: transferID, Path: target, TotalSize: -1, WholeSHA256: "0", Abort: true,
		}})
		return
	}
	if tempPath != "" {
		_, _ = r.dstConn.send(0, proto.Envelope{Action: proto.ActionFileDelete, Payload: proto.FileDeletePayload{Path: tempPath}})
	}
}

// orderedHasher hashes chunks in file order as workers hand them over out of
// order; a worker waits only for the chunks before its own.
type orderedHasher struct {
	mu      sync.Mutex
	cond    *sync.Cond
	next    int
	h       hash.Hash
	stopped bool
}

func newOrderedHasher() *orderedHasher {
	o := &orderedHasher{h: sha256.New()}
	o.cond = sync.NewCond(&o.mu)
	return o
}

// feed adds chunk i once chunks 0..i-1 are in. It returns false if the hasher
// was aborted.
func (o *orderedHasher) feed(i int, data []byte) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for o.next != i && !o.stopped {
		o.cond.Wait()
	}
	if o.stopped {
		return false
	}
	_, _ = o.h.Write(data)
	o.next++
	o.cond.Broadcast()
	return true
}

func (o *orderedHasher) abort() {
	o.mu.Lock()
	o.stopped = true
	o.mu.Unlock()
	o.cond.Broadcast()
}

func (o *orderedHasher) sum() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return hex.EncodeToString(o.h.Sum(nil))
}

// CopyDir recursively copies a directory tree from one server to another,
// preserving hidden and empty directories. A directory it creates gets the
// source directory's permission bits (see copyDirMode), so files that only a
// private directory protected stay private; one that already exists keeps its
// own. Returns the number of regular files copied (directories are not
// counted).
func (a *App) CopyDir(srcServer, srcPath, dstServer, dstPath string, opts FileTransferOptions, progress ProgressFunc) (int, error) {
	srcRecord, err := a.serverForPaths(context.Background(), srcServer, srcPath)
	if err != nil {
		return 0, err
	}
	dstRecord, err := a.serverForPaths(context.Background(), dstServer, dstPath)
	if err != nil {
		return 0, err
	}
	srcStyle := TargetPathStyleForServer(srcRecord)
	dstStyle := TargetPathStyleForServer(dstRecord)
	if err := rejectDotComponents(dstStyle, dstPath); err != nil {
		return 0, err
	}
	srcPath = srcStyle.Clean(srcPath)
	dstPath = dstStyle.Clean(dstPath)
	if err := ValidateTargetPath(dstStyle, dstPath); err != nil {
		return 0, err
	}
	entries, err := a.scanRemoteDir(srcServer, srcPath)
	if err != nil {
		return 0, err
	}
	if err := validateTreeForStyle(entries, dstStyle); err != nil {
		return 0, err
	}
	if err := a.mkdirRemoteTree(dstServer, dstStyle, dstPath, sortedDirKeys(entries), func(rel string) (uint32, error) {
		if rel == "" {
			return a.copyDirMode(srcRecord, srcPath)
		}
		return a.copyDirMode(srcRecord, srcStyle.Join(srcPath, rel))
	}); err != nil {
		return 0, err
	}
	files := sortedFileKeys(entries)
	return runParallelTransfers(files, sumSizes(entries), progress, func(rel string, fp ProgressFunc) error {
		srcF := srcStyle.Join(srcPath, rel)
		dstF := dstStyle.Join(dstPath, rel)
		_, err := a.CopyFile(srcServer, srcF, dstServer, dstF, opts, fp)
		return err
	})
}

// mkdirRemoteTree creates root and the directories dirs (relative to it,
// sorted by depth) on a server. mode gives the permissions of each that does
// not exist yet; "" is root itself.
func (a *App) mkdirRemoteTree(serverName string, style TargetPathStyle, root string, dirs []string, mode func(rel string) (uint32, error)) error {
	// The agent gives missing parents the mode of the directory it was asked
	// for. The source says nothing about them, so make them first, as a plain
	// mkdir would.
	if parent := style.Dir(root); parent != root {
		// "stat_failed" is a missing directory. Any other answer (a parent
		// outside the agent's file roots) is left for the mkdir below.
		if _, err := a.StatRemoteFile(serverName, parent); remoteErrorCode(err) == "stat_failed" {
			if err := a.RemoteMkdir(serverName, parent); err != nil {
				return err
			}
		}
	}
	mkdir := func(rel, dir string) error {
		if err := a.validateRemoteTargetPath(serverName, dir); err != nil {
			return err
		}
		perm, err := mode(rel)
		if err != nil {
			return err
		}
		return a.simpleFileOp(serverName, proto.ActionFileMkdir, proto.FileMkdirPayload{Path: dir, Mode: perm}, "file.mkdir", dir)
	}
	if err := mkdir("", root); err != nil {
		return err
	}
	return forEachDirLevel(dirs, func(rel string) error {
		if err := mkdir(rel, style.Join(root, rel)); err != nil {
			return fmt.Errorf("create destination directory %s: %w", rel, err)
		}
		return nil
	})
}

// copyDirMode is copiedDirPerm of a directory on a server.
func (a *App) copyDirMode(src ServerRecord, dir string) (uint32, error) {
	st, err := a.statRemoteFollowing(src, dir)
	if err != nil {
		return 0, fmt.Errorf("read the permissions of source directory %s: %w", dir, err)
	}
	return copiedDirPerm(os.FileMode(st.Entry.Mode)), nil
}

// copiedDirPerm is the mode a copy of a directory is created with: its
// permission bits without group and other write (as relayMode), plus full
// access for the owner, without which nothing could be copied into it. Windows
// reports 0777 for every directory, which becomes the usual 0755.
func copiedDirPerm(mode os.FileMode) uint32 {
	return uint32(mode.Perm()&^0o022 | 0o700)
}

// statRemoteFollowing is statFollowing over an ordinary call. The record is read
// again for the capabilities, since that call may have been the first one to
// the server and so the one that learned them.
func (a *App) statRemoteFollowing(server ServerRecord, path string) (proto.FileStatResult, error) {
	return statFollowing(path, func() bool {
		now, err := a.GetServer(server.Name)
		return err == nil && slices.Contains(now.Capabilities, proto.CapabilityFileReadStat)
	}, func(env proto.Envelope) (proto.Envelope, error) {
		return a.callRPC(server, env)
	})
}

// MoveFile moves a file between servers. Within one server it is an efficient
// rename; across servers it is copy-then-delete-source.
func (a *App) MoveFile(srcServer, srcPath, dstServer, dstPath string, opts FileTransferOptions, progress ProgressFunc) error {
	if err := a.rejectRemoteDotPath(srcServer, srcPath); err != nil {
		return err
	}
	if srcServer == dstServer {
		return a.RemoteRename(srcServer, srcPath, dstPath)
	}
	if _, err := a.CopyFile(srcServer, srcPath, dstServer, dstPath, opts, progress); err != nil {
		return err
	}
	if err := a.RemoteDelete(srcServer, srcPath, false); err != nil {
		return fmt.Errorf("remove source after move: %w", err)
	}
	a.auditMove(srcServer, srcPath, dstServer, dstPath)
	return nil
}

// MoveDir moves a directory tree between servers (rename within one server,
// otherwise copy-then-recursive-delete). An existing destination folder is
// merged into: same-named files are replaced, everything else in it stays.
// Returns files moved (0 for a rename; entries moved for a merge within one
// server).
func (a *App) MoveDir(srcServer, srcPath, dstServer, dstPath string, opts FileTransferOptions, progress ProgressFunc) (int, error) {
	// Check the source before copying anything: its removal is refused by the
	// agent anyway, but only after the whole resolved tree was copied.
	if err := a.rejectRemoteDotPath(srcServer, srcPath); err != nil {
		return 0, err
	}
	if srcServer == dstServer {
		err := a.RemoteRename(srcServer, srcPath, dstPath)
		if remoteErrorCode(err) != errCodeRenameFailed {
			return 0, err
		}
		return a.mergeRemoteDir(srcServer, srcPath, dstPath, err)
	}
	n, err := a.CopyDir(srcServer, srcPath, dstServer, dstPath, opts, progress)
	if err != nil {
		return n, err
	}
	if err := a.RemoteDelete(srcServer, srcPath, true); err != nil {
		return n, fmt.Errorf("remove source after move: %w", err)
	}
	a.auditMove(srcServer, srcPath, dstServer, dstPath)
	return n, nil
}

// mergeRemoteDir moves the contents of srcPath into the existing folder
// dstPath of the same server, by renames. renameErr is why the plain rename
// failed; it is returned unchanged when dstPath is not a folder to merge into.
//
// Everything is planned from listings first, so a clash (a file where the
// other side has a folder) is refused before anything moved. Source folders
// are removed only once empty, never recursively: whatever was not moved, or
// appeared meanwhile, stays where it is.
func (a *App) mergeRemoteDir(serverName, srcPath, dstPath string, renameErr error) (int, error) {
	server, err := a.serverForPaths(context.Background(), serverName, srcPath, dstPath)
	if err != nil {
		return 0, err
	}
	style := TargetPathStyleForServer(server)
	for _, p := range []string{srcPath, dstPath} {
		st, err := a.StatRemoteFile(serverName, p)
		if err != nil || !st.Entry.IsDir || st.Entry.IsSymlink {
			return 0, renameErr
		}
	}
	type move struct{ from, to string }
	var moves []move
	var emptied []string // source folders, children before parents
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("cannot merge %s into %s: %s; nothing was moved", srcPath, dstPath, fmt.Sprintf(format, args...))
	}
	var plan func(src, dst string, depth int) error
	plan = func(src, dst string, depth int) error {
		if depth > maxRemoteScanDepth {
			return refuse("the folders are nested more than %d deep", maxRemoteScanDepth)
		}
		from, err := a.ListRemoteDirHidden(serverName, src, true)
		if err != nil {
			return refuse("list %s: %v", src, err)
		}
		if err := from.Complete(); err != nil {
			return refuse("%v", err)
		}
		into, err := a.ListRemoteDirHidden(serverName, dst, true)
		if err != nil {
			return refuse("list %s: %v", dst, err)
		}
		if err := into.Complete(); err != nil {
			return refuse("%v", err)
		}
		fold := style.IsWindows() || (into.CaseInsensitive != nil && *into.CaseInsensitive)
		key := func(name string) string {
			if fold {
				return strings.ToLower(name)
			}
			return name
		}
		if depth == 0 {
			// Compare the paths the agent resolved, so a link in either one
			// cannot hide that one folder is (inside) the other.
			srcReal, dstReal := from.Path, into.Path
			if srcReal == "" || dstReal == "" {
				srcReal, dstReal = src, dst
			}
			srcReal, dstReal = key(srcReal), key(dstReal)
			_, inSrc := style.Relative(srcReal, dstReal)
			_, inDst := style.Relative(dstReal, srcReal)
			if inSrc == nil || inDst == nil {
				return refuse("one folder is the other or inside it")
			}
		}
		existing := make(map[string]proto.FileEntry, len(into.Entries))
		for _, e := range into.Entries {
			existing[key(e.RawName())] = e
		}
		seen := make(map[string]string, len(from.Entries))
		for _, e := range from.Entries {
			// A rename request carries names as JSON text, which cannot hold
			// other bytes: it would name a different file.
			if len(e.NameB64) > 0 {
				return refuse("%q in %s is not a UTF-8 name", e.RawName(), src)
			}
			if err := ValidateTargetPathComponent(style, e.Name); err != nil {
				return refuse("%q in %s: %v", e.Name, src, err)
			}
			if other, ok := seen[key(e.Name)]; ok {
				return refuse("%q and %q in %s are the same name at the destination", other, e.Name, src)
			}
			seen[key(e.Name)] = e.Name
			srcChild, dstChild := style.Join(src, e.Name), style.Join(dst, e.Name)
			have, ok := existing[key(e.Name)]
			switch {
			case ok && e.IsDir && have.IsDir:
				if err := plan(srcChild, dstChild, depth+1); err != nil {
					return err
				}
				continue
			case ok && e.IsDir != have.IsDir:
				return refuse("%s is a folder on one side only", dstChild)
			}
			if len(moves) >= maxRemoteScanFiles {
				return refuse("more than %d entries", maxRemoteScanFiles)
			}
			moves = append(moves, move{srcChild, dstChild})
		}
		emptied = append(emptied, src)
		return nil
	}
	if err := plan(srcPath, dstPath, 0); err != nil {
		return 0, err
	}
	for i, mv := range moves {
		if err := a.renameRemote(serverName, mv.from, mv.to); err != nil {
			return i, fmt.Errorf("merge %s into %s: moved %d of %d entries, the rest is still in the source; %s: %w",
				srcPath, dstPath, i, len(moves), mv.from, err)
		}
	}
	for _, dir := range emptied {
		if err := a.RemoteDelete(serverName, dir, false); err != nil {
			return len(moves), fmt.Errorf("merged into %s, but could not remove the source folder %s: %w", dstPath, dir, err)
		}
	}
	a.auditMove(serverName, srcPath, serverName, dstPath)
	return len(moves), nil
}

// rejectRemoteDotPath applies rejectDotComponents with serverName's path style.
func (a *App) rejectRemoteDotPath(serverName, p string) error {
	server, err := a.serverForPaths(context.Background(), serverName, p)
	if err != nil {
		return err
	}
	return rejectDotComponents(TargetPathStyleForServer(server), p)
}

func (a *App) auditMove(srcServer, srcPath, dstServer, dstPath string) {
	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   "file.move",
		Target:   srcServer + " -> " + dstServer,
		Operator: a.operator(),
		Details:  fmt.Sprintf("%s:%s -> %s:%s", srcServer, srcPath, dstServer, dstPath),
	})
}

// EstimateRemoteTree returns the file count and total bytes under a remote path
// (bounded by scanRemoteDir's depth/file caps). Used for transfer confirmations.
func (a *App) EstimateRemoteTree(serverName, remotePath string) (files int, bytes int64, err error) {
	server, err := a.serverForPaths(context.Background(), serverName, remotePath)
	if err != nil {
		return 0, 0, err
	}
	m, err := a.scanRemoteDir(serverName, TargetPathStyleForServer(server).Clean(remotePath))
	if err != nil {
		return 0, 0, err
	}
	for _, meta := range m {
		if meta.isDir() {
			continue
		}
		files++
		bytes += meta.size
	}
	return files, bytes, nil
}

// EstimateLocalTree returns the file count and total bytes under a local dir.
func EstimateLocalTree(dir string) (files int, bytes int64, err error) {
	m, err := scanLocalDir(dir)
	if err != nil {
		return 0, 0, err
	}
	for _, meta := range m {
		if meta.isDir() {
			continue
		}
		files++
		bytes += meta.size
	}
	return files, bytes, nil
}
