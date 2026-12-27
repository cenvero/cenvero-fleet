// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package drift

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/guards"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/pkg/proto"
)

// The test binary stands in for the agent that the timer of a server calls.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "undo-edit" {
		if agent.NewRootCommand().Execute() != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestOnlyAWholeFileIsWrittenBack(t *testing.T) {
	t.Parallel()
	for name, entry := range map[string]core.BaselineEntry{
		"not UTF-8":     {Content: "caf\uFFFD", SHA256: core.HashContent("caf\xe9")},
		"cut":           {Content: "x" + CutText, SHA256: core.HashContent("something longer")},
		"another's sum": {Content: "x", SHA256: core.HashContent("y")},
	} {
		if item, err := Restore(t.Context(), nil, nil, "web-01", "/etc/x", entry, 0); err != ErrPartial || item != nil {
			t.Errorf("%s: %v, %v", name, item, err)
		}
	}
}

// server is one whose agent edits files for real and whose commands run in a
// real shell, with what belongs to the system in a folder of the test. Its timer
// is a process of its own, so what it does happens without fleet.
type server struct {
	t           *testing.T
	app         *core.App
	guards      *guards.Keeper
	state, home string
	old         bool // its agent is one of v2.7

	mu       sync.Mutex
	commands []string
}

func newServer(t *testing.T) *server {
	t.Helper()
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("there is no setsid here, so nothing can run later")
	}
	base := testutil.CanonicalTempDir(t)
	testutil.SetHome(t, base)
	s := &server{t: t, state: filepath.Join(base, "state"), home: filepath.Join(base, "home")}
	for _, dir := range []string{s.state, s.home, filepath.Join(base, "bin")} {
		if err := os.Mkdir(dir, 0o755); err != nil { // #nosec G301 -- as on a server
			t.Fatal(err)
		}
	}
	// The timers of this computer have nothing to do with it.
	for _, name := range []string{"systemctl", "systemd-run"} {
		if err := os.WriteFile(filepath.Join(base, "bin", name), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil { // #nosec G306 -- a program
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", filepath.Join(base, "bin")+":"+os.Getenv("PATH"))
	dir := filepath.Join(base, "fleet")
	if _, err := core.Initialize(core.InitOptions{ConfigDir: dir, Alias: "fleet", DefaultMode: transport.ModeReverse,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly}); err != nil {
		t.Fatal(err)
	}
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	app.Notifier = nil
	s.app = app
	files := agent.NewFileManagerKeeping(filepath.Join(s.state, "replaced"))
	app.ReverseRPCContext = func(ctx context.Context, _ string, env proto.Envelope) (proto.Envelope, error) {
		return s.answer(ctx, files, env)
	}
	s.capabilities(agent.DetectCapabilities()...)
	ctx, cancel := context.WithCancel(context.Background())
	s.guards = guards.New(ctx, app, func() {})
	t.Cleanup(func() { cancel(); s.guards.Wait(); _ = app.Close() })
	return s
}

func (s *server) capabilities(list ...string) {
	s.t.Helper()
	if err := s.app.SaveServer(core.ServerRecord{Name: "web-01", Mode: transport.ModeReverse, Capabilities: list, Observed: core.ServerObservation{OS: "linux"}}); err != nil {
		s.t.Fatal(err)
	}
}

func (s *server) answer(ctx context.Context, files agent.FileManager, env proto.Envelope) (proto.Envelope, error) {
	var payload any
	var err error
	switch env.Action {
	case "shell.exec":
		var p proto.ExecPayload
		if p, err = proto.DecodePayload[proto.ExecPayload](env.Payload); err != nil {
			return proto.Envelope{}, err
		}
		s.mu.Lock()
		s.commands = append(s.commands, p.Command)
		s.mu.Unlock()
		text := s.here(p.Command)
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", text) // #nosec G204 -- fleet's own command
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		_ = cmd.Run()
		if text := out.String(); len(text) > MaxText { // as an agent does
			out.Reset()
			out.WriteString(text[:MaxText] + "\n" + CutText)
		}
		payload = proto.ExecResult{Stdout: out.String(), Stderr: errOut.String(), ExitCode: cmd.ProcessState.ExitCode()}
	case proto.ActionFileEdit:
		var p proto.FileEditPayload
		if p, err = proto.DecodePayload[proto.FileEditPayload](env.Payload); err != nil {
			return proto.Envelope{}, err
		}
		proto.AttachBinary(&p, env)
		if s.old {
			p.UndoID, p.Owner, p.Group, p.SetMode = "", "", "", false
		}
		payload, err = files.(interface {
			Edit(context.Context, proto.FileEditPayload) (proto.FileEditResult, error)
		}).Edit(ctx, p)
	case proto.ActionFileLook:
		if s.old {
			err = &agent.RPCError{Code: "unsupported_action", Message: env.Action}
			break
		}
		var p proto.FileLookPayload
		if p, err = proto.DecodePayload[proto.FileLookPayload](env.Payload); err != nil {
			return proto.Envelope{}, err
		}
		payload, err = files.(interface {
			Look(context.Context, proto.FileLookPayload) (proto.FileLookResult, error)
		}).Look(ctx, p)
	default:
		err = &agent.RPCError{Code: "unsupported_action", Message: env.Action}
	}
	var refused *agent.RPCError
	if errors.As(err, &refused) {
		return proto.Envelope{Error: &proto.Error{Code: refused.Code, Message: refused.Message}}, nil
	}
	return proto.Envelope{Payload: payload}, err
}

// here is a command with the folders of the system in that of the test. The
// command that starts a timer checks the script it has written, so it is told
// what that has in it now.
func (s *server) here(command string) string {
	text := strings.NewReplacer("/var/lib/cenvero-fleet-agent", s.state, "/etc/systemd/system", filepath.Join(s.state, "units")).Replace(command)
	script := func(text string) string {
		_, text, _ = strings.Cut(text, "'failed to write the revert script'\n")
		text, _, _ = strings.Cut(text, "FLEET_GUARD_EOF\n")
		return core.HashContent(text)
	}
	return strings.Replace(text, script(command), script(text), 1)
}

func (s *server) write(path, text string, mode os.FileMode) {
	s.t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		s.t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil { // not subject to the umask
		s.t.Fatal(err)
	}
}

func (s *server) is(path, text string, mode os.FileMode) {
	s.t.Helper()
	data, err := os.ReadFile(path)
	info, err2 := os.Lstat(path)
	if err := errors.Join(err, err2); err != nil || string(data) != text || info.Mode() != mode {
		s.t.Fatalf("%s: %q, %v, %v; want %q, %v", path, data, info, err, text, mode)
	}
}

// restore writes a file as it was captured by a release up to v2.7.
func (s *server) restore(path string, after time.Duration) (*guards.Item, error) {
	return Restore(s.t.Context(), s.app, s.guards, "web-01", path, content("as captured"), after)
}

func content(text string) core.BaselineEntry {
	return core.BaselineEntry{Content: text, SHA256: core.HashContent(text)}
}

// over waits until the time of a change is over and the server has said what
// became of it.
func (s *server) over(item *guards.Item) {
	s.t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		items, err := s.guards.List()
		if err != nil {
			s.t.Fatal(err)
		}
		for _, now := range items {
			if now.ID == item.ID && now.State == guards.StateUndone {
				return
			}
		}
		if time.Now().After(end) {
			s.t.Fatalf("it did not go back: %+v", items)
		}
	}
}

// settled waits until a file says something, as the undo goes on for a moment
// after the server has begun it.
func (s *server) settled(good func() bool) bool {
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if good() {
			return true
		}
	}
	return false
}

func TestARestoredFileGoesBack(t *testing.T) {
	s := newServer(t)
	path := filepath.Join(s.home, "it's here.conf")
	s.write(path, "somebody's change", 0o640)
	item, err := s.restore(path, time.Second)
	if err != nil || item == nil {
		t.Fatalf("%+v, %v", item, err)
	}
	s.is(path, "as captured", 0o640)
	s.over(item)
	back := func() bool { data, _ := os.ReadFile(path); return string(data) == "somebody's change" }
	if !s.settled(back) {
		t.Fatal("the timer of the server did not bring it back")
	}
	s.is(path, "somebody's change", 0o640)

	// One that was missing is gone again, and a person can be quicker.
	missing := filepath.Join(s.home, "missing.conf")
	if item, err = s.restore(missing, time.Hour); err != nil {
		t.Fatal(err)
	}
	s.is(missing, "as captured", 0o644)
	if undone, err := s.guards.Undo(t.Context(), item.ID); err != nil || undone.State != guards.StateUndone {
		t.Fatalf("%+v, %v", undone, err)
	}
	if _, err := os.Lstat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%v", err)
	}
	if item, err = s.restore(path, time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err = s.guards.Keep(t.Context(), item.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	s.is(path, "as captured", 0o640)
	if item, err = s.restore(path, time.Hour); item != nil || err != nil {
		t.Errorf("a file that is as it should be: %+v, %v", item, err)
	}
}

// By the time a change goes back, whoever owns the folder may have put anything
// in the file's place. Nothing is written through it, and nothing handed out.
func TestARestoredFileGoesBackIntoItsFolderOnly(t *testing.T) {
	s := newServer(t)
	elsewhere := filepath.Join(filepath.Dir(s.home), "elsewhere")
	path := filepath.Join(s.home, "app.conf")
	s.write(path, "* * * * * root evil", 0o600)
	item, err := s.restore(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(path), os.Symlink(elsewhere, path)); err != nil {
		t.Fatal(err)
	}
	s.over(item)
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Lstat(elsewhere); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the undo made a file elsewhere: %v", err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s.write(path, "only for its owner", 0o600)
	if item, err = s.restore(path, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s.write(path, "", 0o666)
	theirs, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer theirs.Close()
	s.over(item)
	if !s.settled(func() bool { info, err := os.Lstat(path); return err == nil && info.Size() > 0 }) {
		t.Fatal("it did not go back")
	}
	s.is(path, "only for its owner", 0o600)
	if info, err := theirs.Stat(); err != nil || info.Size() != 0 {
		t.Errorf("the file somebody else had put there was written: %v, %v", info, err)
	}
}

// Without an agent that can take it back nothing is written, and nothing is done
// with commands instead.
func TestRestoreNeedsAnAgentThatTakesItBack(t *testing.T) {
	for name, set := range map[string]func(*server){
		"one that does not say it can": func(s *server) { s.capabilities(proto.CapabilityFileEdit) },
		"one that said so once":        func(s *server) { s.old = true },
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t)
			set(s)
			path := filepath.Join(s.home, "app.conf")
			s.write(path, "changed", 0o640)
			_, err := s.restore(path, time.Hour)
			var notMade *guards.NotMadeError
			if !errors.As(err, &notMade) || !strings.Contains(err.Error(), "agent on the server is too old") {
				t.Errorf("%v", err)
			}
			s.is(path, "changed", 0o640)
			for _, command := range s.commands { // which only looked
				if !strings.HasPrefix(command, "p=") || !strings.HasSuffix(command, `cat -- "$at"`) {
					t.Errorf("command: %q", command)
				}
			}
		})
	}
}

// When the file cannot be written after all, there is nothing to take back.
func TestRestoreThatFails(t *testing.T) {
	s := newServer(t)
	path := filepath.Join(s.home, "app.conf")
	s.write(path, "changed", 0o640)
	if err := os.Link(path, path+".other"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.restore(path, time.Hour); err == nil || !strings.Contains(err.Error(), "hard links") {
		t.Errorf("%v", err)
	}
	s.is(path, "changed", 0o640)
	if items, err := s.guards.List(); err != nil || len(items) != 0 {
		t.Errorf("%+v, %v", items, err)
	}
	if err := os.Chmod(s.state, 0o500); err != nil { // #nosec G302 -- a folder
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(s.state, 0o700) }) // #nosec G302 -- a folder
	if err := os.Remove(path + ".other"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.restore(path, time.Hour); os.Getuid() != 0 && (err == nil || !strings.Contains(err.Error(), "could not be kept")) {
		t.Errorf("%v", err)
	}
	s.is(path, "changed", 0o640)
}
