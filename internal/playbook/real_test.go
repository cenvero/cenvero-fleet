// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package playbook

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/agent"
	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/runs"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

// TestOnThisSystem runs playbooks for real on the machine it runs on. With
// FLEET_REAL_TASKS=install it also installs packages, makes an account and
// stops a service, which is for machines that are thrown away afterwards; see
// .github/workflows/tasks.yml.
func TestOnThisSystem(t *testing.T) {
	mode := os.Getenv("FLEET_REAL_TASKS")
	if mode == "" {
		t.Skip("only on machines that are thrown away")
	}
	r := newReal(t)
	r.anywhere()
	if mode != "install" {
		if runtime.GOOS != "windows" && r.asksForPages() {
			r.newVersion()
		}
		return
	}
	switch runtime.GOOS {
	case "linux":
		r.packages()
		r.starters()
	case "windows":
		r.windowsService()
	}
}

// real is a controller whose only server is this machine.
type real struct {
	*testing.T
	engine *Engine
	dir    string
}

func newReal(t *testing.T) *real {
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
	srv := agent.Server{Mode: transport.ModeDirect, HostKeyPath: filepath.Join(home, "host-key"), AuthorizedKeysPath: filepath.Join(configDir, "keys", "id_ed25519.pub")}
	app.NetworkDialContext = func(_ context.Context, _, address string) (net.Conn, error) {
		client, server := testutil.NewBufferedConnPair("127.0.0.1:40000", address)
		go func() { _ = srv.ServeConn(server) }()
		return client, nil
	}
	// Its system is not on record, so it is asked.
	if err := app.AddServer(core.ServerRecord{Name: "here", Address: "127.0.0.1", Port: 2222, Mode: transport.ModeDirect, User: "cenvero-agent"}); err != nil {
		t.Fatal(err)
	}
	engine := New(app, runs.SourceCLI)
	t.Cleanup(engine.Close)
	return &real{T: t, engine: engine, dir: t.TempDir()}
}

func (r *real) run(file string, state string, inputs map[string]string, trial bool) runs.Detail {
	r.Helper()
	plan, err := r.engine.Plan(Request{Playbook: file, Servers: []string{"here"}, Inputs: inputs, Check: trial, Yes: true})
	if err != nil {
		r.Fatal(err)
	}
	active, err := r.engine.Start(context.Background(), plan, nil)
	if err != nil {
		r.Fatal(err)
	}
	d, err := r.engine.Detail(active.Wait().ID)
	if err != nil {
		r.Fatal(err)
	}
	r.Logf("%s (trial %v): %s, %+v", d.Title, trial, d.State, d.Recap[0])
	for _, task := range d.Plays[0].Tasks {
		for _, res := range task.Results {
			line := fmt.Sprintf("  %s: %s, %s", task.Name, res.Status, res.Message)
			if res.Undo != nil {
				line += fmt.Sprintf(" / %s, %s", res.Undo.Status, res.Undo.Message)
			}
			r.Log(line)
			if res.Status == runs.StatusFailed || d.State != state {
				r.Logf("    %s\n%s", res.Stdout, res.Stderr)
			}
		}
	}
	if d.State != state {
		r.Fatalf("the run is %s, not %s", d.State, state)
	}
	return d
}

// cycle tries a playbook, runs it with a failure at its end so that it is
// undone, runs it for good, and once more, when nothing is left to do.
func (r *real) cycle(name, text string, inputs map[string]string) runs.Detail {
	r.Helper()
	write := func(name, text string) string {
		path := filepath.Join(r.dir, name+".yaml")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			r.Fatal(err)
		}
		return path
	}
	file := write(name, text)
	r.run(file, runs.StateSucceeded, inputs, true)
	failing := write(name+"-failing", text+"  - name: Fails on purpose\n    apply: exit 1\non_fail: rollback\n") // the steps are last in all of them
	for _, task := range r.run(failing, runs.StateFailed, inputs, false).Plays[0].Tasks {
		// What cleans up says that it cannot be undone.
		if res := task.Results[0]; res.Status == runs.StatusChanged && (res.Undo == nil || res.Undo.Status != runs.Undone && name != "free-space") {
			r.Errorf("%s: %s was not undone: %+v", name, task.Name, res.Undo)
		}
	}
	first := r.run(file, runs.StateSucceeded, inputs, false)
	if second := r.run(file, runs.StateSucceeded, inputs, false); second.Recap[0].Changed != 0 {
		r.Errorf("%s: a second time it changed something: %+v", name, second.Recap[0])
	}
	return first
}

func starterText(id string) string {
	for _, s := range Starters() {
		if s.ID == id {
			return strings.Replace(string(s.Text), "on_fail: rollback\n", "", 1)
		}
	}
	return ""
}

// anywhere is what works on every system, without an administrator.
func (r *real) anywhere() {
	web := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer web.Close()
	port := web.Listener.Addr().(*net.TCPAddr).Port
	target, done := filepath.Join(r.dir, "it's a file"), filepath.Join(r.dir, "done")
	echo := `printf '%s' "$word" > "$done"`
	check, undo := `test -e "$done"`, `rm "$done"`
	if runtime.GOOS == "windows" {
		echo, check, undo = `powershell -NoProfile -Command "[IO.File]::WriteAllText($env:done,$env:word)"`, `if exist "%done%" (exit 0) else (exit 1)`, `del "%done%"`
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	text := `name: Anywhere
inputs: {word: {}, done: {}, to: {}}
steps:
  - name: File
    file: {to: "{{to}}", text: "The word is {{word}}.\n", values: true}
  - name: Command
    check: ` + quote(check) + `
    apply: ` + quote(echo) + `
    rollback: ` + quote(undo) + `
  - name: Port
    wait: {port: ` + fmt.Sprint(port) + `}
  - name: Command that waits
    wait: {command: ` + quote(check) + `}
`
	if r.asksForPages() {
		text += "  - name: Page\n    wait: {url: '" + web.URL + "/', status: 200}\n"
	}
	word := `a "b" & c | $x`
	r.cycle("anywhere", text, map[string]string{"word": word, "done": done, "to": target})
	if data, err := os.ReadFile(target); err != nil || string(data) != "The word is "+word+".\n" {
		r.Errorf("%q, %v", data, err)
	}
	if data, err := os.ReadFile(done); err != nil || string(data) != word {
		r.Errorf("%q, %v", data, err)
	}
	if runtime.GOOS != "windows" {
		return
	}
	// cmd.exe would take a part of this for a command.
	file := filepath.Join(r.dir, "danger.yaml")
	if err := os.WriteFile(file, []byte("name: Danger\ninputs: {word: {}}\nsteps:\n  - name: one\n    apply: echo %WORD%\n"), 0o600); err != nil {
		r.Fatal(err)
	}
	r.run(file, runs.StateFailed, map[string]string{"word": "a & calc"}, false)
	r.run(file, runs.StateSucceeded, map[string]string{"word": "a b"}, false)
}

func (r *real) asksForPages() bool {
	if runtime.GOOS == "windows" {
		return true
	}
	for _, program := range []string{"curl", "wget"} {
		if _, err := exec.LookPath(program); err == nil {
			return true
		}
	}
	return false
}

func (r *real) packages() {
	file := filepath.Join(r.dir, "none.yaml")
	if err := os.WriteFile(file, []byte("name: None\nsteps:\n  - name: one\n    package: {name: surely-no-such-package}\n"), 0o600); err != nil {
		r.Fatal(err)
	}
	if res := r.run(file, runs.StateFailed, nil, false).Plays[0].Tasks[0].Results[0]; res.Message != "There is no package of this name" {
		r.Errorf("a package that is not there: %q\n%s", res.Message, res.Stdout)
	}
	r.cycle("package", "name: Package\nsteps:\n  - name: jq\n    package: {name: jq}\n", nil)
	if out, err := exec.Command("jq", "--version").CombinedOutput(); err != nil {
		r.Errorf("jq: %v, %s", err, out)
	}
	for _, state := range []string{"latest", "removed", "removed"} {
		if err := os.WriteFile(file, []byte("name: Package\nsteps:\n  - name: jq\n    package: {name: jq, state: "+state+"}\n"), 0o600); err != nil {
			r.Fatal(err)
		}
		r.run(file, runs.StateSucceeded, nil, true)
		r.run(file, runs.StateSucceeded, nil, false)
	}
	if _, err := exec.LookPath("jq"); err == nil {
		r.Error("jq is still there")
	}
}

// starters runs those that work without systemd.
func (r *real) starters() {
	r.cycle("free-space", starterText("free-space"), nil)

	// Small systems lack what makes accounts, and what downloads.
	missing := map[string][]string{"useradd": {"shadow-utils", "shadow", "passwd"}, "su": {"util-linux", "util-linux-su"}, "getent": {"glibc-common", "musl-utils"}, "tar": {"tar"}, "gzip": {"gzip"}, "curl": {"curl"}}
	for program, names := range missing {
		for _, name := range names {
			_, err := exec.LookPath(program)
			if _, alpine := exec.LookPath("adduser"); err == nil || program == "useradd" && alpine == nil {
				break
			}
			plan := filepath.Join(r.dir, "need.yaml")
			if err := os.WriteFile(plan, []byte("name: Need\nsteps:\n  - name: "+name+"\n    package: {name: "+name+"}\n    ignore_failure: true\n"), 0o600); err != nil {
				r.Fatal(err)
			}
			r.run(plan, runs.StateSucceeded, nil, false)
		}
	}
	key := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEXAMPLE someone's \"key\""
	r.cycle("add-person", starterText("add-person"), map[string]string{"person": "ada", "key": key})
	if data, err := os.ReadFile("/home/ada/.ssh/authorized_keys"); err != nil || string(data) != key+"\n" {
		r.Errorf("%q, %v", data, err)
	}
	r.newVersion()
}

// newVersion runs the starter of that name, without a service.
func (r *real) newVersion() {
	for _, program := range []string{"tar", "gzip"} {
		if _, err := exec.LookPath(program); err != nil {
			r.Logf("no %s here, so no archive can be unpacked", program)
			return
		}
	}
	archives := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var buffer bytes.Buffer
		z := gzip.NewWriter(&buffer)
		a := tar.NewWriter(z)
		_ = a.WriteHeader(&tar.Header{Name: "VERSION", Mode: 0o644, Size: int64(len(req.URL.Path)), ModTime: time.Now()})
		_, _ = a.Write([]byte(req.URL.Path))
		_ = a.Close()
		_ = z.Close()
		_, _ = w.Write(buffer.Bytes())
	}))
	defer archives.Close()
	folder := filepath.Join(r.dir, "app")
	for _, version := range []string{"1.0", "2.0"} {
		r.cycle("new-version", starterText("new-version"), map[string]string{"version": version, "archive": archives.URL + "/" + version, "folder": folder})
		if data, err := os.ReadFile(filepath.Join(folder, "current", "VERSION")); err != nil || string(data) != "/"+version {
			r.Errorf("%q, %v", data, err)
		}
	}
}

func (r *real) windowsService() {
	status := func() string {
		out, err := exec.Command("powershell", "-NoProfile", "-Command", "$s=Get-Service Spooler; ''+$s.Status+' '+$s.StartType").CombinedOutput()
		if err != nil {
			r.Fatalf("%v\n%s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	before := status()
	r.cycle("service", "name: Service\nsteps:\n  - name: Spooler\n    service: {name: Spooler, state: stopped, at_boot: false}\n", nil)
	r.Logf("the service was %s and is %s", before, status())
	if !strings.HasPrefix(status(), "Stopped Manual") {
		r.Errorf("it is %s", status())
	}
	r.cycle("service", "name: Service\nsteps:\n  - name: Spooler\n    service: {name: Spooler, state: running, at_boot: true}\n", nil)
	if status() != "Running Automatic" {
		r.Errorf("it is %s", status())
	}
}
