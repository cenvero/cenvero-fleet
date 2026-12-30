// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// ---- drop target ----

// FND-0608: the row a drag was released on is another folder once the listing
// was refreshed, so the target has to be remembered as a folder.
func TestDropTargetSurvivesARefreshWhileTheMenuIsOpen(t *testing.T) {
	t.Parallel()
	src, dst := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"alpha", "conf", "zeta"} {
		if err := os.Mkdir(filepath.Join(dst, d), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	m := dropModel(src, []string{"a.txt"}, paneState{pathStyle: core.NativePathStyle(), root: dst, cwd: dst, listedCwd: dst,
		allItems: []fileItem{{name: "conf", isDir: true}, {name: "zeta", isDir: true}}, selected: map[int]bool{}})
	m.drag, m.cmDrag = m.cmDrag, nil
	l := m.layout()
	mm, _ := m.Update(tea.MouseMsg{X: l.paneX[1] + 10, Y: l.bodyY, Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft})
	m = mm.(filesModel)
	if m.overlay != overlayCopyMove {
		t.Fatalf("setup: the drop opened overlay %v", m.overlay)
	}
	// Another transfer finished: the listing comes in again with one more
	// folder, which sorts before the one dropped on.
	mm, _ = m.Update(paneLoadedMsg{side: 1, cwd: dst, req: dst, items: []fileItem{
		{name: "alpha", isDir: true}, {name: "conf", isDir: true}, {name: "zeta", isDir: true}}})
	m = mm.(filesModel)
	if m.right.entries[0].name != "alpha" || m.overlay != overlayCopyMove {
		t.Fatalf("setup: entries %v overlay %v", m.right.entries, m.overlay)
	}
	m = press(t, m, "c")
	if len(m.transfers) != 1 {
		t.Fatalf("transfers = %d, status %q", len(m.transfers), m.status)
	}
	job := m.transfers[0].job
	if want := filepath.Join(dst, "conf", "a.txt"); job.dstPath != want {
		t.Fatalf("copied to %s, dropped on %s", job.dstPath, want)
	}
	// Let the copy land before the folders are removed.
	m = pumpUntilIdle(t, m, pollTransferCmd(m.transfers[0].id, m.chans[m.transfers[0].id]))
	if m.transfers[0].err != nil {
		t.Fatal(m.transfers[0].err)
	}
}

func TestDropOnAPaneThatChangedSourceDoesNothing(t *testing.T) {
	t.Parallel()
	dst := t.TempDir()
	m := dropModel(t.TempDir(), []string{"a.txt"}, paneState{pathStyle: core.NativePathStyle(), root: dst, cwd: dst,
		listedCwd: dst, selected: map[int]bool{}})
	m.cmTarget = m.dropTargetAt(1, -1)
	m.right.source, m.right.remote = "web-01", true
	mm, _ := m.chooseCopyMove(false)
	m = mm.(filesModel)
	if len(m.transfers) != 0 || m.plan != nil || !strings.Contains(m.status, "nothing was transferred") {
		t.Fatalf("transfers=%d plan=%v status=%q", len(m.transfers), m.plan, m.status)
	}
}

// ---- refused names ----

// FND-0611: an item whose name cannot be used here was dropped, and "started
// 1 transfer(s)" replaced the only message about it.
func TestRefusedNamesAreReportedAndStaySelected(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("a Windows destination refuses the whole batch")
	}
	dst := t.TempDir()
	m := sampleFilesModel(160, 45)
	m.transfers = nil
	m.left = paneState{source: "web-01", remote: true, pathStyle: core.TargetPathPOSIX, root: "/", cwd: "/srv", listedCwd: "/srv",
		allItems: []fileItem{{name: "   ", size: 1}, {name: "ok.txt", size: 2}}, selected: map[int]bool{}}
	m.reapplyPane(0)
	m.right = paneState{pathStyle: core.NativePathStyle(), root: dst, cwd: dst, listedCwd: dst, selected: map[int]bool{}}
	m.selectAll(0)
	mm, _ := m.planTransfer(0, 1, m.selectionItems(0), dtMove, -1, false)
	m = mm.(filesModel)
	if m.plan == nil {
		t.Fatalf("no plan: %s", m.status)
	}
	mm, _ = m.executePlanQueued(m.plan)
	m = mm.(filesModel)
	if m.statusLevelOf() != levelError || !strings.Contains(m.status, "started 1 transfer(s)") || !strings.Contains(m.status, `refused unsafe name "   "`) {
		t.Fatalf("status = %q", m.status)
	}
	if got := m.selectionItems(0); len(got) != 1 || got[0].name != "   " {
		t.Fatalf("still selected: %v, want the refused item", got)
	}
	// It is also a failed row, so the summary at the end counts it.
	var ok *transferRow
	for _, r := range m.transfers {
		if r.job != nil {
			ok = r
		}
	}
	ok.queued = false
	mm, _ = m.Update(transferDoneMsg{id: ok.id})
	m = mm.(filesModel)
	if !strings.Contains(m.status, "1 failed") {
		t.Fatalf("the summary leaves the refused item out: %q", m.status)
	}

	// Nothing else to transfer: still said.
	m.setStatus(levelInfo, "")
	mm, _ = m.planTransfer(0, 1, []fileItem{{name: "   "}}, dtCopy, -1, true)
	m = mm.(filesModel)
	if m.plan != nil {
		mm, _ = m.executePlanQueued(m.plan)
		m = mm.(filesModel)
	}
	if !strings.Contains(m.status, "nothing transferred") || !strings.Contains(m.status, `"   "`) {
		t.Fatalf("status = %q", m.status)
	}
}

// ---- moves ----

// FND-0612 and FND-0781: a folder moved with Overwrite merges on every route
// the dialog promises it for; here within one filesystem.
func TestMoveMergesFoldersAndKeepsTheSourceOnFailure(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	write := func(rel, body string) string {
		p := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("a/conf/new.txt", "new")
	write("a/conf/same.txt", "source")
	write("b/conf/same.txt", "destination")
	write("b/conf/kept.txt", "kept")
	m := filesModel{width: 160, height: 45, chans: map[int]*transferChans{}}
	style := core.NativePathStyle()
	m.left = paneState{pathStyle: style, cwd: filepath.Join(base, "a")}
	m.right = paneState{pathStyle: style, cwd: filepath.Join(base, "b")}
	move := func(name string, isDir bool) *transferRow {
		t.Helper()
		row := m.enqueueTransfer(&transferJob{srcPath: filepath.Join(base, "a", name), dstPath: filepath.Join(base, "b", name),
			isDir: isDir, kind: dtMove}, "↦ "+name, name, "Local", 0)
		m = pumpUntilIdle(t, m, m.pumpTransfers())
		return row
	}
	if row := move("conf", true); row.err != nil {
		t.Fatalf("folder move with Overwrite: %v", row.err)
	}
	for rel, want := range map[string]string{"new.txt": "new", "same.txt": "source", "kept.txt": "kept"} {
		if got := readFile(t, filepath.Join(base, "b", "conf", rel)); got != want {
			t.Errorf("b/conf/%s = %q, want %q", rel, got, want)
		}
	}
	if _, err := os.Lstat(filepath.Join(base, "a", "conf")); !os.IsNotExist(err) {
		t.Errorf("the moved folder is still at its source: %v", err)
	}

	// A move that cannot write its destination leaves the source alone, says
	// so, and works once the obstacle is gone.
	src := write("a/f.txt", "body")
	blocker := write("b/f.txt/in-the-way.txt", "x")
	row := move("f.txt", false)
	if row.state() != xferFailed || readFile(t, src) != "body" {
		t.Fatalf("state=%v err=%v source=%q", row.state(), row.err, readFile(t, src))
	}
	if err := os.RemoveAll(filepath.Dir(blocker)); err != nil {
		t.Fatal(err)
	}
	m = pumpUntilIdle(t, m, m.retryFailed())
	if row.state() != xferDone || readFile(t, filepath.Join(base, "b", "f.txt")) != "body" {
		t.Fatalf("retry: state=%v err=%v", row.state(), row.err)
	}
	if _, err := os.Lstat(src); !os.IsNotExist(err) {
		t.Errorf("the moved file is still at its source: %v", err)
	}
}

// ---- quit ----

func quits(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

// quittingModel has one running and one queued transfer and nothing behind
// them, so each test decides when they end.
func quittingModel(w, h int) (filesModel, *transferRow, *transferRow) {
	m := sampleFilesModel(w, h)
	m.transfers = nil
	job := &transferJob{srcPath: "/x", dstPath: "/y"}
	running := m.enqueueTransfer(job, "↑ one.bin", "one.bin", "web-01:/srv", 10)
	running.queued = false
	queued := m.enqueueTransfer(job, "↑ two.bin", "two.bin", "web-01:/srv", 10)
	return m, running, queued
}

// FND-0613: every way to quit asks while transfers run, and quitting anyway
// does not depend on them.
func TestQuitAsksWhileTransfersRun(t *testing.T) {
	t.Parallel()
	ctrlC := tea.KeyMsg{Type: tea.KeyCtrlC}
	idle := sampleFilesModel(120, 40)
	idle.transfers = nil
	if _, cmd := idle.Update(key("q")); !quits(cmd) {
		t.Fatal("q with nothing running should quit at once")
	}
	for name, ask := range map[string]func(filesModel) (tea.Model, tea.Cmd){
		"q":       func(m filesModel) (tea.Model, tea.Cmd) { return m.Update(key("q")) },
		"ctrl+c":  func(m filesModel) (tea.Model, tea.Cmd) { return m.Update(ctrlC) },
		"toolbar": func(m filesModel) (tea.Model, tea.Cmd) { return m.applyAction("quit") },
		"queue":   func(m filesModel) (tea.Model, tea.Cmd) { m.xferFocus = true; return m.Update(ctrlC) },
		"help":    func(m filesModel) (tea.Model, tea.Cmd) { return m.openHelp().Update(ctrlC) },
	} {
		m, _, _ := quittingModel(120, 40)
		mm, cmd := ask(m)
		m = mm.(filesModel)
		if quits(cmd) || m.overlay != overlayConfirm || m.confirm != confirmQuit {
			t.Fatalf("%s: quit=%v overlay=%v", name, quits(cmd), m.overlay)
		}
		if out := stripANSI(m.View()); !strings.Contains(out, "1 transfer running, 1 queued") {
			t.Fatalf("%s: the question does not say what is running:\n%s", name, out)
		}
		for _, now := range []tea.KeyMsg{key("y"), ctrlC} {
			if _, cmd := m.Update(now); !quits(cmd) {
				t.Fatalf("%s: %s should quit at once", name, now)
			}
		}
		if stay := press(t, m, "esc"); stay.overlay != overlayNone || stay.quitWhenDone {
			t.Fatalf("%s: esc should go back", name)
		}
	}
	// It has to be readable wherever the frame is drawn at all.
	for _, dim := range [][2]int{{25, 8}, {30, 10}, {80, 24}} {
		m, _, _ := quittingModel(dim[0], dim[1])
		m = press(t, m, "q")
		out := m.View()
		lines := frameLines(out)
		if len(lines) != dim[1] {
			t.Fatalf("%v: %d lines", dim, len(lines))
		}
		if plain := stripANSI(out); !strings.Contains(plain, "running") || !strings.Contains(plain, "y quit now") {
			t.Fatalf("%v: no question:\n%s", dim, stripANSI(out))
		}
	}
}

func TestQuitWaitsForTheTransfersWhenAsked(t *testing.T) {
	t.Parallel()
	m, first, second := quittingModel(120, 40)
	m = press(t, m, "q", "enter")
	if !m.quitWhenDone || m.overlay != overlayNone {
		t.Fatalf("waiting=%v overlay=%v", m.quitWhenDone, m.overlay)
	}
	if out := stripANSI(m.View()); !strings.Contains(out, "quits when done") {
		t.Fatal("the transfer panel should say that it quits when done")
	}
	finish := func(m filesModel, row *transferRow, err error) (filesModel, tea.Cmd) {
		row.queued = false
		mm, cmd := m.handleTransferDone(transferDoneMsg{id: row.id, err: err})
		return mm.(filesModel), cmd
	}
	second.job = nil // never started by the queue; the test ends it
	m, _ = finish(m, first, nil)
	if !m.quitWhenDone {
		t.Fatal("one transfer is still to come")
	}
	if _, cmd := finish(m, second, nil); !quits(cmd) {
		t.Fatal("the last transfer finished; it should quit")
	}

	// With a failure, or something open, it stays.
	for name, end := range map[string]func(filesModel) filesModel{
		"failure": func(m filesModel) filesModel {
			m, _ = finish(m, m.transfers[1], errors.New("disk full"))
			return m
		},
		"open dialog": func(m filesModel) filesModel {
			m = press(t, m, "n")
			m, _ = finish(m, m.transfers[1], nil)
			return m
		},
	} {
		m, first, second := quittingModel(120, 40)
		second.job = nil
		m = press(t, m, "q", "w")
		m, _ = finish(m, first, nil)
		m = end(m)
		if m.quitWhenDone || !strings.Contains(m.status, "not quitting") {
			t.Fatalf("%s: waiting=%v status=%q", name, m.quitWhenDone, m.status)
		}
	}
}

type closeRecorder struct{ closed int }

func (c *closeRecorder) Close() error { c.closed++; return nil }

// The App is closed on the way out only when no transfer worker uses it.
func TestAppIsNotClosedUnderARunningTransfer(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := filesModel{width: 120, height: 40, workers: &transferWorkers{}}
	row := m.enqueueTransfer(&transferJob{srcPath: src, dstPath: src + ".copy"}, "⇒ f", "f", "Local", 1)
	cmd := m.pumpTransfers()
	m = pumpUntilIdle(t, m, cmd)
	if row.err != nil {
		t.Fatal(row.err)
	}
	if n := m.workers.running(); n != 0 {
		t.Fatalf("%d workers counted after the last transfer was reported", n)
	}
	app := &closeRecorder{}
	m.workers.start() // a transfer that hangs
	closeAfterTransfers(app, m.workers)
	if app.closed != 0 {
		t.Fatal("closed under a running worker")
	}
	m.workers.finish()
	closeAfterTransfers(app, m.workers)
	if app.closed != 1 {
		t.Fatalf("closed %d times once idle", app.closed)
	}

	q, _, _ := quittingModel(120, 40)
	left := strings.Join(q.unfinishedTransfers(), "\n")
	if !strings.Contains(left, "cut off: copy one.bin") || !strings.Contains(left, "not started: copy two.bin") {
		t.Fatalf("left behind:\n%s", left)
	}
}

// ---- delete dialog ----

// deleteModel is a local pane on cwd with the given entries, all selected.
func deleteModel(cwd string, w, h int, items ...fileItem) filesModel {
	m := sampleFilesModel(w, h)
	m.left = paneState{pathStyle: core.TargetPathPOSIX, root: "/", cwd: cwd, listedCwd: cwd, allItems: items, selected: map[int]bool{}}
	m.reapplyPane(0)
	m.selectAll(0)
	return m.openDeleteConfirm(0)
}

// FND-0615: the dialog is the last look at what is deleted. Any two different
// targets have to look different in it.
func TestDeleteDialogsOfDifferentTargetsDiffer(t *testing.T) {
	t.Parallel()
	long := func(middle string) string { return strings.Repeat("a", 60) + middle + strings.Repeat("b", 60) + ".log" }
	many := func(last string) []fileItem {
		var out []fileItem
		for i := range 40 {
			out = append(out, fileItem{name: fmt.Sprintf("file%02d", i)})
		}
		return append(out, fileItem{name: last})
	}
	one := func(name string) []fileItem { return []fileItem{{name: name}} }
	type target struct {
		cwd   string
		items []fileItem
	}
	for name, pair := range map[string][2]target{
		"start of a long path": {{"/prod/" + strings.Repeat("deep/", 30) + "x", one("f")}, {"/test/" + strings.Repeat("deep/", 30) + "x", one("f")}},
		"middle of a name":     {{"/srv", one(long("1"))}, {"/srv", one(long("2"))}},
		"past the sixth name":  {{"/srv", many("file98")}, {"/srv", many("file99")}},
		"zero-width character": {{"/srv", one("report")}, {"/srv", one("rep\u200bort")}},
		"trailing space":       {{"/srv", one("report")}, {"/srv", one("report ")}},
		"two control bytes":    {{"/srv", one("a\u0085b")}, {"/srv", one("a\u0086b")}},
		"invalid bytes":        {{"/srv", one("caf\xe9")}, {"/srv", one("caf\xe8")}},
		"composed accents":     {{"/srv", one("caf\u00e9")}, {"/srv", one("cafe\u0301")}},
		"lookalike letters":    {{"/srv", one("\u0430.txt")}, {"/srv", one("a.txt")}},
		"quoted text":          {{"/srv", one("a\tb")}, {"/srv", one(`"a\tb"`)}},
	} {
		for _, dim := range [][2]int{{80, 24}, {120, 40}} {
			a := deleteModel(pair[0].cwd, dim[0], dim[1], pair[0].items...)
			b := deleteModel(pair[1].cwd, dim[0], dim[1], pair[1].items...)
			boxA, boxB := stripANSI(a.renderConfirm()), stripANSI(b.renderConfirm())
			if boxA == boxB {
				t.Errorf("%s at %v: both targets show\n%s", name, dim, boxA)
			}
			for _, box := range []string{boxA, boxB} {
				if h := lipgloss.Height(box); h > dim[1] {
					t.Errorf("%s at %v: the dialog has %d lines", name, dim, h)
				}
				if w := lipgloss.Width(box); w > dim[0] {
					t.Errorf("%s at %v: the dialog is %d wide", name, dim, w)
				}
				if !strings.Contains(box, "Enter/y") || !strings.Contains(box, "cannot be undone") {
					t.Errorf("%s at %v: the dialog lost its warning or keys\n%s", name, dim, box)
				}
			}
		}
	}
	// "Local" is this computer; a server may be called that too.
	local, server := deleteModel("/srv", 120, 40, fileItem{name: "f"}), deleteModel("/srv", 120, 40, fileItem{name: "f"})
	server.deleteFrom.source, server.deleteFrom.remote = "Local", true
	if stripANSI(local.renderConfirm()) == stripANSI(server.renderConfirm()) {
		t.Error("a server called Local looks like this computer")
	}
}

// What does not fit scrolls, so every name can be read.
func TestDeleteDialogScrollsToEveryName(t *testing.T) {
	t.Parallel()
	var items []fileItem
	for i := range 40 {
		items = append(items, fileItem{name: fmt.Sprintf("file%02d", i)})
	}
	m := deleteModel("/srv/app", 80, 24, items...)
	var seen strings.Builder
	for range 60 {
		seen.WriteString(stripANSI(m.renderConfirm()))
		m = press(t, m, "down")
	}
	for _, it := range items {
		if !strings.Contains(seen.String(), it.name+" ") {
			t.Errorf("%s was never shown", it.name)
		}
	}
	bottom := m.deleteScroll
	if m = press(t, m, "down"); m.deleteScroll != bottom {
		t.Error("scrolled past the end")
	}
	if m = press(t, m, "up"); m.deleteScroll != bottom-1 {
		t.Error("up should scroll back")
	}
	if m.overlay != overlayConfirm {
		t.Fatal("scrolling closed the dialog")
	}
}

// FND-0776: the dialog names what is deleted, and exactly that is deleted, in
// the folder it named, whatever the pane shows by then.
func TestDeleteRemovesWhatTheDialogNamed(t *testing.T) {
	t.Parallel()
	dir, other := t.TempDir(), t.TempDir()
	for _, p := range []string{"a.txt", "keep.txt", filepath.Join("sub", "deep", "x.txt")} {
		for _, root := range []string{dir, other} {
			full := filepath.Join(root, p)
			if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	m := sampleFilesModel(120, 40)
	m.left = paneState{pathStyle: core.NativePathStyle(), root: filepath.VolumeName(dir) + string(filepath.Separator), cwd: dir, listedCwd: dir,
		allItems: []fileItem{{name: "sub", isDir: true}, {name: "a.txt", size: 1}, {name: "keep.txt", size: 1}}, selected: map[int]bool{}}
	m.reapplyPane(0)
	if m.left.entries[0].name != ".." {
		t.Fatalf("setup: entries %v", m.left.entries)
	}
	m = press(t, m, "ctrl+a")
	if m.left.selected[0] {
		t.Fatal(`select all took ".." along`)
	}
	for i, it := range m.left.entries {
		if it.name == "keep.txt" {
			delete(m.left.selected, i)
		}
	}
	m = press(t, m, "d")
	box := strings.Join(strings.Fields(strings.ReplaceAll(stripANSI(m.renderConfirm()), "│", " ")), " ")
	for _, want := range []string{"1 file (1B) + 1 folder and everything inside from Local", "• sub/", "• a.txt"} {
		if !strings.Contains(box, want) {
			t.Errorf("the dialog does not say %q:\n%s", want, box)
		}
	}
	if strings.Contains(box, "keep.txt") {
		t.Error("the dialog lists a file that is not selected")
	}
	m.left.cwd = other // e.g. the folder resolved to another path meanwhile
	_, cmd := m.update(key("y"))
	done, ok := cmd().(batchOpDoneMsg)
	if !ok || len(done.failures) != 0 || done.total != 2 {
		t.Fatalf("delete result: %+v", done)
	}
	left := func(root string) []string {
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}
	if got := left(dir); !slices.Equal(got, []string{"keep.txt"}) {
		t.Errorf("left in the folder: %v", got)
	}
	if got := left(other); len(got) != 3 {
		t.Errorf("the other folder lost files: %v", got)
	}

	// Esc deletes nothing.
	m = deleteModel("/srv", 80, 24, fileItem{name: "f"})
	if m = press(t, m, "esc"); m.overlay != overlayNone || m.deleteItems != nil || m.status != "cancelled" {
		t.Fatalf("esc: overlay=%v items=%v status=%q", m.overlay, m.deleteItems, m.status)
	}
}

// ---- range selection ----

// FND-0631: in range mode the anchor and what was selected before it are
// entries, not rows: a refresh that adds a file above them must not make the
// next move select other files.
func TestRangeSelectionFollowsEntriesThroughARefresh(t *testing.T) {
	t.Parallel()
	names := func(m filesModel) string {
		var out []string
		for _, it := range m.selectionItems(0) {
			out = append(out, it.name)
		}
		return strings.Join(out, " ")
	}
	list := func(names ...string) []fileItem {
		var out []fileItem
		for _, n := range names {
			out = append(out, fileItem{name: n})
		}
		return out
	}
	build := func() filesModel {
		m := sampleFilesModel(120, 40)
		m.left = paneState{pathStyle: core.TargetPathPOSIX, root: "/srv", cwd: "/srv", listedCwd: "/srv",
			allItems: list("b", "d", "e", "f", "g"), selected: map[int]bool{0: true}}
		m.reapplyPane(0)
		m.left.index = 1 // d
		return press(t, m, "V", "down")
	}
	refresh := func(m filesModel, names ...string) filesModel {
		mm, _ := m.Update(paneLoadedMsg{side: 0, cwd: "/srv", req: "/srv", items: list(names...)})
		return mm.(filesModel)
	}
	m := build()
	if got := names(m); got != "b d e" {
		t.Fatalf("setup: selected %q", got)
	}
	m = refresh(m, "a", "b", "c", "d", "e", "f", "g")
	m = press(t, m, "down")
	if got := names(m); got != "b d e f" {
		t.Errorf("after a refresh the range grew to %q, want %q", got, "b d e f")
	}

	// The anchor itself is gone: start over from the cursor.
	m = refresh(build(), "a", "b", "c", "e", "f", "g")
	m = press(t, m, "down")
	if got := names(m); got != "b e f" {
		t.Errorf("without its anchor the range became %q, want %q", got, "b e f")
	}

	// Filtering clears the selection, and with it the range.
	m = press(t, build(), "/", "f", "enter")
	if m.left.visual || len(m.left.selected) != 0 {
		t.Errorf("filtering kept a range: visual=%v selected=%v", m.left.visual, m.left.selected)
	}
}

// ---- opening ----

// FND-0629: a server whose record cannot be read is not an unknown server.
func TestUnreadableServerRecordIsNotAnUnknownServer(t *testing.T) {
	t.Parallel()
	bad := core.UnreadableServerRecord{Name: "db-01", File: "/cfg/servers/db-01.toml", Err: errors.New("toml: line 3: bad key")}
	err := validateServerArgs([]string{"db-01"}, nil, bad)
	if err == nil || strings.Contains(err.Error(), "unknown server") || !strings.Contains(err.Error(), "line 3") {
		t.Fatalf("err = %v, want the read error", err)
	}
	if err := validateServerArgs([]string{"web-01"}, nil, bad); err == nil || !strings.Contains(err.Error(), "unknown server") {
		t.Fatalf("err = %v", err)
	}
	if got := unreadableServersText([]core.UnreadableServerRecord{bad}); !strings.Contains(got, "db-01") || !strings.Contains(got, "line 3") {
		t.Fatalf("warning = %q", got)
	}

	app := newArchiveTestApp(t)
	dir := filepath.Join(app.ConfigDir, "servers")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "db-01.toml"), []byte("this is = = not toml"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RunFiles(t.Context(), app, "db-01"); err == nil || !strings.Contains(err.Error(), "db-01.toml is unreadable") {
		t.Fatalf("RunFiles = %v", err)
	}
}
