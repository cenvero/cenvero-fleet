// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"bufio"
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
	address := strings.TrimSpace(payload.Address)
	if address == "" {
		address = strings.TrimSpace(m.address)
	}
	if address == "" {
		return proto.ControllerKnownHostsResult{}, &RPCError{
			Code:    "missing_controller_address",
			Message: "controller address is required",
		}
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
	err := withAgentFileLock(m.path, func() error {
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
	entries, passthrough, mode, err := readKnownHostEntries(m.path, normalizedAddress)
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

	filtered := make([]knownHostEntry, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if _, remove := removeSet[entry.Key]; remove {
			continue
		}
		if _, duplicate := seen[entry.Key]; duplicate {
			continue
		}
		seen[entry.Key] = struct{}{}
		filtered = append(filtered, entry)
	}

	for _, key := range payload.AddKeys {
		pub, canonical, err := parseAuthorizedKeyLine(key)
		if err != nil {
			return proto.ControllerKnownHostsResult{}, err
		}
		if _, exists := seen[canonical]; exists {
			continue
		}
		seen[canonical] = struct{}{}
		filtered = append(filtered, knownHostEntry{
			Address: normalizedAddress,
			Key:     canonical,
			Raw:     strings.TrimSpace(knownhosts.Line([]string{normalizedAddress}, pub)),
		})
	}

	lines := make([]string, 0, len(passthrough)+len(filtered))
	lines = append(lines, passthrough...)
	fingerprints := make([]string, 0, len(filtered))
	for _, entry := range filtered {
		lines = append(lines, entry.Raw)
		pub, _, err := parseKnownHostRawLine(entry.Raw)
		if err == nil {
			fingerprints = append(fingerprints, ssh.FingerprintSHA256(pub))
		}
	}
	slices.Sort(fingerprints)

	content := strings.Join(lines, "\n")
	if content != "" {
		content += "\n"
	}
	if mode == 0 {
		mode = 0o600
	}
	if err := writeFileAtomic(m.path, []byte(content), mode); err != nil {
		return proto.ControllerKnownHostsResult{}, &RPCError{
			Code:    "known_hosts_write_failed",
			Message: err.Error(),
		}
	}

	return proto.ControllerKnownHostsResult{
		Address:      normalizedAddress,
		EntryCount:   len(filtered),
		Fingerprints: fingerprints,
	}, nil
}

type knownHostEntry struct {
	Address string
	Key     string
	Raw     string
}

func readKnownHostEntries(path, targetAddress string) ([]knownHostEntry, []string, os.FileMode, error) {
	info, err := os.Stat(path)
	mode := os.FileMode(0)
	if err == nil {
		mode = info.Mode().Perm()
	}
	data, err := os.ReadFile(path) // #nosec G304 -- path is an explicit agent configuration file and contents are strictly validated
	switch {
	case err == nil:
	case os.IsNotExist(err):
		return nil, nil, mode, nil
	default:
		return nil, nil, mode, &RPCError{
			Code:    "known_hosts_read_failed",
			Message: err.Error(),
		}
	}

	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	entries := make([]knownHostEntry, 0, 4)
	passthrough := make([]string, 0, 4)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 || strings.HasPrefix(fields[0], "#") {
			passthrough = append(passthrough, line)
			continue
		}
		pub, canonical, err := parseKnownHostRawLine(line)
		if err != nil {
			passthrough = append(passthrough, line)
			continue
		}
		if !knownHostMatchesAddress(fields[0], targetAddress) {
			passthrough = append(passthrough, line)
			continue
		}
		entries = append(entries, knownHostEntry{
			Address: targetAddress,
			Key:     canonical,
			Raw:     strings.TrimSpace(knownhosts.Line([]string{targetAddress}, pub)),
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, nil, mode, &RPCError{
			Code:    "known_hosts_read_failed",
			Message: err.Error(),
		}
	}
	return entries, passthrough, mode, nil
}

func knownHostMatchesAddress(hostsField, targetAddress string) bool {
	for _, host := range strings.Split(hostsField, ",") {
		if knownhosts.Normalize(host) == targetAddress || strings.TrimSpace(host) == targetAddress {
			return true
		}
	}
	return false
}

func parseKnownHostRawLine(line string) (ssh.PublicKey, string, error) {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) < 3 {
		return nil, "", &RPCError{
			Code:    "invalid_known_hosts_entry",
			Message: "known_hosts entry must include host and public key",
		}
	}
	return parseAuthorizedKeyLine(strings.Join(fields[1:], " "))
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
	if err := os.Rename(tmpPath, path); err != nil {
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
