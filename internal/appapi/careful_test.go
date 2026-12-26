// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appapi

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
	"github.com/cenvero/fleet/pkg/proto"
)

// ward is a few servers whose services fail, or which go away, after something
// was done to them.
type ward struct {
	mu     sync.Mutex
	order  []string            // where something was done
	failed map[string][]string // services that have failed, from the beginning
	after  map[string][]string // and those that do once something was done
	gone   map[string]bool     // does not answer after that
}

func (v *ward) did(server string) bool {
	for _, name := range v.order {
		if name == server {
			return true
		}
	}
	return false
}

func (v *ward) answer(server string, env proto.Envelope) (proto.Envelope, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.gone[server] && v.did(server) {
		return proto.Envelope{}, errors.New("dial tcp: connect: no route to host")
	}
	switch env.Action {
	case "service.control":
		v.order = append(v.order, server)
		return envelope(proto.ServiceInfo{Name: "x.service", ActiveState: "active"})
	case "shell.exec":
		p, err := proto.DecodePayload[proto.ExecPayload](env.Payload)
		if err != nil || p.Command != tasks.FailedServices {
			return proto.Envelope{}, errors.New("unexpected command " + p.Command)
		}
		units := v.failed[server]
		if v.did(server) {
			units = append(units[:len(units):len(units)], v.after[server]...)
		}
		out := ""
		for _, unit := range units {
			out += "fleet:failed=" + unit + "\n"
		}
		return envelope(proto.ExecResult{Stdout: out + "fleet:services=1\n"})
	}
	return envelope(proto.HelloPayload{NodeName: server})
}

func carefulHarness(t *testing.T, v *ward) *harness {
	t.Helper()
	times := quick
	times.RestartLimit = time.Second
	h := newHarness(t, withTimes(times))
	for _, name := range []string{"web-01", "web-02", "web-03", "web-04"} {
		h.addServer(t, linux(name))
	}
	h.agent = v.answer
	return h
}

func one(more m) m {
	body := m{"task": "service", "all": true, "params": m{"unit": "x.service", "action": "restart"}, "at_once": 1, "stop_on_failure": true}
	for key, value := range more {
		body[key] = value
	}
	return body
}

func TestOneServerAfterTheOther(t *testing.T) {
	t.Parallel()
	// A service that was broken before is nobody's fault.
	v := &ward{failed: map[string][]string{"web-02": {"old.service"}}}
	h := carefulHarness(t, v)
	got := h.awaitTask(t, h.startTask(t, one(nil)))
	if got.State != execDone || got.Counts[tasks.Done] != 4 || strings.Join(v.order, " ") != "web-01 web-02 web-03 web-04" {
		t.Errorf("%+v, %v", got, v.order)
	}
}

func TestTheRestIsLeftAloneAfterAFailure(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ward          *ward
		summary, rest string
	}{
		"a service failed": {ward: &ward{after: map[string][]string{"web-02": {"nginx.service"}}},
			summary: "nginx does not run any more", rest: "Not started, because nginx does not run any more on web-02"},
		"two services failed": {ward: &ward{after: map[string][]string{"web-02": {"nginx.service", "php.service"}}},
			summary: "2 services do not run any more, such as nginx", rest: "Not started, because 2 services do not run any more on web-02"},
		"it is gone": {ward: &ward{gone: map[string]bool{"web-02": true}},
			summary: "It did not come back", rest: "Not started, because web-02 did not come back"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := c.ward
			h := carefulHarness(t, v)
			got := h.awaitTask(t, h.startTask(t, one(nil)))
			if got.State != taskCancelled || got.Results[0].State != tasks.Done || got.Results[1].State != tasks.Failed || got.Results[1].Summary != c.summary {
				t.Errorf("%+v", got)
			}
			for _, r := range got.Results[2:] {
				if r.State != taskCancelled || r.Summary != c.rest {
					t.Errorf("%+v, want %q", r, c.rest)
				}
			}
			if strings.Join(v.order, " ") != "web-01 web-02" {
				t.Errorf("something was done on %v", v.order)
			}
		})
	}
	// Without it, everybody gets their turn.
	v := &ward{after: map[string][]string{"web-02": {"nginx.service"}}}
	h := carefulHarness(t, v)
	if got := h.awaitTask(t, h.startTask(t, one(m{"stop_on_failure": false}))); got.Counts[tasks.Done] != 4 {
		t.Errorf("%+v", got)
	}
}

func TestSoManyAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		h.addServer(t, linux(name))
	}
	var mu sync.Mutex
	now, most := 0, 0
	h.execs.run = func(context.Context, string, execRequest) execOutcome {
		mu.Lock()
		now++
		most = max(most, now)
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		mu.Lock()
		now--
		mu.Unlock()
		return execOutcome{Status: execOK, Stdout: "fleet:text=1\n"}
	}
	got := h.awaitTask(t, h.startTask(t, m{"task": "compare", "all": true, "params": m{"what": "kernel"}, "at_once": 2}))
	if got.Counts[tasks.Done] != 5 || most > 2 {
		t.Errorf("%+v, %d at once", got, most)
	}
	const path = "/api/app/tasks/run"
	h.refused(t, "POST", path, m{"task": "check-updates", "all": true, "at_once": -1}, 400, "bad-request")
	h.refused(t, "POST", path, m{"task": "check-updates", "all": true, "require_approval": true, "stop_on_failure": true}, 400, "bad-request")
}

// How far an installation is comes from what the package manager prints.
func TestAnInstallationSaysHowFarItIs(t *testing.T) {
	t.Parallel()
	programs := maps.Clone(slowApt)
	programs["apt-get"] = strings.Replace(programs["apt-get"], "echo x >>$BOX/begun;",
		`echo "2 upgraded, 0 newly installed, 0 to remove and 0 not upgraded."; echo "Unpacking openssl (2) over (1) ..."; echo "Unpacking zstd (2) over (1) ...";`, 1)
	s := newShellServer(t, programs)
	h := installHarness(t, newController(t), s)
	h.addServer(t, linux("web"))
	id := h.startTask(t, m{"task": "install-updates", "servers": []string{"web"}, "confirm": true})
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if p := h.task(t, id).Results[0].Progress; p != nil {
			if *p != 0.5 {
				t.Errorf("%v of it is done", *p)
			}
			break
		}
		if time.Now().After(end) {
			t.Fatal("it never said how far it is")
		}
	}
	now := want[struct{ Items []NowItem }](t, h, "GET", "/api/app/now", nil).Items
	if len(now) != 1 || now[0].Progress == nil || *now[0].Progress != 0.5 {
		t.Errorf("%+v", now)
	}
	s.make(t, "go")
	if r := h.awaitTask(t, id).Results[0]; r.State != tasks.Done || r.Progress != nil || r.Summary != "2 updates installed" {
		t.Errorf("%+v", r)
	}
}

func TestWhatATaskWouldRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addServer(t, linux("web-01"))
	h.addServer(t, linux("web-02"))
	windows := linux("win-01")
	windows.Observed.OS = "windows"
	h.addServer(t, windows)
	if _, err := core.SaveRules(h.app.ConfigDir, core.Rules{Hide: []string{"hunter\\d+"}}, nil); err != nil {
		t.Fatal(err)
	}
	h.execs.run = func(context.Context, string, execRequest) execOutcome {
		t.Error("something ran")
		return execOutcome{Status: execError}
	}
	h.agent = func(string, proto.Envelope) (proto.Envelope, error) {
		t.Error("a server was asked")
		return proto.Envelope{}, errors.New("no")
	}
	preview := func(body m) []taskCommand {
		t.Helper()
		return want[struct{ Commands []taskCommand }](t, h, "POST", "/api/app/tasks/preview", body).Commands
	}
	entries := func() int {
		list, err := h.daemon.AuditEntries()
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	before := entries()
	got := preview(m{"task": "install-updates", "all": true})
	if len(got) != 2 || got[0].System != "Linux" || strings.Join(got[0].Servers, " ") != "web-01 web-02" || !strings.Contains(got[0].Command, "apt-get") || got[1].System != "Windows" || strings.Join(got[1].Servers, " ") != "win-01" {
		t.Errorf("%+v", got)
	}
	got = preview(m{"task": "disk-space", "servers": []string{"web-01"}, "params": m{"path": "/srv/hunter22"}})
	if len(got) != 1 || strings.Contains(got[0].Command, "hunter22") || !strings.Contains(got[0].Command, "/srv/") {
		t.Errorf("what is to be hidden is shown: %+v", got)
	}
	got = preview(m{"task": "service", "all": true, "params": m{"unit": "nginx.service", "action": "stop"}})
	if len(got) != 1 || got[0].Command != "systemctl stop nginx.service" || len(got[0].Servers) != 2 || got[0].Note != "" {
		t.Errorf("only where the task exists: %+v", got)
	}
	if got = preview(m{"task": "open-port", "servers": []string{"web-01"}, "params": m{"port": "443"}}); len(got) != 1 || got[0].Command != "ufw allow 443/tcp" || got[0].Note == "" {
		t.Errorf("%+v", got)
	}
	if got = preview(m{"task": "compare", "all": true, "params": m{"what": "agent"}}); got == nil || len(got) != 0 {
		t.Errorf("nothing runs for that: %+v", got)
	}
	h.refused(t, "POST", "/api/app/tasks/preview", m{"task": "nonsense", "all": true}, 400, "bad-request")
	h.refused(t, "POST", "/api/app/tasks/preview", m{"task": "check-updates", "servers": []string{"nope"}}, 400, "unknown-server")
	if n := entries(); n != before {
		t.Errorf("%d entries in the audit log", n-before)
	}
	if runs := want[struct{ Runs []m }](t, h, "GET", "/api/app/tasks/runs", nil); len(runs.Runs) != 0 {
		t.Errorf("%v", runs)
	}
}
