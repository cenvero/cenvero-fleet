// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// FND-0096: an address that silently drops packets (first in the list) must
// not hold up a reachable one; the second address is tried after the stagger
// and wins long before the first attempt's timeout.
func TestUpdateDialRacesAddressesAndSkipsABlackHole(t *testing.T) {
	t.Parallel()
	resolver := fixedUpdateResolver{"release.example": {
		net.ParseIP("2001:db8::1"),
		net.ParseIP("203.0.113.10"),
	}}
	var mu sync.Mutex
	var dialed []string
	dial := func(ctx context.Context, _, address string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, address)
		mu.Unlock()
		if strings.HasPrefix(address, "[2001:db8::1]") {
			<-ctx.Done() // black hole: only the attempt timeout ends it
			return nil, ctx.Err()
		}
		client, server := net.Pipe()
		go server.Close()
		return client, nil
	}
	dialContext := updateDialContext(resolver, dial, 10*time.Second)
	start := time.Now()
	conn, err := dialContext(context.Background(), "tcp", "release.example:443")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_ = conn.Close()
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("dial waited %v on the black-holed address", elapsed)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dialed) != 2 || !strings.HasPrefix(dialed[1], "203.0.113.10") {
		t.Fatalf("dialed %v, want both addresses", dialed)
	}
}

// Each attempt gets a fraction of the request timeout, and when every address
// fails all the errors are reported.
func TestUpdateDialBoundsEachAttempt(t *testing.T) {
	t.Parallel()
	if got := perAttemptDialTimeout(30 * time.Second); got != 10*time.Second {
		t.Fatalf("perAttemptDialTimeout(30s) = %v", got)
	}
	if got := perAttemptDialTimeout(time.Second); got != time.Second {
		t.Fatalf("perAttemptDialTimeout(1s) = %v", got)
	}
	resolver := fixedUpdateResolver{"release.example": {net.ParseIP("203.0.113.10"), net.ParseIP("203.0.113.11")}}
	dial := func(ctx context.Context, _, address string) (net.Conn, error) {
		<-ctx.Done()
		return nil, fmt.Errorf("timeout for %s: %w", address, ctx.Err())
	}
	start := time.Now()
	_, err := updateDialContext(resolver, dial, 200*time.Millisecond)(context.Background(), "tcp", "release.example:443")
	if err == nil || !strings.Contains(err.Error(), "203.0.113.10") || !strings.Contains(err.Error(), "203.0.113.11") {
		t.Fatalf("expected both failures, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("two bounded attempts took %v", elapsed)
	}
}

func TestDialOrderInterleavesFamilies(t *testing.T) {
	t.Parallel()
	ips := []net.IP{net.ParseIP("2001:db8::1"), net.ParseIP("2001:db8::2"), net.ParseIP("203.0.113.1"), net.ParseIP("203.0.113.2")}
	got := dialOrder("tcp", ips)
	want := []string{"2001:db8::1", "203.0.113.1", "2001:db8::2", "203.0.113.2"}
	for i := range want {
		if got[i].String() != want[i] {
			t.Fatalf("dialOrder = %v, want %v", got, want)
		}
	}
	if v4 := dialOrder("tcp4", ips); len(v4) != 2 || v4[0].To4() == nil {
		t.Fatalf("dialOrder(tcp4) = %v", v4)
	}
}

// busyFiles simulates Windows: a file a process runs from can be renamed but
// not replaced or removed, and the "running" mark moves with the file.
type busyFiles struct {
	mu   sync.Mutex
	busy map[string]bool
}

func (b *busyFiles) move(source, target string, replace bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, err := os.Lstat(target); err == nil {
		if !replace {
			return &os.LinkError{Op: "move", Old: source, New: target, Err: os.ErrExist}
		}
		if b.busy[target] {
			return &os.LinkError{Op: "move", Old: source, New: target, Err: errors.New("access denied: file in use")}
		}
	}
	if err := os.Rename(source, target); err != nil {
		return err
	}
	if b.busy[source] {
		delete(b.busy, source)
		b.busy[target] = true
	}
	return nil
}

func (b *busyFiles) remove(path string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.busy[path] {
		return errors.New("access denied: file in use")
	}
	return os.Remove(path)
}

// FND-0105/FND-0106: two updates in one process (the running image stays
// busy under its moved-aside name) both succeed, each old image gets its own
// name, and a target nothing runs from is replaced in one move.
func TestReplaceAsideHandlesARunningExecutableTwice(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "fleet-agent.exe")
	if err := os.WriteFile(target, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := &busyFiles{busy: map[string]bool{target: true}}
	for _, version := range []string{"v2", "v3"} {
		staged := target + ".new"
		if err := os.WriteFile(staged, []byte(version), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := replaceAside(staged, target, files.move, files.remove); err != nil {
			t.Fatalf("replace with %s: %v", version, err)
		}
		assertFileContent(t, target, []byte(version), "target")
	}
	if _, err := os.Stat(target + ".old-1"); err != nil {
		t.Fatalf("running image was not kept under a unique name: %v", err)
	}
	if _, err := os.Stat(target + ".old-2"); !os.IsNotExist(err) {
		t.Fatalf("v2 (not running) should have been replaced in place, got .old-2: %v", err)
	}

	// Once the old image is no longer in use, cleanup removes it.
	files.mu.Lock()
	files.busy = map[string]bool{}
	files.mu.Unlock()
	if err := os.WriteFile(target+".old", []byte("legacy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target+".old-x", []byte("not ours"), 0o644); err != nil {
		t.Fatal(err)
	}
	cleanupReplacedFiles(target, files.remove)
	for _, name := range []string{".old", ".old-1"} {
		if _, err := os.Stat(target + name); !os.IsNotExist(err) {
			t.Fatalf("%s was not cleaned up: %v", name, err)
		}
	}
	if _, err := os.Stat(target + ".old-x"); err != nil {
		t.Fatalf("cleanup removed a file it does not own: %v", err)
	}
}

// When the staged file cannot be moved in, the original goes back.
func TestReplaceAsideRestoresTheOriginalOnFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "fleet.exe")
	if err := os.WriteFile(target, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := &busyFiles{busy: map[string]bool{target: true}}
	failing := func(source, dest string, replace bool) error {
		if strings.HasSuffix(source, ".new") {
			return errors.New("disk full")
		}
		return files.move(source, dest, replace)
	}
	if err := replaceAside(target+".new", target, failing, files.remove); err == nil {
		t.Fatal("replace reported success")
	}
	assertFileContent(t, target, []byte("v1"), "restored target")
}

// FND-0104: a replacement that happened but whose directory flush failed is
// reported as an applied update with a warning, not undone.
func TestApplyKeepsAReplacementWhoseFlushFailed(t *testing.T) {
	t.Parallel()
	ops := defaultUpdateFileOps()
	ops.replace = func(staged, target string) error {
		if err := os.Rename(staged, target); err != nil {
			return err
		}
		return &replacedNotDurableError{err: errors.New("EIO")}
	}
	configDir := trustedTestConfigDir(t)
	executablePath := writeTestExecutable(t, []byte("old"), 0o755)
	result, err := applyTestBinary(t, configDir, executablePath, "v1.2.3", []byte("new"), testManifestNow, ops)
	if err != nil || !result.Applied {
		t.Fatalf("apply: %+v %v", result, err)
	}
	if !strings.Contains(result.Note, "could not be flushed") {
		t.Fatalf("missing durability warning: %q", result.Note)
	}
	assertFileContent(t, executablePath, []byte("new"), "executable")
	if _, err := os.Stat(rollbackStatePath(configDir)); err != nil {
		t.Fatalf("rollback state was not written: %v", err)
	}
}

// Advisor-decided sudo item: a root run against a config dir root does not
// own keeps the lock, journal, rollback state, backups and manifest record in
// a root-owned 0700 directory, writes nothing into the user's dir, and can be
// rolled back from there.
func TestRootRunKeepsUpdateStateOutOfTheUsersConfigDir(t *testing.T) {
	t.Parallel()
	if uid, known, err := pathOwnerUID(t.TempDir()); err != nil || !known || uid == 0 {
		t.Skip("needs a non-root owner for the test config dir")
	}
	configDir := trustedTestConfigDir(t)
	base := filepath.Join(t.TempDir(), "update-state")
	locator := updateStateLocator{euid: func() int { return 0 }, base: base}
	executablePath := writeTestExecutable(t, []byte("old"), 0o755)

	key := newTestMinisignKey(t)
	release := newTestRelease(t, key, "v1.2.3", 1, testManifestNow, time.Hour)
	trust := trustSet{minisign: []string{key.public}}
	result, err := Apply(context.Background(), ApplyOptions{
		ManifestURL: testManifestURL, Channel: "stable", ConfigDir: configDir, ExecutablePath: executablePath,
		CurrentVersion: "v1.0.0", DownloadURL: release.download, Now: func() time.Time { return testManifestNow },
		trust: &trust, manifestBody: release.manifestBody, stateLocator: &locator,
	})
	if err != nil || !result.Applied {
		t.Fatalf("apply: %+v %v", result, err)
	}
	stateDir, redirected, err := locator.resolve(configDir)
	if err != nil || !redirected || !strings.HasPrefix(stateDir, base) {
		t.Fatalf("resolve = %q %v %v", stateDir, redirected, err)
	}
	if !strings.HasPrefix(result.RollbackState, stateDir) || !strings.HasPrefix(result.BackupPath, stateDir) || !strings.Contains(result.Note, stateDir) {
		t.Fatalf("state not kept in %s: %+v", stateDir, result)
	}
	info, err := os.Stat(stateDir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("state dir mode: %v %v", info, err)
	}
	for _, rel := range []string{"data", "backups"} {
		if _, err := os.Stat(filepath.Join(configDir, rel)); !os.IsNotExist(err) {
			t.Fatalf("root run wrote %s into the user's config dir: %v", rel, err)
		}
	}
	plain := updateStateLocator{euid: func() int { return 1000 }, base: base}
	if !rollbackAvailable(configDir, locator) || rollbackAvailable(configDir, plain) {
		t.Fatal("the recorded apply must be found by root, and only by root")
	}
	if other := trustedTestConfigDir(t); rollbackAvailable(other, locator) {
		t.Fatal("a config dir without an apply has a rollback")
	} else if dir, _, _ := locator.locate(other); dirExists(dir) {
		t.Fatal("looking for a rollback created the state directory")
	}
	rolledBack, err := rollbackAt(configDir, executablePath, locator, defaultUpdateFileOps())
	if err != nil || !rolledBack.Restored {
		t.Fatalf("rollback: %+v %v", rolledBack, err)
	}
	assertFileContent(t, executablePath, []byte("old"), "rolled back executable")

	// Not root: the config dir itself, as before.
	if dir, redirected, err := plain.resolve(configDir); err != nil || redirected || dir != configDir {
		t.Fatalf("non-root resolve = %q %v %v", dir, redirected, err)
	}
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
