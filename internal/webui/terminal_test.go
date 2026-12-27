// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"golang.org/x/term"
)

// TestTermHelperProcess plays the `fleet ssh` child in the terminal tests: a
// tiny line-based shell running under the pty the web UI allocates.
func TestTermHelperProcess(t *testing.T) {
	if os.Getenv("FLEET_TERM_HELPER") != "1" {
		return
	}
	switch os.Getenv("FLEET_TERM_HELPER_SIGTERM") {
	case "exit":
		// As `fleet ssh` does: SIGTERM means "end the session", cleanly.
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGTERM)
		go func() {
			<-sigs
			os.Exit(5)
		}()
	case "ignore":
		signal.Ignore(syscall.SIGTERM)
	}
	fmt.Printf("ready on %s (tty=%v)\r\n", os.Args[len(os.Args)-1], term.IsTerminal(int(os.Stdin.Fd())))
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch line {
		case "size":
			w, h, _ := term.GetSize(int(os.Stdout.Fd()))
			fmt.Printf("size=%dx%d\r\n", w, h)
		case "exit":
			os.Exit(7)
		default:
			if lines, err := strconv.Atoi(strings.TrimPrefix(line, "print ")); err == nil {
				out := bufio.NewWriterSize(os.Stdout, 4096)
				for i := range lines {
					fmt.Fprintf(out, "%07d%s\n", i, strings.Repeat(".", termTestLine-9))
				}
				_ = out.Flush()
				os.Exit(7)
			}
			fmt.Printf("got:%s\r\n", line)
		}
	}
	os.Exit(0)
}

// termTestLine is the length of the lines that the helper prints, as they arrive:
// with "\\r\\n" at the end.
const termTestLine = 64

func newTermServer(t *testing.T) (*Server, string, *[]string) {
	t.Helper()
	s, ts := newTestServer(t)
	for _, rec := range []core.ServerRecord{
		{Name: "web", Address: "127.0.0.1", Mode: transport.ModeDirect, Port: 2222},
		{Name: "edge", Address: "unknown", Mode: transport.ModeReverse, Port: 2222},
	} {
		if err := s.app.AddServer(rec); err != nil {
			t.Fatalf("AddServer: %v", err)
		}
	}
	var seen []string
	var seenMu sync.Mutex // opens can run concurrently (see the session-limit test)
	s.SetTerminal(func(ctx context.Context, server string) (*exec.Cmd, error) {
		seenMu.Lock()
		seen = append(seen, server)
		seenMu.Unlock()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTermHelperProcess$", "--", server)
		cmd.Env = append(os.Environ(), "FLEET_TERM_HELPER=1")
		return cmd, nil
	})
	t.Cleanup(func() { s.terminal.closeAll(5 * time.Second) })
	return s, ts.URL, &seen
}

func termPost(t *testing.T, s *Server, base, path string, q url.Values, body string) (int, string) {
	t.Helper()
	q.Set("t", s.Token())
	req, _ := http.NewRequest(http.MethodPost, base+path+"?"+q.Encode(), strings.NewReader(body))
	req.Header.Set("Origin", base)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var b strings.Builder
	sc := bufio.NewScanner(res.Body)
	for sc.Scan() {
		b.WriteString(sc.Text())
	}
	return res.StatusCode, b.String()
}

// termReader follows a session's SSE stream and collects decoded output.
type termReader struct {
	out    chan string
	exit   chan termSummary
	cancel context.CancelFunc
}

func followTerm(t *testing.T, s *Server, base, id string) *termReader {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/term/stream?id="+id, nil)
	req.Header.Set("X-Fleet-Token", s.Token())
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		cancel()
		t.Fatalf("stream of terminal %s: status %d, want 200", id, res.StatusCode)
	}
	tr := &termReader{out: make(chan string, 100), exit: make(chan termSummary, 1), cancel: cancel}
	go func() {
		defer res.Body.Close()
		sc := bufio.NewScanner(res.Body)
		event := ""
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data := strings.TrimPrefix(line, "data: ")
				if event == "data" {
					raw, _ := base64.StdEncoding.DecodeString(data)
					tr.out <- string(raw)
				} else if event == "exit" {
					var sum termSummary
					_ = json.Unmarshal([]byte(data), &sum)
					tr.exit <- sum
				}
			}
		}
	}()
	t.Cleanup(cancel)
	return tr
}

func (tr *termReader) waitFor(t *testing.T, want string) string {
	t.Helper()
	var all strings.Builder
	deadline := time.After(15 * time.Second)
	for {
		select {
		case s := <-tr.out:
			all.WriteString(s)
			if strings.Contains(all.String(), want) {
				return all.String()
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %q; got %q", want, all.String())
		}
	}
}

func openTerm(t *testing.T, s *Server, base, server string) string {
	t.Helper()
	code, body := termPost(t, s, base, "/api/term/open", url.Values{"server": {server}, "cols": {"90"}, "rows": {"30"}}, "")
	if code != http.StatusOK {
		t.Fatalf("open %s: %d %s", server, code, body)
	}
	var out struct {
		Session termSummary `json:"session"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.Session.ID == "" {
		t.Fatalf("open response %s: %v", body, err)
	}
	return out.Session.ID
}

func TestTerminalSessionRoundTrip(t *testing.T) {
	s, base, seen := newTermServer(t)
	id := openTerm(t, s, base, "web")
	tr := followTerm(t, s, base, id)
	tr.waitFor(t, "ready on web (tty=true)")

	if code, body := termPost(t, s, base, "/api/term/input", url.Values{"id": {id}}, "hello fleet\r"); code != http.StatusNoContent {
		t.Fatalf("input: %d %s", code, body)
	}
	tr.waitFor(t, "got:hello fleet")

	termPost(t, s, base, "/api/term/input", url.Values{"id": {id}}, "size\r")
	tr.waitFor(t, "size=90x30")
	if code, _ := termPost(t, s, base, "/api/term/resize", url.Values{"id": {id}, "cols": {"132"}, "rows": {"43"}}, ""); code != http.StatusNoContent {
		t.Fatalf("resize: %d", code)
	}
	termPost(t, s, base, "/api/term/input", url.Values{"id": {id}}, "size\r")
	tr.waitFor(t, "size=132x43")

	termPost(t, s, base, "/api/term/input", url.Values{"id": {id}}, "exit\r")
	select {
	case sum := <-tr.exit:
		if sum.State != "exited" || sum.ExitCode != 7 {
			t.Fatalf("exit summary %+v", sum)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("no exit event")
	}
	if code, _ := termPost(t, s, base, "/api/term/input", url.Values{"id": {id}}, "x"); code != http.StatusConflict {
		t.Fatalf("input after exit: %d, want 409", code)
	}
	if len(*seen) != 1 || (*seen)[0] != "web" {
		t.Fatalf("launcher saw %v", *seen)
	}
}

// termStream is a stream that is read by hand, from the socket of the apps. That
// holds little of what a slow reader has not read; a TCP connection can hold several
// MiB.
type termStream struct {
	t     *testing.T
	body  io.ReadCloser
	lines *bufio.Scanner
	event string
	after string // the position of what was read last
}

func openTermStream(t *testing.T, s *Server, id, after string) *termStream {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://fleet/api/term/stream?id="+id+"&after="+after, nil)
	res, err := serveApp(t, s).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("stream: %d", res.StatusCode)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	r := &termStream{t: t, body: res.Body, lines: bufio.NewScanner(res.Body), after: after}
	r.lines.Buffer(nil, 4<<20)
	return r
}

// read returns some output of the stream, at least limit bytes unless it ends
// before, and whether the session has.
func (r *termStream) read(limit int) (out string, ended bool) {
	r.t.Helper()
	var got strings.Builder
	position := ""
	for r.lines.Scan() {
		if v, ok := strings.CutPrefix(r.lines.Text(), "id: "); ok {
			position = v
		} else if v, ok := strings.CutPrefix(r.lines.Text(), "event: "); ok {
			r.event = v
		} else if v, ok := strings.CutPrefix(r.lines.Text(), "data: "); ok {
			if r.event == "exit" {
				return got.String(), true
			}
			raw, err := base64.StdEncoding.DecodeString(v)
			if err != nil || len(raw) > maxTermFrame {
				r.t.Fatalf("an event of %d bytes, %v", len(raw), err)
			}
			got.Write(raw)
			if r.after = position; got.Len() >= limit {
				return got.String(), false
			}
		}
	}
	r.t.Fatalf("the stream ended without the end of the session: %v", r.lines.Err())
	return "", false
}

// waiting returns the state of a session and how much of its output waits.
func waiting(s *Server, id string) (state string, unsent, kept, watchers int) {
	term, _ := s.terminal.get(id)
	s.terminal.mu.Lock()
	defer s.terminal.mu.Unlock()
	_, sent := term.sentLocked()
	return term.state, term.bytes - sent, term.bytes, len(term.watchers)
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(60 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("waited too long for %s", what)
		}
	}
}

// startFlood starts a program that prints that many lines and exits, once a first
// stream has been there.
func startFlood(t *testing.T, s *Server, base string, lines int) (id string) {
	t.Helper()
	id = openTerm(t, s, base, "web")
	tr := followTerm(t, s, base, id)
	tr.waitFor(t, "ready on web")
	if code, body := termPost(t, s, base, "/api/term/input", url.Values{"id": {id}}, fmt.Sprintf("print %d\r", lines)); code != http.StatusNoContent {
		t.Fatalf("input: %d %s", code, body)
	}
	tr.cancel()
	eventually(t, "the first stream to go", func() bool { _, _, _, n := waiting(s, id); return n == 0 })
	return id
}

// lineEnd is how a line of a terminal ends. When the terminal is full in the middle
// of a line ending, macOS writes the \r again when it goes on.
var lineEnd = regexp.MustCompile(`\r+\n`)

// consoleEnd is what the console of Windows writes when its program has ended, before
// the end of the last line: it switches off what it had switched on for the keyboard.
const consoleEnd = "\x1b[?9001l\x1b[?1004l"

// linesOf returns the first and the last number of what a program of startFlood has
// printed, and requires that none between them is missing. The first line and the
// last may be cut.
func linesOf(t *testing.T, out string) (first, last int) {
	t.Helper()
	out = lineEnd.ReplaceAllString(out, "\r\n")
	if _, printed, ok := strings.Cut(out, "print "); ok { // the echo of the input
		_, out, _ = strings.Cut(printed, "\r\n")
	} else if i := strings.Index(out, "\r\n"); i != termTestLine-2 {
		out = out[i+2:]
	}
	first = -1
	out = out[:strings.LastIndex(out, "\r\n")+2]
	if whole, ok := strings.CutSuffix(out, consoleEnd+"\r\n"); ok {
		out = whole + "\r\n"
	}
	for line := range strings.Lines(out) {
		if len(line) != termTestLine {
			t.Fatalf("after line %d comes %q", last, line)
		}
		n, err := strconv.Atoi(line[:7])
		if err != nil || first >= 0 && n != last+1 {
			t.Fatalf("after line %d comes %q", last, line)
		}
		if last = n; first < 0 {
			first = n
		}
	}
	return first, last
}

// While somebody watches, however slowly, a program that prints more than is kept
// waits, and nothing is lost.
func TestTerminalLosesNoOutputToASlowReader(t *testing.T) {
	const lines = 12 << 20 / termTestLine // more than every buffer on the way
	s, base, _ := newTermServer(t)
	id := startFlood(t, s, base, lines)
	r := openTermStream(t, s, id, "0")
	eventually(t, "the program to wait", func() bool {
		state, unsent, _, _ := waiting(s, id)
		return state == "running" && unsent >= maxTermScrollback
	})
	var got strings.Builder
	for ended := false; !ended; {
		out := ""
		out, ended = r.read(1 << 20)
		got.WriteString(out)
		if _, unsent, kept, _ := waiting(s, id); kept > unsent+2*maxTermScrollback+termOutputChunkMax {
			t.Fatalf("%d bytes are kept that were sent", kept-unsent)
		}
	}
	if first, last := linesOf(t, got.String()); first != 0 || last != lines-1 {
		t.Errorf("got lines %d to %d of %d", first, last, lines)
	}
}

// While nobody watches, a program goes on, however much it prints. Who comes back
// gets the newest part of it, up to the end.
func TestTerminalGoesOnWhileNobodyWatches(t *testing.T) {
	const lines = 3 * maxTermUnwatched / termTestLine
	s, base, _ := newTermServer(t)
	id := startFlood(t, s, base, lines)
	eventually(t, "the program to end by itself", func() bool {
		state, unsent, _, _ := waiting(s, id)
		if unsent > maxTermUnwatched {
			t.Fatalf("%d bytes wait", unsent)
		}
		return state == "exited"
	})
	out, ended := openTermStream(t, s, id, "0").read(1 << 30)
	if first, last := linesOf(t, out); !ended || last != lines-1 || len(out) < maxTermUnwatched-termOutputChunkMax {
		t.Errorf("got %d bytes, lines %d to %d of %d", len(out), first, last, lines)
	}
}

// Somebody watches slowly, so the program waits. It goes on as soon as they leave,
// and what waited for them is still there when they come back after its end.
func TestTerminalKeepsWhatASlowReaderLeft(t *testing.T) {
	const lines = 6 << 20 / termTestLine
	s, base, _ := newTermServer(t)
	id := startFlood(t, s, base, lines)
	r := openTermStream(t, s, id, "0")
	before, _ := r.read(300 << 10)
	eventually(t, "the program to wait", func() bool {
		state, unsent, _, _ := waiting(s, id)
		return state == "running" && unsent >= maxTermScrollback
	})
	_ = r.body.Close()
	eventually(t, "the program to end", func() bool { state, _, _, _ := waiting(s, id); return state == "exited" })
	after, ended := openTermStream(t, s, id, r.after).read(1 << 30)
	if first, last := linesOf(t, before+after); !ended || first != 0 || last != lines-1 {
		t.Errorf("got lines %d to %d of %d", first, last, lines)
	}
}

// Streams come and go while a program prints. Each gets one piece without a gap.
func TestTerminalStreamsThatComeAndGoDuringAFlood(t *testing.T) {
	const lines = 2 * maxTermUnwatched / termTestLine
	s, base, _ := newTermServer(t)
	id := startFlood(t, s, base, lines)
	after, reached := "0", -1
	for i := range 12 {
		r := openTermStream(t, s, id, after)
		out, ended := r.read((i%4 + 1) << 18)
		_ = r.body.Close()
		if ended {
			break
		}
		first, last := linesOf(t, out)
		if first < reached {
			t.Errorf("stream %d began at line %d, after line %d", i, first, reached)
		}
		after, reached = r.after, last
	}
	out, ended := openTermStream(t, s, id, after).read(1 << 30)
	if _, last := linesOf(t, out); !ended || last != lines-1 {
		t.Errorf("the end is missing: line %d of %d", last, lines)
	}
}

// A session whose reader has stopped can still be closed.
func TestTerminalThatWaitsForAReaderCanBeClosed(t *testing.T) {
	s, base, _ := newTermServer(t)
	id := startFlood(t, s, base, 12<<20/termTestLine)
	openTermStream(t, s, id, "0") // and never read
	eventually(t, "the program to wait", func() bool { _, unsent, _, _ := waiting(s, id); return unsent >= maxTermScrollback })
	termPost(t, s, base, "/api/term/close", url.Values{"id": {id}}, "")
	eventually(t, "the session to end", func() bool { state, _, _, _ := waiting(s, id); return state == "exited" })
}

func TestTerminalCloseEndsSession(t *testing.T) {
	s, base, _ := newTermServer(t)
	id := openTerm(t, s, base, "web")
	tr := followTerm(t, s, base, id)
	tr.waitFor(t, "ready on web")
	if code, body := termPost(t, s, base, "/api/term/close", url.Values{"id": {id}}, ""); code != http.StatusOK {
		t.Fatalf("close: %d %s", code, body)
	}
	select {
	case sum := <-tr.exit:
		if sum.State != "exited" {
			t.Fatalf("summary %+v", sum)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("session did not end")
	}
	// Closing an ended session forgets it.
	termPost(t, s, base, "/api/term/close", url.Values{"id": {id}}, "")
	if _, ok := s.terminal.get(id); ok {
		t.Fatal("ended session still listed after a second close")
	}
}

func TestTerminalRefusesBadServers(t *testing.T) {
	s, base, seen := newTermServer(t)
	cases := map[string]int{
		"":              http.StatusBadRequest,
		"nope":          http.StatusNotFound,
		"edge":          http.StatusBadRequest, // reverse mode
		"--config-dir":  http.StatusNotFound,
		"web; rm -rf /": http.StatusNotFound,
	}
	for server, want := range cases {
		if code, body := termPost(t, s, base, "/api/term/open", url.Values{"server": {server}}, ""); code != want {
			t.Fatalf("server %q: %d %s, want %d", server, code, body, want)
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("launcher reached for a refused server: %v", *seen)
	}
	// Cross-origin and token-less requests never reach a session.
	req, _ := http.NewRequest(http.MethodPost, base+"/api/term/open?server=web&t="+s.Token(), nil)
	req.Header.Set("Origin", "https://evil.example")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin open: %d", res.StatusCode)
	}
	res, err = http.Get(base + "/api/term")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: %d", res.StatusCode)
	}
}

// listTerms returns the hub's sessions by id, as the browser sees them.
func listTerms(t *testing.T, s *Server, base string) map[string]termSummary {
	t.Helper()
	res, err := tokenGet(base + "/api/term?t=" + s.Token())
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out struct {
		Sessions []termSummary `json:"sessions"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	m := map[string]termSummary{}
	for _, sum := range out.Sessions {
		m[sum.ID] = sum
	}
	return m
}

// Opens that race each other must not together exceed maxTermSessions: the
// slot is taken under the same lock that counts the running sessions.
func TestTerminalSessionLimitHoldsUnderConcurrency(t *testing.T) {
	s, base, _ := newTermServer(t)
	const tries = maxTermSessions * 2
	codes := make(chan int, tries)
	start := make(chan struct{})
	openURL := base + "/api/term/open?" + url.Values{"server": {"web"}, "t": {s.Token()}}.Encode()
	for i := 0; i < tries; i++ {
		go func() {
			<-start
			req, _ := http.NewRequest(http.MethodPost, openURL, nil)
			req.Header.Set("Origin", base)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				codes <- -1
				return
			}
			res.Body.Close()
			codes <- res.StatusCode
		}()
	}
	close(start)
	opened, refused := 0, 0
	for i := 0; i < tries; i++ {
		switch code := <-codes; code {
		case http.StatusOK:
			opened++
		case http.StatusTooManyRequests:
			refused++
		default:
			t.Fatalf("unexpected status %d", code)
		}
	}
	if opened != maxTermSessions || refused != tries-maxTermSessions {
		t.Fatalf("opened %d, refused %d; want %d and %d", opened, refused, maxTermSessions, tries-maxTermSessions)
	}
	s.terminal.mu.Lock()
	reserved := s.terminal.reserved
	s.terminal.mu.Unlock()
	if reserved != 0 {
		t.Fatalf("%d slots still reserved after every open returned", reserved)
	}
}

// A session nobody watches (a closed tab) is ended after the idle timeout; a
// watched one is left alone.
func TestTerminalIdleSessionIsReaped(t *testing.T) {
	s, base, _ := newTermServer(t)
	// Long enough for the watched session's stream to attach first, even on a
	// slow machine under the race detector.
	s.terminal.idleTimeout = time.Second
	s.terminal.reapEvery = 25 * time.Millisecond

	idle := openTerm(t, s, base, "web")
	watched := openTerm(t, s, base, "web")
	tr := followTerm(t, s, base, watched)
	tr.waitFor(t, "ready on web")

	deadline := time.Now().Add(10 * time.Second)
	for {
		sum := listTerms(t, s, base)[idle]
		if sum.State == "exited" {
			if !strings.Contains(sum.Error, "no browser attached") {
				t.Fatalf("reaped session error %q", sum.Error)
			}
			waitAudit(t, s, "webui.terminal.end", "session="+idle+` reason="idle"`)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("idle session still %q after the timeout", sum.State)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got := listTerms(t, s, base)[watched].State; got != "running" {
		t.Fatalf("a watched session was reaped: %q", got)
	}
}

// One session takes maxTermStreams output streams at once (followTerm fails
// when one of them is refused) and no more.
func TestTerminalStreamLimit(t *testing.T) {
	s, base, _ := newTermServer(t)
	id := openTerm(t, s, base, "web")
	for i := 0; i < maxTermStreams; i++ {
		followTerm(t, s, base, id)
	}
	res, err := tokenGet(base + "/api/term/stream?id=" + id + "&t=" + s.Token())
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("stream %d: status %d, want 429", maxTermStreams+1, res.StatusCode)
	}
}

// setTermHelperSIGTERM makes the terminal's child handle SIGTERM as mode says
// ("exit": exit 5, as `fleet ssh` ends the remote shell and exits; "ignore").
func setTermHelperSIGTERM(s *Server, mode string) {
	s.SetTerminal(func(ctx context.Context, server string) (*exec.Cmd, error) {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTermHelperProcess$", "--", server)
		cmd.Env = append(os.Environ(), "FLEET_TERM_HELPER=1", "FLEET_TERM_HELPER_SIGTERM="+mode)
		return cmd, nil
	})
}

func closeTermAndWait(t *testing.T, s *Server, base string, wait time.Duration) termSummary {
	t.Helper()
	id := openTerm(t, s, base, "web")
	tr := followTerm(t, s, base, id)
	tr.waitFor(t, "ready on web")
	if code, body := termPost(t, s, base, "/api/term/close", url.Values{"id": {id}}, ""); code != http.StatusOK {
		t.Fatalf("close: %d %s", code, body)
	}
	select {
	case sum := <-tr.exit:
		return sum
	case <-time.After(wait):
		t.Fatal("session did not end")
		return termSummary{}
	}
}

// FND-0063 / D16: Close asks the `fleet ssh` child to stop with SIGTERM, which
// it handles by ending the remote shell, instead of SIGKILL, which the agent
// can only see as a dropped connection.
func TestTerminalCloseSendsSIGTERM(t *testing.T) {
	s, base, _ := newTermServer(t)
	setTermHelperSIGTERM(s, "exit")
	sum := closeTermAndWait(t, s, base, 15*time.Second)
	if sum.State != "exited" || sum.ExitCode != 5 {
		t.Fatalf("summary %+v; want the child to exit 5 from its SIGTERM handler", sum)
	}
}

// A child that ignores SIGTERM is still killed after termStopDelay.
func TestTerminalCloseKillsChildIgnoringSIGTERM(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a program cannot ignore that its console closes")
	}
	s, base, _ := newTermServer(t)
	setTermHelperSIGTERM(s, "ignore")
	sum := closeTermAndWait(t, s, base, termStopDelay+15*time.Second)
	if sum.State != "exited" || sum.ExitCode != -1 {
		t.Fatalf("summary %+v; want the child killed", sum)
	}
}

// FND-0064: the audit log shows when a terminal ended and why, and the opens
// that were refused.
func TestTerminalAudit(t *testing.T) {
	s, base, _ := newTermServer(t)
	termPost(t, s, base, "/api/term/open", url.Values{"server": {"nope"}}, "")
	if e := waitAudit(t, s, "webui.terminal.refused", "server not available"); e.Target != "nope" {
		t.Fatalf("refused open: %+v", e)
	}

	exited := openTerm(t, s, base, "web")
	followTerm(t, s, base, exited).waitFor(t, "ready on web")
	termPost(t, s, base, "/api/term/input", url.Values{"id": {exited}}, "exit\r")
	waitAudit(t, s, "webui.terminal", "session="+exited)
	e := waitAudit(t, s, "webui.terminal.end", "session="+exited)
	if e.Target != "web" || !strings.Contains(e.Details, `reason="exited" exit=7 duration=`) {
		t.Fatalf("a shell that exited by itself: %+v", e)
	}

	setTermHelperSIGTERM(s, "exit")
	closed := openTerm(t, s, base, "web")
	followTerm(t, s, base, closed).waitFor(t, "ready on web")
	termPost(t, s, base, "/api/term/close", url.Values{"id": {closed}}, "")
	if e := waitAudit(t, s, "webui.terminal.end", "session="+closed); !strings.Contains(e.Details, `reason="closed" exit=5`) {
		t.Fatalf("a closed session: %+v", e)
	}

	stopped := openTerm(t, s, base, "web")
	followTerm(t, s, base, stopped).waitFor(t, "ready on web")
	s.terminal.closeAll(10 * time.Second)
	// closeAll waits for the sessions, their audit entries included.
	entries, err := s.app.AuditEntries()
	if err != nil {
		t.Fatal(err)
	}
	last := entries[len(entries)-1]
	if last.Action != "webui.terminal.end" || !strings.Contains(last.Details, "session="+stopped+` reason="console stopped"`) {
		t.Fatalf("last entry after the console stopped: %+v", last)
	}
}
