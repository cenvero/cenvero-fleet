// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// ---- an in-process transfer connection ----

// errDroppedReply stands for a connection that broke after the request was
// written: the agent may have run it.
var errDroppedReply = errors.New("decode rpc response: connection reset")

// localConn is a transferConn that dispatches straight to an agent file
// manager. dropReply, when it returns true for a request, lets the agent run
// it and then loses the reply.
type localConn struct {
	fm        agent.FileManager
	mu        sync.Mutex
	calls     map[string]int
	dropReply func(action string, n int) bool
}

func (l *localConn) conn(caps ...string) *transferConn {
	return &transferConn{
		send:    l.send,
		slots:   func() int { return 1 },
		grow:    func(int) {},
		closeFn: func() {},
		caps:    caps,
	}
}

func (l *localConn) count(action string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls[action]
}

func (l *localConn) send(_ int, env proto.Envelope) (proto.Envelope, error) {
	l.mu.Lock()
	if l.calls == nil {
		l.calls = map[string]int{}
	}
	l.calls[env.Action]++
	n := l.calls[env.Action]
	l.mu.Unlock()
	ctx := context.Background()
	var res any
	var err error
	switch p := env.Payload.(type) {
	case proto.FileOpenWritePayload:
		res, err = l.fm.OpenWrite(ctx, p)
	case *proto.FileWritePayload:
		res, err = l.fm.Write(ctx, *p)
	case proto.FileFinalizePayload:
		res, err = l.fm.Finalize(ctx, p)
	case *proto.FilePutPayload:
		res, err = l.fm.Put(ctx, *p)
	case proto.FileProbePayload:
		res, err = l.fm.Probe(ctx, p)
	case proto.FileStatPayload:
		res, err = l.fm.Stat(ctx, p)
	default:
		return proto.Envelope{}, fmt.Errorf("localConn: unexpected %s payload %T", env.Action, env.Payload)
	}
	if l.dropReply != nil && l.dropReply(env.Action, n) {
		return proto.Envelope{}, errDroppedReply
	}
	if err != nil {
		var re *agent.RPCError
		if errors.As(err, &re) {
			return proto.Envelope{Error: &proto.Error{Code: re.Code, Message: re.Message}}, nil
		}
		return proto.Envelope{}, err
	}
	return proto.Envelope{Payload: res}, nil
}

func openForUpload(t *testing.T, data []byte, mode os.FileMode) (*os.File, os.FileInfo) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "src.bin")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return f, info
}

// ---- FND-0239: no blind resend of requests that may have run ----

func TestCallRetryResendsOnlyWhatCannotRunTwice(t *testing.T) {
	t.Parallel()
	withEditID := &proto.FileEditPayload{Path: "/etc/x", EditID: "0123456789abcdef"}
	for _, tc := range []struct {
		action    string
		err       error
		wantCalls int
		wantOK    bool
		payload   any
	}{
		// A lost reply: only reads (and open_write, which resumes) go again.
		{proto.ActionFileFinalize, errDroppedReply, 1, false, nil},
		{proto.ActionFilePut, errDroppedReply, 1, false, nil},
		{proto.ActionFileEdit, errDroppedReply, 1, false, nil},
		{proto.ActionFileCopy, errDroppedReply, 1, false, nil},
		{proto.ActionFileStat, errDroppedReply, 2, true, nil},
		{proto.ActionFileProbe, errDroppedReply, 2, true, nil},
		{proto.ActionFileOpenWrite, errDroppedReply, 2, true, nil},
		// The agent answers a repeated EditID from its record of the edit.
		{proto.ActionFileEdit, errDroppedReply, 2, true, withEditID},
		// Never sent: anything may go again.
		{proto.ActionFileFinalize, transport.NotSent(errors.New("dial failed")), 2, true, nil},
		{proto.ActionFileEdit, transport.NotSent(errors.New("dial failed")), 2, true, nil},
	} {
		var calls atomic.Int32
		c := &transferConn{send: func(int, proto.Envelope) (proto.Envelope, error) {
			if calls.Add(1) == 1 {
				return proto.Envelope{}, tc.err
			}
			return proto.Envelope{}, nil
		}}
		_, err := c.callRetry(0, proto.Envelope{Action: tc.action, Payload: tc.payload})
		if got := int(calls.Load()); got != tc.wantCalls || (err == nil) != tc.wantOK {
			t.Errorf("%s after %v: %d sends, err=%v; want %d sends, ok=%v", tc.action, tc.err, got, err, tc.wantCalls, tc.wantOK)
		}
		if !tc.wantOK && !isUnconfirmedSend(err) {
			t.Errorf("%s: error %v does not say the request may have run", tc.action, err)
		}
	}
}

// A finalize whose reply is lost after the agent installed the file must not
// be sent again (the agent no longer knows the transfer and the upload used to
// fail although the file was in place); the controller confirms it instead.
func TestChunkedUploadConfirmsAFinalizeWhoseReplyWasLost(t *testing.T) {
	t.Parallel()
	data := randomBytes(t, 200<<10)
	f, info := openForUpload(t, data, 0o640)
	target := filepath.Join(t.TempDir(), "dst.bin")
	lc := &localConn{fm: agent.NewFileManager(), dropReply: func(action string, n int) bool {
		return action == proto.ActionFileFinalize && n == 1
	}}
	u := &upload{conn: lc.conn(proto.CapabilityFileChunkDigests), lf: f, info: info,
		chunks: buildChunks(info.Size(), 64<<10), progress: newProgressTracker(nil, info.Size())}
	res, err := u.run(target)
	if err != nil {
		t.Fatalf("upload with a lost finalize reply: %v", err)
	}
	if lc.count(proto.ActionFileFinalize) != 1 {
		t.Fatalf("finalize sent %d times", lc.count(proto.ActionFileFinalize))
	}
	if res.SHA256 != hexSum(data) || res.Size != int64(len(data)) {
		t.Fatalf("result %+v", res)
	}
	if got, _ := os.ReadFile(target); !bytes.Equal(got, data) {
		t.Fatal("installed content differs")
	}
}

// When the lost reply hides a failed install, the upload reports that the
// outcome is unknown rather than inventing a success.
func TestUploadReportsAnUnconfirmedPut(t *testing.T) {
	t.Parallel()
	data := randomBytes(t, 1000)
	f, info := openForUpload(t, data, 0o600)
	lc := &localConn{fm: agent.NewFileManager(), dropReply: func(action string, _ int) bool { return action == proto.ActionFilePut }}
	// The put lands in a directory that does not exist, so nothing is installed.
	target := filepath.Join(t.TempDir(), "missing", "dst.bin")
	u := &upload{conn: lc.conn(proto.CapabilityFilePut), lf: f, info: info,
		chunks: buildChunks(info.Size(), 64<<10), progress: newProgressTracker(nil, info.Size())}
	if _, err := u.run(target); !isUnconfirmedSend(err) {
		t.Fatalf("err = %v, want an unconfirmed-send error", err)
	}
	if lc.count(proto.ActionFilePut) != 1 {
		t.Fatalf("put sent %d times", lc.count(proto.ActionFilePut))
	}
}

// ---- FND-0136 follow-up: mode_set ----

// modeInfo reports a different permission than the file has (a non-root test
// cannot read a 0000 file).
type modeInfo struct {
	os.FileInfo
	mode os.FileMode
}

func (m modeInfo) Mode() os.FileMode { return m.mode }

func TestUploadOfMode0000InstallsMode0000(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	for name, size := range map[string]int{"put": 1000, "chunked": 200 << 10} {
		data := randomBytes(t, size)
		f, info := openForUpload(t, data, 0o600)
		target := filepath.Join(t.TempDir(), "dst.bin")
		lc := &localConn{fm: agent.NewFileManager()}
		u := &upload{conn: lc.conn(proto.CapabilityFilePut, proto.CapabilityFileChunkDigests, proto.CapabilityFileModeSet),
			lf: f, info: modeInfo{FileInfo: info, mode: 0}, chunks: buildChunks(info.Size(), 64<<10),
			progress: newProgressTracker(nil, info.Size())}
		if _, err := u.run(target); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		st, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0 {
			t.Errorf("%s: a 0000 source was installed %v", name, st.Mode().Perm())
		}
	}
}

// Direct-mode connections must see file.mode_set, which the pool's
// capability filter does not list.
func TestDirectTransferConnSeesModeSet(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	server, err := rig.app.GetServer("loopback")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := rig.app.openTransferConn(server, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.closeFn()
	if !conn.supports(proto.CapabilityFileModeSet) {
		t.Fatalf("caps %v lack %s", conn.caps, proto.CapabilityFileModeSet)
	}
}

// ---- FND-0240 / FND-0403: names joined into a Windows destination ----

// windowsDirAgent answers like a Windows agent whose dir is an existing
// directory, and records every other destination a put or open_write names.
type windowsDirAgent struct {
	agent.FileManager
	dir  string
	mu   sync.Mutex
	sent []string
}

func (w *windowsDirAgent) refuse(path string) error {
	if path == w.dir {
		return &agent.RPCError{Code: errCodeTargetIsDirectory, Message: "destination is a directory"}
	}
	w.mu.Lock()
	w.sent = append(w.sent, path)
	w.mu.Unlock()
	return &agent.RPCError{Code: "recorded", Message: "test agent stores nothing"}
}

func (w *windowsDirAgent) Put(_ context.Context, p proto.FilePutPayload) (proto.FileFinalizeResult, error) {
	return proto.FileFinalizeResult{}, w.refuse(p.Path)
}

func (w *windowsDirAgent) OpenWrite(_ context.Context, p proto.FileOpenWritePayload) (proto.FileOpenWriteResult, error) {
	return proto.FileOpenWriteResult{}, w.refuse(p.Path)
}

func (w *windowsDirAgent) destinations() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.sent)
}

var hostileWindowsNames = []string{`C:\Windows\System32\evil.dll`, `..\..\evil.dll`, `evil:stream`}

func requirePOSIXController(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a controller whose file names may contain '\\' and ':'")
	}
}

func TestResolveUploadRemotePathRefusesWindowsSyntaxInALocalName(t *testing.T) {
	t.Parallel()
	requirePOSIXController(t)
	for _, name := range hostileWindowsNames {
		local := "/home/op/in/" + name
		if got, err := resolveUploadRemotePath(TargetPathWindows, `D:\uploads`, "", local); err == nil {
			t.Errorf("default dir: %q resolved to %q", name, got)
		}
		if got, err := resolveUploadRemotePath(TargetPathWindows, "", `D:\uploads\`, local); err == nil {
			t.Errorf("trailing separator: %q resolved to %q", name, got)
		}
	}
	if got, err := resolveUploadRemotePath(TargetPathWindows, `D:\uploads`, "", "/home/op/in/report.txt"); err != nil || got != `D:\uploads\report.txt` {
		t.Fatalf("an ordinary name: %q, %v", got, err)
	}
}

func TestUploadIntoWindowsDirectoryRefusesWindowsSyntaxInALocalName(t *testing.T) {
	t.Parallel()
	requirePOSIXController(t)
	rig := quietRig(t)
	win := &windowsDirAgent{FileManager: agent.NewFileManager(), dir: `D:\uploads`}
	rig.fileMgr.FileManager = win
	server, err := rig.app.GetServer("loopback")
	if err != nil {
		t.Fatal(err)
	}
	server.FileTransfer.RemoteDir = `D:\uploads`
	if err := rig.app.SaveServer(server); err != nil {
		t.Fatal(err)
	}
	for _, name := range hostileWindowsNames {
		src := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := rig.app.UploadFile("loopback", src, `D:\uploads`, FileTransferOptions{}, nil); err == nil {
			t.Errorf("%q: upload succeeded", name)
		}
	}
	if sent := win.destinations(); len(sent) != 0 {
		t.Fatalf("uploads were sent to %q", sent)
	}
}

func TestRelayCopyIntoWindowsDirectoryRefusesWindowsSyntaxInASourceName(t *testing.T) {
	t.Parallel()
	requirePOSIXController(t)
	rig := quietRig(t)
	addSecondServer(t, rig)
	win := &windowsDirAgent{FileManager: agent.NewFileManager(), dir: `D:\inbox`}
	rig.fileMgr.FileManager = win
	dst, err := rig.app.GetServer("loopback2")
	if err != nil {
		t.Fatal(err)
	}
	dst.FileTransfer.RemoteDir = `D:\inbox`
	if err := rig.app.SaveServer(dst); err != nil {
		t.Fatal(err)
	}
	for _, name := range hostileWindowsNames {
		src := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(src, []byte("chosen by a user on the source host"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := rig.app.CopyFile("loopback", src, "loopback2", `D:\inbox`, FileTransferOptions{}, nil); err == nil {
			t.Errorf("%q: copy succeeded", name)
		}
	}
	if sent := win.destinations(); len(sent) != 0 {
		t.Fatalf("copies were sent to %q", sent)
	}
}

// ---- FND-0241: pipes, devices and procfs ----

func TestUploadRefusesADeviceThatReportsSizeZero(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no /dev/zero")
	}
	rig := quietRig(t)
	remote := filepath.Join(t.TempDir(), "app.conf")
	if err := os.WriteFile(remote, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.app.UploadFile("loopback", "/dev/zero", remote, FileTransferOptions{}, nil); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("upload of /dev/zero: %v", err)
	}
	if got, _ := os.ReadFile(remote); string(got) != "keep me" {
		t.Fatalf("remote file now %q", got)
	}
}

func TestUploadRefusesAProcFileThatReportsSizeZero(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("procfs")
	}
	rig := quietRig(t)
	remote := filepath.Join(t.TempDir(), "status")
	if err := os.WriteFile(remote, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.app.UploadFile("loopback", "/proc/self/status", remote, FileTransferOptions{}, nil); err == nil {
		t.Fatal("upload of a /proc file succeeded")
	}
	if got, _ := os.ReadFile(remote); string(got) != "keep me" {
		t.Fatalf("remote file now %q", got)
	}
}

// overlongReader is a regular-file stand-in that has data past its size.
type overlongReader struct{}

func (overlongReader) ReadAt(p []byte, _ int64) (int, error) { return copy(p, "x"), nil }

func TestRequireSourceEnd(t *testing.T) {
	t.Parallel()
	if err := requireSourceEnd(overlongReader{}, "/proc/x", 0); err == nil {
		t.Fatal("a source with data past its size passed")
	}
	if err := requireSourceEnd(bytes.NewReader(nil), "empty", 0); err != nil {
		t.Fatalf("an empty file: %v", err)
	}
}

// ---- FND-0260: a source that shrinks mid-upload ----

func TestChunkedUploadRefusesAShrunkFile(t *testing.T) {
	t.Parallel()
	f, info := openForUpload(t, bytes.Repeat([]byte("a"), 100<<10), 0o600)
	var sends atomic.Int32
	u := &upload{lf: f, info: info, conn: &transferConn{send: func(int, proto.Envelope) (proto.Envelope, error) {
		sends.Add(1)
		return proto.Envelope{Payload: proto.FileWriteResult{}}, nil
	}}}
	buf, release := getChunkBuf(200 << 10)
	defer release()
	var digest string
	err := u.sendChunk(0, "/remote/x", "id", chunkSpec{offset: 0, length: 200 << 10}, buf, &digest)
	if err == nil || !strings.Contains(err.Error(), "changed while uploading") {
		t.Fatalf("sendChunk of a shrunk file = %v", err)
	}
	if sends.Load() != 0 {
		t.Fatal("a short chunk was sent")
	}
}

func TestWholeFileHashRefusesAShrunkFile(t *testing.T) {
	t.Parallel()
	f, _ := openForUpload(t, bytes.Repeat([]byte("a"), 100<<10), 0o600)
	job := startWholeFileHash(f, 200<<10)
	if _, err := job.Wait(); err == nil {
		t.Fatal("hashed fewer bytes than planned without an error")
	}
}

// ---- FND-0261: a remote file changed during a download ----

// rewritingAgent replaces the file once a later chunk is requested, as an
// atomic replace or an in-place rewrite would.
type rewritingAgent struct {
	agent.FileManager
	once    sync.Once
	atRead  int64
	replace func()
}

func (r *rewritingAgent) Read(ctx context.Context, p proto.FileReadPayload) (proto.FileReadResult, error) {
	if p.Offset == r.atRead {
		r.once.Do(r.replace)
	}
	return r.FileManager.Read(ctx, p)
}

func TestDownloadRefusesARemoteFileChangedMidway(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	remote := filepath.Join(t.TempDir(), "db.bin")
	old := randomBytes(t, 192<<10)
	if err := os.WriteFile(remote, old, 0o600); err != nil {
		t.Fatal(err)
	}
	rig.fileMgr.FileManager = &rewritingAgent{FileManager: agent.NewFileManager(), atRead: 128 << 10, replace: func() {
		if err := os.WriteFile(remote, randomBytes(t, len(old)), 0o600); err != nil {
			t.Error(err)
		}
		later := time.Now().Add(time.Hour)
		_ = os.Chtimes(remote, later, later)
	}}
	localDir := t.TempDir()
	local := filepath.Join(localDir, "db.bin")
	_, err := rig.app.DownloadFile("loopback", remote, local, FileTransferOptions{Parallel: 1, ChunkSize: 64 << 10}, nil)
	if !errors.Is(err, errRemoteChangedDuringDownload) {
		t.Fatalf("download of a file replaced midway = %v", err)
	}
	if _, err := os.Stat(local); !os.IsNotExist(err) {
		t.Fatalf("a mixed copy was installed (stat err %v)", err)
	}
	assertNoTempFiles(t, localDir)
}

// The same with a file of the same size and modification time, as
// `cp -p` or rsync leave it.
func TestDownloadNoticesAReplacementWithTheSameTime(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the agent has no file version there")
	}
	rig := quietRig(t)
	dir := t.TempDir()
	remote := filepath.Join(dir, "db.bin")
	if err := os.WriteFile(remote, randomBytes(t, 192<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(remote, when, when); err != nil {
		t.Fatal(err)
	}
	rig.fileMgr.FileManager = &rewritingAgent{FileManager: agent.NewFileManager(), atRead: 128 << 10, replace: func() {
		next := filepath.Join(dir, "next")
		if err := errors.Join(os.WriteFile(next, randomBytes(t, 192<<10), 0o600), os.Chtimes(next, when, when), os.Rename(next, remote)); err != nil {
			t.Error(err)
		}
	}}
	local := filepath.Join(t.TempDir(), "db.bin")
	if _, err := rig.app.DownloadFile("loopback", remote, local, FileTransferOptions{Parallel: 1, ChunkSize: 64 << 10}, nil); !errors.Is(err, errRemoteChangedDuringDownload) {
		t.Fatalf("download of a file replaced midway = %v", err)
	}
	if _, err := os.Stat(local); !os.IsNotExist(err) {
		t.Fatalf("a mixed copy was installed (stat err %v)", err)
	}
}

// ---- FND-0264 / FND-0404: modes ----

func TestDownloadFiltersTheRemoteModeThroughTheUmask(t *testing.T) {
	// Not parallel: pins localUmask.
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	saved := localUmask
	t.Cleanup(func() { localUmask = saved })
	rig := quietRig(t)
	for _, tc := range []struct {
		umask, remote, want os.FileMode
	}{
		{0o027, 0o666, 0o640},
		{0o022, 0o777, 0o755},
		{0o002, 0o666, 0o644}, // group/other write is never added
		{0o022, 0o600, 0o600},
	} {
		localUmask = func() os.FileMode { return tc.umask }
		remote := filepath.Join(t.TempDir(), "f.bin")
		if err := os.WriteFile(remote, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(remote, tc.remote); err != nil {
			t.Fatal(err)
		}
		local := filepath.Join(t.TempDir(), "f.bin")
		if _, err := rig.app.DownloadFile("loopback", remote, local, FileTransferOptions{}, nil); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(local)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != tc.want {
			t.Errorf("umask %o, remote %o: local mode %o, want %o", tc.umask, tc.remote, st.Mode().Perm(), tc.want)
		}
	} // Staging for an archive keeps the members' real modes.
	localUmask = func() os.FileMode { return 0o077 }
	remote := filepath.Join(t.TempDir(), "member.sh")
	if err := os.WriteFile(remote, []byte("#!/bin/sh"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(remote, 0o775); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(t.TempDir(), "member.sh")
	if _, err := rig.app.DownloadFile("loopback", remote, staged, FileTransferOptions{keepRemoteMode: true}, nil); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(staged); err != nil || st.Mode().Perm() != 0o775 {
		t.Fatalf("keepRemoteMode: %v, %v", st, err)
	}
}

func TestReadProcessUmaskMatchesTheProcess(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no umask")
	}
	dir := t.TempDir()
	f, err := os.OpenFile(filepath.Join(dir, "p"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o777)
	if err != nil {
		t.Fatal(err)
	}
	st, err := f.Stat()
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := readProcessUmask(), 0o777&^st.Mode().Perm(); got != want {
		t.Fatalf("readProcessUmask = %o, want %o", got, want)
	}
}

func TestRelayCopyNeverAddsGroupOrOtherWrite(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	rig := quietRig(t)
	addSecondServer(t, rig)
	for name, size := range map[string]int{"put": 1000, "chunked": 300 << 10} {
		src := filepath.Join(t.TempDir(), name+".src")
		if err := os.WriteFile(src, randomBytes(t, size), 0o600); err != nil {
			t.Fatal(err)
		}
		// What every writable file on a Windows source reports.
		if err := os.Chmod(src, 0o666); err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(t.TempDir(), name+".dst")
		if _, err := rig.app.CopyFile("loopback", src, "loopback2", dst, FileTransferOptions{ChunkSize: 64 << 10}, nil); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		st, err := os.Stat(dst)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o644 {
			t.Errorf("%s: copied file mode %o, want 644", name, st.Mode().Perm())
		}
	}
}

// ---- file.list paging ----

// pagingAgent serves small pages and records the limits it was asked for.
type pagingAgent struct {
	agent.FileManager
	mu     sync.Mutex
	limits []int
}

func (p *pagingAgent) List(ctx context.Context, req proto.FileListPayload) (proto.FileListResult, error) {
	p.mu.Lock()
	p.limits = append(p.limits, req.Limit)
	p.mu.Unlock()
	if req.Limit > 3 {
		req.Limit = 3
	}
	return p.FileManager.List(ctx, req)
}

func TestListRemoteDirPagesAndKeepsTheUnpagedOrder(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	pa := &pagingAgent{FileManager: agent.NewFileManager()}
	rig.fileMgr.FileManager = pa
	dir := t.TempDir()
	for _, n := range []string{"b.txt", "A.txt", "c.txt", ".hidden", "Zed.txt", "a2.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"sub", "Dir"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	res, err := rig.app.ListRemoteDirHidden("loopback", dir, true)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range res.Entries {
		names = append(names, e.Name)
	}
	want := []string{"Dir", "sub", ".hidden", "A.txt", "a2.txt", "b.txt", "c.txt", "Zed.txt"}
	if !slices.Equal(names, want) {
		t.Fatalf("listing %q, want %q", names, want)
	}
	pa.mu.Lock()
	defer pa.mu.Unlock()
	if len(pa.limits) < 3 || pa.limits[0] <= 0 {
		t.Fatalf("requests asked for limits %v; want paged requests", pa.limits)
	}
}

// ---- cancellation ----

func TestDownloadFileContextStopsBetweenChunks(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	remote := filepath.Join(t.TempDir(), "big.bin")
	if err := os.WriteFile(remote, randomBytes(t, 512<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	rig.fileMgr.FileManager = &rewritingAgent{FileManager: agent.NewFileManager(), atRead: 64 << 10, replace: cancel}
	local := filepath.Join(t.TempDir(), "big.bin")
	_, err := rig.app.DownloadFileContext(ctx, "loopback", remote, local, FileTransferOptions{Parallel: 1, ChunkSize: 64 << 10}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled download = %v", err)
	}
	if reads := rig.fileMgr.callCount("read"); reads >= 8 {
		t.Fatalf("a cancelled download still read %d chunks", reads)
	}
	if _, err := os.Stat(local); !os.IsNotExist(err) {
		t.Fatal("a cancelled download installed the file")
	}
}

var _ io.ReaderAt = overlongReader{}

// breakableConn swallows the first write after it is broken and then drops
// the connection, as a pooled connection whose NAT mapping or peer vanished
// does: the request looks sent and the reply never comes.
type breakableConn struct {
	net.Conn
	broken atomic.Bool
	once   sync.Once
}

func (c *breakableConn) Write(p []byte) (int, error) {
	if c.broken.Load() {
		c.once.Do(func() { _ = c.Conn.Close() })
		return len(p), nil
	}
	return c.Conn.Write(p)
}

// A put is the first request of a small upload, and it must not be sent twice,
// so a pooled connection that went quiet is probed before it is trusted with
// one; a dead one is replaced and the put still succeeds.
func TestUploadProbesAQuietPooledConnectionBeforeAPut(t *testing.T) {
	// Not parallel: pins pooledProbeAfter.
	saved := pooledProbeAfter
	pooledProbeAfter = -1 // every pooled connection counts as quiet
	t.Cleanup(func() { pooledProbeAfter = saved })
	rig := quietRig(t)
	dial := rig.app.NetworkDialContext
	var mu sync.Mutex
	var conns []*breakableConn
	rig.app.NetworkDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		bc := &breakableConn{Conn: c}
		mu.Lock()
		conns = append(conns, bc)
		mu.Unlock()
		return bc, nil
	}
	dir := t.TempDir()
	if _, err := rig.app.ListRemoteDir("loopback", dir); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	for _, c := range conns {
		c.broken.Store(true)
	}
	mu.Unlock()
	data := randomBytes(t, 1000)
	src := filepath.Join(t.TempDir(), "small.bin")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(dir, "small.bin")
	if _, err := rig.app.UploadFile("loopback", src, remote, FileTransferOptions{}, nil); err != nil {
		t.Fatalf("upload over a silently dead pooled connection: %v", err)
	}
	if got, _ := os.ReadFile(remote); !bytes.Equal(got, data) {
		t.Fatal("content differs")
	}
}
