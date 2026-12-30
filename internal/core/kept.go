// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import "path/filepath"

// What a daemon goes on with by itself when it starts, as it is on disk. The
// packages syncs and tunnels work with it; a restore pauses what somebody else may
// have put there.

// KeptSync is a folder that is kept the same as one of a server.
type KeptSync struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Server   string `json:"server"`
	Local    string `json:"local"`
	Remote   string `json:"remote"`
	From     string `json:"from"`
	NoDelete bool   `json:"no_delete,omitempty"`
	Paused   bool   `json:"paused,omitempty"`
}

// KeptSyncs is the file SyncsPath.
type KeptSyncs struct {
	Syncs []KeptSync `json:"syncs"`
}

// SyncsPath is the file with the syncs that go on after a restart.
func SyncsPath(configDir string) string { return filepath.Join(configDir, "data", "syncs.json") }

// KeptTunnel is a tunnel that is opened again.
type KeptTunnel struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Server    string `json:"server"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	LocalPort int    `json:"local_port"`
	Closed    bool   `json:"closed,omitempty"`
}

// KeptTunnels is the file TunnelsPath.
type KeptTunnels struct {
	Tunnels []KeptTunnel `json:"tunnels"`
}

// TunnelsPath is the file with the tunnels that are opened again.
func TunnelsPath(configDir string) string { return filepath.Join(configDir, "data", "tunnels.json") }
