// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Launch codes keep the session token out of the browser's command line.
//
// Opening the UI used to run `open`/`xdg-open http://…/?t=<token>`, and a
// process's arguments are visible to every user on the machine (ps,
// /proc/<pid>/cmdline): another local account could read the token and,
// with the Control or Terminal view on, act on the fleet. Now the browser is
// opened on `/?c=<code>`: a random code that works once, within
// launchCodeTTL. Loading the page with it puts the token into that page
// only (see handleIndex), and the page drops the code from the address bar.
//
// A code that was already used fails visibly ("this link was already used"),
// so if another account ever raced the browser to one, the operator sees it.
const (
	launchCodeTTL  = 30 * time.Second
	maxLaunchCodes = 32
	// spentCodeMemory is how long a redeemed code is remembered. It is well
	// past launchCodeTTL: a browser that starts slowly can present the code
	// after the other party redeemed it and after the code's own lifetime,
	// and that second presentation must still replace the token and say
	// "already used", not "expired".
	spentCodeMemory = 10 * time.Minute
	// maxSpentCodes bounds that memory; the oldest entries go first.
	maxSpentCodes = 1024
)

type launchCodes struct {
	mu    sync.Mutex
	codes map[[32]byte]time.Time // sha256(code) -> expiry
	// spent remembers redeemed codes for spentCodeMemory: one presented
	// again was used by two parties, so the session token is replaced.
	spent map[[32]byte]spentCode // keyed by sha256(code)

	// cbMu guards the Server's launchKey, onTokenReset and shutdownFn,
	// which their setters may change while requests read them.
	cbMu sync.RWMutex

	// live holds a cancel function for every API request in flight that
	// authenticated with the current session token. Replacing the token
	// cancels them all, so a stream opened with a token that leaked (a run's
	// output, a terminal, transfers) ends with it instead of running on
	// (FND-0009). liveMu is taken before tokenMu, never the other way round.
	liveMu  sync.Mutex
	live    map[uint64]context.CancelFunc
	liveSeq uint64
}

// spentCode is a redeemed launch code, remembered until forget. rotated is
// set once a second presentation has replaced the session token: the token
// that code handed out is dead by then, so later presentations are reported
// as reused but replace nothing (else anyone who saw the code could end the
// operator's session over and over).
type spentCode struct {
	forget  time.Time
	rotated bool
}

// SpentLaunchCode is a used launch code as one console hands it to the one
// that takes over from it: a hash, so it opens nothing.
type SpentLaunchCode struct {
	Hash    [32]byte  `json:"hash"`
	Forget  time.Time `json:"forget"`
	Rotated bool      `json:"rotated,omitempty"`
}

// maxSpentHandover bounds the used codes handed over; the latest go first.
const maxSpentHandover = 64

// SpentLaunchCodes returns the used launch codes this server remembers. The
// console that takes over needs them: a link used once here and once there was
// used by two parties, and the session token must be replaced then too.
func (s *Server) SpentLaunchCodes() []SpentLaunchCode {
	s.launch.mu.Lock()
	defer s.launch.mu.Unlock()
	out := make([]SpentLaunchCode, 0, len(s.launch.spent))
	for hash, sc := range s.launch.spent {
		out = append(out, SpentLaunchCode{Hash: hash, Forget: sc.forget, Rotated: sc.rotated})
	}
	slices.SortFunc(out, func(a, b SpentLaunchCode) int { return b.Forget.Compare(a.Forget) })
	return out[:min(len(out), maxSpentHandover)]
}

// AddSpentLaunchCodes makes the server remember codes used elsewhere.
func (s *Server) AddSpentLaunchCodes(codes []SpentLaunchCode) {
	s.launch.mu.Lock()
	defer s.launch.mu.Unlock()
	if s.launch.spent == nil {
		s.launch.spent = map[[32]byte]spentCode{}
	}
	latest := time.Now().Add(spentCodeMemory)
	for _, c := range codes[:min(len(codes), maxSpentHandover)] {
		if c.Forget.After(latest) {
			c.Forget = latest
		}
		s.launch.spent[c.Hash] = spentCode{forget: c.Forget, rotated: c.Rotated}
	}
}

// What redeeming a launch code found.
type launchOutcome int

const (
	launchInvalid  launchOutcome = iota // unknown or expired
	launchRedeemed                      // valid; it is now spent
	launchReused                        // already spent: the session token was replaced
)

// NewLaunchCode returns a one-time code that opens the UI with this
// server's session token, valid for launchCodeTTL.
func (s *Server) NewLaunchCode() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate launch code: %w", err)
	}
	code := base64.RawURLEncoding.EncodeToString(raw[:])
	s.launch.mu.Lock()
	defer s.launch.mu.Unlock()
	if s.launch.codes == nil {
		s.launch.codes = map[[32]byte]time.Time{}
	}
	now := time.Now()
	for k, exp := range s.launch.codes {
		if now.After(exp) {
			delete(s.launch.codes, k)
		}
	}
	if len(s.launch.codes) >= maxLaunchCodes {
		return "", fmt.Errorf("too many unused launch codes; wait %s", launchCodeTTL)
	}
	s.launch.codes[sha256.Sum256([]byte(code))] = now.Add(launchCodeTTL)
	return code, nil
}

// redeemLaunchCode consumes code and reports what it found. A caller that
// hands the session token out must use redeemLaunchCodeToken instead, which
// returns the token together with the outcome.
func (s *Server) redeemLaunchCode(code string) launchOutcome {
	outcome, _ := s.redeemLaunchCodeToken(code)
	return outcome
}

// redeemLaunchCodeToken consumes code. Codes are looked up by their hash, so
// the lookup reveals nothing about a valid code's bytes.
//
// For a valid code it also returns the session token, read under the same
// lock that a reused code takes to replace the token: whoever redeemed the
// code first gets the token as it was, never the replacement made because
// someone presented the code again (FND-0010).
//
// A code presented a second time was used by two parties: the browser it was
// opened for and something else on this machine that read it from the
// browser's command line (or the other way round). Whoever came first holds
// the session token, so it is replaced: the copy handed out stops working,
// and the operator, who sees "this link was already used", opens the console
// again with a fresh code. The token-reset callback runs after the lock is
// released, so it may call back into the launch-code API.
func (s *Server) redeemLaunchCodeToken(code string) (launchOutcome, string) {
	if code == "" || len(code) > 128 {
		return launchInvalid, ""
	}
	key := sha256.Sum256([]byte(code))
	outcome, token, after := s.redeemLocked(key, time.Now())
	if after != nil {
		after()
	}
	return outcome, token
}

func (s *Server) redeemLocked(key [32]byte, now time.Time) (launchOutcome, string, func()) {
	s.launch.mu.Lock()
	defer s.launch.mu.Unlock()
	if s.launch.spent == nil {
		s.launch.spent = map[[32]byte]spentCode{}
	}
	for k, sc := range s.launch.spent {
		if now.After(sc.forget) {
			delete(s.launch.spent, k)
		}
	}
	if sc, reused := s.launch.spent[key]; reused {
		if sc.rotated {
			return launchReused, "", nil
		}
		sc.rotated = true
		s.launch.spent[key] = sc
		return launchReused, "", s.swapToken()
	}
	exp, ok := s.launch.codes[key]
	if !ok {
		return launchInvalid, "", nil
	}
	delete(s.launch.codes, key)
	if now.After(exp) {
		return launchInvalid, "", nil
	}
	s.rememberSpentLocked(key, now)
	return launchRedeemed, s.Token(), nil
}

// rememberSpentLocked records a redeemed code for spentCodeMemory, dropping
// the entries closest to being forgotten when the memory is full.
func (s *Server) rememberSpentLocked(key [32]byte, now time.Time) {
	for len(s.launch.spent) >= maxSpentCodes {
		var oldest [32]byte
		var oldestAt time.Time
		first := true
		for k, sc := range s.launch.spent {
			if first || sc.forget.Before(oldestAt) {
				oldest, oldestAt, first = k, sc.forget, false
			}
		}
		delete(s.launch.spent, oldest)
	}
	s.launch.spent[key] = spentCode{forget: now.Add(spentCodeMemory)}
}

// rotateToken replaces the session token with a fresh one: every page and
// link that carried the old one stops working, every request still running
// on it (streams included) is cancelled, and every terminal session, all of
// them opened with the old token, is closed. Control runs keep going; only a
// holder of the new token can see their output.
func (s *Server) rotateToken() {
	s.swapToken()()
}

// swapToken puts a fresh session token in place and cancels the requests on
// the old one. It returns the rest of the rotation (closing terminals,
// telling the console), which the caller runs once it holds no lock.
func (s *Server) swapToken() func() {
	token, err := randomToken()
	if err != nil {
		// Without randomness, do not keep serving a token that leaked.
		token = ""
	}
	s.launch.liveMu.Lock()
	s.tokenMu.Lock()
	s.token = token
	s.tokenMu.Unlock()
	for id, cancel := range s.launch.live {
		cancel()
		delete(s.launch.live, id)
	}
	s.launch.liveMu.Unlock()
	return func() {
		if s.terminal != nil {
			// A shell the other party opened must not outlive the token it used.
			go s.terminal.closeAll(3 * time.Second)
		}
		if fn := s.tokenResetHook(); fn != nil {
			fn()
		}
	}
}

// SetOnTokenReset runs fn after a reused launch code replaced the session
// token (the console tells its operator, or its log). fn runs without any of
// the launch-code locks held.
func (s *Server) SetOnTokenReset(fn func()) {
	s.launch.cbMu.Lock()
	s.onTokenReset = fn
	s.launch.cbMu.Unlock()
}

func (s *Server) tokenResetHook() func() {
	s.launch.cbMu.RLock()
	defer s.launch.cbMu.RUnlock()
	return s.onTokenReset
}

// LaunchURL is the address that opens the UI in a browser without the
// session token: base is the server's root URL ("http://127.0.0.1:9445/")
// and view an optional view to land on ("files").
func LaunchURL(base, code, view string) string {
	u := strings.TrimSuffix(base, "/") + "/?c=" + code
	if view != "" {
		u += "#" + view
	}
	return u
}

// SetLaunchKey lets another process on this machine ask for launch codes:
// a POST to /api/launch-code carrying this key in X-Fleet-Launch-Key returns
// a fresh code. `fleet console open` uses it to open a console that runs in
// the background; the key lives in a 0600 file in the controller's data
// directory, never the session token, which stays in memory only.
func (s *Server) SetLaunchKey(key string) {
	s.launch.cbMu.Lock()
	s.launchKey = key
	s.launch.cbMu.Unlock()
}

// currentLaunchKey is the launch key, or "" when none is set.
func (s *Server) currentLaunchKey() string {
	s.launch.cbMu.RLock()
	defer s.launch.cbMu.RUnlock()
	return s.launchKey
}

// launchKeyOK reports whether provided is this server's launch key.
func (s *Server) launchKeyOK(provided string) bool {
	key := s.currentLaunchKey()
	return key != "" && provided != "" && subtle.ConstantTimeCompare([]byte(provided), []byte(key)) == 1
}

// handleLaunchCode answers POST /api/launch-code for a caller holding the
// launch key. It has the same loopback, Host and Origin checks as every
// other mutation.
func (s *Server) handleLaunchCode(w http.ResponseWriter, r *http.Request) {
	if !s.launchKeyRequestOK(w, r) {
		return
	}
	code, err := s.NewLaunchCode()
	if err != nil {
		http.Error(w, err.Error(), http.StatusTooManyRequests)
		return
	}
	writeJSON(w, map[string]string{"code": code})
}

// SetShutdown lets a process holding the launch key ask this server to stop
// (POST /api/shutdown): `fleet console stop` stops a background console that
// way, so the runs and terminals it started are ended cleanly, which a
// terminated process (on Windows, the only other way) cannot do.
func (s *Server) SetShutdown(fn func()) {
	s.launch.cbMu.Lock()
	s.shutdownFn = fn
	s.launch.cbMu.Unlock()
}

// handleShutdown answers POST /api/shutdown for a caller holding the launch
// key, with the same checks as /api/launch-code.
func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if !s.launchKeyRequestOK(w, r) {
		return
	}
	s.launch.cbMu.RLock()
	shutdown := s.shutdownFn
	s.launch.cbMu.RUnlock()
	if shutdown == nil {
		http.Error(w, "this console cannot be stopped this way", http.StatusNotImplemented)
		return
	}
	writeJSON(w, map[string]bool{"stopping": true})
	go shutdown()
}

// launchKeyRequestOK applies the checks every launch-key endpoint shares and
// answers the request itself when one fails.
func (s *Server) launchKeyRequestOK(w http.ResponseWriter, r *http.Request) bool {
	if !isLoopbackRequest(r) {
		http.Error(w, "forbidden: loopback only", http.StatusForbidden)
		return false
	}
	if !hostHeaderOK(r) {
		http.Error(w, "forbidden: bad host header", http.StatusForbidden)
		return false
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	if !originLoopback(r) || !originMatchesHost(r) {
		http.Error(w, "forbidden: bad origin", http.StatusForbidden)
		return false
	}
	if !s.launchKeyOK(r.Header.Get("X-Fleet-Launch-Key")) {
		http.Error(w, "unauthorized: missing or bad launch key", http.StatusUnauthorized)
		return false
	}
	return true
}

// activity tracks requests a person made, for a console that stops itself
// when nobody has used it for a while. Streams the page holds open and the
// overview's automatic refresh are not use.
type activity struct {
	last     atomic.Int64 // unix nanoseconds of the last request that counted
	inFlight atomic.Int64
}

// passivePaths are requests the page makes by itself. GET /api/runs, the
// page's poll of the run list while a command runs, is passive too (see
// countsAsUse); starting a run (POST /api/runs) is not.
var passivePaths = map[string]bool{
	"/api/progress":         true,
	"/api/overview":         true,
	"/api/transfers":        true,
	"/api/transfers/stream": true,
	"/api/runs/stream":      true,
	"/api/term/stream":      true,
	"/api/term":             true,
}

func (s *Server) trackActivity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, release := s.bindToToken(r)
		defer release()
		if !s.countsAsUse(r) {
			next.ServeHTTP(w, r)
			return
		}
		s.activity.inFlight.Add(1)
		defer func() {
			s.markUsed()
			s.activity.inFlight.Add(-1)
		}()
		s.markUsed()
		next.ServeHTTP(w, r)
	})
}

// countsAsUse reports whether r is something a person did with this
// session's credentials. Only those keep a background console alive: a
// request without the token (any local process, or a web page aiming at
// 127.0.0.1) must not be able to hold it open. Loading the page itself
// counts in handleIndex, once a launch code or the token is checked.
func (s *Server) countsAsUse(r *http.Request) bool {
	switch {
	case passivePaths[r.URL.Path]:
		return false
	case r.URL.Path == "/api/runs" && r.Method == http.MethodGet:
		return false
	case r.URL.Path == "/api/launch-code" || r.URL.Path == "/api/shutdown":
		return s.launchKeyOK(r.Header.Get("X-Fleet-Launch-Key"))
	case strings.HasPrefix(r.URL.Path, "/api/"):
		return s.tokenOK(r)
	}
	return false
}

func (s *Server) markUsed() { s.activity.last.Store(time.Now().UnixNano()) }

// bindToToken ties an API request that carries the current session token to
// that token: its context is cancelled when rotateToken replaces the token.
// The token is checked and the request registered under liveMu, which
// rotateToken holds while it swaps the token, so no request can pass the
// check with the old token and miss the cancellation. Other requests (the
// page, static files, launch-key calls) are returned unchanged.
func (s *Server) bindToToken(r *http.Request) (*http.Request, func()) {
	if !strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api/launch-code" || r.URL.Path == "/api/shutdown" {
		return r, func() {}
	}
	s.launch.liveMu.Lock()
	defer s.launch.liveMu.Unlock()
	if !s.tokenOK(r) {
		return r, func() {}
	}
	ctx, cancel := context.WithCancel(r.Context())
	if s.launch.live == nil {
		s.launch.live = map[uint64]context.CancelFunc{}
	}
	s.launch.liveSeq++
	id := s.launch.liveSeq
	s.launch.live[id] = cancel
	return r.WithContext(ctx), func() {
		s.launch.liveMu.Lock()
		delete(s.launch.live, id)
		s.launch.liveMu.Unlock()
		cancel()
	}
}

// IdleFor reports how long it has been since someone last used the UI
// (zero while a request of theirs, such as an upload, or a background
// transfer they started is still running).
// Before the first use it counts from when the server started.
func (s *Server) IdleFor() time.Duration {
	if s.activity.inFlight.Load() > 0 {
		return 0
	}
	last := s.activity.last.Load()
	if last == 0 {
		return 0 // not serving yet
	}
	return time.Since(time.Unix(0, last))
}
