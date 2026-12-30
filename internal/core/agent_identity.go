// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/cenvero/fleet/internal/transport"
	"golang.org/x/crypto/ssh"
)

// An agent that was just installed is known by its host key before anything
// connects to it: the install script prints the key, and it arrives over the SSH
// connection the agent was installed with, whose host key was checked. Without
// that, the first one to answer on the agent's port would be trusted.

// The lines around the key in the output of the install script.
const (
	agentKeyBegin = "fleet-agent-host-key-begin"
	agentKeyEnd   = "fleet-agent-host-key-end"
	// maxAgentKeyLine is well over an Ed25519 key in authorized_keys form.
	maxAgentKeyLine = 200
)

// agentKeyLines are the lines of the install script that print the key of the
// agent it has started. An agent from before the command prints nothing, which is
// no reason to undo the installation.
func agentKeyLines(sudo string) []string {
	return []string{
		"echo " + agentKeyBegin,
		sudo + `"$BIN_PATH" host-key --host-key "$STATE_DIR/ssh_host_ed25519_key" 2>/dev/null || true`,
		"echo " + agentKeyEnd,
	}
}

// reportedAgentKey reads the key from the output of the install script. It takes
// exactly what the agent prints and nothing that only looks like it.
func reportedAgentKey(output []byte) (ssh.PublicKey, error) {
	var between []string
	begun, ended := 0, 0
	for line := range strings.Lines(string(output)) {
		line = strings.TrimSuffix(line, "\n")
		switch {
		case line == agentKeyBegin:
			begun++
		case line == agentKeyEnd:
			ended++
		case begun > ended:
			between = append(between, line)
		}
	}
	switch {
	case begun == 0 && ended == 0, begun == 1 && ended == 1 && len(between) == 0:
		return nil, errors.New("the agent did not say which key it has; it is probably from an older release")
	case begun != 1 || ended != 1 || len(between) != 1 || len(between[0]) > maxAgentKeyLine:
		return nil, errors.New("what the installation printed is not the key of an agent")
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(between[0]))
	if err != nil || key.Type() != ssh.KeyAlgoED25519 || string(ssh.MarshalAuthorizedKey(key)) != between[0]+"\n" {
		return nil, errors.New("what the installation printed is not the key of an agent")
	}
	return key, nil
}

// agentIdentity follows one installation of a direct-mode agent.
type agentIdentity struct {
	app             *App
	server          ServerRecord
	port            int
	address         string // host:port, as the agent will be dialled
	output          []byte // of the install script
	knownBefore     bool   // a key was pinned for the address before
	loginKeyDecided bool   // the operator looked at a changed login key and took it
}

// expectAgent prepares req so that settle knows the key of the agent it installs.
func (a *App) expectAgent(req *BootstrapRequest, server ServerRecord, port int) *agentIdentity {
	id := &agentIdentity{app: a, server: server, port: port, address: net.JoinHostPort(server.Address, strconv.Itoa(port))}
	known, err := transport.HasKnownHost(a.Config.Crypto.KnownHostsPath, id.address)
	id.knownBefore = known || err != nil
	req.Output = func(output []byte) { id.output = output }
	if ask := req.HostKeyChangedPrompt; ask != nil {
		req.HostKeyChangedPrompt = func(host, oldFP, newFP string) bool {
			yes := ask(host, oldFP, newFP)
			id.loginKeyDecided = id.loginKeyDecided || yes && !a.HostKeyChangeUnseen
			return yes
		}
	}
	return id
}

// settle pins the key the installation reported, and returns its fingerprint, or
// "" when the agent's identity is not confirmed. App.InstallNote is told why.
//
// A key that was pinned before the installation stays, and the agent is then
// refused as any with a changed key is: a server that was set up anew looks no
// different from one that is not the server any more. The operator has decided that
// already when they looked at the server's own changed host key in the same
// command, and took it. A key that was pinned only while the installation ran, by
// the daemon that tried the server, was never decided by anybody and gives way.
func (id *agentIdentity) settle() string {
	a := id.app
	note := func(format string, args ...any) string {
		if a.InstallNote != nil {
			a.InstallNote(fmt.Sprintf(format, args...))
		}
		return ""
	}
	then := "Fleet trusts the first agent that answers at " + id.address
	if id.knownBefore {
		then = "Fleet compares it with the one it knows for " + id.address
	}
	key, err := reportedAgentKey(id.output)
	if err != nil {
		return note("The identity of the agent on %s was not confirmed by the installation: %v. %s", id.server.Name, err, then)
	}
	fingerprint := ssh.FingerprintSHA256(key)
	pin := func(replace bool) (transport.HostKeyState, error) {
		var state transport.HostKeyState
		check, err := transport.NewTOFUHostKeyCallback(a.Config.Crypto.KnownHostsPath, replace, &state)
		if err == nil {
			err = check(id.address, &net.TCPAddr{}, key)
		}
		return state, err
	}
	state, err := pin(false)
	var other *transport.HostKeyMismatchError
	previous := ""
	if errors.As(err, &other) {
		previous = strings.Join(other.Pinned, ",")
		if id.knownBefore && !id.loginKeyDecided {
			return note("The agent installed on %s has the key %s, but Fleet knows another one for %s (%s), so it refuses to connect. If you have set the server up anew, run: fleet server reconnect %s --accept-new-host-key=%s",
				id.server.Name, fingerprint, id.address, previous, id.server.Name, fingerprint)
		}
		state, err = pin(true)
	}
	if err != nil {
		return note("The identity of the agent on %s could not be recorded: %v. %s", id.server.Name, err, then)
	}
	if state.Outcome == "pinned" || state.Outcome == "replaced" {
		details := fmt.Sprintf("address=%s port=%d host_key=%s reported_by=install", id.server.Address, id.port, fingerprint)
		if previous != "" {
			details += " previous_host_key=" + previous
		}
		_ = a.Audit("server.host_key."+state.Outcome, id.server.Name, details)
	}
	return fingerprint
}
