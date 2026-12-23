// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build unix

package agent

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/cenvero/fleet/pkg/proto"
)

// FND-0203: a link, a second name of another file, or a pipe at the queue's
// path is not followed, changed or waited on.
func TestMetricsQueueRefusesPlantedFiles(t *testing.T) {
	const content = "root:x:0:0\n"
	for name, plant := range map[string]func(target, path string) error{
		"symlink":  os.Symlink,
		"hardlink": os.Link,
		"fifo":     func(_, path string) error { return syscall.Mkfifo(path, 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			target, path := filepath.Join(dir, "target"), filepath.Join(dir, "queue")
			if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := plant(target, path); err != nil {
				t.Fatal(err)
			}
			queue := NewFileMetricsQueue(path)
			if err := queue.Enqueue(proto.MetricsSnapshot{}); err == nil {
				t.Error("Enqueue used the planted file")
			}
			if _, err := queue.Peek(); err == nil {
				t.Error("Peek read the planted file")
			}
			data, err := os.ReadFile(target)
			if err != nil || string(data) != content {
				t.Fatalf("the target now holds %q, %v", data, err)
			}
			if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o644 {
				t.Fatalf("the target's mode changed: %v, %v", info.Mode(), err)
			}
		})
	}
}

// The file undecodable lines are set aside in is not followed either.
func TestMetricsQueueQuarantineDoesNotFollowLinks(t *testing.T) {
	dir := t.TempDir()
	target, path := filepath.Join(dir, "target"), filepath.Join(dir, "queue")
	if err := os.WriteFile(target, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path+".corrupt"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileMetricsQueue(path).Peek(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(target); string(data) != "keep\n" {
		t.Fatalf("a bad line was written through the link: %q", data)
	}
}

// A queue that belongs to another user is not used.
func TestMetricsQueueRefusesAnotherUsersFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Skip("files of root are always trusted")
	}
	old := agentEUID
	agentEUID = func() int { return os.Geteuid() + 1 }
	t.Cleanup(func() { agentEUID = old })
	if err := NewFileMetricsQueue(path).Enqueue(proto.MetricsSnapshot{}); err == nil {
		t.Fatal("Enqueue wrote to another user's file")
	}
}
