// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// testUserKey returns a fresh client key and its bare authorized_keys line.
func testUserKey(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
}

// fakeConnMeta is the ssh.ConnMetadata of a connection from remote.
type fakeConnMeta struct{ remote net.Addr }

func (fakeConnMeta) User() string           { return "fleet" }
func (fakeConnMeta) SessionID() []byte      { return nil }
func (fakeConnMeta) ClientVersion() []byte  { return nil }
func (fakeConnMeta) ServerVersion() []byte  { return nil }
func (m fakeConnMeta) RemoteAddr() net.Addr { return m.remote }
func (fakeConnMeta) LocalAddr() net.Addr    { return dummyAddr{} }

func from(ip string) fakeConnMeta {
	return fakeConnMeta{remote: &net.TCPAddr{IP: net.ParseIP(ip), Port: 40000}}
}

func captureAuthorizedKeysWarnings(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := authorizedKeysWarnings
	authorizedKeysWarnings = &buf
	t.Cleanup(func() { authorizedKeysWarnings = previous })
	return &buf
}

// FND-0220: the options on an authorized_keys line are enforced, or the key
// is refused; they used to be dropped, so a restricted key worked from any
// address, after its expiry, and as a CA key.
func TestAuthorizedKeysOptionsAreEnforced(t *testing.T) {
	warnings := captureAuthorizedKeysWarnings(t)
	fromKey, fromLine := testUserKey(t)
	expiredKey, expiredLine := testUserKey(t)
	futureKey, futureLine := testUserKey(t)
	commandKey, commandLine := testUserKey(t)
	caKey, caLine := testUserKey(t)
	hostnameKey, hostnameLine := testUserKey(t)
	restrictKey, restrictLine := testUserKey(t)
	plainKey, plainLine := testUserKey(t)

	path := filepath.Join(t.TempDir(), "authorized_keys")
	content := strings.Join([]string{
		`from="10.0.0.5,192.168.1.0/24,!192.168.1.9" ` + fromLine + " ops",
		`expiry-time="20000101" ` + expiredLine,
		`expiry-time="29991231235959Z" ` + futureLine,
		`command="/bin/true" ` + commandLine,
		`cert-authority ` + caLine,
		`from="*.example.com" ` + hostnameLine,
		`restrict ` + restrictLine,
		plainLine,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	cases := []struct {
		name   string
		key    ssh.PublicKey
		conn   fakeConnMeta
		accept bool
	}{
		{"from= listed address", fromKey.PublicKey(), from("10.0.0.5"), true},
		{"from= CIDR", fromKey.PublicKey(), from("192.168.1.20"), true},
		{"from= negated address", fromKey.PublicKey(), from("192.168.1.9"), false},
		{"from= other address", fromKey.PublicKey(), from("10.0.0.6"), false},
		{"expired key", expiredKey.PublicKey(), from("10.0.0.5"), false},
		{"key not yet expired", futureKey.PublicKey(), from("10.0.0.5"), true},
		{"command= key", commandKey.PublicKey(), from("10.0.0.5"), false},
		{"cert-authority key", caKey.PublicKey(), from("10.0.0.5"), false},
		{"host-name from= pattern", hostnameKey.PublicKey(), from("10.0.0.5"), false},
		{"restrict key", restrictKey.PublicKey(), from("10.0.0.5"), true},
		{"plain key", plainKey.PublicKey(), from("10.0.0.5"), true},
	}
	for _, tc := range cases {
		perms, err := authorizePublicKey(path, tc.conn, tc.key, now)
		if tc.accept && err != nil {
			t.Errorf("%s: refused: %v", tc.name, err)
		}
		if !tc.accept && err == nil {
			t.Errorf("%s: accepted, want refused", tc.name)
		}
		if tc.name == "restrict key" && err == nil {
			if perms.Extensions[permNoPortForwarding] == "" || perms.Extensions[permNoPTY] == "" {
				t.Errorf("restrict key: permissions %v do not carry no-port-forwarding and no-pty", perms.Extensions)
			}
		}
		if tc.name == "plain key" && err == nil {
			if perms.Extensions[permNoPortForwarding] != "" || perms.Extensions[permNoPTY] != "" {
				t.Errorf("plain key: unexpected restrictions %v", perms.Extensions)
			}
		}
	}

	// Each refused line is reported once, by line number, not on every
	// handshake.
	for _, want := range []string{"line 4", "line 5", "line 6"} {
		if !strings.Contains(warnings.String(), want) {
			t.Errorf("warnings %q do not report %s", warnings.String(), want)
		}
	}
	before := warnings.Len()
	if _, err := loadAuthorizedKeys(path); err != nil {
		t.Fatal(err)
	}
	if warnings.Len() != before {
		t.Errorf("an unchanged file was warned about again: %q", warnings.String()[before:])
	}
}

// startDirectAgent serves direct mode on a loopback listener.
func startDirectAgent(t *testing.T, authorizedKeysPath string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	server := Server{Mode: transport.ModeDirect, HostKeyPath: filepath.Join(t.TempDir(), "host_key"), AuthorizedKeysPath: authorizedKeysPath}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, listener) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return listener.Addr().String()
}

func dialDirectAgent(t *testing.T, address string, signer ssh.Signer) (*ssh.Client, error) {
	t.Helper()
	return ssh.Dial("tcp", address, &ssh.ClientConfig{
		Config: ssh.Config{
			Ciphers:      transport.SupportedCiphers(),
			KeyExchanges: transport.SupportedKEX(),
			MACs:         transport.SupportedMACs(),
		},
		User:            "fleet",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // #nosec G106 -- loopback test agent
		Timeout:         5 * time.Second,
	})
}

func callDirectAgent(t *testing.T, client *ssh.Client, env proto.Envelope) (proto.Envelope, error) {
	t.Helper()
	channel, requests, err := client.OpenChannel(transport.RPCChannelType, nil)
	if err != nil {
		return proto.Envelope{}, err
	}
	go ssh.DiscardRequests(requests)
	defer channel.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return (&transport.Session{Mode: transport.ModeDirect, Channel: channel}).Call(ctx, env)
}

// FND-0220: a key restricted with no-port-forwarding (or restrict) can still
// make RPC calls but cannot open a tunnel.
func TestNoPortForwardingKeyCannotOpenATunnel(t *testing.T) {
	captureAuthorizedKeysWarnings(t)
	signer, line := testUserKey(t)
	path := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(path, []byte("no-port-forwarding "+line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		for {
			conn, err := target.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	client, err := dialDirectAgent(t, startDirectAgent(t, path), signer)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()
	if hello, err := callDirectAgent(t, client, proto.Envelope{Action: "hello"}); err != nil || hello.Error != nil {
		t.Fatalf("hello = %+v, %v", hello.Error, err)
	}
	if conn, err := client.Dial("tcp", target.Addr().String()); err == nil {
		_ = conn.Close()
		t.Fatal("a no-port-forwarding key opened a tunnel")
	}
}

// FND-0222: removing a key with auth.update_keys closes the connections that
// were opened with it; keys used to be checked only at the handshake.
func TestRemovingAKeyClosesItsConnections(t *testing.T) {
	captureAuthorizedKeysWarnings(t)
	revoked, revokedLine := testUserKey(t)
	kept, keptLine := testUserKey(t)
	path := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(path, []byte(revokedLine+"\n"+keptLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	address := startDirectAgent(t, path)

	victim, err := dialDirectAgent(t, address, revoked)
	if err != nil {
		t.Fatalf("dial with the key to be revoked: %v", err)
	}
	defer victim.Close()
	if hello, err := callDirectAgent(t, victim, proto.Envelope{Action: "hello"}); err != nil || hello.Error != nil {
		t.Fatalf("hello = %+v, %v", hello.Error, err)
	}
	operator, err := dialDirectAgent(t, address, kept)
	if err != nil {
		t.Fatalf("dial with the kept key: %v", err)
	}
	defer operator.Close()

	resp, err := callDirectAgent(t, operator, proto.Envelope{Action: "auth.update_keys", Payload: proto.AuthorizedKeysPayload{RemoveKeys: []string{revokedLine}}})
	if err != nil || resp.Error != nil {
		t.Fatalf("auth.update_keys = %+v, %v", resp.Error, err)
	}

	closed := make(chan struct{})
	go func() {
		_ = victim.Wait()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection authenticated with the removed key is still open")
	}
	// The connection that made the change is untouched.
	if hello, err := callDirectAgent(t, operator, proto.Envelope{Action: "hello"}); err != nil || hello.Error != nil {
		t.Fatalf("hello on the operator's connection after the update = %+v, %v", hello.Error, err)
	}
}

// FND-0128 and FND-0127: an update writes back every line it does not remove
// exactly as it was — comments, options, key comments, and lines this agent
// cannot parse — instead of rewriting the file as bare "type base64" lines.
func TestAuthorizedKeysUpdateKeepsOptionsCommentsAndUnknownLines(t *testing.T) {
	captureAuthorizedKeysWarnings(t)
	_, restricted := testUserKey(t)
	_, removed := testUserKey(t)
	_, added := testUserKey(t)
	unknown := "ssh-future-algorithm AAAAFHNzaC1mdXR1cmUtYWxnb3JpdGhtAAAABAECAwQ= newer-controller"
	original := "# fleet controller keys\n" +
		`from="10.0.0.0/8",no-port-forwarding ` + restricted + " ci-controller\n" +
		unknown + "\n" +
		removed + " old-controller\n"
	path := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := fileAuthorizedKeysManager{path: path}.Update(context.Background(), proto.AuthorizedKeysPayload{AddKeys: []string{added}, RemoveKeys: []string{removed}})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "# fleet controller keys\n" +
		`from="10.0.0.0/8",no-port-forwarding ` + restricted + " ci-controller\n" +
		unknown + "\n" +
		added + "\n"
	if string(data) != want {
		t.Fatalf("file after update:\n%s\nwant:\n%s", data, want)
	}
	if len(result.Keys) != 2 {
		t.Fatalf("result keys = %v, want the two parseable keys", result.Keys)
	}

	// Adding a key that is already there with options keeps its options.
	if _, err := (fileAuthorizedKeysManager{path: path}).Update(context.Background(), proto.AuthorizedKeysPayload{AddKeys: []string{restricted}}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if again, _ := os.ReadFile(path); string(again) != want {
		t.Fatalf("re-adding a restricted key changed the file:\n%s", again)
	}
}

// FND-0126: an update holds authorized_keys.lock for its whole
// read-edit-write, so it waits for another writer (here a second descriptor,
// as another process would hold it) instead of racing it.
func TestAuthorizedKeysUpdateWaitsForTheFileLock(t *testing.T) {
	_, existing := testUserKey(t)
	_, added := testUserKey(t)
	path := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(path, []byte(existing+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	release := holdFileLock(t, path+".lock")

	done := make(chan error, 1)
	go func() {
		_, err := fileAuthorizedKeysManager{path: path}.Update(context.Background(), proto.AuthorizedKeysPayload{AddKeys: []string{added}})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("Update finished (%v) while another writer held authorized_keys.lock", err)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Update after the lock was released: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Update did not finish after the lock was released")
	}
}

// FND-0126: overlapping updates are applied one after another, so none of
// them is lost.
func TestConcurrentAuthorizedKeysUpdatesLoseNothing(t *testing.T) {
	_, existing := testUserKey(t)
	path := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(path, []byte(existing+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const writers = 24
	lines := make([]string, writers)
	for i := range lines {
		_, lines[i] = testUserKey(t)
	}
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for _, line := range lines {
		wg.Add(1)
		go func(line string) {
			defer wg.Done()
			_, err := fileAuthorizedKeysManager{path: path}.Update(context.Background(), proto.AuthorizedKeysPayload{AddKeys: []string{line}})
			errs <- err
		}(line)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range lines {
		if !strings.Contains(string(data), line) {
			t.Fatalf("key %d was lost by an overlapping update", i)
		}
	}
}

// holdFileLock takes the advisory lock on lockPath through its own descriptor,
// as another process would, and returns the function that releases it.
func holdFileLock(t *testing.T, lockPath string) (release func()) {
	t.Helper()
	file, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := fsx.TryLock(file)
	if err != nil || !ok {
		_ = file.Close()
		t.Fatalf("take %s: %v, %v", lockPath, ok, err)
	}
	var once sync.Once
	release = func() { once.Do(func() { _ = file.Close() }) }
	t.Cleanup(release)
	return release
}
