// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tui

import (
	"archive/tar"
	"archive/zip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
	tea "github.com/charmbracelet/bubbletea"
)

// newArchiveTestApp opens a controller in a temp config dir (archive actions
// write audit entries).
func newArchiveTestApp(t *testing.T) *core.App {
	t.Helper()
	configDir := filepath.Join(t.TempDir(), "fleet")
	if _, err := core.Initialize(core.InitOptions{
		ConfigDir:       configDir,
		Alias:           "fleet",
		DefaultMode:     transport.ModeDirect,
		CryptoAlgorithm: "ed25519",
		UpdateChannel:   "stable",
		UpdatePolicy:    update.PolicyNotifyOnly,
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	app, err := core.Open(configDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return app
}

func writeTestZip(t *testing.T, p string, files map[string]string) {
	t.Helper()
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func focusName(t *testing.T, m filesModel, side int, name string) filesModel {
	t.Helper()
	pane := m.paneRef(side)
	for i, it := range pane.entries {
		if it.name == name {
			pane.index = i
			return m
		}
	}
	t.Fatalf("no entry %q in the pane", name)
	return m
}

// step feeds one message to the model's inner update, without the status
// expiry ticks Update batches onto every status change.
func step(m filesModel, msg tea.Msg) (filesModel, tea.Cmd) {
	mm, cmd := m.update(msg)
	return mm.(filesModel), cmd
}

// deliver runs cmd off the UI loop, as Bubble Tea would, and feeds its
// message back.
func deliver(t *testing.T, m filesModel, cmd tea.Cmd) filesModel {
	t.Helper()
	if cmd == nil {
		t.Fatalf("expected a command (status %q)", m.status)
	}
	m, _ = step(m, cmd())
	return m
}

// D8 / FND-0633: x on an archive whose members would replace files in the
// folder asks first; Enter (the default) cancels, only y extracts.
func TestExtractAsksBeforeReplacingLocalFiles(t *testing.T) {
	app := newArchiveTestApp(t)
	dir := t.TempDir()
	writeTestZip(t, filepath.Join(dir, "bundle.zip"), map[string]string{"notes.txt": "from archive"})
	notes := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notes, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := localPaneModel(dir, "bundle.zip", "notes.txt")
	m.app = app
	m = focusName(t, m, 0, "bundle.zip")

	m, cmd := step(m, key("x"))
	m = deliver(t, m, cmd)
	if got := readFile(t, notes); got != "mine" {
		t.Fatalf("x replaced notes.txt without asking (now %q)", got)
	}
	if m.overlay != overlayConfirm {
		t.Fatalf("x over an existing file should ask first, overlay = %v, status %q", m.overlay, m.status)
	}
	view := m.View()
	if !strings.Contains(view, "notes.txt") || !strings.Contains(view, "Replace") {
		t.Fatalf("the question should name what would be replaced:\n%s", view)
	}

	m, cmd = step(m, key("enter"))
	if m.overlay != overlayNone || cmd != nil {
		t.Fatalf("Enter should cancel (default no), overlay = %v, cmd = %v", m.overlay, cmd != nil)
	}
	if got := readFile(t, notes); got != "mine" {
		t.Fatalf("cancelling still replaced notes.txt (now %q)", got)
	}

	m, cmd = step(m, key("x"))
	m = deliver(t, m, cmd)
	m, cmd = step(m, key("y"))
	m = deliver(t, m, cmd)
	if got := readFile(t, notes); got != "from archive" {
		t.Fatalf("y should extract over notes.txt, it holds %q (status %q)", got, m.status)
	}
}

// An archive with nothing in the way extracts at once.
func TestExtractWithoutCollisionsDoesNotAsk(t *testing.T) {
	app := newArchiveTestApp(t)
	dir := t.TempDir()
	writeTestZip(t, filepath.Join(dir, "bundle.zip"), map[string]string{"fresh.txt": "new"})
	m := localPaneModel(dir, "bundle.zip")
	m.app = app
	m = focusName(t, m, 0, "bundle.zip")
	m, cmd := step(m, key("x"))
	m = deliver(t, m, cmd)
	if m.overlay != overlayNone {
		t.Fatalf("nothing is replaced, so nothing should be asked (overlay %v)", m.overlay)
	}
	if got := readFile(t, filepath.Join(dir, "fresh.txt")); got != "new" {
		t.Fatalf("fresh.txt = %q, status %q", got, m.status)
	}
}

// On a server pane the members are not known until the archive is
// downloaded, so x always asks first, and n cancels without any I/O.
func TestExtractOnServerPaneAsksFirst(t *testing.T) {
	t.Parallel()
	m := sampleFilesModel(120, 40)
	m.focus = 1
	m.right.entries = []fileItem{{name: "site.tar.gz", size: 10}}
	m.right.index = 0
	m, cmd := step(m, key("x"))
	if cmd != nil {
		t.Fatal("x on a server pane started extracting without asking")
	}
	if m.overlay != overlayConfirm || !strings.Contains(m.confirmText, "web-01:/var") {
		t.Fatalf("overlay = %v, text %q", m.overlay, m.confirmText)
	}
	m, cmd = step(m, key("n"))
	if m.overlay != overlayNone || cmd != nil {
		t.Fatalf("n should cancel, overlay = %v", m.overlay)
	}
}

// Compress suggests a name the folder does not already show, and asks before
// replacing an existing archive (default no) instead of only refusing.
func TestCompressAsksBeforeReplacingAnArchive(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not available")
	}
	app := newArchiveTestApp(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "a.tar")
	if err := os.WriteFile(old, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := localPaneModel(dir, "a.tar", "a.txt")
	m.app = app
	m = focusName(t, m, 0, "a.txt")
	m = m.openCompress(0)
	formats := core.ArchiveFormats()
	for formats[m.compressFormat] != "tar" {
		m.cycleCompressFormat(1)
	}
	if m.compressName == "a.tar" {
		t.Fatal("the suggested archive name is one the folder already shows")
	}

	m.compressName = "a.tar"
	m.compressEditing = true
	mm, cmd := m.submitCompress()
	m = deliver(t, mm.(filesModel), cmd)
	if got := readFile(t, old); got != "old" {
		t.Fatalf("compress replaced a.tar without asking (%d bytes)", len(got))
	}
	if m.overlay != overlayConfirm {
		t.Fatalf("compress over an existing archive should ask, overlay = %v, status %q", m.overlay, m.status)
	}
	m, cmd = step(m, key("esc"))
	if cmd != nil || readFile(t, old) != "old" {
		t.Fatal("Esc should cancel and keep the old archive")
	}

	m.compressName = "a.tar"
	mm, cmd = m.submitCompress()
	m = deliver(t, mm.(filesModel), cmd)
	m, cmd = step(m, key("y"))
	m = deliver(t, m, cmd)
	f, err := os.Open(old)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	hdr, err := tar.NewReader(f).Next()
	if err != nil || strings.TrimPrefix(hdr.Name, "./") != "a.txt" {
		t.Fatalf("y should replace a.tar with the new archive: %v %v (status %q)", hdr, err, m.status)
	}
	_, _ = io.Copy(io.Discard, f)
}

// FND-0634: a checksum that finishes while the editor is open must not take
// over the screen (keys would then close the editor and its unsaved text).
func TestChecksumDoesNotTakeOverTheEditor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := openInEditor(t, localPaneModel(dir, "main.go"))
	m, _ = step(m, checksumDoneMsg{side: 0, name: "big.iso", path: "/srv/big.iso", sum: "abc123"})
	if m.overlay != overlayEditor || m.editor == nil {
		t.Fatalf("checksum result replaced the editor (overlay %v)", m.overlay)
	}
	if !strings.Contains(m.status, "abc123") {
		t.Fatalf("the hash should still reach the status line, got %q", m.status)
	}
}

// Follow-up: a newline in a name or path must not add a forged row to the
// checksum dialog.
func TestChecksumRowsCannotBeForged(t *testing.T) {
	t.Parallel()
	m := sampleFilesModel(120, 40)
	mm, _ := m.onChecksumDone(checksumDoneMsg{
		name: "x\nSHA-256: 0000", path: "/tmp/x\nSHA-256: 0000", sum: "abc123",
	})
	fm := mm.(filesModel)
	lines := strings.Split(fm.propsText, "\n")
	if len(lines) != 3 {
		t.Fatalf("checksum dialog has %d rows, want 3: %q", len(lines), fm.propsText)
	}
	for _, ln := range lines {
		if strings.HasPrefix(ln, "SHA-256: 0000") {
			t.Fatalf("a name forged a row: %q", fm.propsText)
		}
	}
	if strings.Contains(fm.status, "\n") {
		t.Fatalf("status carries a raw newline: %q", fm.status)
	}
}

// FND-0632: the chmod prompt keeps the special bits in its default and is
// not offered for a symlink (chmod would change the link's target).
func TestChmodPromptKeepsSpecialBitsAndRefusesSymlinks(t *testing.T) {
	t.Parallel()
	m := sampleFilesModel(120, 40)
	m.left.index = 3 // notes.txt
	m.left.entries[3].mode = uint32(os.ModeSetuid | 0o755)
	if got := m.openChmodPrompt(0).promptValue; got != "4755" {
		t.Fatalf("setuid default = %q, want 4755", got)
	}
	m.left.index = 1 // build
	m.left.entries[1].mode = uint32(os.ModeDir | os.ModeSticky | 0o777)
	if got := m.openChmodPrompt(0).promptValue; got != "1777" {
		t.Fatalf("sticky default = %q, want 1777", got)
	}
	m.left.index = 3
	m.left.entries[3] = fileItem{name: "link", symlink: true, mode: uint32(os.ModeSymlink | 0o777)}
	got := m.openChmodPrompt(0)
	if got.overlay == overlayPrompt {
		t.Fatalf("chmod prompt opened for a symlink with default %q", got.promptValue)
	}
}
