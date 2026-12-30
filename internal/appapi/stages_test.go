// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/webui"
)

// awaitStages follows a stream of stages. It returns each change as
// "stage state: summary" and how it ended.
func (h *harness) awaitStages(t *testing.T, path, id string) (steps []string, end stagesEnd) {
	t.Helper()
	next := h.stream(t, path+"/stream?id="+id)
	for {
		e, ok := next()
		switch {
		case !ok:
			t.Fatal("the stream ended without done")
		case e.name == "done":
			if err := json.Unmarshal([]byte(e.data), &end); err != nil {
				t.Fatal(err)
			}
			return steps, end
		case e.name == "stage":
			var s stageInfo
			if err := json.Unmarshal([]byte(e.data), &s); err != nil {
				t.Fatal(err)
			}
			text := s.Stage + " " + s.State + ": " + s.Summary
			if s.Total != nil {
				text += fmt.Sprintf(" %d/%d", *s.Done, *s.Total)
			}
			steps = append(steps, text)
		}
	}
}

// installer plays the sign-in to a server and the installation of the agent.
type installer struct {
	fail  func(req core.BootstrapRequest) error
	calls []core.BootstrapRequest
}

func (i *installer) Bootstrap(_ context.Context, req core.BootstrapRequest) error {
	i.calls = append(i.calls, req)
	req.Progress(core.InstallConnect)
	return i.fail(req)
}

func TestAddServer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the agent is installed on Linux")
	}
	// A development build installs the agent it finds on PATH.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "fleet-agent"), testutil.LinuxProgram(), 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	daemon := newController(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := agent.Server{Mode: transport.ModeDirect, HostKeyPath: filepath.Join(t.TempDir(), "host_key"), AuthorizedKeysPath: filepath.Join(daemon.ConfigDir, "keys", "id_ed25519.pub")}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { defer close(served); _ = server.Serve(ctx, listener) }()
	t.Cleanup(func() { stop(); _ = listener.Close(); <-served })

	i := &installer{}
	daemon.BootstrapExecutor = i
	h := newHarnessOn(t, daemon, withTimes(quick))
	// As a setting it counts at once, without starting the daemon again.
	if _, err := core.ModifyConfig(h.app.ConfigDir, func(cfg *core.Config) error {
		cfg.Runtime.DefaultAgentPort = listener.Addr().(*net.TCPAddr).Port
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const path = "/api/app/servers/add"
	const secret = "correct horse battery"
	request := m{"name": "web", "address": "127.0.0.1", "user": "ada", "password": secret, "sudo": true}
	exists := func() bool {
		_, err := h.app.GetServer("web")
		return err == nil
	}

	h.refused(t, "POST", path, m{"name": "web"}, 400, "bad-request")
	h.refused(t, "POST", path, m{"name": "../web", "address": "127.0.0.1"}, 400, "bad-request")
	h.refused(t, "POST", path, m{"name": "web", "address": "127.0.0.1", "port": 70000}, 400, "bad-request")
	h.refused(t, "POST", path, m{"name": "web", "address": "127.0.0.1", "key": "/no/such/key"}, 400, "bad-request")
	h.refused(t, "POST", path, m{"name": "web", "address": "127.0.0.1", "key": "/k", "password": "x"}, 400, "bad-request")
	h.refused(t, "GET", path+"?id=none", nil, 404, "not-found")

	// A wrong password leaves nothing behind, so it can be tried again.
	i.fail = func(req core.BootstrapRequest) error {
		return fmt.Errorf("establish bootstrap ssh connection: ssh: unable to authenticate with %s, attempted methods [none password]", req.Password)
	}
	steps, end := h.awaitStages(t, path, want[struct{ ID string }](t, h, "POST", path, request).ID)
	if end.OK || end.Error == nil || end.Error.Code != "sign-in-failed" || strings.Contains(end.Details, secret) || !strings.Contains(end.Details, "[hidden]") {
		t.Errorf("a wrong password: %+v, %+v", end, end.Error)
	}
	if got := strings.Join(steps, "; "); got != "connect failed: The server did not accept the sign-in" && got != "connect running: Signing in; connect failed: The server did not accept the sign-in" {
		t.Errorf("steps: %s", got)
	}
	if exists() {
		t.Error("the server is on the list although nothing was done there")
	}

	// So does a server that the script found unfit before it changed anything.
	i.fail = func(req core.BootstrapRequest) error {
		req.Progress(core.InstallCopy)
		req.Progress(core.InstallStart)
		return errors.New("remote command failed: this host does not run systemd, which the agent service needs; nothing was changed")
	}
	_, end = h.awaitStages(t, path, want[struct{ ID string }](t, h, "POST", path, request).ID)
	if end.OK || end.Error == nil || end.Error.Code != "unsupported" || exists() {
		t.Errorf("a server without systemd: %+v, %+v, on the list: %v", end, end.Error, exists())
	}

	// What failed while the agent was started stays, and can be repeated.
	i.fail = func(req core.BootstrapRequest) error {
		req.Progress(core.InstallCopy)
		req.Progress(core.InstallStart)
		return errors.New("remote command failed: the install failed; the host was put back as it was")
	}
	_, end = h.awaitStages(t, path, want[struct{ ID string }](t, h, "POST", path, request).ID)
	if end.OK || !exists() {
		t.Errorf("a failed start: %+v, on the list: %v", end, exists())
	}
	i.fail = func(req core.BootstrapRequest) error {
		req.Progress(core.InstallCopy)
		time.Sleep(20 * time.Millisecond)
		req.Progress(core.InstallStart)
		var key bytes.Buffer
		cmd := agent.NewRootCommand()
		cmd.SetArgs([]string{"host-key", "--host-key", server.HostKeyPath})
		cmd.SetOut(&key)
		if err := cmd.Execute(); err != nil {
			return err
		}
		req.Output([]byte("fleet-agent-host-key-begin\n" + key.String() + "fleet-agent-host-key-end\n"))
		return nil
	}
	id := want[struct{ ID string }](t, h, "POST", path, request).ID
	steps, end = h.awaitStages(t, path, id)
	if !end.OK || end.Error != nil {
		t.Fatalf("%+v, %+v, %s", end, end.Error, steps)
	}
	for _, want := range []string{"connect done: Signed in", "install done: Agent copied", "start done: Agent started", "answer done: The agent answers"} {
		if !strings.Contains(strings.Join(steps, "\n"), want) {
			t.Errorf("missing %q in %q", want, steps)
		}
	}
	if last := steps[len(steps)-1]; last != "answer done: The agent answers" {
		t.Errorf("with an agent that the installation confirmed: %q", last)
	}
	got := want[struct {
		State  string
		Stages []stageInfo
		Result stagesEnd
	}](t, h, "GET", path+"?id="+id, nil)
	if got.State != tasks.Done || len(got.Stages) != 4 || !got.Result.OK {
		t.Errorf("afterwards: %+v", got)
	}
	record, err := h.app.GetServer("web")
	if err != nil || !record.Agent.Managed || !record.Observed.Reachable || (runtime.GOOS == "linux" && record.Observed.System == "") {
		t.Errorf("the record: %+v, %v", record, err)
	}
	last := i.calls[len(i.calls)-1]
	if last.Password != secret || last.User != "ada" || last.Port != 22 || strings.Contains(last.RunCommand, secret) {
		t.Errorf("signed in as %s on port %d", last.User, last.Port)
	}
	h.refused(t, "POST", path, request, 409, "exists")

	// The password is nowhere on disk.
	err = filepath.WalkDir(daemon.ConfigDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(p) // #nosec G304 G122 -- of this test
		if strings.Contains(string(data), secret) {
			t.Errorf("the password is in %s", p)
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
}

// Setting up the agent again may move it to another port. When that fails, the one
// from before counts.
func TestSetUpAgain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the agent is installed on Linux")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "fleet-agent"), testutil.LinuxProgram(), 0o700); err != nil { // #nosec G306 -- a program
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	daemon := newController(t)
	hostKey := filepath.Join(t.TempDir(), "host_key")
	run := func() int { // an agent with the identity of this server
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		server := agent.Server{Mode: transport.ModeDirect, HostKeyPath: hostKey, AuthorizedKeysPath: filepath.Join(daemon.ConfigDir, "keys", "id_ed25519.pub")}
		ctx, stop := context.WithCancel(context.Background())
		served := make(chan struct{})
		go func() { defer close(served); _ = server.Serve(ctx, listener) }()
		t.Cleanup(func() { stop(); _ = listener.Close(); <-served })
		return listener.Addr().(*net.TCPAddr).Port
	}
	before, after := run(), run()
	i := &installer{}
	daemon.BootstrapExecutor = i
	h := newHarnessOn(t, daemon, withTimes(quick))
	const add, setup = "/api/app/servers/add", "/api/app/servers/setup"
	var steps []string
	do := func(path string, request m) (end stagesEnd) {
		t.Helper()
		steps, end = h.awaitStages(t, add, want[struct{ ID string }](t, h, "POST", path, request).ID)
		return end
	}
	record := func() core.ServerRecord {
		t.Helper()
		server, err := h.app.GetServer("web")
		if err != nil {
			t.Fatal(err)
		}
		return server
	}
	works := func(req core.BootstrapRequest) error {
		req.Progress(core.InstallCopy)
		req.Progress(core.InstallStart)
		return nil
	}
	i.fail = works
	h.refused(t, "POST", add, m{"name": "web", "address": "127.0.0.1", "agent_port": 70000}, 400, "bad-request")
	h.refused(t, "POST", add, m{"name": "web", "address": "127.0.0.1", "port": 2022, "agent_port": 2022}, 400, "bad-request")
	if end := do(add, m{"name": "web", "address": "127.0.0.1", "user": "ada", "port": 2022, "password": "x", "sudo": true, "agent_port": before}); !end.OK || record().Port != before {
		t.Fatalf("%+v, %+v, port %d", end, end.Error, record().Port)
	}
	if last := steps[len(steps)-1]; !strings.HasSuffix(last, "could not confirm its identity") {
		t.Errorf("with an installation that reported no key: %q", last)
	}

	h.refused(t, "POST", setup, m{"name": "nobody"}, 404, "unknown-server")
	h.refused(t, "POST", setup, m{"name": "web", "address": "192.0.2.1"}, 400, "bad-request")
	h.refused(t, "POST", setup, m{"name": "web", "agent_port": 2022}, 400, "bad-request")

	// Nobody can sign in: everything stays, also that Fleet looks after the agent.
	i.fail = func(req core.BootstrapRequest) error { return errors.New("ssh: unable to authenticate") }
	end := do(setup, m{"name": "web", "user": "eve", "password": "wrong", "agent_port": after})
	if server := record(); end.OK || end.Error.Code != "sign-in-failed" || !strings.Contains(end.Error.Hint, fmt.Sprintf("port %d", before)) || server.Port != before || !server.Agent.Managed || server.Agent.LoginUser != "ada" {
		t.Errorf("%+v, %+v, %+v", end, end.Error, record())
	}

	// The agent starts, but nobody reaches it at the new port, and the old one is there.
	i.fail = works
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = closed.Close()
	end = do(setup, m{"name": "web", "password": "x", "agent_port": closed.Addr().(*net.TCPAddr).Port})
	if end.OK || end.Error.Code != "no-answer" || record().Port != before {
		t.Errorf("%+v, %+v, port %d", end, end.Error, record().Port)
	}

	// A key that is left out is that of the last time, and an empty one is fleet's own.
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte("a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		request m
		want    string
	}{{m{"key": key}, key}, {m{}, key}, {m{"key": ""}, filepath.Join(daemon.ConfigDir, "keys", daemon.Config.Crypto.PrimaryKey)}} {
		c.request["name"] = "web"
		if end = do(setup, c.request); !end.OK || record().Agent.LoginKey != c.want {
			t.Errorf("%v: %+v, signed in with %s", c.request, end.Error, record().Agent.LoginKey)
		}
	}

	// What is left out is as it was the last time.
	if end = do(setup, m{"name": "web", "password": "x", "agent_port": after}); !end.OK || record().Port != after {
		t.Fatalf("%+v, %+v, port %d", end, end.Error, record().Port)
	}
	if last := i.calls[len(i.calls)-1]; last.User != "ada" || last.Port != 2022 || !record().Agent.UseSudo {
		t.Errorf("signed in as %s on port %d, %+v", last.User, last.Port, record().Agent)
	}
}

func TestUpdateStages(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const path = "/api/app/updates/apply"
	hold := make(chan struct{})
	fail := errors.New("download https://updates.example/fleet: no such host")
	h.app.ControllerUpdater = func(_ context.Context, opts update.ApplyOptions) (update.ApplyResult, error) {
		opts.Stage(update.StageDownload)
		<-hold
		if fail != nil {
			return update.ApplyResult{}, fail
		}
		opts.Stage(update.StageVerify)
		opts.Stage(update.StageInstall)
		return update.ApplyResult{Applied: true, Version: "v9.9.9"}, nil
	}
	start := func() string { return want[struct{ ID string }](t, h, "POST", path, nil).ID }
	id := start()
	h.refused(t, "POST", path, nil, 409, "conflict")
	if h.busy().Tasks != 1 {
		t.Error("an update that runs does not count as busy")
	}
	close(hold)
	steps, end := h.awaitStages(t, path, id)
	if end.OK || end.Error == nil || end.Error.Code != "failed" || !strings.Contains(end.Details, "no such host") || steps[len(steps)-1] != "download failed: Fleet could not be updated" {
		t.Errorf("a failed download: %q, %+v", steps, end)
	}

	// The agents: neither answers.
	fail = nil
	h.addServer(t, core.ServerRecord{Name: "a", Agent: core.AgentInstall{Managed: true}})
	h.addServer(t, core.ServerRecord{Name: "b", Agent: core.AgentInstall{Managed: true}})
	steps, end = h.awaitStages(t, path, start())
	if end.OK || end.Error == nil || end.Error.Code != "partial" || !strings.Contains(end.Details, "a: ") {
		t.Errorf("agents that do not answer: %+v", end)
	}
	if last := steps[len(steps)-1]; last != "agents failed: 2 of 2 agents could not be updated 2/2" {
		t.Errorf("steps: %q", steps)
	}
	for _, name := range []string{"a", "b"} {
		if err := h.app.RemoveServerWithOptions(name, core.RemoveOptions{Force: true}); err != nil {
			t.Fatal(err)
		}
	}
	steps, end = h.awaitStages(t, path, start())
	if !end.OK || steps[len(steps)-1] != "install done: Installed" {
		t.Errorf("without agents: %q, %+v", steps, end)
	}
}

// Where a package manager has installed fleet, nothing begins, and the answer has
// the command that updates it.
func TestUpdateWhereAPackageManagerHasInstalledFleet(t *testing.T) {
	t.Parallel()
	for _, manager := range []core.InstallManager{core.InstallManagerHomebrew, core.InstallManagerWinGet} {
		h := newHarness(t)
		h.installedBy = func() core.InstallManager { return manager }
		h.app.ControllerUpdater = func(context.Context, update.ApplyOptions) (update.ApplyResult, error) {
			t.Error("fleet updated itself")
			return update.ApplyResult{}, nil
		}
		code, body := h.do(t, "POST", "/api/app/updates/apply", nil)
		var answer struct{ Error webui.AppError }
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatal(err)
		}
		if e := answer.Error; code != 409 || e.Code != "managed" || !strings.Contains(e.Message, manager.DisplayName()) || e.Hint != manager.UpgradeCommand() {
			t.Errorf("%s: %d %s", manager, code, body)
		}
		got := want[struct {
			ManagedBy string `json:"managed_by"`
			Command   string `json:"command"`
			CanApply  bool   `json:"can_apply"`
		}](t, h, "GET", "/api/app/updates", nil)
		if got.ManagedBy != manager.DisplayName() || got.Command != manager.UpgradeCommand() || got.CanApply {
			t.Errorf("%s: %+v", manager, got)
		}
	}
}

func TestInstallErrors(t *testing.T) {
	req := addRequest{Address: "web.example.com", Port: 22}
	for text, code := range map[string]string{
		"establish bootstrap ssh connection: ssh: handshake failed: read tcp 10.0.0.1:5->10.0.0.2:22: read: connection reset by peer": "unreachable",
		"establish bootstrap ssh connection: ssh: handshake failed: EOF":                                                              "unreachable",
		"ssh: handshake failed: ssh: unable to authenticate, attempted methods [none], no supported methods remain":                   "sign-in-failed",
		"ssh: handshake failed: ssh: no common algorithm for key exchange; we offered: a, peer offered: b":                            "unsupported",
		"release acquisition failed: curl: (56) unexpected eof while reading":                                                         "download-failed",
		"something else": "failed",
	} {
		if e := installError(errors.New(text), req); e.Code != code || e.Message == "" {
			t.Errorf("%s: %+v", text, e)
		}
	}
	reset := &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}
	if e := installError(fmt.Errorf("ssh: %w", reset), req); e.Message != "The connection to the server broke off" {
		t.Errorf("a connection that broke off: %+v", e)
	}
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	if e := installError(fmt.Errorf("ssh: %w", refused), req); e.Message != "Nothing answers at web.example.com, port 22" {
		t.Errorf("nobody there: %+v", e)
	}
}
