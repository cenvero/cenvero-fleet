// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/tasks"
)

type taskAnswer struct {
	State   string `json:"state"`
	Results []struct {
		Server  string          `json:"server"`
		State   string          `json:"state"`
		Summary string          `json:"summary"`
		Value   json.RawMessage `json:"value"`
		Details string          `json:"details"`
	} `json:"results"`
}

func startAppTask(t *testing.T, socket, body string) string {
	t.Helper()
	code, data := appRequest(t, socket, "POST", "/api/app/tasks/run", body)
	var started struct{ ID string }
	if err := json.Unmarshal([]byte(data), &started); err != nil || code != http.StatusOK || started.ID == "" {
		t.Fatalf("task: %d %s", code, data)
	}
	return started.ID
}

// awaitAppTask asks for a run until done is satisfied with it.
func awaitAppTask(t *testing.T, socket, id string, done func(taskAnswer) bool) taskAnswer {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(50 * time.Millisecond) {
		code, data := appRequest(t, socket, "GET", "/api/app/tasks/run?id="+id, "")
		var got taskAnswer
		if err := json.Unmarshal([]byte(data), &got); err != nil || code != http.StatusOK {
			t.Fatalf("task: %d %s", code, data)
		}
		if done(got) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("the task did not get there: %s", data)
		}
	}
}

func taskEnded(a taskAnswer) bool { return a.State != "running" }

// TestAppTasks installs updates and restarts a server through real processes:
// the daemon, `fleet exec`, `fleet job run` and an agent, with stand-ins for the
// programs of the system. The daemon is stopped in the middle of the
// installation.
func TestAppTasks(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the stand-ins are those of a Linux server")
	}
	box := t.TempDir()
	for name, script := range map[string]string{
		"id":          "echo 0",
		"dpkg-query":  "exit 0",
		"dpkg":        "exit 0",
		"systemd-run": "exit 1", // never the test machine's own
		"shutdown":    `echo "$*" >"$BOX/went-down"`,
		"systemctl":   "exit 1",
		"reboot":      "exit 1",
		// The start of the system, which changes once shutdown was called.
		"cat": `case "$1" in /proc/sys/kernel/random/boot_id) if [ -e "$BOX/went-down" ]; then echo second; else echo first; fi ;; *) exec /bin/cat "$@" ;; esac`,
		"apt-get": `case " $* " in
*" update "*) echo "Reading package lists..." ;;
*" -s "*) if [ -e "$BOX/installed" ]; then echo "0 upgraded, 0 newly installed, 0 to remove and 0 not upgraded."; exit 0; fi
  echo "Inst openssl [1] (2 Debian-Security:13/stable-security [amd64])" ;;
*" upgrade "*) echo x >>"$BOX/begun"; while [ ! -e "$BOX/go" ]; do sleep 0.1; done; echo "Setting up openssl (2) ..."; : >"$BOX/installed" ;;
esac`,
	} {
		if err := os.WriteFile(filepath.Join(box, name), []byte("#!/bin/sh\nBOX="+box+"\n"+script+"\n"), 0o700); err != nil { // #nosec G306 -- a program
			t.Fatal(err)
		}
	}
	makeFile := func(name string) { _ = os.WriteFile(filepath.Join(box, name), nil, 0o600) }
	t.Setenv("PATH", box+":"+os.Getenv("PATH"))
	t.Setenv("FLEET_NO_HELPER", "1")
	dir := appTestFleet(t)
	startAppDaemons(t, dir)
	t.Cleanup(func() {
		makeFile("go")
		jobs, _ := core.NewJobStore(dir).List()
		for _, job := range jobs {
			_ = os.Remove(job.Logfile)
		}
	})
	socket := connectOnFreePorts(t, dir).Socket

	check := awaitAppTask(t, socket, startAppTask(t, socket, `{"task":"check-updates","servers":["web"]}`), taskEnded)
	if r := check.Results[0]; r.State != "done" || r.Summary != "1 update, 1 for security" || string(r.Value) != `{"count":1,"security":1,"restart_needed":false,"names":["openssl"],"packages":[{"name":"openssl","version":"2"}]}` {
		t.Fatalf("looking for updates: %+v", r)
	}

	const install = `{"task":"install-updates","servers":["web"],"confirm":true}`
	id := startAppTask(t, socket, install)
	awaitAppTask(t, socket, id, func(a taskAnswer) bool { return a.Results[0].Summary == "Installing 1 update" })
	if r := runExecFleet(t, dir, "stop"); r.err != nil {
		t.Fatalf("stop: %v\n%s", r.err, r.combined)
	}
	again, err := runAppCommand[appConnection](t, dir, "connect", "--json")
	if err != nil {
		t.Fatalf("connect again: %+v, %v", again, err)
	}
	socket = again.Socket
	if got := awaitAppTask(t, socket, id, func(taskAnswer) bool { return true }); got.State != "running" || got.Results[0].State != "running" {
		t.Fatalf("after the daemon was stopped: %+v", got)
	}
	twice := awaitAppTask(t, socket, startAppTask(t, socket, install), taskEnded)
	if r := twice.Results[0]; r.State != "refused" {
		t.Errorf("a second installation: %+v", r)
	}
	makeFile("go")
	got := awaitAppTask(t, socket, id, taskEnded)
	if r := got.Results[0]; r.State != "done" || r.Summary != "1 update installed" || !strings.Contains(r.Details, "Setting up openssl") {
		t.Errorf("the installation: %+v", r)
	}
	if begun, _ := os.ReadFile(filepath.Join(box, "begun")); string(begun) != "x\n" {
		t.Errorf("it was begun %d times", strings.Count(string(begun), "x"))
	}

	restart := awaitAppTask(t, socket, startAppTask(t, socket, `{"task":"restart","servers":["web","down"],"confirm":true}`), taskEnded)
	if r := restart.Results[0]; r.State != "done" || !strings.HasPrefix(r.Summary, "Back after ") {
		t.Errorf("the restart: %+v", r)
	}
	if r := restart.Results[1]; r.State != "failed" || r.Summary != "No answer" {
		t.Errorf("a server that is off: %+v", r)
	}
	if how, _ := os.ReadFile(filepath.Join(box, "went-down")); strings.TrimSpace(string(how)) != "-r now" {
		t.Errorf("shutdown %q", how)
	}

	// The audit log has the task and the script; the history only the task.
	app, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	entries, err := app.AuditEntries()
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{}
	for _, e := range entries {
		if label, _, ok := strings.Cut(e.Details, " "); ok && strings.HasPrefix(label, "task=") && strings.HasSuffix(e.Operator, " (app)") {
			labels[e.Action] += label
		}
	}
	if labels["exec.run"] != `task="check-updates"task="restart"` || !strings.HasPrefix(labels["job.run"], `task="install-updates"`) {
		t.Errorf("labels in the audit log: %v", labels)
	}
	_, history := appRequest(t, socket, "GET", "/api/app/history?server=web", "")
	for _, want := range []string{`"Looked for updates"`, `"Installed updates"`, `"Restarted the server"`} {
		if !strings.Contains(history, want) {
			t.Errorf("missing %s in the history: %s", want, history)
		}
	}
	if strings.Contains(history, "apt-get") || strings.Contains(history, "shutdown") {
		t.Errorf("the history shows a script: %s", history)
	}
	jobs, err := app.Jobs().List()
	if err != nil || len(jobs) != 1 || jobs[0].Task != tasks.InstallUpdates || jobs[0].Name != "Install updates" {
		t.Errorf("jobs: %+v, %v", jobs, err)
	}
}

// The name of a task in the audit log is not given by the one who runs a
// command: it says that the command is that task's, and unchanged.
func TestTaskLabelIsEarned(t *testing.T) {
	command, err := tasks.Command(tasks.Restart, "linux", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := taskLabel(command); got != `task="restart" ` {
		t.Errorf("label %q", got)
	}
	for _, other := range []string{"id", command + "id", "PATH=/tmp " + command, command + " (shell /tmp/sh)"} {
		if got := taskLabel(other); got != "" {
			t.Errorf("%.40q has the label %q", other, got)
		}
	}
}
