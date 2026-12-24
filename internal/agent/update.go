// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"time"

	"github.com/cenvero/fleet/internal/update"
	"github.com/cenvero/fleet/internal/version"
	"github.com/cenvero/fleet/pkg/proto"
)

type UpdateOperation struct {
	Result   proto.UpdateApplyResult
	Finalize func() error
}

type Updater interface {
	Apply(context.Context, proto.UpdateApplyPayload) (UpdateOperation, error)
}

type managedUpdater struct {
	Runner         commandRunner
	ExecutablePath string
	ConfigDir      string
	// SigningPublicKey overrides the embedded minisign key; empty uses the
	// embedded default. Set only in tests.
	SigningPublicKey string
	// SigningMLDSA87Keys does the same for the ML-DSA-87 keys.
	SigningMLDSA87Keys []update.TrustedKey
	FetchManifest      func(context.Context, string) (update.Manifest, error)
	DownloadURL        func(context.Context, string) ([]byte, error)
	// GOOS overrides runtime.GOOS for the restart decision. Set only in tests.
	GOOS string
	// CurrentVersion overrides version.Version. Set only in tests.
	CurrentVersion string
}

func defaultUpdater() Updater {
	return managedUpdater{Runner: execRunner{}}
}

func (u managedUpdater) Apply(ctx context.Context, payload proto.UpdateApplyPayload) (UpdateOperation, error) {
	executablePath := u.ExecutablePath
	if executablePath == "" {
		path, err := os.Executable()
		if err != nil {
			return UpdateOperation{}, err
		}
		executablePath = path
	}

	configDir := u.ConfigDir
	if configDir == "" {
		configDir = agentConfigDir()
	}

	// On Linux a managed agent is restarted after the update. Check the
	// controller-supplied service name before anything is installed: refusing
	// it afterwards would report a failed update while the new binary sits on
	// disk, the old process keeps running, and the operator never learns the
	// backup path.
	goos := u.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	restart := payload.ServiceName != "" && goos == "linux"
	if restart {
		if err := checkRestartServiceName(payload.ServiceName); err != nil {
			return UpdateOperation{}, err
		}
	}

	currentVersion := version.Version
	if u.CurrentVersion != "" {
		currentVersion = u.CurrentVersion
	}
	if currentVersion == "dev" {
		currentVersion = ""
	}
	result, err := update.Apply(ctx, update.ApplyOptions{
		ManifestURL:        payload.ManifestURL,
		Channel:            payload.Channel,
		ConfigDir:          configDir,
		ExecutablePath:     executablePath,
		CurrentVersion:     currentVersion,
		AgentBinary:        true,
		AllowDowngrade:     payload.AllowDowngrade,
		SigningPublicKey:   u.SigningPublicKey,
		SigningMLDSA87Keys: u.SigningMLDSA87Keys,
		FetchManifest:      u.FetchManifest,
		DownloadURL:        u.DownloadURL,
	})
	if err != nil {
		return UpdateOperation{}, err
	}

	op := UpdateOperation{
		Result: proto.UpdateApplyResult{
			Channel:           result.Channel,
			CurrentVersion:    result.CurrentVersion,
			Version:           result.Version,
			BackupPath:        result.BackupPath,
			RollbackState:     result.RollbackState,
			ReleaseNotesURL:   result.ReleaseNotesURL,
			Applied:           result.Applied,
			SHA256Verified:    result.SHA256Verified,
			SignatureVerified: result.SignatureVerified,
			ServiceName:       payload.ServiceName,
		},
	}

	if result.Applied && restart {
		if err := u.scheduleRestart(payload.ServiceName); err != nil {
			// The new binary is installed and its rollback state written, so
			// report the update as done with the restart left to the operator
			// (the controller shows it as delivered, pending activation)
			// instead of an error, which would drop this result.
			fmt.Fprintf(os.Stderr, "fleet-agent: installed %s, but could not schedule the restart of %s: %v (restart the service to run it)\n",
				result.Version, payload.ServiceName, err)
		} else {
			op.Result.RestartScheduled = true
		}
	}
	return op, nil
}

// checkRestartServiceName refuses a service name that is not a plain systemd
// unit name.
func checkRestartServiceName(serviceName string) error {
	// Validate the controller-supplied service name before it reaches
	// systemd-run/systemctl. These run via exec (no shell), so the risk is not
	// shell metacharacters but OPTION INJECTION: a name like "--no-block" or
	// "-H" would be parsed as a flag by systemctl. validServiceName allows only
	// the systemd unit charset and no leading '-', so the value cannot be an
	// option or carry a metacharacter and is safe to pass as a bare argument.
	if !validServiceName.MatchString(serviceName) {
		return &RPCError{
			Code:    "invalid_service_name",
			Message: "service name must be a valid systemd unit name and may not start with '-'",
		}
	}
	return nil
}

// scheduleRestart asks systemd to restart serviceName a second from now, once
// this reply is on its way.
func (u managedUpdater) scheduleRestart(serviceName string) error {
	if err := checkRestartServiceName(serviceName); err != nil {
		return err
	}
	if u.Runner == nil {
		u.Runner = execRunner{}
	}
	unitName := fmt.Sprintf("cenvero-fleet-agent-update-%d", time.Now().UTC().UnixNano())
	output, err := u.Runner.Run(
		context.Background(),
		"systemd-run",
		"--quiet",
		"--unit", unitName,
		"--on-active=1s",
		"systemctl", "restart", serviceName,
	)
	if err != nil {
		return &RPCError{
			Code:    "agent_restart_failed",
			Message: nonEmptyCommandMessage(output, err),
		}
	}
	return nil
}

// agentDirName is the agent's own directory inside the user's home.
const agentDirName = ".cenvero-fleet-agent"

// agentConfigDir is the agent's own directory: always an absolute path, or ""
// when the user has no home directory.
//
// systemd starts a system service without HOME. The agent then used to put its
// files under the working directory, which is "/" for such a service. A
// directory that is already there stays in use, so an update does not leave its
// contents behind; otherwise the home directory comes from the user database.
// Any other working directory may belong to somebody else and is never used.
func agentConfigDir() string {
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		return filepath.Join(home, agentDirName)
	}
	if dir := existingInRootWorkingDir(agentDirName); dir != "" {
		return dir
	}
	if u, err := user.Current(); err == nil && filepath.IsAbs(u.HomeDir) {
		return filepath.Join(u.HomeDir, agentDirName)
	}
	return ""
}

// existingInRootWorkingDir returns "/"+name when the working directory is "/"
// and holds name, else "".
func existingInRootWorkingDir(name string) string {
	if cwd, err := os.Getwd(); err != nil || cwd != "/" {
		return ""
	}
	if _, err := os.Lstat("/" + name); err != nil {
		return ""
	}
	return "/" + name
}
