// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

// byteCountingConn counts what crosses the controller's end of a connection.
type byteCountingConn struct {
	net.Conn
	sent, received *atomic.Int64
}

func (c byteCountingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.received.Add(int64(n))
	return n, err
}

func (c byteCountingConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.sent.Add(int64(n))
	return n, err
}

// binaryReadRecorder records whether each file.read asked for a binary frame.
type binaryReadRecorder struct {
	agent.FileManager
	mu            sync.Mutex
	binary, plain int
}

func (r *binaryReadRecorder) Read(ctx context.Context, p proto.FileReadPayload) (proto.FileReadResult, error) {
	r.mu.Lock()
	if p.Binary {
		r.binary++
	} else {
		r.plain++
	}
	r.mu.Unlock()
	return r.FileManager.Read(ctx, p)
}

// TestTransferEncodingFollowsTheAgentsCapability uploads and downloads a file
// against an agent that advertises binary frames and one that does not (an
// older build). Both must keep the bytes intact; the bytes on the wire show
// which encoding carried them, since base64 adds a third.
func TestTransferEncodingFollowsTheAgentsCapability(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		withheld []string
		framed   bool
	}{
		{name: "binary frames", framed: true},
		{name: "base64 for an older agent", withheld: []string{proto.CapabilityBinaryFrames}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := quietRig(t)
			reads := &binaryReadRecorder{FileManager: agent.NewFileManager()}
			var sent, received atomic.Int64
			configDir := rig.app.ConfigDir
			rig.app.NetworkDialContext = func(context.Context, string, string) (net.Conn, error) {
				server := agent.Server{
					Mode:                 transport.ModeDirect,
					HostKeyPath:          filepath.Join(configDir, "agent_host_key"),
					AuthorizedKeysPath:   filepath.Join(configDir, "keys", "id_ed25519.pub"),
					FileManager:          reads,
					WithheldCapabilities: tc.withheld,
				}
				clientConn, serverConn := testutil.NewBufferedConnPair("127.0.0.1:40000", "127.0.0.1:2222")
				go func() { _ = server.ServeConn(serverConn) }()
				return byteCountingConn{Conn: clientConn, sent: &sent, received: &received}, nil
			}

			// Several chunks, plus a partial final one, so offsets and the
			// tail are both covered.
			payload := randomBytes(t, 5<<20+1234)
			dir := t.TempDir()
			src := filepath.Join(dir, "payload.bin")
			if err := os.WriteFile(src, payload, 0o600); err != nil {
				t.Fatal(err)
			}
			opts := FileTransferOptions{Parallel: 3, ChunkSize: 1 << 20}
			checkWire := func(what string, n int64) {
				t.Helper()
				size := int64(len(payload))
				if n < size {
					t.Fatalf("%s: only %d bytes on the wire for a %d byte file", what, n, size)
				}
				if framed := n < size+size/8; framed != tc.framed {
					t.Fatalf("%s: %d bytes on the wire for a %d byte file; binary frames used = %v, want %v", what, n, size, framed, tc.framed)
				}
			}

			remote := filepath.Join(t.TempDir(), "uploaded.bin")
			if _, err := rig.app.UploadFile("loopback", src, remote, opts, nil); err != nil {
				t.Fatalf("UploadFile() error = %v", err)
			}
			if got, err := os.ReadFile(remote); err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("uploaded file differs: %d bytes, %v", len(got), err)
			}
			checkWire("upload", sent.Load())

			before := received.Load()
			back := filepath.Join(dir, "roundtrip.bin")
			if _, err := rig.app.DownloadFile("loopback", remote, back, opts, nil); err != nil {
				t.Fatalf("DownloadFile() error = %v", err)
			}
			if got, err := os.ReadFile(back); err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("downloaded file differs: %d bytes, %v", len(got), err)
			}
			checkWire("download", received.Load()-before)
			reads.mu.Lock()
			defer reads.mu.Unlock()
			if tc.framed && (reads.binary == 0 || reads.plain != 0) || !tc.framed && (reads.binary != 0 || reads.plain == 0) {
				t.Fatalf("reads asking for a binary frame: %d, for base64: %d", reads.binary, reads.plain)
			}
		})
	}
}

// TestChunkWithoutBinaryFrameRoundTrips covers the encoding an older agent
// gets: the chunk travels inside the JSON message.
func TestChunkWithoutBinaryFrameRoundTrips(t *testing.T) {
	t.Parallel()

	payload := randomBytes(t, (2<<20)+77)

	// A chunk written without a binary frame must round-trip through the JSON
	// field exactly as before.
	env := proto.Envelope{
		Action: proto.ActionFileWrite,
		Payload: &proto.FileWritePayload{
			TransferID: "legacy", Path: "/tmp/x", Offset: 0, Data: payload, SHA256: "s",
		},
	}
	var buf bytes.Buffer
	if err := proto.Encode(&buf, env); err != nil {
		t.Fatalf("Encode() error = %v", err)
	}
	decoded, err := proto.Decode(&buf)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if decoded.Binary != nil {
		t.Fatal("an unframed message must not produce a binary attachment")
	}
	out, err := proto.DecodePayload[proto.FileWritePayload](decoded.Payload)
	if err != nil {
		t.Fatalf("DecodePayload() error = %v", err)
	}
	if !bytes.Equal(out.Data, payload) {
		t.Fatal("legacy encoding lost the chunk bytes")
	}
}
