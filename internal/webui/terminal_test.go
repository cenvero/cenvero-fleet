// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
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
		case "a lot":
			for i := range termTestLines {
				fmt.Printf("%07d\n", i)
			}
			os.Exit(7)
		default:
			fmt.Printf("got:%s\r\n", line)
		}
	}
	os.Exit(0)
}

// termTestLines of 9 bytes are more than every buffer on the way.
const termTestLines = 600000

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

// A program prints more than is kept, and exits. Whoever reads slowly, or comes back
// later, gets every line before the end; while nobody does, the program waits.
func TestTerminalLosesNoOutputToASlowReader(t *testing.T) {
	s, base, _ := newTermServer(t)
	id := openTerm(t, s, base, "web")
	tr := followTerm(t, s, base, id)
	tr.waitFor(t, "ready on web")
	tr.cancel()
	if code, body := termPost(t, s, base, "/api/term/input", url.Values{"id": {id}}, "a lot\r"); code != http.StatusNoContent {
		t.Fatalf("input: %d %s", code, body)
	}
	term, _ := s.terminal.get(id)
	held := func() (waiting int) {
		s.terminal.mu.Lock()
		defer s.terminal.mu.Unlock()
		if term.state != "running" {
			t.Fatal("the program did not wait for a reader")
		}
		_, sent := term.sentLocked()
		if term.bytes > 2*maxTermScrollback+termOutputChunkMax {
			t.Fatalf("%d bytes are kept", term.bytes)
		}
		return term.bytes - sent
	}

	// Each stream reads a little, more slowly than the program prints, and breaks.
	var got strings.Builder
	after, broken := "0", 0
	read := func(limit int) (done bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/term/stream?id="+id+"&after="+after, nil)
		req.Header.Set("X-Fleet-Token", s.Token())
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(nil, 4<<20)
		event, position := "", ""
		for size := 0; sc.Scan(); {
			if v, ok := strings.CutPrefix(sc.Text(), "id: "); ok {
				position = v
			} else if v, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
				event = v
			} else if v, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				if event == "exit" {
					return true
				}
				raw, err := base64.StdEncoding.DecodeString(v)
				if err != nil || len(raw) > maxTermFrame {
					t.Fatalf("an event of %d bytes, %v", len(raw), err)
				}
				got.Write(raw)
				after = position
				if size += len(raw); limit > 0 && size >= limit {
					return false
				}
			}
		}
		t.Fatalf("the stream ended without the end of the session: %v", sc.Err())
		return false
	}
	for ; broken < 3; broken++ {
		if read(300 << 10) {
			t.Fatal("it ended before everything was read")
		}
		// Nobody reads for a while: until the program has to wait.
		for end := time.Now().Add(15 * time.Second); held() < maxTermScrollback; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the output does not go on")
			}
		}
	}
	if !read(0) {
		t.Fatal("no end")
	}
	_, lines, _ := strings.Cut(got.String(), "a lot\r\n")
	for i := range termTestLines {
		line := fmt.Sprintf("%07d\r\n", i)
		if !strings.HasPrefix(lines, line) {
			t.Fatalf("line %d is missing: %.40q", i, lines)
		}
		lines = lines[len(line):]
	}
}

// A session that nobody reads can still be closed.
func TestTerminalThatWaitsForAReaderCanBeClosed(t *testing.T) {
	s, base, _ := newTermServer(t)
	id := openTerm(t, s, base, "web")
	tr := followTerm(t, s, base, id)
	tr.waitFor(t, "ready on web")
	tr.cancel()
	termPost(t, s, base, "/api/term/input", url.Values{"id": {id}}, "a lot\r")
	term, _ := s.terminal.get(id)
	state := func() (waiting int, state string) {
		s.terminal.mu.Lock()
		defer s.terminal.mu.Unlock()
		_, sent := term.sentLocked()
		return term.bytes - sent, term.state
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		waiting, now := state()
		if now == "exited" && waiting >= maxTermScrollback {
			break
		}
		if waiting >= maxTermScrollback {
			termPost(t, s, base, "/api/term/close", url.Values{"id": {id}}, "")
		}
		if time.Now().After(end) {
			t.Fatalf("%s, with %d bytes waiting", now, waiting)
		}
	}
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
