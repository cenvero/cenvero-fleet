// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package entry holds the two programs that Ansible calls during a run: one
// with ssh's command line and one that prints the inventory. Both are the fleet
// binary under another name. They are clients of the run (see
// internal/ansible/ticket.go) and can do nothing without it. Ansible starts
// one for almost every step, so this package stays small.
package entry

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/execwire"
)

// The names the fleet binary goes by in a run's private folder.
const (
	SSHName       = "fleet-ansible-ssh"
	InventoryName = "fleet-ansible-inventory"
)

// The environment variables that lead to the run.
const (
	SocketEnv = "FLEET_ANSIBLE_SOCKET"
	TicketEnv = "FLEET_ANSIBLE_TICKET"
)

// connectionFailed is ssh's exit code for everything but the command's own.
const connectionFailed = 255

// Kinds of a Hello.
const (
	KindExec      = "exec"
	KindInventory = "inventory"
)

// MaxHello bounds the line a Hello is sent as.
const MaxHello = 512 << 10

// Hello opens a connection to the run: one line of JSON. For KindExec,
// execwire messages follow both ways; for KindInventory the answer does, and
// then the end.
type Hello struct {
	Ticket string `json:"ticket"`
	Kind   string `json:"kind"`
	Host   string `json:"host,omitempty"`

	Command        string `json:"command,omitempty"`
	User           string `json:"user,omitempty"`
	PTY            bool   `json:"pty,omitempty"`
	Term           string `json:"term,omitempty"`
	ConnectSeconds int    `json:"connect_seconds,omitempty"`
}

// Main runs one of the programs if that is the name this process was started
// by.
func Main(args []string) (exitCode int, ok bool) {
	if len(args) == 0 {
		return 0, false
	}
	switch filepath.Base(args[0]) {
	case SSHName:
		widenOutput()
		return ssh(args[1:], os.Stdin, os.Stdout, os.Stderr), true
	case InventoryName:
		return inventory(args[1:], os.Stdout, os.Stderr), true
	}
	return 0, false
}

func dial(hello Hello) (net.Conn, error) {
	socket, ticket := os.Getenv(SocketEnv), os.Getenv(TicketEnv)
	if socket == "" || ticket == "" {
		return nil, errors.New("this program only works for Ansible inside `fleet ansible run`; to run a command use `fleet exec`, for a shell `fleet ssh`")
	}
	conn, err := net.DialTimeout("unix", socket, 10*time.Second) // #nosec G704 -- a local socket, named by the run that started this process
	if err != nil {
		return nil, fmt.Errorf("the run this belongs to has ended (%w)", err)
	}
	hello.Ticket = ticket
	line, err := json.Marshal(hello)
	if err == nil {
		_, err = conn.Write(append(line, '\n'))
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func inventory(args []string, stdout, stderr io.Writer) int {
	hello := Hello{Kind: KindInventory}
	switch {
	case len(args) == 1 && args[0] == "--list":
	case len(args) == 2 && args[0] == "--host":
		hello.Host = args[1]
	default:
		fmt.Fprintln(stderr, "usage: "+InventoryName+" --list | --host NAME")
		return 2
	}
	conn, err := dial(hello)
	if err != nil {
		fmt.Fprintln(stderr, "fleet: "+err.Error())
		return 1
	}
	defer conn.Close()
	if n, err := io.Copy(stdout, conn); err != nil || n == 0 {
		fmt.Fprintln(stderr, "fleet: the run did not answer")
		return 1
	}
	return 0
}

func ssh(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fail := func(message string) int {
		fmt.Fprintln(stderr, "fleet: "+message)
		return connectionFailed
	}
	call, err := parseSSH(args)
	if err != nil {
		return fail(err.Error())
	}
	switch call.control {
	case "":
	case "check":
		// Ansible asks this to find out whether there is a connection to reset.
		// Every command gets a new session here, so there never is one.
		return fail("there is no shared connection")
	default:
		return 0 // stop, exit: nothing to end
	}
	if call.version {
		fmt.Fprintln(stderr, "Cenvero Fleet, a program with ssh's command line for Ansible")
		return 0
	}
	if call.hello.Host == "" {
		return fail("no server was given")
	}
	if call.hello.Command == "" {
		return fail("no command was given; for a shell use `fleet ssh`")
	}
	conn, err := dial(call.hello)
	if err != nil {
		return fail(err.Error())
	}
	defer conn.Close()
	if call.noInput {
		stdin = nil
	}
	code, err := execwire.Run(conn, conn, execwire.Stdio{Stdin: stdin, Stdout: stdout, Stderr: stderr})
	if err != nil {
		return fail(err.Error())
	}
	return code
}

// sshCall is what a command line for ssh asks for.
type sshCall struct {
	hello   Hello
	control string // the argument of -O
	version bool
	noInput bool
}

// The options of ssh(1), with and without an argument.
const (
	flagsAlone     = "46AaCfGgKkMNnqsTtVvXxYy"
	flagsWithValue = "BbcDEeFIiJLlmOoPpQRSWw"
)

// parseSSH reads a command line for ssh. Options about how ssh itself connects
// (ports, keys, jump hosts, multiplexing) have no meaning here and are ignored, as
// Fleet reaches the server its own way.
func parseSSH(args []string) (sshCall, error) {
	call := sshCall{}
	tty, noTTY := 0, false
	hostSeen := false
	option := func(flag byte, value string) error {
		switch flag {
		case 't':
			tty++
		case 'T':
			noTTY = true
		case 'n':
			call.noInput = true
		case 'V':
			call.version = true
		case 'O':
			call.control = value
		case 'l':
			call.hello.User = value
		case 'N', 'W', 'L', 'R', 'D', 'w', 's':
			return fmt.Errorf("ssh -%c is not available through Fleet; for a tunnel use `fleet tunnel`", flag)
		case 'o':
			name, setting, ok := strings.Cut(value, "=")
			if !ok {
				name, setting, _ = strings.Cut(strings.TrimSpace(value), " ")
			}
			setting = strings.Trim(strings.TrimSpace(setting), `"`)
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "user":
				if call.hello.User == "" { // the first one counts, as in ssh
					call.hello.User = setting
				}
			case "connecttimeout":
				call.hello.ConnectSeconds, _ = strconv.Atoi(setting)
			case "requesttty":
				switch strings.ToLower(setting) {
				case "yes", "force":
					tty = 2
				case "no":
					noTTY = true
				}
			}
		}
		return nil
	}
	for len(args) > 0 {
		arg := args[0]
		if arg == "--" {
			args = args[1:]
			if hostSeen {
				break
			}
			if len(args) > 0 {
				call.setHost(args[0])
				hostSeen = true
				args = args[1:]
			}
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			if hostSeen {
				break // the command
			}
			call.setHost(arg)
			hostSeen = true
			args = args[1:]
			continue // options may follow the host
		}
		args = args[1:]
		for i := 1; i < len(arg); i++ {
			flag := arg[i]
			if strings.IndexByte(flagsAlone, flag) >= 0 {
				if err := option(flag, ""); err != nil {
					return sshCall{}, err
				}
				continue
			}
			if strings.IndexByte(flagsWithValue, flag) < 0 {
				return sshCall{}, fmt.Errorf("unknown option -%c", flag)
			}
			value := arg[i+1:]
			if value == "" {
				if len(args) == 0 {
					return sshCall{}, fmt.Errorf("option -%c needs a value", flag)
				}
				value, args = args[0], args[1:]
			}
			if err := option(flag, value); err != nil {
				return sshCall{}, err
			}
			break
		}
	}
	call.hello.Kind = KindExec
	call.hello.Command = strings.Join(args, " ")
	// One -t asks for a terminal only if there is one here; Ansible gives two.
	call.hello.PTY = tty > 1 && !noTTY
	call.hello.Term = os.Getenv("TERM")
	return call, nil
}

// setHost takes [user@]host or ssh://[user@]host[:port].
func (c *sshCall) setHost(target string) {
	target, isURL := strings.CutPrefix(target, "ssh://")
	if at := strings.LastIndexByte(target, '@'); at >= 0 {
		if c.hello.User == "" {
			c.hello.User = target[:at]
		}
		target = target[at+1:]
	}
	if isURL {
		target = strings.TrimSuffix(target, "/")
		if host, _, err := net.SplitHostPort(target); err == nil {
			target = host
		}
	}
	c.hello.Host = strings.Trim(target, "[]")
}
