// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Package ports says what listens on a server and what its firewall lets in, in
// names people know, and changes the firewall so that every change goes back by
// itself unless it is kept.
package ports

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/internal/transport"
)

// Item is a port on which something listens, or that the firewall opens.
type Item struct {
	Port int `json:"port"`
	// To is the last port of several in a row that one rule opens.
	To       int    `json:"to,omitempty"`
	Protocol string `json:"protocol"`
	// Open says whether it can be reached from outside. Nil: not known.
	Open      *bool `json:"open,omitempty"`
	Listening bool  `json:"listening"`
	Local     bool  `json:"local,omitempty"` // only programs of the server itself reach it
	// Address is the only address of the server it listens on, if it is one
	// that others reach.
	Address string `json:"address,omitempty"`
	Program string `json:"program,omitempty"`
	Name    string `json:"name,omitempty"`
	From    string `json:"from,omitempty"` // who gets in: "anywhere" or addresses
	// Yours is the port through which fleet reaches the server.
	Yours bool `json:"yours,omitempty"`
	Web   bool `json:"web,omitempty"` // a browser can open it
}

// Firewall is that of a server.
type Firewall struct {
	Enabled bool `json:"enabled"`
	// Kind is ufw, firewalld, nftables or iptables, "" for none that fleet knows.
	Kind string `json:"kind"`
	// Error says why it could not be read.
	Error string `json:"error,omitempty"`
}

// State is what a server answered.
type State struct {
	Items    []Item   `json:"items"`
	Firewall Firewall `json:"firewall"`
	Rules    []string `json:"rules"`
}

// Ask looks at a server.
func Ask(ctx context.Context, app *core.App, server core.ServerRecord) (State, error) {
	goos := strings.ToLower(server.Observed.OS)
	command := listenCommand
	if goos == "windows" {
		command = tasks.PowerShell(listenWindows)
	}
	result, err := app.ExecCommandContext(ctx, server.Name, command)
	if err != nil {
		return State{}, err
	}
	if result.ExitCode != 0 {
		return State{}, errors.New("the server has no program that lists open ports")
	}
	listeners, err := parseListeners(result.Stdout)
	if err != nil {
		return State{}, err
	}
	view := core.FirewallView{Backend: core.FirewallBackendUnknown}
	readable := goos != "windows" && goos != "darwin" // whose own firewalls fleet does not know
	if server.Mode != transport.ModeReverse {
		view.AgentPort = server.Port
	}
	if readable {
		view, err = app.ReadFirewall(ctx, server.Name)
	}
	if err != nil && !errors.Is(err, core.ErrTooManyRules) {
		return State{}, err
	}
	state := describe(listeners, view, readable && err == nil)
	if err != nil {
		state.Firewall.Error = tooManyRules
	}
	return state, nil
}

type listener struct {
	port    int
	proto   core.FirewallProtocol
	program string
	local   bool
	address string // "" for all, and for the server's own
}

const tooManyRules = "It has more rules than Fleet looks through"

// describe puts together what listens and what the firewall does about it.
func describe(listeners []listener, view core.FirewallView, known bool) State {
	state := State{Items: []Item{}, Rules: slices.Clone(view.Rules), Firewall: Firewall{Enabled: view.Active}}
	if state.Rules == nil {
		state.Rules = []string{}
	}
	if view.Backend != core.FirewallBackendUnknown {
		state.Firewall.Kind = string(view.Backend)
	}
	if view.Unreadable != "" {
		known = false
		state.Firewall.Error = "Fleet's agent may not read the firewall there"
	}
	opened, err := view.Opened()
	if err != nil || !view.CanCheck(len(listeners)+len(opened)) {
		opened, known = nil, false
		state.Firewall.Error = tooManyRules
	}
	for _, l := range listeners {
		spec := core.PortSpec{Port: l.port, Proto: l.proto}
		named := slices.ContainsFunc(opened, func(r core.PortRange) bool { return r.Proto == l.proto && r.First <= l.port && l.port <= r.Last })
		name, web := Name(l.port, l.program)
		// Programs that ask others use such ports for a moment.
		if l.proto == core.ProtoUDP && (l.port >= 32768 || l.port > 1024 && name == "") && !named {
			continue
		}
		item := Item{Port: l.port, Protocol: string(l.proto), Listening: true, Local: l.local, Address: l.address, Program: l.program, Name: name, Web: web && l.proto == core.ProtoTCP}
		if item.Yours = l.proto == core.ProtoTCP && l.port == view.AgentPort; item.Yours {
			item.Name, item.Web = "Fleet", false
		}
		if known {
			from, open := view.Admits(spec)
			if open = open && (!l.local || named); open {
				item.From = from
			}
			item.Open = &open
		}
		state.Items = append(state.Items, item)
	}
	for _, r := range opened {
		if r.First == r.Last && slices.ContainsFunc(listeners, func(l listener) bool { return l.port == r.First && l.proto == r.Proto }) {
			continue
		}
		from, open := view.Admits(core.PortSpec{Port: r.First, Proto: r.Proto})
		item := Item{Port: r.First, Protocol: string(r.Proto), Open: &open, From: from, Yours: r.Proto == core.ProtoTCP && r.First <= view.AgentPort && view.AgentPort <= r.Last}
		if r.Last > r.First {
			item.To = r.Last
		} else if item.Name, _ = Name(r.First, ""); item.Yours {
			item.Name = "Fleet"
		}
		state.Items = append(state.Items, item)
	}
	slices.SortStableFunc(state.Items, func(a, b Item) int {
		return cmp.Or(cmp.Compare(a.Port, b.Port), cmp.Compare(a.Protocol, b.Protocol), cmp.Compare(a.To, b.To))
	})
	return state
}

// ---- what listens ----

const listenCommand = `PATH="$PATH:/usr/sbin:/sbin"; LC_ALL=C; export PATH LC_ALL
has() { command -v "$1" >/dev/null 2>&1; }
if [ "$(uname)" != Linux ] && has lsof; then lsof +c 0 -nP -iTCP -sTCP:LISTEN 2>/dev/null; exit 0
elif has ss; then ss -lntup 2>/dev/null
elif has netstat; then netstat -lntup 2>/dev/null
else exit 3; fi`

const listenWindows = `$p = @{}; Get-Process | ForEach-Object { $p[[int]$_.Id] = $_.ProcessName }
Get-NetTCPConnection -State Listen | ForEach-Object { "windows tcp $($_.LocalAddress) $($_.LocalPort) $($p[[int]$_.OwningProcess])" }
Get-NetUDPEndpoint | ForEach-Object { "windows udp $($_.LocalAddress) $($_.LocalPort) $($p[[int]$_.OwningProcess])" }`

var (
	ssProgram      = regexp.MustCompile(`users:\(\("([^"]+)"`)
	netstatProgram = regexp.MustCompile(`\s[0-9]+/([^\s:]+)`)
)

// maxListing bounds the listing of a server, in bytes.
const maxListing = 4 << 20

// parseListeners reads the output of ss, netstat, lsof or listenWindows.
func parseListeners(output string) ([]listener, error) {
	if len(output) > maxListing {
		return nil, errors.New("the server's list of open ports is larger than Fleet looks through")
	}
	var out []listener
	at := map[core.PortSpec]int{}
	add := func(proto, address, program string) {
		i := strings.LastIndex(address, ":")
		if i < 0 {
			return
		}
		port, err := strconv.Atoi(address[i+1:])
		if err != nil || port < 1 || port > 65535 {
			return
		}
		l := listener{port: port, proto: core.ProtoTCP, program: strings.ReplaceAll(program, `\x20`, " ")}
		l.address, l.local = bound(address[:i])
		if strings.HasPrefix(proto, "udp") {
			l.proto = core.ProtoUDP
		}
		spec := core.PortSpec{Port: l.port, Proto: l.proto}
		if j, twice := at[spec]; twice {
			have := &out[j]
			if have.address != l.address {
				have.address = ""
			}
			have.local = have.local && l.local
			have.program = cmp.Or(have.program, l.program)
			return
		}
		at[spec] = len(out)
		out = append(out, l)
	}
	for line := range strings.Lines(output) {
		f := strings.Fields(line)
		first := func(re *regexp.Regexp) string {
			if m := re.FindStringSubmatch(line); m != nil {
				return m[1]
			}
			return ""
		}
		switch {
		case len(f) >= 4 && f[0] == "windows":
			add(f[1], f[2]+":"+f[3], strings.Join(f[4:], " "))
		case len(f) >= 9 && f[len(f)-1] == "(LISTEN)": // lsof
			add("tcp", f[len(f)-2], f[0])
		case len(f) >= 5 && (f[1] == "LISTEN" || f[1] == "UNCONN"): // ss
			add(f[0], f[4], first(ssProgram))
		case len(f) >= 5 && (strings.HasPrefix(f[0], "tcp") || strings.HasPrefix(f[0], "udp")): // netstat
			add(f[0], f[3], first(netstatProgram))
		}
	}
	return out, nil
}

// bound says what listening on an address means: on one that others reach, or
// only for the server itself.
func bound(address string) (one string, local bool) {
	address, _, _ = strings.Cut(strings.Trim(address, "[]"), "%")
	ip, err := netip.ParseAddr(address)
	switch {
	case err != nil || ip.IsUnspecified(): // "*", "0.0.0.0" and "::"
		return "", false
	case ip.Unmap().IsLoopback():
		return "", true
	}
	return ip.Unmap().String(), false
}

// ---- names ----

type known struct {
	name string
	web  bool
}

// programs are known by their name, whatever port they use.
var programs = map[string]known{
	"nginx": {"nginx", true}, "apache2": {"Apache", true}, "httpd": {"Apache", true}, "caddy": {"Caddy", true}, "traefik": {"Traefik", true},
	"haproxy": {"HAProxy", true}, "lighttpd": {"lighttpd", true}, "grafana": {"Grafana", true}, "grafana-server": {"Grafana", true},
	"prometheus": {"Prometheus", true}, "node_exporter": {"Readings", true}, "cockpit-ws": {"Cockpit", true},
	"postgres": {"PostgreSQL", false}, "postmaster": {"PostgreSQL", false}, "pgbouncer": {"PgBouncer", false}, "mysqld": {"MySQL", false}, "mariadbd": {"MariaDB", false},
	"redis-server": {"Redis", false}, "valkey-server": {"Valkey", false}, "memcached": {"Memcached", false}, "mongod": {"MongoDB", false},
	"sshd": {"SSH", false}, "sqlservr": {"SQL Server", false}, "named": {"DNS", false}, "dnsmasq": {"DNS", false}, "systemd-resolve": {"DNS", false}, "unbound": {"DNS", false},
	"smbd": {"File sharing", false}, "chronyd": {"Time", false}, "ntpd": {"Time", false}, "fleet-agent": {"Fleet", false},
}

// numbers are the ports programs of a kind usually have.
var numbers = map[int]known{
	21: {"FTP", false}, 22: {"SSH", false}, 25: {"Mail", false}, 53: {"DNS", false}, 67: {"DHCP", false}, 80: {"Website", true}, 110: {"Mail", false}, 123: {"Time", false}, 143: {"Mail", false},
	161: {"SNMP", false}, 389: {"LDAP", false}, 443: {"Website", true}, 445: {"File sharing", false}, 465: {"Mail", false}, 587: {"Mail", false}, 636: {"LDAP", false}, 993: {"Mail", false}, 995: {"Mail", false},
	1194: {"OpenVPN", false}, 1433: {"SQL Server", false}, 1521: {"Oracle Database", false}, 2049: {"NFS", false}, 2375: {"Docker", false}, 2376: {"Docker", false}, 3000: {"Web app", true}, 3306: {"MySQL", false},
	3389: {"Remote Desktop", false}, 5000: {"Web app", true}, 5353: {"Network names", false}, 5432: {"PostgreSQL", false}, 5601: {"Kibana", true}, 5672: {"RabbitMQ", false}, 5900: {"Screen sharing", false}, 5985: {"Windows management", false},
	6379: {"Redis", false}, 6432: {"PgBouncer", false}, 6443: {"Kubernetes", false}, 8000: {"Web app", true}, 8006: {"Proxmox", true}, 8080: {"Web app", true}, 8081: {"Web app", true}, 8086: {"InfluxDB", false}, 8443: {"Web app", true}, 8888: {"Web app", true},
	9000: {"Web app", true}, 9090: {"Web app", true}, 9092: {"Kafka", false}, 9100: {"Readings", true}, 9200: {"Elasticsearch", false}, 9443: {"Web app", true}, 11211: {"Memcached", false}, 15672: {"RabbitMQ", true}, 27017: {"MongoDB", false}, 51820: {"WireGuard", false},
}

// Name is what people call what listens on a port, or "", and whether a browser
// can open it.
func Name(port int, program string) (name string, web bool) {
	if k, ok := programs[strings.ToLower(program)]; ok {
		return k.name, k.web
	}
	k := numbers[port]
	return k.name, k.web
}

// cutOff lists the programs that would be cut off if the firewall were
// switched on as it is, without fleet's own port, which stays open.
func cutOff(state State, view core.FirewallView) []string {
	view = view.SwitchedOn()
	out := []string{}
	for _, item := range state.Items {
		if !item.Listening || item.Local || item.Yours {
			continue
		}
		if _, open := view.Admits(core.PortSpec{Port: item.Port, Proto: core.FirewallProtocol(item.Protocol)}); open {
			continue
		}
		text := strconv.Itoa(item.Port)
		if item.Protocol != "tcp" {
			text += "/" + item.Protocol
		}
		if name := cmp.Or(item.Name, item.Program); name != "" {
			text = fmt.Sprintf("%s (%s)", name, text)
		} else {
			text = "Port " + text
		}
		out = append(out, text)
	}
	return out
}
