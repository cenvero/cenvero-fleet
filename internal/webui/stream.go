// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/pkg/proto"
)

// remoteFiles is the slice of *core.App the streaming download path uses. It
// exists so tests can substitute a remote that corrupts, truncates, stalls or
// changes a file mid-read; production always uses the App itself.
type remoteFiles interface {
	StatRemoteFile(serverName, remotePath string) (proto.FileStatResult, error)
	CatRemoteFile(serverName, remotePath string, w io.Writer) (int64, error)
	DownloadFileContext(ctx context.Context, serverName, remotePath, localPath string, opts core.FileTransferOptions, progress core.ProgressFunc) (proto.FileStatResult, error)
}

// Streaming download design
//
// The old handler ran the whole chunked download into a temp file, fsynced and
// re-hashed it, and only then sent the first byte, so a large file showed no
// browser progress at all for most of its transfer. Now:
//
//  1. The file is stat'ed; Content-Length and Content-Disposition are known.
//  2. Bytes are piped straight from CatRemoteFile (sequential reads, every
//     chunk SHA-256 verified before it is written) into the response, so the
//     browser starts receiving data after a single round trip.
//  3. For files above hybridStreamThreshold the parallel engine
//     (DownloadFile: multi-stream, binary frames) also runs into a private
//     temp dir. When it finishes first the response switches over: the prefix
//     already sent is cross-checked (SHA-256) against the parallel copy, and
//     the remainder is served from it. Total time therefore tracks the fast
//     engine while the first byte still arrives immediately.
//  4. The final byte is held back until the stream is verified: total size
//     equals the stat'ed size and a re-stat shows the file was not modified
//     while it was being read. Any failure aborts the connection before the
//     declared Content-Length is reached, so the browser marks the download as
//     failed instead of saving a silently corrupt or mixed file.
//  5. A client disconnect (or a cancel from the Transfers panel) stops the
//     sequential reader at its next chunk, and the parallel engine at its
//     next chunk too: once the response no longer needs it, it is cancelled,
//     its slot freed and its temp dir removed.
//  6. The sequential reader stops at sequentialStreamLimit (core's ceiling
//     for one CatRemoteFile). A larger file therefore always gets the
//     parallel engine: it waits for a free slot instead of going without, and
//     the download is refused before any byte is sent when no temp copy can
//     be prepared. Its first sequentialStreamLimit bytes stream at once; the
//     rest follows once the parallel copy is complete.

// hybridStreamThreshold is the size above which the parallel engine is also
// started. A var only so tests can lower it.
var hybridStreamThreshold int64 = 2 * proto.MaxRawChunkBytes

// backgroundDownloadSlots bounds concurrent parallel prefetches (each can use
// a file's worth of temp disk and several SSH channels). Beyond it, downloads
// up to sequentialStreamLimit stream sequentially; larger ones wait for a slot.
var backgroundDownloadSlots = make(chan struct{}, 2)

// sequentialStreamLimit mirrors core's maxCatRemoteBytes: CatRemoteFile
// refuses to stream more than this from one file. A var only so tests can
// lower it.
var sequentialStreamLimit int64 = 4 << 30

var (
	errStreamTooLong  = errors.New("remote file grew while it was being downloaded")
	errStreamStopped  = errors.New("stream stopped")
	errStreamModified = errors.New("remote file changed while it was being downloaded; aborted to avoid saving a mixed copy")
	errLocalModified  = errors.New("the file changed while it was being downloaded; aborted to avoid saving a mixed copy")
)

// contentDisposition builds an RFC 6266 header value that survives any file
// name, including non-ASCII (RFC 2231 filename*) and quote characters.
func contentDisposition(kind, name string) string {
	if v := mime.FormatMediaType(kind, map[string]string{"filename": name}); v != "" {
		return v
	}
	return kind + `; filename="download"`
}

// streamOut writes a stream of known length to the response while holding its
// final byte back until the caller confirms the stream is valid.
type streamOut struct {
	w          http.ResponseWriter
	rc         *http.ResponseController
	size       int64
	accepted   int64
	tail       []byte
	hash       hash.Hash
	headerSent bool
	setHeaders func(http.Header)
	onProgress func(int64)
}

func newStreamOut(w http.ResponseWriter, size int64, setHeaders func(http.Header), onProgress func(int64)) *streamOut {
	return &streamOut{
		w:          w,
		rc:         http.NewResponseController(w),
		size:       size,
		tail:       make([]byte, 0, 1),
		hash:       sha256.New(),
		setHeaders: setHeaders,
		onProgress: onProgress,
	}
}

func (o *streamOut) sendHeaders() {
	if o.headerSent {
		return
	}
	h := o.w.Header()
	o.setHeaders(h)
	h.Set("Content-Length", strconv.FormatInt(o.size, 10))
	o.w.WriteHeader(http.StatusOK)
	o.headerSent = true
}

// accept appends p to the stream. Everything but the last byte seen so far is
// written through; the last byte waits for finish.
func (o *streamOut) accept(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	if o.accepted+int64(len(p)) > o.size {
		return errStreamTooLong
	}
	o.hash.Write(p)
	o.accepted += int64(len(p))
	o.sendHeaders()
	if len(o.tail) > 0 {
		if _, err := o.w.Write(o.tail); err != nil {
			return err
		}
		o.tail = o.tail[:0]
	}
	if _, err := o.w.Write(p[:len(p)-1]); err != nil {
		return err
	}
	o.tail = append(o.tail, p[len(p)-1])
	if err := flushResponse(o.rc); err != nil {
		return err
	}
	if o.onProgress != nil {
		o.onProgress(o.accepted)
	}
	return nil
}

// finish releases the held-back byte, completing the response.
func (o *streamOut) finish() error {
	if o.accepted != o.size {
		return fmt.Errorf("short read: got %d of %d bytes", o.accepted, o.size)
	}
	o.sendHeaders()
	if len(o.tail) > 0 {
		if _, err := o.w.Write(o.tail); err != nil {
			return err
		}
		o.tail = o.tail[:0]
	}
	return flushResponse(o.rc)
}

// flushResponse pushes what was written to the client and reports a client
// that is gone. A writer that cannot flush is not an error.
func flushResponse(rc *http.ResponseController) error {
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

// interruptOnCancel makes a response write that is stuck on a client which
// stopped reading (a paused browser download) fail as soon as ctx ends, so a
// cancel takes effect at once. release undoes it and must be called before the
// handler returns: the connection may serve another request.
func interruptOnCancel(ctx context.Context, rc *http.ResponseController) (release func()) {
	fired := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(fired)
		_ = rc.SetWriteDeadline(time.Now())
	})
	return func() {
		if stop() {
			return
		}
		<-fired
		_ = rc.SetWriteDeadline(time.Time{})
	}
}

func (o *streamOut) sum() string { return hex.EncodeToString(o.hash.Sum(nil)) }

// streamAbort marks an error that occurred after response headers were sent:
// the only honest way to report it is to abort the connection.
type streamAbort struct{ err error }

func (a *streamAbort) Error() string { return a.err.Error() }
func (a *streamAbort) Unwrap() error { return a.err }

// failed wraps err as a *streamAbort when bytes already went out.
func (o *streamOut) failed(err error) error {
	if o.headerSent {
		return &streamAbort{err: err}
	}
	return err
}

// catSink is the io.Writer handed to CatRemoteFile. Writes are serialized with
// stop() so that once the handler takes the stream over (or gives up), no
// further byte from the sequential reader can reach the response. A write that
// is stuck on a client which stopped reading holds the mutex; stop does not
// wait for it for long once ctx ends (see interruptOnCancel).
type catSink struct {
	mu      sync.Mutex
	ctx     context.Context
	out     *streamOut
	stopped bool
	outErr  error
}

func (c *catSink) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return 0, errStreamStopped
	}
	if c.ctx.Err() != nil {
		c.stopped = true
		c.outErr = cancelError(c.ctx)
		return 0, c.outErr
	}
	if err := c.out.accept(p); err != nil {
		c.stopped = true
		c.outErr = err
		return 0, err
	}
	return len(p), nil
}

// stop prevents further writes and reports whether the output side failed.
func (c *catSink) stop() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopped = true
	return c.outErr
}

// bgDownload is a parallel-engine download into a private temp dir.
type bgDownload struct {
	dir    string
	path   string
	done   chan struct{}
	cancel context.CancelFunc
	stat   proto.FileStatResult
	err    error
}

// startBackgroundDownload starts the parallel engine into a private temp dir.
// When no slot is free it returns nil, unless wait is set: then the engine
// starts as soon as a slot frees up (or never, once released). With wait set
// a temp dir that cannot be created is an error; without, it means no engine.
func (s *Server) startBackgroundDownload(server, remotePath string, wait bool) (*bgDownload, error) {
	dir, err := os.MkdirTemp("", "fleet-webui-stream-*")
	if err != nil {
		if wait {
			return nil, fmt.Errorf("prepare a temporary copy for this large download: %w", err)
		}
		return nil, nil
	}
	acquired := false
	select {
	case backgroundDownloadSlots <- struct{}{}:
		acquired = true
	default:
		if !wait {
			_ = os.RemoveAll(dir)
			return nil, nil
		}
	}
	// The engine's lifetime is the response's: release cancels it.
	ctx, cancel := context.WithCancel(context.Background())
	bg := &bgDownload{dir: dir, path: filepath.Join(dir, "payload"), done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(bg.done)
		if !acquired {
			select {
			case backgroundDownloadSlots <- struct{}{}:
			case <-ctx.Done():
				bg.err = ctx.Err()
				return
			}
		}
		// Deferred after close(bg.done) so it runs first: the slot is free
		// before anyone observes the download as done.
		defer func() { <-backgroundDownloadSlots }()
		bg.stat, bg.err = s.files.DownloadFileContext(ctx, server, remotePath, bg.path,
			core.FileTransferOptions{SkipAudit: true}, nil) // the handler audits the browser download itself
	}()
	return bg, nil
}

// release stops the engine (it returns after the chunk on the wire, freeing
// its slot) and deletes the temp dir once it has.
func (bg *bgDownload) release() {
	if bg == nil {
		return
	}
	bg.cancel()
	go func() {
		<-bg.done
		_ = os.RemoveAll(bg.dir)
	}()
}

// requireRegularEntry mirrors core's regular-file requirement so a directory
// or special file fails before any header is written.
func requireRegularEntry(entry proto.FileEntry, p string) error {
	if entry.IsDir || entry.Type == proto.FileEntryTypeDirectory {
		return fmt.Errorf("cannot download a directory")
	}
	if entry.IsSymlink || (entry.Type != "" && entry.Type != proto.FileEntryTypeRegular) {
		return fmt.Errorf("%s is not a regular file", p)
	}
	if entry.Size < 0 {
		return fmt.Errorf("invalid remote file size %d", entry.Size)
	}
	return nil
}

func sameVersion(a, b proto.FileEntry) bool {
	return a.Size == b.Size && a.ModTime.Equal(b.ModTime)
}

// streamRemote pipes a remote regular file to w (see the design note above)
// and returns the whole-stream SHA-256. Errors after the first byte are
// returned as *streamAbort; the HTTP handler must then abort the connection.
func (s *Server) streamRemote(ctx context.Context, w http.ResponseWriter, server, remotePath string, entry proto.FileEntry, setHeaders func(http.Header), onProgress func(int64), allowParallel bool) (string, error) {
	// The sequential reader alone cannot deliver more than
	// sequentialStreamLimit bytes, so a larger file needs the parallel engine.
	needParallel := entry.Size > sequentialStreamLimit
	if needParallel && !allowParallel {
		return "", fmt.Errorf("%s is too large to stream here (over %d bytes)", remotePath, sequentialStreamLimit)
	}
	var bg *bgDownload
	if allowParallel && entry.Size > hybridStreamThreshold {
		var err error
		if bg, err = s.startBackgroundDownload(server, remotePath, needParallel); err != nil {
			return "", err
		}
	}
	defer bg.release()
	defer interruptOnCancel(ctx, http.NewResponseController(w))()

	out := newStreamOut(w, entry.Size, setHeaders, onProgress)
	// Once ctx has ended, whatever failed did so because of that.
	fail := func(err error) error {
		if ctx.Err() != nil {
			err = cancelError(ctx)
		}
		return out.failed(err)
	}
	sink := &catSink{ctx: ctx, out: out}

	catDone := make(chan error, 1)
	go func() {
		_, err := s.files.CatRemoteFile(server, remotePath, sink)
		catDone <- err
	}()
	var bgDone <-chan struct{}
	if bg != nil {
		bgDone = bg.done
	}

	complete := func() (string, error) {
		if err := s.verifyStreamEnd(server, remotePath, entry, out); err != nil {
			return "", fail(err)
		}
		// The client may have left, or the transfer been cancelled, while the
		// file was checked: the last byte is still here, so say so.
		if ctx.Err() != nil {
			return "", fail(nil)
		}
		if err := out.finish(); err != nil {
			return "", fail(err)
		}
		return out.sum(), nil
	}

	var catErr error
	catCh := (<-chan error)(catDone)
	for {
		select {
		case <-ctx.Done():
			_ = sink.stop()
			return "", fail(nil)
		case err := <-catCh:
			catCh = nil
			if outErr := sink.stop(); outErr != nil {
				return "", fail(outErr)
			}
			if err == nil {
				return complete()
			}
			catErr = err
			if bgDone == nil {
				return "", fail(catErr)
			}
			// The sequential reader failed; the parallel engine may still
			// deliver a verified copy to finish from.
		case <-bgDone:
			bgDone = nil
			if bg.err != nil {
				if catCh == nil {
					return "", fail(fmt.Errorf("%v (parallel download also failed: %v)", catErr, bg.err))
				}
				continue // keep streaming sequentially
			}
			if outErr := sink.stop(); outErr != nil {
				return "", fail(outErr)
			}
			if err := s.finishFromLocal(ctx, out, bg, entry); err != nil {
				return "", fail(err)
			}
			return complete()
		}
	}
}

// verifyStreamEnd checks the stream is complete and that the file did not
// change while it was read (size + mtime re-stat).
func (s *Server) verifyStreamEnd(server, remotePath string, entry proto.FileEntry, out *streamOut) error {
	if out.accepted != entry.Size {
		return fmt.Errorf("short read: got %d of %d bytes", out.accepted, entry.Size)
	}
	again, err := s.files.StatRemoteFile(server, remotePath)
	if err != nil {
		return fmt.Errorf("verify download: %w", err)
	}
	if !sameVersion(again.Entry, entry) {
		return errStreamModified
	}
	return nil
}

// finishFromLocal completes the response from the parallel engine's verified
// copy after checking it matches everything already streamed.
func (s *Server) finishFromLocal(ctx context.Context, out *streamOut, bg *bgDownload, entry proto.FileEntry) error {
	if !sameVersion(bg.stat.Entry, entry) {
		return errStreamModified
	}
	f, err := os.Open(bg.path) // #nosec G304 -- path is inside a private os.MkdirTemp directory owned by this process
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() != entry.Size {
		return fmt.Errorf("parallel download size %d does not match expected %d", info.Size(), entry.Size)
	}
	// Cross-check: the bytes already sent must equal the same prefix of the
	// independently fetched copy, or the two reads saw different content.
	prefix := sha256.New()
	if _, err := io.CopyN(prefix, f, out.accepted); err != nil {
		return fmt.Errorf("verify streamed prefix: %w", err)
	}
	if !bytes.Equal(prefix.Sum(nil), out.hash.Sum(nil)) {
		return errStreamModified
	}
	buf := make([]byte, 256<<10)
	for {
		if ctx.Err() != nil {
			return cancelError(ctx)
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			if err := out.accept(buf[:n]); err != nil {
				return err
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

// cancelError explains why a streaming transfer's context ended.
func cancelError(ctx context.Context) error {
	cause := context.Cause(ctx)
	if cause == nil || errors.Is(cause, context.Canceled) {
		return errors.New("download cancelled (the browser closed the connection)")
	}
	return fmt.Errorf("download cancelled: %w", cause)
}

// ---- handlers ----

// handleDownload streams a file to the browser as an attachment. An optional
// `track` id (16-64 lowercase hex chars, chosen by the page) registers the
// download with the progress hub so the Transfers panel can show progress,
// speed and ETA and offer cancellation.
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	server := q.Get("server")
	p := q.Get("path")
	track := q.Get("track")

	tracked := false
	if track != "" {
		meta := transferMeta{Kind: "download", Label: s.displayBase(server, p), SrcServer: server, SrcPath: p}
		if err := s.hub.startWithID(track, meta); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		tracked = true
	}
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	if tracked {
		s.hub.setCancel(track, func() { cancel(errors.New("cancelled from the Transfers panel")) })
	}
	started := time.Now()
	progress := func(done, total int64) {
		if !tracked {
			return
		}
		rate := 0.0
		if el := time.Since(started).Seconds(); el > 0 {
			rate = float64(done) / el
		}
		s.hub.update(track, core.ProgressUpdate{BytesDone: done, TotalBytes: total, RatePerSec: rate, ActiveStreams: 1})
	}

	err := s.download(ctx, w, r, server, p, progress)
	if tracked {
		s.hub.finish(track, err)
	}
	var abort *streamAbort
	if errors.As(err, &abort) {
		// Headers (and some bytes) are already out: abort the connection so
		// the browser records a failed download, never a truncated "success".
		panic(http.ErrAbortHandler)
	}
}

// download serves one file and returns nil on a complete, verified response.
// Errors before the first byte are written as JSON; later errors are returned
// wrapped in *streamAbort for the caller to abort the connection.
func (s *Server) download(ctx context.Context, w http.ResponseWriter, r *http.Request, server, p string, progress func(done, total int64)) error {
	if p == "" {
		err := errors.New("path is required")
		http.Error(w, err.Error(), http.StatusBadRequest)
		return err
	}
	if server == "" {
		return s.downloadLocal(ctx, w, r, p, progress)
	}
	style, err := s.targetPathStyle(server)
	if err != nil {
		writeError(w, err)
		return err
	}
	stat, err := s.files.StatRemoteFile(server, p)
	if err != nil {
		writeError(w, err)
		return err
	}
	if err := requireRegularEntry(stat.Entry, p); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return err
	}
	name := style.Base(p)
	size := stat.Entry.Size
	progress(0, size)
	setHeaders := func(h http.Header) {
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Disposition", contentDisposition("attachment", name))
	}
	var sent atomic.Int64
	sum, err := s.streamRemote(ctx, w, server, p, stat.Entry, setHeaders, func(n int64) { sent.Store(n); progress(n, size) }, true)
	if err != nil {
		var abort *streamAbort
		if !errors.As(err, &abort) {
			writeError(w, err)
			return err
		}
		// Part of the file (nearly all of it, even) reached the browser.
		s.auditAction("file.download", server, fmt.Sprintf("%s:%s -> browser download, stopped after %d of %d bytes", server, p, sent.Load(), size), err)
		return err
	}
	s.audit("file.download", server, fmt.Sprintf("%s:%s -> web UI browser download (%d bytes, sha256=%s)", server, p, size, sum))
	return nil
}

// downloadLocal serves a controller-local file with http.ServeContent (which
// streams and honours Range requests) on an already-open descriptor, so the
// path cannot be swapped for a directory between the check and the read. It
// counts bytes for progress and stops when the transfer is cancelled.
func (s *Server) downloadLocal(ctx context.Context, w http.ResponseWriter, r *http.Request, p string, progress func(done, total int64)) error {
	clean, err := s.cleanLocal(p)
	if err != nil {
		writeError(w, err)
		return err
	}
	// openLocalRegular refuses a FIFO or device without blocking on it, and
	// a handle that is a protected file (the path can change after cleanLocal).
	f, info, err := s.openLocalRegular(clean, true)
	if errors.Is(err, errNotRegular) {
		err := errors.New("cannot download a directory or special file")
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return err
	}
	if err != nil {
		writeError(w, err)
		return err
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", contentDisposition("attachment", filepath.Base(clean)))
	progress(0, info.Size())
	defer interruptOnCancel(ctx, http.NewResponseController(w))()
	cw := &countingWriter{ResponseWriter: w, ctx: ctx, want: -1, progress: func(n int64) { progress(n, info.Size()) }}
	http.ServeContent(cw, r.WithContext(ctx), filepath.Base(clean), info.ModTime(), f)
	if cw.status >= 400 {
		return fmt.Errorf("download failed: HTTP %d", cw.status)
	}
	if cw.status == http.StatusNotModified {
		return nil // the browser has this version; nothing was sent
	}
	err = cw.finish(func() error {
		now, err := f.Stat()
		if err != nil {
			return fmt.Errorf("verify download: %w", err)
		}
		if now.Size() != info.Size() || !now.ModTime().Equal(info.ModTime()) {
			return errLocalModified
		}
		return nil
	})
	s.auditLocal("file.download", fmt.Sprintf("%s -> browser download, %d of %d bytes", clean, cw.n, info.Size()), err)
	if err != nil {
		return &streamAbort{err: err}
	}
	return nil
}

// countingWriter reports bytes written and refuses further writes once the
// transfer's context is cancelled. It holds the last byte of the declared
// Content-Length back until finish has checked the transfer, so that a file
// that changed ends in a failed download, never in a mixed copy.
type countingWriter struct {
	http.ResponseWriter
	ctx      context.Context
	n        int64 // bytes taken, the held-back one included
	want     int64 // the declared Content-Length, -1 when there is none
	tail     []byte
	status   int
	err      error
	progress func(int64)
}

func (c *countingWriter) WriteHeader(code int) {
	c.status = code
	if code == http.StatusOK || code == http.StatusPartialContent {
		if n, err := strconv.ParseInt(c.Header().Get("Content-Length"), 10, 64); err == nil {
			c.want = n
		}
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *countingWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if c.ctx.Err() != nil {
		c.err = cancelError(c.ctx)
		return 0, c.err
	}
	if len(c.tail) > 0 {
		return 0, http.ErrContentLength // more than was declared
	}
	out := p
	if c.want > 0 && c.n+int64(len(p)) >= c.want {
		out = p[:len(p)-1]
	}
	n, err := c.ResponseWriter.Write(out)
	if err == nil && len(out) < len(p) {
		c.tail = append(c.tail, p[len(p)-1])
		n++
	}
	c.n += int64(n)
	if c.progress != nil {
		c.progress(c.n)
	}
	if err != nil && c.err == nil {
		c.err = err
	}
	return n, err
}

// finish completes the response: it checks that everything declared was
// read, runs verify, and only then sends the held-back byte.
func (c *countingWriter) finish(verify func() error) error {
	err := c.err
	if err == nil && c.want >= 0 && c.n != c.want {
		// http.ServeContent drops the read error: the file shrank.
		err = fmt.Errorf("short read: got %d of %d bytes", c.n, c.want)
	}
	if err == nil {
		err = verify()
	}
	if err == nil && c.ctx.Err() == nil {
		if len(c.tail) > 0 {
			_, err = c.ResponseWriter.Write(c.tail)
		}
		if err == nil {
			// Everything reached the client: a cancel from here on is too late.
			if err = flushResponse(http.NewResponseController(c.ResponseWriter)); err == nil {
				return nil
			}
		}
	}
	if c.ctx.Err() != nil {
		return cancelError(c.ctx)
	}
	return err
}

func (c *countingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// audit records a web-UI action in the controller's audit log with the same
// operator attribution the CLI uses. An entry that cannot be written does not
// stop the action, but is reported (see auditEntry).
func (s *Server) audit(action, target, details string) {
	_ = s.auditEntry(action, target, details)
}

// auditEntry is audit for a caller that acts on an entry that could not be
// written. The failure is also logged for the operator (standard error, or the
// background console's log), who otherwise would not know the record has a gap.
func (s *Server) auditEntry(action, target, details string) error {
	if s.app == nil || s.app.AuditLog == nil {
		return nil
	}
	err := s.app.AuditLog.Append(logs.AuditEntry{
		Action:   action,
		Target:   target,
		Operator: s.operatorName(),
		Details:  details,
	})
	if err != nil {
		log.Printf("web console: %q was not recorded in the audit log: %v", action, err)
	}
	return err
}

func (s *Server) operatorName() string {
	if s.operator != "" {
		return s.operator
	}
	if s.app != nil && s.app.Config.Operator != "" {
		return s.app.Config.Operator
	}
	if u, err := user.Current(); err == nil && strings.TrimSpace(u.Username) != "" {
		return u.Username
	}
	return "unknown"
}
