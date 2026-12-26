// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package appfeatures

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// shells play servers whose commands run in a real shell of this machine, with
// stand-ins for the programs that would change it. Every server has a folder.
type shells struct {
	t    *testing.T
	root string

	mu   sync.Mutex
	down map[string]bool
	did  []string // what guards were told
}

func newShells(t *testing.T, programs map[string]string) *shells {
	t.Helper()
	s := &shells{t: t, root: t.TempDir(), down: map[string]bool{}}
	bin := filepath.Join(s.root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	programs["systemd-run"] = "exit 1" // jobs of a test belong to nobody else
	for name, script := range programs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil { // #nosec G306 -- a program
			t.Fatal(err)
		}
	}
	return s
}

func (s *shells) file(server, name string) string {
	dir := filepath.Join(s.root, server)
	_ = os.MkdirAll(dir, 0o700)
	return filepath.Join(dir, name)
}

func (s *shells) write(server, name, text string) {
	s.t.Helper()
	if err := os.WriteFile(s.file(server, name), []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *shells) read(server, name string) string {
	data, _ := os.ReadFile(s.file(server, name))
	return string(data)
}

func (s *shells) away(server string, away bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down[server] = away
}

func (s *shells) answer(ctx context.Context, server, command string) (proto.ExecResult, error) {
	s.mu.Lock()
	down := s.down[server]
	s.mu.Unlock()
	if down {
		return proto.ExecResult{}, transport.NotSent(errors.New("dial tcp 192.0.2.1:2222: connect: connection refused"))
	}
	if strings.Contains(command, "/guards/") { // its timer needs an administrator
		return s.guard(command), nil
	}
	command = strings.NewReplacer("/etc/ufw/", s.file(server, "")+"/", "/etc/default/ufw", s.file(server, "defaults"),
		"/var/lib/cenvero-fleet-agent/replaced", s.file(server, "replaced")).Replace(command)
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command) // #nosec G204 -- fleet's own commands
	cmd.Env = []string{"PATH=" + filepath.Join(s.root, "bin") + ":/usr/sbin:/usr/bin:/sbin:/bin", "BOX=" + s.file(server, ""), "HOME=" + s.root}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return proto.ExecResult{}, err
	}
	return proto.ExecResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: cmd.ProcessState.ExitCode()}, nil
}

func (s *shells) guard(command string) proto.ExecResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.Contains(command, "fg_refuse"):
		s.did = append(s.did, "arm")
		return proto.ExecResult{Stdout: "fleet-guard:armed:systemd-timer\n"}
	case strings.Contains(command, "ln -s confirmed"):
		s.did = append(s.did, "confirm")
		return proto.ExecResult{Stdout: "fleet-guard:state:confirmed\n"}
	case strings.Contains(command, "ln -s reverted"):
		s.did = append(s.did, "revert")
		return proto.ExecResult{Stdout: "fleet-guard:state:reverting\n"}
	}
	return proto.ExecResult{Stdout: "fleet-guard:state:armed\nfleet-guard:age:0\n"}
}

func (s *shells) guards() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.did, " ")
}
