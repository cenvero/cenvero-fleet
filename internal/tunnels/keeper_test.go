// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tunnels

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

func newApp(t *testing.T) *core.App {
	t.Helper()
	home := testutil.CanonicalTempDir(t)
	testutil.SetHome(t, home)
	dir := filepath.Join(home, "fleet")
	if _, err := core.Initialize(core.InitOptions{ConfigDir: dir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly}); err != nil {
		t.Fatal(err)
	}
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	for name, mode := range map[string]transport.Mode{"db-01": transport.ModeDirect, "web-01": transport.ModeDirect, "far-01": transport.ModeReverse} {
		if err := app.AddServer(core.ServerRecord{Name: name, Address: "192.0.2.10", Port: 2222, User: "cenvero-agent", Mode: mode}); err != nil {
			t.Fatal(err)
		}
	}
	return app
}

// bench is a keeper whose servers are reached through dialers of the test.
type bench struct {
	*Keeper
	t    *testing.T
	app  *core.App
	stop context.CancelFunc

	mu      sync.Mutex
	down    error // why servers cannot be reached
	dialers []*fakeTunnelDialer
	changes chan struct{} // has room for one
}

// Fleet can look after the machine it runs on. A tunnel to a port there must not
// listen on that very port: it would lead to itself.
func TestATunnelNeverLeadsToItself(t *testing.T) {
	app := newApp(t)
	free, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portOf(free)
	_ = free.Close()
	addresses := map[string]string{"here-01": "127.0.0.1", "here-02": "localhost", "here-03": "::1"}
	if name, err := os.Hostname(); err == nil && name != "" {
		addresses["here-04"] = strings.ToUpper(name)
	}
	own, _ := net.InterfaceAddrs()
	for _, a := range own {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			addresses["here-05"] = n.IP.String()
		}
	}
	for name, address := range addresses {
		if itself(address, "localhost", port) != port || itself(address, "10.0.0.5", port) != 0 {
			t.Errorf("%s (%s) is this machine", name, address)
		}
	}
	if itself("192.0.2.10", "localhost", port) != 0 || itself("db.example.com", "127.0.0.1", port) != 0 {
		t.Error("another machine is not this one")
	}

	if err := app.AddServer(core.ServerRecord{Name: "here-01", Address: "127.0.0.1", Port: 2222, User: "cenvero-agent", Mode: transport.ModeDirect}); err != nil {
		t.Fatal(err)
	}
	b := newBench(t, app)
	for _, wish := range []int{0, port} {
		got, err := b.Open(t.Context(), Request{Server: "here-01", Port: port, LocalPort: wish, Keep: true})
		if err != nil || got.LocalPort == port {
			t.Errorf("wished for %d: %+v, %v", wish, got, err)
		}
	}
	b.end()
	// Neither does it when the daemon opens it again.
	for _, again := range newBench(t, app).List() {
		if again.LocalPort == port || again.LocalPort == 0 {
			t.Errorf("opened again: %+v", again)
		}
	}
}

func newBench(t *testing.T, app *core.App) *bench {
	t.Helper()
	b := &bench{t: t, app: app, changes: make(chan struct{}, 1)}
	ctx, stop := context.WithCancel(context.Background())
	b.stop = stop
	k, err := newKeeper(ctx, app, func() {
		select {
		case b.changes <- struct{}{}:
		default:
		}
	}, func(context.Context, string) (Dialer, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.down != nil {
			return nil, b.down
		}
		d := newFakeTunnelDialer(false)
		b.dialers = append(b.dialers, d)
		return d, nil
	}, Times{FirstPause: time.Millisecond, MaxPause: 20 * time.Millisecond, Patience: 20 * time.Second, Settle: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	b.Keeper = k
	t.Cleanup(b.end)
	return b
}

// end is the end of the daemon.
func (b *bench) end() { b.stop(); b.Wait() }

func (b *bench) reach(err error) {
	b.mu.Lock()
	b.down = err
	b.mu.Unlock()
}

func (b *bench) breakLast() {
	b.mu.Lock()
	defer b.mu.Unlock()
	_ = b.dialers[len(b.dialers)-1].Close()
}

func (b *bench) open(req Request) Tunnel {
	b.t.Helper()
	tunnel, err := b.Open(b.t.Context(), req)
	if err != nil {
		b.t.Fatal(err)
	}
	return tunnel
}

// until waits for a state of the only tunnel, after every change.
func (b *bench) until(what string, right func(Tunnel) bool) Tunnel {
	b.t.Helper()
	limit := time.After(20 * time.Second)
	for {
		list := b.List()
		if len(list) == 1 && right(list[0]) {
			return list[0]
		}
		select {
		case <-b.changes:
		case <-limit:
			b.t.Fatalf("not %s: %+v", what, list)
		}
	}
}

// echo is a program on the server that sends back what it gets.
func echo(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); _ = c.Close() }()
		}
	}()
	return portOf(l)
}

func say(t *testing.T, port int, text string) (net.Conn, error) {
	t.Helper()
	c := dialLocal(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if _, err := io.WriteString(c, text); err != nil {
		return c, err
	}
	answer := make([]byte, len(text))
	_, err := io.ReadFull(c, answer)
	if err == nil && string(answer) != text {
		t.Errorf("answer %q", answer)
	}
	return c, err
}

func TestATunnelFromItsOpeningToItsEnd(t *testing.T) {
	b := newBench(t, newApp(t))
	target := echo(t)
	tunnel := b.open(Request{Name: "Echo", Server: "db-01", Port: target})
	if tunnel.State != StateOpen || tunnel.Host != "localhost" || tunnel.Since.IsZero() || tunnel.LocalPort == 0 || tunnel.LocalPort == target {
		t.Fatalf("%+v", tunnel)
	}
	conn, err := say(t, tunnel.LocalPort, "hello")
	if err != nil {
		t.Fatal(err)
	}
	// Bytes are counted once they are written, and the answer may be faster. The
	// numbers alone are no change that the keeper reports, so this looks again.
	for end := time.Now().Add(20 * time.Second); b.List()[0].Sent != 5 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if now := b.List()[0]; now.Connections != 1 || now.Sent != 5 || now.Received != 5 || b.Busy() != 1 {
		t.Errorf("in use: %+v, busy %d", now, b.Busy())
	}
	_ = conn.Close()
	b.until("without connections", func(t Tunnel) bool { return t.Connections == 0 })

	if closed, err := b.Close(tunnel.ID); err != nil || closed.State != StateClosed || b.Busy() != 0 {
		t.Fatalf("closed: %+v, %v", closed, err)
	}
	if c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(tunnel.LocalPort))); err == nil {
		_ = c.Close()
		t.Error("the local port is still taken")
	}
	entries, _ := b.app.AuditEntries()
	if last := entries[len(entries)-1]; last.Action != "tunnel.close" || last.Target != "db-01" || last.Details != "target=localhost:"+strconv.Itoa(target) {
		t.Errorf("audit %+v", last)
	}
	// The same place again is the same tunnel, on the same port.
	if again := b.open(Request{Name: "Echo", Server: "db-01", Port: target}); again.ID != tunnel.ID || again.LocalPort != tunnel.LocalPort || again.Sent != 0 {
		t.Errorf("opened again: %+v", again)
	}
	if err := b.Forget(tunnel.ID); err != nil || len(b.List()) != 0 {
		t.Errorf("forgotten: %v, %+v", err, b.List())
	}
	if _, err := b.Close(tunnel.ID); !errors.Is(err, ErrGone) {
		t.Errorf("close one that is gone: %v", err)
	}
}

// Whatever else is open on this machine, a tunnel is never where others could
// use it, and never in front of a program that is there already.
func TestTheLocalPort(t *testing.T) {
	b := newBench(t, newApp(t))
	everywhere, err := net.Listen("tcp", ":0") // like a database of this machine
	if err != nil {
		t.Fatal(err)
	}
	defer everywhere.Close()
	taken := portOf(everywhere)
	tunnel := b.open(Request{Server: "db-01", Port: 5432, LocalPort: taken})
	if tunnel.LocalPort == taken || tunnel.LocalPort == 0 || tunnel.State != StateOpen {
		t.Errorf("wanted %d, which is taken: %+v", taken, tunnel)
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		ip, ok := a.(*net.IPNet)
		if !ok || ip.IP.IsLoopback() || ip.IP.To4() == nil {
			continue
		}
		if c, err := net.DialTimeout("tcp", net.JoinHostPort(ip.IP.String(), strconv.Itoa(tunnel.LocalPort)), time.Second); err == nil {
			_ = c.Close()
			t.Errorf("the tunnel can be reached at %s", ip.IP)
		}
	}
	// Two at once are one, and get no two ports.
	var wg sync.WaitGroup
	ids := make([]string, 8)
	for i := range ids {
		wg.Go(func() {
			if got, err := b.Open(t.Context(), Request{Server: "web-01", Port: 80, Host: "10.0.0.7"}); err == nil {
				ids[i] = got.ID
			}
		})
	}
	wg.Wait()
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("ids %v", ids)
		}
	}
	if list := b.List(); len(list) != 2 || list[1].LocalPort == list[0].LocalPort || list[1].LocalPort < 1024 {
		t.Errorf("%+v", list)
	}
}

func TestALostConnectionComesBack(t *testing.T) {
	b := newBench(t, newApp(t))
	target := echo(t)
	b.reach(errors.New("dial tcp 192.0.2.10:2222: connect: connection refused"))
	tunnel := b.open(Request{Server: "db-01", Port: target})
	if tunnel.State != StateConnecting || tunnel.Error != "No answer" || b.Busy() != 1 {
		t.Fatalf("a server that is away: %+v", tunnel)
	}
	// Who connects meanwhile waits for the server and is not turned away.
	answered := make(chan error, 1)
	go func() { _, err := say(t, tunnel.LocalPort, "patience"); answered <- err }()
	b.reach(nil)
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	first := b.until("open", func(t Tunnel) bool { return t.State == StateOpen && t.Error == "" })
	b.reach(errors.New("no route to host"))
	b.breakLast()
	b.until("connecting", func(t Tunnel) bool { return t.State == StateConnecting && t.Connections == 0 && t.Error == "No answer" })
	b.reach(nil)
	if again := b.until("open again", func(t Tunnel) bool { return t.State == StateOpen }); again.LocalPort != first.LocalPort || !again.Since.After(first.Since) {
		t.Errorf("before %+v, after %+v", first, again)
	}
	if _, err := say(t, tunnel.LocalPort, "back"); err != nil {
		t.Error(err)
	}
}

func TestNothingAtTheOtherEnd(t *testing.T) {
	b := newBench(t, newApp(t))
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	nobody := portOf(l)
	_ = l.Close()
	// The server of this test is this machine, where the tunnel must not lead
	// to itself.
	tunnel := b.open(Request{Server: "db-01", Port: nobody, LocalPort: max(1024, nobody-1)})
	c := dialLocal(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(tunnel.LocalPort)))
	if _, err := io.ReadAll(c); err != nil {
		t.Fatal(err)
	}
	b.until("open with an explanation", func(t Tunnel) bool {
		return t.State == StateOpen && t.Error == "Nothing answers at localhost:"+strconv.Itoa(nobody)+" there"
	})
}

func TestKeptTunnelsAreOpenedAgain(t *testing.T) {
	app := newApp(t)
	first := newBench(t, app)
	target := echo(t)
	kept := first.open(Request{Name: "Kept", Server: "db-01", Port: target, Keep: true})
	first.open(Request{Name: "Not kept", Server: "db-01", Port: 81})
	closed := first.open(Request{Name: "Closed", Server: "db-01", Port: 82, Keep: true})
	if first.Busy() != 1 { // the other two come back by themselves
		t.Errorf("busy %d", first.Busy())
	}
	if !Wanted(app.ConfigDir) {
		t.Error("the next daemon has nothing to open")
	}
	if _, err := first.Close(closed.ID); err != nil {
		t.Fatal(err)
	}
	first.end()
	if info, err := os.Stat(Path(app.ConfigDir)); err != nil || !testutil.PermIs(info, 0o600) {
		t.Errorf("the file: %v, %v", info, err)
	}

	second := newBench(t, app)
	second.untilOne(kept.ID, StateOpen)
	list := second.List()
	if len(list) != 2 || list[0].LocalPort != kept.LocalPort || list[0].Name != "Kept" || list[1].State != StateClosed || list[1].LocalPort != closed.LocalPort {
		t.Fatalf("after a restart: %+v", list)
	}
	if _, err := say(t, kept.LocalPort, "again"); err != nil {
		t.Error(err)
	}
	if _, err := second.Close(kept.ID); err != nil {
		t.Fatal(err)
	}
	if Wanted(app.ConfigDir) {
		t.Error("closed ones are to be opened")
	}
}

func (b *bench) untilOne(id, state string) {
	b.t.Helper()
	limit := time.After(20 * time.Second)
	for {
		for _, t := range b.List() {
			if t.ID == id && t.State == state {
				return
			}
		}
		select {
		case <-b.changes:
		case <-limit:
			b.t.Fatalf("%s is not %s: %+v", id, state, b.List())
		}
	}
}

func TestTunnelsThatCannotBe(t *testing.T) {
	app := newApp(t)
	b := newBench(t, app)
	if _, err := b.Open(t.Context(), Request{Server: "far-01", Port: 80}); !errors.Is(err, ErrReverse) {
		t.Errorf("a server that connects to fleet: %v", err)
	}
	if _, err := b.Open(t.Context(), Request{Server: "nope", Port: 80}); err == nil {
		t.Error("a server that does not exist")
	}
	for _, req := range []Request{{Port: 0}, {Port: 70000}, {Port: 80, LocalPort: -1}, {Port: 80, Host: "a b"}, {Port: 80, Host: "x;y"}, {Port: 80, Name: "a\nb"}, {Port: 80, Name: strings.Repeat("x", 101)}} {
		req.Server = "db-01"
		var bad *BadRequestError
		if _, err := b.Open(t.Context(), req); !errors.As(err, &bad) {
			t.Errorf("%+v: %v", req, err)
		}
	}
	if len(b.List()) != 0 {
		t.Fatalf("%+v", b.List())
	}
	// One whose server is removed gives up.
	b.open(Request{Server: "db-01", Port: 80})
	if err := app.RemoveServerWithOptions("db-01", core.RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	b.reach(errors.New("server not found"))
	b.breakLast()
	b.until("failed", func(t Tunnel) bool { return t.State == StateFailed && strings.Contains(t.Error, "not in the fleet") })
	if b.Busy() != 0 {
		t.Error("a tunnel that failed keeps the daemon")
	}
}
