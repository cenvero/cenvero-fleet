// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/transport"
)

// ServerPlace is where, and with which key, the agent of a direct server is
// reached. An empty KeyPath is the controller's own key.
type ServerPlace struct {
	Address string
	Port    int
	KeyPath string
}

// Place is where the agent of this server is reached.
func (s ServerRecord) Place() ServerPlace {
	return ServerPlace{Address: s.Address, Port: agentDialPort(s), KeyPath: s.KeyPath}
}

func (s ServerRecord) at(place ServerPlace) ServerRecord {
	s.Address, s.Port, s.KeyPath = place.Address, place.Port, place.KeyPath
	return s
}

var (
	// ErrOtherAgent reports that an agent answered whose identity is not the
	// one the controller knows.
	ErrOtherAgent = errors.New("another agent than the one fleet knows answers there")
	// ErrNotDirect reports a server that connects to the controller itself, so
	// it has no place to be reached at.
	ErrNotDirect = errors.New("this server connects to fleet itself")
	// ErrBadPlace reports an address or a port that cannot be one.
	ErrBadPlace = errors.New("not a place for a server")
)

// CheckServerPlace says what is wrong with a place, if anything.
func CheckServerPlace(place ServerPlace) error {
	if place.Address == "" {
		return fmt.Errorf("%w: an address is required", ErrBadPlace)
	}
	if err := validateServerAddress(place.Address); err != nil {
		return fmt.Errorf("%w: %w", ErrBadPlace, err)
	}
	if place.Port < 1 || place.Port > 65535 {
		return fmt.Errorf("%w: the port must be a number from 1 to 65535", ErrBadPlace)
	}
	return nil
}

// TryServerPlace connects to the agent of a server at another place and hangs
// up again. The record stays as it is, also what it says about the server being
// reachable. An agent with another identity than the known one is
// ErrOtherAgent; one that was never seen may have any.
func (a *App) TryServerPlace(ctx context.Context, name string, place ServerPlace) error {
	server, err := a.GetServer(name)
	if err != nil {
		return err
	}
	if a.resolvedServerMode(server) != transport.ModeDirect {
		return ErrNotDirect
	}
	if err := CheckServerPlace(place); err != nil {
		return err
	}
	there := server.at(place)
	known := server.Observed.HostKeyFingerprint
	session, err := transport.Connector{
		Mode:                 transport.ModeDirect,
		Username:             there.User,
		PrivateKeyPath:       a.serverPrivateKeyPath(there),
		ExtraPrivateKeyPaths: a.serverFallbackKeyPaths(there),
		KnownHostsPath:       a.Config.Crypto.KnownHostsPath,
		// What is pinned for the address may be from a server that was there
		// before. Only the known identity can take its place.
		AcceptNewHostKey:           known != "",
		ExpectedHostKeyFingerprint: known,
		NetworkDialContext:         a.NetworkDialContext,
	}.DialContext(ctx, transport.ServerTarget{Name: name, Address: there.Address, Port: there.Port, Mode: transport.ModeDirect, User: there.User})
	if err == nil {
		defer session.Close()
		// A key that was pinned there already is not compared with the known one.
		if known != "" && session.HostKeyFingerprint != known {
			return ErrOtherAgent
		}
		_, err = session.Hello(ctx, a.Config.InstanceID)
	}
	var other *transport.HostKeyMismatchError
	if errors.As(err, &other) {
		return fmt.Errorf("%w: %w", ErrOtherAgent, err)
	}
	return err
}

// MoveServer makes the controller look for the agent of a server at another
// place. Nothing on the server changes, and the agent has to be the same one as
// before: its pinned identity moves along. When the server is not at from any
// more, nothing is changed and the error is ErrServerRecordConflict.
func (a *App) MoveServer(name string, from, to ServerPlace) error {
	if err := CheckServerPlace(to); err != nil {
		return err
	}
	server, err := a.GetServer(name)
	if err != nil {
		return err
	}
	if a.resolvedServerMode(server) != transport.ModeDirect {
		return ErrNotDirect
	}
	if server.Place() != from {
		return fmt.Errorf("server %s: %w", name, ErrServerRecordConflict)
	}
	if from == to {
		return nil
	}
	moved := from.Address != to.Address || from.Port != to.Port
	pins := a.Config.Crypto.KnownHostsPath
	if moved && pins != "" {
		// Before the record, or a reading in between would trust whoever answers.
		if err := transport.CopyKnownHost(pins, from.hostPort(), to.hostPort()); err != nil {
			return fmt.Errorf("keep the identity of server %s: %w", name, err)
		}
	}
	if err := a.UpdateServer(name, func(server *ServerRecord) error {
		if server.Place() != from {
			return fmt.Errorf("server %s: %w", name, ErrServerRecordConflict)
		}
		*server = server.at(to)
		return nil
	}); err != nil {
		return err
	}
	a.dropPooledSession(name)
	note := ""
	if moved && pins != "" {
		if shared, err := a.placeInUse(from); err == nil && !shared {
			if err := transport.RemoveKnownHost(pins, from.hostPort()); err != nil {
				note = " old_host_key_pin=kept"
			}
		}
	}
	return a.AuditLog.Append(logs.AuditEntry{Action: "server.move", Target: name, Operator: a.operator(),
		Details: fmt.Sprintf("from=%s to=%s own_key=%t%s", from.hostPort(), to.hostPort(), to.KeyPath == "", note)})
}

func (p ServerPlace) hostPort() string { return net.JoinHostPort(p.Address, strconv.Itoa(p.Port)) }

// placeInUse reports whether a server is reached at this address and port. A
// record that cannot be read may be one.
func (a *App) placeInUse(place ServerPlace) (bool, error) {
	servers, unreadable, err := a.listServerRecords()
	if err != nil || len(unreadable) > 0 {
		return true, err
	}
	for _, server := range servers {
		if strings.EqualFold(server.Address, place.Address) && agentDialPort(server) == place.Port {
			return true, nil
		}
	}
	return false, nil
}
