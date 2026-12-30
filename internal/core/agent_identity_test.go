// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"golang.org/x/crypto/ssh"
)

func TestReportedAgentKey(t *testing.T) {
	line := string(ssh.MarshalAuthorizedKey(newBootstrapTestSigner(t).PublicKey()))
	other := string(ssh.MarshalAuthorizedKey(newBootstrapTestSigner(t).PublicKey()))
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecdsaKey, err := ssh.NewPublicKey(private.Public())
	if err != nil {
		t.Fatal(err)
	}
	begin, end := agentKeyBegin+"\n", agentKeyEnd+"\n"
	for name, tc := range map[string]struct {
		output string
		ok     bool
	}{
		"the key":                  {"Created symlink\n" + begin + line + end + "Bootstrapped\n", true},
		"nothing":                  {"", false},
		"no marks":                 {line, false},
		"an old agent":             {begin + end, false},
		"garbage":                  {begin + "Cenvero Fleet agent v9\n" + end, false},
		"two keys":                 {begin + line + other + end, false},
		"the same key twice":       {begin + line + line + end, false},
		"an empty line":            {begin + "\n" + line + end, false},
		"another type":             {begin + string(ssh.MarshalAuthorizedKey(ecdsaKey)) + end, false},
		"with options":             {begin + "restrict " + line + end, false},
		"with a comment":           {begin + strings.TrimSpace(line) + " root@web\n" + end, false},
		"a carriage return":        {begin + strings.TrimSpace(line) + "\r\n" + end, false},
		"a very long line":         {begin + strings.TrimSpace(line) + strings.Repeat(" ", 4096) + "\n" + end, false},
		"no end":                   {begin + line, false},
		"no beginning":             {line + end, false},
		"the end first":            {end + line + begin, false},
		"another block afterwards": {begin + line + end + begin + other + end, false},
	} {
		key, err := reportedAgentKey([]byte(tc.output))
		if (err == nil) != tc.ok || tc.ok && string(ssh.MarshalAuthorizedKey(key)) != line {
			t.Errorf("%s: key %v, error %v", name, key, err)
		}
	}
}

// The script asks the agent it has just put in place, as the user the service runs
// as, and an agent that does not know the question changes nothing.
func TestBootstrapScriptReportsTheAgentKey(t *testing.T) {
	line := string(ssh.MarshalAuthorizedKey(newBootstrapTestSigner(t).PublicKey()))
	const old = "#!/bin/sh\n[ \"$1\" = --version ] || { echo \"unknown command\" >&2; exit 1; }\n"
	s := newBootstrapSandbox(t, "#!/bin/sh\n[ \"$1\" = host-key ] && [ \"$2\" = --host-key ] && [ \"${3##*/}\" = ssh_host_ed25519_key ] && printf '%s' '"+line+"'\nexit 0\n")
	out, err := s.run(t)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if key, err := reportedAgentKey([]byte(out)); err != nil || string(ssh.MarshalAuthorizedKey(key)) != line {
		t.Fatalf("reported %v, %v in:\n%s", key, err, out)
	}
	if data, err := os.ReadFile(filepath.Join(s.root, "sudo.log")); err != nil || !strings.Contains(string(data), "fleet-agent host-key --host-key ") {
		t.Errorf("not asked with sudo: %s, %v", data, err)
	}

	s = newBootstrapSandbox(t, old)
	if out, err = s.run(t); err != nil || s.installedAgent(t) != old {
		t.Fatalf("with an old agent: %v\n%s", err, out)
	}
	if _, err := reportedAgentKey([]byte(out)); err == nil {
		t.Fatalf("an old agent reported a key:\n%s", out)
	}
	s = newBootstrapSandbox(t, old)
	s.mode = transport.ModeReverse
	if err := os.WriteFile(s.cfg.tempEnrollTokenPath, []byte("token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err = s.run(t); err != nil || strings.Contains(out, agentKeyBegin) {
		t.Fatalf("a reverse-mode agent has no key to report: %v\n%s", err, out)
	}
}

// installTarget is a network with one server: its sshd at port 22, which runs
// nothing but prints output for the install script, and agents at port 2222.
type installTarget struct {
	login     ssh.Signer
	output    string
	installed func() // called as the install script runs
	agent     string // the address at which an agent listens
}

func (n *installTarget) dial(t *testing.T) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if _, port, _ := net.SplitHostPort(address); port != "22" {
			return (&net.Dialer{}).DialContext(ctx, network, n.agent)
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		defer listener.Close()
		client, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			return nil, err
		}
		server, err := listener.Accept()
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() { _ = server.Close() })
		go n.serve(server)
		return client, nil
	}
}

func (n *installTarget) serve(raw net.Conn) {
	config := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, nil }}
	config.AddHostKey(n.login)
	_, channels, requests, err := ssh.NewServerConn(raw, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(requests)
	for newChannel := range channels {
		channel, requests, err := newChannel.Accept()
		if err != nil {
			return
		}
		request, ok := <-requests
		if !ok {
			return
		}
		_ = request.Reply(true, nil)
		_, _ = io.Copy(io.Discard, channel)
		var run struct{ Command string }
		if ssh.Unmarshal(request.Payload, &run) == nil && strings.HasPrefix(run.Command, "/bin/sh ") {
			if n.installed != nil {
				n.installed()
			}
			_, _ = io.WriteString(channel, n.output)
		}
		_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
		_ = channel.Close()
	}
}

// listenAsAgent runs an agent that lets app in, and returns its address and what
// its host-key command prints.
func listenAsAgent(t *testing.T, app *App) (address, key string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "host_key")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := agent.Server{Mode: transport.ModeDirect, HostKeyPath: path, AuthorizedKeysPath: filepath.Join(app.ConfigDir, "keys", "id_ed25519.pub")}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { defer close(served); _ = server.Serve(ctx, listener) }()
	t.Cleanup(func() { stop(); _ = listener.Close(); <-served })
	var out bytes.Buffer
	cmd := agent.NewRootCommand()
	cmd.SetArgs([]string{"host-key", "--host-key", path})
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	return listener.Addr().String(), out.String()
}

func reportOf(key string) string { return agentKeyBegin + "\n" + key + agentKeyEnd + "\n" }

func TestInstallationConfirmsTheAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the agent is installed on Linux")
	}
	const address = "192.0.2.80:2222"
	type setup struct {
		app      *App
		net      *installTarget
		key      string // of the server's own agent
		impostor string // the address of another agent
		otherKey string // of the impostor
		notes    []string
	}
	start := func(t *testing.T) *setup {
		s := &setup{app: newAgentInstallTestApp(t, "web"), net: &installTarget{login: newBootstrapTestSigner(t)}}
		s.net.agent, s.key = listenAsAgent(t, s.app)
		s.impostor, s.otherKey = listenAsAgent(t, s.app)
		s.net.output = reportOf(s.key)
		s.app.NetworkDialContext = s.net.dial(t)
		s.app.InstallNote = func(text string) { s.notes = append(s.notes, text) }
		return s
	}
	pinnedKey := func(t *testing.T, s *setup, path, address, line string) {
		t.Helper()
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		check, err := transport.NewTOFUHostKeyCallback(path, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := check(address, &net.TCPAddr{}, key); err != nil {
			t.Fatalf("another key than %q is pinned for %s: %v", line, address, err)
		}
	}
	install := func(t *testing.T, s *setup) {
		t.Helper()
		if err := s.app.AutoInstallAgentContext(context.Background(), "web", "root", "", "", 22, false); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(t *testing.T, s *setup) {
		t.Helper()
		var other *transport.HostKeyMismatchError
		if err := s.app.ReconnectServer("web", false); !errors.As(err, &other) {
			t.Fatalf("connected to an agent with another key: %v", err)
		}
	}
	audited := func(t *testing.T, s *setup, action, details string) bool {
		t.Helper()
		entries, err := s.app.AuditLog.ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Action == action && strings.Contains(e.Details, details) {
				return true
			}
		}
		return false
	}

	t.Run("server add", func(t *testing.T) {
		s := start(t)
		install(t, s)
		if len(s.notes) != 0 || !audited(t, s, "server.host_key.pinned", "reported_by=install") {
			t.Fatalf("notes %q", s.notes)
		}
		own := s.net.agent
		s.net.agent = s.impostor
		refused(t, s) // on the very first connection
		s.net.agent = own
		if err := s.app.ReconnectServer("web", false); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("server bootstrap, another port", func(t *testing.T) {
		s := start(t)
		binary := filepath.Join(t.TempDir(), "fleet-agent")
		if err := os.WriteFile(binary, testutil.LinuxProgram(), 0o600); err != nil {
			t.Fatal(err)
		}
		result, err := s.app.BootstrapServer("web", BootstrapOptions{LoginUser: "root", AgentBinaryPath: binary, AgentListenAddr: "0.0.0.0:2300"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(result.AgentHostKey, "SHA256:") || len(s.notes) != 0 {
			t.Fatalf("confirmed %q, notes %q", result.AgentHostKey, s.notes)
		}
		s.net.agent = s.impostor
		refused(t, s)
		pinnedKey(t, s, s.app.Config.Crypto.KnownHostsPath, "192.0.2.80:2300", s.key)
	})
	t.Run("an agent that reports nothing", func(t *testing.T) {
		s := start(t)
		s.net.output = reportOf("")
		install(t, s)
		if len(s.notes) != 1 || !strings.Contains(s.notes[0], "was not confirmed") || !strings.Contains(s.notes[0], "first agent that answers") {
			t.Fatalf("notes %q", s.notes)
		}
		if err := s.app.ReconnectServer("web", false); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("another key is known", func(t *testing.T) {
		s := start(t)
		pinnedKey(t, s, s.app.Config.Crypto.KnownHostsPath, address, s.otherKey)
		install(t, s)
		if len(s.notes) != 1 || !strings.Contains(s.notes[0], "fleet server reconnect web --accept-new-host-key=SHA256:") {
			t.Fatalf("notes %q", s.notes)
		}
		refused(t, s)
		pinnedKey(t, s, s.app.Config.Crypto.KnownHostsPath, address, s.otherKey)
	})
	t.Run("the operator took a new login key", func(t *testing.T) {
		for _, unseen := range []bool{false, true} {
			s := start(t)
			pinnedKey(t, s, s.app.Config.Crypto.KnownHostsPath, address, s.otherKey)
			pinnedKey(t, s, filepath.Join(s.app.ConfigDir, "keys", "bootstrap_known_hosts"), "192.0.2.80:22", s.otherKey)
			s.app.HostKeyChangedPrompt = func(string, string, string) bool { return true }
			s.app.HostKeyChangeUnseen = unseen
			install(t, s)
			if unseen {
				if len(s.notes) != 1 {
					t.Fatalf("notes %q", s.notes)
				}
				refused(t, s)
				continue
			}
			if len(s.notes) != 0 || !audited(t, s, "server.host_key.replaced", "previous_host_key=SHA256:") {
				t.Fatalf("notes %q", s.notes)
			}
			if err := s.app.ReconnectServer("web", false); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("another agent answered during the installation", func(t *testing.T) {
		s := start(t)
		s.net.installed = func() { pinnedKey(t, s, s.app.Config.Crypto.KnownHostsPath, address, s.otherKey) }
		install(t, s)
		if len(s.notes) != 0 || !audited(t, s, "server.host_key.replaced", "reported_by=install") {
			t.Fatalf("notes %q", s.notes)
		}
		if err := s.app.ReconnectServer("web", false); err != nil {
			t.Fatal(err)
		}
	})
}
