// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aead.dev/minisign"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/pkg/proto"
)

// newTestManagedUpdater returns an updater whose manifest serves a signed
// v1.2.3 agent on the "dev" channel, and the executable it replaces.
func newTestManagedUpdater(t *testing.T, runner commandRunner) (managedUpdater, string) {
	t.Helper()
	configDir := filepath.Join(t.TempDir(), "agent")
	executablePath := filepath.Join(t.TempDir(), runtimeExecutableName("fleet-agent"))
	if err := os.WriteFile(executablePath, []byte("old-agent"), 0o755); err != nil {
		t.Fatalf("WriteFile(executable) error = %v", err)
	}

	archive := tarGzBinary(t, filepath.Base(executablePath), []byte("new-agent"))
	sum := sha256.Sum256(archive)
	// Signature verification is now fail-closed on every channel, so the agent
	// update must carry a valid minisign signature (the agent downloads from the
	// release server, an untrusted source).
	pub, priv, err := minisign.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey error = %v", err)
	}
	targetArch := runtime.GOARCH
	if targetArch == "arm" {
		targetArch = "armv7"
	}
	signature := minisign.SignWithComments(priv, archive, "cenvero-fleet fleet-agent v1.2.3 "+runtime.GOOS+"-"+targetArch, "test")
	pubText, err := pub.MarshalText()
	if err != nil {
		t.Fatalf("MarshalText error = %v", err)
	}
	const sigURL = "https://example.invalid/fleet-agent.tar.gz.minisig"
	pqKey, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	pqPublic := pqKey.PublicKey().Bytes()
	ext := ".tar.gz"
	if runtime.GOOS == "windows" {
		ext = ".zip"
	}
	pqSignature, err := update.SignPQ(pqKey, update.PurposeReleaseArchive, "fleet-agent_1.2.3_"+runtime.GOOS+"_"+targetArch+ext, archive)
	if err != nil {
		t.Fatal(err)
	}
	manifest := update.Manifest{
		Channels: map[string]update.ChannelInfo{
			"dev": {Version: "v1.2.3"},
		},
		AgentBinaries: map[string]map[string]update.BinaryInfo{
			"v1.2.3": {
				runtime.GOOS + "-" + targetArch: {
					URL:       "https://example.invalid/fleet-agent.tar.gz",
					SHA256:    hex.EncodeToString(sum[:]),
					Size:      int64(len(archive)),
					Signature: sigURL,
				},
			},
		},
	}

	return managedUpdater{
		Runner:           runner,
		ExecutablePath:   executablePath,
		ConfigDir:        configDir,
		SigningPublicKey: string(pubText),
		SigningMLDSA87Keys: []update.TrustedKey{{
			ID: update.MLDSA87KeyID(pqPublic), Algorithm: update.AlgorithmMLDSA87,
			Status: update.KeyStatusCurrent, PublicKey: base64.StdEncoding.EncodeToString(pqPublic),
		}},
		FetchManifest: func(context.Context, string) (update.Manifest, error) {
			return manifest, nil
		},
		DownloadURL: func(_ context.Context, url string) ([]byte, error) {
			switch url {
			case sigURL:
				return signature, nil
			case "https://example.invalid/fleet-agent.tar.gz" + update.PQSignatureSuffix:
				return pqSignature, nil
			}
			return archive, nil
		},
	}, executablePath
}

func TestManagedUpdaterAppliesAgentBinaryAndSchedulesRestart(t *testing.T) {
	t.Parallel()

	runner := &recordingRunner{}
	updater, executablePath := newTestManagedUpdater(t, runner)

	op, err := updater.Apply(context.Background(), proto.UpdateApplyPayload{
		ManifestURL: "https://example.invalid/manifest.json",
		Channel:     "dev",
		ServiceName: "cenvero-fleet-agent",
	})
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if !op.Result.Applied {
		t.Fatalf("expected agent update to be applied")
	}
	if !op.Result.SignatureVerified || !op.Result.SHA256Verified {
		t.Fatalf("result = %+v, want the signature and the checksum reported as verified", op.Result)
	}
	if runtime.GOOS == "linux" {
		if !op.Result.RestartScheduled {
			t.Fatalf("expected restart to be scheduled on linux")
		}
		if len(runner.calls) != 1 {
			t.Fatalf("expected one restart scheduling call, got %d", len(runner.calls))
		}
		if got := runner.calls[0]; len(got) < 7 || got[0] != "systemd-run" || got[len(got)-2] != "restart" || got[len(got)-1] != "cenvero-fleet-agent" {
			t.Fatalf("unexpected restart command: %#v", got)
		}
	} else {
		if op.Result.RestartScheduled {
			t.Fatalf("expected restart scheduling to be skipped on %s", runtime.GOOS)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("expected no restart scheduler call on %s, got %#v", runtime.GOOS, runner.calls)
		}
	}

	current, err := os.ReadFile(executablePath)
	if err != nil {
		t.Fatalf("ReadFile(executable) error = %v", err)
	}
	if string(current) != "new-agent" {
		t.Fatalf("expected new agent binary contents, got %q", string(current))
	}
}

// A service name the restart would refuse is refused before anything is
// installed: it used to be checked only after the new binary had replaced the
// old one, so the controller recorded a failed update while the new binary
// waited on disk for the next restart.
func TestManagedUpdaterRefusesABadServiceNameBeforeInstalling(t *testing.T) {
	t.Parallel()

	runner := &recordingRunner{}
	updater, executablePath := newTestManagedUpdater(t, runner)
	updater.GOOS = "linux"
	for _, name := range []string{"bad name", "-H"} {
		_, err := updater.Apply(context.Background(), proto.UpdateApplyPayload{
			ManifestURL: "https://example.invalid/manifest.json",
			Channel:     "dev",
			ServiceName: name,
		})
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != "invalid_service_name" {
			t.Fatalf("Apply(%q) error = %v, want invalid_service_name", name, err)
		}
	}
	if current, err := os.ReadFile(executablePath); err != nil || string(current) != "old-agent" {
		t.Fatalf("executable after a refused update = %q, %v; want it untouched", current, err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("restart scheduled for a refused update: %#v", runner.calls)
	}
}

// When the restart cannot be scheduled (no systemd, systemd-run refused),
// the installed update is still reported, with its backup and rollback state,
// as not restarted: an error used to drop all of it.
func TestManagedUpdaterKeepsTheResultWhenTheRestartFails(t *testing.T) {
	t.Parallel()

	updater, executablePath := newTestManagedUpdater(t, failingRunner{})
	updater.GOOS = "linux"
	op, err := updater.Apply(context.Background(), proto.UpdateApplyPayload{
		ManifestURL: "https://example.invalid/manifest.json",
		Channel:     "dev",
		ServiceName: "cenvero-fleet-agent",
	})
	if err != nil {
		t.Fatalf("Apply() error = %v, want the installed update reported", err)
	}
	if !op.Result.Applied || op.Result.RestartScheduled || op.Result.Version != "v1.2.3" || op.Result.BackupPath == "" || op.Result.RollbackState == "" {
		t.Fatalf("result = %+v, want applied, not restarted, with backup and rollback state", op.Result)
	}
	if current, err := os.ReadFile(executablePath); err != nil || string(current) != "new-agent" {
		t.Fatalf("executable = %q, %v", current, err)
	}
}

// FND-0685: a refused update leaves the binary alone, schedules no restart and
// is an error, never a result that says it was applied.
func TestManagedUpdaterRefusals(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*testing.T, *managedUpdater){
		"signed with another key": func(t *testing.T, u *managedUpdater) {
			other, _, err := minisign.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			text, err := other.MarshalText()
			if err != nil {
				t.Fatal(err)
			}
			u.SigningPublicKey = string(text)
		},
		"signed with another ML-DSA-87 key": func(_ *testing.T, u *managedUpdater) { u.SigningMLDSA87Keys = nil },
		"no ML-DSA-87 signature": func(_ *testing.T, u *managedUpdater) {
			download := u.DownloadURL
			u.DownloadURL = func(ctx context.Context, url string) ([]byte, error) {
				if strings.HasSuffix(url, update.PQSignatureSuffix) {
					return nil, errors.New("not found")
				}
				return download(ctx, url)
			}
		},
		"no signature in the manifest": func(_ *testing.T, u *managedUpdater) {
			fetch := u.FetchManifest
			u.FetchManifest = func(ctx context.Context, url string) (update.Manifest, error) {
				manifest, err := fetch(ctx, url)
				for target, binary := range manifest.AgentBinaries["v1.2.3"] {
					binary.Signature = ""
					manifest.AgentBinaries["v1.2.3"][target] = binary
				}
				return manifest, err
			}
		},
		"older than the running version": func(_ *testing.T, u *managedUpdater) { u.CurrentVersion = "v2.0.0" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := &recordingRunner{}
			updater, executablePath := newTestManagedUpdater(t, runner)
			updater.GOOS = "linux"
			change(t, &updater)
			op, err := updater.Apply(context.Background(), proto.UpdateApplyPayload{
				ManifestURL: "https://example.invalid/manifest.json",
				Channel:     "dev",
				ServiceName: "cenvero-fleet-agent",
			})
			if err == nil || op.Result.Applied || op.Result.RestartScheduled {
				t.Fatalf("Apply() = %+v, %v; want it refused", op.Result, err)
			}
			if current, err := os.ReadFile(executablePath); err != nil || string(current) != "old-agent" {
				t.Fatalf("executable = %q, %v; want it untouched", current, err)
			}
			if len(runner.calls) != 0 {
				t.Fatalf("restart scheduled for a refused update: %v", runner.calls)
			}
		})
	}
}

// FND-0419: the agent installs an older version when the operator asked for a
// downgrade, and it still has to be signed.
func TestManagedUpdaterAllowsARequestedDowngrade(t *testing.T) {
	t.Parallel()
	updater, executablePath := newTestManagedUpdater(t, &recordingRunner{})
	updater.CurrentVersion = "v2.0.0"
	op, err := updater.Apply(context.Background(), proto.UpdateApplyPayload{
		ManifestURL:    "https://example.invalid/manifest.json",
		Channel:        "dev",
		AllowDowngrade: true,
	})
	if err != nil || !op.Result.Applied || !op.Result.SignatureVerified || op.Result.Version != "v1.2.3" {
		t.Fatalf("Apply() = %+v, %v; want v1.2.3 applied", op.Result, err)
	}
	if current, err := os.ReadFile(executablePath); err != nil || string(current) != "new-agent" {
		t.Fatalf("executable = %q, %v", current, err)
	}
}

type failingRunner struct{}

func (failingRunner) Run(context.Context, string, ...string) ([]byte, error) {
	return []byte("systemd-run: command not found"), errors.New("exit status 127")
}

type recordingRunner struct {
	calls [][]string
}

func (r *recordingRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := append([]string{name}, args...)
	r.calls = append(r.calls, call)
	return []byte("ok"), nil
}

func tarGzBinary(t *testing.T, name string, payload []byte) []byte {
	t.Helper()

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	header := &tar.Header{
		Name: name,
		Mode: 0o755,
		Size: int64(len(payload)),
	}
	if err := tw.WriteHeader(header); err != nil {
		t.Fatalf("WriteHeader() error = %v", err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("Close(tar) error = %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("Close(gzip) error = %v", err)
	}
	return buf.Bytes()
}

func runtimeExecutableName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}
