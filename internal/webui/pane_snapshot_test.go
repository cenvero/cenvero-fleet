// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"os/exec"
	"strings"
	"testing"
)

// appJSSection returns the text of app.js from the start marker up to (not
// including) the end marker, failing the test when either is missing.
func appJSSection(t *testing.T, src, startMarker, endMarker string) string {
	t.Helper()
	start := strings.Index(src, startMarker)
	if start < 0 {
		t.Fatalf("app.js: marker %q not found", startMarker)
	}
	end := strings.Index(src[start:], endMarker)
	if end <= 0 {
		t.Fatalf("app.js: marker %q not found after %q", endMarker, startMarker)
	}
	return src[start : start+end]
}

// appJSFunction returns one top-level function of app.js, from its declaration
// to its closing brace at column 0.
func appJSFunction(t *testing.T, src, name string) string {
	t.Helper()
	for _, decl := range []string{"\nasync function " + name + "(", "\nfunction " + name + "("} {
		start := strings.Index(src, decl)
		if start < 0 {
			continue
		}
		end := strings.Index(src[start:], "\n}\n")
		if end < 0 {
			t.Fatalf("app.js: no end for function %s", name)
		}
		return src[start+1 : start+end+3]
	}
	t.Fatalf("app.js: function %s not found", name)
	return ""
}

// TestAppJSActionsStayOnTheirPane runs the file manager's multi-step actions
// in node with the pane moving to another folder and source while a request
// is in flight (or before an Undo/Retry is clicked). Every request must still
// target the server and folder the action started in.
func TestAppJSActionsStayOnTheirPane(t *testing.T) {
	t.Parallel()
	source, err := assets.ReadFile("assets/app.js")
	if err != nil {
		t.Fatalf("read app.js: %v", err)
	}
	src := string(source)
	helpers := appJSSection(t, src, "function normalizePathStyle", "// isArchiveFile reports")
	actions := appJSSection(t, src,
		"// ----------------------------------------------------------------- item actions",
		"// ----------------------------------------------------------------- clipboard (between panes)")
	openPreview := appJSFunction(t, src, "openPreview")

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable; cannot run the app.js pane snapshot scenarios")
	}

	stubs := `
const failures = [];
function check(actual, expected, label) {
  if (JSON.stringify(actual) !== JSON.stringify(expected)) {
    failures.push(label + ": got " + JSON.stringify(actual) + ", want " + JSON.stringify(expected));
  }
}
const tick = () => new Promise((r) => setTimeout(r, 0));

let calls = [];
let responses = {};
let onRequest = null;
async function postJSON(url, body) {
  calls.push({ url, body: Object.assign({}, body) });
  await Promise.resolve();
  // The pane moves while this request is in flight.
  const hook = onRequest;
  onRequest = null;
  if (hook) hook();
  return responses[url] || {};
}
async function getJSON() { return {}; }

let toasts = [];
function toast(msg, kind, opts) { toasts.push({ msg, kind, opts: opts || {} }); return () => {}; }
function lastAction() { const t = toasts[toasts.length - 1]; return t && t.opts.action; }

let loads = [];
function loadListing(p) { loads.push(p.server + ":" + p.path); return Promise.resolve(); }
let refreshed = [];
function refreshPanesAt(server, dir) { refreshed.push(server + ":" + dir); }
function vis() { return { index: new Map(), items: [] }; }
function selectOnly() {}
function selectionChanged() {}
function selectedItems(p) { return p.selected.slice(); }
function friendlyError(e) { return String(e && e.message || e); }
function plural(n, w) { return n + " " + w + (n === 1 ? "" : "s"); }
function humanSize(n) { return String(n); }
function locationLabel(server, path) { return (server || "Local") + ":" + path; }
function callout() { return {}; }
async function confirmDialog() { return true; }
let promptAnswer = null;
async function promptDialog() { return promptAnswer; }

let transfers = [];
function newTransfer(o) { const t = Object.assign({ retry: null }, o); transfers.push(t); return t; }
function enqueue() {}
function startDownload() {}
function renderTransfer() {}
function finishTransfer() {}
function bindHub() {}
function openTransfers() {}

function fakeEl() {
  return {
    kids: [], textContent: "", title: "", hidden: true,
    classList: { toggle() {}, add() {}, remove() {} },
    append(...k) { this.kids.push(...k); },
    replaceChildren(...k) { this.kids = k; },
    setAttribute() {}, focus() {},
  };
}
const els = new Map();
function $(sel) { if (!els.has(sel)) els.set(sel, fakeEl()); return els.get(sel); }
function h(tag, props, ...kids) { return { tag, props: props || {}, kids: kids.flat() }; }
function icon(name) { return { tag: "icon", name }; }
function setIcon() {}
function iconNameFor() { return "file"; }
function closeTransfers() {}
function kindLabel() { return "Archive"; }
function kindOf() { return "archive"; }
function fmtDateFull() { return ""; }
function modeString() { return ""; }
function extOf() { return "gz"; }
function isTextFile() { return false; }
function navigate() {}
function openEditor() {}
const IMAGE_PREVIEW_EXTS = new Set();
const preview = { open: false, p: null, item: null, seq: 0 };
const state = { panes: [] };

function newPane(path, selected) {
  return {
    server: "srv-a", path, pathStyle: "posix", caseInsensitive: false,
    selected: selected || [], sel: new Set((selected || []).map((it) => it.name)),
    items: [], byName: new Map(),
  };
}
// moveAway is what navigate() and applyPaneSource() do to a pane: the
// server, folder and path style all change at once, and the old selection
// is replaced by whatever the operator selects next.
function moveAway(p) {
  p.server = "srv-b";
  p.path = "D:\\other";
  p.pathStyle = "windows";
  p.caseInsensitive = true;
  p.sel = new Set(["keep"]);
}
function reset() { calls = []; toasts = []; loads = []; refreshed = []; transfers = []; responses = {}; onRequest = null; }
`

	scenarios := `
async function main() {
  // FND-0310: multi-item delete.
  reset();
  let p = newPane("/srv/app-a", [{ name: "build", is_dir: true }, { name: "tmp", is_dir: true }]);
  onRequest = () => moveAway(p);
  await actDelete(p);
  check(calls.map((c) => [c.url, c.body.server, c.body.path, c.body.recursive]),
    [["/api/rm", "srv-a", "/srv/app-a/build", "true"], ["/api/rm", "srv-a", "/srv/app-a/tmp", "true"]],
    "multi-delete requests");
  check(Array.from(p.sel), ["keep"], "multi-delete keeps the selection made in the new folder");
  check(loads, [], "multi-delete does not reload the folder the pane moved to");
  check(refreshed.includes("srv-a:/srv/app-a"), true, "multi-delete refreshes the folder it deleted from");

  // A pane that stays put is still reloaded and its selection cleared.
  reset();
  p = newPane("/srv/app-a", [{ name: "old.log" }]);
  await actDelete(p);
  check(calls.map((c) => [c.body.server, c.body.path]), [["srv-a", "/srv/app-a/old.log"]], "single delete request");
  check(Array.from(p.sel), [], "delete clears the selection of a pane that stayed");
  check(loads, ["srv-a:/srv/app-a"], "delete reloads a pane that stayed");

  // FND-0311: same-source move (drag-drop) and its Undo.
  reset();
  p = newPane("/srv/src");
  onRequest = () => moveAway(p);
  await moveWithinSource(p, [{ name: "A" }, { name: "B" }], "/srv/dst");
  check(calls.map((c) => [c.url, c.body.server, c.body.from, c.body.to]),
    [["/api/mv", "srv-a", "/srv/src/A", "/srv/dst/A"], ["/api/mv", "srv-a", "/srv/src/B", "/srv/dst/B"]],
    "move-within-source requests");
  check(Array.from(p.sel), ["keep"], "move-within-source keeps the selection made in the new folder");
  let undo = lastAction();
  check(Boolean(undo), true, "move-within-source offers Undo");
  calls = [];
  if (undo) await undo.run();
  check(calls.map((c) => [c.url, c.body.server, c.body.from, c.body.to]),
    [["/api/mv", "srv-a", "/srv/dst/A", "/srv/src/A"], ["/api/mv", "srv-a", "/srv/dst/B", "/srv/src/B"]],
    "move-within-source Undo requests");

  // FND-0311 via the Move dialog: runTransfer hands a same-source move over.
  reset();
  p = newPane("/srv/src");
  onRequest = () => moveAway(p);
  await runTransfer(p, [{ name: "A" }, { name: "B" }], p, "/srv/dst", "move");
  check(calls.map((c) => [c.url, c.body.server, c.body.from]),
    [["/api/mv", "srv-a", "/srv/src/A"], ["/api/mv", "srv-a", "/srv/src/B"]],
    "Move dialog same-source requests");

  // Same root cause: Retry of a cross-source copy re-reads both panes.
  reset();
  p = newPane("/srv/app-a");
  const q = newPane("/dst");
  q.server = "srv-c";
  responses["/api/copy"] = { id: "hub1" };
  await runTransfer(p, [{ name: "x.txt", size: 3 }], q, "/dst", "copy");
  await tick();
  moveAway(p);
  moveAway(q);
  calls = [];
  check(transfers.length, 1, "copy creates one transfer");
  if (transfers[0] && transfers[0].retry) transfers[0].retry();
  await tick();
  check(calls.map((c) => [c.url, c.body.srcServer, c.body.srcPath, c.body.dstServer, c.body.dstPath]),
    [["/api/copy", "srv-a", "/srv/app-a/x.txt", "srv-c", "/dst/x.txt"]],
    "copy Retry request");

  // FND-0279: New folder's Undo.
  reset();
  p = newPane("/srv/app-a");
  promptAnswer = "new";
  onRequest = () => moveAway(p);
  await promptMkdir(p);
  check(calls.map((c) => [c.url, c.body.server, c.body.dir, c.body.name]),
    [["/api/mkdir", "srv-a", "/srv/app-a", "new"]], "mkdir request");
  check(loads, [], "mkdir does not reload the folder the pane moved to");
  undo = lastAction();
  check(Boolean(undo), true, "mkdir offers Undo");
  calls = [];
  if (undo) await undo.run();
  check(calls.map((c) => [c.url, c.body.server, c.body.path, c.body.recursive]),
    [["/api/rm", "srv-a", "/srv/app-a/new", "false"]], "mkdir Undo request");

  // FND-0316: Duplicate's Undo.
  reset();
  p = newPane("/srv/app-a");
  responses["/api/duplicate"] = { path: "/srv/app-a/site copy" };
  onRequest = () => moveAway(p);
  await actDuplicate(p, { name: "site", is_dir: true });
  check(calls.map((c) => [c.url, c.body.server, c.body.path]),
    [["/api/duplicate", "srv-a", "/srv/app-a/site"]], "duplicate request");
  check(loads, [], "duplicate does not reload the folder the pane moved to");
  undo = lastAction();
  check(Boolean(undo), true, "duplicate offers Undo");
  calls = [];
  if (undo) await undo.run();
  check(calls.map((c) => [c.url, c.body.server, c.body.path, c.body.recursive]),
    [["/api/rm", "srv-a", "/srv/app-a/site copy", "true"]], "duplicate Undo request");

  // FND-0280: download Retry.
  reset();
  p = newPane("/srv/app-a");
  downloadItems(p, [{ name: "f.txt", size: 3 }]);
  moveAway(p);
  check(transfers.length, 1, "download creates one transfer");
  if (transfers[0] && transfers[0].retry) transfers[0].retry();
  check(transfers.map((t) => [t.srcServer, t.srcPath]),
    [["srv-a", "/srv/app-a/f.txt"], ["srv-a", "/srv/app-a/f.txt"]], "download Retry source");
  if (transfers[1] && transfers[1].retry) transfers[1].retry();
  check(transfers.length === 3 && [transfers[2].srcServer, transfers[2].srcPath],
    ["srv-a", "/srv/app-a/f.txt"], "second download Retry source");

  // FND-0280: the preview panel's Download button.
  reset();
  p = newPane("/srv/app-a");
  openPreview(p, { name: "f.tar.gz", size: 10 });
  moveAway(p);
  const btn = $("#preview-actions").kids.find((b) => b.kids && b.kids.includes("Download"));
  check(Boolean(btn), true, "preview has a Download button");
  if (btn) btn.props.onclick();
  check(transfers.map((t) => [t.srcServer, t.srcPath]),
    [["srv-a", "/srv/app-a/f.tar.gz"]], "preview Download source");

  if (failures.length) throw new Error(failures.length + " scenario check(s) failed:\n" + failures.join("\n"));
}
main().catch((e) => { console.error(String(e && e.message || e)); process.exit(1); });
`
	script := stubs + helpers + "\n" + actions + "\n" + openPreview + "\n" + scenarios
	// On standard input: a command line may hold 32 KB on Windows.
	cmd := exec.Command(node, "-") // #nosec G204 -- node path is resolved locally and script is built from the repository's embedded static asset
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("app.js pane snapshot scenarios failed: %v\n%s", err, output)
	}
}
