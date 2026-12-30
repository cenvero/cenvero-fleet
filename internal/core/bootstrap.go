// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/version"
	"golang.org/x/crypto/ssh"
)

const (
	defaultAgentUser       = "cenvero-agent"
	defaultServiceName     = "cenvero-fleet-agent"
	defaultAgentBinDir     = "/opt/cenvero-fleet"
	defaultAgentBinaryPath = "/opt/cenvero-fleet/fleet-agent"
	defaultStateDir        = "/var/lib/cenvero-fleet-agent"
	defaultConfigDir       = "/etc/cenvero-fleet-agent"
	defaultDirectListen    = "0.0.0.0:2222"
)

func defaultDirectAuthorizedKeysPath() string {
	return TargetPathPOSIX.Join(defaultStateDir, "authorized_keys")
}

type BootstrapExecutor interface {
	Bootstrap(context.Context, BootstrapRequest) error
}

// BootstrapAgentRelease asks the SSH executor to have the target download the
// exact release matching Version, verify it on the controller, and stage the
// extracted binary at DestinationPath before RunCommand executes. With a
// StagingDir the archive stays on the target and the controller verifies its
// digests against the release signature (see acquireVerifiedAgentRelease).
type BootstrapAgentRelease struct {
	Version         string
	DestinationPath string
}

// maxRemoteErrorText bounds what is quoted of the output of a command that failed on a
// server.
const maxRemoteErrorText = 8 << 10

type BootstrapRequest struct {
	Address        string
	Port           int
	User           string
	PrivateKeyPath string
	// ExtraPrivateKeyPaths are further keys offered after PrivateKeyPath in
	// the same handshake: the controller's classical keys when the login key
	// is its post-quantum key, which a stock sshd may not accept (see
	// App.loginFallbackKeyPaths). A key that cannot be loaded is skipped.
	ExtraPrivateKeyPaths []string
	// ObserveKeyExchange, when set, is told the key exchange each login
	// negotiated.
	ObserveKeyExchange func(kex string)
	Password           string
	KnownHostsPath     string
	AcceptNewHostKey   bool
	// HostKeyChangedPrompt, when non-nil, makes the bootstrap host-key check
	// INTERACTIVE: a never-seen host is still pinned (TOFU), but a host whose key
	// no longer matches its pin invokes this prompt — returning true re-pins and
	// continues, false refuses. It takes precedence over AcceptNewHostKey. When
	// nil, the static AcceptNewHostKey behavior applies (refuse a changed key
	// unless the flag forces a re-pin).
	HostKeyChangedPrompt func(host, oldFP, newFP string) bool
	// ExpectedHostKey is App.ExpectedHostKey.
	ExpectedHostKey string
	AgentRelease    *BootstrapAgentRelease
	Uploads         []BootstrapUpload
	RunCommand      string
	// StagingDir, when set, is a fresh directory the executor creates owner-only
	// (mkdir -m 0700, failing if the name exists in any form) before uploading
	// anything, and removes afterwards. Every upload and the agent release
	// destination must lie directly inside it. The staged names are visible to
	// every local user on the target (the upload commands appear in the process
	// list), so staging directly in /tmp would let such a user plant a file there
	// for the login user — often root — to write the agent binary or install
	// script into, keep ownership of, and rewrite before it is installed or run.
	StagingDir string
	// Progress, when set, is told what the executor does now: InstallConnect,
	// InstallCopy, InstallStart.
	Progress func(stage string)
	// Output, when set, gets what RunCommand printed once it has succeeded.
	Output func([]byte)
}

// The stages of installing an agent, in this order.
const (
	InstallConnect = "connect" // signs in to the server
	InstallCopy    = "install" // the server gets the agent, verified
	InstallStart   = "start"   // the install script puts it in place and starts it
)

func (r BootstrapRequest) progress(stage string) {
	if r.Progress != nil {
		r.Progress(stage)
	}
}

// remoteStagingDir names the private directory a bootstrap, agent install or
// teardown stages its files in on the target (see BootstrapRequest.StagingDir).
func remoteStagingDir(token string) string { return "/tmp/cenvero-" + token }

// buildStagingDirCommand creates dir owner-only. mkdir never reuses or follows
// an existing entry, so the command fails if anyone created that name first.
func buildStagingDirCommand(dir string) string {
	return "umask 077 && mkdir -m 0700 -- " + shellQuote(dir)
}

// validateStagingLayout checks that, when a request names a staging directory,
// every file it stages lies directly inside it.
func validateStagingLayout(req BootstrapRequest) error {
	dir := req.StagingDir
	if dir == "" {
		return nil
	}
	if !TargetPathPOSIX.IsAbs(dir) || TargetPathPOSIX.Clean(dir) != dir || TargetPathPOSIX.IsRoot(dir) {
		return fmt.Errorf("invalid bootstrap staging directory %q", dir)
	}
	inside := func(p string) error {
		if TargetPathPOSIX.Clean(p) != p || TargetPathPOSIX.Dir(p) != dir {
			return fmt.Errorf("bootstrap file %q is outside the private staging directory %s", p, dir)
		}
		return nil
	}
	for _, upload := range req.Uploads {
		if err := inside(upload.Path); err != nil {
			return err
		}
	}
	if req.AgentRelease != nil {
		if err := inside(strings.TrimSpace(req.AgentRelease.DestinationPath)); err != nil {
			return err
		}
	}
	return nil
}

type BootstrapUpload struct {
	Path    string
	Mode    os.FileMode
	Content []byte
}

func (a *App) BootstrapServer(name string, opts BootstrapOptions) (BootstrapResult, error) {
	server, err := a.GetServer(name)
	if err != nil {
		return BootstrapResult{}, err
	}
	if server.Mode == transport.ModeReverse && !enrollSecretUsable(server.EnrollSecret, time.Now()) {
		err := a.UpdateServer(name, func(current *ServerRecord) error {
			if !enrollSecretUsable(current.EnrollSecret, time.Now()) {
				secret, err := GenerateEnrollSecretTTL(cmp.Or(opts.EnrollTTL, DefaultEnrollSecretTTL))
				if err != nil {
					return err
				}
				current.EnrollSecret = secret
			}
			server = *current
			return nil
		})
		if err != nil {
			return BootstrapResult{}, fmt.Errorf("store reverse enrollment credential: %w", err)
		}
	}

	resolved, err := a.resolveBootstrapConfig(server, opts)
	if err != nil {
		return BootstrapResult{}, err
	}

	// A local binary is uploaded only when the operator named one with
	// --agent-binary, or in a development build. A release build otherwise has
	// the target download the matching signed release, which the controller
	// verifies before it is installed (see BootstrapAgentRelease).
	var binaryData []byte
	if resolved.agentBinaryPath != "" {
		var vet LocalAccess
		if strings.TrimSpace(opts.AgentBinaryPath) != "" {
			vet = opts.Local
		}
		if binaryData, err = readAgentBinary(resolved.agentBinaryPath, vet); err != nil {
			return BootstrapResult{}, fmt.Errorf("read agent binary %s: %w", resolved.agentBinaryPath, err)
		}
		resolved.agentArchs, err = agentBinaryArchitectures(binaryData)
		if err != nil {
			return BootstrapResult{}, fmt.Errorf("agent binary %s: %w", resolved.agentBinaryPath, err)
		}
	}

	serviceUnit, err := buildAgentServiceUnit(server, resolved)
	if err != nil {
		return BootstrapResult{}, err
	}

	authorizedKeys := []byte(nil)
	var installKeys *agentInstallKeys
	if server.Mode == transport.ModeDirect {
		if opts.PrintScript {
			authorizedKeys, err = a.controllerAuthorizedKeys()
		} else {
			// Decides the keys the new agent authorizes, always including
			// one it can read (see prepareAgentInstallKeys).
			installKeys, err = a.prepareAgentInstallKeys(context.Background(), true)
			if installKeys != nil {
				authorizedKeys = installKeys.Content
			}
		}
		if errors.Is(err, ErrKeyRotationInterrupted) {
			return BootstrapResult{}, err
		}
		if err != nil {
			return BootstrapResult{}, fmt.Errorf("read controller public key: %w", err)
		}
	}

	script := buildBootstrapScript(server, resolved, len(authorizedKeys) > 0)
	result := BootstrapResult{
		Server:            server.Name,
		LoginAddress:      net.JoinHostPort(server.Address, strconv.Itoa(resolved.loginPort)),
		LoginUser:         resolved.loginUser,
		LoginPort:         resolved.loginPort,
		Mode:              server.Mode,
		AgentBinaryPath:   resolved.agentBinaryPath,
		AgentListenAddr:   resolved.agentListenAddr,
		ControllerAddress: resolved.controllerAddress,
		ServiceName:       resolved.serviceName,
		ServiceUnit:       serviceUnit,
	}
	if opts.PrintScript {
		result.Script = script
		return result, nil
	}

	executor := a.BootstrapExecutor
	if executor == nil {
		executor = sshBootstrapExecutor{networkDialContext: a.NetworkDialContext}
	}

	var loginKEX string
	request := BootstrapRequest{
		Address:              server.Address,
		Port:                 resolved.loginPort,
		User:                 resolved.loginUser,
		PrivateKeyPath:       resolved.loginKeyPath,
		ExtraPrivateKeyPaths: a.loginFallbackKeyPaths(resolved.loginKeyPath),
		ObserveKeyExchange:   func(kex string) { loginKEX = kex },
		KnownHostsPath:       filepath.Join(a.ConfigDir, "keys", "bootstrap_known_hosts"),
		AcceptNewHostKey:     resolved.acceptNewHostKey,
		HostKeyChangedPrompt: a.HostKeyChangedPrompt,
		ExpectedHostKey:      a.ExpectedHostKey,
		RunCommand:           "/bin/sh " + shellQuote(resolved.tempScriptPath),
		StagingDir:           resolved.stagingDir,
	}
	if resolved.agentBinaryPath != "" {
		request.Uploads = append(request.Uploads, BootstrapUpload{Path: resolved.tempBinaryPath, Mode: 0o700, Content: binaryData})
	} else {
		request.AgentRelease = &BootstrapAgentRelease{Version: version.Version, DestinationPath: resolved.tempBinaryPath}
	}
	request.Uploads = append(request.Uploads, BootstrapUpload{Path: resolved.tempUnitPath, Mode: 0o600, Content: []byte(serviceUnit)})
	if len(authorizedKeys) > 0 {
		request.Uploads = append(request.Uploads, BootstrapUpload{
			Path:    resolved.tempAuthorizedKeysPath,
			Mode:    0o600, // keep temp file owner-only until the install script moves it
			Content: authorizedKeys,
		})
	}
	if server.Mode == transport.ModeReverse {
		request.Uploads = append(request.Uploads, BootstrapUpload{
			Path:    resolved.tempEnrollTokenPath,
			Mode:    0o600,
			Content: []byte(server.EnrollSecret + "\n"),
		})
	}
	request.Uploads = append(request.Uploads, BootstrapUpload{
		Path:    resolved.tempScriptPath,
		Mode:    0o700,
		Content: []byte(script),
	})

	var identity *agentIdentity
	if server.Mode == transport.ModeDirect {
		identity = a.expectAgent(&request, server, resolved.agentPort)
	}
	err = executor.Bootstrap(context.Background(), request)
	if keepErr := a.keepAgentInstallBridgeKey(context.Background(), installKeys); keepErr != nil && err == nil {
		err = keepErr
	}
	if err != nil {
		return BootstrapResult{}, a.bootstrapFailed(server.Name, resolved, bootstrapOutcomeError(err))
	}
	if identity != nil {
		result.AgentHostKey = identity.settle() // before the record leads anybody there
	}

	installed := AgentInstall{
		Managed:     true,
		Status:      "managed",
		BinaryPath:  defaultAgentBinaryPath,
		ServiceName: resolved.serviceName,
		LoginUser:   resolved.loginUser,
		LoginPort:   resolved.loginPort,
		LoginKey:    resolved.loginKeyPath,
		UseSudo:     resolved.useSudo,
		UpdatedAt:   time.Now().UTC(),
	}
	// The run can take minutes, and the new agent may already have connected:
	// change only what the bootstrap decided, on the record as it is now. A
	// copy read before the run would bring back an enrollment token the agent
	// has used, or a server removed meanwhile.
	if err := a.UpdateServer(server.Name, func(current *ServerRecord) error {
		if current.Address != server.Address || current.Mode != server.Mode {
			return fmt.Errorf("server %q was changed to %s (%s mode) while the bootstrap ran", server.Name, current.Address, current.Mode)
		}
		current.User = "root"
		if current.Mode == transport.ModeDirect {
			current.Port = resolved.agentPort
		}
		current.Agent = installed
		// Seed per-server file-transfer defaults from the global runtime defaults on
		// first connection. They start as a copy so the operator can tune any server
		// later without affecting the rest of the fleet.
		if current.FileTransfer == (FileTransferDefaults{}) {
			current.FileTransfer = a.Config.Runtime.FileTransfer
		}
		return nil
	}); err != nil {
		return BootstrapResult{}, a.bootstrapFailed(server.Name, resolved, fmt.Errorf("the agent was installed on %s, but the server record was not updated: %w", server.Address, err))
	}
	if err := a.AuditLog.Append(logs.AuditEntry{
		Action:   "server.bootstrap",
		Target:   server.Name,
		Operator: a.operator(),
		Details:  fmt.Sprintf("mode=%s login=%s:%d service=%s", server.Mode, resolved.loginUser, resolved.loginPort, resolved.serviceName) + loginKEXDetail(loginKEX),
	}); err != nil {
		return BootstrapResult{}, err
	}

	result.Executed = true
	return result, nil
}

// enrollSecretUsable reports whether an agent can still enroll with a pending
// token.
func enrollSecretUsable(secret string, now time.Time) bool {
	if secret == "" {
		return false
	}
	expires, ok := EnrollSecretExpiry(secret)
	return !ok || now.Before(expires)
}

// bootstrapFailed records a failed bootstrap in the audit log and returns err.
func (a *App) bootstrapFailed(name string, resolved resolvedBootstrapConfig, err error) error {
	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   "server.bootstrap.failed",
		Target:   name,
		Operator: a.operator(),
		Details:  fmt.Sprintf("login=%s:%d service=%s error=%s", resolved.loginUser, resolved.loginPort, resolved.serviceName, boundedAgentInstallError(err)),
	})
	return err
}

// bootstrapOutcomeError adds to a failed bootstrap that the host may have been
// changed, when that is unknown: the install script undoes a failure itself
// and exits with a status, so without one the connection was lost while it ran.
func bootstrapOutcomeError(err error) error {
	var runErr *bootstrapRunError
	var exitErr *ssh.ExitError
	if errors.As(err, &runErr) && !errors.As(err, &exitErr) {
		return fmt.Errorf("%w (the connection was lost while the install script ran, so the agent may be installed; run the bootstrap again)", err)
	}
	return err
}

type resolvedBootstrapConfig struct {
	loginUser    string
	loginPort    int
	loginKeyPath string
	// agentBinaryPath is the local agent binary to upload; empty when the
	// target downloads the verified release instead.
	agentBinaryPath string
	// agentArchs are the `uname -m` names of the machine the local binary was
	// built for, when its format told (see agentBinaryArchitectures).
	agentArchs             []string
	agentListenAddr        string
	agentPort              int
	controllerAddress      string
	controllerFingerprint  string
	serviceName            string
	useSudo                bool
	acceptNewHostKey       bool
	tempBinaryPath         string
	tempUnitPath           string
	tempScriptPath         string
	tempAuthorizedKeysPath string
	tempEnrollTokenPath    string
	enrollTokenPath        string
	stagingDir             string
}

func (a *App) resolveBootstrapConfig(server ServerRecord, opts BootstrapOptions) (resolvedBootstrapConfig, error) {
	loginUser := strings.TrimSpace(opts.LoginUser)
	if loginUser == "" {
		loginUser = strings.TrimSpace(server.Agent.LoginUser)
	}
	if loginUser == "" {
		if opts.PrintScript {
			loginUser = "root"
		} else {
			return resolvedBootstrapConfig{}, fmt.Errorf("bootstrap login user is required")
		}
	}

	loginPort := opts.LoginPort
	if loginPort == 0 {
		loginPort = server.Agent.LoginPort
		if loginPort == 0 {
			loginPort = 22
		}
	}
	if loginPort < 1 || loginPort > 65535 {
		return resolvedBootstrapConfig{}, fmt.Errorf("invalid bootstrap login port %d: must be 1-65535", loginPort)
	}

	loginKeyPath := strings.TrimSpace(opts.LoginKeyPath)
	if loginKeyPath == "" {
		loginKeyPath = strings.TrimSpace(server.Agent.LoginKey)
	}
	if loginKeyPath == "" {
		loginKeyPath = a.serverPrivateKeyPath(server)
	}

	agentBinaryPath := ""
	if strings.TrimSpace(opts.AgentBinaryPath) != "" || version.Version == "dev" {
		var err error
		agentBinaryPath, err = resolveAgentBinaryPath(opts.AgentBinaryPath)
		if err != nil {
			return resolvedBootstrapConfig{}, err
		}
	}

	serviceName := strings.TrimSpace(opts.ServiceName)
	if serviceName == "" {
		serviceName = defaultServiceName
	}
	if err := validateBootstrapServiceName(serviceName); err != nil {
		return resolvedBootstrapConfig{}, err
	}

	agentListenAddr := strings.TrimSpace(opts.AgentListenAddr)
	agentPort := server.Port
	if agentPort == 0 {
		if a.Config.Runtime.DefaultAgentPort > 0 {
			agentPort = a.Config.Runtime.DefaultAgentPort
		} else {
			agentPort = 2222
		}
	}
	if agentPort < 1 || agentPort > 65535 {
		return resolvedBootstrapConfig{}, fmt.Errorf("invalid agent port %d: must be 1-65535", agentPort)
	}
	if agentListenAddr == "" && server.Mode == transport.ModeDirect {
		agentListenAddr = fmt.Sprintf("0.0.0.0:%d", agentPort)
	}
	if server.Mode == transport.ModeDirect {
		port, err := portFromAddress(agentListenAddr)
		if err != nil {
			return resolvedBootstrapConfig{}, err
		}
		agentPort = port
	}

	controllerAddress := strings.TrimSpace(opts.ControllerAddress)
	controllerFingerprint := ""
	if server.Mode == transport.ModeReverse {
		if controllerAddress == "" {
			controllerAddress = defaultControllerBootstrapAddress(a.Config.Runtime.ListenAddress)
		}
		if controllerAddress == "" {
			return resolvedBootstrapConfig{}, fmt.Errorf("controller address is required for reverse bootstrap; pass --controller with a reachable address")
		}
		signer, err := fleetcrypto.LoadPrivateKeySigner(a.controllerPrivateKeyPath(), nil)
		if err != nil {
			return resolvedBootstrapConfig{}, fmt.Errorf("load controller host key for bootstrap verification: %w", err)
		}
		controllerFingerprint = ssh.FingerprintSHA256(signer.PublicKey())
		if server.EnrollSecret == "" {
			return resolvedBootstrapConfig{}, fmt.Errorf("reverse bootstrap requires a pending enrollment credential")
		}
	}

	entropy := opts.entropy
	if entropy == nil {
		entropy = rand.Reader
	}
	token, err := randomBootstrapToken(entropy)
	if err != nil {
		return resolvedBootstrapConfig{}, fmt.Errorf("generate unpredictable bootstrap paths: %w", err)
	}
	cfg := resolvedBootstrapConfig{
		loginUser:             loginUser,
		loginPort:             loginPort,
		loginKeyPath:          loginKeyPath,
		agentBinaryPath:       agentBinaryPath,
		agentListenAddr:       agentListenAddr,
		agentPort:             agentPort,
		controllerAddress:     controllerAddress,
		controllerFingerprint: controllerFingerprint,
		serviceName:           serviceName,
		useSudo:               opts.UseSudo,
		acceptNewHostKey:      opts.AcceptNewHostKey,
	}
	cfg.stageIn(remoteStagingDir(token))
	return cfg, nil
}

// stageIn sets the paths on the target that the install script uses, with its
// input in the private directory stagingDir.
func (c *resolvedBootstrapConfig) stageIn(stagingDir string) {
	c.stagingDir = stagingDir
	c.tempBinaryPath = stagingDir + "/agent.bin"
	c.tempUnitPath = stagingDir + "/agent.service"
	c.tempScriptPath = stagingDir + "/install.sh"
	c.tempAuthorizedKeysPath = stagingDir + "/agent.keys"
	c.tempEnrollTokenPath = stagingDir + "/agent.enroll"
	c.enrollTokenPath = TargetPathPOSIX.Join(defaultStateDir, "enroll.token")
}

// validateBootstrapServiceName accepts a systemd unit basename, not a path or
// shell fragment. Bootstrap appends ".service" itself and interpolates the name
// into a managed Linux path, so separators and other punctuation are refused.
func validateBootstrapServiceName(name string) error {
	if len(name) == 0 || len(name) > 256 {
		return fmt.Errorf("invalid bootstrap service name %q: must be 1-256 characters", name)
	}
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("invalid bootstrap service name %q: may not start with '-'", name)
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || strings.ContainsRune("_@.:-", r) {
			continue
		}
		return fmt.Errorf("invalid bootstrap service name %q: contains unsupported character %q", name, r)
	}
	if strings.HasSuffix(name, ".service") {
		return fmt.Errorf("invalid bootstrap service name %q: omit the .service suffix", name)
	}
	return nil
}

// randomBootstrapToken returns a 16-character hex token for use in temp file
// paths during bootstrap. This prevents local users on the target server from
// pre-staging symlinks or scripts at predictable /tmp paths. Entropy failures
// are returned so bootstrap fails closed without terminating the controller.
func randomBootstrapToken(entropy io.Reader) (string, error) {
	var b [8]byte
	if _, err := io.ReadFull(entropy, b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// resolveAgentBinaryPath picks the local agent binary to upload. An override
// (--agent-binary) is used as given and never replaced by another file when it
// is missing. Without one (development builds only; a release build downloads
// the signed release instead) it takes fleet-agent beside the running fleet
// executable, then fleet-agent on PATH. A path relative to the current
// directory, such as dist/fleet-agent, is used only when named explicitly:
// whoever can write the directory the operator happens to be in must not
// choose the binary that runs as root on the target.
func resolveAgentBinaryPath(override string) (string, error) {
	if override = strings.TrimSpace(override); override != "" {
		info, err := os.Stat(override)
		if err != nil {
			return "", fmt.Errorf("agent binary %s: %w", override, err)
		}
		if info.IsDir() {
			return "", fmt.Errorf("agent binary %s is a directory", override)
		}
		return override, nil
	}
	candidates := make([]string, 0, 2)
	if executable, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(executable), "fleet-agent"))
	}
	// LookPath refuses a match found through a relative PATH entry.
	if path, err := exec.LookPath("fleet-agent"); err == nil && filepath.IsAbs(path) {
		candidates = append(candidates, path)
	}

	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("could not find a local fleet-agent binary; pass --agent-binary")
}

// maxAgentBinary is far more than an agent has.
const maxAgentBinary = 512 << 20

func readAgentBinary(path string, vet LocalAccess) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- the operator's --agent-binary, or the dev build's own agent
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	switch {
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular():
		return nil, errors.New("it is not a file")
	case info.Size() > maxAgentBinary:
		return nil, errors.New("it is too large to be an agent")
	}
	if vet != nil {
		if err := vet.CheckSource(path, info); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, maxAgentBinary))
}

// agentBinaryArchitectures checks that a local agent binary is a Linux program
// for a supported architecture and returns the `uname -m` names of the machine
// it was built for. Everything else is refused: it could not run on the server,
// and a file that was named by mistake must not be sent there.
func agentBinaryArchitectures(data []byte) ([]string, error) {
	if len(data) >= 4 {
		switch string(data[:4]) {
		case "\xfe\xed\xfa\xce", "\xfe\xed\xfa\xcf", "\xce\xfa\xed\xfe", "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe":
			return nil, fmt.Errorf("is a macOS executable; the agent runs on Linux (build it with GOOS=linux, or omit --agent-binary to install the signed release)")
		}
	}
	if len(data) >= 2 && string(data[:2]) == "MZ" {
		return nil, fmt.Errorf("is a Windows executable; the agent runs on Linux (build it with GOOS=linux, or omit --agent-binary to install the signed release)")
	}
	if len(data) < 4 || string(data[:4]) != elf.ELFMAG {
		return nil, fmt.Errorf("is not a program; the agent is one for Linux (build it with GOOS=linux, or omit --agent-binary to install the signed release)")
	}
	if len(data) < 20 {
		return nil, fmt.Errorf("is a truncated ELF file")
	}
	var order binary.ByteOrder
	switch elf.Data(data[elf.EI_DATA]) {
	case elf.ELFDATA2LSB:
		order = binary.LittleEndian
	case elf.ELFDATA2MSB:
		order = binary.BigEndian
	default:
		return nil, fmt.Errorf("is an ELF file of unknown byte order")
	}
	if abi := elf.OSABI(data[elf.EI_OSABI]); abi != elf.ELFOSABI_NONE && abi != elf.ELFOSABI_LINUX {
		return nil, fmt.Errorf("is an ELF executable for %s, not Linux", abi)
	}
	if kind := elf.Type(order.Uint16(data[16:18])); kind != elf.ET_EXEC && kind != elf.ET_DYN {
		return nil, fmt.Errorf("is an ELF %s file, not an executable", kind)
	}
	class := elf.Class(data[elf.EI_CLASS])
	switch machine := elf.Machine(order.Uint16(data[18:20])); {
	case machine == elf.EM_X86_64 && class == elf.ELFCLASS64:
		return []string{"x86_64", "amd64"}, nil
	case machine == elf.EM_AARCH64 && class == elf.ELFCLASS64:
		return []string{"aarch64", "arm64"}, nil
	case machine == elf.EM_ARM && class == elf.ELFCLASS32:
		return []string{"armv7l", "armv7"}, nil
	default:
		return nil, fmt.Errorf("is built for %s (%s); the agent supports linux/amd64, linux/arm64 and linux/armv7", machine, class)
	}
}

func portFromAddress(addr string) (int, error) {
	_, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return 0, fmt.Errorf("parse agent listen address %q: %w", addr, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return 0, fmt.Errorf("parse agent port %q: %w", portText, err)
	}
	if port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid agent port %d: must be 1-65535", port)
	}
	return port, nil
}

// defaultControllerBootstrapAddress is the controller address a reverse agent
// is given when the operator names none: the controller's own listen address,
// or "" when that is a wildcard or loopback address no other host can dial.
func defaultControllerBootstrapAddress(listenAddress string) string {
	host, port, err := net.SplitHostPort(listenAddress)
	if err != nil {
		return ""
	}
	if host == "" || strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") || strings.HasPrefix(host, "127.") {
		return ""
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		// Without the zone, and with ::ffff:127.0.0.1 seen as 127.0.0.1.
		addr = addr.WithZone("").Unmap()
		if addr.IsUnspecified() || addr.IsLoopback() {
			return ""
		}
	}
	return net.JoinHostPort(host, port)
}

// systemdQuote quotes one argument for a unit's ExecStart line. systemd is not
// a shell: inside quotes it still expands % specifiers and $ variables and
// reads backslash escapes, and a line break ends the directive.
func systemdQuote(value string) (string, error) {
	for _, r := range value {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return "", fmt.Errorf("%q cannot be used in the agent's systemd unit: it contains a control character", value)
		}
	}
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`, `%`, `%%`, `$`, `$$`).Replace(value) + "'", nil
}

// systemdExecStart builds an ExecStart value: the program and subcommand as
// they are, then flag/value pairs with each value quoted.
func systemdExecStart(command string, flagValues ...string) (string, error) {
	line := command
	for i := 0; i+1 < len(flagValues); i += 2 {
		quoted, err := systemdQuote(flagValues[i+1])
		if err != nil {
			return "", fmt.Errorf("%s: %w", flagValues[i], err)
		}
		line += " " + flagValues[i] + " " + quoted
	}
	return line, nil
}

func buildAgentServiceUnit(server ServerRecord, cfg resolvedBootstrapConfig) (string, error) {
	var execStart string
	var err error
	switch server.Mode {
	case transport.ModeDirect:
		execStart, err = systemdExecStart(defaultAgentBinaryPath+" serve",
			"--listen", cfg.agentListenAddr,
			"--host-key", TargetPathPOSIX.Join(defaultStateDir, "ssh_host_ed25519_key"),
			"--authorized-keys", defaultDirectAuthorizedKeysPath(),
		)
	case transport.ModeReverse:
		execStart, err = systemdExecStart(defaultAgentBinaryPath+" reverse",
			"--controller", cfg.controllerAddress,
			"--server-name", server.Name,
			"--host-key", TargetPathPOSIX.Join(defaultStateDir, "ssh_host_ed25519_key"),
			"--known-hosts", TargetPathPOSIX.Join(defaultStateDir, "controller_known_hosts"),
			"--controller-fingerprint", cfg.controllerFingerprint,
			"--enroll-token-file", cfg.enrollTokenPath,
		)
	default:
		return "", fmt.Errorf("bootstrap is not implemented for mode %q", server.Mode)
	}
	if err != nil {
		return "", err
	}

	unit := strings.Join([]string{
		"[Unit]",
		"Description=" + version.ProductName + " agent",
		"After=network-online.target",
		"Wants=network-online.target",
		"",
		"[Service]",
		"Type=simple",
		"ExecStart=" + execStart,
		"Restart=always",
		"RestartSec=5",
		// A stop or restart (bootstrap, agent update) signals the agent
		// process only. With the default control-group mode systemd would
		// also kill everything else in the unit's cgroup, which includes
		// work the agent detached on purpose: a guard's or firewall
		// self-revert armed with setsid where no systemd timer is available,
		// and setsid background jobs. Those must outlive an agent restart
		// (a revert that dies with the agent leaves the risky change in
		// place). The agent's own children stay manageable: they remain in
		// this cgroup, so `systemctl status` lists them and `systemctl kill`
		// reaches them, and a shell session gets a hangup when the agent
		// holding its terminal exits.
		"KillMode=process",
		"",
		"[Install]",
		"WantedBy=multi-user.target",
		"",
	}, "\n")
	return unit, nil
}

// buildBootstrapScript is the install script a bootstrap runs on the target.
// Everything it replaces is copied to BACKUP_DIR first; until DONE is set, any
// way out of the script puts those files back, removes what was not there
// before and leaves the previous agent, if any, running.
func buildBootstrapScript(server ServerRecord, cfg resolvedBootstrapConfig, includeAuthorizedKeys bool) string {
	sudo := ""
	if cfg.useSudo {
		sudo = "sudo "
	}

	// What the script installs, as "name path" for keep and put_back.
	replaced := []string{
		`agent "$BIN_PATH"`,
		`unit "$UNIT_PATH"`,
	}
	if includeAuthorizedKeys {
		replaced = append(replaced, `keys "$AUTH_KEYS"`)
	}
	if server.Mode == transport.ModeReverse {
		replaced = append(replaced, `enroll "$ENROLL_TOKEN"`)
	}

	lines := []string{
		"#!/bin/sh",
		"set -eu",
		"SERVICE_NAME=" + shellQuote(cfg.serviceName),
		"STATE_DIR=" + shellQuote(defaultStateDir),
		"CONFIG_DIR=" + shellQuote(defaultConfigDir),
		"BIN_DIR=" + shellQuote(defaultAgentBinDir),
		"BIN_PATH=" + shellQuote(defaultAgentBinaryPath),
		`UNIT_PATH="/etc/systemd/system/$SERVICE_NAME.service"`,
		"AUTH_KEYS=" + shellQuote(defaultDirectAuthorizedKeysPath()),
		"ENROLL_TOKEN=" + shellQuote(cfg.enrollTokenPath),
		"TEMP_BIN=" + shellQuote(cfg.tempBinaryPath),
		"TEMP_UNIT=" + shellQuote(cfg.tempUnitPath),
		"TEMP_SCRIPT=" + shellQuote(cfg.tempScriptPath),
		"TEMP_KEYS=" + shellQuote(cfg.tempAuthorizedKeysPath),
		"TEMP_ENROLL=" + shellQuote(cfg.tempEnrollTokenPath),
		"NEW_BIN=\"$BIN_PATH.new\"",
		`BACKUP_DIR="$STATE_DIR/bootstrap-backup"`,
		"",
		`if ! command -v systemctl >/dev/null 2>&1 || [ ! -d /run/systemd/system ]; then`,
		`  echo "this host does not run systemd, which the agent service needs; nothing was changed" >&2`,
		`  exit 1`,
		`fi`,
	}
	if len(cfg.agentArchs) > 0 {
		// The local binary's ELF header named its machine: refuse a host of
		// another architecture before anything is changed.
		lines = append(lines,
			`HOST_ARCH="$(uname -m)"`,
			`case "$HOST_ARCH" in`,
			"  "+strings.Join(cfg.agentArchs, "|")+") ;;",
			"  *) echo "+shellQuote("the agent binary is built for "+cfg.agentArchs[0]+", but this host is ")+`"$HOST_ARCH" >&2; exit 1 ;;`,
			`esac`,
		)
	}
	lines = append(lines,
		"",
		"KEPT=",
		"CHANGED=0",
		"RESTARTED=0",
		"DONE=0",
		"keep() {",
		"  if "+sudo+`test -e "$2"; then`,
		"    "+sudo+`cp -p "$2" "$BACKUP_DIR/$1"`,
		`    KEPT="$KEPT $1"`,
		"  fi",
		"}",
		"was_there() {",
		`  case "$KEPT " in *" $1 "*) return 0 ;; esac`,
		"  return 1",
		"}",
		// The copy is renamed into place: a running program cannot be written to.
		"put_back() {",
		`  if was_there "$1"; then`,
		"    "+sudo+`cp -p "$BACKUP_DIR/$1" "$2.restore" && `+sudo+`mv -f "$2.restore" "$2"`,
		"  else",
		"    "+sudo+`rm -f "$2"`,
		"  fi",
		"}",
		"undo() {",
		`  RESTORED=1`,
		`  if ! was_there unit; then`,
		"    "+sudo+`systemctl disable --now "$SERVICE_NAME".service >/dev/null 2>&1`,
		`  fi`,
	)
	for _, file := range replaced {
		lines = append(lines, "  put_back "+file+" || RESTORED=0")
	}
	lines = append(lines,
		"  "+sudo+`systemctl daemon-reload || RESTORED=0`,
		`  if was_there unit && [ "$RESTARTED" -eq 1 ]; then`,
		"    "+sudo+`systemctl restart "$SERVICE_NAME".service || RESTORED=0`,
		`  fi`,
		`  if [ "$RESTORED" -eq 1 ]; then`,
		`    echo "the install failed; the host was put back as it was" >&2`,
		`  else`,
		`    echo "the install failed and the host could not be put back completely; the previous files are in $BACKUP_DIR" >&2`,
		`  fi`,
		"}",
		"finish() {",
		`  status=$?`,
		`  trap - 0`,
		`  trap '' 1 2 13 15`,
		`  set +e`,
		`  RESTORED=1`,
		`  if [ "$DONE" -eq 0 ]; then`,
		`    [ "$status" -ne 0 ] || status=1`,
		"    "+sudo+`rm -f "$NEW_BIN" "$AUTH_KEYS.new"`,
		`    if [ "$CHANGED" -eq 1 ]; then undo; fi`,
		`  fi`,
		"  if [ \"$RESTORED\" -eq 1 ]; then "+sudo+`rm -rf "$BACKUP_DIR"; fi`,
		`  if [ "$DONE" -eq 0 ] && ! `+sudo+`test -e "$BIN_PATH"; then`,
		// No agent was here before. Only directories left empty go.
		"    "+sudo+`rm -f "$AUTH_KEYS.lock"`,
		"    "+sudo+`rmdir "$BIN_DIR" "$CONFIG_DIR" "$STATE_DIR" 2>/dev/null`,
		`  fi`,
		`  exit "$status"`,
		"}",
		"trap finish 0",
		"trap 'exit 1' 1 2 13 15",
		"",
		sudo+"mkdir -p \"$BIN_DIR\" \"$STATE_DIR\" \"$CONFIG_DIR\"",
		// The new binary goes in beside the old one and must start on this
		// host (--version only prints the version) before it replaces the
		// running agent's binary; a binary for another architecture or OS
		// leaves the installed agent untouched. It is tried from the agent
		// directory rather than the staging dir, which may sit on a noexec
		// /tmp, and as the user the service runs as: the directory may not
		// be open to the login user under a strict umask.
		sudo+"install -m 0755 \"$TEMP_BIN\" \"$NEW_BIN\"",
		"if ! "+sudo+`"$NEW_BIN" --version >/dev/null 2>&1; then`,
		`  echo "the agent binary does not run on this host ($(uname -s)/$(uname -m)); the installed agent was left as it was" >&2`,
		`  exit 1`,
		`fi`,
		// Owner-only: it holds the key list and the enrollment token.
		sudo+`rm -rf "$BACKUP_DIR"`,
		sudo+`mkdir -m 0700 "$BACKUP_DIR"`,
	)
	for _, file := range replaced {
		lines = append(lines, "keep "+file)
	}
	lines = append(lines,
		"CHANGED=1",
		sudo+"mv -f \"$NEW_BIN\" \"$BIN_PATH\"",
		sudo+`install -m 0644 "$TEMP_UNIT" "$UNIT_PATH"`,
	)
	if includeAuthorizedKeys {
		// A running agent updates this file under a lock on
		// authorized_keys.lock (flock); take the same one, and rename the new
		// file into place so the agent never reads a missing or partial one.
		lines = append(lines,
			sudo+`install -m 0600 "$TEMP_KEYS" "$AUTH_KEYS.new"`,
			"if command -v flock >/dev/null 2>&1; then",
			"  "+sudo+`/bin/sh -c 'umask 077; exec flock -w 10 "$1.lock" mv -f "$1.new" "$1"' sh "$AUTH_KEYS"`,
			"else",
			"  "+sudo+`mv -f "$AUTH_KEYS.new" "$AUTH_KEYS"`,
			"fi",
		)
	}
	if server.Mode == transport.ModeReverse {
		lines = append(lines, sudo+`install -m 0600 "$TEMP_ENROLL" "$ENROLL_TOKEN"`)
	}
	lines = append(lines,
		sudo+"systemctl daemon-reload",
		sudo+"systemctl enable \"$SERVICE_NAME\".service",
		"RESTARTED=1",
		// restart, not `enable --now`: on a re-bootstrap the agent is already
		// running, and starting an active unit does nothing, so the old
		// process would keep its old binary, port and controller settings
		// while the controller records the new ones. restart also starts a
		// unit that is not running.
		sudo+"systemctl restart \"$SERVICE_NAME\".service",
		// A Type=simple unit is "active" as soon as it is forked; one that
		// exits at once is back in "activating" (waiting to restart) or
		// "failed" a moment later.
		"sleep 3",
		"if ! systemctl is-active --quiet \"$SERVICE_NAME\".service; then",
		"  echo \"the agent service $SERVICE_NAME did not stay running after the restart:\" >&2",
		"  "+sudo+"systemctl status --no-pager --lines=20 \"$SERVICE_NAME\".service >&2 || true",
		"  exit 1",
		"fi",
		"DONE=1",
	)
	if server.Mode != transport.ModeReverse {
		lines = append(lines, agentKeyLines(sudo)...)
	}
	lines = append(lines,
		`rm -f "$TEMP_BIN" "$TEMP_UNIT" "$TEMP_SCRIPT" "$TEMP_KEYS" "$TEMP_ENROLL"`,
		"echo "+shellQuote(fmt.Sprintf("Bootstrapped %s agent on %s", version.ProductName, server.Name)),
	)
	return strings.Join(lines, "\n") + "\n"
}

// loginKEXDetail is the audit detail for the key exchange a bootstrap,
// install or teardown login negotiated with the target's sshd.
func loginKEXDetail(kex string) string {
	if kex == "" {
		return ""
	}
	return " kex=" + kex
}

type sshBootstrapExecutor struct {
	networkDialContext func(context.Context, string, string) (net.Conn, error)
	// releaseKeys verify agent releases in place of the built-in keys when set
	// (in tests).
	releaseKeys agentReleaseKeys
}

// bootstrapHostKeyAlgos lists the host-key algorithms accepted from a target's
// own sshd: every type a stock sshd has, unlike transport.SupportedHostKeyAlgos,
// which is for fleet's own peers, but no SHA-1 signatures (ssh-rsa). The order
// is the one x/crypto uses by default and earlier releases used: it decides
// which of a host's keys is presented, so another order would show hosts
// pinned already as changed.
func bootstrapHostKeyAlgos() []string {
	algos := []string{
		ssh.CertAlgoRSASHA256v01, ssh.CertAlgoRSASHA512v01,
		ssh.CertAlgoECDSA256v01, ssh.CertAlgoECDSA384v01, ssh.CertAlgoECDSA521v01,
		ssh.CertAlgoED25519v01,
		ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
		ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512,
		ssh.KeyAlgoED25519,
	}
	for _, algo := range ssh.SupportedAlgorithms().HostKeys {
		if !slices.Contains(algos, algo) {
			algos = append(algos, algo)
		}
	}
	return algos
}

func (e sshBootstrapExecutor) connect(ctx context.Context, req BootstrapRequest, authMethods []ssh.AuthMethod) (*ssh.Client, error) {
	var hostKeyCallback ssh.HostKeyCallback
	var err error
	if req.HostKeyChangedPrompt != nil || req.ExpectedHostKey != "" {
		hostKeyCallback, err = transport.NewExpectingHostKeyCallback(req.KnownHostsPath, req.HostKeyChangedPrompt, req.ExpectedHostKey, &transport.HostKeyState{})
	} else {
		hostKeyCallback, err = transport.NewTOFUHostKeyCallback(req.KnownHostsPath, req.AcceptNewHostKey, &transport.HostKeyState{})
	}
	if err != nil {
		return nil, err
	}

	address := net.JoinHostPort(req.Address, strconv.Itoa(req.Port))
	config := &ssh.ClientConfig{
		Config: ssh.Config{
			KeyExchanges: transport.SupportedKEX(),
			Ciphers:      transport.SupportedCiphers(),
			MACs:         transport.SupportedMACs(),
		},
		User: req.User, Auth: authMethods, HostKeyCallback: hostKeyCallback,
		HostKeyAlgorithms: bootstrapHostKeyAlgos(),
		Timeout:           10 * time.Second,
	}
	var rawConn net.Conn
	if e.networkDialContext != nil {
		rawConn, err = e.networkDialContext(ctx, "tcp", address)
	} else {
		rawConn, err = (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return nil, fmt.Errorf("dial bootstrap target %s: %w", address, err)
	}
	closeOnError := true
	defer func() {
		if closeOnError {
			_ = rawConn.Close()
		}
	}()

	handshakeDeadline := time.Now().Add(config.Timeout)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(handshakeDeadline) {
		handshakeDeadline = deadline
	}
	if err := rawConn.SetDeadline(handshakeDeadline); err != nil {
		return nil, fmt.Errorf("set bootstrap ssh handshake deadline: %w", err)
	}
	// The deadline covers a slow server; a caller that gives up earlier is noticed
	// by closing the connection, which ends the handshake at once.
	stopCancel := context.AfterFunc(ctx, func() { _ = rawConn.Close() })
	sshConn, chans, reqs, err := ssh.NewClientConn(rawConn, address, config)
	if !stopCancel() && err == nil {
		_ = sshConn.Close()
		err = errors.New("the connection was closed")
	}
	if err != nil {
		if ctxErr := transport.ContextError(ctx); ctxErr != nil {
			err = fmt.Errorf("%w: %w", ctxErr, err)
		}
		return nil, fmt.Errorf("establish bootstrap ssh connection to %s: %w", address, err)
	}
	if req.ObserveKeyExchange != nil {
		req.ObserveKeyExchange(transport.NegotiatedKEX(sshConn))
	}
	if err := rawConn.SetDeadline(time.Time{}); err != nil {
		_ = sshConn.Close()
		return nil, fmt.Errorf("clear bootstrap ssh handshake deadline: %w", err)
	}
	closeOnError = false
	return ssh.NewClient(sshConn, chans, reqs), nil
}

func (e sshBootstrapExecutor) Bootstrap(ctx context.Context, req BootstrapRequest) error {
	if err := validateStagingLayout(req); err != nil {
		return err
	}
	var authMethods []ssh.AuthMethod
	var skipped error // fallback keys that could not be loaded
	if req.Password != "" {
		authMethods = append(authMethods, ssh.Password(req.Password))
	}
	if req.PrivateKeyPath != "" {
		signer, err := fleetcrypto.LoadPrivateKeySigner(req.PrivateKeyPath, nil)
		if err != nil {
			return err
		}
		// The controller's classical keys, if any, follow its post-quantum
		// key in the same handshake: a target sshd that cannot verify the
		// hybrid type refuses it and the next key is tried.
		var signers []ssh.Signer
		signers, skipped = transport.LoadFallbackSigners(signer, req.ExtraPrivateKeyPaths, nil)
		authMethods = append(authMethods, ssh.PublicKeys(signers...))
	}
	if len(authMethods) == 0 {
		return fmt.Errorf("bootstrap: no authentication method provided (need --login-key or --login-password)")
	}

	req.progress(InstallConnect)
	client, err := e.connect(ctx, req, authMethods)
	if err != nil {
		if skipped != nil {
			return fmt.Errorf("%w (warning: %v)", err, skipped)
		}
		return err
	}
	defer client.Close()

	bootstrapSucceeded := false
	stagingCreated := false
	stagedPaths := make([]string, 0, len(req.Uploads)+1)
	cleanup := func(ctx context.Context, c *ssh.Client) error {
		if stagingCreated {
			// The private directory holds every staged file.
			return runRemoteCommand(ctx, c, "rm -rf -- "+shellQuote(req.StagingDir))
		}
		return cleanupRemoteStagingFiles(ctx, c, stagedPaths)
	}
	defer func() {
		if bootstrapSucceeded {
			if stagingCreated {
				// The run removed what it staged; drop the directory. Best effort.
				cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 2*time.Second)
				_ = cleanup(cleanupCtx, client)
				cancelCleanup()
			}
			return
		}
		if len(stagedPaths) == 0 && !stagingCreated {
			return
		}
		cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 2*time.Second)
		cleanupErr := cleanup(cleanupCtx, client)
		cancelCleanup()
		if cleanupErr == nil {
			return
		}
		reconnectCtx, cancelReconnect := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelReconnect()
		cleanupClient, err := e.connect(reconnectCtx, req, authMethods)
		if err != nil {
			return
		}
		defer cleanupClient.Close()
		_ = cleanup(reconnectCtx, cleanupClient)
	}()

	req.progress(InstallCopy)
	if req.StagingDir != "" {
		if err := runRemoteCommand(ctx, client, buildStagingDirCommand(req.StagingDir)); err != nil {
			return fmt.Errorf("create private staging directory %s on the target: %w", req.StagingDir, err)
		}
		stagingCreated = true
	}

	var releaseUpload *BootstrapUpload
	if req.AgentRelease != nil {
		destination := strings.TrimSpace(req.AgentRelease.DestinationPath)
		if destination == "" {
			return fmt.Errorf("agent release destination path is required")
		}
		for _, upload := range req.Uploads {
			if upload.Path == destination || (req.StagingDir != "" && upload.Path == agentReleaseArchivePath(req.StagingDir)) {
				return fmt.Errorf("bootstrap upload %q collides with the agent release files", upload.Path)
			}
		}
		keys := e.releaseKeys
		if len(keys.minisign) == 0 {
			keys = builtInAgentReleaseKeys()
		}
		binary, staged, err := acquireVerifiedAgentRelease(ctx, sshRemoteOutputRunner{client: client}, *req.AgentRelease, req.StagingDir, keys)
		if err != nil {
			return fmt.Errorf("target agent release acquisition: %w", err)
		}
		if !staged {
			releaseUpload = &BootstrapUpload{Path: destination, Mode: 0o700, Content: binary}
		}
	}

	for _, upload := range req.Uploads {
		stagedPaths = append(stagedPaths, upload.Path, remoteUploadPartialPath(upload.Path))
		if err := uploadRemoteFile(ctx, client, upload); err != nil {
			return err
		}
	}
	if releaseUpload != nil {
		stagedPaths = append(stagedPaths, releaseUpload.Path, remoteUploadPartialPath(releaseUpload.Path))
		if err := uploadRemoteFile(ctx, client, *releaseUpload); err != nil {
			return err
		}
	}
	req.progress(InstallStart)
	output, _, err := runRemoteCommandCapture(ctx, client, req.RunCommand, nil, 64<<10, 64<<10)
	if err != nil {
		// The command may have changed the target in part; see bootstrapRunError.
		return &bootstrapRunError{err: err}
	}
	if req.Output != nil {
		req.Output(output)
	}
	bootstrapSucceeded = true
	return nil
}

func cleanupRemoteStagingFiles(ctx context.Context, client *ssh.Client, paths []string) error {
	quoted := make([]string, 0, len(paths))
	for _, path := range paths {
		if path != "" {
			quoted = append(quoted, shellQuote(path))
		}
	}
	if len(quoted) == 0 {
		return nil
	}
	return runRemoteCommand(ctx, client, "rm -f "+strings.Join(quoted, " "))
}

func remoteUploadPartialPath(path string) string {
	return path + ".part"
}

func buildRemoteUploadCommand(upload BootstrapUpload) string {
	return strings.Join([]string{
		"set -eu",
		"umask 077",
		"DEST=" + shellQuote(upload.Path),
		"PART=" + shellQuote(remoteUploadPartialPath(upload.Path)),
		"EXPECTED=" + strconv.Itoa(len(upload.Content)),
		`cleanup_upload() { rm -f "$PART"; }`,
		`trap cleanup_upload 0`,
		`trap 'exit 1' 1 2 13 15`,
		`rm -f "$PART"`,
		`cat > "$PART"`,
		`ACTUAL=$(wc -c < "$PART")`,
		`if [ "$ACTUAL" -ne "$EXPECTED" ]; then echo "incomplete bootstrap upload" >&2; exit 1; fi`,
		fmt.Sprintf(`chmod %04o "$PART"`, upload.Mode.Perm()),
		`mv -f "$PART" "$DEST"`,
		`trap - 0 1 2 13 15`,
	}, "\n")
}

func uploadRemoteFile(ctx context.Context, client *ssh.Client, upload BootstrapUpload) error {
	return runRemoteCommandWithInput(ctx, client, buildRemoteUploadCommand(upload), bytes.NewReader(upload.Content))
}

func runRemoteCommand(ctx context.Context, client *ssh.Client, command string) error {
	_, _, err := runRemoteCommandCapture(ctx, client, command, nil, 64<<10, 64<<10)
	return err
}

func runRemoteCommandWithInput(ctx context.Context, client *ssh.Client, command string, input io.Reader) error {
	_, _, err := runRemoteCommandCapture(ctx, client, command, input, 64<<10, 64<<10)
	return err
}

type sshRemoteOutputRunner struct {
	client *ssh.Client
}

func (r sshRemoteOutputRunner) Output(ctx context.Context, command string, limit int64) ([]byte, error) {
	stdout, _, err := runRemoteCommandCapture(ctx, r.client, command, nil, limit, 64<<10)
	return stdout, err
}

type boundedCapture struct {
	mu        sync.Mutex
	limit     int64
	data      []byte
	truncated bool
}

func newBoundedCapture(limit int64) *boundedCapture {
	if limit < 0 {
		limit = 0
	}
	return &boundedCapture{limit: limit}
}

func (b *boundedCapture) Write(p []byte) (int, error) {
	originalLen := len(p)
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := b.limit - int64(len(b.data))
	if remaining > 0 {
		keep := int64(len(p))
		if keep > remaining {
			keep = remaining
		}
		b.data = append(b.data, p[:int(keep)]...)
	}
	if int64(originalLen) > remaining {
		b.truncated = true
	}
	// Always report the full write so SSH continues draining the channel even
	// after the retained diagnostic/payload limit has been reached.
	return originalLen, nil
}

func (b *boundedCapture) snapshot() ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.data...), b.truncated
}

type sshSessionResult struct {
	session *ssh.Session
	err     error
}

func newSSHSessionContext(ctx context.Context, client *ssh.Client) (*ssh.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := make(chan sshSessionResult, 1)
	go func() {
		session, err := client.NewSession()
		result <- sshSessionResult{session: session, err: err}
	}()
	select {
	case <-ctx.Done():
		_ = client.Close()
		return nil, ctx.Err()
	case opened := <-result:
		return opened.session, opened.err
	}
}

const sshSessionCancelGrace = 250 * time.Millisecond

func closeSSHSessionOnCancel(client *ssh.Client, session *ssh.Session) {
	closed := make(chan struct{})
	go func() {
		_ = session.Close()
		close(closed)
	}()
	timer := time.NewTimer(sshSessionCancelGrace)
	defer timer.Stop()
	select {
	case <-closed:
	case <-timer.C:
		_ = client.Close()
	}
}

func startSSHSessionContext(ctx context.Context, client *ssh.Client, session *ssh.Session, command string) error {
	if err := ctx.Err(); err != nil {
		closeSSHSessionOnCancel(client, session)
		return err
	}
	result := make(chan error, 1)
	go func() { result <- session.Start(command) }()
	select {
	case <-ctx.Done():
		closeSSHSessionOnCancel(client, session)
		return ctx.Err()
	case err := <-result:
		return err
	}
}

func runRemoteCommandCapture(ctx context.Context, client *ssh.Client, command string, input io.Reader, stdoutLimit, stderrLimit int64) ([]byte, []byte, error) {
	session, err := newSSHSessionContext(ctx, client)
	if err != nil {
		return nil, nil, err
	}
	defer session.Close()

	stdoutCapture := newBoundedCapture(stdoutLimit)
	stderrCapture := newBoundedCapture(stderrLimit)
	session.Stdout = stdoutCapture
	session.Stderr = stderrCapture
	if input != nil {
		session.Stdin = input
	}
	if err := startSSHSessionContext(ctx, client, session, loginShellCommand(command)); err != nil {
		return nil, nil, err
	}

	done := make(chan error, 1)
	go func() { done <- session.Wait() }()
	select {
	case <-ctx.Done():
		closeSSHSessionOnCancel(client, session)
		return nil, nil, ctx.Err()
	case runErr := <-done:
		stdout, stdoutTruncated := stdoutCapture.snapshot()
		stderr, stderrTruncated := stderrCapture.snapshot()
		if stdoutTruncated {
			return nil, stderr, fmt.Errorf("remote command stdout exceeds %d bytes", stdoutLimit)
		}
		if stderrTruncated {
			return nil, stderr, fmt.Errorf("remote command stderr exceeds %d bytes", stderrLimit)
		}
		if runErr != nil {
			detail := strings.TrimSpace(string(stderr))
			if detail == "" {
				detail = strings.TrimSpace(string(stdout))
			}
			if detail != "" {
				detail = safetext.Bound(safetext.Terminal(detail, true), maxRemoteErrorText)
				return stdout, stderr, fmt.Errorf("remote command failed: %s: %w", detail, runErr)
			}
			return stdout, stderr, runErr
		}
		return stdout, stderr, nil
	}
}

// loginShellCommand makes command, written for a POSIX shell, safe to send as an
// SSH exec request, which sshd hands to the login user's own shell. That can
// be fish or csh, which read shell syntax, and even quoted text with line
// breaks, backslashes or "!", in their own way. Such a command is sent with
// those characters as printf %b escapes in one quoted word, for /bin/sh to
// decode and run; a command of plain words, quotes and && is the same in every
// shell and is sent as it is.
func loginShellCommand(command string) string {
	if !strings.ContainsAny(command, "\n\t$`(){}[]<>;|\\!*?~#=") {
		return command
	}
	encoded := strings.NewReplacer(`\`, `\0134`, `'`, `\0047`, `!`, `\0041`, "\n", `\n`, "\t", `\t`).Replace(command)
	return `exec /bin/sh -c 'eval "$(printf %b "$1")"' sh '` + encoded + `'`
}

// ShellQuote writes a text as one word of a shell command.
func ShellQuote(text string) string { return shellQuote(text) }

func shellQuote(value string) string {
	if value == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}
