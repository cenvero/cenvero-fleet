// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"golang.org/x/crypto/ssh"
)

// FND-0267: values in ExecStart follow systemd's quoting rules, not a shell's.
func TestAgentServiceUnitEscapesForSystemd(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{
		"0.0.0.0:2222":           `'0.0.0.0:2222'`,
		"[fe80::1%eth0]:2222":    `'[fe80::1%%eth0]:2222'`,
		"$HOME:1":                `'$$HOME:1'`,
		`a\b:1`:                  `'a\\b:1'`,
		"it's:1":                 `'it\'s:1'`,
		"":                       `''`,
		"controller.example:943": `'controller.example:943'`,
	} {
		got, err := systemdQuote(value)
		if err != nil || got != want {
			t.Errorf("systemdQuote(%q) = %s, %v; want %s", value, got, err, want)
		}
	}
	for _, mode := range []transport.Mode{transport.ModeDirect, transport.ModeReverse} {
		cfg := resolvedBootstrapConfig{agentListenAddr: "[fe80::1%eth0]:2222", controllerAddress: "[fe80::1%eth0]:2222"}
		unit, err := buildAgentServiceUnit(ServerRecord{Name: "web-01", Mode: mode}, cfg)
		if err != nil || !strings.Contains(unit, " '[fe80::1%%eth0]:2222' ") {
			t.Errorf("%s unit does not escape the zone: %v\n%s", mode, err, unit)
		}
		for _, bad := range []string{"x\nExecStartPre=/bin/false:1", "x\r:1", "x\x00:1", "x\x7f:1", "\xff:1"} {
			cfg := resolvedBootstrapConfig{agentListenAddr: bad, controllerAddress: bad}
			if unit, err := buildAgentServiceUnit(ServerRecord{Name: "web-01", Mode: mode}, cfg); err == nil {
				t.Errorf("%s unit accepts %q:\n%s", mode, bad, unit)
			}
		}
	}
}

// FND-0268: no SHA-1 in the bootstrap handshake, the post-quantum key exchange
// first, and still every other type a stock sshd uses, in x/crypto's order.
func TestBootstrapSSHAlgorithms(t *testing.T) {
	t.Parallel()
	insecure := ssh.InsecureAlgorithms()
	algos := bootstrapHostKeyAlgos()
	for _, algo := range insecure.HostKeys {
		if slices.Contains(algos, algo) {
			t.Errorf("host-key algorithms include %s", algo)
		}
	}
	last := -1
	for _, algo := range []string{ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoED25519} {
		at := slices.Index(algos, algo)
		if at <= last {
			t.Fatalf("%s is at %d in %v; the order picks which host key is presented and must not change", algo, at, algos)
		}
		last = at
	}

	attempt := func(kex []string) (string, error) {
		config := &ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) { return nil, nil }}
		config.KeyExchanges = kex
		config.AddHostKey(newBootstrapTestSigner(t))
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		go func() {
			serverConn, err := listener.Accept()
			if err != nil {
				return
			}
			defer serverConn.Close()
			conn, _, requests, err := ssh.NewServerConn(serverConn, config)
			if err != nil {
				return
			}
			go ssh.DiscardRequests(requests)
			_ = conn.Wait()
		}()
		clientConn, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		negotiated := ""
		req := bootstrapTestRequest(t)
		req.ObserveKeyExchange = func(kex string) { negotiated = kex }
		executor := sshBootstrapExecutor{networkDialContext: func(context.Context, string, string) (net.Conn, error) { return clientConn, nil }}
		client, err := executor.connect(context.Background(), req, []ssh.AuthMethod{ssh.Password("password")})
		if err != nil {
			return "", err
		}
		_ = client.Close()
		return negotiated, nil
	}
	for _, tc := range []struct {
		name, want string
		kex        []string
	}{
		{"current sshd", transport.KEXPostQuantum, []string{ssh.KeyExchangeCurve25519, transport.KEXPostQuantum}},
		{"older sshd", ssh.KeyExchangeCurve25519, []string{ssh.KeyExchangeCurve25519, ssh.InsecureKeyExchangeDH14SHA1}},
		{"group14 with SHA-2", ssh.KeyExchangeDH14SHA256, []string{ssh.KeyExchangeDH14SHA256}},
	} {
		if got, err := attempt(tc.kex); err != nil || got != tc.want {
			t.Errorf("%s negotiated %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	if got, err := attempt([]string{ssh.InsecureKeyExchangeDH14SHA1}); err == nil {
		t.Errorf("a SHA-1 key exchange was accepted: %q", got)
	}
}

// FND-0269: a command with shell syntax reaches /bin/sh intact through a login
// shell that only has to know single quotes.
func TestLoginShellCommand(t *testing.T) {
	t.Parallel()
	for _, plain := range []string{
		"/bin/sh '/tmp/cenvero-0123/install.sh'",
		"rm -rf -- '/tmp/cenvero-0123'",
		buildStagingDirCommand("/tmp/cenvero-0123"),
		"uname -s && uname -m",
	} {
		if got := loginShellCommand(plain); got != plain {
			t.Errorf("%q was rewritten to %q", plain, got)
		}
	}
	requirePOSIXShell(t)
	dir := t.TempDir()
	destination := filepath.Join(dir, "it's a file!")
	upload := BootstrapUpload{Path: destination, Mode: 0o640, Content: []byte("payload\n")}
	scripts := map[string]string{
		"upload":     buildRemoteUploadCommand(upload),
		"characters": "printf '%s|' 'a\\b' 'it'\"'\"'s' 'wow!!' '\\n' \"$(echo \"x y\")\" '\t'\nexit 3\n",
	}
	shells := []string{"/bin/sh"}
	for _, name := range []string{"dash", "bash", "ksh", "zsh", "fish", "tcsh", "csh"} {
		if path, err := exec.LookPath(name); err == nil {
			shells = append(shells, path)
		}
	}
	t.Logf("login shells tried: %v", shells)
	for name, script := range scripts {
		wrapped := loginShellCommand(script)
		// What fish or csh would change even inside single quotes.
		for _, bad := range []string{"\n", "\t", "!", `\\`, `\'`} {
			if strings.Contains(wrapped, bad) {
				t.Errorf("%s: the wrapped command contains %q:\n%s", name, bad, wrapped)
			}
		}
		for _, shell := range shells {
			_ = os.Remove(destination)
			run := func(command string, viaShell string) (string, int) {
				cmd := exec.Command(viaShell, "-c", command)
				cmd.Stdin = strings.NewReader("payload\n")
				out, err := cmd.CombinedOutput()
				var exitErr *exec.ExitError
				if err != nil && !errors.As(err, &exitErr) {
					t.Fatal(err)
				}
				return string(out), cmd.ProcessState.ExitCode()
			}
			wantOut, wantCode := run(script, "/bin/sh")
			_ = os.Remove(destination)
			gotOut, gotCode := run(wrapped, shell)
			if gotOut != wantOut || gotCode != wantCode {
				t.Errorf("%s through %s = %q (exit %d), want %q (exit %d)", name, shell, gotOut, gotCode, wantOut, wantCode)
			}
			if name == "upload" {
				if data, err := os.ReadFile(destination); err != nil || string(data) != "payload\n" {
					t.Errorf("upload through %s wrote %q, %v", shell, data, err)
				}
			}
		}
	}
}

// changingBootstrapExecutor changes the controller's records while the remote
// run is in progress.
type changingBootstrapExecutor struct{ during func() error }

func (e changingBootstrapExecutor) Bootstrap(context.Context, BootstrapRequest) error {
	return e.during()
}

func reverseBootstrapApp(t *testing.T) (*App, BootstrapOptions) {
	t.Helper()
	app := newBootstrapTestApp(t)
	if err := app.AddServer(ServerRecord{Name: "edge-01", Address: "198.51.100.25", Mode: transport.ModeReverse}); err != nil {
		t.Fatal(err)
	}
	agentBinary := filepath.Join(t.TempDir(), "fleet-agent")
	writeExecutable(t, agentBinary, string(testutil.LinuxProgram()))
	return app, BootstrapOptions{LoginUser: "root", AgentBinaryPath: agentBinary, ControllerAddress: "203.0.113.7:9443"}
}

// FND-0270: what changed on the record during the run stays changed.
func TestBootstrapKeepsChangesMadeDuringTheRun(t *testing.T) {
	t.Parallel()
	app, opts := reverseBootstrapApp(t)
	seen := time.Now().UTC().Truncate(time.Second)
	app.BootstrapExecutor = changingBootstrapExecutor{func() error {
		// The new agent connects and uses its token before the run ends.
		return app.UpdateServer("edge-01", func(s *ServerRecord) error {
			if s.EnrollSecret == "" {
				t.Error("no enrollment token was stored before the run")
			}
			s.EnrollSecret, s.Observed.LastSeen, s.Observed.AgentVersion = "", seen, "v9.9.9"
			return nil
		})
	}}
	if _, err := app.BootstrapServer("edge-01", opts); err != nil {
		t.Fatal(err)
	}
	server, err := app.GetServer("edge-01")
	if err != nil {
		t.Fatal(err)
	}
	if server.EnrollSecret != "" {
		t.Error("the used enrollment token came back")
	}
	if !server.Observed.LastSeen.Equal(seen) || server.Observed.AgentVersion != "v9.9.9" {
		t.Errorf("observations made during the run were reverted: %+v", server.Observed)
	}
	if !server.Agent.Managed || server.Agent.LoginUser != "root" || server.User != "root" {
		t.Errorf("the bootstrap was not recorded: %+v", server.Agent)
	}
}

func TestBootstrapDoesNotBringBackARemovedOrChangedServer(t *testing.T) {
	t.Parallel()
	app, opts := reverseBootstrapApp(t)
	app.BootstrapExecutor = changingBootstrapExecutor{func() error { return app.RemoveServer("edge-01") }}
	if _, err := app.BootstrapServer("edge-01", opts); !errors.Is(err, ErrServerRemoved) || !strings.Contains(err.Error(), "agent was installed on 198.51.100.25") {
		t.Fatalf("error = %v, want ErrServerRemoved and where the agent is", err)
	}
	if _, err := app.GetServer("edge-01"); err == nil {
		t.Fatal("the removed server came back")
	}

	app.BootstrapExecutor = changingBootstrapExecutor{func() error {
		return app.UpdateServer("web-01", func(s *ServerRecord) error { s.Address = "192.0.2.99"; return nil })
	}}
	opts.ControllerAddress = ""
	if _, err := app.BootstrapServer("web-01", opts); err == nil || !strings.Contains(err.Error(), "was changed to 192.0.2.99") {
		t.Fatalf("error = %v, want the changed address", err)
	}
	if server, err := app.GetServer("web-01"); err != nil || server.Agent.Managed {
		t.Fatalf("the changed server is recorded as managed: %+v, %v", server.Agent, err)
	}
}

// Decision D14: an expired enrollment token is replaced, a valid one kept.
func TestBootstrapReplacesAnExpiredEnrollmentToken(t *testing.T) {
	t.Parallel()
	app, opts := reverseBootstrapApp(t)
	expired := strings.Repeat("ab", 24) + ".1000000000"
	if err := app.UpdateServer("edge-01", func(s *ServerRecord) error { s.EnrollSecret = expired; return nil }); err != nil {
		t.Fatal(err)
	}
	executor := &fakeBootstrapExecutor{}
	app.BootstrapExecutor = executor
	var tokens []string
	for range 2 {
		if _, err := app.BootstrapServer("edge-01", opts); err != nil {
			t.Fatal(err)
		}
		req := executor.requests[len(executor.requests)-1]
		for _, upload := range req.Uploads {
			if strings.HasSuffix(upload.Path, ".enroll") {
				tokens = append(tokens, strings.TrimSpace(string(upload.Content)))
			}
		}
	}
	server, err := app.GetServer("edge-01")
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens) != 2 || tokens[0] == expired || tokens[0] != tokens[1] || server.EnrollSecret != tokens[0] {
		t.Fatalf("tokens sent = %d (replaced: %t), want one new token sent twice and stored", len(tokens), len(tokens) > 0 && tokens[0] != expired)
	}
	if expires, ok := EnrollSecretExpiry(server.EnrollSecret); !ok || !expires.After(time.Now()) {
		t.Fatal("the new token carries no future expiry")
	}
}

// FND-0272: a failed bootstrap is in the audit log, and an unknown outcome is
// said to be unknown.
func TestBootstrapFailureIsAudited(t *testing.T) {
	t.Parallel()
	app, opts := reverseBootstrapApp(t)
	app.BootstrapExecutor = changingBootstrapExecutor{func() error {
		return &bootstrapRunError{err: errors.New("connection reset")}
	}}
	_, err := app.BootstrapServer("edge-01", opts)
	if err == nil || !strings.Contains(err.Error(), "may be installed") {
		t.Fatalf("error = %v, want an unknown outcome", err)
	}
	exited := bootstrapOutcomeError(&bootstrapRunError{err: &ssh.ExitError{Waitmsg: ssh.Waitmsg{}}})
	if strings.Contains(exited.Error(), "may be installed") {
		t.Fatalf("a script that exited is reported as unknown: %v", exited)
	}
	entries, err := app.AuditEntries()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Action == "server.bootstrap.failed" && entry.Target == "edge-01" && strings.Contains(entry.Details, "connection reset") {
			return
		}
	}
	t.Fatalf("no server.bootstrap.failed entry in %+v", entries)
}

// FND-0273: a loopback or wildcard listen address is no controller address.
func TestDefaultControllerBootstrapAddress(t *testing.T) {
	t.Parallel()
	for listen, want := range map[string]string{
		"0.0.0.0:9443":            "",
		"[::]:9443":               "",
		":9443":                   "",
		"127.0.0.1:9443":          "",
		"127.1:9443":              "",
		"localhost:9443":          "",
		"LOCALHOST.:9443":         "",
		"[::1]:9443":              "",
		"[0:0:0:0:0:0:0:1]:9443":  "",
		"[::1%lo]:9443":           "",
		"[::ffff:127.0.0.1]:9443": "",
		"[::ffff:0.0.0.0]:9443":   "",
		"bad":                     "",
		"203.0.113.7:9443":        "203.0.113.7:9443",
		"[2001:db8::1]:9443":      "[2001:db8::1]:9443",
		"fleet.example:9443":      "fleet.example:9443",
	} {
		if got := defaultControllerBootstrapAddress(listen); got != want {
			t.Errorf("defaultControllerBootstrapAddress(%q) = %q, want %q", listen, got, want)
		}
	}
}

// FND-0711: a target whose host key is not the pinned one is refused before
// anything is sent to it, also when the executor reconnects to clean up, and
// no install asks to replace a pin.
func TestBootstrapRefusesAChangedHostKey(t *testing.T) {
	t.Parallel()
	pinned, other := newBootstrapTestSigner(t), newBootstrapTestSigner(t)
	knownHosts := filepath.Join(t.TempDir(), "known_hosts")
	connect := func(signer ssh.Signer, req BootstrapRequest) error {
		conn, done := startBootstrapTestSSHServerWithSigner(t, signer, func(conn *ssh.ServerConn, _ <-chan ssh.NewChannel) error { return conn.Wait() })
		executor := sshBootstrapExecutor{networkDialContext: func(context.Context, string, string) (net.Conn, error) { return conn, nil }}
		req.KnownHostsPath = knownHosts
		client, err := executor.connect(context.Background(), req, []ssh.AuthMethod{ssh.Password("password")})
		if err == nil {
			_ = client.Close()
		}
		<-done
		return err
	}
	if err := connect(pinned, bootstrapTestRequest(t)); err != nil {
		t.Fatalf("first connection: %v", err)
	}
	pin, err := os.ReadFile(knownHosts)
	if err != nil || len(pin) == 0 {
		t.Fatalf("no host key was pinned: %v", err)
	}
	refuse := bootstrapTestRequest(t)
	refuse.HostKeyChangedPrompt = func(string, string, string) bool { return false }
	for name, req := range map[string]BootstrapRequest{"no prompt": bootstrapTestRequest(t), "prompt answered no": refuse} {
		if err := connect(other, req); err == nil {
			t.Fatalf("%s: a changed host key was accepted", name)
		}
		if now, err := os.ReadFile(knownHosts); err != nil || string(now) != string(pin) {
			t.Fatalf("%s: the pin was changed", name)
		}
	}
	if err := connect(pinned, bootstrapTestRequest(t)); err != nil {
		t.Fatalf("the pinned host is refused: %v", err)
	}
}

func TestBootstrapCleanupReconnectChecksTheHostKey(t *testing.T) {
	t.Parallel()
	firstConn, firstDone := startBootstrapTestSSHServer(t, func(conn *ssh.ServerConn, channels <-chan ssh.NewChannel) error {
		if _, err := serveBootstrapTestExec(channels); err != nil {
			return err
		}
		_ = conn.Wait()
		return nil
	})
	reached := false
	secondConn, secondDone := startBootstrapTestSSHServer(t, func(_ *ssh.ServerConn, _ <-chan ssh.NewChannel) error {
		reached = true
		return nil
	})
	connections := make(chan net.Conn, 2)
	connections <- firstConn
	connections <- secondConn
	executor := sshBootstrapExecutor{networkDialContext: func(context.Context, string, string) (net.Conn, error) { return <-connections, nil }}
	req := bootstrapTestRequest(t)
	req.Uploads = []BootstrapUpload{
		{Path: "/tmp/changed-first", Mode: 0o600, Content: []byte("first")},
		{Path: "/tmp/changed-second", Mode: 0o600, Content: []byte("second")},
	}
	req.RunCommand = "true"
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := executor.Bootstrap(ctx, req); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Bootstrap() error = %v, want the deadline", err)
	}
	<-firstDone
	if err := <-secondDone; err == nil || reached {
		t.Fatalf("the cleanup logged in to a host with another key (error %v)", err)
	}
}

func TestInstallsNeverAskToReplaceAPin(t *testing.T) {
	t.Parallel()
	app := newBootstrapTestApp(t)
	agentBinary := filepath.Join(t.TempDir(), "fleet-agent")
	writeExecutable(t, agentBinary, string(testutil.LinuxProgram()))
	executor := &fakeBootstrapExecutor{}
	app.BootstrapExecutor = executor
	for _, accept := range []bool{false, true} {
		if _, err := app.BootstrapServer("web-01", BootstrapOptions{LoginUser: "root", AgentBinaryPath: agentBinary, AcceptNewHostKey: accept}); err != nil {
			t.Fatal(err)
		}
		if got := executor.requests[len(executor.requests)-1].AcceptNewHostKey; got != accept {
			t.Fatalf("bootstrap with --accept-new-host-key=%t requests %t", accept, got)
		}
	}
}
