// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tunnels

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/safetext"
	"github.com/cenvero/fleet/internal/serverwork"
	"github.com/cenvero/fleet/internal/transport"
)

// States of a tunnel.
const (
	StateConnecting = "connecting" // it tries to reach the server, again and again
	StateOpen       = "open"
	StateClosed     = "closed" // by a person
	StateFailed     = "failed" // it cannot work as it is, so nothing is tried any more
)

// Tunnel is one as it is now.
type Tunnel struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Server    string `json:"server"`
	Host      string `json:"host"` // as the server knows it
	Port      int    `json:"port"`
	LocalPort int    `json:"local_port"`
	State     string `json:"state"`
	Error     string `json:"error,omitempty"`
	// Since is when it was opened, or connected again.
	Since time.Time `json:"since,omitzero"`
	// Keep: it is opened again when the daemon is.
	Keep        bool  `json:"keep"`
	Connections int   `json:"connections"`
	Sent        int64 `json:"sent"`
	Received    int64 `json:"received"`
}

// Request is what a tunnel is opened with.
type Request struct {
	Name, Server, Host string
	Port               int
	// LocalPort is the port to listen on, 0 for any. When it is taken, the next
	// free one is used.
	LocalPort int
	Keep      bool
}

// maxTunnels bounds what is kept, open or closed.
const maxTunnels = 64

var (
	// ErrGone: there is no such tunnel.
	ErrGone = errors.New("there is no such tunnel any more")
	// ErrTooMany: no room for one more.
	ErrTooMany = fmt.Errorf("%d tunnels are open already", maxTunnels)
	// ErrReverse: the server connects to fleet, so there is no way through it.
	ErrReverse = errors.New("tunnels need a server that fleet connects to, and this one connects to fleet")
)

// Times are the waiting times, shorter in tests.
type Times struct {
	// FirstPause is the time between two attempts to reach a server, at first;
	// it doubles up to MaxPause.
	FirstPause, MaxPause time.Duration
	// Patience is how long a connection to a tunnel waits for its server.
	Patience time.Duration
	// Settle is how long Open waits to see whether the server is reached.
	Settle time.Duration
}

var defaultTimes = Times{FirstPause: time.Second, MaxPause: time.Minute, Patience: 15 * time.Second, Settle: 3 * time.Second}

// Keeper holds tunnels open until its context ends.
type Keeper struct {
	ctx     context.Context
	app     *core.App
	path    string // of the ones to open again
	changed func()
	dial    func(ctx context.Context, server string) (Dialer, error)
	times   Times

	mu    sync.Mutex
	lines []*line // oldest first
	wg    sync.WaitGroup
}

// line is one tunnel. The keeper's mu guards it.
type line struct {
	Tunnel
	// wanted is the local port it was given first. It takes it again when it can.
	wanted         int
	sent, received atomic.Int64
	session        *session // nil while it is closed
}

// session is a tunnel from its opening to its closing.
type session struct {
	ctx    context.Context
	stop   context.CancelFunc
	server string
	target string
	ended  chan struct{} // closed when nothing of it goes on
	poke   chan struct{} // has room for one: somebody wants it now
	// dialer is there while the server is connected. change is closed, and
	// replaced, on every change of the tunnel.
	dialer Dialer
	change chan struct{}
}

// kept is a tunnel on disk.
type kept struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Server    string `json:"server"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	LocalPort int    `json:"local_port"`
	Closed    bool   `json:"closed,omitempty"`
}

type keptFile struct {
	Tunnels []kept `json:"tunnels"`
}

// Path is the file with the tunnels that are opened again.
func Path(configDir string) string { return filepath.Join(configDir, "data", "tunnels.json") }

func readKept(path string) ([]kept, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- fixed file beneath the controller data directory
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var file keptFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("read the tunnels to open again: %w", err)
	}
	return file.Tunnels, nil
}

// Wanted reports whether a daemon that starts has tunnels to open.
func Wanted(configDir string) bool {
	list, err := readKept(Path(configDir))
	return err == nil && slices.ContainsFunc(list, func(t kept) bool { return !t.Closed })
}

// New returns a keeper and opens the tunnels that are to be opened again.
// changed is called when a tunnel changes, except for its numbers of bytes; it
// must not block.
func New(ctx context.Context, app *core.App, changed func()) (*Keeper, error) {
	return newKeeper(ctx, app, changed, func(ctx context.Context, server string) (Dialer, error) {
		dialer, err := app.OpenTunnelDialer(ctx, server)
		if err != nil {
			return nil, err // not a nil *TunnelDialer in an interface
		}
		return dialer, nil
	}, defaultTimes)
}

func newKeeper(ctx context.Context, app *core.App, changed func(), dial func(context.Context, string) (Dialer, error), times Times) (*Keeper, error) {
	k := &Keeper{ctx: ctx, app: app, path: Path(app.ConfigDir), changed: changed, dial: dial, times: times}
	list, err := readKept(k.path)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, t := range list {
		k.lines = append(k.lines, &line{wanted: t.LocalPort, Tunnel: Tunnel{ID: t.ID, Name: t.Name, Server: t.Server, Host: t.Host, Port: t.Port,
			LocalPort: t.LocalPort, Keep: true, State: StateClosed}})
	}
	for i, t := range list { // all are known now, so none takes the port of another
		if t.Closed {
			continue
		}
		l := k.lines[i]
		avoid := 0
		if server, err := app.GetServer(t.Server); err == nil {
			avoid = itself(server.Address, t.Host, t.Port)
		}
		listener, err := k.listen(l, t.LocalPort, t.Port, avoid)
		if err != nil {
			l.State, l.Error = StateFailed, "No local port is free"
			continue
		}
		k.start(l, listener)
	}
	return k, nil
}

// save writes the tunnels to open again. The caller holds mu.
func (k *Keeper) save() error {
	file := keptFile{Tunnels: []kept{}}
	for _, l := range k.lines {
		if l.Keep {
			file.Tunnels = append(file.Tunnels, kept{ID: l.ID, Name: l.Name, Server: l.Server, Host: l.Host, Port: l.Port, LocalPort: l.wanted, Closed: l.State == StateClosed})
		}
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	if err := fsx.WritePrivate(k.path, data); err != nil {
		return fmt.Errorf("the tunnels to open again could not be recorded: %w", err)
	}
	return nil
}

func (l *line) now() Tunnel {
	t := l.Tunnel
	t.Sent, t.Received = l.sent.Load(), l.received.Load()
	return t
}

// List returns all tunnels, the oldest first.
func (k *Keeper) List() []Tunnel {
	k.mu.Lock()
	defer k.mu.Unlock()
	list := make([]Tunnel, len(k.lines))
	for i, l := range k.lines {
		list[i] = l.now()
	}
	return list
}

// Busy counts the tunnels that an end of the daemon would cut off for good, or
// while somebody uses them. One that is opened again and has no connection is
// not among them.
func (k *Keeper) Busy() int {
	n := 0
	for _, t := range k.List() {
		if (t.State == StateOpen || t.State == StateConnecting) && (!t.Keep || t.Connections > 0) {
			n++
		}
	}
	return n
}

// Wait returns once nothing goes on any more. The keeper's context has ended.
func (k *Keeper) Wait() { k.wg.Wait() }

var hostPattern = regexp.MustCompile(`^[A-Za-z0-9_.:%-]{1,253}$`)

// BadRequestError says what is wrong with a request.
type BadRequestError struct{ text string }

func (e *BadRequestError) Error() string { return e.text }

// check completes a request, or says what is wrong with it.
func (r *Request) check() error {
	r.Name, r.Host = strings.TrimSpace(r.Name), strings.Trim(strings.TrimSpace(r.Host), "[]")
	if r.Host == "" {
		r.Host = "localhost"
	}
	switch {
	case !hostPattern.MatchString(r.Host):
		return &BadRequestError{fmt.Sprintf("%q is not an address", r.Host)}
	case r.Port < 1 || r.Port > 65535:
		return &BadRequestError{"the port must be a number from 1 to 65535"}
	case r.LocalPort < 0 || r.LocalPort > 65535:
		return &BadRequestError{"the local port must be a number from 1 to 65535, or 0 for any"}
	case len(r.Name) > 100 || safetext.Terminal(r.Name, false) != r.Name:
		return &BadRequestError{"a name has at most 100 characters, on one line"}
	}
	if r.Name == "" {
		r.Name = net.JoinHostPort(r.Host, strconv.Itoa(r.Port))
	}
	return nil
}

// Open opens a tunnel and waits a moment to see whether its server is reached;
// a tunnel that is still connecting goes on trying. One that leads to the same
// place and is open already is returned as it is, and a closed one is opened
// again.
func (k *Keeper) Open(ctx context.Context, req Request) (Tunnel, error) {
	if err := req.check(); err != nil {
		return Tunnel{}, err
	}
	server, err := k.app.GetServer(req.Server)
	if err != nil {
		return Tunnel{}, err
	}
	if server.Mode != transport.ModeDirect {
		return Tunnel{}, ErrReverse
	}
	req.Server = server.Name
	l, err := k.begin(req, itself(server.Address, req.Host, req.Port))
	if err != nil {
		return Tunnel{}, err
	}
	k.changed()
	return k.settled(ctx, l), nil
}

func (k *Keeper) begin(req Request, avoid int) (*line, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.ctx.Err() != nil {
		return nil, errors.New("the fleet daemon is stopping")
	}
	var l *line
	for _, have := range k.lines {
		if have.Server != req.Server || have.Host != req.Host || have.Port != req.Port {
			continue
		}
		if have.session == nil {
			if l == nil || have.wanted == req.LocalPort {
				l = have
			}
			continue
		}
		if req.LocalPort == 0 || req.LocalPort == have.LocalPort || req.LocalPort == have.wanted {
			before := have.Tunnel
			have.Name, have.Keep = req.Name, req.Keep
			if err := k.save(); err != nil {
				have.Tunnel = before
				return nil, err
			}
			return have, nil
		}
	}
	isNew := l == nil
	if isNew {
		if err := k.makeRoom(); err != nil {
			return nil, err
		}
		var raw [6]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, err
		}
		l = &line{Tunnel: Tunnel{ID: "t" + hex.EncodeToString(raw[:])}}
	}
	want := req.LocalPort
	if want == 0 {
		want = l.wanted
	}
	listener, err := k.listen(l, want, req.Port, avoid)
	if err != nil {
		return nil, err
	}
	if want == 0 {
		want = portOf(listener)
	}
	before, wanted := l.Tunnel, l.wanted
	l.Tunnel = Tunnel{ID: l.ID, Name: req.Name, Server: req.Server, Host: req.Host, Port: req.Port, Keep: req.Keep, State: StateConnecting}
	l.wanted = want
	if isNew {
		k.lines = append(k.lines, l)
	}
	if err := k.save(); err != nil {
		_ = listener.Close()
		l.Tunnel, l.wanted = before, wanted
		if isNew {
			k.lines = k.lines[:len(k.lines)-1]
		}
		return nil, err
	}
	k.start(l, listener)
	return l, nil
}

// makeRoom forgets the oldest closed tunnel when there are too many. The caller
// holds mu.
func (k *Keeper) makeRoom() error {
	if len(k.lines) < maxTunnels {
		return nil
	}
	i := slices.IndexFunc(k.lines, func(l *line) bool { return l.session == nil && !l.Keep })
	if i < 0 {
		return ErrTooMany
	}
	k.lines = slices.Delete(k.lines, i, i+1)
	return nil
}

func portOf(l net.Listener) int { return l.Addr().(*net.TCPAddr).Port }

// listen takes a port of this machine for l: want if it is free, else the next
// free one, and never avoid. With want 0 it is one close to the remote port. The
// caller holds mu.
func (k *Keeper) listen(l *line, want, remote, avoid int) (net.Listener, error) {
	try := func(port int) net.Listener {
		if port == avoid || answers(port) {
			return nil
		}
		listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			return nil
		}
		return listener
	}
	if want != 0 {
		if listener := try(want); listener != nil {
			return listener, nil
		}
	} else {
		want = remote
	}
	if want < 1024 { // only an administrator may listen there on many systems
		want += 8000
	}
	for port := want; port < want+100 && port <= 65535; port++ {
		// A port another tunnel comes back to is not given away.
		if slices.ContainsFunc(k.lines, func(other *line) bool { return other != l && other.wanted == port }) {
			continue
		}
		if listener := try(port); listener != nil {
			return listener, nil
		}
	}
	return net.Listen("tcp4", "127.0.0.1:0")
}

// itself is the local port on which a tunnel to port of host, as the server at
// address knows it, would lead to itself, or 0. Fleet can look after the machine
// it runs on: as long as nothing listens there, every connection would open the
// next one, without end.
func itself(address, host string, port int) int {
	if IsLoopback(host) && isHere(address) {
		return port
	}
	return 0
}

// isHere reports whether an address is one of this machine. It looks nothing up.
func isHere(address string) bool {
	address = strings.Trim(strings.TrimSpace(address), "[]")
	if IsLoopback(address) {
		return true
	}
	ip := net.ParseIP(address)
	if ip == nil {
		name, err := os.Hostname()
		short := func(s string) string { return strings.TrimSuffix(strings.ToLower(s), ".local") }
		return err == nil && name != "" && short(name) == short(address)
	}
	own, _ := net.InterfaceAddrs()
	return slices.ContainsFunc(own, func(a net.Addr) bool {
		n, ok := a.(*net.IPNet)
		return ok && n.IP.Equal(ip)
	})
}

// answers reports whether a program of this machine listens on a port already.
// Listening on 127.0.0.1 can succeed all the same when it does so on all
// addresses, or on ::1, and then "localhost" would lead now here and now there:
// to a database on this machine or to one on the server.
func answers(port int) bool {
	hosts := []string{"127.0.0.1", "::1"}
	taken := make(chan bool, len(hosts))
	for _, host := range hosts { // side by side, as Windows takes its time to say no
		go func() {
			conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 300*time.Millisecond)
			if err == nil {
				_ = conn.Close()
			}
			taken <- err == nil
		}()
	}
	for range hosts {
		if <-taken {
			return true
		}
	}
	return false
}

// start begins to hold l open. The caller holds mu.
func (k *Keeper) start(l *line, listener net.Listener) {
	ctx, stop := context.WithCancel(k.ctx)
	s := &session{ctx: ctx, stop: stop, server: l.Server, target: net.JoinHostPort(l.Host, strconv.Itoa(l.Port)),
		ended: make(chan struct{}), poke: make(chan struct{}, 1), change: make(chan struct{})}
	l.session, l.State, l.Error, l.LocalPort = s, StateConnecting, "", portOf(listener)
	l.sent.Store(0)
	l.received.Store(0)
	k.wg.Go(func() { k.hold(l, s, listener) })
}

// update changes l, unless s is over.
func (k *Keeper) update(l *line, s *session, change func()) {
	k.mu.Lock()
	if l.session != s {
		k.mu.Unlock()
		return
	}
	change()
	close(s.change)
	s.change = make(chan struct{})
	k.mu.Unlock()
	k.changed()
}

// settled waits until l is connected or something is wrong, for a moment.
func (k *Keeper) settled(ctx context.Context, l *line) Tunnel {
	limit := time.NewTimer(k.times.Settle)
	defer limit.Stop()
	for {
		k.mu.Lock()
		t, s := l.now(), l.session
		var change chan struct{}
		if s != nil {
			change = s.change
		}
		k.mu.Unlock()
		if s == nil || t.State != StateConnecting || t.Error != "" {
			return t
		}
		select {
		case <-change:
		case <-limit.C:
			return t
		case <-ctx.Done():
			return t
		}
	}
}

// hold keeps s connected until it is stopped.
func (k *Keeper) hold(l *line, s *session, listener net.Listener) {
	defer close(s.ended)
	defer s.stop()
	a := newAcceptor(listener)
	accepting := make(chan struct{})
	go func() {
		defer close(accepting)
		a.run(s.ctx, func(local net.Conn) { k.carry(l, s, local) }, func(error) {})
	}()
	defer func() {
		s.stop() // a connection that waits for the server goes, too
		a.close()
		<-accepting
	}()
	pause := k.times.FirstPause
	for {
		dialer, err := k.dial(s.ctx, s.server)
		if s.ctx.Err() != nil {
			if err == nil {
				_ = dialer.Close()
			}
			return
		}
		if err == nil {
			opened := time.Now()
			k.update(l, s, func() { l.State, l.Error, l.Since, s.dialer = StateOpen, "", opened.UTC(), dialer })
			select {
			case <-s.ctx.Done():
			case <-dialer.Done():
			}
			_ = dialer.Close()
			if s.ctx.Err() != nil {
				return
			}
			// One that breaks at once is not tried again and again at once.
			if time.Since(opened) > k.times.MaxPause {
				pause = k.times.FirstPause
			}
			k.update(l, s, func() { l.State, l.Error, s.dialer = StateConnecting, "The connection was lost", nil })
		} else if why := k.hopeless(s.server); why != "" {
			k.update(l, s, func() { l.State, l.Error, l.session = StateFailed, why, nil })
			return
		} else {
			k.update(l, s, func() { l.Error = serverwork.WhyNoAnswer(err.Error()) })
		}
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(k.times.FirstPause):
		}
		select {
		case <-s.ctx.Done():
			return
		case <-s.poke:
		case <-time.After(pause - k.times.FirstPause):
		}
		pause = min(pause*2, k.times.MaxPause)
	}
}

// hopeless says why a server can never be reached for a tunnel, or "".
func (k *Keeper) hopeless(name string) string {
	if k.app.ServerRemoved(name) {
		return "This server is not in the fleet any more"
	}
	if server, err := k.app.GetServer(name); err == nil && server.Mode != transport.ModeDirect {
		return "Fleet does not connect to this server any more, the server connects to Fleet"
	}
	return ""
}

// carry brings one connection to the target and back.
func (k *Keeper) carry(l *line, s *session, local net.Conn) {
	dialer := k.connected(s)
	if dialer == nil {
		return
	}
	remote, err := dialer.Dial("tcp", s.target)
	if err != nil {
		select {
		case <-dialer.Done(): // the connection to the server is what is wrong
		case <-s.ctx.Done():
		default:
			k.update(l, s, func() { l.Error = "Nothing answers at " + s.target + " there" })
		}
		return
	}
	k.update(l, s, func() { l.Connections++; l.Error = "" })
	defer k.update(l, s, func() { l.Connections-- })
	transport.Pipe(&counted{Conn: remote, line: l}, local, dialer.Done())
}

// connected waits until the server is connected, which it asks for, and gives
// up after a while.
func (k *Keeper) connected(s *session) Dialer {
	limit := time.NewTimer(k.times.Patience)
	defer limit.Stop()
	for asked := false; ; {
		k.mu.Lock()
		dialer, change := s.dialer, s.change
		k.mu.Unlock()
		if dialer != nil {
			return dialer
		}
		if !asked {
			asked = true
			select {
			case s.poke <- struct{}{}:
			default:
			}
		}
		select {
		case <-change:
		case <-limit.C:
			return nil
		case <-s.ctx.Done():
			return nil
		}
	}
}

// counted counts what goes through a connection to the target.
type counted struct {
	net.Conn
	line *line
}

func (c *counted) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.line.received.Add(int64(n))
	return n, err
}

func (c *counted) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.line.sent.Add(int64(n))
	return n, err
}

// CloseWrite ends one direction, for programs that wait for the answer then.
func (c *counted) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Close()
}

// Close closes a tunnel for a person. It stays on the list.
func (k *Keeper) Close(id string) (Tunnel, error) {
	k.mu.Lock()
	i := slices.IndexFunc(k.lines, func(l *line) bool { return l.ID == id })
	if i < 0 {
		k.mu.Unlock()
		return Tunnel{}, ErrGone
	}
	l := k.lines[i]
	s := l.session
	l.session, l.State, l.Error, l.Connections, l.Since = nil, StateClosed, "", 0, time.Time{}
	err := k.save()
	t := l.now()
	k.mu.Unlock()
	if s != nil {
		s.stop()
		<-s.ended
		_ = k.app.Audit("tunnel.close", t.Server, "target="+s.target)
	}
	k.changed()
	return t, err
}

// Forget closes a tunnel and takes it off the list.
func (k *Keeper) Forget(id string) error {
	if _, err := k.Close(id); err != nil {
		return err
	}
	k.mu.Lock()
	k.lines = slices.DeleteFunc(k.lines, func(l *line) bool { return l.ID == id && l.session == nil })
	err := k.save()
	k.mu.Unlock()
	k.changed()
	return err
}
