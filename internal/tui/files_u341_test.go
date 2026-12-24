// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/cenvero/fleet/internal/core"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// loadPreviewNow delivers the preview load that is due, without its delay.
func loadPreviewNow(t *testing.T, m filesModel) filesModel {
	t.Helper()
	mm, cmd := m.onPreviewDebounce(previewDebounceMsg{seq: m.preview.seq}) // Update may add a status timer to cmd
	m = mm.(filesModel)
	if cmd == nil {
		t.Fatal("no preview load is due")
	}
	mm, _ = m.Update(cmd())
	return mm.(filesModel)
}

func previewText(m filesModel) string {
	if m.preview.data == nil {
		return ""
	}
	return stripANSI(strings.Join(m.preview.data.lines, "\n"))
}

// FND-0617: a preview, its error included, was kept for the whole session. A
// changed mode, a reload and turning the preview on read the entry again, and
// a failure is never served twice.
func TestPreviewIsReadAgain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := filepath.Join(dir, "a.txt")
	stamp := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := localPaneModel(dir, "a.txt", "b.txt")
	for i := range m.left.allItems {
		m.left.allItems[i].modTime, m.left.allItems[i].size, m.left.allItems[i].mode = stamp, 4, 0o600
	}
	m.reapplyPane(0)
	m.focus = 0
	listing := func(m filesModel) paneLoadedMsg {
		return paneLoadedMsg{side: 0, source: m.left.source, cwd: m.left.cwd, req: m.left.cwd, items: append([]fileItem(nil), m.left.allItems...)}
	}

	// The file is missing at first: an error, which is not kept.
	mm, _ := m.togglePreview()
	m = loadPreviewNow(t, mm.(filesModel))
	if m.preview.data.errText == "" {
		t.Fatal("setup: the missing file gave no error")
	}
	write("one\n")
	m = press(t, m, "down")
	m = press(t, m, "up")
	if !m.preview.loading {
		t.Fatal("the error came from the cache")
	}
	m = loadPreviewNow(t, m)
	if previewText(m) != "one" || m.preview.data.errText != "" {
		t.Fatalf("preview %q, error %q", previewText(m), m.preview.data.errText)
	}

	// Same size and time, so only the reload tells.
	write("two\n")
	m.preview.scroll = 1
	mm, _ = m.Update(listing(m))
	m = mm.(filesModel)
	if m.preview.loading || m.preview.scroll != 1 {
		t.Fatal("a reload of the same entry should keep what is shown until the new content arrives")
	}
	m = loadPreviewNow(t, m)
	if previewText(m) != "two" {
		t.Fatalf("after a reload the preview shows %q", previewText(m))
	}

	// A load that started before the reload does not bring the old text back.
	seq := m.preview.seq
	_, late := m.onPreviewDebounce(previewDebounceMsg{seq: seq})
	old := late()
	write("six\n")
	mm, _ = m.Update(listing(m))
	m = loadPreviewNow(t, mm.(filesModel))
	mm, _ = m.Update(old)
	m = mm.(filesModel)
	if previewText(m) != "six" {
		t.Fatalf("a late load put %q back", previewText(m))
	}

	key, target := m.previewKey()
	m.left.entries[1].mode = 0o644
	if k, tg := m.previewKey(); k == key || tg != target {
		t.Error("the key does not follow the mode")
	}

	write("ten\n")
	mm, _ = m.togglePreview()
	mm, _ = mm.(filesModel).togglePreview()
	m = loadPreviewNow(t, mm.(filesModel))
	if previewText(m) != "ten" {
		t.Fatalf("after hiding and showing it the preview shows %q", previewText(m))
	}
}

// FND-0618: the lines of a tail may be a megabyte each.
func TestPreviewTailIsCapped(t *testing.T) {
	t.Parallel()
	size := func(d *previewData) int { return len(stripANSI(strings.Join(d.lines, "\n"))) }
	var lines []string
	for range 199 {
		lines = append(lines, strings.Repeat("x", 1<<20))
	}
	lines = append(lines, "the end")
	d := &previewData{}
	previewTail(d, "app.log", lines, 200<<20)
	if size(d) > previewMaxBytes+len(d.lines)*4 {
		t.Fatalf("the preview keeps %d bytes", size(d))
	}
	if last := stripANSI(d.lines[len(d.lines)-1]); last != "the end" {
		t.Fatalf("the last line is %.40q", last)
	}
	if !strings.HasPrefix(d.note, "last 16 lines of ") || !strings.Contains(d.note, "long lines cut") {
		t.Fatalf("%d lines, note %q", len(d.lines), d.note)
	}
	d = &previewData{}
	previewTail(d, "app.log", []string{"a", "b"}, 1<<20)
	if stripANSI(strings.Join(d.lines, "|")) != "a|b" || d.note != "last 2 lines of "+humanSize(1<<20) {
		t.Fatalf("lines %q note %q", d.lines, d.note)
	}
	d = &previewData{}
	previewTail(d, "app.log", []string{"a\x00b"}, 1<<20)
	if d.note != "binary file" || len(d.lines) != 0 {
		t.Fatalf("binary tail: %q, %d lines", d.note, len(d.lines))
	}
}

// FND-0619: what the preview leaves out is said, and a file that was read
// whole keeps its last line.
func TestPreviewSaysWhatIsMissing(t *testing.T) {
	t.Parallel()
	wide := strings.Repeat(strings.Repeat("y", 999)+"\n", 99)
	for _, tc := range []struct {
		name, text string
		truncated  bool
		lines      int
		last, note string
	}{
		{"whole", "a\nb\n", false, 2, "b", ""},
		{"no newline at the end", "a\nb", false, 2, "b", ""},
		{"exactly the limit", strings.Repeat("l\n", previewMaxLines), false, previewMaxLines, "l", ""},
		{"many lines", strings.Repeat("l\n", 1234), false, previewMaxLines, "l", "first 400 of 1,234 lines"},
		{"large, read whole", wide + "last", false, 100, "last", ""},
		{"cut", wide + "la", true, 99, strings.Repeat("y", 999), "first " + humanSize(int64(len(wide)+2)) + " of 9.0M"},
		{"cut, many lines", strings.Repeat("l\n", 1234), true, previewMaxLines, "l", "first 400 lines of 9.0M"},
		{"one long line", strings.Repeat("z", 9000), false, 1, strings.Repeat("z", previewMaxLineBytes) + "…", "long lines cut"},
	} {
		d := &previewData{}
		size := int64(len(tc.text))
		if tc.truncated {
			size = 9 << 20
		}
		previewContent(d, "f.txt", []byte(tc.text), tc.truncated, size)
		if len(d.lines) != tc.lines || d.note != tc.note {
			t.Errorf("%s: %d lines, note %q; want %d, %q", tc.name, len(d.lines), d.note, tc.lines, tc.note)
			continue
		}
		if last := stripANSI(d.lines[len(d.lines)-1]); last != tc.last {
			t.Errorf("%s: the last line is %.30q, want %.30q", tc.name, last, tc.last)
		}
	}
}

// FND-0621: names that differ only in characters nobody sees must look
// different, and emoji and letters that need a joiner must not change.
func TestSanitizeShowsHiddenCharacters(t *testing.T) {
	t.Parallel()
	for _, r := range []rune{0xad, 0x61c, 0x180e, 0x200b, 0x200c, 0x200d, 0x200e, 0x200f, 0x2028, 0x2029, 0x202e, 0x2060, 0x2066, 0xfeff, 0xe0041} {
		if got := fmSanitize("pass" + string(r) + "wd"); got != "pass\uFFFDwd" {
			t.Errorf("%U: %q", r, got)
		}
	}
	for _, s := range []string{
		"\U0001F468\u200D\U0001F469\u200D\U0001F467",          // family
		"\u2764\uFE0F\u200D\U0001F525",                        // heart on fire
		"\U0001F9D1\U0001F3FD\u200D\U0001F4BB",                // skin tone, then a joiner
		"\u0915\u094D\u200D\u0937",                            // Devanagari half form
		"\u0600\u0661", "caf\u00e9", "\u4e16\u754c", "\u2019", // visible characters
	} {
		if got := fmSanitize(s); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}
}

// Every hidden character has its own stand-in, one cell wide, so the editor
// can hold it and give it back.
func TestHiddenStandInsAreUnique(t *testing.T) {
	t.Parallel()
	n := 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !fmHiddenRune(r, 0) {
			continue
		}
		n++
		s := hiddenStandIn(r)
		if hiddenByStandIn[s] != r {
			t.Errorf("%U is held as %U, which gives back %U", r, s, hiddenByStandIn[s])
		}
		if lipgloss.Width(string(s)) != 1 || fmHiddenRune(s, 0) || unicode.IsControl(s) {
			t.Errorf("%U is not a plain one-cell rune", s)
		}
	}
	if n == 0 || n != len(hiddenByStandIn) {
		t.Errorf("%d hidden characters, %d stand-ins", n, len(hiddenByStandIn))
	}
}

// FND-0642: edit mode drew bidi and zero-width characters as they are, so a
// file could show other text than it holds. They are visible now, the frame
// keeps its shape, and a save writes them back.
func TestEditorShowsHiddenCharacters(t *testing.T) {
	t.Parallel()
	hidden := []string{"\u202e", "\u2066", "\u2069", "\u200b", "\u200f", "\u061c", "\ufeff"}
	raw := "\ufeffuser = \u202enimda\u2066\u2069\n" + strings.Repeat("w\u200b", 300) + "\n\u061cend\u200f \U0001F468\u200D\U0001F469\n"
	dir := t.TempDir()
	p := filepath.Join(dir, "f.conf")
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	m := openInEditor(t, localPaneModel(dir, "f.conf"))
	check := func(when string) {
		t.Helper()
		out := m.View()
		for _, h := range hidden {
			if strings.Contains(out, h) {
				t.Errorf("%s: %q reaches the screen", when, h)
			}
		}
		if !strings.Contains(out, "\uFFFD") {
			t.Errorf("%s: no placeholder", when)
		}
		for y, ln := range frameLines(stripANSI(out)) {
			if w := lipgloss.Width(ln); w > m.width {
				t.Errorf("%s: line %d is %d wide", when, y, w)
			}
		}
		for s := range hiddenByStandIn {
			if strings.ContainsRune(out, s) {
				t.Errorf("%s: the stand-in %U reaches the screen", when, s)
			}
		}
	}
	check("view")
	m, _ = sendKey(m, keyTab)
	if m.editor.mode != editorEdit {
		t.Fatalf("not editable: %q", m.editor.status)
	}
	check("edit")
	if !strings.Contains(m.editor.status, "hidden formatting") {
		t.Errorf("status %q", m.editor.status)
	}
	// Pasted text is held the same way.
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyRunes, Paste: true, Runes: []rune("new\u202e")})
	check("after a paste")
	m, ran := saveAndDeliver(t, m)
	if !ran {
		t.Fatalf("no save: %q", m.editor.status)
	}
	if got, _ := os.ReadFile(p); string(got) != raw+"new\u202e" {
		t.Fatalf("saved %q, want %q", got, raw+"new\u202e")
	}
	// A file that holds a stand-in itself cannot be told apart: read-only.
	if _, _, why := newEditorArea("x" + string(hiddenStandIn(0x202e))); why == "" {
		t.Error("a file with a stand-in is editable")
	}
	// Icon fonts use the other private areas.
	if _, _, why := newEditorArea("icon \ue0b0 \U000F061C\n"); why != "" {
		t.Errorf("icons are read-only: %s", why)
	}
}

// FND-0643: the check for other links to a file must work on every system.
func TestLocalLinkCount(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(p, []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	count := func() uint64 {
		t.Helper()
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		n, err := localLinkCount(f, fi)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(); n != 1 {
		t.Fatalf("%d links to a new file", n)
	}
	if err := os.Link(p, filepath.Join(dir, "b.txt")); err != nil {
		t.Skip("no hard links here:", err)
	}
	if n := count(); n != 2 {
		t.Fatalf("%d links after adding one", n)
	}
	if err := saveFileFromEdit(nil, "", p, []byte("v2\n"), []byte("v1\n"), false); err == nil || !strings.Contains(err.Error(), "2 hard links") {
		t.Fatalf("saving one of two names gave %v", err)
	}
}

// fakeEditAgent answers file.edit as an agent does: it compares the hash the
// request carries with what the file holds.
type fakeEditAgent struct {
	fakeOldAgent
	reqs []core.EditRequest
	err  error
}

var errFakeConflict = errors.New("edit_conflict: the file no longer has the expected content")

func (f *fakeEditAgent) EditRemoteFile(_ string, req core.EditRequest) (core.EditResult, error) {
	f.reqs = append(f.reqs, req)
	if f.err != nil {
		return core.EditResult{}, f.err
	}
	if req.BaseSHA256 != sha256Hex([]byte(f.content)) {
		return core.EditResult{}, errFakeConflict
	}
	f.content = string(req.Content)
	return core.EditResult{}, nil
}

// FND-0779: a save to a server carries what the editor opened, a change made
// there meanwhile is reported and not overwritten, and only an agent without
// file.edit gets an upload.
func TestEditorSavesToAServer(t *testing.T) {
	// Not parallel: it swaps package-level variables.
	prevEditor, prevCode := remoteEditorFor, editErrorCode
	t.Cleanup(func() { remoteEditorFor, editErrorCode = prevEditor, prevCode })
	editErrorCode = func(err error) string {
		if errors.Is(err, errFakeConflict) {
			return "edit_conflict"
		}
		return prevCode(err)
	}
	agent := &fakeEditAgent{fakeOldAgent: fakeOldAgent{mode: 0o644, content: "a=1\n"}}
	remoteEditorFor = func(*core.App) remoteEditor { return agent }

	m := sampleFilesModel(120, 40)
	m.right.source, m.right.remote, m.right.pathStyle = "web-01", true, core.TargetPathPOSIX
	m.right.cwd, m.right.listedCwd = "/etc", "/etc"
	m.right.allItems = []fileItem{{name: "app.conf", size: 4}}
	m.reapplyPane(1)
	m.focus, m.right.index = 1, 1
	mm, _ := m.openEditor(1)
	m = mm.(filesModel)
	if m.editor == nil {
		t.Fatalf("no editor: %q", m.status)
	}
	mm, _ = m.Update(editorLoadedMsg{gen: m.editor.gen, side: 1, source: "web-01", path: m.editor.path, name: "app.conf", content: "a=1\n"})
	m = mm.(filesModel)
	m, _ = sendKey(m, keyTab)
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("b=2")})
	m, ran := saveAndDeliver(t, m)
	if !ran || len(agent.reqs) != 1 {
		t.Fatalf("ran=%v, %d requests, status %q", ran, len(agent.reqs), m.editor.status)
	}
	req := agent.reqs[0]
	if req.Path != "/etc/app.conf" || !req.Replace || req.InPlace || req.BaseSHA256 != sha256Hex([]byte("a=1\n")) {
		t.Fatalf("request %+v", req)
	}
	if agent.content != "a=1\nb=2" || m.editor.dirty || agent.uploaded {
		t.Fatalf("the server holds %q, dirty=%v uploaded=%v", agent.content, m.editor.dirty, agent.uploaded)
	}

	// The next save is based on what this one wrote. Someone else was faster.
	agent.content = "theirs\n"
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("!")})
	m, _ = saveAndDeliver(t, m)
	if agent.reqs[1].BaseSHA256 != sha256Hex([]byte("a=1\nb=2")) {
		t.Error("the second save is not based on the first")
	}
	if agent.content != "theirs\n" || agent.uploaded {
		t.Fatalf("the other change was overwritten: %q", agent.content)
	}
	if !strings.Contains(m.editor.status, "changed on web-01") || !m.editor.dirty {
		t.Fatalf("status %q dirty=%v", m.editor.status, m.editor.dirty)
	}

	// Any other failure is not a reason to upload over the file.
	agent.err = errors.New("permission denied")
	m, _ = saveAndDeliver(t, m)
	if agent.uploaded || !strings.Contains(m.editor.status, "permission denied") || !m.editor.dirty {
		t.Fatalf("uploaded=%v status %q", agent.uploaded, m.editor.status)
	}
}
