// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// fakeRemote is a scriptable remote file: it can stream slowly, fail midway,
// grow, change between stats, or have its parallel copy disagree with its
// sequential stream.
type fakeRemote struct {
	mu        sync.Mutex
	data      []byte
	modTime   time.Time
	statCalls int
	// changeAfterStats, when > 0, makes every stat after that many calls
	// report a newer mtime (the file was modified mid-download).
	changeAfterStats int
	statErr          error
	chunk            int
	catDelay         time.Duration
	catFailAfter     int64 // fail once this many bytes were written (0 = never)
	catExtra         []byte
	catWriteErr      error // first error returned by the response writer
	catWritten       int64 // bytes the sequential reader got accepted
	catDone          chan struct{}
	dlData           []byte
	dlDelay          time.Duration
	dlErr            error
	dlCalls          int
	dlCancelled      int
}

func newFakeRemote(data []byte) *fakeRemote {
	return &fakeRemote{data: data, modTime: time.Unix(1_700_000_000, 0).UTC(), chunk: 64 << 10, catDone: make(chan struct{}, 8)}
}

func (f *fakeRemote) entry(changed bool) proto.FileEntry {
	mt := f.modTime
	if changed {
		mt = mt.Add(time.Minute)
	}
	return proto.FileEntry{Name: "payload.bin", Size: int64(len(f.data)), Type: proto.FileEntryTypeRegular, ModTime: mt}
}

func (f *fakeRemote) StatRemoteFile(_, _ string) (proto.FileStatResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statCalls++
	if f.statErr != nil {
		return proto.FileStatResult{}, f.statErr
	}
	changed := f.changeAfterStats > 0 && f.statCalls > f.changeAfterStats
	return proto.FileStatResult{Entry: f.entry(changed)}, nil
}

func (f *fakeRemote) CatRemoteFile(_, _ string, w io.Writer) (int64, error) {
	defer func() { f.catDone <- struct{}{} }()
	var n int64
	for off := 0; off < len(f.data); off += f.chunk {
		if f.catDelay > 0 {
			time.Sleep(f.catDelay)
		}
		if f.catFailAfter > 0 && n >= f.catFailAfter {
			return n, errors.New("checksum mismatch at offset " + strconv.FormatInt(n, 10))
		}
		end := min(off+f.chunk, len(f.data))
		if _, err := w.Write(f.data[off:end]); err != nil {
			f.mu.Lock()
			if f.catWriteErr == nil {
				f.catWriteErr = err
			}
			f.mu.Unlock()
			return n, err
		}
		n += int64(end - off)
		f.mu.Lock()
		f.catWritten = n
		f.mu.Unlock()
	}
	if len(f.catExtra) > 0 {
		if _, err := w.Write(f.catExtra); err != nil {
			return n, err
		}
		n += int64(len(f.catExtra))
	}
	return n, nil
}

func (f *fakeRemote) DownloadFileContext(ctx context.Context, _, _, localPath string, _ core.FileTransferOptions, _ core.ProgressFunc) (proto.FileStatResult, error) {
	f.mu.Lock()
	f.dlCalls++
	f.mu.Unlock()
	if f.dlDelay > 0 {
		// Like the real engine: a cancel stops it at its next chunk.
		select {
		case <-time.After(f.dlDelay):
		case <-ctx.Done():
			f.mu.Lock()
			f.dlCancelled++
			f.mu.Unlock()
			return proto.FileStatResult{}, ctx.Err()
		}
	}
	if f.dlErr != nil {
		return proto.FileStatResult{}, f.dlErr
	}
	data := f.dlData
	if data == nil {
		data = f.data
	}
	if err := os.WriteFile(localPath, data, 0o600); err != nil {
		return proto.FileStatResult{}, err
	}
	return proto.FileStatResult{Entry: f.entry(false)}, nil
}

func (f *fakeRemote) writeErr() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.catWriteErr
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// newStreamTestServer returns a server whose remote reads go to fake, with a
// managed POSIX node named "node" so path-style lookups succeed.
func newStreamTestServer(t *testing.T, fake *fakeRemote) (*Server, string) {
	t.Helper()
	s, ts := newTestServer(t)
	if err := s.app.SaveServer(core.ServerRecord{Name: "node", Mode: transport.ModeDirect, Observed: core.ServerObservation{Reachable: true, OS: "linux"}}); err != nil {
		t.Fatal(err)
	}
	s.files = fake
	return s, ts.URL
}

func downloadURL(base string, s *Server, extra url.Values) string {
	q := url.Values{"t": {s.Token()}, "server": {"node"}, "path": {"/srv/payload.bin"}}
	for k, v := range extra {
		q[k] = v
	}
	return base + "/api/download?" + q.Encode()
}

func setThreshold(t *testing.T, v int64) {
	t.Helper()
	old := hybridStreamThreshold
	hybridStreamThreshold = v
	t.Cleanup(func() { hybridStreamThreshold = old })
}

func TestStreamDownloadSequential(t *testing.T) {
	data := randomBytes(t, 300<<10)
	fake := newFakeRemote(data)
	s, base := newStreamTestServer(t, fake)

	res, err := tokenGet(downloadURL(base, s, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if res.StatusCode != http.StatusOK || !bytes.Equal(body, data) {
		t.Fatalf("status %d, %d bytes (want %d), equal=%v", res.StatusCode, len(body), len(data), bytes.Equal(body, data))
	}
	if got := res.Header.Get("Content-Length"); got != strconv.Itoa(len(data)) {
		t.Fatalf("Content-Length = %q", got)
	}
	if cd := res.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") || !strings.Contains(cd, "payload.bin") {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	if ct := res.Header.Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if fake.dlCalls != 0 {
		t.Fatalf("small file must not start the parallel engine (calls=%d)", fake.dlCalls)
	}
	// The handler appends the audit entry after its final write, so a client
	// that has read Content-Length bytes can get here first: wait for it.
	deadline := time.Now().Add(5 * time.Second)
	for {
		entries, err := s.app.AuditEntries()
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, e := range entries {
			if e.Action == "file.download" && strings.Contains(e.Details, "web UI browser download") {
				found = true
			}
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("streamed download was not audited")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The first byte must arrive long before the whole (slow) file has been read.
func TestStreamDownloadFirstByteBeforeCompletion(t *testing.T) {
	data := randomBytes(t, 20*(16<<10))
	fake := newFakeRemote(data)
	fake.chunk = 16 << 10
	fake.catDelay = 25 * time.Millisecond // whole file ≈ 500ms
	s, base := newStreamTestServer(t, fake)

	start := time.Now()
	res, err := tokenGet(downloadURL(base, s, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	one := make([]byte, 1)
	if _, err := io.ReadFull(res.Body, one); err != nil {
		t.Fatal(err)
	}
	// Deterministic check (no wall-clock race): when the browser gets its
	// first byte, the remote reader must still be far from the end.
	fake.mu.Lock()
	readSoFar := fake.catWritten
	fake.mu.Unlock()
	first := time.Since(start)
	rest, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(one, rest...), data) {
		t.Fatalf("content mismatch")
	}
	if readSoFar >= int64(len(data))/2 {
		t.Fatalf("first byte arrived only after %d of %d bytes were read (%v): response was not streamed", readSoFar, len(data), first)
	}
}

func TestStreamDownloadSwitchesToParallelCopy(t *testing.T) {
	setThreshold(t, 1024)
	data := randomBytes(t, 64*(16<<10))
	fake := newFakeRemote(data)
	fake.chunk = 16 << 10
	fake.catDelay = 20 * time.Millisecond // sequential ≈ 1.3s
	fake.dlDelay = 150 * time.Millisecond // parallel finishes first
	s, base := newStreamTestServer(t, fake)

	res, err := tokenGet(downloadURL(base, s, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(body, data) {
		t.Fatalf("content mismatch after switch (%d bytes)", len(body))
	}
	fake.mu.Lock()
	fromSequential, calls := fake.catWritten, fake.dlCalls
	fake.mu.Unlock()
	if calls != 1 {
		t.Fatalf("parallel engine calls = %d", calls)
	}
	// The tail must have come from the parallel copy, not the slow reader.
	if fromSequential >= int64(len(data)) {
		t.Fatalf("sequential reader delivered all %d bytes; the stream never switched", fromSequential)
	}
}

func TestStreamDownloadFallsBackWhenSequentialFails(t *testing.T) {
	setThreshold(t, 1024)
	data := randomBytes(t, 32*(16<<10))
	fake := newFakeRemote(data)
	fake.chunk = 16 << 10
	fake.catDelay = 5 * time.Millisecond
	fake.catFailAfter = 4 * (16 << 10)
	fake.dlDelay = 200 * time.Millisecond
	s, base := newStreamTestServer(t, fake)

	res, err := tokenGet(downloadURL(base, s, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || !bytes.Equal(body, data) {
		t.Fatalf("fallback download: err=%v equal=%v", err, bytes.Equal(body, data))
	}
}

// expectAborted reads a response that must fail: fewer bytes than the
// declared Content-Length and an unexpected EOF.
func expectAborted(t *testing.T, res *http.Response, want []byte) {
	t.Helper()
	body, err := io.ReadAll(res.Body)
	if err == nil {
		t.Fatalf("expected a failed (aborted) body read, got %d bytes and no error", len(body))
	}
	if len(body) >= len(want) {
		t.Fatalf("aborted response still delivered %d/%d bytes", len(body), len(want))
	}
	if !bytes.Equal(body, want[:len(body)]) {
		t.Fatalf("delivered prefix is not the file's prefix")
	}
}

func TestStreamDownloadAbortsWhenFileChangesDuringRead(t *testing.T) {
	data := randomBytes(t, 200<<10)
	fake := newFakeRemote(data)
	fake.changeAfterStats = 1 // the verification re-stat sees a new mtime
	s, base := newStreamTestServer(t, fake)
	track := strings.Repeat("ab", 16)

	res, err := tokenGet(downloadURL(base, s, url.Values{"track": {track}}))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Length") != strconv.Itoa(len(data)) {
		t.Fatalf("status %d CL %q", res.StatusCode, res.Header.Get("Content-Length"))
	}
	expectAborted(t, res, data)
	snap := waitDone(t, s, track)
	if !strings.Contains(snap.Error, "changed") {
		t.Fatalf("hub error = %q", snap.Error)
	}
}

func TestStreamDownloadAbortsWhenParallelCopyDisagrees(t *testing.T) {
	setThreshold(t, 1024)
	data := randomBytes(t, 64*(16<<10))
	corrupt := append([]byte(nil), data...)
	corrupt[100] ^= 0xff // differs inside the prefix already streamed
	fake := newFakeRemote(data)
	fake.chunk = 16 << 10
	fake.catDelay = 20 * time.Millisecond
	fake.dlDelay = 150 * time.Millisecond
	fake.dlData = corrupt
	s, base := newStreamTestServer(t, fake)

	res, err := tokenGet(downloadURL(base, s, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	expectAborted(t, res, data)
}

func TestStreamDownloadAbortsWhenFileGrows(t *testing.T) {
	data := randomBytes(t, 100<<10)
	fake := newFakeRemote(data)
	fake.catExtra = []byte("appended while reading")
	s, base := newStreamTestServer(t, fake)

	res, err := tokenGet(downloadURL(base, s, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	expectAborted(t, res, data)
}

func TestStreamDownloadAbortsOnMidStreamReadError(t *testing.T) {
	data := randomBytes(t, 256<<10)
	fake := newFakeRemote(data)
	fake.catFailAfter = 128 << 10
	s, base := newStreamTestServer(t, fake)
	track := strings.Repeat("cd", 16)

	res, err := tokenGet(downloadURL(base, s, url.Values{"track": {track}}))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	expectAborted(t, res, data)
	if snap := waitDone(t, s, track); !strings.Contains(snap.Error, "checksum mismatch") {
		t.Fatalf("hub error = %q", snap.Error)
	}
}

func TestStreamDownloadStopsWhenClientDisconnects(t *testing.T) {
	data := randomBytes(t, 400*(16<<10))
	fake := newFakeRemote(data)
	fake.chunk = 16 << 10
	fake.catDelay = 10 * time.Millisecond // ≈ 4s if read to the end
	s, base := newStreamTestServer(t, fake)
	track := strings.Repeat("ef", 16)

	res, err := tokenGet(downloadURL(base, s, url.Values{"track": {track}}))
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 32<<10)
	if _, err := io.ReadFull(res.Body, buf); err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close() // the browser cancels the download
	select {
	case <-fake.catDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("sequential reader kept running after the client disconnected")
	}
	if fake.writeErr() == nil {
		t.Fatalf("reader was not stopped by a write error")
	}
	if snap := waitDone(t, s, track); !strings.Contains(snap.Error, "cancelled") {
		t.Fatalf("hub error = %q", snap.Error)
	}
}

func TestStreamDownloadCancelFromTransfersPanel(t *testing.T) {
	data := randomBytes(t, 400*(16<<10))
	fake := newFakeRemote(data)
	fake.chunk = 16 << 10
	fake.catDelay = 10 * time.Millisecond
	s, base := newStreamTestServer(t, fake)
	track := strings.Repeat("0f", 16)

	res, err := tokenGet(downloadURL(base, s, url.Values{"track": {track}}))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	buf := make([]byte, 16<<10)
	if _, err := io.ReadFull(res.Body, buf); err != nil {
		t.Fatal(err)
	}
	snap, ok := s.hub.snapshot(track)
	if !ok || !snap.Cancellable {
		t.Fatalf("tracked download should be cancellable: %+v", snap)
	}
	code, body := postAPI(t, s, base, "/api/transfers/cancel", url.Values{"id": {track}}, base)
	if code != http.StatusOK {
		t.Fatalf("cancel status %d: %s", code, body)
	}
	if _, err := io.ReadAll(res.Body); err == nil {
		t.Fatalf("cancelled download completed")
	}
	if snap := waitDone(t, s, track); !snap.Cancelled || !strings.Contains(snap.Error, "Transfers panel") {
		t.Fatalf("hub after cancel = %+v", snap)
	}
	// A finished transfer cannot be cancelled again.
	if code, _ := postAPI(t, s, base, "/api/transfers/cancel", url.Values{"id": {track}}, base); code != http.StatusConflict {
		t.Fatalf("second cancel status %d, want 409", code)
	}
}

func TestStreamDownloadErrorsBeforeFirstByteAreJSON(t *testing.T) {
	fake := newFakeRemote([]byte("x"))
	fake.statErr = errors.New("invalid_path: path is outside the agent's allowed file roots")
	s, base := newStreamTestServer(t, fake)
	res, err := tokenGet(downloadURL(base, s, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusBadGateway || !strings.Contains(out.Error, "allowed file roots") {
		t.Fatalf("status %d error %q", res.StatusCode, out.Error)
	}
}

func TestStreamDownloadRejectsDirectoryAndBadTrackID(t *testing.T) {
	fake := newFakeRemote(nil)
	s, base := newStreamTestServer(t, fake)
	s.files = dirRemote{fake}
	res, err := tokenGet(downloadURL(base, s, nil))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("directory download status %d", res.StatusCode)
	}
	for _, bad := range []string{"NOTHEX", "abc", strings.Repeat("a", 65), "../../etc"} {
		res, err := tokenGet(downloadURL(base, s, url.Values{"track": {bad}}))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("track %q accepted (status %d)", bad, res.StatusCode)
		}
	}
	// Reusing a live/known id is refused so one request cannot hijack
	// another's progress record.
	id := strings.Repeat("12", 16)
	if err := s.hub.startWithID(id, transferMeta{Kind: "download"}); err != nil {
		t.Fatal(err)
	}
	res, err = tokenGet(downloadURL(base, s, url.Values{"track": {id}}))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("duplicate track id accepted (status %d)", res.StatusCode)
	}
}

type dirRemote struct{ *fakeRemote }

func (d dirRemote) StatRemoteFile(_, _ string) (proto.FileStatResult, error) {
	return proto.FileStatResult{Entry: proto.FileEntry{Name: "d", IsDir: true, Type: proto.FileEntryTypeDirectory}}, nil
}

func TestStreamDownloadEmptyFile(t *testing.T) {
	fake := newFakeRemote([]byte{})
	s, base := newStreamTestServer(t, fake)
	res, err := tokenGet(downloadURL(base, s, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || len(body) != 0 || res.StatusCode != http.StatusOK || res.Header.Get("Content-Length") != "0" {
		t.Fatalf("empty download: status %d CL %q len %d err %v", res.StatusCode, res.Header.Get("Content-Length"), len(body), err)
	}
}

func TestLocalDownloadStreamsWithRFC6266Name(t *testing.T) {
	s, ts := newTestServer(t)
	dir := t.TempDir()
	name := "résumé \"final\".txt"
	if runtime.GOOS == "windows" {
		name = "résumé final.txt" // no quotes in a Windows name
	}
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	track := strings.Repeat("9a", 16)
	res, err := tokenGet(ts.URL + "/api/download?" + url.Values{"t": {s.Token()}, "path": {file}, "track": {track}}.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK || string(body) != "hello" {
		t.Fatalf("status %d body %q", res.StatusCode, body)
	}
	cd := res.Header.Get("Content-Disposition")
	if !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, "filename*=utf-8''r%C3%A9sum%C3%A9") {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	if snap := waitDone(t, s, track); snap.Error != "" || snap.BytesDone != 5 || snap.Kind != "download" {
		t.Fatalf("hub = %+v", snap)
	}
}

// Local download/preview keep the existing path rules: absolute paths only,
// directories refused, and nothing is served for a relative path.
func TestDownloadAndPreviewValidateLocalPaths(t *testing.T) {
	s, ts := newTestServer(t)
	dir := t.TempDir()
	for _, tc := range []struct {
		endpoint string
		q        url.Values
		want     int
	}{
		{"/api/download", url.Values{"path": {"relative/file.txt"}}, http.StatusBadGateway},
		{"/api/download", url.Values{"path": {"../../etc/passwd"}}, http.StatusBadGateway},
		{"/api/download", url.Values{"path": {dir}}, http.StatusBadRequest},
		{"/api/download", url.Values{}, http.StatusBadRequest},
		{"/api/preview", url.Values{"path": {"relative.txt"}, "kind": {"text"}}, http.StatusBadGateway},
		{"/api/preview", url.Values{"path": {dir}, "kind": {"text"}}, http.StatusBadRequest},
		{"/api/preview", url.Values{"kind": {"text"}}, http.StatusBadRequest},
	} {
		tc.q.Set("t", s.Token())
		res, err := tokenGet(ts.URL + tc.endpoint + "?" + tc.q.Encode())
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != tc.want {
			t.Fatalf("%s %v: status %d (%s), want %d", tc.endpoint, tc.q, res.StatusCode, body, tc.want)
		}
	}
}

func TestDownloadRejectsNonGET(t *testing.T) {
	s, ts := newTestServer(t)
	code, _ := postAPI(t, s, ts.URL, "/api/download", url.Values{"path": {"/etc/hostname"}}, ts.URL)
	if code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/download status %d, want 405", code)
	}
}

// waitDone polls the hub until the transfer is finished.
func waitDone(t *testing.T, s *Server, id string) progressSnapshot {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if snap, ok := s.hub.snapshot(id); ok && snap.Done {
			return snap
		}
		time.Sleep(10 * time.Millisecond)
	}
	snap, _ := s.hub.snapshot(id)
	t.Fatalf("transfer %s did not finish: %+v", id, snap)
	return progressSnapshot{}
}

// FND-0055: once the response no longer needs the parallel engine (here the
// sequential reader finished first) the engine is cancelled, so it stops
// downloading into temp disk and frees its slot.
func TestStreamDownloadCancelsParallelEngineItNoLongerNeeds(t *testing.T) {
	setThreshold(t, 1024)
	data := randomBytes(t, 8*(16<<10))
	fake := newFakeRemote(data)
	fake.chunk = 16 << 10
	fake.dlDelay = time.Minute // the parallel copy would take far longer
	s, base := newStreamTestServer(t, fake)

	res, err := tokenGet(downloadURL(base, s, nil))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || !bytes.Equal(body, data) {
		t.Fatalf("download: err=%v equal=%v", err, bytes.Equal(body, data))
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		fake.mu.Lock()
		calls, cancelled := fake.dlCalls, fake.dlCancelled
		fake.mu.Unlock()
		if calls == 1 && cancelled == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("parallel engine calls=%d cancelled=%d: it kept running after the response was complete", calls, cancelled)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func setSequentialLimit(t *testing.T, v int64) {
	t.Helper()
	old := sequentialStreamLimit
	sequentialStreamLimit = v
	t.Cleanup(func() { sequentialStreamLimit = old })
}

// FND-0054: the sequential reader cannot deliver more than
// sequentialStreamLimit bytes. A larger file used to abort there whenever both
// parallel slots were taken; it now waits for a slot and completes.
func TestStreamDownloadOverSequentialLimitWaitsForAParallelSlot(t *testing.T) {
	setThreshold(t, 1024)
	setSequentialLimit(t, 4*(16<<10))
	data := randomBytes(t, 16*(16<<10))
	fake := newFakeRemote(data)
	fake.chunk = 16 << 10
	fake.catFailAfter = 4 * (16 << 10) // core refuses to stream past its limit
	fake.dlDelay = 50 * time.Millisecond
	s, base := newStreamTestServer(t, fake)

	// Both parallel slots are busy with other downloads for a while.
	for range cap(backgroundDownloadSlots) {
		backgroundDownloadSlots <- struct{}{}
	}
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(300 * time.Millisecond)
		for range cap(backgroundDownloadSlots) {
			<-backgroundDownloadSlots
		}
	}()
	t.Cleanup(func() { <-released })

	res, err := tokenGet(downloadURL(base, s, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || !bytes.Equal(body, data) {
		t.Fatalf("download over the sequential limit with busy slots: err=%v got %d/%d bytes", err, len(body), len(data))
	}
}

// FND-0054: when no temporary copy can be prepared for a file over the
// sequential limit, the download is refused before any byte is sent instead
// of aborting after the limit.
func TestStreamDownloadOverSequentialLimitFailsBeforeFirstByte(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the temp dir comes from TMP/TEMP on Windows")
	}
	setThreshold(t, 1024)
	setSequentialLimit(t, 4*(16<<10))
	data := randomBytes(t, 16*(16<<10))
	fake := newFakeRemote(data)
	fake.chunk = 16 << 10
	fake.catFailAfter = 4 * (16 << 10)
	s, base := newStreamTestServer(t, fake)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))

	res, err := tokenGet(downloadURL(base, s, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode == http.StatusOK || !strings.Contains(string(body), "temporary copy") {
		t.Fatalf("got %d %.120q, want a JSON error before the first byte", res.StatusCode, body)
	}
}

// waitAudit waits for an audit entry with the given action whose details
// contain want: the handler records a download after its last write, so a
// client can be done first.
func waitAudit(t *testing.T, s *Server, action, want string) logs.AuditEntry {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		entries, err := s.app.AuditEntries()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Action == action && strings.Contains(e.Details, want) {
				return e
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s audit entry with %q in %+v", action, want, entries)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// sparseFile creates a file of size bytes without writing them.
func sparseFile(t *testing.T, size int64) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "big.log")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	return p
}

// FND-0056: a download of a controller file is recorded.
func TestLocalDownloadIsAudited(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	file := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(file, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := getLocal(t, s, ts.URL, "/api/download", url.Values{"path": {file}}); code != http.StatusOK || body != "hello" {
		t.Fatalf("download: %d %q", code, body)
	}
	if e := waitAudit(t, s, "file.download", file); e.Target != "local" || !strings.Contains(e.Details, "5 of 5 bytes") {
		t.Fatalf("audit entry %+v", e)
	}
}

// FND-0060: a controller file that shrinks or changes while it is sent ends in
// a failed download, and is recorded as one.
func TestLocalDownloadFailsWhenTheFileChanges(t *testing.T) {
	t.Parallel()
	const size = 128 << 20 // more than the sockets buffer, so the change lands mid-transfer
	changes := map[string]func(p string) error{
		"shrinks": func(p string) error { return os.Truncate(p, 1<<20) },
		"changes": func(p string) error { return os.Chtimes(p, time.Time{}, time.Now().Add(time.Hour)) },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, ts := newTestServer(t)
			file := sparseFile(t, size)
			track := strings.Repeat("5a", 16)
			res, err := tokenGet(ts.URL + "/api/download?" + url.Values{"t": {s.Token()}, "path": {file}, "track": {track}}.Encode())
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if _, err := io.ReadFull(res.Body, make([]byte, 1)); err != nil {
				t.Fatal(err)
			}
			if err := change(file); err != nil {
				t.Fatal(err)
			}
			n, err := io.Copy(io.Discard, res.Body)
			if err == nil || n+1 >= size {
				t.Fatalf("got %d bytes, err %v; want a failed download", n+1, err)
			}
			if snap := waitDone(t, s, track); snap.Error == "" {
				t.Fatalf("transfer shown as completed: %+v", snap)
			}
			waitAudit(t, s, "file.download.failed", file)
		})
	}
}

// A Range request is checked against the range's own length.
func TestLocalDownloadRange(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	file := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(file, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		header string
		status int
		body   string
	}{{"bytes=2-4", http.StatusPartialContent, "234"}, {"bytes=9-", http.StatusPartialContent, "9"}, {"bytes=20-", http.StatusRequestedRangeNotSatisfiable, ""}} {
		req, err := http.NewRequest(http.MethodGet, ts.URL+"/api/download?"+url.Values{"path": {file}}.Encode(), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Fleet-Token", s.Token())
		req.Header.Set("Range", tc.header)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != tc.status || (tc.body != "" && string(body) != tc.body) {
			t.Fatalf("Range %s: %d %q %v", tc.header, res.StatusCode, body, err)
		}
	}
}

// FND-0057: a server download that stops part way is recorded too, since most
// of the file may have reached the browser.
func TestStreamDownloadFailureIsAudited(t *testing.T) {
	data := randomBytes(t, 256<<10)
	fake := newFakeRemote(data)
	fake.catFailAfter = 128 << 10
	s, base := newStreamTestServer(t, fake)
	res, err := tokenGet(downloadURL(base, s, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	expectAborted(t, res, data)
	e := waitAudit(t, s, "file.download.failed", "node:/srv/payload.bin")
	if e.Target != "node" || !strings.Contains(e.Details, "131072 of 262144 bytes") || !strings.Contains(e.Details, "checksum mismatch") {
		t.Fatalf("audit entry %+v", e)
	}
}

// pausedDownload starts a download on a connection that never reads the
// answer, as a paused browser download does, and waits until the transfer
// makes no more progress.
func pausedDownload(t *testing.T, s *Server, base string, q url.Values, track string) {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(base, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	q.Set("track", track)
	if _, err := fmt.Fprintf(conn, "GET /api/download?%s HTTP/1.1\r\nHost: %s\r\nX-Fleet-Token: %s\r\n\r\n", q.Encode(), strings.TrimPrefix(base, "http://"), s.Token()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	last, since := int64(-1), time.Now()
	for {
		snap, _ := s.hub.snapshot(track)
		if snap.Done {
			t.Fatalf("the paused download ended by itself: %+v", snap)
		}
		if snap.BytesDone != last {
			last, since = snap.BytesDone, time.Now()
		} else if last > 0 && time.Since(since) > 500*time.Millisecond {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the download did not stall: %+v", snap)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// FND-0061: cancelling a download the browser has paused ends it at once, not
// when the browser reads again.
func TestCancelEndsAPausedDownload(t *testing.T) {
	const size = 64 << 20
	t.Run("server", func(t *testing.T) {
		setThreshold(t, 1<<40)
		fake := newFakeRemote(make([]byte, size))
		s, base := newStreamTestServer(t, fake)
		track := strings.Repeat("7b", 16)
		pausedDownload(t, s, base, url.Values{"server": {"node"}, "path": {"/srv/payload.bin"}}, track)
		if _, ok := s.hub.requestCancel(track); !ok {
			t.Fatal("not cancellable")
		}
		if snap := waitDone(t, s, track); !snap.Cancelled || !strings.Contains(snap.Error, "Transfers panel") {
			t.Fatalf("snapshot = %+v", snap)
		}
	})
	t.Run("local", func(t *testing.T) {
		s, ts := newTestServer(t)
		track := strings.Repeat("7c", 16)
		pausedDownload(t, s, ts.URL, url.Values{"path": {sparseFile(t, size)}}, track)
		if _, ok := s.hub.requestCancel(track); !ok {
			t.Fatal("not cancellable")
		}
		if snap := waitDone(t, s, track); !snap.Cancelled || !strings.Contains(snap.Error, "Transfers panel") {
			t.Fatalf("snapshot = %+v", snap)
		}
	})
}

// goneClient is a response whose flushes report that the client is gone.
type goneClient struct{ *httptest.ResponseRecorder }

func (goneClient) FlushError() error { return errors.New("broken pipe") }

// verifyHook runs fn during the stat that checks a stream's end.
type verifyHook struct {
	*fakeRemote
	fn func()
}

func (v verifyHook) StatRemoteFile(server, p string) (proto.FileStatResult, error) {
	v.fn()
	return v.fakeRemote.StatRemoteFile(server, p)
}

// FND-0062: a download is complete only once its last byte went out: a client
// that left (or a cancel that came) while the end was checked, and a final
// flush that fails, are failures.
func TestStreamEndNoticesAClientThatLeft(t *testing.T) {
	t.Parallel()
	data := []byte("some content")
	headers := func(http.Header) {}

	out := newStreamOut(goneClient{httptest.NewRecorder()}, int64(len(data)), headers, nil)
	if err := out.accept(data); err == nil {
		t.Fatal("accept ignored a failed flush")
	}
	out = newStreamOut(goneClient{httptest.NewRecorder()}, 0, headers, nil)
	if err := out.finish(); err == nil {
		t.Fatal("finish ignored a failed flush")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := newFakeRemote(data)
	s := &Server{files: verifyHook{fake, cancel}}
	rec := httptest.NewRecorder()
	_, err := s.streamRemote(ctx, rec, "node", "/srv/f", fake.entry(false), headers, nil, false)
	var abort *streamAbort
	if !errors.As(err, &abort) || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("a client that left during the final check: err = %v, want an aborted stream", err)
	}
	if rec.Body.Len() != len(data)-1 {
		t.Fatalf("%d bytes sent, want the last one held back", rec.Body.Len())
	}
}

// FND-0059: an audit entry that cannot be written is returned to callers that
// ask and logged for the operator. Not parallel: it redirects the log output.
func TestAuditWriteFailureIsReported(t *testing.T) {
	s, _ := newTestServer(t)
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.app.AuditLog = logs.NewAuditLog(filepath.Join(blocked, "audit.log"))
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	if err := s.auditEntry("webui.test", "node", "details"); err == nil {
		t.Fatal("auditEntry returned no error")
	}
	s.audit("webui.other", "node", "details")
	if got := buf.String(); !strings.Contains(got, "webui.test") || !strings.Contains(got, "webui.other") {
		t.Fatalf("logged %q, want both failures", got)
	}
}
