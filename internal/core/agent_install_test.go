// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"aead.dev/minisign"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
	"golang.org/x/crypto/ssh"
)

type fakeRemoteOutputRunner struct {
	uname      string
	manifest   []byte
	archive    []byte
	signature  []byte
	archiveURL string
	calls      []string
}

func (f *fakeRemoteOutputRunner) Output(_ context.Context, command string, limit int64) ([]byte, error) {
	f.calls = append(f.calls, command)
	var data []byte
	switch {
	case command == "uname -s && uname -m":
		data = []byte(f.uname)
	case strings.Contains(command, update.DefaultManifestURL):
		data = f.manifest
	case strings.Contains(command, f.archiveURL+".minisig"):
		data = f.signature
	case strings.Contains(command, f.archiveURL):
		data = f.archive
	default:
		return nil, fmt.Errorf("unexpected remote command: %s", command)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("remote output exceeds %d bytes", limit)
	}
	return append([]byte(nil), data...), nil
}

func agentReleaseFixture(t *testing.T, target agentLinuxTarget, trustedComment string) (update.Manifest, []byte, []byte, string, []byte) {
	t.Helper()
	pub, priv, err := minisign.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubText, err := pub.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	binary := []byte("binary-" + target.name)
	archive := agentTestArchive(t, binary)
	sum := sha256.Sum256(archive)
	url := "https://github.com/cenvero/cenvero-fleet/releases/download/v1.2.3/fleet-agent_1.2.3_linux_" + target.arch + ".tar.gz"
	manifest := update.Manifest{AgentBinaries: map[string]map[string]update.BinaryInfo{
		"v1.2.3": {
			target.name: {URL: url, Signature: url + ".minisig", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(archive))},
		},
	}}
	if trustedComment == "" {
		trustedComment = "cenvero-fleet fleet-agent v1.2.3 " + target.name
	}
	signature := minisign.SignWithComments(priv, archive, trustedComment, "test")
	return manifest, archive, signature, string(pubText), binary
}

func TestAgentTargetForUname(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"x86_64":  "linux-amd64",
		"amd64":   "linux-amd64",
		"aarch64": "linux-arm64",
		"arm64":   "linux-arm64",
		"armv7l":  "linux-armv7",
		"armv7":   "linux-armv7",
	}
	for machine, want := range tests {
		target, err := agentTargetForUname("Linux", machine)
		if err != nil || target.name != want {
			t.Fatalf("agentTargetForUname(Linux,%s)=(%+v,%v), want %s", machine, target, err, want)
		}
	}
	if _, err := agentTargetForUname("Darwin", "arm64"); err == nil {
		t.Fatal("non-Linux target unexpectedly accepted")
	}
	if _, err := agentTargetForUname("Linux", "s390x"); err == nil {
		t.Fatal("unsupported Linux architecture unexpectedly accepted")
	}
}

func TestFetchVerifiedAgentReleaseDownloadsOnlyDetectedTarget(t *testing.T) {
	target := agentLinuxTargets[0]
	manifest, archive, signature, pubText, wantBinary := agentReleaseFixture(t, target, "")
	manifestData, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRemoteOutputRunner{
		uname: "Linux\nx86_64\n", manifest: manifestData, archive: archive,
		signature: signature, archiveURL: manifest.AgentBinaries["v1.2.3"][target.name].URL,
	}
	got, err := fetchVerifiedAgentReleaseWithKeys(context.Background(), runner, BootstrapAgentRelease{Version: "1.2.3"}, minisignOnly(pubText))
	if err != nil {
		t.Fatalf("fetchVerifiedAgentReleaseWithKeys() error = %v", err)
	}
	if !bytes.Equal(got, wantBinary) {
		t.Fatalf("verified binary=%q, want %q", got, wantBinary)
	}
	if len(runner.calls) != 4 {
		t.Fatalf("remote calls=%d, want uname + manifest + archive + signature: %#v", len(runner.calls), runner.calls)
	}
	joined := strings.Join(runner.calls, "\n")
	if strings.Contains(joined, "linux_arm64") || strings.Contains(joined, "linux_armv7") {
		t.Fatalf("unrelated architecture was requested: %s", joined)
	}
	if strings.Index(runner.calls[1], "command -v wget") > strings.Index(runner.calls[1], "command -v curl") {
		t.Fatalf("target downloader does not prefer wget before curl: %s", runner.calls[1])
	}
	for _, want := range []string{"WGET_ATTEMPT=1", `while [ "$WGET_ATTEMPT" -le 3 ]`, "wget -q -T 30", "curl -fL", "--retry 3", "--proto '=https'"} {
		if !strings.Contains(runner.calls[1], want) {
			t.Fatalf("target downloader missing %q: %s", want, runner.calls[1])
		}
	}
	if strings.Contains(runner.calls[1], "wget -q -t") {
		t.Fatalf("target downloader uses GNU-only wget retry flag: %s", runner.calls[1])
	}
}

func TestSelectedAgentReleaseFailsClosed(t *testing.T) {
	target := agentLinuxTargets[0]
	manifest, archive, signature, pubText, _ := agentReleaseFixture(t, target, "")
	selected, err := selectAgentRelease("v1.2.3", target, manifest)
	if err != nil {
		t.Fatal(err)
	}
	badHash := selected
	badHash.info.SHA256 = strings.Repeat("0", sha256.Size*2)
	if _, err := verifySelectedAgentRelease(badHash, archive, agentReleaseSignatures{minisign: signature}, minisignOnly(pubText)); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("checksum tampering error=%v", err)
	}
	if _, err := verifySelectedAgentRelease(selected, archive[:len(archive)-1], agentReleaseSignatures{minisign: signature}, minisignOnly(pubText)); err == nil || !strings.Contains(err.Error(), "size mismatch") {
		t.Fatalf("short archive error=%v", err)
	}
	if _, err := verifySelectedAgentRelease(selected, archive, agentReleaseSignatures{minisign: []byte("not a minisign signature")}, minisignOnly(pubText)); err == nil || !strings.Contains(err.Error(), "signature verification failed") {
		t.Fatalf("invalid signature error=%v", err)
	}

	wrongManifest, wrongArchive, wrongBinding, wrongPub, _ := agentReleaseFixture(t, target, "cenvero-fleet fleet-agent v9.9.9 linux-amd64")
	wrongSelected, err := selectAgentRelease("v1.2.3", target, wrongManifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifySelectedAgentRelease(wrongSelected, wrongArchive, agentReleaseSignatures{minisign: wrongBinding}, minisignOnly(wrongPub)); err == nil || !strings.Contains(err.Error(), "signature binding mismatch") {
		t.Fatalf("wrong trusted comment error=%v", err)
	}
	badChecksumManifest := update.Manifest{AgentBinaries: map[string]map[string]update.BinaryInfo{
		"v1.2.3": {target.name: selected.info},
	}}
	badChecksumEntry := badChecksumManifest.AgentBinaries["v1.2.3"][target.name]
	badChecksumEntry.SHA256 = strings.Repeat("z", sha256.Size*2)
	badChecksumManifest.AgentBinaries["v1.2.3"][target.name] = badChecksumEntry
	if _, err := selectAgentRelease("v1.2.3", target, badChecksumManifest); err == nil || !strings.Contains(err.Error(), "invalid checksum") {
		t.Fatalf("malformed checksum metadata error=%v", err)
	}
	if _, err := selectAgentRelease("v1.2.3", target, update.Manifest{AgentBinaries: map[string]map[string]update.BinaryInfo{"v1.2.3": {}}}); err == nil || !strings.Contains(err.Error(), "missing target") {
		t.Fatalf("missing target error=%v", err)
	}

	badManifest := manifest
	entry := badManifest.AgentBinaries["v1.2.3"][target.name]
	entry.URL = "https://example.com/agent.tar.gz"
	badManifest.AgentBinaries["v1.2.3"][target.name] = entry
	if _, err := selectAgentRelease("v1.2.3", target, badManifest); err == nil {
		t.Fatal("unbound manifest URL unexpectedly accepted")
	}
}

func TestFetchVerifiedAgentReleaseStopsBeforeArtifactOnInvalidManifest(t *testing.T) {
	manifest := update.Manifest{AgentBinaries: map[string]map[string]update.BinaryInfo{"v1.2.3": {}}}
	manifestData, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRemoteOutputRunner{uname: "Linux\nx86_64\n", manifest: manifestData}
	_, err = fetchVerifiedAgentReleaseWithKeys(context.Background(), runner, BootstrapAgentRelease{Version: "v1.2.3"}, minisignOnly("invalid key never reached"))
	if err == nil || !strings.Contains(err.Error(), "missing target") {
		t.Fatalf("error=%v, want missing target", err)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("calls=%d, want uname and manifest only: %#v", len(runner.calls), runner.calls)
	}
}

func TestRemoteAgentDownloadCommandFallsBackFromWgetToCurl(t *testing.T) {
	testutil.NeedPOSIXShell(t)
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "wget"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	curlScript := `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-o" ]; then
    shift
    printf 'remote-payload' > "$1"
    exit 0
  fi
  shift
done
exit 2
`
	if err := os.WriteFile(filepath.Join(binDir, "curl"), []byte(curlScript), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", buildRemoteAgentDownloadCommand("https://example.com/artifact", 1<<20))
	cmd.Env = append(os.Environ(), "PATH="+binDir+":/usr/bin:/bin")
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("remote downloader shell failed: %v", err)
	}
	if string(output) != "remote-payload" {
		t.Fatalf("output=%q, want curl fallback payload", output)
	}
}

func TestRemoteAgentDownloadCommandPrefersSuccessfulWget(t *testing.T) {
	testutil.NeedPOSIXShell(t)
	binDir := t.TempDir()
	curlMarker := filepath.Join(t.TempDir(), "curl-called")
	wgetScript := `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-O" ]; then
    shift
    printf 'wget-payload' > "$1"
    exit 0
  fi
  shift
done
exit 2
`
	if err := os.WriteFile(filepath.Join(binDir, "wget"), []byte(wgetScript), 0o755); err != nil {
		t.Fatal(err)
	}
	curlScript := "#!/bin/sh\nprintf called > \"$CURL_MARKER\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "curl"), []byte(curlScript), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", buildRemoteAgentDownloadCommand("https://example.com/artifact", 1<<20))
	cmd.Env = append(os.Environ(), "PATH="+binDir+":/usr/bin:/bin", "CURL_MARKER="+curlMarker)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("remote downloader shell failed: %v", err)
	}
	if string(output) != "wget-payload" {
		t.Fatalf("output=%q, want wget payload", output)
	}
	if _, err := os.Stat(curlMarker); !os.IsNotExist(err) {
		t.Fatalf("curl ran after successful wget, stat error=%v", err)
	}
}

func TestRemoteAgentDownloadCommandRetriesBusyBoxCompatibleWget(t *testing.T) {
	testutil.NeedPOSIXShell(t)
	binDir := t.TempDir()
	countPath := filepath.Join(t.TempDir(), "wget-count")
	curlMarker := filepath.Join(t.TempDir(), "curl-called")
	wgetScript := `#!/bin/sh
out=
while [ "$#" -gt 0 ]; do
  case "$1" in
    -q) shift ;;
    -T) shift 2 ;;
    -O) out=$2; shift 2 ;;
    https://*) shift ;;
    *) exit 64 ;;
  esac
done
count=0
if [ -f "$COUNT_PATH" ]; then count=$(cat "$COUNT_PATH"); fi
count=$((count + 1))
printf '%s' "$count" > "$COUNT_PATH"
if [ "$count" -lt 3 ]; then exit 1; fi
printf 'busybox-wget-payload' > "$out"
`
	if err := os.WriteFile(filepath.Join(binDir, "wget"), []byte(wgetScript), 0o755); err != nil {
		t.Fatal(err)
	}
	curlScript := "#!/bin/sh\nprintf called > \"$CURL_MARKER\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "curl"), []byte(curlScript), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", buildRemoteAgentDownloadCommand("https://example.com/artifact", 1<<20))
	cmd.Env = append(os.Environ(), "PATH="+binDir+":/usr/bin:/bin", "COUNT_PATH="+countPath, "CURL_MARKER="+curlMarker)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("BusyBox-compatible wget retry shell failed: %v", err)
	}
	if string(output) != "busybox-wget-payload" {
		t.Fatalf("output=%q, want BusyBox-compatible wget payload", output)
	}
	attempts, err := os.ReadFile(countPath)
	if err != nil || string(attempts) != "3" {
		t.Fatalf("wget attempts=%q, err=%v, want 3", attempts, err)
	}
	if _, err := os.Stat(curlMarker); !os.IsNotExist(err) {
		t.Fatalf("curl ran after third wget attempt succeeded, stat error=%v", err)
	}
}

func TestRemoteAgentDownloadCommandRejectsOversizedPayloadAndCleansTemp(t *testing.T) {
	testutil.NeedPOSIXShell(t)
	binDir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "target-temp-path")
	wgetScript := `#!/bin/sh
out=
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-O" ]; then
    shift
    out=$1
    break
  fi
  shift
done
printf '%s' "$out" > "$RECORD_PATH"
dd if=/dev/zero of="$out" bs=1024 count=8 2>/dev/null
`
	if err := os.WriteFile(filepath.Join(binDir, "wget"), []byte(wgetScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "curl"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", buildRemoteAgentDownloadCommandWithTimeout("https://example.com/oversized", 512, 5))
	cmd.Env = append(os.Environ(), "PATH="+binDir+":/usr/bin:/bin", "RECORD_PATH="+marker)
	if output, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("oversized target download unexpectedly succeeded: %q", output)
	}
	tmpPath, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("read recorded target temp path: %v", err)
	}
	if _, err := os.Stat(string(tmpPath)); !os.IsNotExist(err) {
		t.Fatalf("target temp file was not removed, stat error=%v", err)
	}
}

func TestRemoteAgentDownloadCommandAppliesSharedDeadline(t *testing.T) {
	testutil.NeedPOSIXShell(t)
	binDir := t.TempDir()
	wgetScript := `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-O" ]; then
    shift
    printf '%s' "$1" > "$RECORD_PATH"
    break
  fi
  shift
done
exec sleep 10
`
	if err := os.WriteFile(filepath.Join(binDir, "wget"), []byte(wgetScript), 0o755); err != nil {
		t.Fatal(err)
	}
	curlScript := "#!/bin/sh\nprintf called > \"$CURL_MARKER\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "curl"), []byte(curlScript), 0o755); err != nil {
		t.Fatal(err)
	}
	// The deadline runs from before wget starts. On a loaded machine wget may
	// not have recorded its temp file when a one-second deadline ends, which
	// leaves no interrupted download to check, so such an attempt is repeated
	// with a longer deadline. Every other check applies to every attempt.
	for _, deadline := range []int{1, 2, 4} {
		markers := t.TempDir()
		curlMarker := filepath.Join(markers, "curl-called")
		tmpMarker := filepath.Join(markers, "target-temp-path")
		cmd := exec.Command("/bin/sh", "-c", buildRemoteAgentDownloadCommandWithTimeout("https://example.com/trickle", 1<<20, deadline))
		cmd.Env = append(os.Environ(), "PATH="+binDir+":/usr/bin:/bin", "CURL_MARKER="+curlMarker, "RECORD_PATH="+tmpMarker)
		started := time.Now()
		if output, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("trickling target download unexpectedly succeeded: %q", output)
		}
		limit := time.Duration(deadline+3) * time.Second
		if elapsed := time.Since(started); elapsed > limit {
			t.Fatalf("shared target download deadline of %ds took %s, want <= %s", deadline, elapsed, limit)
		}
		if _, err := os.Stat(curlMarker); !os.IsNotExist(err) {
			t.Fatalf("curl fallback ran after the shared deadline, stat error=%v", err)
		}
		tmpPath, err := os.ReadFile(tmpMarker)
		if errors.Is(err, os.ErrNotExist) || (err == nil && len(tmpPath) == 0) {
			t.Logf("wget had not recorded its temp file within the %ds deadline; retrying with a longer one", deadline)
			continue
		}
		if err != nil {
			t.Fatalf("read recorded target temp path: %v", err)
		}
		if _, err := os.Stat(string(tmpPath)); !os.IsNotExist(err) {
			t.Fatalf("interrupted target temp file was not removed, stat error=%v", err)
		}
		return
	}
	t.Fatal("wget never recorded its temp file within the shared target download deadline")
}

func TestAutoInstallReleaseDefersArtifactDownloadToSSHExecutor(t *testing.T) {
	oldVersion := version.Version
	version.Version = "v1.2.3"
	t.Cleanup(func() { version.Version = oldVersion })

	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatal(err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if err := app.AddServer(ServerRecord{Name: "remote-release", Address: "192.0.2.70", Port: 5911, Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	executor := &failingAgentInstallExecutor{err: errors.New("stop after request capture")}
	app.BootstrapExecutor = executor
	err = app.AutoInstallAgentContext(context.Background(), "remote-release", "root", "", "password", 22, false)
	if err == nil || len(executor.requests) != 1 {
		t.Fatalf("error=%v requests=%d", err, len(executor.requests))
	}
	req := executor.requests[0]
	if req.AgentRelease == nil || req.AgentRelease.Version != "v1.2.3" || !strings.HasSuffix(req.AgentRelease.DestinationPath, ".bin") {
		t.Fatalf("release request=%+v", req.AgentRelease)
	}
	for _, upload := range req.Uploads {
		if upload.Path == req.AgentRelease.DestinationPath || strings.Contains(upload.Path, "-amd64.bin") || strings.Contains(upload.Path, "-arm64.bin") || strings.Contains(upload.Path, "-armv7.bin") {
			t.Fatalf("controller pre-uploaded a release binary: %+v", upload)
		}
	}
	if !strings.Contains(req.RunCommand, ".sh") {
		t.Fatalf("missing install command: %s", req.RunCommand)
	}
	script := string(req.Uploads[len(req.Uploads)-1].Content)
	if !strings.Contains(script, req.AgentRelease.DestinationPath) || strings.Contains(script, "AMD64_BIN") {
		t.Fatalf("install script is not single-binary: %s", script)
	}
}

func agentTestArchive(t *testing.T, binary []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "fleet-agent", Mode: 0o755, Size: int64(len(binary)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(binary); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type failingAgentInstallExecutor struct {
	requests []BootstrapRequest
	err      error
}

func (f *failingAgentInstallExecutor) Bootstrap(_ context.Context, req BootstrapRequest) error {
	f.requests = append(f.requests, req)
	return f.err
}

func TestAutoInstallAgentPreservesPortAndRecordsFailure(t *testing.T) {
	oldVersion := version.Version
	version.Version = "dev"
	t.Cleanup(func() { version.Version = oldVersion })

	putDevAgentOnPath(t)

	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatal(err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if err := app.AddServer(ServerRecord{Name: "herm", Address: "91.99.197.39", Port: 5911, Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}

	executor := &failingAgentInstallExecutor{err: errors.New("remote unavailable")}
	app.BootstrapExecutor = executor
	const password = "do-not-persist-this-password"
	err = app.AutoInstallAgentContext(context.Background(), "herm", "ubuntu", "", password, 2200, true)
	if err == nil || !strings.Contains(err.Error(), "remote unavailable") {
		t.Fatalf("AutoInstallAgentContext() error=%v", err)
	}
	if len(executor.requests) != 1 {
		t.Fatalf("bootstrap requests=%d, want 1", len(executor.requests))
	}
	req := executor.requests[0]
	if req.Port != 2200 {
		t.Fatalf("bootstrap login port=%d, want 2200", req.Port)
	}
	serviceUnit := string(req.Uploads[0].Content)
	if !strings.Contains(serviceUnit, "0.0.0.0:5911") {
		t.Fatalf("service unit did not preserve configured agent port: %s", serviceUnit)
	}

	stored, err := app.GetServer("herm")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Port != 5911 || stored.Agent.LoginPort != 2200 || stored.Agent.LoginUser != "ubuntu" || !stored.Agent.UseSudo {
		t.Fatalf("failed install lost retry metadata: %+v", stored)
	}
	if stored.Agent.Managed || stored.Agent.Status != "failed" || !strings.Contains(stored.Agent.LastError, "remote unavailable") {
		t.Fatalf("failed install state=%+v", stored.Agent)
	}
	recordData, err := os.ReadFile(filepath.Join(configDir, "servers", "herm.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(recordData), password) {
		t.Fatal("login password was persisted in the server record")
	}
}

func TestAutoInstallAgentAuditFailureDoesNotMisclassifyInstall(t *testing.T) {
	oldVersion := version.Version
	version.Version = "dev"
	t.Cleanup(func() { version.Version = oldVersion })

	putDevAgentOnPath(t)

	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatal(err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if err := app.AddServer(ServerRecord{Name: "audit-node", Address: "192.0.2.60", Port: 3022, Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	app.BootstrapExecutor = &fakeBootstrapExecutor{}
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	app.AuditLog = logs.NewAuditLog(filepath.Join(blocker, "audit.log"))

	err = app.AutoInstallAgentContext(context.Background(), "audit-node", "root", "", "", 22, false)
	var completionErr *AgentInstallCompletionError
	if !errors.As(err, &completionErr) || !completionErr.ManagedStateSaved {
		t.Fatalf("error=%v, want managed-state-saved completion error", err)
	}
	stored, getErr := app.GetServer("audit-node")
	if getErr != nil {
		t.Fatal(getErr)
	}
	if !stored.Agent.Managed || stored.Agent.Status != "managed" {
		t.Fatalf("audit failure misclassified successful install: %+v", stored.Agent)
	}
}

// putDevAgentOnPath makes a fleet-agent the only program on PATH, for the
// installs of a development build. Windows finds it there by its extension
// only.
func putDevAgentOnPath(t *testing.T) {
	t.Helper()
	name := "fleet-agent"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, name), testutil.LinuxProgram(), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
}

func newAgentInstallTestApp(t *testing.T, name string) *App {
	t.Helper()
	oldVersion := version.Version
	version.Version = "dev"
	t.Cleanup(func() { version.Version = oldVersion })
	putDevAgentOnPath(t)
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := Initialize(InitOptions{
		ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatal(err)
	}
	app, err := Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	if err := app.AddServer(ServerRecord{Name: name, Address: "192.0.2.80", Port: 2222, Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	return app
}

// FND-0330: a failed install whose error carries the target's raw stderr (a
// byte that is not UTF-8, escapes, long multibyte text) must not make the
// record, or the fleet listing, unreadable.
func TestAutoInstallFailureWithHostileStderrKeepsFleetReadable(t *testing.T) {
	app := newAgentInstallTestApp(t, "hostile")
	app.BootstrapExecutor = &failingAgentInstallExecutor{err: errors.New(hostileRecordText())}
	if err := app.AutoInstallAgentContext(context.Background(), "hostile", "root", "", "", 22, false); err == nil {
		t.Fatal("AutoInstallAgentContext() succeeded")
	}
	servers, err := app.ListServersStrict()
	if err != nil || len(servers) != 1 {
		t.Fatalf("ListServersStrict() = %d servers, %v", len(servers), err)
	}
	stored := servers[0].Agent
	if stored.Status != "failed" || !utf8.ValidString(stored.LastError) || len(stored.LastError) > maxServerRecordErrorBytes ||
		strings.ContainsRune(stored.LastError, '\x1b') || !strings.Contains(stored.LastError, `\xff`) {
		t.Fatalf("stored install state = %q (%d bytes)", stored.LastError, len(stored.LastError))
	}
	if err := app.RemoveServerWithOptions("hostile", RemoveOptions{Force: true}); err != nil {
		t.Fatalf("remove --force after a failed install: %v", err)
	}
}

// FND-0331: once the install script was handed to the target, a failure (a
// cancel, a dropped connection, a failing step) leaves the agent managed, so
// that server remove tears down whatever the script got done. A failure
// before that point still leaves nothing to tear down.
func TestAutoInstallFailureAfterScriptStartKeepsAgentManaged(t *testing.T) {
	app := newAgentInstallTestApp(t, "started")
	app.BootstrapExecutor = &failingAgentInstallExecutor{err: &bootstrapRunError{err: context.Canceled}}
	err := app.AutoInstallAgentContext(context.Background(), "started", "root", "", "", 22, false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("AutoInstallAgentContext() error = %v, want the cancel", err)
	}
	stored, err := app.GetServer("started")
	if err != nil {
		t.Fatal(err)
	}
	if !stored.Agent.Managed || stored.Agent.Status != "failed" {
		t.Fatalf("agent state after a failure inside the install script = %+v, want managed so remove tears it down", stored.Agent)
	}

	app.BootstrapExecutor = &failingAgentInstallExecutor{err: errors.New("ssh: handshake failed")}
	if err := app.AutoInstallAgentContext(context.Background(), "started", "root", "", "", 22, false); err == nil {
		t.Fatal("AutoInstallAgentContext() succeeded")
	}
	stored, err = app.GetServer("started")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Agent.Managed {
		t.Fatalf("agent state after a failure before the script ran = %+v, want unmanaged", stored.Agent)
	}
}

// FND-0334: the manual steps start an agent that can accept the controller.
func TestAgentInstallInstructionsInstallControllerKey(t *testing.T) {
	text := AgentInstallInstructions(ServerRecord{Name: "manual", Port: 5911}, transport.ModeDirect)
	for _, want := range []string{
		"fleet-agent serve --listen 0.0.0.0:5911 --authorized-keys /var/lib/cenvero-fleet-agent/authorized_keys",
		"fleet key export-pub",
		"ensure port 5911 is reachable",
		"fleet server reconnect manual",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("instructions lack %q:\n%s", want, text)
		}
	}
}

// oversizedArchiveRunner plays a target that claims a release archive far
// larger than any real one and cannot hash it, so the controller would read
// it back.
type oversizedArchiveRunner struct {
	manifest []byte
	calls    []string
}

func (r *oversizedArchiveRunner) Output(_ context.Context, command string, limit int64) ([]byte, error) {
	r.calls = append(r.calls, command)
	switch {
	case command == "uname -s && uname -m":
		return []byte("Linux\nx86_64\n"), nil
	case strings.Contains(command, update.DefaultManifestURL):
		return r.manifest, nil
	case strings.Contains(command, ".minisig"):
		return []byte("signature"), nil
	case strings.HasPrefix(command, "cat "), strings.Contains(command, ".tar.gz"):
		if limit > maxAgentArchiveReadbackBytes {
			return nil, fmt.Errorf("controller would buffer up to %d bytes: %s", limit, command)
		}
		return []byte(agentDigestsUnavailable + "\n"), nil
	}
	return nil, fmt.Errorf("unexpected remote command: %s", command)
}

// FND-0335: the controller does not read back an archive whose size, taken
// from the target-downloaded manifest, is beyond any real release.
func TestAgentReleaseReadbackIsBoundedByTheController(t *testing.T) {
	target := agentLinuxTargets[0]
	url := "https://github.com/cenvero/cenvero-fleet/releases/download/v1.2.3/fleet-agent_1.2.3_linux_" + target.arch + ".tar.gz"
	manifest := update.Manifest{AgentBinaries: map[string]map[string]update.BinaryInfo{
		"v1.2.3": {target.name: {URL: url, Signature: url + ".minisig", SHA256: strings.Repeat("ab", 32), Size: 500 << 20}},
	}}
	manifestData, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}

	staged := &oversizedArchiveRunner{manifest: manifestData}
	_, _, err = acquireVerifiedAgentRelease(context.Background(), staged, BootstrapAgentRelease{Version: "1.2.3", DestinationPath: "/tmp/cenvero-x/agent.bin"}, "/tmp/cenvero-x", minisignOnly("unused"))
	if err == nil || !strings.Contains(err.Error(), "reads back") {
		t.Fatalf("acquireVerifiedAgentRelease() error = %v, want the readback bound", err)
	}
	for _, call := range staged.calls {
		if strings.HasPrefix(call, "cat ") {
			t.Fatalf("controller read the archive back: %q", call)
		}
	}

	direct := &oversizedArchiveRunner{manifest: manifestData}
	if _, err := fetchVerifiedAgentReleaseWithKeys(context.Background(), direct, BootstrapAgentRelease{Version: "1.2.3"}, minisignOnly("unused")); err == nil || !strings.Contains(err.Error(), "reads back") {
		t.Fatalf("fetchVerifiedAgentReleaseWithKeys() error = %v, want the readback bound", err)
	}
}

// FND-0332: one failed probe after the teardown started is not proof that
// the agent is gone.
func TestTeardownViaConnectionNeedsTheAgentGoneNotOneFailedProbe(t *testing.T) {
	rig := newTeardownRig(t, 0, false)
	dial := rig.app.NetworkDialContext
	var failedOnce bool
	rig.app.NetworkDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if _, err := os.Stat(rig.argsPath); err == nil && !failedOnce {
			failedOnce = true
			return nil, errors.New("i/o timeout")
		}
		return dial(ctx, network, addr)
	}
	record, err := rig.app.GetServer("box")
	if err != nil {
		t.Fatal(err)
	}
	started, err := rig.app.TeardownAgentViaConnection(context.Background(), record)
	if !started || err == nil || !strings.Contains(err.Error(), "still answers") {
		t.Fatalf("started=%v err=%v, want the agent reported as still answering", started, err)
	}
}

// FND-0332: a probe cut short by the caller's cancel is not proof either.
func TestTeardownViaConnectionCancelIsNotSuccess(t *testing.T) {
	rig := newTeardownRig(t, 0, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dial := rig.app.NetworkDialContext
	rig.app.NetworkDialContext = func(dctx context.Context, network, addr string) (net.Conn, error) {
		if _, err := os.Stat(rig.argsPath); err == nil {
			cancel()
			return nil, dctx.Err()
		}
		return dial(dctx, network, addr)
	}
	record, err := rig.app.GetServer("box")
	if err != nil {
		t.Fatal(err)
	}
	started, err := rig.app.TeardownAgentViaConnection(ctx, record)
	if !started || !errors.Is(err, context.Canceled) {
		t.Fatalf("started=%v err=%v, want the cancel reported", started, err)
	}
}

// FND-0333: a teardown that completed but could not be audited still removes
// the record, and is not reported as a failed teardown.
func TestRemoveServerAfterTeardownAuditFailureRemovesRecord(t *testing.T) {
	rig := newTeardownRig(t, 0, true)
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	rig.app.AuditLog = logs.NewAuditLog(filepath.Join(blocker, "audit.log"))

	err := rig.app.RemoveServer("box")
	var auditErr *AgentTeardownAuditError
	if !errors.As(err, &auditErr) {
		t.Fatalf("RemoveServer() error = %v, want the audit failure reported", err)
	}
	if strings.Contains(err.Error(), "teardown on \"box\" failed") || strings.Contains(err.Error(), "--force") {
		t.Fatalf("a completed teardown was reported as failed: %v", err)
	}
	if rig.serverExists(t) {
		t.Fatal("server record kept although its agent was torn down")
	}
}

// FND-0331: the SSH executor tells a failure of the install script itself
// apart from one before the script was sent (here: the staging directory).
func TestSSHBootstrapExecutorMarksRunCommandFailures(t *testing.T) {
	const dir = "/tmp/cenvero-0123456789abcdef"
	for _, tc := range []struct {
		name    string
		failing string // command prefix that exits 1
		wantRun bool
	}{
		{name: "script fails", failing: "/bin/sh ", wantRun: true},
		{name: "staging fails", failing: "umask 077", wantRun: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clientConn, _ := startBootstrapTestSSHServer(t, func(_ *ssh.ServerConn, channels <-chan ssh.NewChannel) error {
				for newChannel := range channels {
					channel, requests, err := newChannel.Accept()
					if err != nil {
						return err
					}
					request, ok := <-requests
					if !ok || request.Type != "exec" {
						_ = channel.Close()
						return fmt.Errorf("expected exec request")
					}
					var payload struct{ Command string }
					if err := ssh.Unmarshal(request.Payload, &payload); err != nil {
						_ = channel.Close()
						return err
					}
					_ = request.Reply(true, nil)
					_, _ = io.Copy(io.Discard, channel)
					status := uint32(0)
					if strings.HasPrefix(payload.Command, tc.failing) {
						status = 1
					}
					_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
					_ = channel.Close()
				}
				return nil
			})
			executor := sshBootstrapExecutor{networkDialContext: func(context.Context, string, string) (net.Conn, error) { return clientConn, nil }}
			req := bootstrapTestRequest(t)
			req.StagingDir = dir
			req.Uploads = []BootstrapUpload{{Path: dir + "/install.sh", Mode: 0o700, Content: []byte("true\n")}}
			req.RunCommand = "/bin/sh " + shellQuote(dir+"/install.sh")
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			err := executor.Bootstrap(ctx, req)
			if err == nil {
				t.Fatal("Bootstrap() succeeded")
			}
			var runErr *bootstrapRunError
			if got := errors.As(err, &runErr); got != tc.wantRun {
				t.Fatalf("Bootstrap() error %v: marked as a script failure = %v, want %v", err, got, tc.wantRun)
			}
		})
	}
}

// The repository was renamed: releases from before that keep its former name
// in the manifest, and no other repository is accepted.
func TestSelectAgentReleaseKnowsBothRepositoryNames(t *testing.T) {
	t.Parallel()
	target, err := agentTargetForUname("Linux", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	manifest, _, _, _, _ := agentReleaseFixture(t, target, "")
	entry := manifest.AgentBinaries["v1.2.3"][target.name]
	path := strings.TrimPrefix(entry.URL, "https://github.com/cenvero/cenvero-fleet/")
	for _, tc := range []struct {
		url, signature string
		ok             bool
	}{
		{"https://github.com/cenvero/cenvero-fleet/" + path, "https://github.com/cenvero/cenvero-fleet/" + path + ".minisig", true},
		{"https://github.com/cenvero/fleet/" + path, "https://github.com/cenvero/fleet/" + path + ".minisig", true},
		{"https://github.com/cenvero/fleet/" + path, "https://github.com/cenvero/cenvero-fleet/" + path + ".minisig", false},
		{"https://github.com/cenvero/other/" + path, "https://github.com/cenvero/other/" + path + ".minisig", false},
	} {
		entry.URL, entry.Signature = tc.url, tc.signature
		manifest.AgentBinaries["v1.2.3"][target.name] = entry
		if _, err := selectAgentRelease("1.2.3", target, manifest); (err == nil) != tc.ok {
			t.Errorf("%s with %s: err = %v, want accepted = %v", tc.url, tc.signature, err, tc.ok)
		}
	}
}
