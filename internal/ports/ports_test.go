// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ports

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
)

func TestWhatListens(t *testing.T) {
	for name, c := range map[string]struct{ output, want string }{
		"ss": {`Netid State  Recv-Q Send-Q Local Address:Port  Peer Address:Port Process
udp   UNCONN 0      0      127.0.0.53%lo:53         0.0.0.0:*     users:(("systemd-resolve",pid=1,fd=3))
tcp   LISTEN 0      128          0.0.0.0:22         0.0.0.0:*     users:(("sshd",pid=7,fd=3))
tcp   LISTEN 0      128             [::]:22            [::]:*
tcp   LISTEN 0      128 [::ffff:127.0.0.1]:8005          *:*      users:(("java",pid=9,fd=3))
tcp   LISTEN 0      128                *:9100            *:*
tcp   LISTEN 0      128         10.0.0.5:5432       0.0.0.0:*     users:(("postgres",pid=9,fd=3))
`, "[{53 udp systemd-resolve true } {22 tcp sshd false } {8005 tcp java true } {9100 tcp  false } {5432 tcp postgres false 10.0.0.5}]"},
		"netstat": {`Active Internet connections (only servers)
Proto Recv-Q Send-Q Local Address           Foreign Address         State       PID/Program name
tcp        0      0 0.0.0.0:22              0.0.0.0:*               LISTEN      812/sshd: /usr/sbin
tcp        0      0 127.0.0.1:6379          0.0.0.0:*               LISTEN      -
udp        0      0 0.0.0.0:68              0.0.0.0:*                           600/dhclient
`, "[{22 tcp sshd false } {6379 tcp  true } {68 udp dhclient false }]"},
		"lsof": {`COMMAND    PID USER   FD   TYPE             DEVICE SIZE/OFF NODE NAME
postgres   512  ada    7u  IPv6 0x1234567890abcdef      0t0  TCP [::1]:5432 (LISTEN)
Web\x20App 700  ada    9u  IPv4 0x1234567890abcdef      0t0  TCP *:8080 (LISTEN)
`, "[{5432 tcp postgres true } {8080 tcp Web App false }]"},
		"windows": {"windows tcp 0.0.0.0 3389 svchost\r\nwindows tcp :: 3389 svchost\r\nwindows udp 127.0.0.1 1900 svchost\r\nwindows tcp 127.0.0.1 5000 \r\n",
			"[{3389 tcp svchost false } {1900 udp svchost true } {5000 tcp  true }]"},
	} {
		if got := fmt.Sprint(parseListeners(c.output)); got != c.want+" <nil>" {
			t.Errorf("%s:\n got %s\nwant %s", name, got, c.want)
		}
	}
}

// Fleet's own port is marked, whatever it is called there, and where nobody
// could read a firewall nothing is said about it.
func TestTheStateOfPorts(t *testing.T) {
	listeners := []listener{{port: 2222, proto: core.ProtoTCP, program: "fleet-agent"}, {port: 80, proto: core.ProtoTCP}, {port: 5432, proto: core.ProtoTCP, local: true}}
	unknown := describe(listeners, core.FirewallView{Backend: core.FirewallBackendUnknown, AgentPort: 2222}, false)
	if len(unknown.Items) != 3 || unknown.Items[0].Port != 80 || unknown.Items[0].Open != nil || !unknown.Items[1].Yours || unknown.Items[1].Name != "Fleet" || unknown.Items[0].Yours {
		t.Errorf("%+v", unknown.Items)
	}
	none := describe(listeners, core.FirewallView{Backend: core.FirewallBackendUnknown, AgentPort: 2222}, true)
	if none.Firewall.Kind != "" || none.Firewall.Enabled || !*none.Items[0].Open || *none.Items[2].Open {
		t.Errorf("without a firewall: %+v", none)
	}
	secret := describe(listeners, core.FirewallView{Backend: core.FirewallBackendUFW, Unreadable: "ERROR: You need to be root"}, true)
	if secret.Items[0].Open != nil || secret.Firewall.Error == "" || secret.Firewall.Kind != "ufw" {
		t.Errorf("an agent without the rights: %+v", secret)
	}
}

func TestNamesOfPrograms(t *testing.T) {
	for _, c := range []struct {
		port    int
		program string
		name    string
		web     bool
	}{{5432, "", "PostgreSQL", false}, {15432, "postgres", "PostgreSQL", false}, {80, "nginx", "nginx", true}, {8080, "java", "Web app", true}, {443, "", "Website", true}, {4711, "own", "", false}} {
		if name, web := Name(c.port, c.program); name != c.name || web != c.web {
			t.Errorf("%d %s: %q, %t", c.port, c.program, name, web)
		}
	}
}

// A server decides what it answers. However long its list is, looking through it
// does not take the daemon's time.
func TestAHugeListOfPortsIsReadInTime(t *testing.T) {
	var b strings.Builder
	for i := range 65535 {
		fmt.Fprintf(&b, "windows tcp 10.0.0.%d %d x\nwindows udp :: %d\n", i%200, i+1, i+1)
	}
	testutil.Within(t, 20*time.Second, func() {
		listeners, err := parseListeners(b.String())
		if err != nil || len(listeners) != 2*65535 {
			t.Errorf("%d, %v", len(listeners), err)
		}
	})
	if _, err := parseListeners(strings.Repeat("x", maxListing+1)); err == nil {
		t.Error("a longer one was read")
	}
}
