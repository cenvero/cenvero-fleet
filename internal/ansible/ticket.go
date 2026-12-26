// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ansible

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/internal/ansible/entry"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
)

// gate is the only way from Ansible to the servers of a run.
//
// It is a Unix socket in a private folder (0700, the socket 0600), served by
// the process that supervises the run, so it is there exactly as long as the
// run is live. A caller has to present the run's ticket: 256 random bits that
// exist only in this process and in the environment of the ansible-playbook
// process and its children, never on disk or on a command line. The gate
// reaches only the servers the run was decided for, as decided. So the program
// with ssh's command line cannot be used to get around the rules of
// `fleet exec`.
//
// What it does not protect against is the user the run belongs to, who can
// read the environment of their own processes. The same user can read Fleet's
// keys.
type gate struct {
	dir      string // the private folder with the socket and the programs
	link     string // to dir, when that is not in the config dir
	listener net.Listener
	ticket   [sha256.Size]byte // the hash of the ticket
	env      map[string]string
	inv      Inventory
	stream   streamer
	refused  func(reason string)

	ctx    context.Context
	cancel context.CancelFunc
	calls  sync.WaitGroup

	mu       sync.Mutex
	closed   bool
	commands map[string]int // served, per server
}

// streamer runs one command on a server; core.App.StreamExec.
type streamer func(ctx context.Context, server string, spec transport.ExecStreamSpec, connectTimeout time.Duration, stdio transport.ExecStdio) (int, error)

const (
	helloTimeout = 10 * time.Second
	// maxSocketPath is what fits into a socket address on every system.
	maxSocketPath = 100
)

// openGate makes the private folder of a run under parent, or under the
// system's folder for temporary files if parent's path is too long for a
// socket.
func openGate(ctx context.Context, parent, fleet string, inv Inventory, stream streamer, refused func(string)) (g *gate, err error) {
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, err
	}
	sweepGates(parent)
	dir, err := os.MkdirTemp(parent, "")
	link := ""
	if err == nil && len(filepath.Join(dir, "gate")) > maxSocketPath {
		link = dir
		_ = os.Remove(link)
		if dir, err = os.MkdirTemp("", "fleet-ansible-"); err == nil {
			err = os.Symlink(dir, link) // so that sweepGates finds it
		}
	}
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
			if link != "" {
				_ = os.Remove(link)
			}
		}
	}()
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	ticket := hex.EncodeToString(secret)
	for _, name := range []string{entry.SSHName, entry.InventoryName} {
		if err := os.Symlink(fleet, filepath.Join(dir, name)); err != nil {
			return nil, err
		}
	}
	socket := filepath.Join(dir, "gate")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	g = &gate{
		dir: dir, link: link, listener: listener, ticket: sha256.Sum256([]byte(ticket)), inv: inv, stream: stream, refused: refused,
		env:      map[string]string{entry.SocketEnv: socket, entry.TicketEnv: ticket},
		commands: map[string]int{},
	}
	g.ctx, g.cancel = context.WithCancel(ctx)
	go g.serve()
	return g, nil
}

func (g *gate) program(name string) string { return filepath.Join(g.dir, name) }

func (g *gate) serve() {
	for {
		conn, err := g.listener.Accept()
		if err != nil {
			g.mu.Lock()
			closed := g.closed
			g.mu.Unlock()
			if closed {
				return
			}
			time.Sleep(20 * time.Millisecond) // out of descriptors, for the moment
			continue
		}
		g.mu.Lock()
		if g.closed {
			g.mu.Unlock()
			_ = conn.Close()
			return
		}
		g.calls.Add(1)
		g.mu.Unlock()
		go func() {
			defer g.calls.Done()
			defer conn.Close()
			g.answer(conn)
		}()
	}
}

// close ends the gate: every command still running on a server is stopped and
// waited for, and the folder goes.
func (g *gate) close() {
	g.mu.Lock()
	already := g.closed
	g.closed = true
	g.mu.Unlock()
	if already {
		return
	}
	g.cancel()
	_ = g.listener.Close()
	g.calls.Wait()
	_ = os.RemoveAll(g.dir)
	if g.link != "" {
		_ = os.Remove(g.link)
	}
}

// The files in a gate's folder that hold passwords while Ansible starts.
const (
	becomePasswordFile = "become-password"
	vaultPasswordFile  = "vault-password"
)

// forgetPasswords removes them once Ansible has read them.
func (g *gate) forgetPasswords() {
	for _, name := range []string{becomePasswordFile, vaultPasswordFile} {
		_ = os.Remove(filepath.Join(g.dir, name))
	}
}

// sweepGates removes the folders of runs whose process was killed: nobody
// answers at their sockets.
func sweepGates(parent string) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, entry := range entries {
		path := filepath.Join(parent, entry.Name())
		if info, err := os.Lstat(path); err != nil || time.Since(info.ModTime()) < time.Minute {
			continue // it may only just be being made
		}
		dir := path
		if entry.Type()&os.ModeSymlink != 0 {
			if dir, err = os.Readlink(path); err != nil || !strings.HasPrefix(filepath.Base(dir), "fleet-ansible-") {
				continue
			}
		}
		if conn, err := net.DialTimeout("unix", filepath.Join(dir, "gate"), time.Second); err == nil {
			_ = conn.Close()
			continue
		}
		_ = os.RemoveAll(dir)
		_ = os.Remove(path)
	}
}

// served says how many commands ran on a server.
func (g *gate) served(server string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.commands[server]
}

func (g *gate) answer(conn net.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(helloTimeout))
	reader := bufio.NewReader(conn)
	line, err := readLine(reader, entry.MaxHello)
	if err != nil {
		return
	}
	var hello entry.Hello
	valid := json.Unmarshal(line, &hello) == nil
	presented := sha256.Sum256([]byte(hello.Ticket))
	if !valid || subtle.ConstantTimeCompare(presented[:], g.ticket[:]) != 1 {
		g.refused("a call without this run's ticket")
		if hello.Kind == entry.KindExec {
			_, _ = core.ServeExecWire(g.ctx, reader, conn, func(context.Context, transport.ExecStdio) (int, error) {
				return 0, &transport.ExecRefusedError{Message: "the call does not have the ticket of this run"}
			})
		}
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	switch hello.Kind {
	case entry.KindInventory:
		if hello.Host == "" {
			_, _ = conn.Write(g.inv.ListJSON())
		} else {
			_, _ = conn.Write(g.inv.HostJSON(hello.Host))
		}
	case entry.KindExec:
		_, _ = core.ServeExecWire(g.ctx, reader, conn, func(ctx context.Context, stdio transport.ExecStdio) (int, error) {
			return g.run(ctx, hello, stdio)
		})
	}
}

// run runs one command for Ansible.
func (g *gate) run(ctx context.Context, hello entry.Hello, stdio transport.ExecStdio) (int, error) {
	server, ok := g.inv.hosts[hello.Host]
	if !ok {
		g.refused(fmt.Sprintf("a command for %q, which is not a server of this run", hello.Host))
		return 0, &transport.ExecRefusedError{Message: fmt.Sprintf("%s is not one of the servers of this run (%s)", hello.Host, g.serverList())}
	}
	g.mu.Lock()
	g.commands[server]++
	g.mu.Unlock()
	code, err := g.stream(ctx, server, transport.ExecStreamSpec{
		Command: hello.Command, User: hello.User, PTY: hello.PTY, Term: hello.Term, Columns: 80, Rows: 24,
	}, time.Duration(max(hello.ConnectSeconds, 0))*time.Second, stdio)
	if err == nil {
		return code, nil
	}
	var refused *transport.ExecRefusedError
	var tooOld *core.AgentTooOldError
	switch {
	case errors.As(err, &refused):
		return 0, &transport.ExecRefusedError{Message: server + ": " + refused.Message}
	case errors.As(err, &tooOld):
		return 0, err
	case ctx.Err() != nil && g.ctx.Err() != nil:
		return 0, errors.New("the run was stopped")
	case transport.RequestNotSent(err):
		return 0, transport.NotSent(fmt.Errorf("cannot connect to %s: %w", server, err))
	}
	return 0, fmt.Errorf("%s: %w", server, err)
}

func (g *gate) serverList() string {
	names := make([]string, 0, len(g.inv.Servers))
	for _, server := range g.inv.Servers {
		names = append(names, server.Name)
	}
	slices.Sort(names)
	if len(names) > 10 {
		return strings.Join(names[:10], ", ") + fmt.Sprintf(" and %d more", len(names)-10)
	}
	return strings.Join(names, ", ")
}

// readLine reads up to a newline, which it drops, or fails if that is more than
// limit bytes away.
func readLine(r *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > limit {
			return nil, errors.New("line too long")
		}
		line = append(line, part...)
		switch {
		case err == nil:
			return line[:len(line)-1], nil
		case !errors.Is(err, bufio.ErrBufferFull):
			if errors.Is(err, io.EOF) && len(line) > 0 {
				err = io.ErrUnexpectedEOF
			}
			return line, err
		}
	}
}
