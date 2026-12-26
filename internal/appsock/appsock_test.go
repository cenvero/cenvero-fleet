// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appsock

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/testutil"

	"github.com/cenvero/fleet/internal/fsx"
)

func TestMain(m *testing.M) {
	_, cleanup, err := testutil.IsolateUserEnvironment()
	if err != nil {
		fmt.Fprintln(os.Stderr, "isolate the test environment:", err)
		os.Exit(1)
	}
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// shortDir is a config directory whose path leaves room for a socket.
// t.TempDir() does not on macOS and Windows.
func shortDir(t *testing.T) string {
	t.Helper()
	base := ""
	if runtime.GOOS != "windows" {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "fa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func listen(t *testing.T, configDir string) *Listener {
	t.Helper()
	l, err := Listen(configDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func dial(t *testing.T, path string) net.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, err := Dial(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestListenerCarriesTheUsersConnection(t *testing.T) {
	t.Parallel()
	dir := shortDir(t)
	l := listen(t, dir)
	place := primaryFolder(dir)
	if want := filepath.Join(place.dir, place.name); l.Path() != want {
		t.Fatalf("socket at %s, want %s", l.Path(), want)
	}
	info, err := os.Lstat(l.Path())
	if err != nil || info.Mode()&os.ModeSocket == 0 || !testutil.PermIs(info, 0o600) {
		t.Fatalf("socket file: %v, %v", info, err)
	}
	client := dial(t, l.Path())
	server, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if _, ok := server.(*Conn); !ok {
		t.Fatalf("Accept returned a %T", server)
	}
	if _, err := io.WriteString(client, "hello\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(server).ReadString('\n'); err != nil || line != "hello\n" {
		t.Fatalf("read %q, %v", line, err)
	}
	if !l.InPlace() {
		t.Error("InPlace = false for a socket nobody touched")
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(l.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the socket file is still there after Close: %v", err)
	}
}

func TestClientSpeaksHTTPOverTheSocket(t *testing.T) {
	t.Parallel()
	l := listen(t, shortDir(t))
	server := &http.Server{ReadHeaderTimeout: time.Minute, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "path "+r.URL.Path)
	})}
	go func() { _ = server.Serve(l) }()
	defer server.Close()
	resp, err := Client(l.Path()).Get("http://fleet/api/app/hello")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, _ := io.ReadAll(resp.Body); string(body) != "path /api/app/hello" {
		t.Fatalf("answer %q", body)
	}
}

func TestASocketLeftByADeadDaemonIsReplaced(t *testing.T) {
	t.Parallel()
	dir := shortDir(t)
	dead := listen(t, dir)
	path := dead.Path()
	if err := dead.l.Close(); err != nil { // the file stays, as after a crash
		t.Fatal(err)
	}
	// It crashed a while ago. (Windows cannot set the time of a socket, and
	// does not use the number of a file again that soon.)
	if err := os.Chtimes(path, time.Time{}, time.Now().Add(-time.Hour)); err != nil && runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	var err error
	if dead.file, err = os.Lstat(path); err != nil {
		t.Fatalf("no file left to replace: %v", err)
	}
	fsx.PinIdentity(dead.file)
	next := listen(t, dir)
	if next.Path() != path {
		t.Fatalf("the new socket is at %s, want %s", next.Path(), path)
	}
	dial(t, path)
	if dead.InPlace() {
		t.Error("the dead daemon's listener takes the new socket for its own")
	}
}

func TestASocketInUseIsLeftAlone(t *testing.T) {
	t.Parallel()
	dir := shortDir(t)
	first := listen(t, dir)
	if l, err := Listen(dir); !errors.Is(err, errInUse) {
		if err == nil {
			_ = l.Close()
		}
		t.Fatalf("a second listener: %v", err)
	}
	dial(t, first.Path())
}

func TestAFileInTheSocketsPlaceIsKept(t *testing.T) {
	t.Parallel()
	dir := shortDir(t)
	place := primaryFolder(dir)
	if err := os.MkdirAll(place.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(place.dir, place.name)
	if err := os.WriteFile(path, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, err := listenAt(place); err == nil {
		_ = l.Close()
		t.Fatal("listened over a file that is no socket")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "mine" {
		t.Fatalf("the file now holds %q, %v", data, err)
	}
}

func TestADeepConfigDirUsesAPrivateFolder(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(shortDir(t), strings.Repeat("deep", 30))
	home := shortDir(t)
	places := append([]folder{primaryFolder(dir)}, folder{dir: filepath.Join(home, fallbackFolder), name: "x.sock", ours: true})
	l, err := listenIn(places)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if !strings.HasPrefix(l.Path(), home) || len(l.Path()) > maxPathBytes {
		t.Fatalf("socket at %s", l.Path())
	}
	info, err := os.Stat(filepath.Dir(l.Path()))
	if err != nil || !testutil.PermIs(info, 0o700) {
		t.Fatalf("its folder: %v, %v", info, err)
	}
	dial(t, l.Path())
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the config directory was created: %v", err)
	}
}

func TestFoldersOfTwoControllersDiffer(t *testing.T) {
	t.Parallel()
	a, b := folders(filepath.Join(t.TempDir(), "a")), folders(filepath.Join(t.TempDir(), "b"))
	for i := range a {
		if filepath.Join(a[i].dir, a[i].name) == filepath.Join(b[i].dir, b[i].name) {
			t.Errorf("both would use %s", filepath.Join(a[i].dir, a[i].name))
		}
	}
}

func TestStrangersAreTurnedAway(t *testing.T) {
	t.Parallel()
	l := listen(t, shortDir(t))
	first := true
	l.check = func(*net.UnixConn) error {
		if first {
			first = false
			return errors.New("a stranger")
		}
		return nil
	}
	stranger, friend := dial(t, l.Path()), dial(t, l.Path())
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = stranger.SetReadDeadline(time.Now().Add(10 * time.Second))
	if n, err := stranger.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the stranger's connection is open: %d, %v", n, err)
	}
	if _, err := io.WriteString(friend, "x"); err != nil {
		t.Fatal(err)
	}
	if n, err := conn.Read(make([]byte, 1)); n != 1 {
		t.Fatalf("the accepted connection is not the friend's: %v", err)
	}
	if l.refused.Load() != 1 {
		t.Errorf("refused %d connections, want 1", l.refused.Load())
	}
}

func TestInPlaceNoticesARemovedSocket(t *testing.T) {
	t.Parallel()
	l := listen(t, shortDir(t))
	if err := os.Remove(l.Path()); err != nil {
		t.Fatal(err)
	}
	if l.InPlace() {
		t.Error("InPlace = true without a file")
	}
}

func TestInfoRoundTripAndCleanup(t *testing.T) {
	t.Parallel()
	dir := shortDir(t)
	l := listen(t, dir)
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	want := Info{PID: 4242, Socket: l.Path(), Version: "v3.0.0", StartedAt: time.Now().UTC().Truncate(time.Second)}
	if err := WriteInfo(dir, want); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadInfo(dir); err != nil || got != want {
		t.Fatalf("ReadInfo = %+v, %v; want %+v", got, err, want)
	}
	if info, err := os.Stat(InfoPath(dir)); err != nil || !testutil.PermIs(info, 0o600) {
		t.Fatalf("info file: %v, %v", info, err)
	}
	_ = l.l.Close()
	Cleanup(dir)
	for _, path := range []string{InfoPath(dir), l.Path()} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is left: %v", path, err)
		}
	}
}
