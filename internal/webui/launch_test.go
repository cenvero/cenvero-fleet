// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func getPage(t *testing.T, base, query string) string {
	t.Helper()
	res, err := http.Get(base + "/" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /%s: %d %s", query, res.StatusCode, body)
	}
	return string(body)
}

// A launch code opens the page with the session token exactly once, within
// its lifetime; a used, unknown or expired code is reported to the page, and
// the token never appears without a valid code.
func TestLaunchCodeWorksOnce(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	tokenMeta := `name="fleet-launch-token" content="` + s.Token() + `"`

	if page := getPage(t, ts.URL, ""); strings.Contains(page, s.Token()) || strings.Contains(page, "__FLEET_LAUNCH") {
		t.Fatal("the plain page carries the token or an unfilled placeholder")
	}
	code, err := s.NewLaunchCode()
	if err != nil {
		t.Fatal(err)
	}
	page := getPage(t, ts.URL, "?c="+code)
	if !strings.Contains(page, tokenMeta) || !strings.Contains(page, `name="fleet-launch-state" content="ok"`) {
		t.Fatal("a fresh launch code did not open the page with the token")
	}
	// Presented again, the code was used by two parties: the token it gave
	// out is replaced, so whoever raced the browser holds nothing.
	oldToken := s.Token()
	page = getPage(t, ts.URL, "?c="+code)
	if strings.Contains(page, oldToken) || !strings.Contains(page, `name="fleet-launch-state" content="reset"`) {
		t.Fatal("a reused launch code opened the page again, or was not reported")
	}
	if s.Token() == oldToken || s.Token() == "" {
		t.Fatal("a reused launch code did not replace the session token")
	}
	// Nor does the second presenter get the replacement (FND-0650).
	if strings.Contains(page, s.Token()) || strings.Contains(page, `name="fleet-launch-token" content="`+s.Token()) {
		t.Fatal("the page for a reused launch code carries the new session token")
	}
	if code, _ := consoleGet(t, ts.URL+"/api/servers?t="+oldToken); code != http.StatusUnauthorized {
		t.Fatalf("the token handed out with the reused code still works: %d", code)
	}
	if code, _ := consoleGet(t, ts.URL+"/api/servers?t="+s.Token()); code != http.StatusOK {
		t.Fatalf("the new token does not work: %d", code)
	}
	if page := getPage(t, ts.URL, "?c=not-a-code"); strings.Contains(page, s.Token()) {
		t.Fatal("an unknown code opened the page")
	}

	// Expired.
	code, err = s.NewLaunchCode()
	if err != nil {
		t.Fatal(err)
	}
	s.launch.mu.Lock()
	for k := range s.launch.codes {
		s.launch.codes[k] = time.Now().Add(-time.Second)
	}
	s.launch.mu.Unlock()
	if page := getPage(t, ts.URL, "?c="+code); strings.Contains(page, s.Token()) {
		t.Fatal("an expired code opened the page")
	}
}

// Outstanding codes are bounded, so nothing can pile them up.
func TestLaunchCodesAreBounded(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	for i := 0; i < maxLaunchCodes; i++ {
		if _, err := s.NewLaunchCode(); err != nil {
			t.Fatalf("code %d: %v", i, err)
		}
	}
	if _, err := s.NewLaunchCode(); err == nil {
		t.Fatal("more launch codes than the limit were handed out")
	}
}

// Another local process gets a launch code only with the launch key, by
// POST, from a loopback origin matching the server — and never the token.
func TestLaunchCodeEndpoint(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	u, _ := url.Parse(ts.URL)
	origin := "http://" + u.Host
	post := func(key, origin string) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/launch-code", nil)
		if key != "" {
			req.Header.Set("X-Fleet-Launch-Key", key)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}

	if code, _ := post("anything", origin); code != http.StatusUnauthorized {
		t.Fatalf("no launch key configured: %d, want 401", code)
	}
	s.SetLaunchKey("k3y-for-tests")
	if code, _ := post("", origin); code != http.StatusUnauthorized {
		t.Fatalf("missing key: %d, want 401", code)
	}
	if code, _ := post("wrong", origin); code != http.StatusUnauthorized {
		t.Fatalf("wrong key: %d, want 401", code)
	}
	if code, _ := post(s.Token(), origin); code != http.StatusUnauthorized {
		t.Fatalf("the session token is not the launch key: %d, want 401", code)
	}
	if code, _ := post("k3y-for-tests", ""); code != http.StatusForbidden {
		t.Fatalf("no Origin: %d, want 403", code)
	}
	if code, _ := post("k3y-for-tests", "http://evil.example"); code != http.StatusForbidden {
		t.Fatalf("foreign Origin: %d, want 403", code)
	}
	res, err := http.Get(ts.URL + "/api/launch-code")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d, want 405", res.StatusCode)
	}

	code, body := post("k3y-for-tests", origin)
	if code != http.StatusOK || strings.Contains(body, s.Token()) {
		t.Fatalf("valid request: %d %s", code, body)
	}
	var out struct{ Code string }
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.Code == "" {
		t.Fatalf("response %q: %v", body, err)
	}
	if page := getPage(t, ts.URL, "?c="+out.Code); !strings.Contains(page, s.Token()) {
		t.Fatal("the code from the endpoint did not open the page")
	}
}

// Requests the page makes by itself (streams, the overview refresh) do not
// keep a background console alive; anything a person does does.
func TestIdleIgnoresThePagesOwnRequests(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	old := time.Now().Add(-time.Hour).UnixNano()
	s.activity.last.Store(old)
	for _, p := range []string{"/api/overview", "/api/transfers", "/app.js"} {
		res, err := tokenGet(ts.URL + p + "?t=" + s.Token())
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	if got := s.IdleFor(); got < 59*time.Minute {
		t.Fatalf("the page's own requests counted as use (idle %s)", got)
	}
	// Requests without this session's credentials are not use either: any
	// local process could otherwise hold a background console open.
	for _, p := range []string{"/api/servers", "/api/servers?t=" + strings.Repeat("0", 64), "/", "/?c=not-a-code"} {
		res, err := http.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/launch-code", nil)
	req.Header.Set("X-Fleet-Launch-Key", "wrong")
	if res, err := http.DefaultClient.Do(req); err == nil {
		res.Body.Close()
	}
	if got := s.IdleFor(); got < 59*time.Minute {
		t.Fatalf("requests without credentials counted as use (idle %s)", got)
	}

	res, err := tokenGet(ts.URL + "/api/servers?t=" + s.Token())
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := s.IdleFor(); got > time.Minute {
		t.Fatalf("a request a person made did not count as use (idle %s)", got)
	}

	// Opening the page with a launch code counts.
	s.activity.last.Store(old)
	code, err := s.NewLaunchCode()
	if err != nil {
		t.Fatal(err)
	}
	if page := getPage(t, ts.URL, "?c="+code); !strings.Contains(page, s.Token()) {
		t.Fatal("launch code did not open the page")
	}
	if got := s.IdleFor(); got > time.Minute {
		t.Fatalf("opening the page with a launch code did not count as use (idle %s)", got)
	}
}

func TestSetTokenAcceptsOnlyGeneratedTokens(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	for _, bad := range []string{"", "short", strings.Repeat("z", 64), strings.Repeat("a", 63) + "\""} {
		if err := s.SetToken(bad); err == nil {
			t.Fatalf("SetToken(%q) accepted", bad)
		}
	}
	good := strings.Repeat("ab", 32)
	if err := s.SetToken(good); err != nil || s.Token() != good {
		t.Fatalf("SetToken(valid) = %v", err)
	}
}

func consoleGet(t *testing.T, u string) (int, string) {
	t.Helper()
	res, err := tokenGet(u)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

// A background console can be asked to stop by a process holding its launch
// key (so it ends its runs and terminals cleanly), and by nothing else.
func TestShutdownEndpointNeedsTheLaunchKey(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	u, _ := url.Parse(ts.URL)
	origin := "http://" + u.Host
	stopped := make(chan struct{}, 1)
	s.SetLaunchKey("k3y")
	s.SetShutdown(func() { stopped <- struct{}{} })
	post := func(key, origin string) int {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/shutdown", nil)
		if key != "" {
			req.Header.Set("X-Fleet-Launch-Key", key)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	for _, tc := range []struct {
		key, origin string
		want        int
	}{
		{"", origin, http.StatusUnauthorized},
		{s.Token(), origin, http.StatusUnauthorized},
		{"k3y", "", http.StatusForbidden},
		{"k3y", "http://evil.example", http.StatusForbidden},
	} {
		if got := post(tc.key, tc.origin); got != tc.want {
			t.Fatalf("key %q origin %q: %d, want %d", tc.key, tc.origin, got, tc.want)
		}
	}
	select {
	case <-stopped:
		t.Fatal("stopped without the launch key")
	default:
	}
	if got := post("k3y", origin); got != http.StatusOK {
		t.Fatalf("with the key: %d", got)
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the console was not asked to stop")
	}
}

// FND-0009: when a reused launch code replaces the session token, a stream
// already open with the old token ends too; it does not keep sending until
// its own lifetime runs out.
func TestReusedLaunchCodeEndsStreamsOnTheOldToken(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	oldToken := s.Token()
	res, err := tokenGet(ts.URL + "/api/transfers/stream?t=" + oldToken)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("open the stream: %d", res.StatusCode)
	}
	br := bufio.NewReader(res.Body)
	if _, err := br.ReadString('\n'); err != nil {
		t.Fatalf("the stream sent nothing: %v", err)
	}
	ended := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, br)
		close(ended)
	}()
	select {
	case <-ended:
		t.Fatal("the stream ended before the token was replaced")
	case <-time.After(300 * time.Millisecond):
	}

	code, err := s.NewLaunchCode()
	if err != nil {
		t.Fatal(err)
	}
	getPage(t, ts.URL, "?c="+code)
	getPage(t, ts.URL, "?c="+code) // reused: the token is replaced
	if s.Token() == oldToken {
		t.Fatal("the reused launch code did not replace the token")
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("a stream opened with the replaced token is still open")
	}

	// A stream opened with the new token is not ended by anything above.
	res2, err := tokenGet(ts.URL + "/api/transfers/stream?t=" + s.Token())
	if err != nil {
		t.Fatal(err)
	}
	defer res2.Body.Close()
	if res2.StatusCode != http.StatusOK {
		t.Fatalf("the new token cannot open a stream: %d", res2.StatusCode)
	}
	s.launch.liveMu.Lock()
	live := len(s.launch.live)
	s.launch.liveMu.Unlock()
	if live != 1 {
		t.Fatalf("%d requests registered on the current token, want 1 (the new stream)", live)
	}
}

// FND-0010: redeeming a code returns the session token under the same lock a
// reused code takes to replace it, so whoever redeemed first gets the token
// as it was, never the replacement, however the presentations interleave.
func TestRedeemLaunchCodeTokenIsAtomic(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	for round := 0; round < 20; round++ {
		code, err := s.NewLaunchCode()
		if err != nil {
			t.Fatal(err)
		}
		before := s.Token()
		var wg sync.WaitGroup
		type result struct {
			outcome launchOutcome
			token   string
		}
		results := make(chan result, 4)
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				o, tok := s.redeemLaunchCodeToken(code)
				results <- result{o, tok}
			}()
		}
		wg.Wait()
		close(results)
		redeemed := 0
		for r := range results {
			switch r.outcome {
			case launchRedeemed:
				redeemed++
				if r.token != before {
					t.Fatalf("round %d: the first redeemer got %q, not the token it redeemed (%q)", round, r.token, before)
				}
			case launchReused:
				if r.token != "" {
					t.Fatal("a reused code handed out a token")
				}
			default:
				t.Fatalf("round %d: outcome %v", round, r.outcome)
			}
		}
		if redeemed != 1 || s.Token() == before {
			t.Fatalf("round %d: %d redeemed; token replaced: %v", round, redeemed, s.Token() != before)
		}
	}
}

// FND-0011: a spent code is remembered well past its own lifetime, so a late
// second presentation still replaces the token and says "already used".
func TestSpentLaunchCodeIsRememberedPastItsLifetime(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t)
	code, err := s.NewLaunchCode()
	if err != nil {
		t.Fatal(err)
	}
	if o := s.redeemLaunchCode(code); o != launchRedeemed {
		t.Fatalf("first redeem: %v", o)
	}
	key := sha256.Sum256([]byte(code))
	s.launch.mu.Lock()
	spent, ok := s.launch.spent[key]
	s.launch.mu.Unlock()
	forget := spent.forget
	if !ok || forget.Before(time.Now().Add(launchCodeTTL+time.Minute)) {
		t.Fatalf("the spent code is forgotten at %v (in %s), within a minute of the code's own lifetime", forget, time.Until(forget))
	}
	// Presented two minutes later: still a reuse, and the token is replaced.
	before := s.Token()
	if o, _, after := s.redeemLocked(key, time.Now().Add(2*time.Minute)); o != launchReused {
		t.Fatalf("late second presentation: %v, want reused", o)
	} else if after != nil {
		after()
	}
	if s.Token() == before {
		t.Fatal("a late second presentation did not replace the token")
	}
	// A third presentation is still reported, but replaces nothing: the
	// token the code gave out is already dead, and anyone who saw the code
	// must not be able to end the operator's session over and over.
	before = s.Token()
	if o, _, after := s.redeemLocked(key, time.Now().Add(3*time.Minute)); o != launchReused || after != nil {
		t.Fatalf("third presentation: %v (rotates: %v), want reused without a rotation", o, after != nil)
	}
	if s.Token() != before {
		t.Fatal("a third presentation replaced the token again")
	}
	// Forgotten after spentCodeMemory.
	if o, _, _ := s.redeemLocked(key, time.Now().Add(spentCodeMemory+time.Minute)); o != launchInvalid {
		t.Fatalf("after spentCodeMemory: %v, want invalid", o)
	}

	// The memory is bounded.
	s.launch.mu.Lock()
	now := time.Now()
	for i := 0; i < maxSpentCodes+10; i++ {
		s.rememberSpentLocked(sha256.Sum256([]byte{byte(i), byte(i >> 8)}), now.Add(time.Duration(i)*time.Millisecond))
	}
	n := len(s.launch.spent)
	s.launch.mu.Unlock()
	if n > maxSpentCodes {
		t.Fatalf("%d spent codes remembered, limit %d", n, maxSpentCodes)
	}
}

// FND-0012: the page's poll of the run list while a command runs is not use;
// starting a run is.
func TestIdleIgnoresTheRunListPoll(t *testing.T) {
	t.Parallel()
	s, base, _ := newConsoleServer(t)
	old := time.Now().Add(-time.Hour).UnixNano()
	s.activity.last.Store(old)
	for i := 0; i < 3; i++ {
		if code, body := consoleGet(t, base+"/api/runs?t="+s.Token()); code != http.StatusOK {
			t.Fatalf("GET /api/runs: %d %s", code, body)
		}
	}
	if got := s.IdleFor(); got < 59*time.Minute {
		t.Fatalf("the run-list poll counted as use (idle %s)", got)
	}
	status, out := postRun(t, s, base, runRequest{Path: []string{"echo"}, Args: []string{"x"}})
	if status != http.StatusOK {
		t.Fatalf("start a run: %d %v", status, out)
	}
	streamRun(t, s, base, runID(t, out))
	if got := s.IdleFor(); got > time.Minute {
		t.Fatalf("starting a run did not count as use (idle %s)", got)
	}
}

// FND-0013: the token-reset callback runs without the launch-code lock held,
// so it may use the launch-code API; and the callback and key setters are
// safe while requests read them.
func TestTokenResetCallbackMayReenterAndSettersAreSafe(t *testing.T) {
	t.Parallel()
	s, ts := newTestServer(t)
	fresh := make(chan string, 1)
	s.SetOnTokenReset(func() {
		code, err := s.NewLaunchCode()
		if err != nil {
			t.Errorf("NewLaunchCode in the callback: %v", err)
		}
		fresh <- code
	})
	code, err := s.NewLaunchCode()
	if err != nil {
		t.Fatal(err)
	}
	s.redeemLaunchCode(code)
	done := make(chan launchOutcome, 1)
	go func() { done <- s.redeemLaunchCode(code) }()
	select {
	case o := <-done:
		if o != launchReused {
			t.Fatalf("second presentation: %v", o)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a callback that asks for a launch code deadlocked the token reset")
	}
	if c := <-fresh; c == "" {
		t.Fatal("the callback got no code")
	}

	// Setters racing with requests that read the same fields (run with -race).
	u, _ := url.Parse(ts.URL)
	origin := "http://" + u.Host
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			s.SetLaunchKey("k3y")
			s.SetShutdown(func() {})
			s.SetOnTokenReset(func() {})
		}
	}()
	for i := 0; i < 20; i++ {
		for _, p := range []string{"/api/launch-code", "/api/shutdown"} {
			req, _ := http.NewRequest(http.MethodPost, ts.URL+p, nil)
			req.Header.Set("X-Fleet-Launch-Key", "k3y")
			req.Header.Set("Origin", origin)
			if res, err := http.DefaultClient.Do(req); err == nil {
				res.Body.Close()
			}
		}
	}
	close(stop)
	wg.Wait()
}

// FND-0555: a link used in one console and again in the one that took over
// from it was used by two parties, and replaces the session token there too.
func TestUsedLaunchCodesAreHandedOver(t *testing.T) {
	t.Parallel()
	before, _ := newTestServer(t)
	after, _ := newTestServer(t)
	code, err := before.NewLaunchCode()
	if err != nil {
		t.Fatal(err)
	}
	if o := before.redeemLaunchCode(code); o != launchRedeemed {
		t.Fatalf("first use = %v", o)
	}
	state, err := json.Marshal(before.SpentLaunchCodes())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(state), code) {
		t.Fatal("the code itself is handed over")
	}
	var spent []SpentLaunchCode
	if err := json.Unmarshal(state, &spent); err != nil || len(spent) != 1 {
		t.Fatalf("handed over: %s, %v", state, err)
	}
	after.AddSpentLaunchCodes(spent)
	token := after.Token()
	if o := after.redeemLaunchCode(code); o != launchReused || after.Token() == token {
		t.Fatalf("second use in the new console = %v, token replaced: %v", o, after.Token() != token)
	}
	token = after.Token()
	if o := after.redeemLaunchCode(code); o != launchReused || after.Token() != token {
		t.Fatalf("third use = %v, token replaced again: %v", o, after.Token() != token)
	}
}
