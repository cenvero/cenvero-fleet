// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
)

func TestMetricsQueuePeekRequiresAcknowledgement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.jsonl")
	queue := NewFileMetricsQueue(path).(*fileMetricsQueue)
	first := proto.MetricsSnapshot{Timestamp: time.Unix(1, 0).UTC(), ProcessCount: 1}
	if err := queue.Enqueue(first); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	batch, err := queue.Peek()
	if err != nil {
		t.Fatalf("Peek: %v", err)
	}
	if batch.ID == "" || len(batch.Snapshots) != 1 {
		t.Fatalf("unexpected batch: %#v", batch)
	}
	if data, err := os.ReadFile(path); err != nil || len(data) == 0 {
		t.Fatalf("Peek removed queue data: data=%q err=%v", data, err)
	}

	repeated, err := queue.Peek()
	if err != nil {
		t.Fatalf("second Peek: %v", err)
	}
	if repeated.ID != batch.ID || len(repeated.Snapshots) != 1 {
		t.Fatalf("second Peek returned a different in-flight batch: %#v", repeated)
	}
	if err := queue.Acknowledge(batch.ID); err != nil {
		t.Fatalf("Acknowledge: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || len(data) != 0 {
		t.Fatalf("acknowledged queue = %q, err=%v; want empty", data, err)
	}
}

func TestMetricsQueueAcknowledgementPreservesConcurrentAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.jsonl")
	queue := NewFileMetricsQueue(path).(*fileMetricsQueue)
	first := proto.MetricsSnapshot{Timestamp: time.Unix(1, 0).UTC(), ProcessCount: 1}
	second := proto.MetricsSnapshot{Timestamp: time.Unix(2, 0).UTC(), ProcessCount: 2}
	if err := queue.Enqueue(first); err != nil {
		t.Fatalf("Enqueue first: %v", err)
	}
	batch, err := queue.Peek()
	if err != nil {
		t.Fatalf("Peek: %v", err)
	}
	if err := queue.Enqueue(second); err != nil {
		t.Fatalf("Enqueue second: %v", err)
	}
	if err := queue.Acknowledge(batch.ID); err != nil {
		t.Fatalf("Acknowledge: %v", err)
	}

	next, err := queue.Peek()
	if err != nil {
		t.Fatalf("Peek next: %v", err)
	}
	if len(next.Snapshots) != 1 || next.Snapshots[0].ProcessCount != 2 {
		t.Fatalf("next batch = %#v, want only concurrent append", next)
	}
}

func TestMetricsQueueFailedAcknowledgementKeepsBatchPending(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.jsonl")
	queue := NewFileMetricsQueue(path).(*fileMetricsQueue)
	if err := queue.Enqueue(proto.MetricsSnapshot{Timestamp: time.Unix(1, 0).UTC()}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	batch, err := queue.Peek()
	if err != nil {
		t.Fatalf("Peek: %v", err)
	}

	injected := errors.New("injected rename failure")
	queue.rename = func(string, string) error { return injected }
	if err := queue.Acknowledge(batch.ID); !errors.Is(err, injected) {
		t.Fatalf("Acknowledge error = %v, want injected failure", err)
	}
	retry, err := queue.Peek()
	if err != nil {
		t.Fatalf("Peek after failed acknowledgement: %v", err)
	}
	if retry.ID != batch.ID || len(retry.Snapshots) != 1 {
		t.Fatalf("failed acknowledgement lost or changed batch: %#v", retry)
	}

	queue.rename = os.Rename
	if err := queue.Acknowledge(batch.ID); err != nil {
		t.Fatalf("retry Acknowledge: %v", err)
	}
}

func TestMetricsQueueRejectsWrongAcknowledgement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.jsonl")
	queue := NewFileMetricsQueue(path).(*fileMetricsQueue)
	if err := queue.Enqueue(proto.MetricsSnapshot{Timestamp: time.Unix(1, 0).UTC()}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if _, err := queue.Peek(); err != nil {
		t.Fatalf("Peek: %v", err)
	}
	if err := queue.Acknowledge("wrong-batch"); err == nil {
		t.Fatal("wrong batch acknowledgement succeeded")
	}
	if data, err := os.ReadFile(path); err != nil || len(data) == 0 {
		t.Fatalf("wrong acknowledgement removed data: data=%q err=%v", data, err)
	}
}

func TestMetricsQueueSyncsParentAfterCreationAndReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "metrics.jsonl")
	queue := NewFileMetricsQueue(path).(*fileMetricsQueue)
	var synced []string
	fileSyncs := 0
	queue.syncFile = func(file *os.File) error {
		fileSyncs++
		return file.Sync()
	}
	queue.syncDir = func(path string) error {
		synced = append(synced, path)
		return nil
	}

	if err := queue.Enqueue(proto.MetricsSnapshot{Timestamp: time.Unix(1, 0).UTC()}); err != nil {
		t.Fatalf("Enqueue first: %v", err)
	}
	if fileSyncs != 1 {
		t.Fatalf("file syncs after creation = %d, want 1", fileSyncs)
	}
	if len(synced) != 1 || synced[0] != dir {
		t.Fatalf("creation directory syncs = %#v, want [%q]", synced, dir)
	}
	if err := queue.Enqueue(proto.MetricsSnapshot{Timestamp: time.Unix(2, 0).UTC()}); err != nil {
		t.Fatalf("Enqueue second: %v", err)
	}
	if fileSyncs != 2 {
		t.Fatalf("file syncs after append = %d, want 2", fileSyncs)
	}
	if len(synced) != 1 {
		t.Fatalf("append unexpectedly resynced existing directory: %#v", synced)
	}
	batch, err := queue.Peek()
	if err != nil {
		t.Fatalf("Peek: %v", err)
	}
	if err := queue.Acknowledge(batch.ID); err != nil {
		t.Fatalf("Acknowledge: %v", err)
	}
	if fileSyncs != 3 {
		t.Fatalf("file syncs after replacement = %d, want 3", fileSyncs)
	}
	if len(synced) != 2 || synced[1] != dir {
		t.Fatalf("replacement directory syncs = %#v, want creation and replacement", synced)
	}
}

func TestMetricsQueueCreationSyncFailureIsReportedWithDataRetained(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.jsonl")
	queue := NewFileMetricsQueue(path).(*fileMetricsQueue)
	injected := errors.New("injected directory fsync failure")
	queue.syncDir = func(string) error { return injected }
	if err := queue.Enqueue(proto.MetricsSnapshot{Timestamp: time.Unix(1, 0).UTC(), ProcessCount: 9}); !errors.Is(err, injected) {
		t.Fatalf("Enqueue error = %v, want injected fsync failure", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		t.Fatalf("fsync failure lost queue data: data=%q err=%v", data, err)
	}
	queue.syncDir = syncMetricsQueueDir
	batch, err := queue.Peek()
	if err != nil {
		t.Fatalf("Peek retained data: %v", err)
	}
	if len(batch.Snapshots) != 1 || batch.Snapshots[0].ProcessCount != 9 {
		t.Fatalf("retained batch = %#v", batch)
	}
}

func queuedLine(t *testing.T, processCount uint64) string {
	t.Helper()
	data, err := json.Marshal(proto.MetricsSnapshot{Timestamp: time.Unix(int64(processCount), 0).UTC(), ProcessCount: processCount})
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

// FND-0201: an undecodable line — a torn append, a damaged line, a line over
// the old 1 MiB scanner cap — is set aside and skipped. It used to fail every
// peek, so the offline backlog was never replayed.
func TestMetricsQueueSkipsAndQuarantinesUndecodableLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.jsonl")
	content := `{"timestamp":"2026-01-01T00:00:00Z","cpu_per` + "\n" +
		queuedLine(t, 1) +
		strings.Repeat("x", 3<<19) + "\n" +
		queuedLine(t, 2)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	queue := NewFileMetricsQueue(path).(*fileMetricsQueue)

	batch, err := queue.PeekPage(100)
	if err != nil {
		t.Fatalf("PeekPage: %v", err)
	}
	if len(batch.Snapshots) != 2 || batch.Snapshots[0].ProcessCount != 1 || batch.Snapshots[1].ProcessCount != 2 {
		t.Fatalf("batch = %+v, want the two good snapshots", batch.Snapshots)
	}
	if err := queue.Acknowledge(batch.ID); err != nil {
		t.Fatalf("Acknowledge: %v", err)
	}
	if rest, err := queue.Peek(); err != nil || len(rest.Snapshots) != 0 {
		t.Fatalf("queue after ack = %+v, %v; want empty", rest, err)
	}
	quarantined, err := os.ReadFile(path + ".corrupt")
	if err != nil || !strings.Contains(string(quarantined), `"cpu_per`) {
		t.Fatalf("quarantine = %d bytes, %v; want the bad lines kept for inspection", len(quarantined), err)
	}
}

// FND-0201: a page made only of bad lines does not stop the replay: the bad
// lines leave the queue and the page holds the good snapshots after them.
func TestMetricsQueueBadFirstPageDoesNotHideTheBacklog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.jsonl")
	content := "not json\n{\n" + queuedLine(t, 7) + queuedLine(t, 8)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	queue := NewFileMetricsQueue(path).(*fileMetricsQueue)
	batch, err := queue.PeekPage(2)
	if err != nil {
		t.Fatalf("PeekPage: %v", err)
	}
	if len(batch.Snapshots) != 2 || batch.Snapshots[0].ProcessCount != 7 {
		t.Fatalf("first page = %+v, want snapshots 7 and 8", batch.Snapshots)
	}
}

// FND-0201: an append cut short leaves a fragment with no newline; the next
// record starts on its own line instead of being joined to the fragment.
func TestMetricsQueueTornAppendDoesNotSwallowTheNextRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.jsonl")
	if err := os.WriteFile(path, []byte(queuedLine(t, 1)+`{"timestamp":"2026-01-0`), 0o600); err != nil {
		t.Fatal(err)
	}
	queue := NewFileMetricsQueue(path).(*fileMetricsQueue)
	if err := queue.Enqueue(proto.MetricsSnapshot{Timestamp: time.Unix(2, 0).UTC(), ProcessCount: 2}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	batch, err := queue.Peek()
	if err != nil {
		t.Fatalf("Peek: %v", err)
	}
	if len(batch.Snapshots) != 2 || batch.Snapshots[1].ProcessCount != 2 {
		t.Fatalf("batch = %+v, want the record appended after the torn one", batch.Snapshots)
	}
}

// FND-0202: when the directory sync after the rename fails, the batch has
// still been removed. The acknowledgement counts and later peeks work; they
// used to fail until the agent restarted.
func TestMetricsQueueAckSurvivesDirectorySyncFailureAfterRename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.jsonl")
	queue := NewFileMetricsQueue(path).(*fileMetricsQueue)
	enqueueN(t, queue, 1, 2)
	batch, err := queue.PeekPage(1)
	if err != nil {
		t.Fatal(err)
	}
	queue.syncDir = func(string) error { return errors.New("injected directory fsync failure") }
	if err := queue.Acknowledge(batch.ID); err != nil {
		t.Fatalf("Acknowledge after a completed rename = %v, want success", err)
	}
	queue.syncDir = syncMetricsQueueDir
	next, err := queue.PeekPage(1)
	if err != nil {
		t.Fatalf("PeekPage after the acknowledgement: %v", err)
	}
	if len(next.Snapshots) != 1 || next.Snapshots[0].ProcessCount != 2 {
		t.Fatalf("next page = %+v, want snapshot 2", next.Snapshots)
	}
	if err := queue.Acknowledge(batch.ID); err != nil {
		t.Fatalf("a retried acknowledgement of the removed batch = %v, want success", err)
	}
}

// FND-0202: a queue that changed under an in-flight batch (another writer, a
// replacement that reported an error after its rename) hands out a fresh
// batch instead of failing every peek.
func TestMetricsQueueRecoversFromAStaleInFlightBatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.jsonl")
	queue := NewFileMetricsQueue(path).(*fileMetricsQueue)
	enqueueN(t, queue, 1, 3)
	stale, err := queue.PeekPage(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(queuedLine(t, 9)), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh, err := queue.PeekPage(1)
	if err != nil {
		t.Fatalf("PeekPage after the queue changed: %v", err)
	}
	if fresh.ID == stale.ID || len(fresh.Snapshots) != 1 || fresh.Snapshots[0].ProcessCount != 9 {
		t.Fatalf("fresh batch = %+v", fresh)
	}
	if err := queue.Acknowledge(stale.ID); err == nil {
		t.Fatal("the stale batch was acknowledged")
	}
	if err := queue.Acknowledge(fresh.ID); err != nil {
		t.Fatalf("Acknowledge(fresh): %v", err)
	}
}

// FND-0201: when the bad lines heading the queue cannot be removed (the
// rewrite fails, e.g. on a full disk), the empty page is not pinned as the
// in-flight batch — the controller never acknowledges an empty batch — so
// the cleanup is retried and the backlog replays once it succeeds.
func TestMetricsQueueUncleanableBadPageIsNotPinned(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.jsonl")
	if err := os.WriteFile(path, []byte("not json\n"+queuedLine(t, 5)), 0o600); err != nil {
		t.Fatal(err)
	}
	queue := NewFileMetricsQueue(path).(*fileMetricsQueue)
	queue.rename = func(string, string) error { return errors.New("injected: no space left on device") }
	first, err := queue.PeekPage(1)
	if err != nil {
		t.Fatalf("PeekPage: %v", err)
	}
	if len(first.Snapshots) != 0 {
		t.Fatalf("first page = %+v, want nothing decodable", first.Snapshots)
	}
	queue.rename = os.Rename
	next, err := queue.PeekPage(1)
	if err != nil {
		t.Fatalf("PeekPage after the disk recovered: %v", err)
	}
	if len(next.Snapshots) != 1 || next.Snapshots[0].ProcessCount != 5 {
		t.Fatalf("page after the disk recovered = %+v, want snapshot 5", next.Snapshots)
	}
}
