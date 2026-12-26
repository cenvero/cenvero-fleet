// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package appsock is the Unix domain socket on which the fleet daemon serves
// the local API of the Mac and Windows apps: where it is, who may connect to
// it, and how a client finds it. It is a socket on Windows as well (Windows 10
// and later).
//
// The socket is the authentication. On Unix every connection's peer must be
// the user the daemon runs as; on Windows the socket lies in a folder whose
// access list admits only that user, SYSTEM and the administrators, which
// Windows checks when a program connects. A *Conn therefore stands for a peer
// that may act with the daemon's authority, and only Listener.Accept makes one.
package appsock

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
)

// maxPathBytes is the longest socket path used. macOS has room for 104 bytes
// with the closing NUL, Linux and Windows for 108.
const maxPathBytes = 103

// fallbackFolder is the private folder that holds the socket when the config
// directory cannot. It is no config directory's name, so its access list is
// ours alone to set.
const fallbackFolder = "cenvero-fleet-app"

// Info is what a daemon records about its endpoint for `fleet app connect`
// (data/app.json).
type Info struct {
	PID       int       `json:"pid"`
	Socket    string    `json:"socket,omitempty"`
	Version   string    `json:"version"`
	StartedAt time.Time `json:"started_at"`
	// Error is why the daemon does not serve the endpoint.
	Error string `json:"error,omitempty"`
}

// InfoPath is the file Info is recorded in.
func InfoPath(configDir string) string { return filepath.Join(configDir, "data", "app.json") }

// ReadInfo returns what the config directory's daemon recorded last. The
// caller compares PID with the daemon that runs now.
func ReadInfo(configDir string) (Info, error) {
	var info Info
	data, err := os.ReadFile(InfoPath(configDir)) // #nosec G304 -- fixed file inside the controller's own config dir
	if err != nil {
		return info, err
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return Info{}, fmt.Errorf("read %s: %w", InfoPath(configDir), err)
	}
	return info, nil
}

// WriteInfo records info, replacing what was there.
func WriteInfo(configDir string, info Info) error {
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	path := InfoPath(configDir)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".app-info-*") // created 0600
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	_, err = tmp.Write(append(data, '\n'))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = fsx.Replace(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// Cleanup removes the endpoint files of a daemon that is gone and could not do
// so itself (Windows ends it without a warning). The caller makes sure that no
// daemon runs.
func Cleanup(configDir string) {
	info, err := ReadInfo(configDir)
	if err == nil && info.Socket != "" {
		_ = removeSocket(info.Socket)
	}
	_ = os.Remove(InfoPath(configDir))
}

// folder is one place the socket can be in.
type folder struct {
	dir  string
	name string
	// ours says that the folder holds nothing but sockets, so its access can
	// be narrowed.
	ours bool
}

// folders lists where the socket of configDir's daemon can be, best first.
func folders(configDir string) []folder {
	out := []folder{primaryFolder(configDir)}
	sum := sha256.Sum256([]byte(filepath.Clean(configDir)))
	name := hex.EncodeToString(sum[:8]) + ".sock"
	if cache, err := os.UserCacheDir(); err == nil && filepath.IsAbs(cache) {
		out = append(out, folder{dir: filepath.Join(cache, fallbackFolder), name: name, ours: true})
	}
	temps := []string{os.TempDir()}
	if runtime.GOOS != "windows" {
		temps = append(temps, "/tmp")
	}
	for _, temp := range temps {
		// Other users have the same temporary folder on many systems.
		out = append(out, folder{dir: filepath.Join(temp, fmt.Sprintf("%s-%s", fallbackFolder, userTag())), name: name, ours: true})
	}
	return out
}

// Listener accepts the connections of the local user (see the package
// documentation).
type Listener struct {
	l    *net.UnixListener
	path string
	file os.FileInfo
	// check refuses a connection whose peer may not use the endpoint.
	check func(*net.UnixConn) error
	// refused counts the connections turned away; the first is logged.
	refused atomic.Uint64
}

// Conn is a connection from a peer that Listener.Accept let in.
type Conn struct{ *net.UnixConn }

// Listen opens the endpoint of configDir's daemon: data/app.sock, or a private
// folder of the user where the path is too long or the disk cannot hold a
// socket. Only the daemon that holds the config directory's lock calls it, so
// a socket file that nobody answers on is a dead daemon's and is replaced.
func Listen(configDir string) (*Listener, error) {
	return listenIn(folders(configDir))
}

func listenIn(places []folder) (*Listener, error) {
	var errs []error
	for _, place := range places {
		l, err := listenAt(place)
		if err == nil {
			return l, nil
		}
		if errors.Is(err, errInUse) {
			return nil, err // another place would only hide that
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

var errInUse = errors.New("another process already serves the socket")

func listenAt(place folder) (*Listener, error) {
	path := filepath.Join(place.dir, place.name)
	if len(path) > maxPathBytes {
		return nil, fmt.Errorf("%s: a socket's path can have %d bytes, and this one has %d", path, maxPathBytes, len(path))
	}
	if err := prepareFolder(place); err != nil {
		return nil, err
	}
	if conn, err := net.DialTimeout("unix", path, time.Second); err == nil {
		_ = conn.Close()
		return nil, fmt.Errorf("%w: %s", errInUse, path)
	}
	if err := removeSocket(path); err != nil {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	// Close removes the file itself, and only if it is still this one.
	l.SetUnlinkOnClose(false)
	if err := restrictSocket(path); err != nil {
		_ = l.Close()
		_ = removeSocket(path)
		return nil, err
	}
	file, err := os.Lstat(path)
	if err != nil {
		_ = l.Close()
		return nil, err
	}
	fsx.PinIdentity(file)
	return &Listener{l: l, path: path, file: file, check: checkPeer}, nil
}

// removeSocket removes a socket file. Anything else under that name is not
// fleet's and stays.
func removeSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket", path)
	}
	return os.Remove(path)
}

// Accept waits for the next connection from a peer that may use the endpoint;
// others are closed at once.
func (l *Listener) Accept() (net.Conn, error) {
	for {
		conn, err := l.l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		if err := l.check(conn); err != nil {
			_ = conn.Close()
			if l.refused.Add(1) == 1 {
				log.Printf("app endpoint: refused a connection: %v", err)
			}
			continue
		}
		return &Conn{conn}, nil
	}
}

// Path is where the socket is.
func (l *Listener) Path() string { return l.path }

// Addr implements net.Listener.
func (l *Listener) Addr() net.Addr { return l.l.Addr() }

// InPlace reports whether the socket file is still the one this listener made.
// A cleaner of old files may have removed it; nobody can connect then.
func (l *Listener) InPlace() bool {
	now, err := os.Lstat(l.path)
	// A file system may give a new file the number of one just removed.
	return err == nil && os.SameFile(now, l.file) && now.ModTime().Equal(l.file.ModTime())
}

// Close stops accepting and removes the socket file. Connections stay open.
func (l *Listener) Close() error {
	mine := l.InPlace()
	err := l.l.Close()
	if mine {
		_ = os.Remove(l.path)
	}
	return err
}

// Dial connects to the endpoint at path. The process that answers must be the
// caller's own user, as in the other direction.
func Dial(ctx context.Context, path string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if err := checkPeer(conn.(*net.UnixConn)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// Client returns an HTTP client for the endpoint at path. The host of the URLs
// it is given does not matter.
func Client(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return Dial(ctx, path) },
		DisableKeepAlives: true,
	}}
}
