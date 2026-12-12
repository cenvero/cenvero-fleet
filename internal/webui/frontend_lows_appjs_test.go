// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"context"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

// FND-0281: fetch and XHR send the token in a header only; the URL carries
// it just for the loads that cannot send a header.
func TestAppJSTokenStaysOutOfFetchURLs(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	stubs := `
const location = { origin: "http://127.0.0.1:7777" };
const TOKEN = "secret-token";
`
	scenario := `
const plain = api("/api/list", { server: "web1", path: "/etc", empty: "" });
check(plain.searchParams.has("t"), false, "a fetch URL carries no token");
check(plain.searchParams.get("server"), "web1", "parameters are kept");
check(plain.searchParams.has("empty"), false, "empty parameters are left out");
const stream = api("/api/runs/stream", { id: "r1" }, { token: true });
check(stream.searchParams.get("t"), "secret-token", "a header-less load carries the token");
check(stream.searchParams.get("id"), "r1", "and its parameters");
done();
`
	runAppJSScenario(t, "token in URLs", appJSCheckHelpers, stubs, appJSFunction(t, src, "api"), scenario)

	// Every header-less load asks for the token; nothing else does.
	tokenLoads := regexp.MustCompile(`new EventSource\(api\([^\n]*\{ token: true \}\)|img\.src = api\([^\n]*\{ token: true \}\)|href: api\("/api/download"[^\n]*\{ token: true \}\)`)
	for _, pattern := range []string{`new EventSource(`, `img.src = api(`, `href: api("/api/download"`} {
		for _, line := range strings.Split(src, "\n") {
			if strings.Contains(line, pattern) && !tokenLoads.MatchString(line) {
				t.Errorf("header-less load without { token: true }: %s", strings.TrimSpace(line))
			}
		}
	}
	if got, want := strings.Count(src, "{ token: true })"), 5; got != want {
		t.Errorf("{ token: true } used %d times, want %d (three streams, the download link, the image preview)", got, want)
	}
}

// FND-0282: a browser that refuses site storage throws on sessionStorage;
// the page must still start with the token it was given.
func TestAppJSTokenSurvivesRefusedStorage(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	section := appJSSection(t, src, "// The per-process token reaches the page", "// sessionEnded runs on")
	for _, tc := range []struct {
		name, search, launchToken, want string
	}{
		{"launch code", "?c=abc", "launch-tok", "launch-tok"},
		{"copied link", "?t=link-tok", "__FLEET_LAUNCH_TOKEN__", "link-tok"},
		{"refresh", "", "__FLEET_LAUNCH_TOKEN__", ""},
	} {
		stubs := `
Object.defineProperty(globalThis, "sessionStorage", { get() { throw new Error("SecurityError: storage is blocked"); } });
const metas = { "fleet-launch-token": ` + jsString(tc.launchToken) + `, "fleet-launch-state": "ok" };
const document = { querySelector(sel) { const m = /name="([^"]+)"/.exec(sel); const v = m && metas[m[1]]; return v === undefined ? null : { getAttribute() { return v; } }; } };
const location = { search: ` + jsString(tc.search) + `, pathname: "/", hash: "" };
const window = { history: { replaceState() {} } };
`
		scenario := `
check(TOKEN, ` + jsString(tc.want) + `, "the token");
done();
`
		runAppJSScenario(t, "refused storage: "+tc.name, appJSCheckHelpers, stubs, section, scenario)
	}
}

func jsString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// FND-0283: friendlyError matches the error's own words, not a path or a
// name that happens to contain them.
func TestAppJSFriendlyErrorIgnoresPaths(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	section := appJSSection(t, src, "async function postForm", "// ----------------------------------------------------------------- utilities")
	scenario := `
const fe = (m) => friendlyError(new Error(m), "web1");
const unreachable = "web1 is not reachable right now.";
// The real reason is kept.
check(fe("mkdir /home/geoff/x: file exists"), "mkdir /home/geoff/x: file exists", "eof inside a path");
check(fe("remove /srv/timeout/cache: directory not empty"), "remove /srv/timeout/cache: directory not empty", "timeout as a folder name");
check(fe("rename \"thereof.txt\": file exists"), "rename \"thereof.txt\": file exists", "eof inside a quoted name");
check(fe("write C:\\Users\\geoff\\notes.txt: disk full"), "write C:\\Users\\geoff\\notes.txt: disk full", "a Windows path");
check(fe("open /data/not found/x: invalid argument"), "open /data/not found/x: invalid argument", "a path with a space is not 'not found'");
// Real conditions are still recognised.
check(fe("dial tcp 10.0.0.5:2222: i/o timeout"), unreachable, "i/o timeout");
check(fe("ssh: handshake failed: EOF"), unreachable, "EOF");
check(fe("read tcp 127.0.0.1:5->10.0.0.5:22: unexpected EOF"), unreachable, "unexpected EOF");
check(fe("dial tcp 10.0.0.5:2222: connect: connection refused"), unreachable, "refused");
check(fe("dial tcp: connect: no route to host"), unreachable, "no route");
check(fe("edge-01 is unreachable"), unreachable, "unreachable");
check(fe("timed out opening ssh channel"), unreachable, "timed out");
check(fe("open /etc/shadow: permission denied"), "Permission denied.", "permission denied");
check(fe("stat /tmp/x: no such file or directory"), "It no longer exists — it may have been moved or deleted.", "no such file");
check(fe("access to /root is not permitted"), "The agent on web1 doesn't allow access to that location.", "agent policy");
check(fe("can't write there: path is outside the agent's allowed file roots"), "That location is outside web1's allowed file roots.", "apostrophes are not quotes");
check(fe("Failed to fetch"), "Lost the connection to the Fleet console. Is ` + "`fleet console`" + ` still running?", "console gone");
done();
`
	runAppJSScenario(t, "friendly errors", appJSCheckHelpers, section, scenario)
}

func buildArgvScenario(t *testing.T) string {
	t.Helper()
	src := appJSSource(t)
	stubs := `
function humanArg(a) { return a.name; }
function humanFlag(n) { return "--" + n; }
function fieldError(message) { return new Error(message); }
`
	return strings.Join([]string{
		stubs,
		appJSConst(t, src, "ctlKey"),
		appJSSection(t, src, "const STDIN_FOR_PASSWORD", "\n"),
		appJSFunction(t, src, "shellSplit"),
		appJSFunction(t, src, "buildArgv"),
	}, "\n")
}

// FND-0304: a positional that starts with "-" always comes after a "--",
// also when the Extra arguments bring their own.
func TestAppJSBuildArgvKeepsDashPositionalsAfterDash(t *testing.T) {
	t.Parallel()
	scenario := `
const spec = { path: ["exec"], flags: [] };
const form = (cmd, extra, flags = []) => ({
  args: [{ spec: { name: "server", required: true }, input: { value: "web1" } }, { spec: { name: "command", variadic: true }, input: { value: cmd } }],
  flags, extra: { value: extra },
});
const timeout = { spec: { name: "timeout", type: "string", default: "" }, input: { value: "5s" } };
check(buildArgv(spec, form("ls -la", "")).args, ["--", "web1", "ls", "-la"], "a dash positional goes after --");
check(buildArgv(spec, form("ls -la", "-- x")).args, ["--", "web1", "ls", "-la", "x"], "extra's own -- keeps the positional after it");
check(buildArgv(spec, form("ls -la", "--verbose -- x", [timeout])).args, ["--timeout=5s", "--verbose", "--", "web1", "ls", "-la", "x"], "extra flags stay before --");
check(buildArgv(spec, form("uptime", "-- x")).args, ["web1", "uptime", "--", "x"], "no dash positional: as typed");
check(buildArgv(spec, form("uptime", "", [timeout])).args, ["web1", "uptime", "--timeout=5s"], "no dash positional, no extra");
done();
`
	runAppJSScenario(t, "buildArgv dash", appJSCheckHelpers, buildArgvScenario(t), scenario)
}

// FND-0304: the add-server wizard passes the address as an argument, so one
// that starts with "-" is refused before it can be read as a flag.
func TestAppJSWizardRefusesDashAddress(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	scenario := `
check(wizardAddressError("-oProxyCommand=x") !== "", true, "an address starting with - is refused");
check(wizardAddressError("--mode=reverse") !== "", true, "a flag-like address is refused");
check(wizardAddressError("10.0.0.5"), "", "an IP address is fine");
check(wizardAddressError("web-01.example.com"), "", "a host name with hyphens is fine");
check(wizardAddressError("") !== "", true, "an empty address is refused");
check(wizardAddressError("a b") !== "", true, "spaces are refused");
done();
`
	runAppJSScenario(t, "wizard address", appJSCheckHelpers, appJSFunction(t, src, "wizardAddressError"), scenario)
	if !strings.Contains(appJSFunction(t, src, "renderAddServer"), "wizardAddressError(w.address)") {
		t.Fatal("the wizard must check the address with wizardAddressError")
	}
}

// FND-0309: what stripAnsi returns can't start an escape sequence, even when
// removing one sequence joins an ESC to the text after it.
func TestAppJSStripAnsiLeavesNoEscape(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	scenario := `
const cases = [
  "\x1b\x1b[m]52;c;Y3VybCBldmlsLmV4YW1wbGU=\x07",
  "\x1b\x1b[m]8;;https://evil.example\x1b\x1b[m\\click\x1b\x1b[m]8;;\x1b\x1b[m\\",
  "\x1b\x1b\x1b[m[m]0;title\x07",
  "\x1b]52;c;unterminated",
  "\x9b2J\x9d52;c;eA==\x07",
];
for (const c of cases) {
  const out = stripAnsi(c);
  check(/[\x1b\x9b\x9d]/.test(out), false, "no escape left in " + JSON.stringify(c) + " -> " + JSON.stringify(out));
}
check(stripAnsi("\x1b[1;31mred\x1b[0m and \x1b]0;title\x07plain\r\n"), "red and plain\r\n", "ordinary colour and title sequences are removed");
const t0 = Date.now();
stripAnsi("\x1b".repeat(1 << 20) + "[m".repeat(1 << 20));
check(Date.now() - t0 < 3000, true, "nested ESCs are stripped in one pass");
done();
`
	runAppJSScenario(t, "stripAnsi", appJSCheckHelpers,
		appJSConst(t, src, "ANSI_RE"), appJSConst(t, src, "stripAnsi"), scenario)
}

// FND-0307 / FND-0314: one save at a time; text typed during a save stays
// unsaved; a save that finishes after another file was opened leaves that
// file's state alone; nothing is saved while the file is still loading.
func TestAppJSEditorSaveOneAtATime(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	stubs := `
const els = {};
function $(sel) { return els[sel] || (els[sel] = { textContent: "", value: "", disabled: false, hidden: true, focus() {} }); }
const TOKEN = "tok";
function api(p, q) { return { p, q }; }
const posts = [];
function fetch(url, opts) { return new Promise((res, rej) => posts.push({ url, opts, res, rej })); }
async function errorFrom(r) { return new Error("HTTP " + r.status); }
const toasts = [];
function toast(msg, kind) { toasts.push([kind, msg]); }
function friendlyError(e) { return String(e && e.message || e); }
function refreshPanesAt() {}
async function confirmDialog() { return false; }
const ok = (sha) => ({ ok: true, status: 200, json: async () => ({ sha256: sha }) });
const settle = () => new Promise((r) => setImmediate(r));
`
	scenario := `
(async () => {
  const ta = $("#ed-input");
  Object.assign(editor, { open: true, seq: 1, at: { server: "web1", path: "/etc" }, full: "/etc/app.conf", item: { name: "app.conf" }, original: "v0", base: "B0" });
  ta.value = "v1";
  saveEditor();
  saveEditor(); // Ctrl+S again before the first returns
  await settle();
  check(posts.length, 1, "a second save while one is in flight sends nothing");

  ta.value = "v2"; // typed while the save is in flight
  setDirty(true);
  posts[0].res(ok("B1"));
  await settle(); await settle();
  check(editor.original, "v1", "what was saved is the new original");
  check(editor.base, "B1", "the next save carries the new base");
  check(editor.dirty, true, "text typed during the save is still unsaved");

  saveEditor();
  await settle();
  check(posts.length, 2, "the next save goes out once the first is done");
  check(posts[1].url.q.base, "B1", "with the new base");

  // Another file is opened while this save is in flight.
  Object.assign(editor, { seq: 2, full: "/etc/other.conf", item: { name: "other.conf" }, original: "o", base: "OTHER" });
  ta.value = "o";
  setDirty(false);
  posts[1].res(ok("B2"));
  await settle(); await settle();
  check(editor.base, "OTHER", "a late save result leaves the other file's base alone");
  check(editor.original, "o", "and its original text");

  // Nothing is saved while a file is still loading.
  ta.disabled = true;
  saveEditor();
  await settle();
  check(posts.length, 2, "no save while the file is loading");
  done();
})().catch((e) => { console.error(e); process.exit(1); });
`
	editorState := appJSSection(t, src, "const editor = {", "async function openEditor")
	runAppJSScenario(t, "editor save", appJSCheckHelpers, stubs, editorState,
		appJSFunction(t, src, "setDirty"), appJSFunction(t, src, "saveEditor"), scenario)
}

// FND-0303: a finished `server …` run refreshes the server list without
// rebuilding the panes, and a failed refresh changes nothing.
func TestAppJSServerRunKeepsPanes(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	stubs := `
const state = { local: { name: "" }, servers: [], panes: [], view: "control" };
let serversReply = null;
async function getJSON(path) { if (path !== "/api/servers") throw new Error("unexpected " + path); if (!serversReply) throw new Error("unreachable"); return serversReply; }
const calls = [];
function applyPaneSource(p, server, opts = {}) { calls.push(["source", p.uid, server]); p.server = server; p.history = []; p.path = opts.path || "/"; }
function populateServerSelect(p) { calls.push(["select", p.uid]); }
function loadListing(p, opts = {}) { calls.push(["load", p.uid, !!opts.keepScroll]); }
function saveLayout() { calls.push(["save"]); }
function updatePaneChrome() {}
function buildPanes() { calls.push(["build"]); }
function loadServers() { calls.push(["loadServers"]); return Promise.resolve(); }
function loadOverview() {}
function cmdLabel(p) { return p.join(" "); }
function toast() {}
function showControl() {}
const ctl = { quiet: new Set() };
const pane = (uid, server) => ({ uid, server, path: "/srv", history: ["/"], el: { filterInput: { value: "f" } } });
const settle = () => new Promise((r) => setImmediate(r));
`
	scenario := `
(async () => {
  const web1 = { name: "web1", reachable: true, os: "linux", path_style: "posix" };
  const web2 = { name: "web2", reachable: true, os: "linux", path_style: "posix" };
  state.servers = [web1, web2];
  const A = pane(1, ""), B = pane(2, "web1"), C = pane(3, "web2");
  state.panes = [A, B, C];

  // A read-only server page finishing: nothing changed, nothing reloads.
  serversReply = { local: state.local, servers: [{ ...web1 }, { ...web2 }] };
  onRunFinished({ id: "r1", path: ["server", "show"], state: "ok" });
  await settle(); await settle();
  check(calls.filter((c) => c[0] === "loadServers" || c[0] === "build"), [], "the panes are not rebuilt");
  check(calls.filter((c) => c[0] === "load" || c[0] === "source" || c[0] === "save"), [], "no pane reloads or moves");
  check(state.panes[1] === B && B.history.length === 1, true, "pane history is kept");

  // The list can't be read: nothing changes, the layout is not saved.
  calls.length = 0;
  serversReply = null;
  await refreshServers();
  check(state.servers.map((s) => s.name), ["web1", "web2"], "servers are kept when the list can't be read");
  check(calls, [], "no pane is touched and the layout is not saved");

  // web2 removed, web1 went offline.
  serversReply = { local: state.local, servers: [{ ...web1, reachable: false }] };
  await refreshServers();
  check(C.server, "", "the pane on the removed server moves to Local");
  check(calls.some((c) => c[0] === "load" && c[1] === 3), true, "and loads there");
  check(calls.some((c) => c[0] === "load" && c[1] === 2 && c[2]), true, "the pane on the server that went offline reloads in place");
  check(calls.some((c) => c[0] === "source" && c[1] === 2), false, "without losing its place");
  check(calls.some((c) => c[0] === "load" && c[1] === 1), false, "the Local pane is left alone");
  check(calls.filter((c) => c[0] === "save").length, 1, "the layout is saved once");
  check(state.panes.length === 3 && state.panes[0] === A && state.panes[1] === B && state.panes[2] === C, true, "the same panes are kept");
  done();
})().catch((e) => { console.error(e); process.exit(1); });
`
	runAppJSScenario(t, "server run keeps panes", appJSCheckHelpers, stubs,
		appJSFunction(t, src, "refreshServers"), appJSFunction(t, src, "onRunFinished"), scenario)
}

// FND-0303: when the server list can't be read at start-up, the panes fall
// back to Local, but the saved layout is not overwritten with them; the next
// successful refresh rebuilds from it.
func TestAppJSStartupServerFailureKeepsLayout(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	stubs := `
const state = { local: { name: "" }, servers: [], serversUnknown: false, panes: [], active: 0 };
const MAX_PANES = 6;
function debounce(fn) { return fn; }
const saved = { layout: { panes: [{ server: "web1", path: "/srv" }, { server: "", path: "/" }], active: 0 } };
const store = { get(k, d) { return k in saved ? saved[k] : d; }, set(k, v) { saved[k] = v; } };
let serversReply = null;
async function getJSON() { if (!serversReply) throw new Error("Failed to fetch"); return serversReply; }
function toast() {}
function friendlyError(e) { return String(e && e.message || e); }
let uid = 0;
function newPaneState(server) { return { uid: ++uid, server, path: "", view: "list", hidden: false, sort: { key: "name", dir: 1 } }; }
function applyPaneSource(p, server, opts = {}) { p.server = server; p.path = opts.path || "/"; }
function buildPanes() {}
async function loadListing() { saveLayout(); } // a good listing saves the layout
function setActivePane() {}
function activePane() { return state.panes[0]; }
`
	scenario := `
(async () => {
  const before = JSON.stringify(saved.layout);
  await loadServers();
  check(state.panes.map((p) => p.server), [""], "without a server list only the Local pane is shown");
  check(JSON.stringify(saved.layout), before, "the saved layout is kept");

  // The list can be read again: the saved layout comes back.
  serversReply = { local: state.local, servers: [{ name: "web1", reachable: true }] };
  await refreshServers();
  check(state.serversUnknown, false, "the server list is known again");
  check(state.panes.map((p) => [p.server, p.path]), [["web1", "/srv"], ["", "/"]], "the saved layout is restored");
  done();
})().catch((e) => { console.error(e); process.exit(1); });
`
	runAppJSScenario(t, "startup server failure", appJSCheckHelpers, stubs,
		appJSSection(t, src, "const saveLayout = debounce(", "function rememberPath"),
		appJSFunction(t, src, "loadServers"), appJSFunction(t, src, "refreshServers"), scenario)
}

const termInputStubs = `
const TOKEN = "tok";
function api(p, q) { return p + "?id=" + q.id; }
let failNext = null;
const bodies = [];
async function fetch(url, opts) {
  if (failNext === "network") { failNext = null; throw new TypeError("Failed to fetch"); }
  if (failNext) { const status = failNext; failNext = null; return { ok: false, status, text: async () => "boom" }; }
  bodies.push(opts.body);
  return { ok: true, status: 204 };
}
async function errorFrom(r) { return new Error("HTTP " + r.status); }
function friendlyError(e) { return String(e && e.message || e); }
const toasts = [];
function toast(msg, kind) { toasts.push([kind, msg]); }
let resume = null;
function h(tag, props) { if (props && props.onclick) resume = props.onclick; return { remove() {} }; }
const settle = async (t) => { for (let i = 0; i < 50 && t.sending; i++) await new Promise((r) => setImmediate(r)); };
const bytesOf = (b) => (typeof b === "string" ? new TextEncoder().encode(b) : b);
const sent = () => { const parts = bodies.map(bytesOf); const all = new Uint8Array(parts.reduce((n, p) => n + p.length, 0)); let at = 0; for (const p of parts) { all.set(p, at); at += p.length; } bodies.length = 0; return all; };
const newTerm = () => ({ id: "s1", server: "web1", state: "running", sendQ: [], sending: false, inputPaused: false, closed: false, host: { append() {} }, xt: { focus() {} } });
`

func termInputSources(t *testing.T) string {
	t.Helper()
	src := appJSSource(t)
	return strings.Join([]string{
		appJSFunction(t, src, "termInputBytes"), appJSFunction(t, src, "takeTermInput"),
		appJSFunction(t, src, "sendTerminalInput"), appJSFunction(t, src, "pauseTerminalInput"),
	}, "\n")
}

// FND-0306: binary input reaches the shell byte for byte, and a long paste
// is never cut inside a character.
func TestAppJSTerminalInputBytes(t *testing.T) {
	t.Parallel()
	scenario := `
(async () => {
  const t = newTerm();
  // An X10 mouse report for column 101, row 134: bytes 0x85 and 0xA6.
  sendTerminalInput(t, "\x1b[M \x85\xa6", { binary: true });
  await settle(t);
  check(Array.from(sent()), [0x1b, 0x5b, 0x4d, 0x20, 0x85, 0xa6], "binary input is sent as the same bytes");

  const paste = "a".repeat(16383) + "\u{1F600}" + "b".repeat(20000) + "é";
  sendTerminalInput(t, paste);
  await settle(t);
  const got = new TextDecoder().decode(sent());
  check(got === paste, true, "a long paste arrives intact (no U+FFFD at the cut)");
  done();
})().catch((e) => { console.error(e); process.exit(1); });
`
	runAppJSScenario(t, "terminal input bytes", appJSCheckHelpers, termInputStubs, termInputSources(t), scenario)
}

// FND-0305: a failed input request pauses typing and says so; nothing typed
// after it is sent until the operator resumes.
func TestAppJSTerminalInputPausesOnFailure(t *testing.T) {
	t.Parallel()
	scenario := `
(async () => {
  for (const failure of ["network", 500, 403]) {
    const t = newTerm();
    toasts.length = 0; bodies.length = 0; resume = null;
    failNext = failure;
    sendTerminalInput(t, "rm -rf /tmp/build");
    await settle(t);
    sendTerminalInput(t, "-old\r");
    await settle(t);
    check(bodies.length, 0, failure + ": nothing typed after the failure is sent");
    check(t.inputPaused, true, failure + ": typing is paused");
    check(toasts.some(([kind]) => kind === "error"), true, failure + ": the failure is reported");
    check(typeof resume, "function", failure + ": the operator can resume");
    resume();
    sendTerminalInput(t, "ls\r");
    await settle(t);
    check(new TextDecoder().decode(sent()), "ls\r", failure + ": typing works again after resuming");
  }
  done();
})().catch((e) => { console.error(e); process.exit(1); });
`
	runAppJSScenario(t, "terminal input failure", appJSCheckHelpers, termInputStubs, termInputSources(t), scenario)
}

const retryStubs = `
let sessionGone = false;
const timers = [];
globalThis.setTimeout = (fn, ms) => { timers.push({ fn, ms, cancelled: false }); return timers.length; };
globalThis.clearTimeout = (id) => { if (id && timers[id - 1]) timers[id - 1].cancelled = true; };
const streams = [];
class EventSource { constructor(url) { this.url = url; this.readyState = 0; this.l = {}; streams.push(this); } addEventListener(n, f) { this.l[n] = f; } close() { this.readyState = 2; } }
EventSource.CLOSED = 2;
function api(p) { return { toString: () => p }; }
const settle = async () => { for (let i = 0; i < 5; i++) await new Promise((r) => setImmediate(r)); };
const fire = () => { const t = timers[timers.length - 1]; if (t && !t.cancelled) { t.cancelled = true; t.fn(); } };
`

// FND-0308: terminal streams reconnect with a growing delay, and stop when
// the tab is closed or the console refused the page.
func TestAppJSTerminalRetryBacksOffAndStops(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	stubs := `
async function getJSON() { throw new Error("Failed to fetch"); }
function postJSON() { return Promise.resolve({}); }
const termUI = { sessions: new Map(), order: [], active: "" };
function activateTerminal() {}
function renderTerminalTabs() {}
const ended = [];
function h() { return {}; }
function icon() { return null; }
`
	scenario := `
(async () => {
  const t = { id: "s1", server: "web1", state: "running", lastSeq: 0, closed: false, retryTimer: 0, retryDelay: 0,
    xt: { write() { ended.push("write"); }, dispose() {} }, host: { append() {}, remove() {} } };
  termUI.sessions.set("s1", t); termUI.order.push("s1");
  streamTerminal(t);
  const delays = [];
  for (let i = 0; i < 8; i++) {
    // Left CONNECTING, as a browser leaves a stream it retries on its own:
    // the page still takes over, closes it and backs off.
    const es = streams[streams.length - 1];
    es.onerror();
    await settle();
    check(es.readyState, EventSource.CLOSED, "the failed stream is closed (" + i + ")");
    delays.push(timers[timers.length - 1].ms);
    fire();
  }
  check(delays.slice(0, 4), [1000, 2000, 4000, 8000], "the delay doubles");
  check(Math.max(...delays) <= 30000, true, "and is capped");
  check(delays[delays.length - 1], 30000, "at 30 s");

  // Closing the tab while a retry is pending stops it.
  const es = streams[streams.length - 1];
  es.readyState = EventSource.CLOSED;
  es.onerror();
  await settle();
  const pending = timers[timers.length - 1];
  const before = streams.length;
  closeTerminal("s1");
  check(pending.cancelled, true, "the pending retry is cancelled");
  pending.fn(); // even if it fires anyway
  await settle();
  check(streams.length, before, "no stream is opened for a closed tab");
  check(ended, [], "nothing is written into the closed terminal");

  // A console that refused the page's token ends the loop too.
  const t2 = { id: "s2", server: "web1", state: "running", lastSeq: 0, closed: false, retryTimer: 0, retryDelay: 0, xt: { write() {}, dispose() {} }, host: { append() {}, remove() {} } };
  streamTerminal(t2);
  const timersBefore = timers.length;
  sessionGone = true;
  const es2 = streams[streams.length - 1];
  es2.readyState = EventSource.CLOSED;
  es2.onerror();
  await settle();
  check(timers.length, timersBefore, "no retry once the session has ended");
  done();
})().catch((e) => { console.error(e); process.exit(1); });
`
	runAppJSScenario(t, "terminal retry", appJSCheckHelpers, retryStubs, stubs,
		appJSSection(t, src, "const STREAM_RETRY_FIRST", "function streamTerminal"),
		appJSFunction(t, src, "streamTerminal"), appJSFunction(t, src, "endTerminal"), appJSFunction(t, src, "closeTerminal"), scenario)
}

// FND-0308: run streams back off the same way and stop when the console
// refused the page.
func TestAppJSRunRetryBacksOffAndStops(t *testing.T) {
	t.Parallel()
	src := appJSSource(t)
	stubs := `
const ctl = { streams: new Map(), out: new Map(), active: "", runs: [{ id: "r1", state: "running" }] };
function keepRunChunk() { return false; }
function appendTerm() {}
function renderTerm() {}
function renderRunHeader() {}
function upsertRun() {}
function renderTermFormatted() {}
function onRunFinished() {}
function fetchRun() {}
`
	scenario := `
(async () => {
  streamRun("r1");
  const delays = [];
  for (let i = 0; i < 7; i++) {
    streams[streams.length - 1].onerror();
    delays.push(timers[timers.length - 1].ms);
    fire();
  }
  check(delays.slice(0, 3), [1000, 2000, 4000], "the delay doubles");
  check(delays[delays.length - 1], 30000, "and is capped at 30 s");
  const before = timers.length;
  sessionGone = true;
  streams[streams.length - 1].onerror();
  check(timers.length, before, "no retry once the session has ended");
  done();
})().catch((e) => { console.error(e); process.exit(1); });
`
	runAppJSScenario(t, "run retry", appJSCheckHelpers, retryStubs, stubs,
		appJSSection(t, src, "const STREAM_RETRY_FIRST", "function streamTerminal"),
		appJSFunction(t, src, "streamRun"), scenario)
}

// FND-0315: the highlighter takes linear time on hostile file content at the
// preview (150000 characters) and editor (400000) caps.
func TestAppJSHighlighterStaysLinear(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable; cannot run the app.js scenarios")
	}
	src := appJSSource(t)
	highlighter := appJSSection(t, src, "function escHTML", "// ----------------------------------------------------------------- editor")
	scenario := `
for (const n of [150000, 400000]) {
  const inputs = [
    ["yaml", " ".repeat(n) + "!"],
    ["yaml", "- " + " ".repeat(n) + "!"],
    ["toml", "a".repeat(n)],
    ["md", "[".repeat(n)],
    ["md", "[a](".repeat(n / 4)],
    ["md", "*".repeat(n)],
    ["md", "` + "`" + `".repeat(n)],
    ["xml", "<x " + "a".repeat(n)],
    ["xml", "<x " + "a ".repeat(n / 2)],
    ["xml", "<".repeat(n)],
    ["json", "\"".repeat(n)],
    ["go", "\"".repeat(n)],
    ["css", "#".repeat(n)],
  ];
  for (const [lang, text] of inputs) {
    const t0 = Date.now();
    highlightCode(text, lang);
    const ms = Date.now() - t0;
    if (ms > 2000) { console.error(lang + " " + JSON.stringify(text.slice(0, 12)) + "… (" + text.length + " chars) took " + ms + " ms"); process.exit(1); }
  }
}
// Ordinary content still highlights the same way.
check(hlConfig("  - name: web", "yaml"), "  - <span class=\"hl-ky\">name</span>: web", "a YAML list key");
check(hlConfig("port = 8080", "toml"), "<span class=\"hl-ky\">port</span> = <span class=\"hl-nm\">8080</span>", "a TOML key");
check(hlInlineMd("see [docs](https://x/y) now"), "see <span class=\"hl-ky\">[docs](https://x/y)</span> now", "a Markdown link");
check(hlXML("<a href=\"x\" b = 'y' c>"), "&lt;<span class=\"hl-ky\">a</span> <span class=\"hl-nm\">href</span>=<span class=\"hl-st\">\"x\"</span> <span class=\"hl-nm\">b</span> = <span class=\"hl-st\">'y'</span> c&gt;", "XML attributes");
done();
`
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-e", appJSCheckHelpers+highlighter+scenario) // #nosec G204 -- node path is resolved locally and script is built from the repository's embedded static asset
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("highlighter on hostile input: %v\n%s", err, output)
	}
}
