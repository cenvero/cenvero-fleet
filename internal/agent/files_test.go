// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cenvero/fleet/pkg/proto"
)

func TestValidateTransferPathRejectsUnsafePaths(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		path string
	}{
		{"relative", "etc/passwd"},
		{"empty", ""},
		{"proc", "/proc/self/mem"},
		{"sys", "/sys/kernel"},
		{"dev", "/dev/sda"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, rerr := validateTransferPath(tc.path); rerr == nil {
				t.Fatalf("expected %q to be rejected", tc.path)
			}
		})
	}
}

func TestValidateTransferPathRejectsSymlinkToBlocked(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	link := filepath.Join(dir, "sneaky")
	// /dev/null exists on Linux and macOS so EvalSymlinks resolves it; /dev/ is
	// a blocked prefix. (A symlink to /proc would only resolve on Linux.)
	if _, err := os.Stat("/dev/null"); err != nil {
		t.Skipf("no /dev here: %v", err) // Windows has none of the blocked folders
	}
	if err := os.Symlink("/dev/null", link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, rerr := validateTransferPath(link); rerr == nil {
		t.Fatalf("expected symlink to /dev to be rejected")
	}
}

func TestFileManagerUploadRoundTrip(t *testing.T) {
	t.Parallel()
	m := NewFileManager()
	ctx := context.Background()
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.bin")

	content := []byte("hello world, this is a chunked upload test payload")
	transferID := "tid-roundtrip"
	ow, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: dest, TotalSize: int64(len(content)), TransferID: transferID})
	if err != nil {
		t.Fatalf("OpenWrite: %v", err)
	}
	if _, err := os.Stat(ow.TempPath); err != nil {
		t.Fatalf("temp file %s should exist while the upload is open: %v", ow.TempPath, err)
	}
	// Two out-of-order chunks to exercise WriteAt offsets.
	split := 20
	if err := writeChunk(t, m, transferID, dest, int64(split), content[split:]); err != nil {
		t.Fatalf("write tail: %v", err)
	}
	if err := writeChunk(t, m, transferID, dest, 0, content[:split]); err != nil {
		t.Fatalf("write head: %v", err)
	}
	whole := sha256.Sum256(content)
	if _, err := m.Finalize(ctx, proto.FileFinalizePayload{
		TransferID: transferID, Path: dest, WholeSHA256: hex.EncodeToString(whole[:]), TotalSize: int64(len(content)),
	}); err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read dest: %v", err)
	}
	if string(got) != string(content) {
		t.Fatalf("content mismatch: %q", got)
	}
	// The temp is <name>.fleet-<id>.part; nothing of that shape (nor the
	// path open_write reported) may be left beside the installed file.
	if _, err := os.Lstat(ow.TempPath); !os.IsNotExist(err) {
		t.Fatalf("temp file %s should be gone after finalize: %v", ow.TempPath, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.fleet-*.part")); len(left) != 0 {
		t.Fatalf("temp files left after finalize: %v", left)
	}
}

func TestFileManagerWriteChecksumMismatch(t *testing.T) {
	t.Parallel()
	m := NewFileManager()
	ctx := context.Background()
	dest := filepath.Join(t.TempDir(), "out.bin")
	transferID := "tid-bad"
	if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: dest, TotalSize: 4, TransferID: transferID}); err != nil {
		t.Fatalf("OpenWrite: %v", err)
	}
	_, err := m.Write(ctx, proto.FileWritePayload{
		TransferID: transferID, Path: dest, Offset: 0, Data: []byte("data"), SHA256: "deadbeef",
	})
	if err == nil {
		t.Fatalf("expected checksum mismatch error")
	}
}

func TestFileManagerFinalizeRejectsWrongWholeChecksum(t *testing.T) {
	t.Parallel()
	m := NewFileManager()
	ctx := context.Background()
	dest := filepath.Join(t.TempDir(), "out.bin")
	transferID := "tid-whole"
	content := []byte("abcdef")
	if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: dest, TotalSize: int64(len(content)), TransferID: transferID}); err != nil {
		t.Fatalf("OpenWrite: %v", err)
	}
	if err := writeChunk(t, m, transferID, dest, 0, content); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, err := m.Finalize(ctx, proto.FileFinalizePayload{
		TransferID: transferID, Path: dest, WholeSHA256: "0000", TotalSize: int64(len(content)),
	})
	if err == nil {
		t.Fatalf("expected whole-checksum mismatch")
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("final file must not exist after failed finalize")
	}
}

func TestFileManagerReadRange(t *testing.T) {
	t.Parallel()
	m := NewFileManager()
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "src.bin")
	content := []byte("0123456789abcdef")
	if err := os.WriteFile(src, content, 0o644); err != nil {
		t.Fatalf("write src: %v", err)
	}
	res, err := m.Read(ctx, proto.FileReadPayload{Path: src, Offset: 4, Length: 6})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(res.Data) != "456789" {
		t.Fatalf("unexpected data %q", res.Data)
	}
	want := sha256.Sum256([]byte("456789"))
	if res.SHA256 != hex.EncodeToString(want[:]) {
		t.Fatalf("checksum mismatch")
	}
	// Read past EOF.
	res, err = m.Read(ctx, proto.FileReadPayload{Path: src, Offset: 100, Length: 10})
	if err != nil {
		t.Fatalf("Read past EOF: %v", err)
	}
	if !res.EOF || res.Length != 0 {
		t.Fatalf("expected EOF empty read, got %+v", res)
	}
}

func TestFileManagerWriteRejectsOutOfRangeOffset(t *testing.T) {
	t.Parallel()
	m := NewFileManager()
	ctx := context.Background()
	dest := filepath.Join(t.TempDir(), "out.bin")
	// Declare a tiny file, then try to write far beyond it (sparse-file DoS).
	if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: dest, TotalSize: 8, TransferID: "tid"}); err != nil {
		t.Fatalf("OpenWrite: %v", err)
	}
	if err := writeChunk(t, m, "tid", dest, 1<<40, []byte("evil")); err == nil {
		t.Fatalf("expected out-of-range offset to be rejected")
	}
	// A TotalSize=0 upload must reject any non-empty write.
	dest2 := filepath.Join(t.TempDir(), "zero.bin")
	if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: dest2, TotalSize: 0, TransferID: "z"}); err != nil {
		t.Fatalf("OpenWrite: %v", err)
	}
	if err := writeChunk(t, m, "z", dest2, 0, []byte("x")); err == nil {
		t.Fatalf("expected write to a zero-size upload to be rejected")
	}
}

// TestFileManagerWriteRejectsOverflowOffset proves the bound check cannot be
// bypassed by an Offset so large that Offset+len(data) overflows int64 and wraps
// negative. A naive `Offset+int64(len(data)) > totalSize` check would let such a
// write through (wrapped sum is < totalSize) and sparse-allocate near the top of
// the address space; the overflow-safe comparison must still reject it.
func TestFileManagerWriteRejectsOverflowOffset(t *testing.T) {
	t.Parallel()
	m := NewFileManager()
	ctx := context.Background()
	dest := filepath.Join(t.TempDir(), "ovf.bin")
	if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: dest, TotalSize: 16, TransferID: "ovf"}); err != nil {
		t.Fatalf("OpenWrite: %v", err)
	}
	// math.MaxInt64 + len("evil") wraps to a negative int64; the write must be
	// rejected rather than slipping past the size bound.
	if err := writeChunk(t, m, "ovf", dest, math.MaxInt64, []byte("evil")); err == nil {
		t.Fatalf("expected overflow offset to be rejected")
	}
	if rpcErr, ok := lastWriteErr(m, ctx, dest, math.MaxInt64, []byte("evil")).(*RPCError); !ok || rpcErr.Code != "offset_out_of_range" {
		t.Fatalf("expected offset_out_of_range RPCError for overflow write")
	}
	// Exactly filling the declared size still succeeds (boundary: Offset == total-len).
	if err := writeChunk(t, m, "ovf", dest, 0, []byte("0123456789abcdef")); err != nil {
		t.Fatalf("a write that exactly fills the declared size must succeed, got %v", err)
	}
	// One byte past the end must be rejected.
	if err := writeChunk(t, m, "ovf", dest, 16, []byte("x")); err == nil {
		t.Fatalf("a write one byte past the declared size must be rejected")
	}
}

// lastWriteErr re-runs a write and returns its error, so a test can assert on the
// concrete RPCError code without duplicating the Write payload construction.
func lastWriteErr(m FileManager, ctx context.Context, dest string, offset int64, data []byte) error {
	sum := sha256.Sum256(data)
	_, err := m.Write(ctx, proto.FileWritePayload{
		TransferID: "ovf", Path: dest, Offset: offset, Data: data, SHA256: hex.EncodeToString(sum[:]),
	})
	return err
}

// TestFileManagerSameDestDistinctTransfersIsolated proves two transfers with
// different content but the SAME destination path use separate temp files and
// don't corrupt each other (temp is keyed by transfer id, not path).
func TestFileManagerSameDestDistinctTransfersIsolated(t *testing.T) {
	t.Parallel()
	m := NewFileManager()
	ctx := context.Background()
	dest := filepath.Join(t.TempDir(), "shared.bin")
	a := []byte("aaaaaaaaaa")
	b := []byte("bbbbbbbbbbbbb")
	for _, tc := range []struct {
		id   string
		data []byte
	}{{"ta", a}, {"tb", b}} {
		if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: dest, TotalSize: int64(len(tc.data)), TransferID: tc.id}); err != nil {
			t.Fatalf("OpenWrite %s: %v", tc.id, err)
		}
		if err := writeChunk(t, m, tc.id, dest, 0, tc.data); err != nil {
			t.Fatalf("write %s: %v", tc.id, err)
		}
	}
	// Both finalizes must pass their own whole-file checksum — impossible if the
	// temps were shared/interleaved.
	ha := sha256.Sum256(a)
	if _, err := m.Finalize(ctx, proto.FileFinalizePayload{TransferID: "ta", Path: dest, TotalSize: int64(len(a)), WholeSHA256: hex.EncodeToString(ha[:])}); err != nil {
		t.Fatalf("finalize ta: %v", err)
	}
	hb := sha256.Sum256(b)
	if _, err := m.Finalize(ctx, proto.FileFinalizePayload{TransferID: "tb", Path: dest, TotalSize: int64(len(b)), WholeSHA256: hex.EncodeToString(hb[:])}); err != nil {
		t.Fatalf("finalize tb: %v", err)
	}
}

// TestFileManagerWriteFinalizeConcurrent stresses the Write/Finalize lock so the
// race detector can confirm a write never touches a closed file handle.
func TestFileManagerWriteFinalizeConcurrent(t *testing.T) {
	t.Parallel()
	for iter := range 25 {
		m := NewFileManager()
		ctx := context.Background()
		dest := filepath.Join(t.TempDir(), "c.bin")
		data := []byte("0123456789")
		if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: dest, TotalSize: int64(len(data)), TransferID: "t"}); err != nil {
			t.Fatalf("OpenWrite: %v", err)
		}
		sum := sha256.Sum256(data)
		var wg sync.WaitGroup
		var writeErr, finalErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, writeErr = m.Write(ctx, proto.FileWritePayload{TransferID: "t", Path: dest, Offset: 0, Data: data, SHA256: hex.EncodeToString(sum[:])})
		}()
		go func() {
			defer wg.Done()
			whole := sha256.Sum256(data)
			_, finalErr = m.Finalize(ctx, proto.FileFinalizePayload{TransferID: "t", Path: dest, TotalSize: int64(len(data)), WholeSHA256: hex.EncodeToString(whole[:])})
		}()
		wg.Wait()
		// A write that loses the race is refused as finalized (or unknown,
		// once the finalize is done); it never reaches a closed file, which
		// would show as write_failed.
		if writeErr != nil {
			if code := rpcCode(writeErr); code != "upload_finalized" && code != "unknown_transfer" {
				t.Fatalf("iteration %d: Write error = %v, want success, upload_finalized or unknown_transfer", iter, writeErr)
			}
		}
		// The finalize succeeds exactly when the write landed first; the
		// file it installs is then the data.
		switch {
		case writeErr == nil && finalErr != nil:
			t.Fatalf("iteration %d: the write landed but Finalize failed: %v", iter, finalErr)
		case writeErr != nil && rpcCode(finalErr) != "size_mismatch":
			t.Fatalf("iteration %d: the write was refused but Finalize = %v, want size_mismatch", iter, finalErr)
		case finalErr == nil:
			got, err := os.ReadFile(dest)
			if err != nil || string(got) != string(data) {
				t.Fatalf("iteration %d: installed %q, %v; want %q", iter, got, err, data)
			}
		}
	}
}

// TestMkdirAndLinkEntrySemantics proves mkdir refuses an escaping final link,
// while delete and rename act on symlink entries without dereferencing targets.
func TestMkdirAndLinkEntrySemantics(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir() // outside the sandbox
	SetAllowedFileRoots([]string{root})
	defer SetAllowedFileRoots(nil)

	m := NewFileManager()
	ctx := context.Background()

	// Plant a symlink inside the sandbox whose target escapes it. Its own path is
	// inside `root` (so validateWriteTarget's parent-resolve passes), but the link
	// resolves to `outside`.
	escapeTarget := filepath.Join(outside, "victim")
	if err := os.MkdirAll(escapeTarget, 0o755); err != nil {
		t.Fatal(err)
	}

	// Mkdir onto a planted symlink-to-outside must be refused.
	mkLink := filepath.Join(root, "mkdir-link")
	if err := os.Symlink(escapeTarget, mkLink); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := m.Mkdir(ctx, proto.FileMkdirPayload{Path: mkLink}); err == nil {
		t.Fatalf("Mkdir onto an escaping symlink must be refused")
	}

	// Rename onto a symlink replaces the link entry itself; it must not operate on
	// or create anything at the symlink target outside the sandbox.
	src := filepath.Join(root, "src.txt")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideRenameTarget := filepath.Join(outside, "renamed")
	renLink := filepath.Join(root, "rename-link")
	if err := os.Symlink(outsideRenameTarget, renLink); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Rename(ctx, proto.FileRenamePayload{From: src, To: renLink}); err != nil {
		t.Fatalf("Rename should replace the symlink entry: %v", err)
	}
	if got, err := os.ReadFile(renLink); err != nil || string(got) != "x" {
		t.Fatalf("renamed entry mismatch: %q err=%v", got, err)
	}
	if _, err := os.Stat(outsideRenameTarget); !os.IsNotExist(err) {
		t.Fatalf("rename followed the symlink target: %v", err)
	}

	// Renaming a symlink source moves the link entry itself and preserves its
	// target text; it must not move or modify the outside target.
	outsideSourceTarget := filepath.Join(outside, "source-target.txt")
	if err := os.WriteFile(outsideSourceTarget, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	sourceLink := filepath.Join(root, "source-link")
	movedLink := filepath.Join(root, "moved-link")
	if err := os.Symlink(outsideSourceTarget, sourceLink); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Rename(ctx, proto.FileRenamePayload{From: sourceLink, To: movedLink}); err != nil {
		t.Fatalf("Rename symlink source: %v", err)
	}
	if _, err := os.Lstat(sourceLink); !os.IsNotExist(err) {
		t.Fatalf("source link still exists: %v", err)
	}
	if target, err := os.Readlink(movedLink); err != nil || target != outsideSourceTarget {
		t.Fatalf("moved link target = %q err=%v", target, err)
	}
	if got, _ := os.ReadFile(outsideSourceTarget); string(got) != "outside" {
		t.Fatalf("rename modified outside source target: %q", got)
	}

	// Deleting a symlink removes the link entry, not its outside target.
	deleteLink := filepath.Join(root, "delete-link")
	if err := os.Symlink(escapeTarget, deleteLink); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Delete(ctx, proto.FileDeletePayload{Path: deleteLink, Recursive: true}); err != nil {
		t.Fatalf("Delete should remove the symlink entry: %v", err)
	}
	if _, err := os.Lstat(deleteLink); !os.IsNotExist(err) {
		t.Fatalf("delete link entry remains: %v", err)
	}
	if _, err := os.Stat(escapeTarget); err != nil {
		t.Fatalf("escape target was modified/removed: %v", err)
	}
}

func writeChunk(t *testing.T, m FileManager, transferID, dest string, offset int64, data []byte) error {
	t.Helper()
	sum := sha256.Sum256(data)
	_, err := m.Write(context.Background(), proto.FileWritePayload{
		TransferID: transferID, Path: dest, Offset: offset, Data: data, SHA256: hex.EncodeToString(sum[:]),
	})
	return err
}

func TestFileManagerRejectsUnsafeTransferIDs(t *testing.T) {
	m := NewFileManager()
	ctx := context.Background()
	dest := filepath.Join(t.TempDir(), "out.bin")
	bad := []string{"../escape", "a/b", `a\\b`, ".", strings.Repeat("a", 129)}
	for _, id := range bad {
		if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: dest, TotalSize: 1, TransferID: id}); err == nil {
			t.Errorf("OpenWrite accepted unsafe transfer ID %q", id)
		}
		if _, err := m.Probe(ctx, proto.FileProbePayload{Path: dest, TransferID: id}); err == nil {
			t.Errorf("Probe accepted unsafe transfer ID %q", id)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(dest))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("unsafe IDs created filesystem entries: %v", entries)
	}
}

func TestFileManagerFinalizeReplacesFinalSymlinkEntry(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	SetAllowedFileRoots([]string{root})
	defer SetAllowedFileRoots(nil)
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "out.bin")
	if err := os.Symlink(victim, dest); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	m := NewFileManager()
	ctx := context.Background()
	data := []byte("uploaded")
	const id = "safe-transfer-id"
	if _, err := m.OpenWrite(ctx, proto.FileOpenWritePayload{Path: dest, TotalSize: int64(len(data)), TransferID: id}); err != nil {
		t.Fatalf("OpenWrite: %v", err)
	}
	if err := writeChunk(t, m, id, dest, 0, data); err != nil {
		t.Fatalf("Write: %v", err)
	}
	sum := sha256.Sum256(data)
	if _, err := m.Finalize(ctx, proto.FileFinalizePayload{Path: dest, TotalSize: int64(len(data)), TransferID: id, WholeSHA256: hex.EncodeToString(sum[:])}); err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "original" {
		t.Fatalf("symlink target was clobbered: %q", got)
	}
	if info, err := os.Lstat(dest); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("destination link entry was not replaced: err=%v", err)
	}
	if got, _ := os.ReadFile(dest); string(got) != "uploaded" {
		t.Fatalf("uploaded content mismatch: %q", got)
	}
}

// listAllPages reads a directory page by page with file.list's Limit.
func listAllPages(t *testing.T, m FileManager, dir string, limit int, hidden bool) ([]proto.FileEntry, int) {
	t.Helper()
	var all []proto.FileEntry
	cursor := ""
	pages := 0
	for {
		res, err := m.List(context.Background(), proto.FileListPayload{Path: dir, Limit: limit, Cursor: cursor, ShowHidden: hidden})
		if err != nil {
			t.Fatalf("page %d: %v", pages, err)
		}
		pages++
		if len(res.Entries) > limit {
			t.Fatalf("page %d has %d entries, over the limit %d", pages, len(res.Entries), limit)
		}
		all = append(all, res.Entries...)
		if !res.More {
			if res.Cursor != "" {
				t.Fatalf("last page carries a cursor %q", res.Cursor)
			}
			return all, pages
		}
		if res.Cursor == "" || pages > 1000 {
			t.Fatalf("page %d: More without a usable cursor (%q)", pages, res.Cursor)
		}
		cursor = res.Cursor
	}
}

// FND-0146: a paged file.list returns every entry exactly once, in name
// order, at most Limit per page; hidden entries stay hidden.
func TestListPagesThroughALargeDirectory(t *testing.T) {
	dir := t.TempDir()
	const n = 2345
	for i := range n {
		name := fmt.Sprintf("f%05d", (i*7919)%n) // created out of order
		if i%10 == 0 {
			name = "." + name
		}
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "zdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	m := NewFileManager()
	for _, hidden := range []bool{false, true} {
		got, pages := listAllPages(t, m, dir, 1000, hidden)
		whole, err := m.List(context.Background(), proto.FileListPayload{Path: dir, ShowHidden: hidden})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(whole.Entries) || pages != (len(whole.Entries)+999)/1000 {
			t.Fatalf("hidden=%v: %d entries in %d pages, whole listing has %d", hidden, len(got), pages, len(whole.Entries))
		}
		seen := map[string]bool{}
		for i, e := range got {
			if seen[e.Name] || (i > 0 && got[i-1].Name >= e.Name) {
				t.Fatalf("hidden=%v: entry %d %q repeated or out of order", hidden, i, e.Name)
			}
			seen[e.Name] = true
			if !hidden && strings.HasPrefix(e.Name, ".") {
				t.Fatalf("hidden entry %q listed", e.Name)
			}
			if e.Path != filepath.Join(whole.Path, e.Name) || (e.Name == "zdir") != e.IsDir {
				t.Fatalf("entry %+v", e)
			}
		}
	}
	if _, err := m.List(context.Background(), proto.FileListPayload{Path: dir, Limit: 10, Cursor: "!!"}); rpcCode(err) != "invalid_cursor" {
		t.Fatalf("bad cursor: err = %v", err)
	}
}

// FND-0146: a page stops early when its entries would not fit in the reply
// budget (measured as encoded JSON, where & takes six bytes), and a whole
// listing that does not fit fails at once instead of building an envelope the
// codec refuses.
func TestListStaysInsideTheReplyBudget(t *testing.T) {
	dir := t.TempDir()
	name := strings.Repeat("&", 200) // allowed in a Windows name too, unlike <
	for i := range 40 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s%02d", name, i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	saved := maxListReplyBytes
	maxListReplyBytes = 20 * 6 * 220 // about 20 escaped names, not 40
	t.Cleanup(func() { maxListReplyBytes = saved })
	m := NewFileManager()
	res, err := m.List(context.Background(), proto.FileListPayload{Path: dir, Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if !res.More || len(res.Entries) == 0 || len(res.Entries) >= 20 {
		t.Fatalf("budgeted page: %d entries, more=%v", len(res.Entries), res.More)
	}
	encoded, err := json.Marshal(res.Entries)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > maxListReplyBytes {
		t.Fatalf("page encodes to %d bytes, over the %d budget", len(encoded), maxListReplyBytes)
	}
	got, _ := listAllPages(t, m, dir, 1000, false)
	if len(got) != 40 {
		t.Fatalf("pages gave %d entries, want 40", len(got))
	}
	// Unpaged, the same directory is still listed whole while it can fit in
	// an envelope, and refused at once when it cannot.
	if res, err := m.List(context.Background(), proto.FileListPayload{Path: dir}); err != nil || len(res.Entries) != 40 {
		t.Fatalf("whole listing: %d entries, err = %v", len(res.Entries), err)
	}
	savedWhole := maxListWholeBytes
	maxListWholeBytes = 20 * 6 * 220
	t.Cleanup(func() { maxListWholeBytes = savedWhole })
	if _, err := m.List(context.Background(), proto.FileListPayload{Path: dir}); rpcCode(err) != "list_too_large" {
		t.Fatalf("whole listing that cannot fit: err = %v, want list_too_large", err)
	}
}

// listEntryMinCost never exceeds what an entry really encodes to (plus its
// comma), so an unpaged listing is refused only when it truly cannot fit.
func TestListEntryMinCostIsALowerBound(t *testing.T) {
	for _, fe := range []proto.FileEntry{
		{},
		{Name: "a", Path: "/a"},
		{Name: "<&>\"\n", Path: "/d/<&>\"\n", Type: proto.FileEntryTypeRegular, Size: 1 << 40, Mode: 0o755, IsDir: true, IsSymlink: true},
		withRawNames(proto.FileEntry{Name: "caf\xe9", Path: "/d/caf\xe9"}),
	} {
		data, err := json.Marshal(fe)
		if err != nil {
			t.Fatal(err)
		}
		if lower := listEntryMinCost(fe.Name, fe.Path); lower > len(data)+1 {
			t.Fatalf("lower bound %d over the real %d (+1) for %s", lower, len(data), data)
		}
	}
	if data, _ := json.Marshal(proto.FileEntry{}); len(data)+1 != listEntryMinBytes {
		t.Fatalf("an empty entry encodes to %d bytes, listEntryMinBytes is %d", len(data), listEntryMinBytes)
	}
}

// Follow-up of FND-0673: file.list and file.stat keep to --file-root, refuse
// the pseudo filesystems, and do not follow a link out of the root.
func TestListAndStatAreConfined(t *testing.T) {
	resolvedTempDir := func() string {
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	root := resolvedTempDir()
	outside := resolvedTempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "out")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "secret-link")); err != nil {
		t.Fatal(err)
	}
	if err := SetAllowedFileRoots([]string{root}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetAllowedFileRoots(nil) })
	m := NewFileManager()
	ctx := context.Background()
	for _, p := range []string{outside, filepath.Join(root, "out"), filepath.Join(root, "out", "secret"), filepath.Join(root, "secret-link"), "/dev", "/etc"} {
		if _, err := m.List(ctx, proto.FileListPayload{Path: p}); rpcCode(err) != "invalid_path" {
			t.Fatalf("list %s: err = %v, want invalid_path", p, err)
		}
		if _, err := m.List(ctx, proto.FileListPayload{Path: p, Limit: 10}); rpcCode(err) != "invalid_path" {
			t.Fatalf("paged list %s: err = %v, want invalid_path", p, err)
		}
		if _, err := m.Stat(ctx, proto.FileStatPayload{Path: p}); rpcCode(err) != "invalid_path" {
			t.Fatalf("stat %s: err = %v, want invalid_path", p, err)
		}
	}
	// Inside the root a link is listed as a link and never followed.
	res, err := m.List(ctx, proto.FileListPayload{Path: root})
	if err != nil || len(res.Entries) != 2 {
		t.Fatalf("list root = %+v, %v", res, err)
	}
	for _, e := range res.Entries {
		if !e.IsSymlink || e.Type != proto.FileEntryTypeSymlink || e.IsDir {
			t.Fatalf("link entry %+v", e)
		}
	}
}

// FND-0232: a name or path that is not UTF-8 is carried byte for byte beside
// the JSON string, which can only hold it as U+FFFD.
func TestEntriesCarryNamesThatAreNotUTF8(t *testing.T) {
	fe := withRawNames(proto.FileEntry{Name: "caf\xe9.txt", Path: "/d/caf\xe9.txt"})
	data, err := json.Marshal(fe)
	if err != nil {
		t.Fatal(err)
	}
	var back proto.FileEntry
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if back.Name == "caf\xe9.txt" || back.RawName() != "caf\xe9.txt" || back.RawPath() != "/d/caf\xe9.txt" {
		t.Fatalf("decoded %+v (raw %q %q)", back, back.RawName(), back.RawPath())
	}
	if plain := withRawNames(proto.FileEntry{Name: "café", Path: "/d/café"}); plain.NameB64 != nil || plain.PathB64 != nil {
		t.Fatalf("a UTF-8 name got raw copies: %+v", plain)
	}

	// On disk, where the filesystem allows such a name.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "caf\xe9.txt"), nil, 0o600); err != nil {
		t.Skipf("this filesystem refuses a name that is not UTF-8: %v", err)
	}
	if stored, err := os.ReadDir(dir); err != nil || len(stored) != 1 {
		t.Fatalf("read back the name: %v, %v", stored, err)
	} else if stored[0].Name() != "caf\xe9.txt" {
		// Windows stores names as UTF-16, so the byte became U+FFFD.
		t.Skipf("this filesystem cannot hold a name that is not UTF-8: it stored %q", stored[0].Name())
	}
	m := NewFileManager()
	for _, limit := range []int{0, 10} {
		res, err := m.List(context.Background(), proto.FileListPayload{Path: dir, Limit: limit})
		if err != nil || len(res.Entries) != 1 {
			t.Fatalf("list = %+v, %v", res, err)
		}
		if e := res.Entries[0]; string(e.NameB64) != "caf\xe9.txt" || string(e.PathB64) != filepath.Join(res.Path, "caf\xe9.txt") {
			t.Fatalf("entry %+v", e)
		}
	}
}
