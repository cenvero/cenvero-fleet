// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package appsock

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

func primaryFolder(configDir string) folder {
	return folder{dir: filepath.Join(configDir, "data"), name: "app.sock"}
}

func userTag() string { return strconv.Itoa(os.Getuid()) }

// prepareFolder makes sure that the socket's folder exists and is the user's
// own.
func prepareFolder(place folder) error {
	if err := os.MkdirAll(place.dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(place.dir)
	if err != nil {
		return err
	}
	if !place.ours {
		return nil // data/ may be a link the user made to another disk
	}
	// In a shared temporary folder anyone can have made this first.
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(stat.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not a folder of this user", place.dir)
	}
	return os.Chmod(place.dir, 0o700) // #nosec G302 -- a folder needs the execute bit
}

// restrictSocket lets only the user connect. The peer check says the same for
// systems that ignore a socket's permission bits.
func restrictSocket(path string) error { return os.Chmod(path, 0o600) }

// checkPeer requires the process at the other end to run as this user.
func checkPeer(conn *net.UnixConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	uid, peerErr := -1, errors.New("the peer's user is not known")
	if err := raw.Control(func(fd uintptr) { uid, peerErr = peerUID(int(fd)) }); err != nil {
		return err
	}
	if peerErr != nil {
		return fmt.Errorf("look up the peer's user: %w", peerErr)
	}
	return requireUID(uid, os.Getuid())
}

func requireUID(peer, own int) error {
	if peer != own {
		return fmt.Errorf("it comes from user id %d, and only %d may use the endpoint", peer, own)
	}
	return nil
}
