// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

type ControllerKnownHostsManager interface {
	Update(context.Context, proto.ControllerKnownHostsPayload) (proto.ControllerKnownHostsResult, error)
}

type fileControllerKnownHostsManager struct {
	path    string
	address string
}

func (s Server) controllerKnownHostsManager() ControllerKnownHostsManager {
	if s.ControllerKnownHostsMgr != nil {
		return s.ControllerKnownHostsMgr
	}
	return fileControllerKnownHostsManager{
		path:    s.ControllerKnownHostsPath,
		address: s.ControllerAddress,
	}
}

func (m fileControllerKnownHostsManager) Update(_ context.Context, payload proto.ControllerKnownHostsPayload) (proto.ControllerKnownHostsResult, error) {
	if strings.TrimSpace(m.path) == "" {
		return proto.ControllerKnownHostsResult{}, &RPCError{
			Code:    "missing_known_hosts_path",
			Message: "controller known_hosts path is required",
		}
	}
	address, err := m.updateAddress(payload.Address)
	if err != nil {
		return proto.ControllerKnownHostsResult{}, err
	}
	if err := os.MkdirAll(filepath.Dir(m.path), 0o750); err != nil {
		return proto.ControllerKnownHostsResult{}, &RPCError{
			Code:    "known_hosts_directory_failed",
			Message: err.Error(),
		}
	}

	// The reverse agent's own dial path pins and re-pins the controller in the
	// same file (transport.NewTOFUHostKeyCallback) under known_hosts.lock, and
	// several RPC channels can carry this update at once. Take that same lock
	// for the whole read-edit-write, then replace the file atomically so a
	// crash or a failed write can never leave it empty or holding half a line.
	var result proto.ControllerKnownHostsResult
	err = withAgentFileLock(m.path, func() error {
		var updateErr error
		result, updateErr = m.updateLocked(address, payload)
		return updateErr
	})
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) {
			return proto.ControllerKnownHostsResult{}, err
		}
		return proto.ControllerKnownHostsResult{}, &RPCError{Code: "known_hosts_write_failed", Message: err.Error()}
	}
	return result, nil
}

func (m fileControllerKnownHostsManager) updateLocked(address string, payload proto.ControllerKnownHostsPayload) (proto.ControllerKnownHostsResult, error) {
	normalizedAddress := knownhosts.Normalize(address)
	data, mode, err := readControllerKnownHosts(m.path)
	if err != nil {
		return proto.ControllerKnownHostsResult{}, err
	}

	removeSet := make(map[string]struct{}, len(payload.RemoveKeys))
	for _, key := range payload.RemoveKeys {
		canonical, err := canonicalAuthorizedKey(key)
		if err != nil {
			return proto.ControllerKnownHostsResult{}, err
		}
		removeSet[canonical] = struct{}{}
	}

	var lines []string
	pinned := make(map[string]ssh.PublicKey)
	for _, line := range splitKnownHostsLines(data, normalizedAddress) {
		_, remove := removeSet[line.key]
		_, duplicate := pinned[line.key]
		switch {
		case line.pub == nil:
			lines = append(lines, line.raw)
		case remove || (duplicate && len(line.otherHosts) == 0):
			if len(line.otherHosts) > 0 {
				lines = append(lines, line.withoutTarget())
			}
		default:
			pinned[line.key] = line.pub
			lines = append(lines, line.raw)
		}
	}

	for _, key := range payload.AddKeys {
		pub, canonical, err := parseAuthorizedKeyLine(key)
		if err != nil {
			return proto.ControllerKnownHostsResult{}, err
		}
		if _, exists := pinned[canonical]; exists {
			continue
		}
		pinned[canonical] = pub
		lines = append(lines, strings.TrimSpace(knownhosts.Line([]string{normalizedAddress}, pub)))
	}

	// With no pin left the next reconnect would be a first enrollment: refused,
	// or checked only against the fingerprint this agent was installed with.
	if len(pinned) == 0 && len(payload.RemoveKeys) > 0 {
		return proto.ControllerKnownHostsResult{}, &RPCError{
			Code:    "controller_unpinned",
			Message: fmt.Sprintf("the update would leave no pinned host key for controller %s; add its new key first", normalizedAddress),
		}
	}

	fingerprints := make([]string, 0, len(pinned))
	for _, pub := range pinned {
		fingerprints = append(fingerprints, ssh.FingerprintSHA256(pub))
	}
	slices.Sort(fingerprints)

	content := strings.Join(lines, "\n")
	if content != "" {
		content += "\n"
	}
	if content != string(data) || mode != trustFileMode(mode) {
		if err := writeFileAtomic(m.path, []byte(content), trustFileMode(mode)); err != nil {
			return proto.ControllerKnownHostsResult{}, &RPCError{
				Code:    "known_hosts_write_failed",
				Message: err.Error(),
			}
		}
	}

	return proto.ControllerKnownHostsResult{
		Address:      normalizedAddress,
		EntryCount:   len(pinned),
		Fingerprints: fingerprints,
	}, nil
}

// trustFileMode is the mode a file that decides whom the agent trusts is
// written with, given the mode it has (0 when it does not exist): only its
// owner may write it. Who may read it stays as it was, since such a file can
// be shared with sshd and holds no secrets.
func trustFileMode(current os.FileMode) os.FileMode {
	if current == 0 {
		return 0o600
	}
	if runtime.GOOS == "windows" {
		return current // no group or other bits there
	}
	return current&0o644 | 0o600
}

// updateAddress is the controller address an update applies to: the one this
// agent is configured to connect to. The request may repeat it but not name
// another, or a pin could be planted (for a wildcard such as "*:9443", say)
// that no later update of the controller's own keys would find.
func (m fileControllerKnownHostsManager) updateAddress(requested string) (string, error) {
	configured, requested := strings.TrimSpace(m.address), strings.TrimSpace(requested)
	address := configured
	if address == "" {
		address = requested
	}
	if address == "" {
		return "", &RPCError{
			Code:    "missing_controller_address",
			Message: "controller address is required",
		}
	}
	if requested != "" && knownhosts.Normalize(requested) != knownhosts.Normalize(address) {
		return "", &RPCError{
			Code:    "controller_address_mismatch",
			Message: fmt.Sprintf("this agent connects to controller %s; host keys for %q are not accepted", address, requested),
		}
	}
	// These have a meaning of their own in the host field of a known_hosts line.
	if strings.ContainsFunc(address, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("*?!,|#@", r)
	}) {
		return "", &RPCError{
			Code:    "invalid_controller_address",
			Message: fmt.Sprintf("%q is not a controller address", address),
		}
	}
	return address, nil
}

// controllerHostsLine is one line of a known_hosts file.
type controllerHostsLine struct {
	raw string // as written, without its line ending
	// pub and key (its canonical text) are set when the line pins a key for the
	// controller address; otherwise the line is kept as it is.
	pub ssh.PublicKey
	key string
	// otherHosts are the hosts besides the controller that the line pins.
	otherHosts []string
}

// withoutTarget is the line pinning only its other hosts.
func (l controllerHostsLine) withoutTarget() string {
	fields := strings.Fields(l.raw)
	return strings.Join(append([]string{strings.Join(l.otherHosts, ",")}, fields[1:]...), " ")
}

func readControllerKnownHosts(path string) ([]byte, os.FileMode, error) {
	mode := os.FileMode(0)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	data, err := os.ReadFile(path) // #nosec G304 -- path is an explicit agent configuration file and contents are strictly validated
	if err != nil && !os.IsNotExist(err) {
		return nil, mode, &RPCError{
			Code:    "known_hosts_read_failed",
			Message: err.Error(),
		}
	}
	return data, mode, nil
}

// splitKnownHostsLines splits a known_hosts file and finds the lines that pin a
// key for targetAddress. It reads a line as the dial does: a line with
// something else before the key type, such as key options, pins nothing.
func splitKnownHostsLines(data []byte, targetAddress string) []controllerHostsLine {
	if len(data) == 0 {
		return nil
	}
	parts := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	lines := make([]controllerHostsLine, 0, len(parts))
	for _, part := range parts {
		line := controllerHostsLine{raw: strings.TrimSuffix(part, "\r")}
		fields := strings.Fields(line.raw)
		if len(fields) >= 3 && !strings.HasPrefix(fields[0], "#") && knownHostMatchesAddress(fields[0], targetAddress) {
			pub, canonical, err := parseAuthorizedKeyLine(strings.Join(fields[1:], " "))
			if err == nil && pub.Type() == fields[1] {
				line.pub, line.key = pub, canonical
				for _, host := range strings.Split(fields[0], ",") {
					if host != "" && !knownHostMatchesAddress(host, targetAddress) {
						line.otherHosts = append(line.otherHosts, host)
					}
				}
			}
		}
		lines = append(lines, line)
	}
	return lines
}

func knownHostMatchesAddress(hostsField, targetAddress string) bool {
	for _, host := range strings.Split(hostsField, ",") {
		if knownhosts.Normalize(host) == targetAddress || strings.TrimSpace(host) == targetAddress {
			return true
		}
	}
	return false
}

func parseAuthorizedKeyLine(line string) (ssh.PublicKey, string, error) {
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(line)))
	if err != nil {
		return nil, "", &RPCError{
			Code:    "invalid_authorized_key",
			Message: err.Error(),
		}
	}
	return pub, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))), nil
}

// agentFileLockTimeout bounds how long an update waits for another writer.
// The lock is only ever held for one read and one small write.
const agentFileLockTimeout = 5 * time.Second

// agentFileLocks serialises, within this process, the writers of one file;
// the advisory lock below excludes other processes (and, being per open file
// description, other descriptors in this one).
var agentFileLocks sync.Map // lock path -> *sync.Mutex

// withAgentFileLock runs fn holding an exclusive lock on path+".lock": a
// process-wide mutex plus an advisory lock (flock on Unix, LockFileEx on
// Windows) on the sidecar. For a known_hosts file this is the very sidecar
// internal/transport locks around its pins, so the controller-key updates
// here and the reverse dial's first-use pinning cannot interleave. The
// sidecar is never removed: unlinking it would let another writer lock a new
// inode while the current holder still owns the old one. Acquisition is
// bounded and fails closed.
func withAgentFileLock(path string, fn func() error) (retErr error) {
	lockPath := path + ".lock"
	mu, _ := agentFileLocks.LoadOrStore(lockPath, new(sync.Mutex))
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()

	file, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- fixed sidecar next to an agent configuration file
	if err != nil {
		return fmt.Errorf("open %s: %w", lockPath, err)
	}
	defer func() {
		if closeErr := file.Close(); retErr == nil && closeErr != nil {
			retErr = fmt.Errorf("release %s: %w", lockPath, closeErr)
		}
	}()
	deadline := time.Now().Add(agentFileLockTimeout)
	for {
		acquired, lockErr := tryAgentFileLock(file)
		if lockErr != nil {
			return fmt.Errorf("lock %s: %w", lockPath, lockErr)
		}
		if acquired {
			return fn()
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("lock %s: timed out waiting for another writer", lockPath)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// writeFileAtomic replaces path with data: a temporary file in the same
// directory is written, given mode, flushed to disk and renamed over path,
// and the directory is then synced. A reader sees the old file or the new
// one, never a truncated or half-written one, and a failure before the
// rename leaves the old file untouched.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := fsx.Replace(tmpPath, path); err != nil {
		return err
	}
	// The new contents are in place; syncing the directory only makes the
	// rename itself durable, so a failure here is not reported as a failed
	// update (the caller would otherwise retry a change that already happened).
	syncAgentDir(dir)
	return nil
}

func syncAgentDir(dir string) {
	if runtime.GOOS == "windows" {
		return
	}
	d, err := os.Open(dir) // #nosec G304 -- directory of an agent configuration file
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}
