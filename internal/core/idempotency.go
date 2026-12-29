// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
)

// IdempotencyStore is a controller-side cache that maps an idempotency key to a
// previously-computed result, with a per-entry expiry. It lets a retried
// operation (e.g. `fleet exec --idempotency-key K ...`) return the cached
// result instead of re-running the side effect.
//
// Entries are persisted as a single JSON document at
// <configDir>/data/idempotency.json (0600). It is a read/modify/write store
// opened from a config dir and kept off *App so it does not require touching
// app.go.
//
// A key whose result is not stored yet is "in flight" from the Get that
// missed it until the Put that stores it: Get takes a lock of the key's own
// (a file under <configDir>/data/idempotency-running/) and Put releases it,
// so another process's Get for the same key waits for the result instead of
// missing and running the command a second time while the first run still
// goes. The lock belongs to the process: if it dies before its Put, the lock
// is released with it and the next Get misses, as the cache cannot know
// whether that run did anything. Call Close when done with the store, to
// release keys that were never Put (a dry run).
type IdempotencyStore struct {
	path string
	mu   sync.Mutex
	// running holds the key locks this store has taken and not yet released.
	running map[string]*os.File
}

// idempotencyWaitLog is told, once per wait, that Get waits for another
// process; idempotencyWaitPoll is how often it tries again.
var (
	idempotencyWaitLog  io.Writer = os.Stderr
	idempotencyWaitPoll           = 200 * time.Millisecond
)

// idempotencyEntry is the on-disk shape of a single cached result. ExpiresAt is
// stored in UTC; an entry is a miss once time.Now() is at or past it.
type idempotencyEntry struct {
	Result    string    `json:"result"`
	ExpiresAt time.Time `json:"expires_at"`
}

// idempotencyDocument is the on-disk JSON shape: key -> entry.
type idempotencyDocument struct {
	Entries map[string]idempotencyEntry `json:"entries"`
}

// NewIdempotencyStore opens (without reading) an idempotency store rooted at
// configDir. If configDir is empty the default config dir is used.
func NewIdempotencyStore(configDir string) *IdempotencyStore {
	if configDir == "" {
		configDir = DefaultConfigDir("")
	}
	return &IdempotencyStore{path: IdempotencyPath(configDir)}
}

// IdempotencyPath returns the on-disk location of the idempotency document for a
// config dir.
func IdempotencyPath(configDir string) string {
	return filepath.Join(configDir, "data", "idempotency.json")
}

func (s *IdempotencyStore) withWriteLock(fn func() error) error {
	return withAdvisoryFileLock(s.path+".lock", fn)
}

func (s *IdempotencyStore) read() (idempotencyDocument, error) {
	doc := idempotencyDocument{Entries: map[string]idempotencyEntry{}}
	data, err := fsx.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return doc, nil
		}
		return doc, fmt.Errorf("read idempotency cache: %w", err)
	}
	if len(data) == 0 {
		return doc, nil
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return doc, fmt.Errorf("decode idempotency cache: %w", err)
	}
	if doc.Entries == nil {
		doc.Entries = map[string]idempotencyEntry{}
	}
	return doc, nil
}

func (s *IdempotencyStore) write(doc idempotencyDocument) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("encode idempotency cache: %w", err)
	}
	// Atomic write: temp file in the same dir -> chmod 0600 -> rename.
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".idempotency-*.json")
	if err != nil {
		return fmt.Errorf("write idempotency cache: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write idempotency cache: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write idempotency cache: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write idempotency cache: %w", err)
	}
	if err := fsx.Replace(tmpPath, s.path); err != nil {
		return fmt.Errorf("write idempotency cache: %w", err)
	}
	return nil
}

// Get returns the cached result for key. The second return value is false on a
// miss: the key is absent, or its entry has expired, or the cache could not be
// read. Expired entries are pruned lazily so the cache file does not grow
// without bound. While another process runs the same key, Get waits for its
// result. After a miss the key stays in flight until Put (see
// IdempotencyStore).
func (s *IdempotencyStore) Get(key string) (string, bool) {
	result, ok, _ := s.Lookup(key)
	return result, ok
}

// Lookup is Get, but reports a cache that cannot be read or written instead
// of calling it a miss: a caller that runs the command anyway would run it
// again on every retry, which is what the key is there to prevent.
func (s *IdempotencyStore) Lookup(key string) (string, bool, error) {
	if key == "" {
		return "", false, nil
	}
	if err := s.claim(key); err != nil {
		return "", false, err
	}
	var result string
	var hit bool
	// Under the cross-process lock: dropping an expired entry rewrites the
	// whole document, and doing that unlocked could put back a document read
	// before another process's Put, losing that Put's entry.
	err := s.withWriteLock(func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		doc, err := s.read()
		if err != nil {
			return err
		}
		entry, ok := doc.Entries[key]
		if !ok {
			return nil
		}
		if s.expired(entry) {
			// Prune the stale entry; ignore write errors so a read-only cache
			// still reports the miss correctly.
			delete(doc.Entries, key)
			_ = s.write(doc)
			return nil
		}
		result, hit = entry.Result, true
		return nil
	})
	if hit {
		s.release(key)
	}
	return result, hit, err
}

// Put stores result under key with the given time-to-live. A non-positive ttl
// is rejected so callers cannot accidentally insert an already-expired (or
// never-expiring) entry. An empty key is also rejected. Put ends the key's
// time in flight, even when it fails.
func (s *IdempotencyStore) Put(key, result string, ttl time.Duration) error {
	if key == "" {
		return fmt.Errorf("idempotency key must not be empty")
	}
	defer s.release(key)
	if ttl <= 0 {
		return fmt.Errorf("idempotency ttl must be positive")
	}
	return s.withWriteLock(func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		doc, err := s.read()
		if err != nil {
			return err
		}
		// Opportunistically drop any other expired entries while we hold the lock.
		for k, e := range doc.Entries {
			if k != key && s.expired(e) {
				delete(doc.Entries, k)
			}
		}
		doc.Entries[key] = idempotencyEntry{
			Result:    result,
			ExpiresAt: time.Now().UTC().Add(ttl),
		}
		return s.write(doc)
	})
}

// Close releases the keys this store still holds in flight.
func (s *IdempotencyStore) Close() error {
	s.mu.Lock()
	keys := make([]string, 0, len(s.running))
	for k := range s.running {
		keys = append(keys, k)
	}
	s.mu.Unlock()
	for _, k := range keys {
		s.release(k)
	}
	return nil
}

// runLockPath is the file whose lock marks key as in flight.
func (s *IdempotencyStore) runLockPath(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(filepath.Dir(s.path), "idempotency-running", hex.EncodeToString(sum[:])+".lock")
}

// claim takes key's in-flight lock, waiting while another process (or
// another store) holds it. A key this store already holds is not waited for:
// that would wait for itself.
func (s *IdempotencyStore) claim(key string) error {
	s.mu.Lock()
	_, held := s.running[key]
	s.mu.Unlock()
	if held {
		return nil
	}
	path := s.runLockPath(key)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create idempotency lock directory: %w", err)
	}
	told := false
	for {
		file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- a hash-named file inside the controller's own data dir
		if err != nil {
			return fmt.Errorf("open idempotency lock: %w", err)
		}
		acquired, err := fsx.TryLock(file)
		if err != nil {
			_ = file.Close()
			return fmt.Errorf("acquire idempotency lock: %w", err)
		}
		if acquired {
			// The holder removes the file before it lets go (see release), so
			// a lock taken on a file that is no longer at path guards nothing:
			// open the path again.
			if sameFileAtPath(file, path) {
				s.mu.Lock()
				if s.running == nil {
					s.running = map[string]*os.File{}
				}
				s.running[key] = file
				s.mu.Unlock()
				return nil
			}
			_ = fsx.Unlock(file)
			continue
		}
		_ = file.Close()
		if !told {
			told = true
			_, _ = fmt.Fprintln(idempotencyWaitLog, "fleet: another fleet command is running with the same idempotency key; waiting for its result")
		}
		time.Sleep(idempotencyWaitPoll)
	}
}

// release lets go of key's in-flight lock, removing its file first (while
// still holding it) so lock files do not pile up. A process that opened the
// file before it was removed finds it gone once it gets the lock, and opens
// the path again.
func (s *IdempotencyStore) release(key string) {
	s.mu.Lock()
	file := s.running[key]
	delete(s.running, key)
	s.mu.Unlock()
	if file == nil {
		return
	}
	path := s.runLockPath(key)
	removed := os.Remove(path) == nil
	_ = fsx.Unlock(file)
	if !removed {
		// Windows does not remove a file that is open; one another process
		// has opened by now stays, which is harmless.
		_ = os.Remove(path)
	}
}

// sameFileAtPath reports whether path still names the open file.
func sameFileAtPath(file *os.File, path string) bool {
	held, err := file.Stat()
	if err != nil {
		return false
	}
	current, err := os.Stat(path)
	return err == nil && os.SameFile(held, current)
}

// expired reports whether an entry is at or past its expiry as of now.
func (s *IdempotencyStore) expired(e idempotencyEntry) bool {
	return !time.Now().UTC().Before(e.ExpiresAt)
}
