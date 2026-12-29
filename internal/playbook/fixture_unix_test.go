// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package playbook

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
	"github.com/cenvero/fleet/internal/serverwork"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

// The servers of these tests are real agents in this process. Their commands
// run in a real shell, with programs of the test in front of the system's, so
// that no package, service or restart is a real one.
type fixture struct {
	t      *testing.T
	app    *core.App
	engine *Engine
	box    string // where the programs leave what they did
	dir    string // of the playbooks

	mu    sync.Mutex
	down  map[string]bool // by address
	conns []net.Conn
	old   []string // capabilities the agents lack
}

var programs = map[string]string{
	"id":          `if [ "$1" = -u ]; then echo 0; else exec /usr/bin/id "$@"; fi`,
	"systemd-run": "exit 1",
	"cat":         `case "$1" in */boot_id) exec /bin/cat "$BOX/boot" ;; esac; exec /bin/cat "$@"`,
	"shutdown":    `echo restart >> "$BOX/did"; if [ ! -e "$BOX/hangs" ]; then echo "boot-$(wc -l < "$BOX/did")" > "$BOX/boot"; fi`,
	"chown":       `echo "chown $*" >> "$BOX/did"`,
	"dpkg-query": `case "$*" in *' apt') exit 0 ;; esac
for p; do :; done
if [ -s "$BOX/pkg-$p" ]; then echo "installed $(/bin/cat "$BOX/pkg-$p")"; else exit 1; fi`,
	"dpkg": "exit 0",
	"apt-get": `case " $* " in *" update "*) exit 0 ;; esac
echo "apt-get $*" >> "$BOX/did"
if [ -e "$BOX/apt-fails" ]; then echo "E: Unable to locate package"; exit 100; fi
does=; for p; do
  case "$p" in install|remove) does=$p; continue ;; esac
  case "$does" in install) echo 2.0 > "$BOX/pkg-$p" ;; remove) rm -f "$BOX/pkg-$p" ;; esac
done`,
	"systemctl": `for u; do :; done; s=$BOX/svc-$u
case "$1" in
show) if [ ! -e "$s" ]; then echo LoadState=not-found; exit 0; fi
  echo LoadState=loaded; echo "ActiveState=$(/bin/cat "$s")"; echo CanReload=yes
  if [ -e "$s-boot" ]; then echo UnitFileState=enabled; else echo UnitFileState=disabled; fi; exit 0 ;;
esac
echo "$2 $u" >> "$BOX/did"
case "$2" in
start|restart) if [ -e "$BOX/svc-fails" ]; then echo failed > "$s"; exit 1; fi; echo active > "$s" ;;
stop) echo inactive > "$s" ;;
enable) : > "$s-boot" ;;
disable) rm -f "$s-boot" ;;
esac`,
	"sleep": `if [ "$1" = 1 ]; then exec /bin/sleep 0.01; fi; exec /bin/sleep "$@"`,
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	home := testutil.CanonicalTempDir(t)
	testutil.SetHome(t, home)
	configDir := filepath.Join(home, "fleet")
	if _, err := core.Initialize(core.InitOptions{ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly}); err != nil {
		t.Fatal(err)
	}
	app, err := core.Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	app.Notifier = nil
	f := &fixture{t: t, app: app, box: filepath.Join(home, "box"), dir: filepath.Join(home, "books"), down: map[string]bool{}}
	bin := filepath.Join(home, "bin")
	for _, dir := range []string{f.box, bin, filepath.Join(f.dir, "files")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range programs {
		f.program(name, script)
	}
	t.Setenv("BOX", f.box)
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	f.put("boot", "boot-0")
	app.NetworkDialContext = func(_ context.Context, _, address string) (net.Conn, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down[address] {
			return nil, errors.New("dial tcp " + address + ": connect: connection refused")
		}
		client, server := testutil.NewBufferedConnPair("127.0.0.1:40000", address)
		f.conns = append(f.conns, client)
		srv := agent.Server{Mode: transport.ModeDirect, HostKeyPath: filepath.Join(home, "host-key"), AuthorizedKeysPath: filepath.Join(configDir, "keys", "id_ed25519.pub"), WithheldCapabilities: f.old}
		go func() { _ = srv.ServeConn(server) }()
		return client, nil
	}
	tags := core.NewTagStore(configDir)
	for i, name := range []string{"db-01", "web-01", "web-02", "web-03", "web-04", "web-05"} {
		record := core.ServerRecord{Name: name, Address: fmt.Sprintf("10.0.0.%d", i), Mode: transport.ModeDirect, Port: 2222, User: "cenvero-agent"}
		if err := app.AddServer(record); err != nil {
			t.Fatal(err)
		}
		if record, err = app.GetServer(name); err != nil {
			t.Fatal(err)
		}
		record.Observed = core.ServerObservation{OS: "linux", Reachable: true}
		if err := app.SaveServer(record); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(name, "web") {
			if err := tags.SetTags(name, map[string]string{"role": "web", "zone": name[4:]}); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.engine = New(app, runs.SourceCLI)
	f.engine.times = serverwork.Times{Poll: 10 * time.Millisecond, MaxPoll: 50 * time.Millisecond, Silence: time.Minute, RestartPoll: 10 * time.Millisecond, RestartLimit: 20 * time.Second, Answer: 10 * time.Second}
	t.Cleanup(f.engine.Close)
	return f
}

func (f *fixture) program(name, script string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(filepath.Dir(f.box), "bin", name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil { // #nosec G306 -- a program
		f.t.Fatal(err)
	}
}

// put writes a file of the box, or removes it when the text is "".
func (f *fixture) put(name, text string) {
	f.t.Helper()
	path := filepath.Join(f.box, name)
	if text == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			f.t.Fatal(err)
		}
		return
	}
	if err := os.WriteFile(path, []byte(text+"\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// got reads a file of the box; "" is one that is not there.
func (f *fixture) got(name string) string {
	data, _ := os.ReadFile(filepath.Join(f.box, name))
	return strings.TrimSuffix(string(data), "\n")
}

func (f *fixture) lines(name string) []string { return strings.Fields(f.got(name)) }

func (f *fixture) write(name, text string) string {
	f.t.Helper()
	path := filepath.Join(f.dir, filepath.FromSlash(name))
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return path
}

// plan writes a playbook and plans its run. text has the steps, or more when it
// begins with something else.
func (f *fixture) plan(text string, req Request) *Plan {
	f.t.Helper()
	p, err := f.tryPlan(text, req)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *fixture) tryPlan(text string, req Request) (*Plan, error) {
	f.t.Helper()
	if strings.HasPrefix(text, "- ") {
		text = "steps:\n" + text
	}
	req.Playbook = f.write("book.yaml", "name: Book\n"+text)
	if len(req.Servers) == 0 && req.Group == "" && !req.All {
		req.Servers = []string{"web-01"}
	}
	return f.engine.Plan(req)
}

func (f *fixture) start(p *Plan, each func(runs.Event)) *runs.ActiveRun {
	f.t.Helper()
	active, err := f.engine.Start(context.Background(), p, each)
	if err != nil {
		f.t.Fatal(err)
	}
	return active
}

// run runs a playbook and requires the state it ends in.
func (f *fixture) run(text string, req Request, state string) runs.Detail {
	f.t.Helper()
	return f.wait(f.start(f.plan(text, req), nil), state)
}

// runQuiet is run for playbooks that restart a server. A restart is refused while
// anything is being installed on the machine, and that can be a stand-in of another
// test that runs at the same time. Then it is tried again.
func (f *fixture) runQuiet(text string, req Request, state string) runs.Detail {
	f.t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		active := f.start(f.plan(text, req), nil)
		d, err := f.engine.Detail(active.Wait().ID)
		if err != nil {
			f.t.Fatal(err)
		}
		if !strings.Contains(table(d), "Something is being installed there right now") || time.Now().After(deadline) {
			return f.wait(active, state)
		}
	}
}

func (f *fixture) wait(active *runs.ActiveRun, state string) runs.Detail {
	f.t.Helper()
	run := active.Wait()
	d, err := f.engine.Detail(run.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	if d.State != state {
		f.t.Fatalf("the run is %s (%s), not %s\n%s", d.State, d.Error, state, table(d))
	}
	if !slices.Equal(d.Recap, run.Recap) {
		f.t.Errorf("the recap of the run %+v is not that of its results %+v", run.Recap, d.Recap)
	}
	return d
}

func table(d runs.Detail) string {
	var b strings.Builder
	for _, play := range d.Plays {
		for _, task := range play.Tasks {
			fmt.Fprintf(&b, "%d %s\n", task.ID, task.Name)
			for _, r := range task.Results {
				fmt.Fprintf(&b, "   %s %s %q", r.Server, r.Status, r.Message)
				if r.Undo != nil {
					fmt.Fprintf(&b, " undo %s %q", r.Undo.Status, r.Undo.Message)
				}
				if r.Stdout+r.Stderr != "" {
					fmt.Fprintf(&b, " [%s|%s]", r.Stdout, r.Stderr)
				}
				b.WriteString("\n")
			}
		}
	}
	return b.String()
}

func result(t *testing.T, d runs.Detail, server string, step int) runs.Result {
	t.Helper()
	for _, r := range d.Plays[0].Tasks[step-1].Results {
		if r.Server == server {
			return r
		}
	}
	t.Fatalf("no result of step %d on %s\n%s", step, server, table(d))
	return runs.Result{}
}

// expect compares "status message" of the steps of a server.
func expect(t *testing.T, d runs.Detail, server string, want ...string) {
	t.Helper()
	for i, w := range want {
		r := result(t, d, server, i+1)
		got := r.Status + " " + r.Message
		if r.Undo != nil {
			got += " / " + r.Undo.Status + " " + r.Undo.Message
		}
		if got != w {
			t.Errorf("step %d on %s: %q; want %q (%s)", i+1, server, got, w, r.Stderr)
		}
	}
}

// gone waits until the process whose number is in a file of the box is no more.
func (f *fixture) gone(name string) {
	f.t.Helper()
	pid := f.got(name)
	for end := time.Now().Add(20 * time.Second); exec.Command("/bin/kill", "-0", pid).Run() == nil; time.Sleep(20 * time.Millisecond) { // #nosec G204 -- a number of this test
		if time.Now().After(end) {
			f.t.Fatalf("%s still runs", pid)
		}
	}
}

// await waits for a file of the box.
func (f *fixture) await(name string) {
	f.t.Helper()
	for end := time.Now().Add(30 * time.Second); f.got(name) == ""; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			f.t.Fatalf("%s never came", name)
		}
	}
}

// asks waits until a run asks.
func (f *fixture) asks(active *runs.ActiveRun) *runs.Question {
	f.t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		run, err := f.engine.Get(active.ID)
		if err != nil {
			f.t.Fatal(err)
		}
		if run.State == runs.StateAsking {
			return run.Question
		}
		if time.Now().After(end) || runs.Finished(run.State) {
			f.t.Fatalf("it never asked: %+v", run)
		}
	}
}

func (f *fixture) forgetCapabilities(name string) {
	f.t.Helper()
	record, err := f.app.GetServer(name)
	if err != nil {
		f.t.Fatal(err)
	}
	record.Capabilities = nil
	if err := f.app.SaveServer(record); err != nil {
		f.t.Fatal(err)
	}
}

// cut breaks all connections.
func (f *fixture) cut() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns {
		_ = c.Close()
	}
	f.conns = nil
}

// waitForJobs waits for the background jobs of the servers.
func (f *fixture) waitForJobs() {
	f.t.Helper()
	jobs, err := f.app.Jobs().List()
	if err != nil {
		f.t.Fatal(err)
	}
	w := serverwork.Worker{Ctx: context.Background(), App: f.app, Times: f.engine.times}
	for _, job := range jobs {
		if _, err := f.app.Jobs().Wait(w.Exec(), job.ID, time.Minute, 10*time.Millisecond, nil); err != nil {
			f.t.Fatal(err)
		}
	}
}

// slowUpdates makes two updates ready, which are installed once there is a
// file go.
func (f *fixture) slowUpdates() {
	f.program("uname", "echo none")
	f.program("apt-get", `case " $* " in
*" update "*) echo "Reading package lists..." ;;
*" -s "*) if [ -e "$BOX/installed" ]; then echo "0 upgraded, 0 newly installed, 0 to remove and 0 not upgraded."; exit 0; fi
  echo "Inst openssl [1] (2 Debian-Security:13/stable-security [amd64])"
  echo "Inst zstd [1] (2 Debian:13.8/stable [amd64])" ;;
*" upgrade "*) echo x >> "$BOX/begun"; while [ ! -e "$BOX/go" ]; do /bin/sleep 0.05; done; echo "Setting up openssl"; echo x > "$BOX/installed" ;;
esac`)
}
