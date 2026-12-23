// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestConsoleHelperProcess is not a real test: the console tests launch the
// test binary itself as the "fleet" child, and this function plays its part.
func TestConsoleHelperProcess(t *testing.T) {
	if os.Getenv("FLEET_CONSOLE_HELPER") != "1" {
		return
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	// args = [command path..., args...]
	switch args[0] {
	case "echo":
		fmt.Println(strings.Join(args[1:], " "))
		fmt.Fprintln(os.Stderr, "to-stderr")
	case "fail":
		fmt.Fprintln(os.Stderr, "boom")
		os.Exit(3)
	case "stdin":
		data, _ := io.ReadAll(os.Stdin)
		fmt.Printf("got:%s", data)
	case "utf8":
		// Write a multi-byte rune split across two writes.
		os.Stdout.Write([]byte{0xE2, 0x9C})
		os.Stdout.Sync()
		time.Sleep(50 * time.Millisecond)
		os.Stdout.Write([]byte{0x93, '\n'}) // ✓
	case "gate":
		// args[1] gets this process's pid; it exits 0, without output, once
		// args[2] exists.
		_ = os.WriteFile(args[1], []byte(strconv.Itoa(os.Getpid())), 0o600)
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(args[2]); err == nil {
				break
			}
		}
	case "sleep":
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, os.Interrupt)
		fmt.Println("waiting")
		select {
		case <-ch:
			fmt.Println("interrupted")
			os.Exit(130)
		case <-time.After(30 * time.Second):
		}
	}
	os.Exit(0)
}

func helperLauncher(t *testing.T, seen *[][]string) CommandLauncher {
	t.Helper()
	return func(ctx context.Context, path, rest []string) (*exec.Cmd, error) {
		args := append(append([]string(nil), path...), rest...)
		if seen != nil {
			*seen = append(*seen, append([]string(nil), args...))
		}
		switch args[0] {
		case "refuse":
			return nil, fmt.Errorf("refused by launcher: %s", strings.Join(rest, " "))
		case "panic":
			panic("launcher panic")
		case "nilcmd":
			return nil, nil
		}
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestConsoleHelperProcess$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "FLEET_CONSOLE_HELPER=1")
		return cmd, nil
	}
}

var testCatalog = []CommandSpec{
	{Path: []string{"echo"}, Use: "echo [words...]"},
	{Path: []string{"fail"}, Use: "fail"},
	{Path: []string{"stdin"}, Use: "stdin", Stdin: true},
	{Path: []string{"utf8"}, Use: "utf8"},
	{Path: []string{"sleep"}, Use: "sleep"},
	{Path: []string{"refuse"}, Use: "refuse"},
	{Path: []string{"panic"}, Use: "panic"},
	{Path: []string{"nilcmd"}, Use: "nilcmd"},
	{Path: []string{"gate"}, Use: "gate <pidfile> <gatefile>"},
	{Path: []string{"change"}, Use: "change", Mutating: true},
	{Path: []string{"wipe"}, Use: "wipe", Destructive: true},
	{Path: []string{"dashboard"}, Use: "dashboard", Unavailable: "interactive terminal UI"},
	{Path: []string{"secret", "set"}, Use: "set <name>", Flags: []CommandFlag{{Name: "value", Shorthand: "v", Type: "string"}}},
}

func newConsoleServer(t *testing.T) (*Server, string, *[][]string) {
	t.Helper()
	s, ts := newTestServer(t)
	var seen [][]string
	s.SetConsole(testCatalog, helperLauncher(t, &seen))
	t.Cleanup(func() { s.console.runs.cancelAll(10 * time.Second) })
	return s, ts.URL, &seen
}

func postRun(t *testing.T, s *Server, base string, req runRequest) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(req)
	hr, _ := http.NewRequest(http.MethodPost, base+"/api/runs?t="+s.Token(), bytes.NewReader(body))
	hr.Header.Set("Origin", base)
	hr.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// streamRun reads the SSE stream to completion and returns the output per
// stream plus the final status.
func streamRun(t *testing.T, s *Server, base, id string) (stdout, stderr string, final runSummary) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/runs/stream?id="+id, nil)
	req.Header.Set("X-Fleet-Token", s.Token())
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	var out, errb strings.Builder
	sc := bufio.NewScanner(res.Body)
	event := ""
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data := strings.TrimPrefix(line, "data: ")
			if event == "chunk" {
				var c runChunk
				if err := json.Unmarshal([]byte(data), &c); err != nil {
					t.Fatal(err)
				}
				if c.Stream == "err" {
					errb.WriteString(c.Text)
				} else {
					out.WriteString(c.Text)
				}
			} else if event == "status" {
				if err := json.Unmarshal([]byte(data), &final); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	return out.String(), errb.String(), final
}

func runID(t *testing.T, out map[string]any) string {
	t.Helper()
	run, _ := out["run"].(map[string]any)
	id, _ := run["id"].(string)
	if id == "" {
		t.Fatalf("no run id in %v", out)
	}
	return id
}

func TestConsoleRunStreamsOutputAndExitCode(t *testing.T) {
	s, base, seen := newConsoleServer(t)
	status, out := postRun(t, s, base, runRequest{Path: []string{"echo"}, Args: []string{"hello", "world"}})
	if status != http.StatusOK {
		t.Fatalf("status %d: %v", status, out)
	}
	stdout, stderr, final := streamRun(t, s, base, runID(t, out))
	if stdout != "hello world\n" || stderr != "to-stderr\n" {
		t.Fatalf("stdout %q stderr %q", stdout, stderr)
	}
	if final.State != "ok" || final.ExitCode != 0 {
		t.Fatalf("final %+v", final)
	}
	if want := [][]string{{"echo", "hello", "world"}}; !reflect.DeepEqual(*seen, want) {
		t.Fatalf("launcher saw %v, want %v", *seen, want)
	}

	status, out = postRun(t, s, base, runRequest{Path: []string{"fail"}})
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	_, stderr, final = streamRun(t, s, base, runID(t, out))
	if final.State != "failed" || final.ExitCode != 3 || stderr != "boom\n" {
		t.Fatalf("final %+v stderr %q", final, stderr)
	}
}

func TestConsoleStdinAndUTF8(t *testing.T) {
	s, base, _ := newConsoleServer(t)
	_, out := postRun(t, s, base, runRequest{Path: []string{"stdin"}, Stdin: "s3cret"})
	stdout, _, _ := streamRun(t, s, base, runID(t, out))
	if stdout != "got:s3cret" {
		t.Fatalf("stdout %q", stdout)
	}
	_, out = postRun(t, s, base, runRequest{Path: []string{"utf8"}})
	stdout, _, _ = streamRun(t, s, base, runID(t, out))
	if stdout != "✓\n" {
		t.Fatalf("split rune mangled: %q", stdout)
	}
	// Without stdin text the child reads EOF immediately (never blocks).
	_, out = postRun(t, s, base, runRequest{Path: []string{"stdin"}})
	stdout, _, _ = streamRun(t, s, base, runID(t, out))
	if stdout != "got:" {
		t.Fatalf("stdout %q", stdout)
	}
}

func TestConsoleCancelInterruptsRun(t *testing.T) {
	s, base, _ := newConsoleServer(t)
	_, out := postRun(t, s, base, runRequest{Path: []string{"sleep"}})
	id := runID(t, out)
	deadline := time.Now().Add(10 * time.Second)
	for {
		run, _ := s.console.runs.get(id)
		s.console.runs.mu.Lock()
		started := run.bytes > 0
		s.console.runs.mu.Unlock()
		if started {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("helper never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	code, body := postAPI(t, s, base, "/api/runs/cancel", url.Values{"id": {id}}, base)
	if code != http.StatusOK {
		t.Fatalf("cancel: %d %s", code, body)
	}
	stdout, _, final := streamRun(t, s, base, id)
	if final.State != "cancelled" {
		t.Fatalf("final %+v", final)
	}
	// Outside Windows a cancel interrupts first: the helper traps the
	// interrupt, says so and exits 130. A kill (exit -1, no message) is not a
	// graceful interrupt (FND-0646). Windows has no interrupt to send, so
	// there the child is killed.
	if runtime.GOOS != "windows" && (!strings.Contains(stdout, "interrupted") || final.ExitCode != 130) {
		t.Fatalf("expected a graceful interrupt (\"interrupted\", exit 130), stdout %q final %+v", stdout, final)
	}
	if code, _ := postAPI(t, s, base, "/api/runs/cancel", url.Values{"id": {id}}, base); code != http.StatusConflict {
		t.Fatalf("second cancel: %d, want 409", code)
	}
}

func TestConsoleRefusesBadRequests(t *testing.T) {
	s, base, seen := newConsoleServer(t)
	cases := []struct {
		name string
		req  runRequest
		want int
	}{
		{"unknown command", runRequest{Path: []string{"nope"}}, http.StatusBadRequest},
		{"unavailable command", runRequest{Path: []string{"dashboard"}}, http.StatusBadRequest},
		{"token override", runRequest{Path: []string{"echo"}, Args: []string{"--token", "x"}}, http.StatusBadRequest},
		{"token override =", runRequest{Path: []string{"echo"}, Args: []string{"--token=x"}}, http.StatusBadRequest},
		{"config-dir override", runRequest{Path: []string{"echo"}, Args: []string{"--config-dir=/tmp"}}, http.StatusBadRequest},
		// pflag reads a "--" right after a value-taking flag as that flag's
		// value and goes on parsing, so the reserved flags are refused after
		// "--" too (FND-0003).
		{"config-dir behind a swallowed --", runRequest{Path: []string{"secret", "set"}, Args: []string{"name", "--value", "--", "--config-dir=/other"}}, http.StatusBadRequest},
		{"token behind a swallowed --", runRequest{Path: []string{"secret", "set"}, Args: []string{"name", "-v", "--", "--token", "other"}}, http.StatusBadRequest},
		{"token after --", runRequest{Path: []string{"echo"}, Args: []string{"--", "--token"}}, http.StatusBadRequest},
		{"token after a positional", runRequest{Path: []string{"echo"}, Args: []string{"word", "--token=x"}}, http.StatusBadRequest},
		{"NUL byte", runRequest{Path: []string{"echo"}, Args: []string{"a\x00b"}}, http.StatusBadRequest},
		{"launcher refusal", runRequest{Path: []string{"refuse"}}, http.StatusBadRequest},
		// Only commands marked Stdin take input: anything else would let
		// text sent with the run answer a prompt the browser never showed.
		{"stdin for a command that does not read it", runRequest{Path: []string{"echo"}, Stdin: "yes\n"}, http.StatusBadRequest},
	}
	for _, c := range cases {
		if status, out := postRun(t, s, base, c.req); status != c.want {
			t.Fatalf("%s: status %d (%v), want %d", c.name, status, out, c.want)
		}
	}
	for _, args := range *seen {
		if args[0] != "refuse" {
			t.Fatalf("launcher reached for a refused request: %v", args)
		}
	}
	// Names that only start like the reserved flags, and "--" itself, pass.
	if status, out := postRun(t, s, base, runRequest{Path: []string{"echo"}, Args: []string{"--", "--token-file", "--config-directory=x"}}); status != http.StatusOK {
		t.Fatalf("look-alike flags refused: %d %v", status, out)
	} else {
		streamRun(t, s, base, runID(t, out))
	}
	// Unknown JSON fields are rejected, so a client can't think it set an env.
	hr, _ := http.NewRequest(http.MethodPost, base+"/api/runs?t="+s.Token(), strings.NewReader(`{"path":["echo"],"env":{"A":"b"}}`))
	hr.Header.Set("Origin", base)
	res, err := http.DefaultClient.Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", res.StatusCode)
	}
}

func TestConsoleRunPostRequiresSameOrigin(t *testing.T) {
	s, base, seen := newConsoleServer(t)
	body := `{"path":["echo"],"args":["x"]}`
	for _, origin := range []string{"", "https://evil.example", "null"} {
		hr, _ := http.NewRequest(http.MethodPost, base+"/api/runs?t="+s.Token(), strings.NewReader(body))
		if origin != "" {
			hr.Header.Set("Origin", origin)
		}
		res, err := http.DefaultClient.Do(hr)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("origin %q: status %d, want 403", origin, res.StatusCode)
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("a cross-origin POST reached the launcher: %v", *seen)
	}
	// Without the token nothing is listed or run.
	res, err := http.Get(base + "/api/runs")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: %d", res.StatusCode)
	}
}

func TestConsoleHistoryMasksSensitiveFlags(t *testing.T) {
	spec := catalogSpec(t, "secret", "set")
	cases := map[string][]string{
		"--value hunter2": {"db", "--value", "••••"},
		"--value=hunter2": {"db", "--value=••••"},
		"-v hunter2":      {"db", "-v", "••••"},
		"-vhunter2":       {"db", "-v••••"},
	}
	for name, want := range cases {
		args := append([]string{"db"}, strings.Fields(name)...)
		if got := displayArgs(spec, args); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %v want %v", name, got, want)
		}
	}
	// Flags marked sensitive by the catalog are masked too.
	custom := CommandSpec{Flags: []CommandFlag{{Name: "api-key", Type: "string", Sensitive: true}}}
	if got := displayArgs(custom, []string{"--api-key", "k"}); got[1] != "••••" {
		t.Fatalf("custom sensitive flag not masked: %v", got)
	}
	// exec --secret VAR=literal carries the secret itself (FND-0004): it is
	// masked whether or not the catalog describes the flag, and whether or
	// not the catalog marked it sensitive.
	if !IsSensitiveFlag("secret") {
		t.Fatal("--secret is not on the sensitive-flag list")
	}
	described := CommandSpec{Path: []string{"exec"}, Flags: []CommandFlag{{Name: "secret", Type: "stringArray"}}}
	for _, spec := range []CommandSpec{described, {Path: []string{"exec"}}} {
		for args, want := range map[string][]string{
			"web --secret DB_PASS=hunter2 env": {"web", "--secret", "••••", "env"},
			"web --secret=DB_PASS=hunter2 env": {"web", "--secret=••••", "env"},
		} {
			if got := displayArgs(spec, strings.Fields(args)); !reflect.DeepEqual(got, want) {
				t.Fatalf("flags %v, %q: got %v want %v", spec.Flags, args, got, want)
			}
		}
	}
}

func catalogSpec(t *testing.T, path ...string) CommandSpec {
	t.Helper()
	for _, spec := range testCatalog {
		if reflect.DeepEqual(spec.Path, path) {
			return spec
		}
	}
	t.Fatalf("no %v in the test catalog", path)
	return CommandSpec{}
}

func TestConsoleCatalogAndHistoryEndpoints(t *testing.T) {
	s, base, _ := newConsoleServer(t)
	res, err := tokenGet(base + "/api/commands?t=" + s.Token())
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Commands []CommandSpec `json:"commands"`
	}
	_ = json.NewDecoder(res.Body).Decode(&cat)
	res.Body.Close()
	if len(cat.Commands) != len(testCatalog) {
		t.Fatalf("catalog has %d commands, want %d", len(cat.Commands), len(testCatalog))
	}
	for _, c := range cat.Commands {
		if c.Args == nil || c.Flags == nil {
			t.Fatalf("catalog entry %v has null args/flags", c.Path)
		}
	}

	_, out := postRun(t, s, base, runRequest{Path: []string{"secret", "set"}, Args: []string{"db", "--value", "hunter2"}})
	id := runID(t, out)
	streamRun(t, s, base, id)
	// The history must answer, list the run, and show it with the value
	// masked: an error body or an empty list also "contains no secret"
	// (FND-0645).
	wantCommand := []string{"fleet", "secret", "set", "db", "--value", "••••"}
	res, err = tokenGet(base + "/api/runs?t=" + s.Token())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/runs: %d %s", res.StatusCode, raw)
	}
	if strings.Contains(string(raw), "hunter2") {
		t.Fatalf("history leaked a sensitive value: %s", raw)
	}
	var list struct {
		Runs []runSummary `json:"runs"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode the history: %v (%s)", err, raw)
	}
	if len(list.Runs) != 1 || list.Runs[0].ID != id || !reflect.DeepEqual(list.Runs[0].Command, wantCommand) {
		t.Fatalf("history %+v, want run %s shown as %v", list.Runs, id, wantCommand)
	}
	res, err = tokenGet(base + "/api/runs?id=" + id + "&t=" + s.Token())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || strings.Contains(string(raw), "hunter2") {
		t.Fatalf("GET /api/runs?id=: %d %s", res.StatusCode, raw)
	}
	var one struct {
		Run    runSummary `json:"run"`
		Output []runChunk `json:"output"`
	}
	if err := json.Unmarshal(raw, &one); err != nil {
		t.Fatalf("decode the run: %v (%s)", err, raw)
	}
	if one.Run.ID != id || one.Run.State != "ok" || !reflect.DeepEqual(one.Run.Command, wantCommand) {
		t.Fatalf("run lookup: %+v", one.Run)
	}
	if code, body := postAPI(t, s, base, "/api/runs/clear", url.Values{}, base); code != http.StatusOK || !strings.Contains(body, `"removed":1`) {
		t.Fatalf("clear: %d %s", code, body)
	}
}

func TestConsoleOutputIsBounded(t *testing.T) {
	h := newRunHub()
	r := &commandRun{changed: make(chan struct{})}
	big := strings.Repeat("x", 1<<20)
	for i := 0; i < 6; i++ {
		h.appendOutput(r, "out", big)
	}
	if r.bytes > maxRunOutputBytes || !r.truncated {
		t.Fatalf("bytes %d truncated %v", r.bytes, r.truncated)
	}
	if r.chunks[len(r.chunks)-1].Seq != 6 {
		t.Fatalf("sequence numbers must keep counting after truncation")
	}
}

func TestConsoleDisabledByDefault(t *testing.T) {
	s, ts := newTestServer(t)
	res, err := tokenGet(ts.URL + "/api/commands?t=" + s.Token())
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d, want 404 without a console", res.StatusCode)
	}
}

// Runs a page started to show its data are dropped from the history before
// anything the operator ran, and beyond their own small allowance.
func TestBackgroundRunsAreEvictedFirst(t *testing.T) {
	h := newRunHub()
	add := func(id string, background bool) {
		h.runs[id] = &commandRun{id: id, state: "ok", background: background, changed: make(chan struct{})}
		h.order = append(h.order, id)
	}
	for i := 0; i < 5; i++ {
		add(fmt.Sprintf("user-%d", i), false)
	}
	for i := 0; i < maxKeptBackgroundRuns+7; i++ {
		add(fmt.Sprintf("bg-%d", i), true)
	}
	h.evictLocked()
	bg, user := 0, 0
	for _, id := range h.order {
		if h.runs[id].background {
			bg++
		} else {
			user++
		}
	}
	if bg != maxKeptBackgroundRuns || user != 5 {
		t.Fatalf("after eviction: %d background, %d operator runs; want %d and 5", bg, user, maxKeptBackgroundRuns)
	}
	if _, ok := h.runs["bg-0"]; ok {
		t.Fatal("the oldest background run was kept")
	}
}

// FND-0005: only a cancel that reached the process makes a run "cancelled";
// one that arrived after the command had ended keeps its real result.
func TestConsoleFinishKeepsTheRealOutcome(t *testing.T) {
	for _, tc := range []struct {
		name        string
		err         error
		interrupted bool
		state       string
		exit        int
	}{
		{"exited 0, late cancel", nil, false, "ok", 0},
		{"interrupted", context.Canceled, true, "cancelled", -1},
		{"start-up error", errors.New("boom"), false, "failed", -1},
	} {
		r := &commandRun{state: "running", changed: make(chan struct{})}
		r.finishLocked(tc.err, tc.interrupted)
		if r.state != tc.state || r.exitCode != tc.exit || r.ended.IsZero() {
			t.Fatalf("%s: state %q exit %d, want %q %d", tc.name, r.state, r.exitCode, tc.state, tc.exit)
		}
	}
}

// FND-0006: hub.mu is released however a run fails to start, even when the
// launcher panics or hands back no command.
func TestConsoleLauncherFailureReleasesTheLock(t *testing.T) {
	s, base, _ := newConsoleServer(t)
	body, _ := json.Marshal(runRequest{Path: []string{"panic"}})
	hr, _ := http.NewRequest(http.MethodPost, base+"/api/runs?t="+s.Token(), bytes.NewReader(body))
	hr.Header.Set("Origin", base)
	if res, err := http.DefaultClient.Do(hr); err == nil {
		res.Body.Close() // the server drops the connection of a panicking handler
	}
	if !s.console.runs.mu.TryLock() {
		t.Fatal("a panicking launcher left the run hub locked")
	}
	s.console.runs.mu.Unlock()

	if status, out := postRun(t, s, base, runRequest{Path: []string{"nilcmd"}}); status != http.StatusBadRequest {
		t.Fatalf("a launcher returning no command: %d %v", status, out)
	}
	if !s.console.runs.mu.TryLock() {
		t.Fatal("a launcher returning no command left the run hub locked")
	}
	s.console.runs.mu.Unlock()

	// The Control view still works.
	status, out := postRun(t, s, base, runRequest{Path: []string{"echo"}, Args: []string{"after"}})
	if status != http.StatusOK {
		t.Fatalf("run after the failures: %d %v", status, out)
	}
	if stdout, _, final := streamRun(t, s, base, runID(t, out)); stdout != "after\n" || final.State != "ok" {
		t.Fatalf("run after the failures: %q %+v", stdout, final)
	}
}

// FND-0007: refused run requests, cancels and history clears are audited
// with the command path and a fixed reason, never the arguments.
func TestConsoleAuditsRefusalsCancelsAndClears(t *testing.T) {
	s, base, _ := newConsoleServer(t)
	refused := []runRequest{
		{Path: []string{"nope"}},
		{Path: []string{"dashboard"}},
		{Path: []string{"echo"}, Args: []string{"--token=hunter2"}},
		{Path: []string{"echo"}, Stdin: "hunter2"},
		{Path: []string{"refuse"}, Args: []string{"hunter2"}},
	}
	for _, req := range refused {
		if status, out := postRun(t, s, base, req); status != http.StatusBadRequest {
			t.Fatalf("%v: %d %v", req, status, out)
		}
	}
	_, out := postRun(t, s, base, runRequest{Path: []string{"sleep"}})
	id := runID(t, out)
	if code, body := postAPI(t, s, base, "/api/runs/cancel", url.Values{"id": {id}}, base); code != http.StatusOK {
		t.Fatalf("cancel: %d %s", code, body)
	}
	streamRun(t, s, base, id)
	if code, body := postAPI(t, s, base, "/api/runs/cancel", url.Values{"id": {id}}, base); code != http.StatusConflict {
		t.Fatalf("second cancel: %d %s", code, body)
	}
	if code, body := postAPI(t, s, base, "/api/runs/clear", url.Values{}, base); code != http.StatusOK || !strings.Contains(body, `"removed":1`) {
		t.Fatalf("clear: %d %s", code, body)
	}
	// Nothing left to clear: no entry.
	if code, body := postAPI(t, s, base, "/api/runs/clear", url.Values{}, base); code != http.StatusOK {
		t.Fatalf("second clear: %d %s", code, body)
	}

	entries, err := s.app.AuditLog.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Action, "webui.command") {
			continue
		}
		if strings.Contains(e.Target+e.Details, "hunter2") {
			t.Fatalf("an audit entry carries an argument: %+v", e)
		}
		got = append(got, e.Action+" "+e.Target+" "+strings.ReplaceAll(e.Details, id, "<id>"))
	}
	want := []string{
		"webui.command.refused nope reason=unknown command",
		"webui.command.refused dashboard reason=unavailable",
		"webui.command.refused echo reason=bad arguments",
		"webui.command.refused echo reason=stdin not accepted",
		"webui.command.refused refuse reason=launcher refused",
		"webui.command sleep run=<id>",
		"webui.command.cancel sleep run=<id>",
		"webui.command.clear  removed=1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("audit entries:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// FND-0008: the client's Background flag is honoured only for read-only
// commands; a run that changes anything always shows in the activity list.
func TestConsoleBackgroundOnlyForReadOnlyCommands(t *testing.T) {
	s, base, _ := newConsoleServer(t)
	for _, tc := range []struct {
		path []string
		want bool
	}{
		{[]string{"echo"}, true},
		{[]string{"change"}, false},
		{[]string{"wipe"}, false},
	} {
		status, out := postRun(t, s, base, runRequest{Path: tc.path, Background: true})
		if status != http.StatusOK {
			t.Fatalf("%v: %d %v", tc.path, status, out)
		}
		id := runID(t, out)
		if run, _ := out["run"].(map[string]any); (run["background"] == true) != tc.want {
			t.Fatalf("%v: background %v, want %v", tc.path, run["background"], tc.want)
		}
		_, _, final := streamRun(t, s, base, id)
		if final.Background != tc.want {
			t.Fatalf("%v: final background %v, want %v", tc.path, final.Background, tc.want)
		}
	}
}
