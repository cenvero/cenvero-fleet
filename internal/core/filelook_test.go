// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

type looking interface {
	Look(context.Context, proto.FileLookPayload) (proto.FileLookResult, error)
}

// fakeLook answers file.look with what change makes of the true answer.
type fakeLook struct {
	agent.FileManager
	change func(proto.FileLookResult) (proto.FileLookResult, error)
}

func (f *fakeLook) Look(ctx context.Context, p proto.FileLookPayload) (proto.FileLookResult, error) {
	res, err := f.FileManager.(looking).Look(ctx, p)
	if f.change != nil {
		return f.change(res)
	}
	return res, err
}

func TestLookAtRemoteFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agents on Windows do not look at files like this")
	}
	rig := quietRig(t)
	files := &fakeLook{FileManager: agent.NewFileManager()}
	rig.app.NetworkDialContext = func(context.Context, string, string) (net.Conn, error) {
		server := agent.Server{Mode: transport.ModeDirect, HostKeyPath: filepath.Join(rig.app.ConfigDir, "agent_host_key"),
			AuthorizedKeysPath: filepath.Join(rig.app.ConfigDir, "keys", "id_ed25519.pub"), FileManager: files}
		client, conn := testutil.NewBufferedConnPair("127.0.0.1:40000", "127.0.0.1:2222")
		go func() { rig.errCh <- server.ServeConn(conn) }()
		return client, nil
	}
	folder := testutil.CanonicalTempDir(t)
	path := filepath.Join(folder, "a.conf")
	for _, text := range []string{"one\ntwo\n", "", "\x00\xff" + strings.Repeat("x", 300_000)} {
		if err := os.WriteFile(path, []byte(text), 0o640); err != nil { // #nosec G306 -- a mode to recognize
			t.Fatal(err)
		}
		res, err := rig.app.LookAtRemoteFile(t.Context(), "loopback", path)
		if err != nil || string(res.Content) != text || res.SHA256 != sha256Hex([]byte(text)) || res.Size != int64(len(text)) || res.Mode != 0o640 || res.Owner == "" || res.Group == "" || res.Cut {
			t.Fatalf("%d bytes: %d, %+v, %v", len(text), len(res.Content), res.Mode, err)
		}
	}
	_, err := rig.app.LookAtRemoteFile(t.Context(), "loopback", filepath.Join(folder, "none"))
	if code, message, ok := AgentRefusal(err); !ok || code != proto.LookNotFound || !strings.HasPrefix(message, "there is no ") || errors.Is(err, ErrLookUnsupported) {
		t.Errorf("%q, %q, %v", code, message, err)
	}

	files.change = func(res proto.FileLookResult) (proto.FileLookResult, error) {
		res.Content = append(res.Content, '!')
		return res, nil
	}
	if _, err := rig.app.LookAtRemoteFile(t.Context(), "loopback", path); err == nil || !strings.Contains(err.Error(), "did not arrive") {
		t.Errorf("content that is not what was hashed: %v", err)
	}
	// One of v2.7 knows nothing of it.
	files.change = func(proto.FileLookResult) (proto.FileLookResult, error) { return proto.FileLookResult{}, unsupported() }
	if _, err := rig.app.LookAtRemoteFile(t.Context(), "loopback", path); !errors.Is(err, ErrLookUnsupported) {
		t.Errorf("an older agent: %v", err)
	}
	if _, _, ok := AgentRefusal(errors.New("connection refused")); ok {
		t.Error("a server that does not answer refuses nothing")
	}
}
