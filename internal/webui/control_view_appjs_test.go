// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// runAppJSScenario runs script in node, after the given app.js sources.
func runAppJSScenario(t *testing.T, label string, parts ...string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable; cannot run the app.js scenarios")
	}
	script := strings.Join(parts, "\n")
	// On standard input: a command line may hold 32 KB on Windows.
	cmd := exec.Command(node, "-") // #nosec G204 -- node path is resolved locally and script is built from the repository's embedded static asset
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", label, err, output)
	}
}

func appJSSource(t *testing.T) string {
	t.Helper()
	source, err := assets.ReadFile("assets/app.js")
	if err != nil {
		t.Fatalf("read app.js: %v", err)
	}
	return string(source)
}

// appJSConst returns the line declaring a top-level const.
func appJSConst(t *testing.T, src, name string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^const ` + regexp.QuoteMeta(name) + ` = .*;$`).FindString(src)
	if m == "" {
		t.Fatalf("app.js: const %s not found", name)
	}
	return m
}

const appJSCheckHelpers = `
const failures = [];
function check(actual, expected, label) {
  if (JSON.stringify(actual) !== JSON.stringify(expected)) {
    failures.push(label + ": got " + JSON.stringify(actual) + ", want " + JSON.stringify(expected));
  }
}
function done() {
  if (failures.length) { console.error(failures.join("\n")); process.exit(1); }
}
`

// FND-0301: streamed Control output is kept and drawn within the same bounds
// the server keeps (4 MiB / 20000 chunks), however long the run streams.
func TestAppJSControlOutputStaysBounded(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	stubs := `
const ctl = { streams: new Map(), out: new Map(), active: "r1", runs: [{ id: "r1", state: "running" }] };
let es = null, appended = 0, redrawn = 0;
class EventSource { constructor() { es = this; this.l = {}; } addEventListener(n, f) { this.l[n] = f; } close() {} }
async function ticketURL(p) { return p; }
function appendTerm() { appended++; }
function renderTerm() { redrawn++; appended = 0; }
function renderRunHeader() {}
function upsertRun() {}
function renderTermFormatted() {}
function onRunFinished() {}
function fetchRun() {}
`
	scenario := `
(async () => {
streamRun("r1");
await new Promise((r) => setImmediate(r));
const text = "x".repeat(1000);
for (let seq = 1; seq <= 30000; seq++) es.l.chunk({ data: JSON.stringify({ seq, text, stream: "out" }) });
const o = ctl.out.get("r1");
const bytes = o.chunks.reduce((n, c) => n + c.text.length, 0);
check(o.chunks.length <= 20000, true, "chunks kept (" + o.chunks.length + ") within 20000");
check(bytes <= (4 << 20), true, "bytes kept (" + bytes + ") within 4 MiB");
check(o.chunks[o.chunks.length - 1].seq, 30000, "the newest chunk is kept");
check(o.truncated === true, true, "dropping output is flagged");
check(redrawn > 0, true, "the output was redrawn from what is kept");
check(appended <= 20000, true, "nodes appended since the last redraw (" + appended + ") stay bounded");
done();
})().catch((e) => { console.error(e); process.exit(1); });
`
	runAppJSScenario(t, "control output bound",
		appJSCheckHelpers, stubs,
		appJSConst(t, src, "RUN_KEEP_BYTES"), appJSConst(t, src, "RUN_KEEP_CHUNKS"),
		appJSFunction(t, src, "keepRunChunk"), appJSFunction(t, src, "streamRun"), appJSFunction(t, src, "openRunStream"), scenario)
}

// FND-0313: a late failure of an earlier open must not close the editor that
// now shows another file (and drop its unsaved edits); and the editor keeps
// the folder it opened the file in when the pane moves.
func TestAppJSEditorIgnoresStaleOpens(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	stubs := `
const els = {};
function $(sel) { return els[sel] || (els[sel] = { textContent: "", title: "", value: "", disabled: false, hidden: true, focus() {}, setSelectionRange() {} }); }
const document = { activeElement: null };
const pending = [];
function getJSON(path, q) { return new Promise((res, rej) => pending.push({ q, res, rej })); }
const toasts = [];
function toast(msg) { toasts.push(msg); }
function highlightEditor() {}
function langLabel() { return "Text"; }
function langFor() { return "text"; }
function closeMenu() {}
function syncEditorView() {}
function humanSize(n) { return n + " B"; }
function friendlyError(e) { return String(e && e.message || e); }
function locationLabel(server, path) { return server + ":" + path; }
function paneAt(p) { return Object.freeze({ server: p.server, path: p.path, pathStyle: p.pathStyle }); }
function fullPath(p, item) { return p.path + "/" + item.name; }
`
	scenario := `
(async () => {
  const p = { server: "srv", path: "/etc", pathStyle: "posix" };
  const A = { name: "a.conf" }, B = { name: "b.conf" };
  const openA = openEditor(p, A);
  closeEditor(); // Esc while A loads (nothing dirty yet)
  const openB = openEditor(p, B);
  pending[1].res({ content: "bee", sha256: "h", size: 3 });
  await openB;
  setDirty(true); // the operator edits B
  p.path = "/tmp"; // and the pane moves on
  pending[0].rej(new Error("i/o timeout"));
  await openA;
  check(editor.open, true, "the editor showing B stays open");
  check(editor.item === B, true, "it still shows B");
  check(editor.dirty, true, "B's unsaved edits are kept");
  check($("#ed-input").value, "bee", "B's text is kept");
  check(editor.full, "/etc/b.conf", "the editor keeps the folder B was opened in");

  // A late success for an earlier open does not replace the file shown.
  closeEditor();
  const openC = openEditor(p, { name: "c.conf" });
  const openD = openEditor(p, { name: "d.conf" });
  pending[3].res({ content: "dee", sha256: "h", size: 3 });
  await openD;
  pending[2].res({ content: "cee", sha256: "h", size: 3 });
  await openC;
  check($("#ed-input").value, "dee", "a late answer for an earlier file is ignored");
  done();
})().catch((e) => { console.error(e); process.exit(1); });
`
	editorState := appJSSection(t, src, "const editor = {", "async function openEditor")
	runAppJSScenario(t, "editor stale opens",
		appJSCheckHelpers, stubs, editorState,
		appJSFunction(t, src, "openEditor"), appJSFunction(t, src, "closeEditor"), appJSFunction(t, src, "setDirty"), scenario)
}

// FND-0312: what an upload would replace is asked of the server at drop time,
// hidden files included and case-folded on a case-insensitive server, not
// read from the pane's listing (which may hide dotfiles or still be loading).
func TestAppJSUploadAsksTheServerWhatItReplaces(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	stubs := `
let listing = null, listed = [];
async function getJSON(path, q) { listed.push([path, q.server, q.path, q.hidden]); if (!listing) throw new Error("unreachable"); return listing; }
let choice = null, dialogs = [];
async function dialog(opts) { dialogs.push(opts.title); return choice; }
function batchNamespaceError() { return ""; }
function h() { return null; }
function itemList(x) { return x; }
function callout() { return null; }
function plural(n, w) { return n + " " + w + (n === 1 ? "" : "s"); }
function locationLabel(s, p) { return s + ":" + p; }
function friendlyError(e) { return String(e && e.message || e); }
const toasts = [];
function toast(msg, kind) { toasts.push([kind, msg]); }
function openTransfers() {}
let queued = [];
function queueUpload(dest, f) { queued.push([dest.server, dest.dir, f.name]); }
`
	scenario := `
(async () => {
  // The pane's listing knows nothing (hidden files off, or still loading).
  const p = { server: "win", path: "C:\\site", pathStyle: "windows", caseInsensitive: false, byName: new Map() };
  const files = [{ name: ".env" }, { name: "Readme.md" }, { name: "new.txt" }];
  listing = { entries: [{ name: ".env" }, { name: "README.md" }], case_insensitive: true };
  choice = "skip";
  await uploadFiles(p, files);
  check(listed, [["/api/list", "win", "C:\\site", "1"]], "the server is asked, hidden files included");
  check(dialogs, ["Replace 2 files?"], "the dotfile and the case variant are confirmed");
  check(queued, [["win", "C:\\site", "new.txt"]], "Skip existing uploads only the new file");

  // Unable to check: nothing is uploaded.
  listing = null; queued = []; dialogs = [];
  await uploadFiles(p, files);
  check(queued, [], "nothing is uploaded when the check fails");
  check(toasts.some(([kind]) => kind === "error"), true, "the failure is reported");

  // Case-sensitive server: a case variant is a different file.
  listing = { entries: [{ name: "README.md" }], case_insensitive: false };
  queued = []; dialogs = [];
  await uploadFiles(p, [{ name: "Readme.md" }]);
  check(dialogs, [], "no prompt for a different name on a case-sensitive server");
  check(queued, [["win", "C:\\site", "Readme.md"]], "the case variant uploads");
  done();
})().catch((e) => { console.error(e); process.exit(1); });
`
	runAppJSScenario(t, "upload replace check",
		appJSCheckHelpers, stubs,
		appJSFunction(t, src, "existingNames"), appJSFunction(t, src, "uploadFiles"), scenario)
}

// FND-0302: when an add fails, the wizard offers to remove the server only
// when this add made the record: it was not there just before (and that is
// known), it is there now, and the add did not fail because the name was
// taken.
func TestAppJSAddServerOffersRemoveOnlyForItsOwnRecord(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	scenario := `
const none = new Set(), taken = new Set(["web-01"]);
check(wizardCreatedServer(none, "web-01", true, "agent install failed"), true, "a record this add made");
check(wizardCreatedServer(taken, "web-01", true, "agent install failed"), false, "a record that was there before");
check(wizardCreatedServer(null, "web-01", true, "agent install failed"), false, "unknown whether it was there before");
check(wizardCreatedServer(none, "web-01", true, "Error: server \"web-01\" already exists at 10.0.0.5:2222"), false, "the add failed on the name");
check(wizardCreatedServer(none, "web-01", false, ""), false, "no record now");
done();
`
	runAppJSScenario(t, "add server failure", appJSCheckHelpers, appJSFunction(t, src, "wizardCreatedServer"), scenario)

	wizard := appJSFunction(t, src, "renderAddServer")
	before := strings.Index(wizard, "await serverNamesNow()")
	run := strings.Index(wizard, "runInline(spec, req")
	if before < 0 || run < 0 || before > run {
		t.Fatal("the wizard must ask which servers exist before it runs server add")
	}
	if !strings.Contains(wizard, "wizardCreatedServer(before, w.name") {
		t.Fatal("the wizard must decide whether to offer removal with wizardCreatedServer")
	}
}

// A reading is amber from the warning of its alerts on, and red from what is
// critical, for each metric by its own limits.
func TestAppJSMetersFollowTheLimitsOfAlerts(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	stubs := `
const ov = { data: { alert_limits: { cpu: { warning: 40, critical: 60 }, disk: { warning: 95, critical: 98 } } } };
const NO_READING = "", SVGNS = "";
const drawn = [];
function h(tag, attrs) { if (attrs && attrs.class) drawn.push(attrs.class); return { style: {} }; }
const document = { createElementNS() { return { setAttribute(k, v) { if (k === "class") drawn.push(v); }, append() {} }; } };
const has = (name) => drawn.splice(0).map((c) => c.trim()).includes(name);
`
	scenario := `
check([39.9, 40, 59.9, 60].map((v) => metricClass(v, "cpu")), ["", "warn", "warn", "crit"], "the processor");
check([90, 95, 98].map((v) => metricClass(v, "disk")), ["", "warn", "crit"], "the disk");
check([metricClass(99, "memory"), metricClass(null, "cpu"), metricClass(undefined, "cpu")], ["", "", ""], "nothing known");
meter("a", "cpu", 61); check(has("bar-fill crit"), true, "a bar");
meter("a", "disk", 61); check(has("bar-fill"), true, "a bar below its limits");
ring("a", "cpu", 41); check(has("ring-fill warn"), true, "a ring");
ov.data = null;
check(metricClass(99, "cpu"), "", "before anything is loaded");
done();
`
	runAppJSScenario(t, "meters", appJSCheckHelpers, stubs, appJSFunction(t, src, "metricClass"), appJSFunction(t, src, "meter"), appJSFunction(t, src, "ring"), scenario)
	for _, use := range regexp.MustCompile(`\b(?:meter|ring)\((?:s\.name \+ )?"[^)]*`).FindAllString(src, -1) {
		if !regexp.MustCompile(`"(cpu|memory|disk)"`).MatchString(use) {
			t.Errorf("no limits for %s", use)
		}
	}
}
