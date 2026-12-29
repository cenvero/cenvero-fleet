// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/fsx"
	"golang.org/x/crypto/ssh"
)

// KeysPath is the folder with the controller's keys.
func KeysPath(configDir string) string { return filepath.Join(configDir, "keys") }

// KeyRotationSkippedPath is the list of the servers that still accept only a key
// from before.
func KeyRotationSkippedPath(configDir string) string { return retiredKeyServersPath(configDir) }

// Roles of a controller key.
const (
	// KeyRoleSignIn: fleet signs in to its servers with it.
	KeyRoleSignIn = "sign-in"
	// KeyRoleIdentity: servers that connect to fleet recognise it by this one.
	KeyRoleIdentity = "identity"
)

// ControllerKey describes a key of the controller, never the key itself.
type ControllerKey struct {
	Algorithm   string    `json:"algorithm"`
	PostQuantum bool      `json:"post_quantum"`
	Fingerprint string    `json:"fingerprint"`
	Role        string    `json:"role"`
	Since       time.Time `json:"since,omitzero"`
	// Current is false for one that only servers still need which have not got
	// the new one.
	Current bool `json:"current"`
}

// What a server accepts.
const (
	KeyHolderCurrent = "current"
	KeyHolderOld     = "old"    // only the key from before
	KeyHolderMoving  = "moving" // the move to a new kind of key is under way
	KeyHolderOwn     = "own"    // a key of its own, which fleet does not change
)

// KeyHolder says which key a server accepts.
type KeyHolder struct {
	Server string `json:"server"`
	State  string `json:"state"`
}

// algorithmOfKeyFile is the algorithm of the key in a file of that name.
func algorithmOfKeyFile(name string) fleetcrypto.Algorithm {
	switch name {
	case fleetcrypto.KeyFileMLDSA44Ed25519:
		return fleetcrypto.AlgorithmMLDSA44Ed25519
	case fleetcrypto.KeyFileRSA4096:
		return fleetcrypto.AlgorithmRSA4096
	}
	return fleetcrypto.AlgorithmEd25519
}

// describeKey reads the public half of the key at path.
func describeKey(path, role string, current bool) (ControllerKey, bool) {
	algorithm := algorithmOfKeyFile(filepath.Base(path))
	key := ControllerKey{Algorithm: string(algorithm), PostQuantum: algorithm.PostQuantum(), Role: role, Current: current}
	data, err := fsx.ReadFile(path + ".pub") // a key file of fleet's own
	if err != nil {
		return key, false
	}
	public, _, _, _, err := ssh.ParseAuthorizedKey(bytes.TrimSpace(data))
	if err != nil {
		return key, false
	}
	key.Fingerprint = ssh.FingerprintSHA256(public)
	if info, err := os.Stat(path + ".pub"); err == nil {
		key.Since = info.ModTime().UTC()
	}
	return key, true
}

// ControllerKeys says which keys the controller has and which of them each
// server accepts, as far as is on record. It asks no server.
func (a *App) ControllerKeys() ([]ControllerKey, []KeyHolder, error) {
	cfg, err := LoadConfigShared(ConfigPath(a.ConfigDir))
	if err != nil {
		return nil, nil, err
	}
	servers, err := a.ListServers()
	if err != nil {
		return nil, nil, err
	}
	retired, err := loadRetiredKeyServers(a.ConfigDir)
	if err != nil {
		return nil, nil, err
	}
	cc, dir := cfg.Crypto, filepath.Join(a.ConfigDir, "keys")
	keys := []ControllerKey{}
	add := func(path, role string, current bool) {
		key, ok := describeKey(path, role, current)
		if ok && !slices.ContainsFunc(keys, func(k ControllerKey) bool { return k.Fingerprint == key.Fingerprint }) {
			keys = append(keys, key)
		}
	}
	direct, reverse, own, conflicts := rotationTargets(a.ConfigDir, cc, cfg.DefaultMode, servers)
	add(filepath.Join(dir, filepath.Base(cc.PrimaryKey)), KeyRoleSignIn, true)
	if len(reverse) > 0 {
		add(filepath.Join(dir, filepath.Base(cc.hostKeyName())), KeyRoleIdentity, true)
	}
	if KeyMigrationInProgress(cc) {
		add(filepath.Join(dir, filepath.Base(cc.PreviousPrimaryKey)), KeyRoleSignIn, false)
	}
	for _, r := range retired {
		add(filepath.Join(dir, "rotations", r.Snapshot, r.PrimaryKey), KeyRoleSignIn, false)
	}

	holders := make([]KeyHolder, 0, len(servers))
	for _, server := range servers {
		h := KeyHolder{Server: server.Name, State: KeyHolderCurrent}
		isDirect := slices.ContainsFunc(direct, func(s ServerRecord) bool { return s.Name == server.Name })
		switch {
		case slices.ContainsFunc(retired, func(r retiredKeyServer) bool { return r.Server == server.Name }):
			h.State = KeyHolderOld
		case slices.Contains(own, server.Name), slices.ContainsFunc(conflicts, func(c string) bool { return strings.HasPrefix(c, "server "+server.Name+" ") }):
			h.State = KeyHolderOwn
		case isDirect && KeyMigrationInProgress(cc):
			h.State = KeyHolderMoving
		}
		holders = append(holders, h)
	}
	return keys, holders, nil
}
