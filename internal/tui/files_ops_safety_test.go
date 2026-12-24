// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tui

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/pkg/proto"
	tea "github.com/charmbracelet/bubbletea"
)

// within runs f and fails the test when it has not returned after d. The
// goroutine is left behind on failure: the point is that it would hang.
func within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not finish within %v", what, d)
	}
}

// FND-0609: navigating keeps the old folder's entries until the new listing
// arrives, so delete (and every other action) could join an old name to the
// new folder.
func TestNavigateLeavesNothingToActOnUntilListed(t *testing.T) {
	t.Parallel()
	m := sampleFilesModel(120, 40)
	m.left = paneState{pathStyle: core.TargetPathPOSIX, root: "/srv", cwd: "/srv", listedCwd: "/srv",
		allItems: []fileItem{{name: "bin", isDir: true}, {name: "opt", isDir: true}}, selected: map[int]bool{}}
	m.reapplyPane(0)
	if m.left.entries[0].name != "bin" {
		t.Fatalf("setup: entries %v", m.left.entries)
	}
	m.left.index = 1 // opt
	mm, _ := m.activate(0)
	m = mm.(filesModel)
	if m.left.cwd != "/srv/opt" || !m.left.loading {
		t.Fatalf("activate did not navigate: cwd=%q loading=%v", m.left.cwd, m.left.loading)
	}

	if got := m.selectionItems(0); len(got) != 0 {
		t.Fatalf("while /srv/opt loads the pane still offers %v to act on", got)
	}
	d := m.openDeleteConfirm(0)
	if d.overlay == overlayConfirm || len(d.deleteItems) != 0 {
		t.Fatalf("delete would act on %v in /srv/opt, which the operator never saw", d.deleteItems)
	}
	m.selectAll(0)
	if got := m.selectionItems(0); len(got) != 0 {
		t.Fatalf("select all picked %v from the old folder", got)
	}

	// The new folder's listing makes its own entries actionable.
	mm, _ = m.Update(paneLoadedMsg{side: 0, cwd: "/srv/opt", req: "/srv/opt", items: []fileItem{{name: "app"}}})
	m = mm.(filesModel)
	m.left.index = len(m.left.entries) - 1
	if got := m.selectionItems(0); len(got) != 1 || got[0].name != "app" {
		t.Fatalf("after the listing: %v", got)
	}
}

// FND-0630: the quick-jump overlay kept row numbers into a listing that a
// refresh then shortened, and View or Enter indexed past the end.
func TestJumpSurvivesAShorterListing(t *testing.T) {
	t.Parallel()
	items := make([]fileItem, 40)
	for i := range items {
		items[i] = fileItem{name: fmt.Sprintf("file%02d", i)}
	}
	m := sampleFilesModel(120, 40)
	m.left = paneState{pathStyle: core.TargetPathPOSIX, root: "/p", cwd: "/p", listedCwd: "/p",
		allItems: items, selected: map[int]bool{}}
	m.reapplyPane(0)
	m = m.openJump(0)
	m = press(t, m, "f", "i", "l", "e", "3")
	stale := false
	for _, idx := range m.jumpResults {
		stale = stale || idx >= 5
	}
	if !stale {
		t.Fatalf("setup: results %v all fit the shorter listing", m.jumpResults)
	}

	// A refresh delivers the same folder with only five entries, in a new order.
	short := []fileItem{{name: "file04"}, {name: "file03"}, {name: "file02"}, {name: "file01"}, {name: "file00"}}
	mm, _ := m.Update(paneLoadedMsg{side: 0, cwd: "/p", req: "/p", items: short})
	m = mm.(filesModel)

	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("rendering the jump overlay panicked: %v", p)
			}
		}()
		if out := stripANSI(m.renderJump()); !strings.Contains(out, "file03") {
			t.Fatalf("jump overlay does not show the remaining match:\n%s", out)
		}
	}()
	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("Enter in the jump overlay panicked: %v", p)
			}
		}()
		mm, _ = m.Update(key("enter"))
		m = mm.(filesModel)
	}()
	if got := m.focusedItem(0).name; got != "file03" {
		t.Fatalf("jump landed on %q, want file03 (the only match left)", got)
	}
}

// dropModel is a model whose left pane lists src and whose right pane is the
// given destination pane, with a drag of names from the left pane pending.
func dropModel(src string, names []string, right paneState) filesModel {
	m := sampleFilesModel(120, 40)
	m.transfers = nil
	style := core.NativePathStyle()
	m.left = paneState{pathStyle: style, root: src, cwd: src, listedCwd: src, selected: map[int]bool{}}
	var items []fileItem
	for _, n := range names {
		it := fileItem{name: n, size: 1}
		m.left.allItems = append(m.left.allItems, it)
		items = append(items, it)
	}
	m.reapplyPane(0)
	m.right = right
	m.reapplyPane(1)
	m.cmDrag = &dragState{fromSide: 0, items: items, primary: items[0], active: true}
	return m
}

// FND-0610: a drop of plain files onto a folder row took the quick path with
// no collision check and replaced same-named files there.
func TestFolderRowDropAsksBeforeReplacing(t *testing.T) {
	t.Parallel()
	src, dst := t.TempDir(), t.TempDir()
	for _, f := range []struct{ path, body string }{
		{filepath.Join(src, "a.txt"), "NEW\n"},
		{filepath.Join(dst, "conf", "a.txt"), "KEEP\n"},
	} {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path, []byte(f.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	style := core.NativePathStyle()
	m := dropModel(src, []string{"a.txt"}, paneState{pathStyle: style, root: dst, cwd: dst, listedCwd: dst,
		allItems: []fileItem{{name: "conf", isDir: true}}, selected: map[int]bool{}})
	m.cmTarget = m.dropTargetAt(1, 0) // the "conf" row
	mm, _ := m.chooseCopyMove(true)
	m = mm.(filesModel)
	if len(m.transfers) != 0 {
		t.Fatalf("the drop queued %d transfer(s) over conf/a.txt without asking", len(m.transfers))
	}
	if m.overlay != overlayConfirm || m.plan == nil {
		t.Fatalf("expected the collision dialog, overlay=%v", m.overlay)
	}
	if !m.plan.checked || len(m.plan.conflicts) != 1 || m.plan.conflicts[0] != "a.txt" {
		t.Fatalf("plan checked=%v conflicts=%v", m.plan.checked, m.plan.conflicts)
	}
	if got, _ := os.ReadFile(filepath.Join(dst, "conf", "a.txt")); string(got) != "KEEP\n" {
		t.Fatalf("conf/a.txt = %q", got)
	}

	// No collision: the drop still goes straight ahead.
	m = dropModel(src, []string{"a.txt"}, paneState{pathStyle: style, root: dst, cwd: dst, listedCwd: dst,
		allItems: []fileItem{{name: "conf", isDir: true}, {name: "empty", isDir: true}}, selected: map[int]bool{}})
	if err := os.Mkdir(filepath.Join(dst, "empty"), 0o750); err != nil {
		t.Fatal(err)
	}
	m.cmTarget = m.dropTargetAt(1, 1) // "empty"
	mm, _ = m.chooseCopyMove(true)
	m = mm.(filesModel)
	if len(m.transfers) != 1 || m.overlay == overlayConfirm {
		t.Fatalf("a drop with no collision should queue at once: transfers=%d overlay=%v", len(m.transfers), m.overlay)
	}
	// The queued copy runs in the background; let it land before cleanup.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got, _ := os.ReadFile(filepath.Join(dst, "empty", "a.txt")); string(got) == "NEW\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the queued copy did not arrive")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// FND-0610, remote destination: the folder is listed off the UI thread and
// the dialog waits for it; Enter cannot go ahead before the check is in.
func TestRemoteFolderRowDropChecksTheFolder(t *testing.T) {
	// Not parallel: it swaps the package-level lookupFor.
	fake := &fakeLookup{dirs: map[string][]string{"/srv/conf": {".env", "a.txt"}}}
	prev := lookupFor
	lookupFor = func(*core.App) remoteLookup { return fake }
	t.Cleanup(func() { lookupFor = prev })

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := dropModel(src, []string{"a.txt"}, paneState{source: "web-01", remote: true, pathStyle: core.TargetPathPOSIX,
		root: "/srv", cwd: "/srv", listedCwd: "/srv", allItems: []fileItem{{name: "conf", isDir: true}}, selected: map[int]bool{}})
	m.cmTarget = m.dropTargetAt(1, 0)
	mm, _ := m.chooseCopyMove(true)
	m = mm.(filesModel)
	if len(m.transfers) != 0 || m.overlay != overlayConfirm || m.plan == nil {
		t.Fatalf("a drop onto a remote folder row went ahead unchecked: transfers=%d overlay=%v", len(m.transfers), m.overlay)
	}
	plan := m.plan
	if !plan.checking {
		t.Fatal("the plan should be waiting for the folder's listing")
	}
	m = press(t, m, "enter")
	if len(m.transfers) != 0 || m.overlay != overlayConfirm {
		t.Fatal("Enter went ahead before the destination was checked")
	}
	if !strings.Contains(stripANSI(m.renderTransferConfirm()), "Checking") {
		t.Fatal("the dialog should say it is checking the destination")
	}
	mm, _ = m.Update(m.planScanCmd(plan)())
	m = mm.(filesModel)
	if out := stripANSI(m.renderTransferConfirm()); !strings.Contains(out, "already exists") {
		t.Fatalf("the dialog does not report the collision:\n%s", out)
	}
	if plan.checking || !plan.checked || len(plan.conflicts) != 1 {
		t.Fatalf("checking=%v checked=%v conflicts=%v", plan.checking, plan.checked, plan.conflicts)
	}
	m = press(t, m, "s", "enter") // skip existing
	if len(m.transfers) != 0 {
		t.Fatalf("skip-existing still queued %d transfer(s)", len(m.transfers))
	}
}

// FND-0610: a listing that arrives with the confirming keypress is shown
// first; that Enter must not go ahead over collisions nobody has seen.
func TestRemoteDropCheckLandingOnEnterDoesNotConfirm(t *testing.T) {
	// Not parallel: it swaps the package-level lookupFor.
	fake := &fakeLookup{dirs: map[string][]string{"/srv/conf": {"a.txt"}}}
	prev := lookupFor
	lookupFor = func(*core.App) remoteLookup { return fake }
	t.Cleanup(func() { lookupFor = prev })

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := dropModel(src, []string{"a.txt"}, paneState{source: "web-01", remote: true, pathStyle: core.TargetPathPOSIX,
		root: "/srv", cwd: "/srv", listedCwd: "/srv", allItems: []fileItem{{name: "conf", isDir: true}}, selected: map[int]bool{}})
	m.cmTarget = m.dropTargetAt(1, 0)
	mm, _ := m.chooseCopyMove(true)
	m = mm.(filesModel)
	plan := m.plan
	if plan == nil || !plan.checking {
		t.Fatal("setup: the plan should be waiting for the listing")
	}
	_ = m.planScanCmd(plan)() // the listing is in; its message is not delivered yet
	m = press(t, m, "enter")
	if len(m.transfers) != 0 || m.overlay != overlayConfirm {
		t.Fatal("Enter went ahead on the event that revealed the collision")
	}
	if len(plan.conflicts) != 1 {
		t.Fatalf("conflicts = %v", plan.conflicts)
	}
}

// FND-0610: a dotfile dropped into the pane's own folder while hidden files
// are off cannot be checked against the listing, which leaves dotfiles out.
func TestDropOfDotfileChecksBeyondTheListing(t *testing.T) {
	t.Parallel()
	src, dst := t.TempDir(), t.TempDir()
	for _, p := range []string{filepath.Join(src, ".env"), filepath.Join(dst, ".env")} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := dropModel(src, []string{".env"}, paneState{pathStyle: core.NativePathStyle(), root: dst, cwd: dst,
		listedCwd: dst, selected: map[int]bool{}}) // hidden files off: the listing is empty
	m.cmTarget = m.dropTargetAt(1, -1)
	mm, _ := m.chooseCopyMove(true)
	m = mm.(filesModel)
	if len(m.transfers) != 0 || m.plan == nil || len(m.plan.conflicts) != 1 {
		t.Fatalf("dropping .env replaced the unlisted .env: transfers=%d", len(m.transfers))
	}
}

// FND-0607: a same-pane drag onto a folder renamed each item into it and
// replaced a same-named file there.
func TestSamePaneDragNeverReplaces(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, f := range []struct{ name, body string }{
		{"a.txt", "MOVED\n"}, {"b.txt", "B\n"}, {".env", "NEW\n"},
		{filepath.Join("sub", "a.txt"), "KEEP\n"}, {filepath.Join("sub", ".env"), "KEEP\n"},
	} {
		p := filepath.Join(dir, f.name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := localPaneModel(dir, "sub", "a.txt", "b.txt")
	drag := &dragState{fromSide: 0, items: []fileItem{{name: "a.txt"}, {name: "b.txt"}, {name: ".env"}}, active: true}
	drag.primary = drag.items[0]
	_, cmd := m.sameDirMove(drag, fileItem{name: "sub", isDir: true})
	msg, ok := runOne(t, cmd).(batchOpDoneMsg)
	if !ok {
		t.Fatal("no batch result")
	}
	for _, name := range []string{"a.txt", ".env"} {
		if got, _ := os.ReadFile(filepath.Join(dir, "sub", name)); string(got) != "KEEP\n" {
			t.Fatalf("sub/%s was replaced: %q", name, got)
		}
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("%s should stay where it was: %v", name, err)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "sub", "b.txt")); string(got) != "B\n" {
		t.Fatalf("b.txt should have moved: %q", got)
	}
	if msg.total != 3 || len(msg.failures) != 2 {
		t.Fatalf("total=%d failures=%v", msg.total, msg.failures)
	}
	for _, f := range msg.failures {
		var taken *nameTakenError
		if !errors.As(f.err, &taken) {
			t.Fatalf("%s: want a name-taken refusal, got %v", f.name, f.err)
		}
	}
}

// FND-0607, remote: the agent's rename replaces too, so the target folder is
// asked first. The controller is nil: a rename that went ahead would panic.
func TestRemoteSamePaneDragNeverReplaces(t *testing.T) {
	// Not parallel: it swaps the package-level lookupFor.
	fake := &fakeLookup{dirs: map[string][]string{"/srv/sub": {".env"}}}
	prev := lookupFor
	lookupFor = func(*core.App) remoteLookup { return fake }
	t.Cleanup(func() { lookupFor = prev })

	m := sampleFilesModel(120, 40)
	m.right = paneState{source: "web-01", remote: true, pathStyle: core.TargetPathPOSIX, root: "/", cwd: "/srv",
		listedCwd: "/srv", allItems: []fileItem{{name: "sub", isDir: true}}, selected: map[int]bool{}}
	m.reapplyPane(1)
	drag := &dragState{fromSide: 1, items: []fileItem{{name: ".env"}}, active: true}
	drag.primary = drag.items[0]
	_, cmd := m.sameDirMove(drag, fileItem{name: "sub", isDir: true})
	var msg tea.Msg
	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("the rename went ahead instead of refusing: %v", p)
			}
		}()
		msg = runOne(t, cmd)
	}()
	done, ok := msg.(batchOpDoneMsg)
	if !ok || len(done.failures) != 1 {
		t.Fatalf("want one refusal, got %#v", msg)
	}
}

// FND-0614: the properties dialog split its text on newlines before
// sanitising and never sanitised the label, so a name could forge rows and
// send escape sequences to the terminal.
func TestPropertiesCannotForgeRowsOrEscape(t *testing.T) {
	t.Parallel()
	m := sampleFilesModel(120, 40)
	m.left = paneState{pathStyle: core.TargetPathPOSIX, root: "/", cwd: "/nonexistent-dir", listedCwd: "/nonexistent-dir",
		allItems: []fileItem{{name: "a\n\x1bc:x\nSize:     0 B"}}, selected: map[int]bool{}}
	m.reapplyPane(0)
	m.left.index = 1
	mm, _ := m.openProperties(0)
	m = mm.(filesModel)
	if m.overlay != overlayProperties {
		t.Fatalf("overlay = %v", m.overlay)
	}
	sizeRows := 0
	for _, ln := range strings.Split(m.propsText, "\n") {
		if strings.HasPrefix(ln, "Size:") {
			sizeRows++
		}
		if strings.HasPrefix(ln, "\x1b") {
			t.Fatalf("a row starts with a raw escape: %q", ln)
		}
	}
	if sizeRows != 1 {
		t.Fatalf("the name forged a Size row (%d Size rows):\n%q", sizeRows, m.propsText)
	}
	if out := m.renderProperties(); strings.Contains(out, "\x1bc") {
		t.Fatal("the dialog sends ESC c to the terminal")
	}

	// Text built elsewhere (the checksum dialog) is rendered safely as well.
	m.propsText = "Name:    ok\n\x1bc:x"
	if out := m.renderProperties(); strings.Contains(out, "\x1bc") {
		t.Fatal("a label cut from untrusted text reaches the terminal raw")
	}
}

// FND-0620: fmWrap re-measured the remaining word on every split, so one long
// unbroken string (an agent's error message) took quadratic time per frame.
func TestWrapIsLinearInLongWords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		s    string
	}{
		{"ascii", strings.Repeat("x", 4<<20)},
		{"unicode", strings.Repeat("é", 512<<10)},
	} {
		var lines []string
		within(t, 5*time.Second, "wrapping a long "+tc.name+" word", func() { lines = fmWrap(tc.s, 80) })
		if got := strings.Join(lines, ""); got != tc.s {
			t.Fatalf("%s: wrapping lost text", tc.name)
		}
		for _, ln := range lines {
			if fmWidth(ln) > 80 {
				t.Fatalf("%s: line of width %d", tc.name, fmWidth(ln))
			}
		}
	}
	// Ordinary text wraps as before.
	got := fmWrap("alpha beta gamma delta", 11)
	want := []string{"alpha beta", "gamma delta"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("fmWrap = %q, want %q", got, want)
	}
	if got := fmWrap("ab 0123456789xyz cd", 5); strings.Join(got, "|") != "ab|01234|56789|xyz|cd" {
		t.Fatalf("fmWrap long word = %q", got)
	}
	// A rune wider than the line is kept whole.
	if got := fmWrap("中文", 1); strings.Join(got, "|") != "中|文" {
		t.Fatalf("fmWrap wide runes = %q", got)
	}
}

// FND-0644: highlighting ran backtracking regexes over the whole file with
// no overall time limit, and content analysis had no timeout at all.
func TestHighlightingHasATimeBudget(t *testing.T) {
	// Not parallel: it lowers the package-level budget.
	prev := fmHighlightBudget
	fmHighlightBudget = 100 * time.Millisecond
	t.Cleanup(func() { fmHighlightBudget = prev })

	// An unterminated block comment at every few bytes makes the Go lexer's
	// comment rule scan to the end of the file at each one.
	src := "package main\n" + strings.Repeat("/*a\n", 64<<10)
	var lines []string
	within(t, 10*time.Second, "highlighting a hostile Go file", func() { lines = highlightLines("main.go", src) })
	if got := stripANSI(strings.Join(lines, "\n")); got != src {
		t.Fatalf("budgeted highlighting changed the text (%d bytes, want %d)", len(got), len(src))
	}

	// Content analysis (a name no glob matches) looks at the head only.
	blank := strings.Repeat("\n", 1<<20)
	within(t, 10*time.Second, "analysing a file of blank lines", func() { _ = pickLexer("hosts", blank) })
	if l := pickLexer("run", "#!/bin/bash\necho hi\n"); l == nil || l.Config().Name != "Bash" {
		t.Fatal("analysis should still recognise a shebang")
	}
}

// FND-0644: leaving edit mode re-highlighted the text on the UI thread.
func TestEditorRehighlightsOffTheUIThread(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := filepath.Join(dir, "main.go")
	if err := os.WriteFile(p, []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := openInEditor(t, localPaneModel(dir, "main.go"))
	m, _ = sendKey(m, keyTab) // edit mode
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	m, cmd := sendKey(m, keyTab) // back to the viewer
	if cmd == nil {
		t.Fatal("leaving edit mode should highlight the text off the UI thread")
	}
	if m.editor.viewSrc != m.editor.text() || len(m.editor.viewLines) == 0 {
		t.Fatal("the viewer should show the edited text at once")
	}
	msg, ok := cmd().(editorLoadedMsg)
	if !ok || !msg.rehighlight {
		t.Fatalf("command produced %#v", msg)
	}
	mm, _ := m.Update(msg)
	m = mm.(filesModel)
	if m.editor == nil || m.editor.mode != editorView || stripANSI(strings.Join(m.editor.viewLines, "\n")) != m.editor.viewSrc {
		t.Fatal("the highlighted lines did not replace the plain ones")
	}
}

// fakeOldAgent is an agent without file.edit, for the editor's fallback save.
type fakeOldAgent struct {
	mode     uint32
	content  string
	uploaded bool
	upMode   os.FileMode
	upBody   string
}

func (f *fakeOldAgent) EditRemoteFile(string, core.EditRequest) (core.EditResult, error) {
	return core.EditResult{}, core.ErrEditUnsupported
}

func (f *fakeOldAgent) StatRemoteFile(_, p string) (proto.FileStatResult, error) {
	return proto.FileStatResult{Entry: proto.FileEntry{Name: filepath.Base(p), Path: p, Mode: f.mode}}, nil
}

func (f *fakeOldAgent) CatRemoteFile(_, _ string, w io.Writer) (int64, error) {
	n, err := io.WriteString(w, f.content)
	return int64(n), err
}

func (f *fakeOldAgent) UploadFile(_, local, _ string, _ core.FileTransferOptions, _ core.ProgressFunc) (proto.FileFinalizeResult, error) {
	fi, err := os.Stat(local)
	if err != nil {
		return proto.FileFinalizeResult{}, err
	}
	body, err := os.ReadFile(local) // #nosec G304 -- the test's own temp file
	if err != nil {
		return proto.FileFinalizeResult{}, err
	}
	f.uploaded, f.upMode, f.upBody = true, fi.Mode().Perm(), string(body)
	return proto.FileFinalizeResult{}, nil
}

// FND-0640: with an agent that lacks file.edit, a TUI save re-uploaded the
// edit from a 0600 temp file, and the server's file took that mode.
func TestEditorFallbackSaveKeepsTheFileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows files carry no Unix mode; the fallback refuses there")
	}
	// Not parallel: it swaps the package-level remoteEditorFor.
	prev := remoteEditorFor
	t.Cleanup(func() { remoteEditorFor = prev })

	agent := &fakeOldAgent{mode: 0o644, content: "a=1\n"}
	remoteEditorFor = func(*core.App) remoteEditor { return agent }
	note, err := saveFileFromEditNote(nil, "web-01", "/etc/app.conf", []byte("a=2\n"), []byte("a=1\n"), false)
	if err != nil {
		t.Fatal(err)
	}
	if !agent.uploaded || agent.upBody != "a=2\n" {
		t.Fatalf("uploaded=%v body=%q", agent.uploaded, agent.upBody)
	}
	if agent.upMode != 0o644 {
		t.Fatalf("the upload carried mode %v, want 0644", agent.upMode)
	}
	if !strings.Contains(note, "owner") {
		t.Fatalf("the note should say the owner is not kept: %q", note)
	}

	// A file changed on the server since it was opened is not overwritten.
	agent = &fakeOldAgent{mode: 0o644, content: "a=9\n"}
	if _, err := saveFileFromEditNote(nil, "web-01", "/etc/app.conf", []byte("a=2\n"), []byte("a=1\n"), false); err == nil || agent.uploaded {
		t.Fatalf("a changed file was overwritten (err=%v)", err)
	}
	// Nor is a symlink, whose stat mode is the link's own.
	agent = &fakeOldAgent{mode: uint32(os.ModeSymlink | 0o777), content: "a=1\n"}
	if _, err := saveFileFromEditNote(nil, "web-01", "/etc/app.conf", []byte("a=2\n"), []byte("a=1\n"), false); err == nil || agent.uploaded {
		t.Fatalf("a symlink was replaced (err=%v)", err)
	}
}

// FND-0623: a tracked service's state is only what was recorded at its last
// start/stop/restart, yet it was drawn as live health.
func TestDashboardMarksServiceStateAsLastKnown(t *testing.T) {
	t.Parallel()
	if st, _ := dashServiceGlyph(core.ServiceRecord{Name: "nginx", ActiveState: "active", SubState: "running"}); st == sOK {
		t.Fatal("a recorded 'active' is drawn in the healthy green")
	}
	m := newTestDash(t, 6, 200, 50)
	frame := strings.Join(plainLines(dashPress(m, "3").View()), "\n")
	for _, want := range []string{dashSvcStateHeader, dashSvcStateNote} {
		if !strings.Contains(frame, want) {
			t.Fatalf("services tab does not say %q:\n%s", want, frame)
		}
	}
}
