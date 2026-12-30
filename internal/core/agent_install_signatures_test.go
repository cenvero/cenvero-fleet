// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"context"
	"crypto/mldsa"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/update"
)

func minisignOnly(publicKey string) agentReleaseKeys {
	return agentReleaseKeys{minisign: []string{publicKey}}
}

func newReleaseMLDSA87Key(t *testing.T) (*mldsa.PrivateKey, update.TrustedKey) {
	t.Helper()
	key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	public := key.PublicKey().Bytes()
	return key, update.TrustedKey{
		ID: update.MLDSA87KeyID(public), Algorithm: update.AlgorithmMLDSA87,
		Status: update.KeyStatusCurrent, PublicKey: base64.StdEncoding.EncodeToString(public),
	}
}

// Once this build trusts an ML-DSA-87 release key, an agent archive is
// installed only with a valid ML-DSA-87 signature for this version and target
// beside its minisign one, whether it is verified on the target or here.
func TestAgentReleaseNeedsItsPostQuantumSignature(t *testing.T) {
	requirePOSIXShell(t)
	target := agentLinuxTargets[0]
	manifest, archive, signature, pubText, binary := digestReleaseFixture(t, target, "")
	key, trusted := newReleaseMLDSA87Key(t)
	otherKey, _ := newReleaseMLDSA87Key(t)
	const name = "fleet-agent_1.2.3_linux_amd64.tar.gz"
	sign := func(key *mldsa.PrivateKey, purpose, name string, content []byte) []byte {
		t.Helper()
		sig, err := update.SignPQ(key, purpose, name, content)
		if err != nil {
			t.Fatal(err)
		}
		return sig
	}
	keys := agentReleaseKeys{minisign: []string{pubText}, mldsa87: []update.TrustedKey{trusted}}
	noTools := []string{"b2sum", "openssl", "python3", "sha256sum", "shasum"}

	for caseName, tc := range map[string]struct {
		pq   []byte
		want string // the error; empty when the release is accepted
	}{
		"signed":                     {pq: sign(key, update.PurposeReleaseArchive, name, archive)},
		"no signature":               {want: "post-quantum signature"},
		"signed by another key":      {pq: sign(otherKey, update.PurposeReleaseArchive, name, archive), want: "is not trusted"},
		"signature of other content": {pq: sign(key, update.PurposeReleaseArchive, name, []byte("other")), want: "SHA-256 differs"},
		"signature of another version": {
			pq: sign(key, update.PurposeReleaseArchive, "fleet-agent_1.2.2_linux_amd64.tar.gz", archive), want: "ML-DSA-87 signature is for",
		},
		"signature of the controller": {
			pq: sign(key, update.PurposeReleaseArchive, "fleet_1.2.3_linux_amd64.tar.gz", archive), want: "ML-DSA-87 signature is for",
		},
	} {
		for where, broken := range map[string][]string{"on the target": nil, "read back": noTools} {
			t.Run(caseName+", "+where, func(t *testing.T) {
				serve := serveRelease(t, manifest, archive, signature)
				if tc.pq != nil {
					if err := os.WriteFile(filepath.Join(serve, name+update.PQSignatureSuffix), tc.pq, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				path := fakeTargetTools(t, serve, broken...) + ":/usr/bin:/bin"
				if broken == nil && !haveBLAKE2bTool(path) {
					t.Skip("no BLAKE2b-512 tool on the target's PATH here")
				}
				stage := t.TempDir()
				dest := filepath.Join(stage, "agent.bin")
				got, staged, err := acquireVerifiedAgentRelease(context.Background(), &shellTargetRunner{path: path},
					BootstrapAgentRelease{Version: "v1.2.3", DestinationPath: dest}, stage, keys)
				if tc.want != "" {
					if err == nil || !strings.Contains(err.Error(), tc.want) {
						t.Fatalf("err = %v, want %q", err, tc.want)
					}
					if _, err := os.Stat(dest); !os.IsNotExist(err) {
						t.Fatal("the binary of a refused release was staged")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if staged != (broken == nil) {
					t.Fatalf("staged = %v", staged)
				}
				if staged {
					if got, err = os.ReadFile(dest); err != nil {
						t.Fatal(err)
					}
				}
				if !bytes.Equal(got, binary) {
					t.Fatal("the binary differs from the released one")
				}
			})
		}
	}
}

// A release signed with any trusted minisign key is accepted, as the updater
// does while the release key is being replaced.
func TestAgentReleaseAcceptsEveryTrustedMinisignKey(t *testing.T) {
	target := agentLinuxTargets[0]
	manifest, archive, signature, pubText, _ := digestReleaseFixture(t, target, "")
	_, _, _, otherPub, _ := digestReleaseFixture(t, target, "")
	selected, err := selectAgentRelease("v1.2.3", target, manifest)
	if err != nil {
		t.Fatal(err)
	}
	signatures := agentReleaseSignatures{minisign: signature}
	if _, err := verifySelectedAgentRelease(selected, archive, signatures, agentReleaseKeys{minisign: []string{otherPub, pubText}}); err != nil {
		t.Fatalf("release signed with the second trusted key: %v", err)
	}
	if _, err := verifySelectedAgentRelease(selected, archive, signatures, agentReleaseKeys{}); err == nil {
		t.Fatal("a release was accepted without any trusted key")
	}
}

// The automatic install runs the same script as `server bootstrap`: it puts the
// host back after a failure, replaces the key list under the agent's lock and
// restarts an agent that is already running.
func TestAutoInstallRunsTheBootstrapScript(t *testing.T) {
	app := newAgentInstallTestApp(t, "web")
	executor := &failingAgentInstallExecutor{err: errors.New("stop after request capture")}
	app.BootstrapExecutor = executor
	if err := app.AutoInstallAgentContext(context.Background(), "web", "ubuntu", "", "", 22, true); err == nil || len(executor.requests) != 1 {
		t.Fatalf("AutoInstallAgentContext() = %v, %d requests", err, len(executor.requests))
	}
	req := executor.requests[0]
	uploads := map[string]string{}
	for _, upload := range req.Uploads {
		uploads[strings.TrimPrefix(upload.Path, req.StagingDir+"/")] = string(upload.Content)
	}
	cfg := resolvedBootstrapConfig{serviceName: defaultServiceName, useSudo: true, agentArchs: []string{"x86_64", "amd64"}}
	cfg.stageIn(req.StagingDir)
	server, err := app.GetServer("web")
	if err != nil {
		t.Fatal(err)
	}
	if want := buildBootstrapScript(server, cfg, true); uploads["install.sh"] != want {
		t.Fatalf("install script differs from the bootstrap script:\n%s", uploads["install.sh"])
	}
	for _, file := range []string{"agent.bin", "agent.service", "agent.keys"} {
		if uploads[file] == "" {
			t.Fatalf("%s was not uploaded", file)
		}
	}
}

// What changed on the record while the install ran is kept, and a server
// removed meanwhile is not brought back.
func TestAutoInstallKeepsChangesMadeDuringTheRun(t *testing.T) {
	app := newAgentInstallTestApp(t, "web")
	app.BootstrapExecutor = changingBootstrapExecutor{during: func() error {
		return app.UpdateServer("web", func(server *ServerRecord) error {
			server.Observed.AgentVersion = "v9.9.9"
			return nil
		})
	}}
	if err := app.AutoInstallAgentContext(context.Background(), "web", "root", "", "", 22, false); err != nil {
		t.Fatal(err)
	}
	server, err := app.GetServer("web")
	if err != nil {
		t.Fatal(err)
	}
	if server.Observed.AgentVersion != "v9.9.9" || !server.Agent.Managed || server.Agent.Status != "managed" || server.User != "root" {
		t.Fatalf("record after the install = %+v", server)
	}

	app.BootstrapExecutor = changingBootstrapExecutor{during: func() error {
		return app.RemoveServerWithOptions("web", RemoveOptions{Force: true})
	}}
	err = app.AutoInstallAgentContext(context.Background(), "web", "root", "", "", 22, false)
	var completionErr *AgentInstallCompletionError
	if !errors.As(err, &completionErr) || completionErr.ManagedStateSaved {
		t.Fatalf("install of a server removed meanwhile = %v", err)
	}
	if _, err := app.GetServer("web"); err == nil {
		t.Fatal("the install brought a removed server back")
	}
}
