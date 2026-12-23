// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package webui serves a localhost-only browser file manager for Cenvero Fleet.
// It binds 127.0.0.1 only, requires a per-process random token on every request,
// and rides the same authenticated SSH transport as the rest of the controller —
// it never opens a remote-reachable or unauthenticated surface.
package webui

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/pkg/proto"
)

// DefaultAddr is the default bind address for the web UI. Loopback only.
const DefaultAddr = "127.0.0.1:9445"

// Server is the localhost web file manager.
type Server struct {
	app *core.App
	// token is the session token; tokenMu guards it, since a reused launch
	// code replaces it while requests are being checked (see launch.go).
	tokenMu sync.RWMutex
	token   string
	hub     *progressHub
	// files is the remote read surface used for streaming downloads and
	// previews (the App itself outside tests).
	files remoteFiles
	// tree lists and deletes remote entries when a move removes its source
	// (the App itself when nil).
	tree remoteTree
	// guardSnap is a short-lived snapshot of the protected-path guard that
	// keeps the Local source away from the controller's config dir and key
	// files (see pathGuard in protect.go); serverKeys are the key paths of the
	// last complete read of the server records, serverKeysLoaded whether there
	// was one.
	guardMu          sync.Mutex
	guardAt          time.Time
	guardSnap        localGuard
	serverKeys       []string
	serverKeysLoaded bool
	// ownPathsOnly leaves otherConfigDirs out of the guard (CheckLocalPath).
	ownPathsOnly bool
	// guardIDs is the identity walk of the protected roots (guardIDsKey) the
	// snapshots share for identityTTL.
	guardIDs    *identitySet
	guardIDsKey string
	guardIDsAt  time.Time
	// bg tracks the transfers that run after their request returned (copy,
	// move, the remote leg of an upload): they count as use for IdleFor, and
	// Serve cancels them and waits for them when it stops.
	bg background
	// authorizer, when set, applies the RBAC token the UI was launched with
	// to reads the UI performs beyond file management (the Fleet overview).
	authorizer func(command string) error
	// operator is the audit attribution for actions the UI records itself.
	operator string
	// console, when set, powers the Control view (see console.go).
	console *console
	// terminal, when set, powers the Terminal view (see terminal.go).
	terminal *termHub
	// baseCtx is the server's lifetime; command runs are cancelled with it.
	baseCtx context.Context
	// launch holds the one-time codes that open the UI without putting the
	// session token on a browser's command line; launchKey lets another
	// local process ask for one (see launch.go).
	launch       launchCodes
	launchKey    string
	onTokenReset func()
	shutdownFn   func()
	// activity records when someone last used the UI (see IdleFor).
	activity activity
	// tickets are the one-time credentials for the loads that cannot send
	// the token in a header (see withTickets).
	tickets ticketStore
	// uploadLimit, when positive, replaces maxWebUploadBytes (tests).
	uploadLimit int64
}

// New builds a web UI server with a fresh random session token.
func New(app *core.App) (*Server, error) {
	token, err := randomToken()
	if err != nil {
		return nil, err
	}
	s := &Server{app: app, token: token, hub: newProgressHub()}
	if app != nil {
		s.files = app
	}
	return s, nil
}

// Token returns the per-process access token.
func (s *Server) Token() string {
	s.tokenMu.RLock()
	defer s.tokenMu.RUnlock()
	return s.token
}

// SetToken replaces the session token with one handed over from the
// process that served this UI before (so pages it opened keep working when
// a console moves to the background). It must look like a token this
// package generates: 64 hex characters.
func (s *Server) SetToken(token string) error {
	if len(token) != 64 {
		return errors.New("session token has the wrong length")
	}
	if _, err := hex.DecodeString(token); err != nil {
		return errors.New("session token is not hex")
	}
	s.tokenMu.Lock()
	s.token = token
	s.tokenMu.Unlock()
	return nil
}

// SetCommandAuthorizer installs an RBAC check for the read-only views the UI
// offers beyond file management. fn receives the CLI command the view is
// equivalent to ("server", "alerts", "tag") and returns an error to deny it.
func (s *Server) SetCommandAuthorizer(fn func(command string) error) { s.authorizer = fn }

// SetOperator sets the audit-log operator label (e.g. "token:<name>") used for
// entries the web UI writes itself.
func (s *Server) SetOperator(op string) { s.operator = strings.TrimSpace(op) }

// Listen binds addr (loopback only; DefaultAddr when empty) for Serve.
func Listen(addr string) (net.Listener, error) {
	if addr == "" {
		addr = DefaultAddr
	}
	if err := ensureLoopbackAddr(addr); err != nil {
		return nil, err
	}
	return net.Listen("tcp", addr)
}

// BaseURL is the root address of a UI served on l, without credentials.
func BaseURL(l net.Listener) string { return fmt.Sprintf("http://%s/", l.Addr()) }

// TokenURL is the address that opens the UI with the session token in it.
// It is for showing to the operator; open a browser with a launch code
// instead (see NewLaunchCode), so the token is not on its command line.
func (s *Server) TokenURL(l net.Listener) string { return BaseURL(l) + "?t=" + s.Token() }

// Serve serves the UI on listener until ctx is done, then lets requests in
// flight finish and stops what the browser started (command runs,
// terminals). onReady, when non-nil, runs once the server accepts
// connections.
func (s *Server) Serve(ctx context.Context, listener net.Listener, onReady func()) error {
	s.baseCtx = ctx
	s.activity.last.Store(time.Now().UnixNano())
	srv := s.httpServer()
	// Serve returns as soon as Shutdown starts, but Shutdown is what lets
	// in-flight requests (a save, an upload, a download) finish; shutdownDone
	// lets this method wait for it instead of returning under them.
	shutdownDone := make(chan struct{})
	go func() { // #nosec G118 -- server-lifecycle shutdown, not a request-scoped context
		defer close(shutdownDone)
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	if onReady != nil {
		// Fire once the accept loop is running so the browser doesn't race the
		// listener and get connection-refused.
		go func() {
			time.Sleep(350 * time.Millisecond)
			onReady()
		}()
	}
	err := srv.Serve(listener)
	if err == http.ErrServerClosed {
		<-shutdownDone // let in-flight requests drain (bounded by the timeout above)
	}
	if s.console != nil {
		// Interrupt every command still running from the browser and give it
		// a moment to exit cleanly before this process does.
		s.console.runs.cancelAll(runCancelGrace + time.Second)
	}
	if s.terminal != nil {
		s.terminal.closeAll(3 * time.Second)
	}
	// Stop the transfers the browser started: single-file legs stop at their
	// next chunk (and remove their spool files); folder legs cannot be
	// interrupted, so they get a bounded wait.
	s.bg.stop(backgroundStopGrace)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

// webIdleTimeout closes a keep-alive connection that has sent no request for
// this long, so a local process (static assets need no token) cannot hold
// connections open forever. There is deliberately no ReadTimeout or
// WriteTimeout: they cover a whole request or response, which would cut off
// large uploads, downloads and the event streams.
const webIdleTimeout = 2 * time.Minute

// httpServer is the http.Server Serve runs.
func (s *Server) httpServer() *http.Server {
	return &http.Server{
		Handler:           s.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       webIdleTimeout,
	}
}

// backgroundStopGrace bounds how long Serve waits for background transfers
// after cancelling them.
const backgroundStopGrace = 5 * time.Second

// errStopping refuses a transfer that would start while the server stops.
var errStopping = errors.New("the web UI is stopping; start the transfer again after it restarts")

// background runs transfers that outlive their request.
type background struct {
	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	stopped bool
}

// goBackground runs fn in its own goroutine with a context that Serve cancels
// when it stops. Until fn returns the UI counts as in use (see IdleFor).
func (s *Server) goBackground(fn func(ctx context.Context)) error {
	b := &s.bg
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return errStopping
	}
	if b.ctx == nil {
		b.ctx, b.cancel = context.WithCancel(context.Background()) // #nosec G118 -- server-lifetime context, cancelled by stop
	}
	ctx := b.ctx
	b.wg.Add(1)
	s.activity.inFlight.Add(1)
	b.mu.Unlock()
	go func() {
		defer func() {
			s.markUsed()
			s.activity.inFlight.Add(-1)
			b.wg.Done()
		}()
		fn(ctx)
	}()
	return nil
}

// stop refuses new background work, cancels what runs and waits for it up to
// grace. It reports whether everything finished.
func (b *background) stop(grace time.Duration) bool {
	b.mu.Lock()
	b.stopped = true
	cancel := b.cancel
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/app.js", s.staticAsset("app.js", "text/javascript"))
	mux.HandleFunc("/app.css", s.staticAsset("app.css", "text/css"))
	mux.HandleFunc("/theme.js", s.staticAsset("theme.js", "text/javascript"))
	mux.HandleFunc("/favicon.svg", s.staticAsset("favicon.svg", "image/svg+xml"))
	// xterm.js (MIT), vendored: loaded only when the Terminal view opens.
	mux.HandleFunc("/vendor/xterm.js", s.staticAsset("vendor/xterm.js", "text/javascript"))
	mux.HandleFunc("/vendor/xterm-addon-fit.js", s.staticAsset("vendor/xterm-addon-fit.js", "text/javascript"))
	mux.HandleFunc("/vendor/xterm-addon-webgl.js", s.staticAsset("vendor/xterm-addon-webgl.js", "text/javascript"))
	mux.HandleFunc("/vendor/xterm.css", s.staticAsset("vendor/xterm.css", "text/css"))

	mux.HandleFunc("/api/servers", s.guard(getOnly(s.handleServers)))
	mux.HandleFunc("/api/formats", s.guard(getOnly(s.handleFormats)))
	mux.HandleFunc("/api/list", s.guard(getOnly(s.handleList)))
	mux.HandleFunc("/api/upload", s.guard(s.handleUpload))
	mux.HandleFunc("/api/download", s.guard(getOnly(s.handleDownload)))
	mux.HandleFunc("/api/read", s.guard(getOnly(s.handleRead)))
	mux.HandleFunc("/api/checksum", s.guard(getOnly(s.handleChecksum)))
	mux.HandleFunc("/api/progress", s.guard(getOnly(s.handleProgress)))
	// Read-only views and transfer tracking. GET-only endpoints never change
	// state; the one mutation (cancel) is POST so the CSRF check covers it.
	mux.HandleFunc("/api/preview", s.guard(getOnly(s.handlePreview)))
	mux.HandleFunc("/api/overview", s.guard(getOnly(s.handleOverview)))
	mux.HandleFunc("/api/transfers", s.guard(getOnly(s.handleTransfers)))
	mux.HandleFunc("/api/transfers/stream", s.guard(getOnly(s.handleTransferStream)))
	mux.HandleFunc("/api/transfers/cancel", s.guard(postOnly(s.handleTransferCancel)))
	// Mutating endpoints are POST-only so the guard's Origin/CSRF check applies
	// (a state-changing GET would slip past it).
	mux.HandleFunc("/api/mkdir", s.guard(postOnly(s.handleMkdir)))
	mux.HandleFunc("/api/touch", s.guard(postOnly(s.handleTouch)))
	mux.HandleFunc("/api/write", s.guard(postOnly(s.handleWrite)))
	mux.HandleFunc("/api/rm", s.guard(postOnly(s.handleRemove)))
	mux.HandleFunc("/api/mv", s.guard(postOnly(s.handleMove)))
	mux.HandleFunc("/api/copy", s.guard(postOnly(s.handleCopy)))
	mux.HandleFunc("/api/move", s.guard(postOnly(s.handleMoveTransfer)))
	mux.HandleFunc("/api/compress", s.guard(postOnly(s.handleCompress)))
	mux.HandleFunc("/api/extract", s.guard(postOnly(s.handleExtract)))
	mux.HandleFunc("/api/chmod", s.guard(postOnly(s.handleChmod)))
	mux.HandleFunc("/api/duplicate", s.guard(postOnly(s.handleDuplicate)))
	// Control view: run any (non-interactive) fleet command as a child
	// process. Starting, cancelling and clearing runs are POSTs, so the CSRF
	// check covers them.
	mux.HandleFunc("/api/commands", s.guard(getOnly(s.handleCommands)))
	mux.HandleFunc("/api/runs", s.guard(s.handleRuns))
	mux.HandleFunc("/api/runs/stream", s.guard(getOnly(s.handleRunStream)))
	mux.HandleFunc("/api/runs/cancel", s.guard(postOnly(s.handleRunCancel)))
	mux.HandleFunc("/api/runs/clear", s.guard(postOnly(s.handleRunsClear)))
	// Terminal view: interactive `fleet ssh` sessions under a pseudo-terminal.
	// Everything that changes a session (open, input, resize, close) is a
	// same-origin POST.
	mux.HandleFunc("/api/term", s.guard(getOnly(s.handleTermSessions)))
	mux.HandleFunc("/api/term/open", s.guard(postOnly(s.handleTermOpen)))
	mux.HandleFunc("/api/term/stream", s.guard(getOnly(s.handleTermStream)))
	mux.HandleFunc("/api/term/input", s.guard(postOnly(s.handleTermInput)))
	mux.HandleFunc("/api/term/resize", s.guard(postOnly(s.handleTermResize)))
	mux.HandleFunc("/api/term/close", s.guard(postOnly(s.handleTermClose)))
	// Launch codes for `fleet console open`: authenticated by the launch key,
	// not the session token (see launch.go).
	mux.HandleFunc("/api/launch-code", s.handleLaunchCode)
	mux.HandleFunc("/api/shutdown", s.handleShutdown)
	return securityHeaders(s.withTickets(s.trackActivity(gzipHandler(mux))))
}

// ticketPath mints one-time tickets (see withTickets).
const ticketPath = "/api/ticket"

// ticketTTL is how long an unused ticket stays valid, and maxTickets how many
// may be outstanding at once.
const (
	ticketTTL  = time.Minute
	maxTickets = 256
)

// ticketPaths are the GET endpoints a ticket can open: the loads a browser
// makes without a way to send the X-Fleet-Token header (a download link, an
// image preview, EventSource streams).
var ticketPaths = map[string]bool{
	"/api/download":         true,
	"/api/preview":          true,
	"/api/progress":         true,
	"/api/transfers/stream": true,
	"/api/runs/stream":      true,
	"/api/term/stream":      true,
}

// ticket is one outstanding ticket: the endpoint it opens, the session token
// it stands for, and when it expires.
type ticket struct {
	path    string
	token   string
	expires time.Time
}

// ticketStore holds the outstanding tickets, keyed by their SHA-256.
type ticketStore struct {
	mu sync.Mutex
	m  map[[32]byte]ticket
}

var errTooManyTickets = errors.New("too many unused tickets; try again in a minute")

// issue returns a fresh ticket for path, standing for token.
func (ts *ticketStore) issue(path, token string, now time.Time) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	code := hex.EncodeToString(raw[:])
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.m == nil {
		ts.m = map[[32]byte]ticket{}
	}
	for k, t := range ts.m {
		if !now.Before(t.expires) {
			delete(ts.m, k)
		}
	}
	if len(ts.m) >= maxTickets {
		return "", errTooManyTickets
	}
	ts.m[sha256.Sum256([]byte(code))] = ticket{path: path, token: token, expires: now.Add(ticketTTL)}
	return code, nil
}

// redeem spends code and returns the token it stands for, if code is an
// unexpired ticket for path. A ticket works once, whatever the outcome.
func (ts *ticketStore) redeem(code, path string, now time.Time) (string, bool) {
	key := sha256.Sum256([]byte(code))
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.m[key]
	if !ok {
		return "", false
	}
	delete(ts.m, key)
	if t.path != path || !now.Before(t.expires) {
		return "", false
	}
	return t.token, true
}

// withTickets lets the loads that cannot send the X-Fleet-Token header
// authenticate with a one-time ticket instead of the session token in the
// URL, where the browser can keep it (download history, a copied link).
//
// POST /api/ticket?path=<endpoint> (token and same-origin checked like any
// mutation) returns {"ticket": "..."}; a GET to that endpoint with
// ?ticket=<it> within ticketTTL is then let in once. The ticket is redeemed
// here, before anything else looks at the request, and stands in for the
// token it was issued under: every later check sees that token, so a ticket
// issued before the token was replaced no longer works, and a stream it
// opened is cancelled with the token's other requests. Minting is served
// here too, outside trackActivity, so a page renewing its streams does not
// count as someone using the console.
//
// These endpoints no longer take ?t=<token> (see presentedToken).
func (s *Server) withTickets(next http.Handler) http.Handler {
	mint := s.guard(postOnly(s.handleTicket))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ticketPath {
			mint(w, r)
			return
		}
		q := r.URL.Query()
		if code := q.Get("ticket"); code != "" && r.Method == http.MethodGet &&
			r.Header.Get("X-Fleet-Token") == "" {
			if token, ok := s.tickets.redeem(code, r.URL.Path, time.Now()); ok && token != "" {
				r = r.Clone(r.Context())
				r.Header.Set("X-Fleet-Token", token)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// handleTicket mints a ticket for the endpoint named by ?path=.
func (s *Server) handleTicket(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if !ticketPaths[p] {
		http.Error(w, "no ticket is needed for that path", http.StatusBadRequest)
		return
	}
	// The ticket stands for the token this request presented (guard checked
	// it), not whatever the token is now: one replaced in between must not
	// be handed to the holder of the old one.
	token := presentedToken(r)
	if token == "" {
		http.Error(w, "unauthorized: missing or bad token", http.StatusUnauthorized)
		return
	}
	code, err := s.tickets.issue(p, token, time.Now())
	if errors.Is(err, errTooManyTickets) {
		writeJSONStatus(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, map[string]any{"ticket": code, "expires_in": int(ticketTTL / time.Second)})
}

// maxWebUploadBytes caps a single browser upload spooled to the controller's
// temp dir, so a runaway request can't fill the disk. Large transfers should
// use the `fleet file upload` CLI instead.
const maxWebUploadBytes = 64 << 30 // 64 GiB

// maxEditBytes caps the in-browser text editor: files larger than this are
// rejected for read/write so the editor stays a lightweight text tool, not a
// way to slurp huge files into memory.
const maxEditBytes = 2 << 20 // 2 MiB

// securityHeaders sets conservative headers on every response: no caching of the
// token-bearing page, no framing/clickjacking, no MIME sniffing, and a strict
// same-origin CSP (the UI only loads its own /app.css, /app.js and /api/*).
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", contentSecurityPolicy(""))
		// Isolate the page from other origins' windows and keep its responses
		// (file bytes, previews, JSON) from being embedded cross-origin.
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		next.ServeHTTP(w, r)
	})
}

// contentSecurityPolicy is the page's strict CSP. styleNonce, when set, also
// admits <style> elements carrying that per-load nonce: xterm.js (the Terminal
// view) builds its colour and size rules that way. Scripts stay 'self' only.
func contentSecurityPolicy(styleNonce string) string {
	style := "style-src 'self'"
	if styleNonce != "" {
		style += " 'nonce-" + styleNonce + "'"
	}
	return "default-src 'none'; img-src 'self' data:; " + style + "; script-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
}

// styleNoncePlaceholder in index.html is replaced with a fresh nonce on every
// page load.
const styleNoncePlaceholder = "__FLEET_STYLE_NONCE__"

// launchTokenPlaceholder and launchStatePlaceholder in index.html carry a
// redeemed launch code's session token and the code's outcome ("ok", or
// "used" for one that is unknown, expired or already used).
const (
	launchTokenPlaceholder = "__FLEET_LAUNCH_TOKEN__" // #nosec G101 -- a template placeholder, not a credential
	launchStatePlaceholder = "__FLEET_LAUNCH_STATE__"
)

// postOnly rejects non-POST requests, used for state-changing endpoints so the
// guard's POST-gated Origin/CSRF check actually covers them.
func postOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		next(w, r)
	}
}

// getOnly rejects anything but GET for read-only endpoints. Every read-only
// API route is wrapped in it (only /api/runs and /api/upload check their
// methods themselves), so no read endpoint can be driven by a non-GET method
// that the guard's POST-only Origin check would not see.
func getOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		next(w, r)
	}
}

// guard enforces loopback origin + token on every API request.
func (s *Server) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackRequest(r) {
			http.Error(w, "forbidden: loopback only", http.StatusForbidden)
			return
		}
		// Anti-DNS-rebinding: even on a loopback connection, the browser's target
		// Host must be localhost / a loopback IP — not an attacker domain that
		// resolved to 127.0.0.1.
		if !hostHeaderOK(r) {
			http.Error(w, "forbidden: bad host header", http.StatusForbidden)
			return
		}
		if !s.tokenOK(r) {
			http.Error(w, "unauthorized: missing or bad token", http.StatusUnauthorized)
			return
		}
		// CSRF: state-changing requests must originate from a loopback page —
		// and, when the browser names the origin, from THIS page (same host
		// and port), not some other local web app that learned nothing but
		// could still try a blind POST.
		if r.Method == http.MethodPost && (!originLoopback(r) || !originMatchesHost(r)) {
			http.Error(w, "forbidden: bad origin", http.StatusForbidden)
			return
		}
		next(w, r)
		// Every mutating endpoint is a POST, so this is the one place that
		// catches them all — including /api/upload, which enforces POST itself
		// rather than going through postOnly. Without this a create/delete could
		// stay invisible (or a deleted file keep showing) for the cache TTL.
		// Terminal keystrokes and Control runs are skipped: they change files,
		// if at all, long after the POST returns, so flushing here would only
		// empty the cache on every key typed. Minting a ticket changes no file.
		if r.Method == http.MethodPost && r.URL.Path != ticketPath && !strings.HasPrefix(r.URL.Path, "/api/term/") && !strings.HasPrefix(r.URL.Path, "/api/runs") {
			listCache.invalidate()
		}
	}
}

// presentedToken is the session token a request carries: the X-Fleet-Token
// header, else ?t=. A GET of an API endpoint must not carry the token in its
// URL, which is where a browser would keep it (FND-0281).
func presentedToken(r *http.Request) string {
	if provided := r.Header.Get("X-Fleet-Token"); provided != "" {
		return provided
	}
	if strings.HasPrefix(r.URL.Path, "/api/") && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		return ""
	}
	return r.URL.Query().Get("t")
}

func (s *Server) tokenOK(r *http.Request) bool {
	provided := presentedToken(r)
	if provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(s.Token())) == 1
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if !isLoopbackRequest(r) {
		http.Error(w, "forbidden: loopback only", http.StatusForbidden)
		return
	}
	if !hostHeaderOK(r) {
		http.Error(w, "forbidden: bad host header", http.StatusForbidden)
		return
	}
	var raw [18]byte
	if _, err := rand.Read(raw[:]); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	nonce := base64.RawURLEncoding.EncodeToString(raw[:])
	// A launch code (see launch.go) puts the session token into this one
	// page, so the browser never needed it on its command line. A code that
	// is unknown, expired or already used is reported to the page, which
	// says so instead of quietly reusing a stored token.
	launchToken, launchState := "", ""
	if code := r.URL.Query().Get("c"); code != "" {
		// The token is the one read together with the outcome, under
		// launch.mu, so a reuse racing this request cannot hand out the
		// token it just replaced (FND-0010).
		outcome, token := s.redeemLaunchCodeToken(code)
		switch outcome {
		case launchRedeemed:
			launchToken, launchState = token, "ok"
			s.markUsed()
		case launchReused:
			launchState = "reset"
		default:
			launchState = "used"
		}
	} else if s.tokenOK(r) {
		s.markUsed()
	}
	page := bytes.Replace(indexHTML, []byte(styleNoncePlaceholder), []byte(nonce), 1)
	page = bytes.Replace(page, []byte(launchTokenPlaceholder), []byte(launchToken), 1)
	page = bytes.Replace(page, []byte(launchStatePlaceholder), []byte(launchState), 1)
	w.Header().Set("Content-Security-Policy", contentSecurityPolicy(nonce))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(page) // #nosec G705 -- the embedded page; the values put in are this server's own nonce, token and state word
}

// staticAsset serves an embedded asset. A name that is not embedded is a
// programming error, reported when the routes are built rather than served
// as an empty page.
func (s *Server) staticAsset(name, contentType string) http.HandlerFunc {
	data, err := assets.ReadFile("assets/" + name)
	if err != nil {
		panic(fmt.Sprintf("webui: embedded asset %q is missing: %v", name, err))
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackRequest(r) || !hostHeaderOK(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", contentType+"; charset=utf-8")
		_, _ = w.Write(data)
	}
}

// handleServers describes the Local source and every managed server. The
// server list is the same fleet inventory the overview shows, so it needs
// the same "server" permission; without it only Local is described, with
// servers_denied saying why (the Local pane keeps working).
func (s *Server) handleServers(w http.ResponseWriter, r *http.Request) {
	var servers []core.ServerRecord
	denied := ""
	if err := s.authorize("server"); err != nil {
		denied = err.Error()
	} else {
		servers, err = s.app.ListServers()
		if err != nil {
			writeError(w, err)
			return
		}
	}
	type sourceInfo struct {
		Name            string               `json:"name"`
		Reachable       bool                 `json:"reachable"`
		Mode            string               `json:"mode,omitempty"`
		OS              string               `json:"os"`
		PathStyle       core.TargetPathStyle `json:"path_style"`
		InitialRoot     string               `json:"initial_root"`
		BrowseRoot      string               `json:"browse_root"`
		CaseInsensitive bool                 `json:"case_insensitive"`
	}
	localStart := s.initialLocalRoot()
	localCaseInsensitive, err := core.LocalPathCaseInsensitive(localStart)
	if err != nil {
		writeError(w, err)
		return
	}
	out := struct {
		Local         sourceInfo   `json:"local"`
		Servers       []sourceInfo `json:"servers"`
		ServersDenied string       `json:"servers_denied,omitempty"`
	}{
		ServersDenied: denied,
		Local: sourceInfo{
			Reachable:       true,
			OS:              runtime.GOOS,
			PathStyle:       core.NativePathStyle(),
			InitialRoot:     localStart,
			BrowseRoot:      core.NativePathStyle().DefaultRoot(),
			CaseInsensitive: localCaseInsensitive,
		},
		Servers: make([]sourceInfo, 0, len(servers)),
	}
	for _, srv := range servers {
		if defaults, defaultsErr := s.app.FileTransferDefaultsFor(srv.Name); defaultsErr == nil {
			srv.FileTransfer.RemoteDir = defaults.RemoteDir
		}
		out.Servers = append(out.Servers, sourceInfo{
			Name:            srv.Name,
			Reachable:       srv.Observed.Reachable,
			Mode:            string(srv.Mode),
			OS:              srv.Observed.OS,
			PathStyle:       core.TargetPathStyleForServer(srv),
			InitialRoot:     core.InitialRemotePath(srv),
			BrowseRoot:      core.RemotePathBoundary(srv),
			CaseInsensitive: core.TargetPathStyleForServer(srv).IsWindows(),
		})
	}
	writeJSON(w, out)
}

// handleFormats lists the archive formats the controller supports, so the
// Compress dialog can offer them without hard-coding the set in the frontend.
func (s *Server) handleFormats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, core.ArchiveFormats())
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	server := r.URL.Query().Get("server")
	dir := r.URL.Query().Get("path")
	showHidden := r.URL.Query().Get("hidden") == "1" || r.URL.Query().Get("hidden") == "true"
	hs := "0"
	if showHidden {
		hs = "1"
	}
	if server == "" {
		// Refuse protected locations before the cache is even consulted.
		clean, err := s.cleanLocal(dir)
		if err != nil {
			writeError(w, err)
			return
		}
		dir = clean
	}
	cacheKey := server + "\x00" + dir + "\x00" + hs
	if result, ok := listCache.get(cacheKey); ok {
		writeJSON(w, result)
		return
	}
	if server == "" {
		result, err := listLocalDir(dir, showHidden)
		if err != nil {
			writeError(w, err)
			return
		}
		listCache.put(cacheKey, result)
		writeJSON(w, result)
		return
	}
	result, err := s.app.ListRemoteDirHidden(server, dir, showHidden)
	if err != nil {
		writeError(w, err)
		return
	}
	listCache.put(cacheKey, result)
	writeJSON(w, result)
}

// initialLocalPath returns a valid controller-native starting directory. The
// current working directory is preferable to a filesystem-wide root; if it is
// unavailable, fall back to the native path style's default root.
func initialLocalPath() string {
	if cwd, err := os.Getwd(); err == nil {
		if clean := filepath.Clean(cwd); filepath.IsAbs(clean) {
			return clean
		}
	}
	return core.NativePathStyle().DefaultRoot()
}

// cleanLocalPath validates a controller-side path: it must be absolute, and is
// returned in cleaned form. An empty path starts in the controller's native
// working directory rather than assuming a POSIX root on every host. Relative
// paths are rejected so browser input cannot be resolved implicitly.
// errDotComponent refuses a Local mutation whose raw path has a "." or ".."
// component. Such a path is never cleaned into a different target: after
// cleaning, "/x/a/.." would silently become "/x" and a delete meant for "a"
// would remove its parent. The agent refuses the same paths for servers.
var errDotComponent = errors.New(`invalid path: "." and ".." components are not allowed; give the full path`)

// errEmptyMutationPath refuses a Local mutation with no path. cleanLocalPath
// maps "" to the starting directory, which is right for browsing but must
// never make a delete or move act on the working directory.
var errEmptyMutationPath = errors.New("invalid path: a path is required")

// validateLocalMutationPath checks the RAW path of a Local operation that
// creates, replaces, moves or removes something, before any cleaning.
func validateLocalMutationPath(p string) error {
	if strings.TrimSpace(p) == "" {
		return errEmptyMutationPath
	}
	start := 0
	for i := 0; i <= len(p); i++ {
		if i < len(p) && p[i] != '/' && !os.IsPathSeparator(p[i]) {
			continue
		}
		if part := p[start:i]; part == "." || part == ".." {
			return fmt.Errorf("%w (%q)", errDotComponent, p)
		}
		start = i + 1
	}
	return nil
}

func cleanLocalPath(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		p = initialLocalPath()
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("path must be absolute")
	}
	return filepath.Clean(p), nil
}

// targetPathStyle selects lexical path operations from managed-node metadata.
// It deliberately never infers a remote style from the controller OS.
func (s *Server) targetPathStyle(server string) (core.TargetPathStyle, error) {
	if server == "" {
		return core.NativePathStyle(), nil
	}
	record, err := s.app.GetServer(server)
	if err != nil {
		return "", err
	}
	return core.TargetPathStyleForServer(record), nil
}

// validatePathComponent keeps the backend-authoritative name-only contract while
// sharing the exact target rules with core transfers and the TUI.
func validatePathComponent(style core.TargetPathStyle, name string) error {
	return core.ValidateTargetPathComponent(style, name)
}

// nameOnlyPath validates name using the source pane's path style and joins it
// to an absolute directory without allowing the name to replace that directory.
func (s *Server) nameOnlyPath(server, dir, name string) (string, error) {
	style, err := s.targetPathStyle(server)
	if err != nil {
		return "", err
	}
	if err := validatePathComponent(style, name); err != nil {
		return "", err
	}
	if server == "" {
		clean, err := s.cleanLocalWrite(dir)
		if err != nil {
			return "", err
		}
		joined := filepath.Join(clean, name)
		if err := s.pathGuard().check(joined); err != nil {
			return "", err
		}
		return joined, nil
	}
	clean := style.Clean(dir)
	if !style.IsAbs(clean) {
		return "", fmt.Errorf("dir must be an absolute path")
	}
	return style.Join(clean, name), nil
}

// remoteEntry looks name up in a remote directory. The listing includes hidden
// files and honours the target's case sensitivity, so a dotfile the browser is
// not showing, or `README` vs `readme` on a case-insensitive server, counts.
func (s *Server) remoteEntry(server, dir, name string) (proto.FileEntry, bool, error) {
	style, err := s.targetPathStyle(server)
	if err != nil {
		return proto.FileEntry{}, false, err
	}
	list, err := s.app.ListRemoteDirHidden(server, style.Clean(dir), true)
	if err != nil {
		return proto.FileEntry{}, false, err
	}
	fold := list.CaseInsensitive != nil && *list.CaseInsensitive
	for _, e := range list.Entries {
		if e.Name == name || (fold && strings.EqualFold(e.Name, name)) {
			return e, true, nil
		}
	}
	return proto.FileEntry{}, false, nil
}

func existsMessage(e proto.FileEntry) string {
	if e.IsDir {
		return fmt.Sprintf("a folder named %q already exists there", e.Name)
	}
	return fmt.Sprintf("%q already exists there", e.Name)
}

// listCacheTTL is deliberately short: it exists only to collapse the burst of
// duplicate /api/list calls the UI makes when a pane repaints, not to serve
// stale data. listCacheMaxEntries hard-caps memory — the cache key embeds the
// operator-supplied `path`, so without a ceiling a session that browses many
// directories would grow the map for the life of the process.
const (
	listCacheTTL        = 400 * time.Millisecond
	listCacheMaxEntries = 512
)

type listCacheEntry struct {
	result  proto.FileListResult
	expires time.Time
}

// dirListCache is a bounded, self-evicting TTL cache for directory listings.
// Only successful listings are cached: caching an error would replay a transient
// SSH failure for the whole TTL window.
type dirListCache struct {
	mu      sync.Mutex
	entries map[string]listCacheEntry
}

var listCache = &dirListCache{entries: make(map[string]listCacheEntry)}

func (c *dirListCache) get(key string) (proto.FileListResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return proto.FileListResult{}, false
	}
	if !time.Now().Before(e.expires) {
		// Drop on access so expired keys cannot accumulate indefinitely.
		delete(c.entries, key)
		return proto.FileListResult{}, false
	}
	return e.result, true
}

func (c *dirListCache) put(key string, result proto.FileListResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for k, e := range c.entries {
		if !now.Before(e.expires) {
			delete(c.entries, k)
		}
	}
	// If a burst of distinct live keys still exceeds the cap, evict until under
	// it. Map iteration order is randomized, so this is an arbitrary-victim
	// policy — acceptable for a 400ms cache, and it bounds memory absolutely.
	for k := range c.entries {
		if len(c.entries) < listCacheMaxEntries {
			break
		}
		delete(c.entries, k)
	}
	c.entries[key] = listCacheEntry{result: result, expires: now.Add(listCacheTTL)}
}

// invalidate clears the whole cache after any mutating request. A mutation can
// affect a directory other than the one named (a copy/move touches its
// destination, possibly on another server), so clearing everything is correct
// where per-key invalidation would miss those.
func (c *dirListCache) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
}

// gzipHandler compresses responses when the client accepts gzip and the
// response is cacheable or JSON, cutting static-asset and API-list transfer
// ~70%.
func gzipHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet {
			next.ServeHTTP(w, r)
			return
		}
		if r.URL.Path != "/app.js" && r.URL.Path != "/app.css" && r.URL.Path != "/api/list" && !strings.HasPrefix(r.URL.Path, "/vendor/") {
			next.ServeHTTP(w, r)
			return
		}
		gw := gzip.NewWriter(w)
		defer gw.Close()
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		next.ServeHTTP(&gzipResponseWriter{ResponseWriter: w, Writer: gw}, r)
	})
}

type gzipResponseWriter struct {
	http.ResponseWriter
	Writer *gzip.Writer
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) { return g.Writer.Write(b) }

// Flush keeps the wrapper transparent to streaming handlers: without it the
// embedded ResponseWriter's Flush would push the compressor's *unflushed* buffer
// nowhere, so a streaming response wrapped in gzip would stall. Flushing the
// gzip writer first guarantees the bytes reach the client.
func (g *gzipResponseWriter) Flush() {
	_ = g.Writer.Flush()
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets net/http (and ResponseController) reach the underlying writer for
// capabilities this wrapper does not implement.
func (g *gzipResponseWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

// resolveLocalWritePath canonicalizes a local write/create target so an attacker
// cannot use a symlinked INTERMEDIATE directory to redirect the create/truncate
// outside the path the user actually named. O_NOFOLLOW only guards the FINAL
// component: an open of "/pane/sub/file" still TRAVERSES a symlinked "sub", so a
// symlink planted (or swapped in via TOCTOU) on the parent chain could land the
// write somewhere else entirely while the final-component O_NOFOLLOW check still
// passes.
//
// We mirror the agent's validateWriteTarget approach: resolve the PARENT
// directory's symlinks with EvalSymlinks and rejoin the final component onto the
// canonical real parent, so the bytes are written at the deterministic resolved
// location rather than wherever a symlink swapped in mid-flight points. This
// deliberately does NOT reject legitimate OS-level symlinks in the chain (e.g.
// macOS "/var" -> "/private/var", or "/tmp"): those resolve to a stable real
// directory, which is exactly what we open. Its one caller, handleTouch, opens
// the result with O_CREATE|O_EXCL, which refuses an existing final component,
// a symlink included.
//
// This narrows the window but does not close it: the result is a path string,
// and the open resolves the real parent again by name, so a parent swapped
// between this call and the open is still followed. Closing that needs a
// descriptor-based create (os.Root), as the atomic writers in core use.
//
// `clean` must be an absolute, filepath.Clean-ed path (from cleanLocalPath or a
// filepath.Join of validated inputs). If the parent does not yet exist (so its
// symlinks can't be resolved), the lexical parent is used unchanged — there is
// no existing symlink there to follow, and the subsequent open will create or
// fail against plain components.
func resolveLocalWritePath(clean string) string {
	parent := filepath.Dir(clean)
	realParent := parent
	if resolved, err := filepath.EvalSymlinks(parent); err == nil {
		realParent = resolved
	}
	return filepath.Join(realParent, filepath.Base(clean))
}

// listLocalDir reads a directory on the controller and returns it in the same
// JSON shape as a remote listing, so the frontend renders Local and server panes
// identically. Dotfiles are hidden unless showHidden is set.
func listLocalDir(dir string, showHidden bool) (proto.FileListResult, error) {
	clean, err := cleanLocalPath(dir)
	if err != nil {
		return proto.FileListResult{}, err
	}
	// Security: listing any operator-chosen directory is this file manager's
	// purpose (loopback + per-process token + Host check); handleList has
	// already refused protected locations via cleanLocal.
	// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; protected controller paths are refused by cleanLocal/cleanLocalWrite before this, and acting on operator-chosen local paths is its purpose
	ents, err := os.ReadDir(clean)
	if err != nil {
		return proto.FileListResult{}, err
	}
	caseInsensitive, err := core.LocalPathCaseInsensitive(clean)
	if err != nil {
		return proto.FileListResult{}, err
	}
	out := proto.FileListResult{Path: clean, Entries: make([]proto.FileEntry, 0, len(ents)), CaseInsensitive: &caseInsensitive}
	for _, de := range ents {
		name := de.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue // entry vanished between ReadDir and Info; skip it
		}
		entryType := proto.FileEntryTypeRegular
		if de.IsDir() {
			entryType = proto.FileEntryTypeDirectory
		} else if info.Mode()&os.ModeSymlink != 0 {
			entryType = proto.FileEntryTypeSymlink
		} else if !info.Mode().IsRegular() {
			entryType = proto.FileEntryTypeOther
		}
		out.Entries = append(out.Entries, proto.FileEntry{
			Name:      name,
			Path:      filepath.Join(clean, name),
			Size:      info.Size(),
			Mode:      uint32(info.Mode()),
			Type:      entryType,
			IsDir:     de.IsDir(),
			IsSymlink: info.Mode()&os.ModeSymlink != 0,
			ModTime:   info.ModTime(),
		})
	}
	return out, nil
}

// handleTransfer drives a copy or move between any two sources, tracked by the
// progress hub like an upload. A source is Local (the controller filesystem)
// when its server name is empty, else a managed server. move=true deletes the
// source after a successful copy. Routing covers all four combinations:
//
//	server→server : CopyFile/CopyDir   (move → MoveFile/MoveDir)
//	local →server : UploadFile/UploadDir (move → upload, then remove local src)
//	server→local  : DownloadFile/DownloadDir (move → download, then RemoteDelete)
//	local →local  : os copy of file/tree (move → os.Rename)
func (s *Server) handleTransfer(w http.ResponseWriter, r *http.Request, move bool) {
	q := r.URL.Query()
	srcServer, srcPath := q.Get("srcServer"), q.Get("srcPath")
	dstServer, dstPath := q.Get("dstServer"), q.Get("dstPath")
	recursive := q.Get("recursive") == "1" || q.Get("recursive") == "true"
	if srcPath == "" || dstPath == "" {
		http.Error(w, "srcPath and dstPath are required", http.StatusBadRequest)
		return
	}
	srcLocal := srcServer == ""
	dstLocal := dstServer == ""
	// Validate local endpoints up front so a bad path fails fast (and cleanly).
	// Both ends are checked as whole trees whatever the recursive flag says:
	// local copies and moves act on directories regardless, and a merge into a
	// directory that contains a protected root could plant files in it. The
	// tree check on dst also covers a single-file download onto an existing
	// directory, which lands at dst/<name>: that path can only be protected if
	// dst is inside or contains a protected root.
	if srcLocal {
		clean, err := s.cleanLocalTree(srcPath)
		if err != nil {
			writeError(w, err)
			return
		}
		srcPath = clean
	}
	if dstLocal {
		clean, err := s.cleanLocalTree(dstPath)
		if err != nil {
			writeError(w, err)
			return
		}
		dstPath = clean
		if err := core.ValidateTargetPath(core.NativePathStyle(), dstPath); err != nil {
			writeError(w, err)
			return
		}
	} else {
		style, err := s.targetPathStyle(dstServer)
		if err != nil {
			writeError(w, err)
			return
		}
		dstPath = style.Clean(dstPath)
		if err := core.ValidateTargetPath(style, dstPath); err != nil {
			writeError(w, err)
			return
		}
	}

	if srcLocal && dstLocal {
		if err := refuseLocalCopyIntoItself(srcPath, dstPath); err != nil {
			badRequest(w, err)
			return
		}
		if move {
			// The rename below would replace what is there; /api/mv refuses
			// the same, so a move between Local panes does too.
			if err := refuseLocalRenameOver(srcPath, dstPath); err != nil {
				writeJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": "exists"})
				return
			}
		}
	}

	kind := "copy"
	if move {
		kind = "move"
	}
	id, err := s.hub.startMeta(transferMeta{
		Kind:      kind,
		Label:     s.displayBase(srcServer, srcPath),
		SrcServer: srcServer,
		SrcPath:   srcPath,
		DstServer: dstServer,
		DstPath:   dstPath,
	})
	if err != nil {
		writeError(w, err)
		return
	}
	if err := s.goBackground(func(ctx context.Context) {
		prog := func(u core.ProgressUpdate) { s.hub.update(id, u) }
		var err error
		switch {
		case !srcLocal && !dstLocal: // server → server
			err = s.transferServerToServer(srcServer, srcPath, dstServer, dstPath, recursive, move, prog)
		case srcLocal && !dstLocal: // local → server (upload)
			err = s.transferLocalToServer(ctx, srcPath, dstServer, dstPath, recursive, move, prog)
		case !srcLocal && dstLocal: // server → local (download)
			err = s.transferServerToLocal(ctx, srcServer, srcPath, dstPath, recursive, move, prog)
		default: // local → local
			err = transferLocalToLocal(srcPath, dstPath, move)
		}
		// Recorded before the transfer reports done, so whoever waits for it
		// finds the audit entry written.
		s.recordTransfer(kind, srcServer, srcPath, dstServer, dstPath, err)
		s.hub.finish(id, err)
	}); err != nil {
		s.hub.finish(id, err)
		writeError(w, err)
		return
	}
	writeJSON(w, map[string]string{"id": id})
}

// errCopyIntoItself refuses a Local-to-Local copy or move of a folder into
// itself or one of its own subfolders, which would never end.
var errCopyIntoItself = errors.New("cannot copy or move a folder into itself or one of its own subfolders")

// refuseLocalCopyIntoItself refuses dst when src is a directory and dst is src
// or lies inside it, under any spelling: symlinks are resolved and every
// existing ancestor of dst is compared with src by file identity.
func refuseLocalCopyIntoItself(src, dst string) error {
	// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; both paths were approved by cleanLocalTree
	srcInfo, err := os.Stat(src) // #nosec G703 -- operator-selected local path approved by cleanLocalTree
	if err != nil || !srcInfo.IsDir() {
		return nil // the transfer reports a missing source; a file has no inside
	}
	g := localGuard{fold: runtime.GOOS == "windows" || runtime.GOOS == "darwin"}
	srcForms := []string{src}
	if resolved := resolveExistingPrefix(src); resolved != "" {
		srcForms = append(srcForms, resolved)
	}
	dstForms := []string{dst}
	if resolved := resolveExistingPrefix(dst); resolved != "" {
		dstForms = append(dstForms, resolved)
	}
	for _, sf := range srcForms {
		for _, df := range dstForms {
			if g.within(sf, df) {
				return errCopyIntoItself
			}
		}
	}
	for _, q := range existingChain(dst) {
		if os.SameFile(q.info, srcInfo) {
			return errCopyIntoItself
		}
	}
	return nil
}

func (s *Server) transferServerToServer(srcServer, srcPath, dstServer, dstPath string, recursive, move bool, prog core.ProgressFunc) error {
	switch {
	case move && recursive:
		_, err := s.app.MoveDir(srcServer, srcPath, dstServer, dstPath, core.FileTransferOptions{}, prog)
		return err
	case move:
		return s.app.MoveFile(srcServer, srcPath, dstServer, dstPath, core.FileTransferOptions{}, prog)
	case recursive:
		_, err := s.app.CopyDir(srcServer, srcPath, dstServer, dstPath, core.FileTransferOptions{}, prog)
		return err
	default:
		_, err := s.app.CopyFile(srcServer, srcPath, dstServer, dstPath, core.FileTransferOptions{}, prog)
		return err
	}
}

func (s *Server) transferLocalToServer(ctx context.Context, srcPath, dstServer, dstPath string, recursive, move bool, prog core.ProgressFunc) error {
	upload := func() error {
		var err error
		if recursive {
			_, err = s.app.UploadDir(dstServer, srcPath, dstPath, core.FileTransferOptions{}, prog)
		} else {
			_, err = s.app.UploadFileContext(ctx, dstServer, srcPath, dstPath, core.FileTransferOptions{}, prog)
		}
		return err
	}
	if !move {
		return upload()
	}
	return moveLocalSource(srcPath, recursive, upload)
}

func (s *Server) transferServerToLocal(ctx context.Context, srcServer, srcPath, dstPath string, recursive, move bool, prog core.ProgressFunc) error {
	if !recursive {
		got, err := s.app.DownloadFileContext(ctx, srcServer, srcPath, dstPath, core.FileTransferOptions{}, prog)
		if err != nil || !move {
			return err
		}
		return s.removeRemoteFileIfUnchanged(srcServer, srcPath, got.Entry)
	}
	download := func() error {
		_, err := s.app.DownloadDir(srcServer, srcPath, dstPath, core.FileTransferOptions{}, prog)
		return err
	}
	if !move {
		return download()
	}
	style, err := s.targetPathStyle(srcServer)
	if err != nil {
		return err
	}
	return s.moveRemoteTree(srcServer, style, srcPath, download)
}

// recordTransfer audits a copy or move with a Local end (core records the
// server legs, not the Local side or the removal of a Local source) and fires
// the destructive notification for one that changed a server or removed its
// source.
func (s *Server) recordTransfer(kind, srcServer, srcPath, dstServer, dstPath string, err error) {
	srcName, dstName := sourceName(srcServer), sourceName(dstServer)
	if srcServer == "" || dstServer == "" {
		s.auditAction("file."+kind, srcName+" -> "+dstName, fmt.Sprintf("%s:%s -> %s:%s", srcName, srcPath, dstName, dstPath), err)
	}
	if err != nil {
		return
	}
	switch {
	case kind == "move":
		s.notifyDestructive("move", srcName+" -> "+dstName, "web console")
	case srcServer == "" && dstServer != "":
		// A copy from Local to a server is an upload.
		s.notifyDestructive("upload", dstName, "web console")
	}
}

// sourceName names a source in audit entries and notifications: the server,
// or "local" for the controller.
func sourceName(server string) string {
	if server == "" {
		return "local"
	}
	return server
}

// refuseLocalRenameOver refuses to rename src onto an existing dst, unless dst
// is src itself (a case-only rename on a case-insensitive disk).
func refuseLocalRenameOver(src, dst string) error {
	// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; both paths were approved by cleanLocalTree
	d, err := os.Lstat(dst) // #nosec G703 -- operator-selected local path approved by cleanLocalTree
	if err != nil {
		return nil
	}
	// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; both paths were approved by cleanLocalTree
	if sInfo, serr := os.Lstat(src); serr == nil && os.SameFile(sInfo, d) { // #nosec G703 -- operator-selected local path approved by cleanLocalTree
		return nil
	}
	return fmt.Errorf("%q already exists there", filepath.Base(dst))
}

func transferLocalToLocal(srcPath, dstPath string, move bool) error {
	if move {
		// Checked again here: the destination can appear while the move waits
		// to start.
		if err := refuseLocalRenameOver(srcPath, dstPath); err != nil {
			return err
		}
		// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; protected controller paths are refused by cleanLocal/cleanLocalWrite before this, and acting on operator-chosen local paths is its purpose
		return os.Rename(srcPath, dstPath) // #nosec G703 -- localhost-only same-origin file manager intentionally accepts the operator-selected absolute local path
	}
	// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; protected controller paths are refused by cleanLocal/cleanLocalWrite before this, and acting on operator-chosen local paths is its purpose
	info, err := os.Lstat(srcPath) // #nosec G703 -- localhost-only same-origin file manager intentionally accepts the operator-selected absolute local path
	if err != nil {
		return err
	}
	if info.IsDir() {
		return copyLocalTree(srcPath, dstPath)
	}
	return copyLocalFile(srcPath, dstPath, info.Mode())
}

// copyLocalFile copies a single regular file, preserving permission bits.
func copyLocalFile(src, dst string, mode os.FileMode) error {
	return core.CopyLocalFileAtomic(src, dst, mode)
}

// copyLocalTree recursively copies a directory tree on the controller.
func copyLocalTree(src, dst string) error {
	return core.CopyLocalTreeAtomic(src, dst)
}

// A move between the controller and a server copies, then removes its
// source. The copy can take hours and the source can change meanwhile, so the
// source is listed before the copy and only entries that are still exactly
// what was listed (same file, size and modification time) are removed;
// anything that changed or appeared is kept and reported.

// remoteTree is the slice of *core.App a move uses to remove its remote
// source. It exists so tests can substitute a remote.
type remoteTree interface {
	ListRemoteDirHidden(serverName, remotePath string, showHidden bool) (proto.FileListResult, error)
	StatRemoteFile(serverName, remotePath string) (proto.FileStatResult, error)
	RemoteDelete(serverName, remotePath string, recursive bool) error
}

func (s *Server) remoteOps() remoteTree {
	if s.tree != nil {
		return s.tree
	}
	return s.app
}

// maxMoveSnapshotDepth bounds the folder depth a move lists.
const maxMoveSnapshotDepth = 256

// errMoveKept explains a move whose copy succeeded but whose source was not
// (completely) removed.
func errMoveKept(kept []string, total int) error {
	sort.Strings(kept)
	shown := kept
	if len(shown) > 3 {
		shown = shown[:3]
	}
	more := ""
	if total > len(shown) {
		more = fmt.Sprintf(" and %d more", total-len(shown))
	}
	return fmt.Errorf("copied, but the source was not removed completely: %d item(s) changed or appeared while it was being transferred and were kept (%s%s)", total, strings.Join(shown, ", "), more)
}

// sameLocalVersion reports whether a and b are the same regular file with the
// same size and modification time.
func sameLocalVersion(a, b os.FileInfo) bool {
	return a.Mode().IsRegular() && b.Mode().IsRegular() && os.SameFile(a, b) &&
		a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// moveLocalSource runs transfer (which copies src elsewhere) and then removes
// from src only what transfer copied unchanged. src was approved by
// cleanLocalTree.
func moveLocalSource(src string, recursive bool, transfer func() error) error {
	if !recursive {
		before, err := os.Lstat(src) // #nosec G703 -- operator-selected local path approved by cleanLocalTree
		if err != nil {
			return err
		}
		if err := transfer(); err != nil {
			return err
		}
		after, err := os.Lstat(src) // #nosec G703 -- operator-selected local path approved by cleanLocalTree
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !sameLocalVersion(before, after) {
			return errMoveKept([]string{filepath.Base(src)}, 1)
		}
		return os.Remove(src) // #nosec G703 -- operator-selected local path approved by cleanLocalTree
	}
	before, err := snapshotLocalTree(src)
	if err != nil {
		return err
	}
	if err := transfer(); err != nil {
		return err
	}
	return removeLocalSnapshot(src, before)
}

// snapshotLocalTree lists every entry under root (root itself as "."),
// without following symlinks.
func snapshotLocalTree(root string) (map[string]os.FileInfo, error) {
	out := map[string]os.FileInfo{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error { // #nosec G703 -- operator-selected local tree approved by cleanLocalTree
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if strings.Count(rel, string(filepath.Separator)) > maxMoveSnapshotDepth {
			return fmt.Errorf("%s is nested too deeply to move", root)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out[rel] = info
		return nil
	})
	return out, err
}

// removeLocalSnapshot removes the regular files of before that are unchanged,
// then the folders of before that are left empty, deepest first.
func removeLocalSnapshot(root string, before map[string]os.FileInfo) error {
	var dirs []string
	for rel, info := range before {
		if info.IsDir() {
			dirs = append(dirs, rel)
			continue
		}
		p := filepath.Join(root, rel)
		cur, err := os.Lstat(p) // #nosec G703 -- entry listed beneath an approved local tree
		if err != nil || !sameLocalVersion(info, cur) {
			continue // gone, changed or not a regular file: kept (reported below)
		}
		_ = os.Remove(p) // #nosec G703 -- entry listed beneath an approved local tree
	}
	sort.Slice(dirs, func(i, j int) bool { return pathDepth(dirs[i]) > pathDepth(dirs[j]) })
	for _, rel := range dirs {
		p := filepath.Join(root, rel)
		cur, err := os.Lstat(p) // #nosec G703 -- entry listed beneath an approved local tree
		if err != nil || !cur.IsDir() || !os.SameFile(before[rel], cur) {
			continue
		}
		_ = os.Remove(p) // #nosec G703 -- only succeeds on an empty folder
	}
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) { // #nosec G703 -- approved local tree
		return nil
	}
	var kept []string
	total := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error { // #nosec G703 -- approved local tree
		if err != nil || d.IsDir() {
			return nil
		}
		total++
		if rel, err := filepath.Rel(root, p); err == nil && len(kept) < 3 {
			kept = append(kept, filepath.ToSlash(rel))
		}
		return nil
	})
	if total == 0 {
		return fmt.Errorf("copied, but the source folder %s could not be removed", filepath.Base(root))
	}
	return errMoveKept(kept, total)
}

func pathDepth(rel string) int {
	if rel == "." || rel == "" {
		return 0
	}
	return strings.Count(filepath.ToSlash(rel), "/") + 1
}

// sameRemoteVersion reports whether a and b describe the same kind of entry
// with the same size and modification time.
func sameRemoteVersion(a, b proto.FileEntry) bool {
	return a.IsDir == b.IsDir && a.IsSymlink == b.IsSymlink && a.Type == b.Type &&
		a.Size == b.Size && a.ModTime.Equal(b.ModTime)
}

// regularRemote reports whether e is a regular file (agents that predate
// FileEntry.Type leave it empty).
func regularRemote(e proto.FileEntry) bool {
	return !e.IsDir && !e.IsSymlink && (e.Type == "" || e.Type == proto.FileEntryTypeRegular)
}

// removeRemoteFileIfUnchanged removes a moved remote file only if it is still
// the version that was copied (got).
func (s *Server) removeRemoteFileIfUnchanged(server, p string, got proto.FileEntry) error {
	ops := s.remoteOps()
	now, err := ops.StatRemoteFile(server, p)
	if err != nil {
		return fmt.Errorf("copied, but the source was not removed: %w", err)
	}
	if !sameRemoteVersion(got, now.Entry) {
		return errMoveKept([]string{p}, 1)
	}
	return ops.RemoteDelete(server, p, false)
}

// remoteItem is one entry of a remote tree snapshot.
type remoteItem struct {
	path  string
	entry proto.FileEntry
}

// snapshotRemoteTree lists every entry under root, keyed by its slash-joined
// path relative to root ("" for root itself, whose entry is left empty).
func (s *Server) snapshotRemoteTree(server string, style core.TargetPathStyle, root string) (map[string]remoteItem, error) {
	ops := s.remoteOps()
	out := map[string]remoteItem{"": {path: root, entry: proto.FileEntry{IsDir: true}}}
	var walk func(dir, rel string, depth int) error
	walk = func(dir, rel string, depth int) error {
		if depth > maxMoveSnapshotDepth {
			return fmt.Errorf("%s is nested too deeply to move", root)
		}
		res, err := ops.ListRemoteDirHidden(server, dir, true)
		if err != nil {
			return err
		}
		for _, e := range res.Entries {
			name := e.RawName()
			child := style.Join(dir, name)
			key := name
			if rel != "" {
				key = rel + "/" + name
			}
			out[key] = remoteItem{path: child, entry: e}
			if e.IsDir && !e.IsSymlink {
				if err := walk(child, key, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return out, walk(root, "", 0)
}

// moveRemoteTree runs transfer (which copies the remote folder root elsewhere)
// and then removes from root only what was there, unchanged, before the copy.
// When nothing changed at all, root is removed with one recursive delete;
// otherwise entry by entry, keeping folders that still hold something.
func (s *Server) moveRemoteTree(server string, style core.TargetPathStyle, root string, transfer func() error) error {
	before, err := s.snapshotRemoteTree(server, style, root)
	if err != nil {
		return err
	}
	if err := transfer(); err != nil {
		return err
	}
	after, err := s.snapshotRemoteTree(server, style, root)
	if err != nil {
		return fmt.Errorf("copied, but the source was not removed: %w", err)
	}
	ops := s.remoteOps()
	same := len(before) == len(after)
	for rel, b := range before {
		if a, ok := after[rel]; !ok || !sameRemoteVersion(a.entry, b.entry) {
			same = false
			break
		}
	}
	if same {
		return ops.RemoteDelete(server, root, true)
	}
	// dirty holds every folder that keeps something: removing it would
	// remove an entry that changed or appeared during the copy.
	dirty := map[string]bool{}
	markParents := func(rel string) {
		for rel != "" {
			if i := strings.LastIndex(rel, "/"); i >= 0 {
				rel = rel[:i]
			} else {
				rel = ""
			}
			dirty[rel] = true
		}
	}
	var dirs []string
	var kept []string
	for rel, a := range after {
		if rel == "" {
			continue
		}
		b, listed := before[rel]
		switch {
		case a.entry.IsDir && !a.entry.IsSymlink && listed && b.entry.IsDir:
			dirs = append(dirs, rel)
		case listed && regularRemote(a.entry) && sameRemoteVersion(a.entry, b.entry):
			if err := ops.RemoteDelete(server, a.path, false); err != nil {
				kept = append(kept, rel)
				markParents(rel)
			}
		default:
			kept = append(kept, rel)
			markParents(rel)
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.Count(dirs[i], "/") > strings.Count(dirs[j], "/") })
	for _, rel := range dirs {
		if dirty[rel] {
			continue
		}
		if err := ops.RemoteDelete(server, after[rel].path, false); err != nil {
			kept = append(kept, rel+"/")
			markParents(rel)
		}
	}
	if !dirty[""] {
		if err := ops.RemoteDelete(server, root, false); err == nil {
			return nil
		}
	}
	if len(kept) == 0 {
		return fmt.Errorf("copied, but the source folder %s could not be removed", root)
	}
	return errMoveKept(kept, len(kept))
}

func (s *Server) handleCopy(w http.ResponseWriter, r *http.Request) { s.handleTransfer(w, r, false) }
func (s *Server) handleMoveTransfer(w http.ResponseWriter, r *http.Request) {
	s.handleTransfer(w, r, true)
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	server := r.URL.Query().Get("server")
	rawDir := r.URL.Query().Get("dir")
	rawName := r.URL.Query().Get("name")

	// A Local destination pane writes the uploaded bytes straight to disk on the
	// controller. All lexical operations use filepath so this works on the
	// controller's native OS (including Windows drive paths).
	if server == "" {
		dir, err := s.cleanLocalWrite(rawDir)
		if err != nil {
			writeError(w, err)
			return
		}
		if err := validatePathComponent(core.NativePathStyle(), rawName); err != nil {
			http.Error(w, "invalid upload name: "+err.Error(), http.StatusBadRequest)
			return
		}
		name := rawName
		localPath := filepath.Join(dir, name)
		if err := s.pathGuard().check(localPath); err != nil {
			writeError(w, err)
			return
		}
		n, err := s.writeLocalUpload(w, r, localPath)
		s.auditLocal("file.upload", fmt.Sprintf("browser upload -> %s (%d bytes)", localPath, n), err)
		if err != nil {
			writeError(w, err)
			return
		}
		s.notifyDestructive("upload", "local", "web console")
		writeJSON(w, map[string]string{"local_path": localPath})
		return
	}

	// Remote lexical operations must follow the managed target, not the
	// controller. This preserves Windows drive and UNC paths from any host OS.
	style, err := s.targetPathStyle(server)
	if err != nil {
		writeError(w, err)
		return
	}
	dir := style.Clean(rawDir)
	if err := validatePathComponent(style, rawName); err != nil {
		http.Error(w, "invalid upload name: "+err.Error(), http.StatusBadRequest)
		return
	}
	name := rawName
	if !style.IsAbs(dir) {
		http.Error(w, "dir must be an absolute path", http.StatusBadRequest)
		return
	}
	remotePath := style.Join(dir, name)
	// Uploading over a file replaces it (the browser asks first), but a folder
	// of that name would make the transfer land inside it under the spool
	// file's temporary name, so that is refused.
	if entry, exists, err := s.remoteEntry(server, dir, name); err != nil {
		writeError(w, err)
		return
	} else if exists && entry.IsDir {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": existsMessage(entry), "code": "exists"})
		return
	}

	// Spool the browser upload to a controller-side temp file (size-capped), then
	// run the chunked/parallel/resumable transfer from there to the agent.
	tmp, err := os.CreateTemp("", "fleet-webui-upload-*")
	if err != nil {
		writeError(w, err)
		return
	}
	tmpPath := tmp.Name()
	if _, err := io.Copy(tmp, http.MaxBytesReader(w, r.Body, s.maxUploadBytes())); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		writeError(w, err)
		return
	}
	_ = tmp.Close()

	id, err := s.hub.startMeta(transferMeta{Kind: "upload", Label: name, SrcPath: name, DstServer: server, DstPath: remotePath})
	if err != nil {
		_ = os.Remove(tmpPath)
		writeError(w, err)
		return
	}
	if err := s.goBackground(func(ctx context.Context) {
		defer os.Remove(tmpPath)
		_, err := s.app.UploadFileContext(ctx, server, tmpPath, remotePath, core.FileTransferOptions{}, func(u core.ProgressUpdate) {
			s.hub.update(id, u)
		})
		if err == nil {
			s.notifyDestructive("upload", server, "web console")
		}
		s.hub.finish(id, err)
	}); err != nil {
		_ = os.Remove(tmpPath)
		s.hub.finish(id, err)
		writeError(w, err)
		return
	}
	writeJSON(w, map[string]string{"id": id, "remote_path": remotePath})
}

// maxUploadBytes is the cap on one browser upload.
func (s *Server) maxUploadBytes() int64 {
	if s.uploadLimit > 0 {
		return s.uploadLimit
	}
	return maxWebUploadBytes
}

// writeLocalUpload writes the request body to localPath on the controller,
// atomically, and reports how many bytes it read.
func (s *Server) writeLocalUpload(w http.ResponseWriter, r *http.Request, localPath string) (int64, error) {
	out, err := core.CreateAtomicLocalFile(localPath, 0o600)
	if err != nil {
		return 0, symlinkClobberError(localPath, err)
	}
	defer out.Abort()
	n, err := io.Copy(out.File(), http.MaxBytesReader(w, r.Body, s.maxUploadBytes()))
	if err != nil {
		return n, err
	}
	return n, out.Commit()
}

// looksBinary reports whether b appears to be binary (and thus not safe to show
// in the text editor): a NUL byte is a strong signal, and so is a high ratio of
// non-printable, non-UTF-8 control bytes.
func looksBinary(b []byte) bool {
	if bytes.IndexByte(b, 0) >= 0 {
		return true
	}
	n := min(len(b), 8000) // sampling the head is enough to classify
	ctrl := 0
	for i := range n {
		c := b[i]
		if c < 0x09 || (c > 0x0d && c < 0x20) {
			ctrl++
		}
	}
	return n > 0 && ctrl*100/n > 10
}

// handleRead returns a text file's content for the in-browser editor. Files are
// capped at maxEditBytes and rejected if they look binary. Local files come from
// the controller's own disk; server files are streamed through the agent.
func (s *Server) handleRead(w http.ResponseWriter, r *http.Request) {
	server := r.URL.Query().Get("server")
	p := r.URL.Query().Get("path")
	if p == "" {
		http.Error(w, "path is required", http.StatusBadRequest)
		return
	}
	var data []byte
	if server == "" { // Local: the controller's own filesystem.
		clean, err := s.cleanLocal(p)
		if err != nil {
			writeError(w, err)
			return
		}
		// Read bounded via an explicit open + LimitReader instead of trusting the
		// stat size: a file that grows between the stat and the read can't slip past
		// the cap (TOCTOU). openLocalRegular refuses a symlinked final component,
		// a FIFO or device (without blocking on it) and a handle that is a
		// protected file.
		f, info, oerr := s.openLocalRegular(clean, false)
		if errors.Is(oerr, errNotRegular) {
			switch {
			case info != nil && info.IsDir():
				oerr = fmt.Errorf("cannot edit a directory")
			case info != nil && info.Mode()&os.ModeSymlink != 0:
				oerr = fmt.Errorf("cannot edit a symlink; open the file it points to")
			default:
				oerr = fmt.Errorf("cannot edit a special file (FIFO, device or socket)")
			}
		}
		if oerr != nil {
			writeError(w, oerr)
			return
		}
		data, err = io.ReadAll(io.LimitReader(f, maxEditBytes+1))
		_ = f.Close()
		if err != nil {
			writeError(w, err)
			return
		}
		if int64(len(data)) > maxEditBytes {
			writeError(w, fmt.Errorf("file too large to edit; limit is 2 MiB"))
			return
		}
	} else {
		// Stream the remote file into a capped buffer so an oversized file can't
		// balloon controller memory. The agent caps each chunk; we stop early once
		// we cross the limit.
		var buf bytes.Buffer
		if _, err := s.app.CatRemoteFile(server, p, &capWriter{w: &buf, limit: maxEditBytes + 1}); err != nil {
			if err == errEditTooLarge {
				writeError(w, fmt.Errorf("file too large to edit; limit is 2 MiB"))
				return
			}
			writeError(w, err)
			return
		}
		data = buf.Bytes()
		if int64(len(data)) > maxEditBytes {
			writeError(w, fmt.Errorf("file too large to edit; limit is 2 MiB"))
			return
		}
	}
	if looksBinary(data) {
		writeError(w, fmt.Errorf("file appears to be binary and cannot be edited as text"))
		return
	}
	// sha256 is the version the editor opened; the save sends it back so a
	// server file changed in the meantime is reported, not overwritten.
	writeJSON(w, map[string]any{"content": string(data), "size": len(data), "sha256": sha256Hex(data)})
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// errEditTooLarge is the sentinel capWriter uses to abort an oversized remote
// read once it crosses the editor's size limit.
var errEditTooLarge = fmt.Errorf("edit limit exceeded")

// capWriter wraps a buffer and aborts the write once limit bytes have been
// accepted, so a large remote file is rejected without buffering all of it.
type capWriter struct {
	w     io.Writer
	limit int64
	n     int64
}

func (c *capWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	if c.n > c.limit {
		return 0, errEditTooLarge
	}
	return c.w.Write(p)
}

// handleWrite saves edited text back to a file. The request body is the new
// content (capped at maxEditBytes). Given the sha256 the editor opened
// (?base=), a save refuses with 409 if the file changed since. Local writes
// replace the file atomically and keep its permission bits (a new file gets
// 0o600); they cannot keep another owner. Server writes use the agent's safe
// in-place edit, which keeps the file's owner, group, mode and extended
// attributes and replaces it atomically. Agents too old for that get the
// checksummed atomic upload.
func (s *Server) handleWrite(w http.ResponseWriter, r *http.Request) {
	server := r.URL.Query().Get("server")
	p := r.URL.Query().Get("path")
	base := strings.ToLower(r.URL.Query().Get("base"))
	inPlace := r.URL.Query().Get("in_place") == "1"
	if p == "" {
		http.Error(w, "path is required", http.StatusBadRequest)
		return
	}
	if base != "" && !isHexSHA256(base) {
		http.Error(w, "base must be a hex sha256", http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxEditBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSONStatus(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "content too large to save; limit is 2 MiB"})
			return
		}
		writeError(w, err)
		return
	}
	if server == "" { // Local
		clean, err := s.cleanLocalWrite(p)
		if err != nil {
			writeError(w, err)
			return
		}
		err = s.writeLocalEdit(clean, base, body)
		if errors.Is(err, errLocalEditConflict) {
			s.auditLocal("file.edit", clean+" refused: changed since opened", err)
			writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "the file changed on disk since you opened it, so it was not overwritten; copy your changes, then reopen the file"})
			return
		}
		s.auditLocal("file.edit", clean+" sha256="+shortHex(base)+"->"+shortHex(sha256Hex(body)), err)
		if err != nil {
			writeError(w, err)
			return
		}
		s.notifyDestructive("upload", "local", "web console editor save")
		writeJSON(w, map[string]string{"status": "ok", "sha256": sha256Hex(body)})
		return
	}
	res, err := s.app.EditRemoteFile(server, core.EditRequest{Path: p, Replace: true, Content: body, BaseSHA256: base, InPlace: inPlace})
	switch {
	case err == nil:
		s.notifyDestructive("upload", server, "web console editor save")
		writeJSON(w, map[string]string{"status": "ok", "sha256": res.NewSHA256})
		return
	case core.EditErrorCode(err) == "edit_conflict":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "the file changed on the server since you opened it, so it was not overwritten; copy your changes, then reopen the file"})
		return
	case core.EditErrorCode(err) == "cannot_replace":
		// The editor offers to write the file in place (?in_place=1).
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": strings.TrimPrefix(err.Error(), "cannot_replace: "), "code": "cannot_replace"})
		return
	case !errors.Is(err, core.ErrEditUnsupported):
		writeError(w, err)
		return
	}
	// An older agent: spool to a controller temp file, then upload.
	tmp, err := os.CreateTemp("", "fleet-webui-edit-*")
	if err != nil {
		writeError(w, err)
		return
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()
		writeError(w, err)
		return
	}
	if err := tmp.Close(); err != nil {
		writeError(w, err)
		return
	}
	if _, err := s.app.UploadFile(server, tmpPath, p, core.FileTransferOptions{}, nil); err != nil {
		writeError(w, err)
		return
	}
	s.notifyDestructive("upload", server, "web console editor save")
	writeJSON(w, map[string]string{"status": "ok", "sha256": sha256Hex(body)})
}

// errLocalEditConflict refuses a Local save whose file is no longer the
// version the editor opened.
var errLocalEditConflict = errors.New("the file changed since it was opened")

// writeLocalEdit replaces the controller-local file clean with body. With a
// base sha256 the file must still be that regular file at that version (a
// missing file is a conflict too). An existing regular file keeps its
// permission bits; the sidecar is created 0o600 and set to them before it
// replaces the file, so the umask does not change them. Anything else at the
// name (a symlink, never followed) is replaced by a new 0o600 file.
//
// The check and the replace are separate steps: a change landing between
// them is overwritten, as with any editor that saves by rename.
func (s *Server) writeLocalEdit(clean, base string, body []byte) error {
	// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; clean was approved by cleanLocalWrite
	existing, err := os.Lstat(clean) // #nosec G703 -- operator-selected local path approved by cleanLocalWrite
	switch {
	case errors.Is(err, fs.ErrNotExist):
		existing = nil
	case err != nil:
		return err
	case !existing.Mode().IsRegular():
		existing = nil
	}
	if base != "" {
		if existing == nil {
			return errLocalEditConflict
		}
		f, _, err := s.openLocalRegular(clean, false)
		if err != nil {
			return err
		}
		h := sha256.New()
		_, err = io.Copy(h, io.LimitReader(f, maxEditBytes+1))
		_ = f.Close()
		if err != nil {
			return err
		}
		if hex.EncodeToString(h.Sum(nil)) != base {
			return errLocalEditConflict
		}
	}
	f, err := core.CreateAtomicLocalFile(clean, 0o600)
	if err != nil {
		return symlinkClobberError(clean, err)
	}
	defer f.Abort()
	if _, err := f.File().Write(body); err != nil {
		return err
	}
	if existing != nil {
		if err := f.File().Chmod(existing.Mode().Perm()); err != nil {
			return err
		}
	}
	return f.Commit()
}

// shortHex abbreviates a sha256 for an audit entry ("-" when there is none).
func shortHex(sum string) string {
	if sum == "" {
		return "-"
	}
	if len(sum) > 12 {
		return sum[:12]
	}
	return sum
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// handleTouch creates a new empty file. Local: O_EXCL so it won't clobber an
// existing file; server: upload an empty temp to the target path.
func (s *Server) handleTouch(w http.ResponseWriter, r *http.Request) {
	server := r.URL.Query().Get("server")
	p, err := s.nameOnlyPath(server, r.URL.Query().Get("dir"), r.URL.Query().Get("name"))
	if err != nil {
		badRequest(w, err)
		return
	}
	if server == "" { // Local
		// Resolve the parent's symlinks so a symlinked intermediate directory can't
		// redirect the create outside the named path; O_EXCL guards the final
		// component against clobbering an existing file/symlink.
		p = resolveLocalWritePath(p)
		// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; protected controller paths are refused by cleanLocal/cleanLocalWrite before this, and acting on operator-chosen local paths is its purpose
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- path validated, parent symlinks resolved, O_EXCL on final
		if err == nil {
			err = f.Close()
		}
		s.auditLocal("file.edit", p+" create=true", err)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, map[string]string{"status": "ok"})
		return
	}
	// The agent's upload replaces an existing file (and retries inside an
	// existing directory), so "New file" must check first, against the full
	// listing: the browser's view may hide dotfiles, and `.env` must not be
	// emptied just because it is not on screen.
	if entry, exists, err := s.remoteEntry(server, r.URL.Query().Get("dir"), r.URL.Query().Get("name")); err != nil {
		writeError(w, err)
		return
	} else if exists {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": existsMessage(entry), "code": "exists"})
		return
	}
	tmp, err := os.CreateTemp("", "fleet-webui-touch-*")
	if err != nil {
		writeError(w, err)
		return
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := s.app.UploadFile(server, tmpPath, p, core.FileTransferOptions{}, nil); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, map[string]string{"status": "ok"})
}

// maxSSELifetime caps how long a single progress (SSE) stream may stay open, so
// a client can't hold a connection — and a server goroutine — open forever even
// if the underlying transfer never reports Done.
const maxSSELifetime = 30 * time.Minute

// progressUnknownGrace is how long /api/progress waits for an id to appear
// (a tracked download registers when its GET arrives) before giving up.
var progressUnknownGrace = 20 * time.Second

func (s *Server) handleProgress(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "id required", http.StatusBadRequest)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	extend := boundSSEWrites(w)

	// Bound the stream's lifetime so it can't leak past the cap.
	ctx, cancel := context.WithTimeout(r.Context(), maxSSELifetime)
	defer cancel()

	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	opened := time.Now()
	seen := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			snap, ok := s.hub.snapshot(id)
			if !ok {
				// An id that never appears (or has expired) must not pin a
				// connection for the whole SSE lifetime.
				if seen || time.Since(opened) > progressUnknownGrace {
					extend()
					fmt.Fprint(w, "event: gone\ndata: {}\n\n")
					flusher.Flush()
					return
				}
				continue
			}
			seen = true
			payload, _ := json.Marshal(snap)
			extend()
			fmt.Fprintf(w, "data: %s\n\n", payload)
			flusher.Flush()
			if snap.Done {
				return
			}
		}
	}
}

func (s *Server) handleMkdir(w http.ResponseWriter, r *http.Request) {
	server := r.URL.Query().Get("server")
	p, err := s.nameOnlyPath(server, r.URL.Query().Get("dir"), r.URL.Query().Get("name"))
	if err != nil {
		badRequest(w, err)
		return
	}
	if server == "" { // Local
		// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; protected controller paths are refused by cleanLocal/cleanLocalWrite before this, and acting on operator-chosen local paths is its purpose
		err := os.Mkdir(p, 0o750) // #nosec G703 -- localhost-only same-origin file manager intentionally accepts the operator-selected absolute local path
		s.auditLocal("file.mkdir", p, err)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, map[string]string{"status": "ok"})
		return
	}
	if err := s.app.RemoteMkdir(server, p); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, map[string]string{"status": "ok"})
}

func (s *Server) handleRemove(w http.ResponseWriter, r *http.Request) {
	server, p := r.URL.Query().Get("server"), r.URL.Query().Get("path")
	recursive := r.URL.Query().Get("recursive") == "true"
	if server == "" { // Local
		clean, err := s.cleanLocalTree(p)
		if err != nil {
			writeError(w, err)
			return
		}
		if core.NativePathStyle().IsRoot(clean) {
			writeError(w, fmt.Errorf("refusing to remove root"))
			return
		}
		// RemoveAll handles both files and non-empty trees; the frontend only
		// passes recursive=true for directories but RemoveAll is safe either way.
		var rmErr error
		if recursive {
			// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; protected controller paths are refused by cleanLocal/cleanLocalWrite before this, and acting on operator-chosen local paths is its purpose
			rmErr = os.RemoveAll(clean) // #nosec G703 -- localhost-only same-origin file manager intentionally accepts the operator-selected absolute local path
		} else {
			// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; protected controller paths are refused by cleanLocal/cleanLocalWrite before this, and acting on operator-chosen local paths is its purpose
			rmErr = os.Remove(clean) // #nosec G703 -- localhost-only same-origin file manager intentionally accepts the operator-selected absolute local path
		}
		details := clean
		if recursive {
			details += " recursive=true"
		}
		s.auditLocal("file.delete", details, rmErr)
		if rmErr != nil {
			writeError(w, rmErr)
			return
		}
		s.notifyDestructive("rm", "local", "web console")
		writeJSON(w, map[string]string{"status": "ok"})
		return
	}
	if err := s.app.RemoteDelete(server, p, recursive); err != nil {
		writeError(w, err)
		return
	}
	s.notifyDestructive("rm", server, "web console")
	writeJSON(w, map[string]string{"status": "ok"})
}

func (s *Server) handleMove(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	server := q.Get("server")
	from, to := q.Get("from"), q.Get("to")
	if _, rename := q["name"]; rename {
		style, err := s.targetPathStyle(server)
		if err != nil {
			writeError(w, err)
			return
		}
		name := q.Get("name")
		if err := validatePathComponent(style, name); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if server == "" {
			clean, err := s.cleanLocalTree(from)
			if err != nil {
				badRequest(w, err)
				return
			}
			from = clean
			to = filepath.Join(filepath.Dir(clean), name)
		} else {
			from = style.Clean(from)
			if !style.IsAbs(from) {
				http.Error(w, "from must be an absolute path", http.StatusBadRequest)
				return
			}
			to = style.Join(style.Dir(from), name)
		}
	} else {
		style, err := s.targetPathStyle(server)
		if err != nil {
			writeError(w, err)
			return
		}
		name := style.Base(to)
		if server == "" {
			name = filepath.Base(to)
		}
		if err := validatePathComponent(style, name); err != nil {
			http.Error(w, "invalid destination name: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	if server == "" { // Local rename or same-pane move
		cf, err := s.cleanLocalTree(from)
		if err != nil {
			writeError(w, err)
			return
		}
		ct, err := s.cleanLocalTree(to)
		if err != nil {
			writeError(w, err)
			return
		}
		// os.Rename replaces an existing file at the destination, so a rename or
		// drag onto an existing name would silently destroy it. Refuse unless it
		// is the source itself (a case-only rename on a case-insensitive disk).
		if err := refuseLocalRenameOver(cf, ct); err != nil {
			writeJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": "exists"})
			return
		}
		// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; protected controller paths are refused by cleanLocal/cleanLocalWrite before this, and acting on operator-chosen local paths is its purpose
		err = os.Rename(cf, ct) // #nosec G703 -- localhost-only same-origin file manager intentionally accepts the operator-selected absolute local path
		s.auditLocal("file.rename", cf+" -> "+ct, err)
		if err != nil {
			writeError(w, err)
			return
		}
		s.notifyDestructive("mv", "local", "web console")
		writeJSON(w, map[string]string{"status": "ok"})
		return
	}
	// The agent's rename replaces an existing destination too. The full listing
	// (hidden files included) decides; the only allowed match is the source
	// itself, which is what a case-only rename finds on a case-insensitive server.
	style, err := s.targetPathStyle(server)
	if err != nil {
		writeError(w, err)
		return
	}
	if entry, exists, err := s.remoteEntry(server, style.Dir(to), style.Base(to)); err != nil {
		writeError(w, err)
		return
	} else if exists && !(style.Clean(style.Dir(from)) == style.Clean(style.Dir(to)) && entry.Name == style.Base(from)) {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": existsMessage(entry), "code": "exists"})
		return
	}
	if err := s.app.RemoteRename(server, from, to); err != nil {
		writeError(w, err)
		return
	}
	s.notifyDestructive("mv", server, "web console")
	writeJSON(w, map[string]string{"status": "ok"})
}

// handleCompress archives the selected base names inside `dir` into a single
// archive. server=="" runs on the controller's local filesystem. The repeated
// `name` params are the base names of the selection (the agent re-quotes them);
// `dir` is validated absolute for the Local case.
func (s *Server) handleCompress(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeError(w, err)
		return
	}
	server := r.Form.Get("server")
	dir := r.Form.Get("dir")
	rawArchive := r.Form.Get("archive")
	format := r.Form.Get("format")
	names := append([]string(nil), r.Form["name"]...)
	if len(names) == 0 {
		http.Error(w, "at least one name is required", http.StatusBadRequest)
		return
	}

	var style core.TargetPathStyle
	if server == "" {
		style = core.NativePathStyle()
		clean, err := s.cleanLocalWrite(dir)
		if err != nil {
			writeError(w, err)
			return
		}
		dir = clean
	} else {
		var err error
		style, err = s.targetPathStyle(server)
		if err != nil {
			writeError(w, err)
			return
		}
		dir = style.Clean(dir)
		if !style.IsAbs(dir) {
			http.Error(w, "dir must be an absolute path", http.StatusBadRequest)
			return
		}
	}
	if err := validatePathComponent(style, rawArchive); err != nil {
		http.Error(w, "invalid archive name: "+err.Error(), http.StatusBadRequest)
		return
	}
	for _, name := range names {
		if err := validatePathComponent(style, name); err != nil {
			http.Error(w, "invalid selected name: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	archive := rawArchive
	if format == "" {
		format = core.FormatFromName(archive)
	}
	if server == "" {
		if err := s.checkLocalCompress(dir, names, archive, format); err != nil {
			writeError(w, err)
			return
		}
	}
	// The archive name must be free unless the page asks to replace it.
	overwrite := r.Form.Get("overwrite") == "1" || r.Form.Get("overwrite") == "true"
	if err := s.app.CompressPathsWithOptions(server, dir, names, archive, format, core.CompressOptions{Overwrite: overwrite}); err != nil {
		writeError(w, err)
		return
	}
	s.notifyDestructive("compress", sourceName(server), "web console")
	writeJSON(w, map[string]string{"status": "ok"})
}

// handleExtract unpacks an archive into its containing directory.
func (s *Server) handleExtract(w http.ResponseWriter, r *http.Request) {
	server, p := r.URL.Query().Get("server"), r.URL.Query().Get("path")
	if p == "" {
		http.Error(w, "path is required", http.StatusBadRequest)
		return
	}
	if server == "" {
		clean, err := s.cleanLocalWrite(p)
		if err != nil {
			writeError(w, err)
			return
		}
		if err := s.extractLocalGuarded(clean); err != nil {
			writeError(w, err)
			return
		}
		s.notifyDestructive("extract", "local", "web console")
		writeJSON(w, map[string]string{"status": "ok"})
		return
	}
	if err := s.app.ExtractArchive(server, p); err != nil {
		writeError(w, err)
		return
	}
	s.notifyDestructive("extract", server, "web console")
	writeJSON(w, map[string]string{"status": "ok"})
}

// handleChmod sets octal permissions (e.g. 644/755) on a path.
func (s *Server) handleChmod(w http.ResponseWriter, r *http.Request) {
	server, p, mode := r.URL.Query().Get("server"), r.URL.Query().Get("path"), r.URL.Query().Get("mode")
	if p == "" {
		http.Error(w, "path is required", http.StatusBadRequest)
		return
	}
	if mode == "" {
		http.Error(w, "mode is required", http.StatusBadRequest)
		return
	}
	if server == "" {
		clean, err := s.cleanLocalTree(p)
		if err != nil {
			writeError(w, err)
			return
		}
		p = clean
	}
	if err := s.app.ChmodPath(server, p, mode); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, map[string]string{"status": "ok"})
}

// handleChecksum returns the SHA-256 of a file as {"sha256": "..."}.
func (s *Server) handleChecksum(w http.ResponseWriter, r *http.Request) {
	server, p := r.URL.Query().Get("server"), r.URL.Query().Get("path")
	if p == "" {
		http.Error(w, "path is required", http.StatusBadRequest)
		return
	}
	if server == "" {
		clean, err := s.cleanLocal(p)
		if err != nil {
			writeError(w, err)
			return
		}
		sum, err := s.localSHA256(r.Context(), clean, maxChecksumBytes)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, map[string]string{"sha256": sum})
		return
	}
	sum, err := s.app.ChecksumPath(server, p)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, map[string]string{"sha256": sum})
}

// maxChecksumBytes caps the size of a Local file the web UI hashes: the same
// limit core puts on a server file's checksum and on a transfer (8 TiB).
const maxChecksumBytes = int64(8) << 40

// errChecksumTooLarge refuses a checksum of a file larger than the cap.
var errChecksumTooLarge = errors.New("file too large to checksum")

// localSHA256 hashes an approved controller-local regular file through
// openLocalRegular, so a FIFO cannot block the request and a swapped-in link
// to a protected file is refused. A file over limit bytes, or one that grows
// past it while being read, is refused, and the hash stops when ctx ends
// (the browser went away).
func (s *Server) localSHA256(ctx context.Context, clean string, limit int64) (string, error) {
	f, info, err := s.openLocalRegular(clean, true)
	if errors.Is(err, errNotRegular) {
		return "", fmt.Errorf("%s is not a regular file", filepath.Base(clean))
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	if info.Size() > limit {
		return "", fmt.Errorf("%w: %s is %d bytes, the limit is %d", errChecksumTooLarge, filepath.Base(clean), info.Size(), limit)
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(ctxReader{ctx: ctx, r: f}, limit+1))
	if err != nil {
		return "", err
	}
	if n > limit {
		return "", fmt.Errorf("%w: %s grew past %d bytes while it was read", errChecksumTooLarge, filepath.Base(clean), limit)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ctxReader stops reading once ctx is done.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// handleDuplicate copies a file/dir to a sibling named "<name> copy.<ext>".
// server=="" copies on the controller's local filesystem; otherwise it does a
// same-server agent copy.
func (s *Server) handleDuplicate(w http.ResponseWriter, r *http.Request) {
	server, p := r.URL.Query().Get("server"), r.URL.Query().Get("path")
	if p == "" {
		http.Error(w, "path is required", http.StatusBadRequest)
		return
	}
	if server == "" {
		clean, err := s.cleanLocalTree(p)
		if err != nil {
			writeError(w, err)
			return
		}
		if err := validatePathComponent(core.NativePathStyle(), filepath.Base(clean)); err != nil {
			http.Error(w, "invalid source name: "+err.Error(), http.StatusBadRequest)
			return
		}
		// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; protected controller paths are refused by cleanLocal/cleanLocalWrite before this, and acting on operator-chosen local paths is its purpose
		info, err := os.Lstat(clean) // #nosec G703 -- localhost-only same-origin file manager intentionally accepts the operator-selected absolute local path
		if err != nil {
			writeError(w, err)
			return
		}
		dst := freeLocalDuplicateName(clean, func(c string) bool { _, e := os.Lstat(c); return e == nil }) // #nosec G703 -- localhost-only same-origin file manager intentionally accepts the operator-selected absolute local path
		if err := validatePathComponent(core.NativePathStyle(), filepath.Base(dst)); err != nil {
			http.Error(w, "invalid duplicate name: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := s.pathGuard().checkTree(dst); err != nil {
			writeError(w, err)
			return
		}
		if info.IsDir() {
			err = copyLocalTree(clean, dst)
		} else {
			err = copyLocalFile(clean, dst, info.Mode())
		}
		s.auditLocal("file.copy", clean+" -> "+dst+" duplicate=true", err)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, map[string]string{"status": "ok", "path": dst})
		return
	}
	style, err := s.targetPathStyle(server)
	if err != nil {
		writeError(w, err)
		return
	}
	dst, err := duplicateRemotePath(
		style,
		p,
		func(candidate string) (proto.FileStatResult, error) { return s.app.StatRemoteFile(server, candidate) },
		func(src, dst string) error {
			_, err := s.app.CopyFile(server, src, server, dst, core.FileTransferOptions{}, nil)
			return err
		},
		func(src, dst string) error {
			_, err := s.app.CopyDir(server, src, server, dst, core.FileTransferOptions{}, nil)
			return err
		},
	)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, map[string]string{"status": "ok", "path": dst})
}

// duplicateRemotePath derives an available sibling using the source target's
// lexical style, then dispatches according to authoritative remote metadata.
func duplicateRemotePath(
	style core.TargetPathStyle,
	p string,
	stat func(string) (proto.FileStatResult, error),
	copyFile func(string, string) error,
	copyDir func(string, string) error,
) (string, error) {
	if err := validatePathComponent(style, style.Base(p)); err != nil {
		return "", fmt.Errorf("invalid source name: %w", err)
	}
	source, err := stat(p)
	if err != nil {
		return "", fmt.Errorf("stat source: %w", err)
	}
	dst := freeTargetDuplicateName(style, p, func(candidate string) bool {
		_, err := stat(candidate)
		return err == nil
	})
	if err := validatePathComponent(style, style.Base(dst)); err != nil {
		return "", fmt.Errorf("invalid duplicate name: %w", err)
	}
	if source.Entry.IsDir {
		err = copyDir(p, dst)
	} else {
		err = copyFile(p, dst)
	}
	if err != nil {
		return "", err
	}
	return dst, nil
}

// freeLocalDuplicateName derives the first free controller-native
// "<name> copy.<ext>" ("<name> copy 2.<ext>", ...) sibling of p.
func freeLocalDuplicateName(p string, exists func(string) bool) string {
	dir, base := filepath.Dir(p), filepath.Base(p)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 1; ; i++ {
		suffix := " copy"
		if i > 1 {
			suffix = fmt.Sprintf(" copy %d", i)
		}
		candidate := filepath.Join(dir, stem+suffix+ext)
		if !exists(candidate) {
			return candidate
		}
	}
}

// freeTargetDuplicateName is freeLocalDuplicateName with managed-target
// lexical operations, which keeps Windows drive and UNC paths intact on any
// controller.
func freeTargetDuplicateName(style core.TargetPathStyle, p string, exists func(string) bool) string {
	dir, base := style.Dir(p), style.Base(p)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 1; ; i++ {
		suffix := " copy"
		if i > 1 {
			suffix = fmt.Sprintf(" copy %d", i)
		}
		candidate := style.Join(dir, stem+suffix+ext)
		if !exists(candidate) {
			return candidate
		}
	}
}

// ---- helpers ----

// auditAction records a web UI file action in the audit log: action on
// success, action+".failed" with the error otherwise. Core records the file
// operations it performs (every server operation, Local chmod, compress and
// extract); this covers the ones the web UI performs on the controller's own
// files itself, with core's action names. details carry paths only.
func (s *Server) auditAction(action, target, details string, err error) {
	details += " (web UI)"
	if err != nil {
		s.audit(action+".failed", target, details+" error="+err.Error())
		return
	}
	s.audit(action, target, details)
}

// auditLocal is auditAction for an action on the controller's own files.
func (s *Server) auditLocal(action, details string, err error) {
	s.auditAction(action, "local", details, err)
}

// notifyDestructive fires the "destructive" notification event for a web UI
// action equivalent to `fleet file <sub>` on target, as the CLI does after
// such a command. It runs in the background: delivery is retried and must not
// hold up the response, and Serve waits for it briefly when it stops.
func (s *Server) notifyDestructive(sub, target, via string) {
	if s.app == nil || s.app.ConfigDir == "" {
		return
	}
	configDir, operator := s.app.ConfigDir, s.operator
	_ = s.goBackground(func(context.Context) {
		_ = core.NotifyDestructiveAction(configDir, "file", sub, target, operator, via)
	})
}

func randomToken() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func ensureLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid web ui address %q: %w", addr, err)
	}
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("web ui address %q is not loopback; refusing to expose file transfer to the network", addr)
	}
	return nil
}

// symlinkClobberError turns the ELOOP that an O_NOFOLLOW open returns for a
// symlinked target into a clear, actionable message, and otherwise lstats the
// path to catch platforms that report a symlink differently. Non-symlink errors
// pass through unchanged.
func symlinkClobberError(path string, err error) error {
	if err == nil {
		return nil
	}
	symlinked := errors.Is(err, syscall.ELOOP)
	if !symlinked {
		// codeql[go/path-injection] web file manager: loopback-only, per-process token, same-origin POST; protected controller paths are refused by cleanLocal/cleanLocalWrite before this, and acting on operator-chosen local paths is its purpose
		if fi, lerr := os.Lstat(path); lerr == nil && fi.Mode()&os.ModeSymlink != 0 { // #nosec G703 -- localhost-only same-origin file manager intentionally accepts the operator-selected absolute local path
			symlinked = true
		}
	}
	if symlinked {
		return fmt.Errorf("refusing to write through symlink %q", path)
	}
	return err
}

func isLoopbackRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// hostHeaderOK guards against DNS-rebinding: the browser's target Host must be
// localhost or a loopback IP, never an attacker-controlled domain that happens
// to resolve to 127.0.0.1.
func hostHeaderOK(r *http.Request) bool {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(host, ".")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// originLoopback reports whether a state-changing request carries a trustworthy
// same-origin signal. It FAILS CLOSED: a request must present either a loopback
// Origin or a same-origin/none Sec-Fetch-Site. Browsers always send at least one
// of these on a fetch/form POST, so the absence of both indicates a non-browser
// or forged request and is rejected.
func originLoopback(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		// No Origin: trust only an explicit same-origin Fetch Metadata signal.
		// A missing Sec-Fetch-Site (older/non-browser client) is rejected so the
		// check can't be bypassed by simply omitting both headers.
		site := r.Header.Get("Sec-Fetch-Site")
		return site == "same-origin" || site == "none"
	}
	host := origin
	if _, after, found := strings.Cut(origin, "://"); found {
		host = after
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// originMatchesHost tightens the loopback-origin rule to same-origin: when a
// request carries an Origin, its host:port must be the Host the request was
// sent to. (Requests with no Origin are covered by originLoopback's
// Sec-Fetch-Site rule.) This stops a different local web app — another port on
// 127.0.0.1 — from even attempting a state-changing request.
func originMatchesHost(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(strings.TrimSuffix(u.Host, "."), strings.TrimSuffix(r.Host, "."))
}

func writeJSON(w http.ResponseWriter, payload any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	var tooLarge *http.MaxBytesError
	if isProtectedErr(err) {
		status = http.StatusForbidden
	} else if errors.Is(err, errDotComponent) || errors.Is(err, errEmptyMutationPath) {
		status = http.StatusBadRequest
	} else if errors.As(err, &tooLarge) {
		status = http.StatusRequestEntityTooLarge
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

// badRequest reports a validation failure (400), except that a refusal to
// touch a protected path is a 403 like everywhere else.
func badRequest(w http.ResponseWriter, err error) {
	if isProtectedErr(err) {
		writeError(w, err)
		return
	}
	http.Error(w, err.Error(), http.StatusBadRequest)
}
