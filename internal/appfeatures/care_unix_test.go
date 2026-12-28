// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package appfeatures

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/pkg/proto"
)

func byServer(answer m, name string) m {
	for _, row := range list(answer, "servers") {
		if row["server"] == name {
			return row
		}
	}
	return nil
}

func checkOf(row m, id string) m {
	for _, c := range list(row, "checks") {
		if c["id"] == id {
			return c
		}
	}
	return nil
}

func allAnswered(answer m) bool { return answer["refreshing"] == false }

func TestHealthOfServers(t *testing.T) {
	d := newDaemon(t)
	for _, name := range []string{"good-01", "bad-01", "far-01"} {
		d.server(name)
	}
	d.server("win-01", func(r *core.ServerRecord) { r.Observed.OS = "windows" })
	var asked atomic.Int32
	d.play(func(_ context.Context, server, command string) (proto.ExecResult, error) {
		asked.Add(1)
		now := time.Now().Unix()
		switch server {
		case "far-01":
			return proto.ExecResult{}, fmt.Errorf("dial tcp: connection refused")
		case "win-01":
			t.Errorf("a Windows server got a shell script")
		case "bad-01":
			return proto.ExecResult{Stdout: fmt.Sprintf("EPOCH=%d\nSWAPKB=0\nDISK=91\nREBOOT=1\nLOAD1=9.5\nNPROC=2\n", now-7200)}, nil
		}
		return proto.ExecResult{Stdout: fmt.Sprintf("EPOCH=%d\nSWAPKB=2097152\nDISK=41\nREBOOT=0\nLOAD1=\nNPROC=4\n", now)}, nil
	})
	first := d.get("health/list") // nobody waits for it
	if row := byServer(first, "bad-01"); first["refreshing"] != true || row["state"] != "unknown" || text(row["checks"]) != "[]" || row["as_of"] != nil || row["error"] != nil {
		t.Errorf("%v", first)
	}
	if glance := d.get("glance"); first["refreshing"] == true && glance["health"] != nil && glance["health"].(m)["as_of"] == nil {
		t.Errorf("%v", glance)
	}
	all := d.until("health/list", allAnswered)
	bad := byServer(all, "bad-01")
	for id, want := range map[string][3]string{
		"disk":    {"The disk is nearly full", "91% used", "disk-space"},
		"load":    {"It has more to do than it can", "9.5 on 2 processors", ""},
		"swap":    {"It has no swap space", "Programs are ended when the memory is full", ""},
		"restart": {"It needs a restart", "", "restart"},
		"clock":   {"Its clock is wrong", "2 hours behind", ""},
	} {
		c := checkOf(bad, id)
		fix, _ := c["fix"].(m)
		detail, _ := c["detail"].(string)
		if c["state"] != "problem" || c["title"] != want[0] || detail != want[1] || (want[2] == "") != (fix == nil) || fix != nil && fix["task"] != want[2] {
			t.Errorf("%s: %v", id, c)
		}
	}
	good := byServer(all, "good-01")
	if disk, load := checkOf(good, "disk"), checkOf(good, "load"); bad["state"] != "problem" || good["state"] != "unknown" || disk["state"] != "ok" || disk["detail"] != "41% used" || load["state"] != "unknown" || load["detail"] != nil {
		t.Errorf("%v", good)
	}
	if far := byServer(all, "far-01"); far["error"] != "No answer" || far["state"] != "problem" || text(far["checks"]) != "[]" {
		t.Errorf("%v", far)
	}
	if win := byServer(all, "win-01"); win["state"] != "unknown" || len(list(win, "checks")) != 1 {
		t.Errorf("%v", win)
	}
	if glance := d.get("glance")["health"].(m); glance["ok"] != 0.0 || glance["problems"] != 2.0 || glance["as_of"] == nil {
		t.Errorf("%v", glance)
	}
	// What is new enough is not asked for again, unless somebody wants it.
	n := asked.Load()
	if d.get("health/list"); asked.Load() != n {
		t.Error("the servers were asked again")
	}
	d.post("health/run?server=bad-01", nil)
	d.until("health/list", allAnswered)
	if asked.Load() != n+1 {
		t.Errorf("%d servers were asked", asked.Load()-n)
	}
	// It is still known after a restart of the daemon.
	d.stop()
	again := startDaemon(t, d.core)
	if row := byServer(again.get("health/list"), "bad-01"); row["state"] != "problem" || row["as_of"] == nil {
		t.Errorf("%v", row)
	}
}

func TestADoctorForOneServer(t *testing.T) {
	d := newDaemon(t)
	d.server("web-01")
	d.server("far-01")
	d.server("win-01", func(r *core.ServerRecord) { r.Observed.OS = "windows" })
	d.play(func(_ context.Context, server, command string) (proto.ExecResult, error) {
		if server == "far-01" {
			return proto.ExecResult{}, fmt.Errorf("dial tcp: connection refused")
		}
		switch {
		case strings.HasPrefix(command, "echo"):
			return proto.ExecResult{Stdout: "fleet-doctor-ok\n"}, nil
		case strings.Contains(command, "/dev/tcp/127.0.0.1/22"):
			return proto.ExecResult{Stdout: "closed\n"}, nil
		case strings.HasPrefix(command, "df"):
			return proto.ExecResult{Stdout: "95%\n"}, nil
		case strings.HasPrefix(command, "free"):
			return proto.ExecResult{Stdout: "2097152\n"}, nil
		case strings.Contains(command, "needs-restarting"):
			return proto.ExecResult{Stdout: "unknown\n"}, nil
		}
		return proto.ExecResult{Stdout: fmt.Sprintln(time.Now().Unix() + 3600)}, nil
	})
	got := d.get("health/doctor?server=web-01") // the first answer is waited for
	for id, want := range map[string]string{
		"agent": "ok|The agent answers|", "ssh": "problem|SSH does not answer|", "disk": "problem|The disk is nearly full|95% used", "swap": "ok|It has swap space|2.1 GB",
		"restart": "unknown|It does not say whether it needs a restart|", "clock": "problem|Its clock is wrong|60 minutes ahead",
	} {
		c := checkOf(got, id)
		detail, _ := c["detail"].(string)
		if have := fmt.Sprintf("%v|%v|%s", c["state"], c["title"], detail); have != want {
			t.Errorf("%s: %s, want %s", id, have, want)
		}
	}
	if got["state"] != "problem" || checkOf(got, "agent-port") != nil || got["as_of"] == nil {
		t.Errorf("%v", got)
	}
	if far := d.post("health/doctor?server=far-01", nil); far["error"] != "No answer" || far["state"] != "problem" {
		t.Errorf("%v", far)
	}
	d.refused("GET", "health/doctor?server=win-01", nil, 501, "unsupported")
	d.refused("GET", "health/doctor?server=nope", nil, 404, "unknown-server")
}

const probed = "HOSTNAME==cmd()\nOS=Debian GNU/Linux\nOSVERSION=13\nARCH=x86_64\nCPU=4\nMEM=16Gi\nDISKTOTAL=160G\nDISKUSED=40G\nMEMKB=16384\nDISKKB=1000 250\nIPS=10.0.0.5 198.51.100.7 \nPORTS=22 443 \nSERVICES=nginx.service ssh.service \n"

func TestTheInventory(t *testing.T) {
	d := newDaemon(t)
	dir := d.core.ConfigDir
	d.server("web-01")
	d.server("far-01")
	if err := core.NewTagStore(dir).SetTags("web-01", map[string]string{"env": "prod"}); err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int32
	d.play(func(_ context.Context, server, _ string) (proto.ExecResult, error) {
		if asked.Add(1); server == "far-01" {
			return proto.ExecResult{}, fmt.Errorf("dial tcp: connection refused")
		}
		return proto.ExecResult{Stdout: probed}, nil
	})
	d.get("inventory/list")
	all := d.until("inventory/list", allAnswered)
	web, far := byServer(all, "web-01"), byServer(all, "far-01")
	if web["memory_bytes"] != 16384.0*1024 || web["disk_bytes"] != 1000.0*1024 || web["disk_used_bytes"] != 250.0*1024 || web["cpu_count"] != 4.0 || web["os_version"] != "13" ||
		text(web["public_ips"]) != `["198.51.100.7"]` || text(web["listen_ports"]) != "[22,443]" || text(web["tags"]) != `{"env":"prod"}` || web["as_of"] == nil {
		t.Errorf("%v", web)
	}
	if far["error"] != "No answer" || far["memory_bytes"] != nil || far["as_of"] != nil || far["hostname"] != nil {
		t.Errorf("what is not known is not left out: %v", far)
	}
	// `fleet inventory` sees the same, and what it finds out shows here.
	var cached core.Inventory
	var err error
	d.until("inventory/list", func(m) bool { cached, err = core.LoadInventory(dir); return err == nil })
	if err != nil || len(cached.Items) != 1 || cached.Items[0].MemoryTotal != "16Gi" {
		t.Fatalf("%+v, %v", cached, err)
	}
	item := cached.Items[0]
	item.CPUCount, item.ProbedAt = 8, time.Now().UTC()
	if err := core.UpdateInventory(dir, func(inv core.Inventory) core.Inventory { inv.Items = []core.InventoryItem{item}; return inv }); err != nil {
		t.Fatal(err)
	}
	n := asked.Load()
	if web := byServer(d.get("inventory/list"), "web-01"); web["cpu_count"] != 8.0 || asked.Load() != n {
		t.Errorf("%v, %d asked", web, asked.Load()-n)
	}
	d.post("inventory/refresh?server=web-01", nil)
	if web := byServer(d.until("inventory/list", allAnswered), "web-01"); web == nil || asked.Load() != n+1 {
		t.Errorf("%v", web)
	}

	resp, err := d.client.Get("http://fleet/api/app/inventory/export?format=csv")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	rows, err := csv.NewReader(resp.Body).ReadAll()
	if err != nil || len(rows) != 3 || rows[2][0] != "web-01" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("%v, %v", rows, err)
	}
	// What a server calls itself is no formula for a spreadsheet.
	if rows[2][1] != "'=cmd()" || rows[2][6] != "16777216" || rows[1][6] != "" {
		t.Errorf("%q", rows)
	}
	d.refused("GET", "inventory/export?format=xls", nil, 400, "bad-request")
	if out := d.get("inventory/export?format=json&server=web-01"); byServer(out, "web-01")["cpu_count"] != 4.0 {
		t.Errorf("%v", out)
	}
}

// driftDaemon has a server whose files are in a folder of this machine.
func driftDaemon(t *testing.T) (*daemon, *shells) {
	t.Helper()
	// Made first, so that its folder goes away after the daemon has stopped.
	s := newShells(t, map[string]string{})
	d := newDaemon(t)
	d.server("web-01", func(r *core.ServerRecord) { r.Capabilities = agent.DetectCapabilities() })
	d.play(s.answer)
	files := agent.NewFileManagerKeeping(s.file("web-01", "replaced")).(interface {
		Edit(context.Context, proto.FileEditPayload) (proto.FileEditResult, error)
		Look(context.Context, proto.FileLookPayload) (proto.FileLookResult, error)
	})
	d.mu.Lock()
	d.agent = func(server string, env proto.Envelope) (proto.Envelope, error) {
		s.mu.Lock()
		down := s.down[server]
		s.mu.Unlock()
		if down {
			return proto.Envelope{}, transport.NotSent(errors.New("dial tcp 192.0.2.1:2222: connect: connection refused"))
		}
		var result any
		var err error
		switch env.Action {
		case proto.ActionFileEdit:
			var p proto.FileEditPayload
			if p, err = proto.DecodePayload[proto.FileEditPayload](env.Payload); err == nil {
				proto.AttachBinary(&p, env)
				result, err = files.Edit(context.Background(), p)
			}
		case proto.ActionFileLook:
			var p proto.FileLookPayload
			if p, err = proto.DecodePayload[proto.FileLookPayload](env.Payload); err == nil {
				result, err = files.Look(context.Background(), p)
			}
		default:
			err = fmt.Errorf("unexpected %s", env.Action)
		}
		var refused *agent.RPCError
		if errors.As(err, &refused) {
			return proto.Envelope{Error: &proto.Error{Code: refused.Code, Message: refused.Message}}, nil
		}
		return proto.Envelope{Payload: result}, err
	}
	d.mu.Unlock()
	return d, s
}

func fileOf(answer m, path string) m {
	for _, row := range list(answer, "servers") {
		for _, f := range list(row, "files") {
			if f["path"] == path {
				return f
			}
		}
	}
	return nil
}

func TestFilesThatChange(t *testing.T) {
	d, s := driftDaemon(t)
	var told atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { told.Add(1) }))
	defer hook.Close()
	if err := core.NewNotifyStore(d.core.ConfigDir).Add(core.NotifyTarget{Kind: core.NotifyKindWebhook, URL: hook.URL, Events: []string{core.NotifyEventDrift}, AllowInternal: true}); err != nil {
		t.Fatal(err)
	}
	s.write("web-01", "a.conf", "one\ntwo\nthree\n")
	s.write("web-01", "b.conf", "b\n")
	a, b := s.file("web-01", "a.conf"), s.file("web-01", "b.conf")
	if got := d.get("drift/list"); text(got["servers"]) != "[]" {
		t.Errorf("%v", got)
	}
	d.post("drift/capture", m{"server": "web-01", "paths": []string{a, b}})
	check := func() m {
		t.Helper()
		d.post("drift/check", nil)
		return d.until("drift/list", allAnswered)
	}
	if got := check(); fileOf(got, a)["state"] != "unchanged" || fileOf(got, a)["seen"] != nil || byServer(got, "web-01")["captured"] == nil || told.Load() != 0 {
		t.Errorf("%v, %d notifications", got, told.Load())
	}

	s.write("web-01", "a.conf", "one\n2\nthree\n")
	got := check()
	since := fileOf(got, a)["seen"]
	if fileOf(got, a)["state"] != "changed" || since == nil || fileOf(got, b)["state"] != "unchanged" {
		t.Errorf("%v", got)
	}
	if got := check(); fileOf(got, a)["seen"] != since {
		t.Errorf("since when it is changed is forgotten: %v", got)
	}
	d.until("hello", func(m) bool { return told.Load() > 0 })
	if told.Load() != 1 {
		t.Errorf("%d notifications of one change", told.Load())
	}
	if glance := d.get("glance")["drift"].(m); glance["servers"] != 1.0 || glance["changed"] != 1.0 || glance["as_of"] == nil {
		t.Errorf("%v", glance)
	}
	diff := d.get("drift/diff?server=web-01&path=" + a)
	if !strings.Contains(diff["diff"].(string), "-two\n+2\n") || diff["note"] != nil {
		t.Errorf("%v", diff)
	}
	// Also after a restart of the daemon, which keeps no contents.
	d.stop()
	stored, err := os.ReadFile(filepath.Join(d.core.ConfigDir, "data", "drift.json"))
	if err != nil || strings.Contains(string(stored), "three") {
		t.Errorf("contents are kept: %s, %v", stored, err)
	}
	answer, files := d.answer, d.agent
	d = startDaemon(t, d.core)
	d.mu.Lock()
	d.answer, d.agent = answer, files
	d.mu.Unlock()
	if diff := d.get("drift/diff?server=web-01&path=" + a); !strings.Contains(diff["diff"].(string), "-two\n+2\n") || diff["seen"] != since {
		t.Errorf("%v", diff)
	}

	// What somebody accepts is what they have seen.
	s.write("web-01", "a.conf", "one\nanother\nthree\n")
	d.refused("POST", "drift/accept", m{"server": "web-01", "path": a}, 409, "conflict")
	d.until("drift/list", allAnswered)
	d.post("drift/accept", m{"server": "web-01", "path": a})
	if got := d.until("drift/list", allAnswered); fileOf(got, a)["state"] != "unchanged" {
		t.Errorf("%v", got)
	}
	// Watching another file keeps what is known about the others, and one that is
	// missing can be let go.
	s.write("web-01", "a.conf", "changed again\n")
	s.write("web-01", "c.conf", "c\n")
	c := s.file("web-01", "c.conf")
	d.post("drift/capture", m{"server": "web-01", "paths": []string{a, b, c}})
	if err := os.Remove(b); err != nil {
		t.Fatal(err)
	}
	if got := check(); fileOf(got, a)["state"] != "changed" || fileOf(got, b)["state"] != "missing" || fileOf(got, b)["why"] == nil || fileOf(got, c)["state"] != "unchanged" {
		t.Errorf("%v", got)
	}
	d.post("drift/accept", m{"server": "web-01", "path": b})
	if got := d.until("drift/list", allAnswered); fileOf(got, b) != nil {
		t.Errorf("%v", got)
	}
	d.until("hello", func(m) bool { return told.Load() >= 2 }) // of what is new only

	s.away("web-01", true)
	d.post("drift/check?server=web-01", nil)
	if row := byServer(d.until("drift/list", allAnswered), "web-01"); row["error"] != "No answer" || fileOf(m{"servers": []any{row}}, a)["state"] != "changed" {
		t.Errorf("a server that is away: %v", row)
	}
	s.away("web-01", false)

	for _, bad := range []m{{"server": "web-01"}, {"server": "web-01", "paths": []string{"etc/x"}}, {"server": "web-01", "paths": []string{"--help"}}, {"server": "web-01", "paths": []string{"/etc/../x"}}} {
		d.refused("POST", "drift/capture", bad, 400, "bad-request")
	}
	d.refused("POST", "drift/capture", m{"server": "web-01", "paths": []string{a, s.file("web-01", "none")}}, 502, "failed")
	d.refused("GET", "drift/diff?server=web-01&path=/etc/passwd", nil, 404, "not-found")
	d.refused("POST", "drift/restore", m{"server": "web-01", "path": "/etc/passwd"}, 404, "not-found")
	d.post("drift/capture", m{"server": "web-01", "paths": []string{}})
	if got := d.get("drift/list"); text(got["servers"]) != "[]" {
		t.Errorf("%v", got)
	}
	if n := len(d.audited("drift.accept")); n != 2 {
		t.Errorf("%d entries", n)
	}
}

// A change inside a key shows neither its beginning nor its end, by which it is
// known. It must be hidden all the same.
func TestADiffHidesSecrets(t *testing.T) {
	d, s := driftDaemon(t)
	key := func(line string) string {
		return "-----BEGIN PRIVATE KEY-----\n" + strings.Repeat("AAAAAAAAAAAAAAAA\n", 12) + line + "\n" + strings.Repeat("BBBBBBBBBBBBBBBB\n", 12) + "-----END PRIVATE KEY-----\n"
	}
	s.write("web-01", "app.pem", key("OLDKEYLINE"))
	s.write("web-01", "app.env", "NAME=shop\npassword=correct-horse\n")
	pem, env := s.file("web-01", "app.pem"), s.file("web-01", "app.env")
	if _, err := core.SaveRules(d.core.ConfigDir, core.Rules{HideUsual: true}, nil); err != nil {
		t.Fatal(err)
	}
	d.post("drift/capture", m{"server": "web-01", "paths": []string{pem, env}})
	s.write("web-01", "app.pem", key("NEWKEYLINE"))
	s.write("web-01", "app.env", "NAME=store\npassword=battery-staple\n")
	d.post("drift/check", nil)
	d.until("drift/list", allAnswered)
	hidden := d.get("drift/diff?server=web-01&path=" + pem)
	if hidden["diff"] != nil || hidden["note"] != "What has changed is hidden by the rules" || strings.Contains(text(hidden), "KEYLINE") {
		t.Errorf("%v", hidden)
	}
	partly := d.get("drift/diff?server=web-01&path=" + env)
	if !strings.Contains(text(partly), "+NAME=store") || strings.Contains(text(partly), "horse") || strings.Contains(text(partly), "staple") {
		t.Errorf("%v", partly)
	}
}

func TestAFileIsWrittenBack(t *testing.T) {
	d, s := driftDaemon(t)
	s.write("web-01", "a.conf", "as it was\n")
	a := s.file("web-01", "a.conf")
	if err := os.Chmod(a, 0o640); err != nil {
		t.Fatal(err)
	}
	d.post("drift/capture", m{"server": "web-01", "paths": []string{a}})
	if same := d.post("drift/restore", m{"server": "web-01", "path": a}); same["changed"] != false {
		t.Errorf("%v", same)
	}
	undo := func(guard m) {
		t.Helper()
		command := guard["undo"].(string)
		if out, err := exec.Command("/bin/sh", "-c", command).CombinedOutput(); err != nil { // #nosec G204 -- fleet's own command
			t.Fatalf("%s: %v %s", command, err, out)
		}
	}
	s.write("web-01", "a.conf", "somebody's change\n")
	guard := d.post("drift/restore", m{"server": "web-01", "path": a, "minutes": 5})["guard"].(m)
	info, err := os.Stat(a)
	if err != nil || s.read("web-01", "a.conf") != "as it was\n" || info.Mode().Perm() != 0o640 || guard["state"] != "waiting" || guard["title"] != "Restored "+a || s.guards() != "arm" {
		t.Errorf("%q, %v, %v, %s", s.read("web-01", "a.conf"), info, guard, s.guards())
	}
	undo(guard)
	if s.read("web-01", "a.conf") != "somebody's change\n" {
		t.Errorf("after the undo: %q", s.read("web-01", "a.conf"))
	}
	// One that is missing is made again, and its undo takes it away.
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	guard = d.post("drift/restore", m{"server": "web-01", "path": a})["guard"].(m)
	if s.read("web-01", "a.conf") != "as it was\n" {
		t.Errorf("%v", guard)
	}
	undo(guard)
	if _, err := os.Stat(a); !os.IsNotExist(err) {
		t.Errorf("after the undo: %v", err)
	}
	if e := d.audited("drift.restore"); len(e) != 2 || strings.Contains(fmt.Sprint(e), "as it was") {
		t.Errorf("%+v", e)
	}
	if os.Getuid() == 0 {
		return
	}
	// One the agent may not read is there all the same.
	s.write("web-01", "a.conf", "private\n")
	if err := os.Chmod(a, 0); err != nil {
		t.Fatal(err)
	}
	d.refused("POST", "drift/restore", m{"server": "web-01", "path": a}, 409, "conflict")
	if err := os.Chmod(a, 0o600); err != nil {
		t.Fatal(err)
	}
	if s.read("web-01", "a.conf") != "private\n" {
		t.Error("it was changed")
	}
}

// Whose a file is, who may do what with it and where a link leads belong to what
// is looked after.
func TestRightsAndLinksAreLookedAfter(t *testing.T) {
	d, s := driftDaemon(t)
	for _, name := range []string{"a.conf", "b.conf", "secret"} {
		s.write("web-01", name, name+"\n")
	}
	a, b, secret := s.file("web-01", "a.conf"), s.file("web-01", "b.conf"), s.file("web-01", "secret")
	if err := os.Symlink("a.conf", s.file("web-01", "link")); err != nil {
		t.Fatal(err)
	}
	link := s.file("web-01", "link")
	d.post("drift/capture", m{"server": "web-01", "paths": []string{a, b, link}})
	check := func() m {
		t.Helper()
		d.until("drift/list", allAnswered) // a look on its way may be from before a change
		d.post("drift/check", nil)
		return d.until("drift/list", allAnswered)
	}
	got := check()
	for _, path := range []string{a, b, link} {
		if f := fileOf(got, path); f["state"] != "unchanged" || f["changes"] != nil || f["content_only"] != nil {
			t.Errorf("%v", f)
		}
	}
	if fileOf(got, link)["link"] != "a.conf" || fileOf(got, a)["link"] != nil {
		t.Errorf("%v", got)
	}

	if err := os.Chmod(a, 0o666); err != nil { // #nosec G302 -- what the test is about
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(b), os.Symlink(secret, b)); err != nil {
		t.Fatal(err)
	}
	got = check()
	if f := fileOf(got, a); f["state"] != "changed" || text(f["changes"]) != `["everybody may read it and write to it now","its group may read it and write to it now (0666, before 0600)"]` {
		t.Errorf("%v", f)
	}
	if f := fileOf(got, b); f["state"] != "changed" || f["link"] != secret || text(f["changes"]) != `["is a link to `+secret+` now"]` {
		t.Errorf("%v", f)
	}
	if diff := d.get("drift/diff?server=web-01&path=" + a); diff["diff"] != nil || diff["note"] != "The content is as it was" {
		t.Errorf("%v", diff)
	}
	d.refused("POST", "drift/restore", m{"server": "web-01", "path": b}, 409, "conflict")
	d.post("drift/restore", m{"server": "web-01", "path": a})
	if info, err := os.Stat(a); err != nil || info.Mode() != 0o600 {
		t.Errorf("%v, %v", info, err)
	}
	// It is right as it is now, with its rights.
	if err := os.Chmod(a, 0o640); err != nil { // #nosec G302 -- as above
		t.Fatal(err)
	}
	check()
	d.post("drift/accept", m{"server": "web-01", "path": a})
	if f := fileOf(d.until("drift/list", allAnswered), a); f["state"] != "unchanged" {
		t.Errorf("%v", f)
	}

	// What was captured without them goes on, and says so until it is accepted.
	old := core.Baseline{Server: "web-01", Paths: map[string]core.BaselineEntry{a: {Content: "a.conf\n", SHA256: core.HashContent("a.conf\n")}}}
	if err := core.NewBaselineStore(d.core.ConfigDir).Replace(old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(a, 0o666); err != nil { // #nosec G302 -- as above
		t.Fatal(err)
	}
	if f := fileOf(check(), a); f["state"] != "unchanged" || f["content_only"] != true {
		t.Errorf("%v", f)
	}
	s.write("web-01", "a.conf", "changed\n")
	if out := d.post("drift/restore", m{"server": "web-01", "path": a}); out["note"] == nil {
		t.Errorf("%v", out)
	}
	check()
	d.post("drift/accept", m{"server": "web-01", "path": a})
	if f := fileOf(d.until("drift/list", allAnswered), a); f["state"] != "unchanged" || f["content_only"] != nil {
		t.Errorf("%v", f)
	}

	// A folder others can write to: a file in it is one, a link leads anywhere.
	shared := s.file("web-01", "shared")
	if err := errors.Join(os.Mkdir(shared, 0o700), os.Chmod(shared, 0o777), os.Symlink(secret, filepath.Join(shared, "x"))); err != nil { // #nosec G302 -- as above
		t.Fatal(err)
	}
	e := d.refused("POST", "drift/capture", m{"server": "web-01", "paths": []string{filepath.Join(shared, "x")}}, 502, "failed")
	if !strings.Contains(text(e), "cannot be looked after") || !strings.Contains(text(e), "another user can change") {
		t.Errorf("%v", e)
	}
}

func put(t *testing.T, folder, name, text string) {
	t.Helper()
	file := filepath.Join(folder, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func there(folder, name string) string {
	data, err := os.ReadFile(filepath.Join(folder, filepath.FromSlash(name)))
	if err != nil {
		return "-"
	}
	return string(data)
}

func TestFoldersAreCompared(t *testing.T) {
	d := newDaemon(t)
	d.realAgent("web-01")
	here, away := t.TempDir(), t.TempDir()
	put(t, here, "index.html", "one")
	put(t, here, "same.css", "same")
	put(t, away, "index.html", "two!")
	put(t, away, "same.css", "same")
	put(t, away, "old/x", "x")
	got := d.post("copies/compare", m{"a": m{"server": "", "path": here}, "b": m{"server": "web-01", "path": away}})
	want := `{"counts":{"different":1,"only_a":0,"only_b":1,"same":1,"unsure":0},"different":[{"bytes_a":3,"bytes_b":4,"path":"index.html"}],"more":false,"only_a":[],"only_b":[{"bytes":1,"files":1,"folder":true,"path":"old"}],"same":[{"bytes":4,"path":"same.css"}],"skipped":0,"unsure":[]}`
	if text(got) != want {
		t.Errorf("%s", text(got))
	}
	d.refused("POST", "copies/compare", m{"a": m{"path": d.core.ConfigDir}, "b": m{"server": "web-01", "path": away}}, 403, "forbidden")
	d.refused("POST", "copies/compare", m{"a": m{"path": filepath.Dir(d.core.ConfigDir)}, "b": m{"server": "web-01", "path": away}}, 403, "forbidden")
	d.refused("POST", "copies/compare", m{"a": m{"path": "here"}, "b": m{"server": "web-01", "path": away}}, 400, "bad-request")
	d.refused("POST", "copies/compare", m{"a": m{"path": here}, "b": m{"server": "web-01", "path": "there"}}, 400, "bad-request")
	d.refused("POST", "copies/compare", m{"a": m{"path": here}, "b": m{"server": "web-01", "path": filepath.Join(away, "none")}}, 404, "not-found")
}

func TestFoldersAreKeptTheSame(t *testing.T) {
	d := newDaemon(t)
	d.realAgent("web-01")
	here, away := t.TempDir(), t.TempDir()
	put(t, here, "index.html", "one")
	put(t, here, "css/site.css", "body")
	put(t, away, "old.html", "old")
	body := m{"server": "web-01", "local": here, "remote": away, "from": "local", "name": "Site", "keep": true}
	preview := d.post("syncs/preview", body)
	if preview["copy"] != 3.0 || preview["delete"] != 1.0 || preview["bytes"] != 7.0 || list(preview, "files")[0]["action"] != "delete" || preview["held"] != nil || there(away, "index.html") != "-" {
		t.Errorf("%v", preview)
	}
	question := d.refused("POST", "syncs/start", body, 409, "confirm-required")
	if !strings.Contains(text(question), "old.html") || there(away, "old.html") != "old" {
		t.Errorf("%v", question)
	}
	body["confirmed"] = true
	id := d.post("syncs/start", body)["sync"].(m)["id"].(string)
	state := func(want string) m {
		t.Helper()
		return list(d.until("syncs/list", func(a m) bool { s := list(a, "syncs"); return len(s) == 1 && s[0]["state"] == want }), "syncs")[0]
	}
	item := state("watching")
	if item["files"] != 2.0 || item["last"] == nil || item["held"] != nil || item["error"] != nil || item["progress"] != nil || there(away, "css/site.css") != "body" || there(away, "old.html") != "-" {
		t.Errorf("%v", item)
	}
	put(t, here, "new.txt", "new")
	d.until("syncs/list", func(m) bool { return there(away, "new.txt") == "new" })
	if glance := d.get("glance")["files"].(m); glance["syncs"] != 1.0 {
		t.Errorf("%v", glance)
	}
	state("watching")
	if now := list(d.get("now"), "items"); len(now) != 1 || now[0]["kind"] != "sync" || now[0]["state"] != "open" {
		t.Errorf("%v", now)
	}

	// Another one that would write into it, or be written into by it.
	d.refused("POST", "syncs/start", m{"server": "web-01", "local": t.TempDir(), "remote": filepath.Join(away, "css"), "confirmed": true}, 409, "conflict")
	d.refused("POST", "syncs/start", m{"server": "web-01", "local": here, "remote": t.TempDir(), "from": "remote", "confirmed": true}, 409, "conflict")

	// Everything is gone here: nothing is deleted there without a yes.
	entries, err := os.ReadDir(here)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(here, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
	item = state("held")
	if item["held"] != 4.0 || item["held_why"] != "The folder that is copied is empty" || there(away, "index.html") != "one" {
		t.Errorf("%v", item)
	}
	if now := list(d.get("now"), "items"); now[0]["state"] != "waiting" || now[0]["detail"] != "4 deletions to agree to" {
		t.Errorf("%v", now)
	}
	d.post("syncs/allow?id="+id, nil)
	item = state("watching")
	if there(away, "index.html") != "-" || item["held"] != nil {
		t.Errorf("%v", item)
	}
	d.refused("POST", "syncs/allow?id="+id, nil, 409, "conflict")
	if e := d.audited("file.sync.allow"); len(e) != 1 || !strings.Contains(e[0].Details, "deletions=4") {
		t.Errorf("%+v", e)
	}

	d.post("syncs/pause?id="+id, nil)
	put(t, here, "later.txt", "later")
	if item := state("paused"); item["since"] != nil {
		t.Errorf("%v", item)
	}
	// The next daemon knows it, and leaves it paused.
	d.stop()
	d = startDaemon(t, d.core)
	if item := state("paused"); item["id"] != id || there(away, "later.txt") != "-" {
		t.Errorf("%v", item)
	}
	d.post("syncs/resume?id="+id, nil)
	d.until("syncs/list", func(m) bool { return there(away, "later.txt") == "later" })
	d.stop()
	put(t, here, "after.txt", "after")
	d = startDaemon(t, d.core)
	d.until("syncs/list", func(m) bool { return there(away, "after.txt") == "after" })

	d.post("syncs/stop?id="+id, nil)
	if got := d.get("syncs/list"); text(got["syncs"]) != "[]" || there(away, "after.txt") != "after" {
		t.Errorf("%v", got)
	}
	d.refused("POST", "syncs/stop?id="+id, nil, 404, "not-found")
	for _, bad := range []m{{"remote": "x"}, {"from": "both"}, {"local": "x"}, {"remote": "/"}, {"local": filepath.Join(here, "none")}} {
		b := m{"server": "web-01", "local": here, "remote": away, "confirmed": true}
		for key, value := range bad {
			b[key] = value
		}
		d.refused("POST", "syncs/start", b, 400, "bad-request")
	}
	d.refused("POST", "syncs/start", m{"server": "web-01", "local": filepath.Join(d.core.ConfigDir, "keys"), "remote": away, "confirmed": true}, 403, "forbidden")
}

// Backups of the controller that somebody has made in a folder that is kept the same
// do not go to the server with it.
func TestBackupsAreNotCopiedToAServer(t *testing.T) {
	d := newDaemon(t)
	d.realAgent("web-01")
	here, away := t.TempDir(), t.TempDir()
	put(t, here, "a.txt", "a")
	d.post("syncs/start", m{"server": "web-01", "local": here, "remote": away, "confirmed": true})
	d.until("syncs/list", func(a m) bool { return list(a, "syncs")[0]["state"] == "watching" })
	d.post("backups/schedule", m{"every": "day", "folder": filepath.Join(here, "backups")})
	d.post("backups/make", m{"folder": filepath.Join(here, "backups")})
	put(t, here, "b.txt", "b")
	item := list(d.until("syncs/list", func(a m) bool { return list(a, "syncs")[0]["state"] == "failed" }), "syncs")[0]
	if !strings.Contains(item["error"].(string), "own files") {
		t.Errorf("%v", item)
	}
	files, err := filepath.Glob(filepath.Join(away, "backups", "*"))
	if err != nil || len(files) != 0 {
		t.Errorf("the server has %v, %v", files, err)
	}
}

// The server's folder is copied here, without deleting anything.
func TestAFolderOfAServerIsKeptHere(t *testing.T) {
	d := newDaemon(t)
	d.realAgent("web-01")
	here, away := t.TempDir(), t.TempDir()
	put(t, away, "a.log", "a")
	put(t, here, "mine.txt", "mine")
	d.post("syncs/start", m{"server": "web-01", "local": here, "remote": away, "from": "remote", "no_delete": true})
	d.until("syncs/list", func(a m) bool { return list(a, "syncs")[0]["state"] == "watching" })
	if there(here, "a.log") != "a" || there(here, "mine.txt") != "mine" || there(away, "mine.txt") != "-" {
		t.Error("the wrong side was changed")
	}
	// It is not kept, so it ends with the daemon.
	d.stop()
	if got := startDaemon(t, d.core).get("syncs/list"); text(got["syncs"]) != "[]" {
		t.Errorf("%v", got)
	}
}

func TestASyncThatCannotGoOnSaysWhy(t *testing.T) {
	d := newDaemon(t)
	d.server("away-01", func(r *core.ServerRecord) { // nothing listens there
		r.Mode, r.Address, r.Port, r.User = "direct", "127.0.0.1", 1, "cenvero-agent"
	})
	here := t.TempDir()
	put(t, here, "x", "x")
	d.refused("POST", "syncs/start", m{"server": "away-01", "local": here, "remote": "/srv/x"}, 502, "failed")
	d.post("syncs/start", m{"server": "away-01", "local": here, "remote": "/srv/x", "confirmed": true})
	got := list(d.until("syncs/list", func(a m) bool { return list(a, "syncs")[0]["state"] == "failed" }), "syncs")[0]
	if got["error"] != "No answer" {
		t.Errorf("%v", got)
	}
}

// A clock that was set back must not keep a server from being asked again.
func TestAnAnswerFromTheFutureIsOld(t *testing.T) {
	var times atomic.Int32
	a := newAsked(t.Context(), "", func(context.Context, core.ServerRecord) (int, error) { return int(times.Add(1)), nil }, func(err error) string { return err.Error() }, func() {})
	server := []core.ServerRecord{{Name: "web-01"}}
	a.refresh(server, time.Minute)
	a.wait()
	a.refresh(server, time.Minute)
	a.wait()
	if times.Load() != 1 {
		t.Errorf("asked %d times", times.Load())
	}
	a.mu.Lock()
	a.rows["web-01"].Tried = time.Now().Add(time.Hour)
	a.mu.Unlock()
	a.refresh(server, time.Minute)
	a.wait()
	if times.Load() != 2 {
		t.Errorf("asked %d times", times.Load())
	}
}

// Whoever wants to know how it is now gets an answer from after that, also when
// the server is being asked already. One that has not had its turn is asked once.
func TestNowIsNotBefore(t *testing.T) {
	var state, times atomic.Int32
	began, goOn := make(chan struct{}, 9), make(chan struct{}, 9)
	a := newAsked(t.Context(), "", func(context.Context, core.ServerRecord) (int32, error) {
		was := state.Load()
		times.Add(1)
		began <- struct{}{}
		<-goOn
		return was, nil
	}, func(err error) string { return err.Error() }, func() {})
	server := []core.ServerRecord{{Name: "web-01"}}
	a.refresh(server, time.Minute)
	<-began
	state.Store(1)
	a.refresh(server, time.Minute)
	a.refresh(server, unlessAsked)
	goOn <- struct{}{}
	a.wait()
	if row, _ := a.look("web-01"); row.Value != 0 || times.Load() != 1 {
		t.Errorf("looking at what is known: %d, asked %d times", row.Value, times.Load())
	}

	a.refresh(server, 0)
	<-began
	state.Store(2)
	a.refresh(server, 0)
	a.refresh(server, 0)
	goOn <- struct{}{}
	goOn <- struct{}{}
	a.wait()
	if row, _ := a.look("web-01"); row.Value != 2 || times.Load() != 3 {
		t.Errorf("asking anew: %d, asked %d times", row.Value, times.Load())
	}

	for range cap(a.slots) {
		a.slots <- struct{}{}
	}
	a.refresh(server, 0)
	a.refresh(server, 0)
	goOn <- struct{}{}
	for range cap(a.slots) {
		<-a.slots
	}
	a.wait()
	if times.Load() != 4 {
		t.Errorf("before its turn: asked %d times", times.Load())
	}
}

// An answer that says that nothing is asked for any more has all there is.
func TestWhatIsCompleteHasEverything(t *testing.T) {
	d := newDaemon(t)
	d.server("web-01")
	d.play(func(_ context.Context, _, command string) (proto.ExecResult, error) {
		switch {
		case strings.HasSuffix(command, `cat -- "$at"`):
			return proto.ExecResult{Stdout: "fleet:link=\nfleet:is=644 root 0 root 0\nx"}, nil
		case strings.Contains(command, "HOSTNAME="):
			return proto.ExecResult{Stdout: probed}, nil
		}
		return proto.ExecResult{Stdout: "EPOCH=1\n"}, nil
	})
	d.post("drift/capture", m{"server": "web-01", "paths": []string{"/etc/x"}})
	d.until("drift/list", allAnswered)
	for feature, one := range map[string][2]string{"health": {"run", "as_of"}, "inventory": {"refresh", "as_of"}, "drift": {"check", "checked"}} {
		for range 150 {
			began := time.Now()
			got := d.post(feature+"/"+one[0], nil)
			for got["refreshing"] != false { // without a pause: it is about the moment in which the answer comes
				got = d.get(feature + "/list")
			}
			text, _ := byServer(got, "web-01")[one[1]].(string)
			if at, err := time.Parse(time.RFC3339Nano, text); err != nil || at.Before(began) {
				t.Fatalf("%s: nothing is asked for any more, and the answer is from %q, before %s", feature, text, began)
			}
		}
	}
}

// The time for a server goes for looking through its answer, too, so that one
// with an endless answer does not keep the others from being asked.
func TestAskingEndsInTime(t *testing.T) {
	busy := make(chan struct{})
	a := newAsked(t.Context(), "", func(context.Context, core.ServerRecord) (int, error) { <-busy; return 1, nil }, func(err error) string { return err.Error() }, func() {})
	a.limit = 10 * time.Millisecond
	server := core.ServerRecord{Name: "web"}
	a.refresh([]core.ServerRecord{server}, 0)
	a.nextAnswer(t.Context(), "web", 20*time.Second)
	if row, asking := a.look("web"); asking || !strings.Contains(row.Error, "deadline") {
		t.Errorf("%+v, still asked: %t", row, asking)
	}
	if len(a.slots) != 0 {
		t.Error("its place is not free")
	}
	close(busy)
	a.wait()
}
