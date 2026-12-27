// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
)

// Servers that Fleet cannot reach, because they are behind a firewall, connect to
// it. The first time they show a code that is good once.

// Enrollment is what a new server needs. Code is nowhere else in words.
type Enrollment struct {
	Server      string
	Code        string
	Until       time.Time
	Fingerprint string
	Controller  string
	// Script installs the agent on a Linux server, and asks for the code. Without
	// one, NoScript says why.
	Script   string
	NoScript string
}

var (
	// ErrNotReverse: Fleet connects to this server, not the other way round.
	ErrNotReverse = errors.New("there is a server of this name already, and Fleet connects to it")
	// ErrNotListening: only this computer can connect to Fleet.
	ErrNotListening = errors.New("other computers cannot connect to Fleet yet, as it listens on this computer only")
	// ErrNoEnrollment: nothing is waited for.
	ErrNoEnrollment = errors.New("no server of this name is waited for")
)

// ListenPort returns the port at which servers connect. ok is false when only
// this computer can.
func (a *App) ListenPort() (port int, ok bool) {
	host, text, err := net.SplitHostPort(a.Config.Runtime.ListenAddress)
	if err != nil {
		return 0, false
	}
	port, err = strconv.Atoi(text)
	if err != nil {
		return 0, false
	}
	if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); host == "localhost" || err == nil && addr.WithZone("").Unmap().IsLoopback() {
		return port, false
	}
	return port, true
}

// ReachableAddresses are those at which other computers may reach this one.
func ReachableAddresses() []string {
	addresses, _ := net.InterfaceAddrs()
	var out, v6 []string
	for _, a := range addresses {
		ip, ok := a.(*net.IPNet)
		if !ok || !ip.IP.IsGlobalUnicast() {
			continue
		}
		if ip.IP.To4() != nil {
			out = append(out, ip.IP.String())
		} else {
			v6 = append(v6, ip.IP.String())
		}
	}
	return append(out, v6...)
}

// controllerAddress completes the address at which a server finds Fleet.
func (a *App) controllerAddress(given string) (string, error) {
	port, listening := a.ListenPort()
	if !listening {
		return "", ErrNotListening
	}
	if given = strings.TrimSpace(given); given == "" {
		if own := defaultControllerBootstrapAddress(a.Config.Runtime.ListenAddress); own != "" {
			return own, nil
		}
		addresses := ReachableAddresses()
		if len(addresses) == 0 {
			return "", errors.New("say at which address other computers find this one")
		}
		given = addresses[0]
	}
	host, text, err := net.SplitHostPort(given)
	if err != nil {
		host, text = strings.Trim(given, "[]"), strconv.Itoa(port)
	}
	if n, err := strconv.Atoi(text); err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("%q is not an address", given)
	}
	if err := validateServerAddress(host); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, text), nil
}

// StartEnroll expects a server: it gets a code, which replaces one from before.
func (a *App) StartEnroll(ctx context.Context, name, controller string, ttl time.Duration) (Enrollment, error) {
	address, err := a.controllerAddress(controller)
	if err != nil {
		return Enrollment{}, err
	}
	// First what can fail, so that no code is made that nobody sees.
	fingerprint, err := a.ControllerHostKeyFingerprint()
	if err != nil {
		return Enrollment{}, err
	}
	secret, err := GenerateEnrollSecretTTL(ttl)
	if err != nil {
		return Enrollment{}, err
	}
	if err := validateSafeName(name); err != nil {
		return Enrollment{}, fmt.Errorf("invalid server name: %w", err)
	}
	record, err := a.readServerRecord(name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// Its address is not needed: it is the one that connects.
		record = ServerRecord{Name: name, Address: name, Mode: transport.ModeReverse, EnrollSecret: secret}
		if validateServerAddress(name) != nil {
			record.Address = "reverse"
		}
		err = a.AddServer(record)
	case err != nil:
	case record.Mode != transport.ModeReverse:
		err = ErrNotReverse
	default:
		err = a.UpdateServer(name, func(s *ServerRecord) error { s.EnrollSecret = secret; return nil })
	}
	if err != nil {
		return Enrollment{}, err
	}
	out := Enrollment{Server: name, Code: secret, Fingerprint: fingerprint, Controller: address}
	out.Until, _ = EnrollSecretExpiry(secret)
	out.Until = out.Until.UTC()
	_ = a.Audit("server.enroll_token", name, "expires "+out.Until.Format(time.RFC3339))
	if out.Script, err = a.enrollScript(ctx, record, address, fingerprint); err != nil {
		out.NoScript = err.Error()
	}
	return out, nil
}

// EnrollState is how far a server is that connects to Fleet.
type EnrollState struct {
	Server string
	// Until is when its code ends; zero without one that waits.
	Until time.Time
	// Arrived is when it connected the first time.
	Arrived time.Time
}

// EnrollStates lists the servers that connect to Fleet and have a code that waits
// or have arrived since.
func (a *App) EnrollStates(since time.Time) ([]EnrollState, error) {
	servers, err := a.ListServers()
	if err != nil {
		return nil, err
	}
	out := []EnrollState{}
	for _, s := range servers {
		if s.Mode != transport.ModeReverse {
			continue
		}
		state := EnrollState{Server: s.Name, Until: s.EnrollSecretExpires}
		if s.EnrollSecret == "" {
			state.Until = time.Time{}
			if info, err := os.Stat(a.agentKeyPath(s.Name)); err == nil {
				state.Arrived = info.ModTime().UTC()
			}
			if !state.Arrived.After(since) {
				continue
			}
		} else if at, ok := EnrollSecretExpiry(s.EnrollSecret); ok {
			state.Until = at.UTC()
		}
		out = append(out, state)
	}
	return out, nil
}

// AgentArrived reports whether an agent of a server that connects to Fleet has done
// so once.
func (a *App) AgentArrived(server string) bool {
	_, err := os.Stat(a.agentKeyPath(server))
	return err == nil
}

func (a *App) agentKeyPath(server string) string {
	return filepath.Join(a.ConfigDir, "keys", "agents", server+".pub")
}

// CancelEnroll takes back a code that waits. A server that never connected is
// forgotten as well.
func (a *App) CancelEnroll(name string) error {
	record, err := a.GetServer(name)
	if err != nil || record.EnrollSecret == "" {
		return ErrNoEnrollment
	}
	if err := a.UpdateServer(name, func(s *ServerRecord) error { s.EnrollSecret = ""; return nil }); err != nil {
		return err
	}
	_ = a.Audit("server.enroll_cancel", name, "")
	if !a.AgentArrived(name) && record.Observed.LastSeen.IsZero() && !record.Agent.Managed {
		return a.RemoveServerWithOptions(name, RemoveOptions{Force: true})
	}
	return nil
}

// agentReleases returns the archives of the agent of this version, from the signed
// list of releases. A variable, so that tests need no network.
var agentReleases = func(ctx context.Context, a *App) ([]selectedAgentRelease, error) {
	if version.Version == "dev" {
		return nil, errors.New("this is a development build, for which there is no agent to download")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	manifest, err := update.Fetch(ctx, a.Config.ManifestURL)
	if err != nil {
		return nil, fmt.Errorf("the list of releases could not be read: %w", err)
	}
	var out []selectedAgentRelease
	for _, target := range agentLinuxTargets {
		if one, err := selectAgentRelease(version.Version, target, manifest); err == nil {
			out = append(out, one)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("there is no agent of version %s to download", version.Version)
	}
	return out, nil
}

var agentMachines = map[string]string{"amd64": "x86_64|amd64", "arm64": "aarch64|arm64", "armv7": "armv7l|armv7"}

// enrollScript is run by root on the new server. It downloads the agent, compares
// it with the sum from the signed list of releases, asks for the code, and
// installs the agent like `fleet server bootstrap` does. The code is in none of
// it.
func (a *App) enrollScript(ctx context.Context, server ServerRecord, controller, fingerprint string) (string, error) {
	releases, err := agentReleases(ctx, a)
	if err != nil {
		return "", err
	}
	token, err := randomBootstrapToken(rand.Reader)
	if err != nil {
		return "", err
	}
	cfg := resolvedBootstrapConfig{controllerAddress: controller, controllerFingerprint: fingerprint, serviceName: defaultServiceName}
	cfg.stageIn(remoteStagingDir(token))
	unit, err := buildAgentServiceUnit(server, cfg)
	if err != nil {
		return "", err
	}
	const end = "END_OF_FLEET_FILE"
	install := buildBootstrapScript(server, cfg, false)
	if strings.Contains(unit+install, end) {
		return "", errors.New("the script cannot be written for a server of this name")
	}
	lines := []string{
		"#!/bin/sh",
		"# Installs the agent of Cenvero Fleet and connects this server to " + controller,
		"set -eu",
		`if [ "$(id -u)" != 0 ]; then echo "Run this as root, or with sudo" >&2; exit 1; fi`,
		`if ! command -v systemctl >/dev/null 2>&1 || [ ! -d /run/systemd/system ]; then echo "This server does not run systemd, which the agent needs. Nothing was changed" >&2; exit 1; fi`,
		"STAGE=" + shellQuote(cfg.stagingDir),
		`case "$(uname -m)" in`,
	}
	for _, r := range releases {
		lines = append(lines, "  "+agentMachines[r.target.arch]+") URL="+shellQuote(r.info.URL)+" SUM="+shellQuote(strings.ToLower(r.info.SHA256))+" ;;")
	}
	lines = append(lines,
		`  *) echo "There is no agent for this kind of computer ($(uname -m)). Nothing was changed" >&2; exit 1 ;;`,
		"esac",
		`printf 'The code from Fleet: ' >&2`,
		`trap 'stty echo 2>/dev/null; exit 1' 1 2 15`,
		`if [ -t 0 ]; then stty -echo; fi`,
		`CODE=; read -r CODE || true`,
		`if [ -t 0 ]; then stty echo; echo >&2; fi`,
		`case "$CODE" in *[!0-9a-f.]*|"") echo "This is not a code from Fleet. Nothing was changed" >&2; exit 1 ;; esac`,
		"umask 077",
		`mkdir "$STAGE"`,
		`trap 'rm -rf "$STAGE"' 0`,
		`trap 'exit 1' 1 2 13 15`,
		`echo "Downloading the agent" >&2`,
		`if command -v curl >/dev/null 2>&1; then curl -fL --silent --show-error --retry 3 --proto '=https' -o "$STAGE/agent.tar.gz" "$URL"`,
		`elif command -v wget >/dev/null 2>&1; then wget -q -O "$STAGE/agent.tar.gz" "$URL"`,
		`else echo "There is neither curl nor wget here to download the agent with" >&2; exit 1; fi`,
		`if ! printf '%s  %s\n' "$SUM" "$STAGE/agent.tar.gz" | sha256sum -c - >/dev/null 2>&1; then echo "What was downloaded is not the agent of this release. Nothing was changed" >&2; exit 1; fi`,
		`tar -xzf "$STAGE/agent.tar.gz" -C "$STAGE"`,
		`AGENT=$(find "$STAGE" -type f -name fleet-agent | head -n 1)`,
		`mv "$AGENT" `+shellQuote(cfg.tempBinaryPath),
		"cat >"+shellQuote(cfg.tempUnitPath)+" <<'"+end+"'",
		strings.TrimSuffix(unit, "\n"),
		end,
		// A builtin of the shell, so the code is in no list of processes.
		`printf '%s\n' "$CODE" >`+shellQuote(cfg.tempEnrollTokenPath),
		"cat >"+shellQuote(cfg.tempScriptPath)+" <<'"+end+"'",
		strings.TrimSuffix(install, "\n"),
		end,
		"/bin/sh "+shellQuote(cfg.tempScriptPath)+" >&2",
		// The agent deletes the file with the code once Fleet has let it in.
		"for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do",
		"  if [ ! -e "+shellQuote(cfg.enrollTokenPath)+" ]; then echo \"This server is connected to Fleet\" >&2; exit 0; fi",
		"  sleep 2",
		"done",
		`echo "The agent runs, but has not got through to `+controller+` yet. It goes on trying" >&2`,
		"",
	)
	return strings.Join(lines, "\n"), nil
}
