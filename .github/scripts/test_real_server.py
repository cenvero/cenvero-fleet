#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
"""Uses the app's interface against a real server: this machine.

For machines that are thrown away afterwards (.github/workflows/tasks.yml): it
puts the agent on them as root, restarts a service, changes the firewall and
installs updates. Run it as a user who may use sudo without a password:

    test_real_server.py FOLDER_WITH_FLEET_AND_FLEET_AGENT

With the key of a virtual machine it adds that one, on SSH port 2200, and
restarts it:

    test_real_server.py FOLDER_WITH_FLEET_AND_FLEET_AGENT KEY
"""
import http.client
import json
import os
import pathlib
import secrets
import socket
import subprocess
import sys
import tempfile
import threading
import time

if os.environ.get("GITHUB_ACTIONS") != "true":
    sys.exit("only on a machine that is thrown away")

BIN = pathlib.Path(sys.argv[1]).resolve()
HOME = pathlib.Path(tempfile.mkdtemp(prefix="fleet-real-"))
ENV = {**os.environ, "FLEET_CONFIG_DIR": str(HOME / "config"), "FLEET_NO_HELPER": "1"}
failures = 0


def check(what, good, detail=""):
    global failures
    failures += not good
    print(("ok   " if good else "BAD  ") + what + ("" if good else f": {detail}"), flush=True)
    return good


def sh(*args, stdin=None):
    done = subprocess.run(args, env=ENV, input=stdin, capture_output=True, text=True)
    return done.returncode, (done.stdout + done.stderr).strip()


def must(*args, stdin=None):
    code, text = sh(*args, stdin=stdin)
    if code:
        sys.exit(f"{' '.join(args[:4])}: {text}")
    return text


def fleet(*args):
    return sh(str(BIN / "fleet"), *args)


class API:
    def __init__(self):
        out = subprocess.run([str(BIN / "fleet"), "app", "connect", "--json"], env=ENV, capture_output=True, text=True)
        answer = json.loads(out.stdout)
        if answer["status"] != "ready":
            sys.exit(f"connect: {answer}")
        self.path = answer["socket"]

    def open(self, method, path, body=None):
        connection = http.client.HTTPConnection("fleet")
        connection.sock = socket.socket(socket.AF_UNIX)
        connection.sock.settimeout(900)
        connection.sock.connect(self.path)
        connection.request(method, path, json.dumps(body) if body is not None else None, {"Content-Type": "application/json"})
        return connection.getresponse()

    def ask(self, method, path, body=None):
        reply = self.open(method, path, body)
        text = reply.read()
        return reply.status, json.loads(text) if text else {}

    def stream(self, path):
        event = ""
        for raw in self.open("GET", path):
            line = raw.decode().rstrip("\n")
            if line.startswith("event: "):
                event = line[7:]
            elif line.startswith("data: ") and event:
                yield event, json.loads(line[6:])
                if event == "done":
                    return

    def task(self, task, params=None, each=None):
        """Does a task as the apps do: what needs a yes is asked for first."""
        body = {"task": task, "servers": ["real"], "params": params or {}}
        status, answer = self.ask("POST", "/api/app/tasks/run", body)
        if status == 409 and answer["error"]["code"] == "confirm-required":
            status, answer = self.ask("POST", "/api/app/tasks/run", {**body, "confirm": True})
        if status != 200:
            return {"state": "not started", "summary": str(answer), "value": None, "details": ""}
        result = {}
        for event, data in self.stream(f"/api/app/tasks/stream?id={answer['id']}"):
            if event == "result":
                result = data
                if each:
                    each(answer["id"], data)
        print(f"     {task} {params or ''}: {result['state']}, {result['summary']}", flush=True)
        return result

    def add(self, **server):
        status, answer = self.ask("POST", "/api/app/servers/add", server)
        if status != 200:
            return {}, {"ok": False, "error": answer["error"]}
        stages = {}
        for event, data in self.stream(f"/api/app/servers/add/stream?id={answer['id']}"):
            if event == "done":
                return stages, data
            stages[data["stage"]] = data
        return stages, {}


def names(api):
    return [s["name"] for s in api.ask("GET", "/api/overview")[1]["servers"]]


def adding_a_server(api, user, password, key):
    stages, end = api.add(name="wrong", address="127.0.0.1", port=22, user=user, password="not-" + password, sudo=True)
    check("a wrong password is said so", end.get("ok") is False and end["error"]["code"] == "sign-in-failed" and stages["connect"]["state"] == "failed", (stages, end))
    check("nothing is left of it", names(api) == [], names(api))
    stages, end = api.add(name="nobody", address="127.0.0.1", port=1, user=user, password=password)
    check("an address without a server is said so", end.get("ok") is False and end["error"]["code"] == "unreachable", (stages, end))
    # A build that is not a release takes the agent that lies beside it; a release
    # downloads its own and checks the signatures.
    done = {stage: "done" for stage in ("connect", "install", "start", "answer")}
    stages, end = api.add(name="first", address="127.0.0.1", port=22, user=user, password=password, sudo=True)
    check("a server is added with a password", end.get("ok") is True and {k: v["state"] for k, v in stages.items()} == done, (stages, end))
    code, text = fleet("server", "remove", "first")
    check("and removed, with its agent", code == 0 and names(api) == [] and sh("systemctl", "is-active", "cenvero-fleet-agent")[0] != 0, text)
    stages, end = api.add(name="real", address="127.0.0.1", port=22, user="root", key=str(key))
    check("another is added with a key", end.get("ok") is True and {k: v["state"] for k, v in stages.items()} == done and names(api) == ["real"], (stages, end))
    logs = "".join(p.read_text(errors="replace") for p in (HOME / "config").rglob("*") if p.is_file() and p.stat().st_size < 50 << 20)
    check("the password is written down nowhere", password not in logs)


def services_and_ports(api):
    before = must("systemctl", "show", "-p", "MainPID", "cron.service")
    r = api.task("service", {"unit": "cron.service", "action": "restart"})
    check("a service is restarted", r["state"] == "done" and must("systemctl", "show", "-p", "MainPID", "cron.service") != before, r)
    r = api.task("service", {"unit": "surely-not-there.service", "action": "restart"})
    check("a service that is not there is said so", r["state"] == "failed" and "surely-not-there" in r["summary"], r)

    for rule in ("22/tcp", "2222/tcp"):
        must("sudo", "ufw", "allow", rule)
    must("sudo", "ufw", "--force", "enable")
    try:
        r = api.task("open-port", {"port": "8443"})
        check("a port is opened", r["state"] == "done" and "8443/tcp" in must("sudo", "ufw", "status"), r)
        r = api.task("close-port", {"port": "8443"})
        check("and closed again", r["state"] == "done" and "8443" not in must("sudo", "ufw", "status"), r)
        r = api.task("close-port", {"port": "2222"})
        check("the agent's port stays open", r["state"] == "refused" and "2222" in must("sudo", "ufw", "status"), r)
    finally:
        must("sudo", "ufw", "disable")


def updates(api):
    found = api.task("check-updates")
    if not check("updates are found", found["state"] == "done" and found["value"]["count"] > 0, found):
        return
    # The daemon is stopped in the middle; the server goes on.
    begun = threading.Event()
    seen = {}

    def each(run, result):
        seen["run"] = run
        if result["state"] == "running" and result["summary"].startswith("Installing "):
            begun.set()

    def follow():
        try:
            api.task("install-updates", each=each)
        except (OSError, http.client.HTTPException, KeyError) as error:
            seen["broke"] = repr(error)

    follower = threading.Thread(target=follow, daemon=True)
    follower.start()
    if not check("the installation begins", begun.wait(240), seen):
        return
    r = api.task("restart")
    check("no restart meanwhile", r["state"] == "refused", r)
    r = api.task("install-updates")
    check("and no second installation", r["state"] == "refused", r)
    code, text = fleet("stop")
    check("the daemon stops", code == 0, text)
    follower.join(30)
    time.sleep(5)
    api = API()
    status, run = api.ask("GET", f"/api/app/tasks/run?id={seen['run']}")
    check("the next daemon knows the run", status == 200 and run["results"][0]["state"] in ("running", "done"), run)
    last = {}
    for event, data in api.stream(f"/api/app/tasks/stream?id={seen['run']}"):
        if event == "result":
            last = data
    check("it ends well without the daemon that began it", last.get("state") == "done" and last["value"]["count"] > 0, {k: str(v)[-1500:] for k, v in last.items()})
    print(f"     {last.get('summary')}", flush=True)
    check("dpkg is in order", sh("sudo", "dpkg", "--audit") == (0, ""), sh("sudo", "dpkg", "--audit"))
    left = api.task("check-updates")
    check("fewer updates are left", left["state"] == "done" and left["value"]["count"] < found["value"]["count"], left)


def restarting(key):
    """A machine of its own, so that it can really be restarted."""
    code, text = fleet("app", "setup", "--json")
    check("first setup", code == 0, text)
    api = API()
    for _ in range(40): # it may still be starting
        stages, end = api.add(name="real", address="127.0.0.1", port=2200, user="root", key=key)
        if end.get("ok") or end["error"]["code"] not in ("unreachable", "sign-in-failed"):
            break
        time.sleep(5)
    if not check("the machine is added", end.get("ok") is True, (stages, end)):
        return
    ssh = ["ssh", "-i", key, "-p", "2200", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR", "root@127.0.0.1"]
    boot = must(*ssh, "cat /proc/sys/kernel/random/boot_id")
    said = []
    r = api.task("restart", each=lambda _, result: said.append(result["summary"]))
    check("it is restarted, and that is only said when it is back", r["state"] == "done" and r["summary"].startswith("Back after ") and "Restarting" in said, (r, said))
    check("it really was", must(*ssh, "cat /proc/sys/kernel/random/boot_id") != boot)
    r = api.task("compare", {"what": "system"})
    check("the agent came back with it", r["state"] == "done" and r["value"]["text"].startswith("Debian "), r)
    r = api.task("install-updates")
    check("updates can be installed there", r["state"] == "done", r)
    if (r["value"] or {}).get("restart_needed"):
        r = api.task("restart")
        check("and the restart they need", r["state"] == "done", r)
        left = api.task("check-updates")
        check("nothing is left then", left["state"] == "done" and left["value"] == {"count": 0, "security": 0, "restart_needed": False, "names": []}, left)
    # It is off now: the button says so in the end, and the server can be forgotten.
    subprocess.run(ssh + ["poweroff"], capture_output=True)
    time.sleep(8)
    r = api.task("compare", {"what": "system"})
    check("a machine that is off does not answer", r["state"] == "failed" and r["summary"] == "No answer", r)


def main():
    if len(sys.argv) > 2:
        return restarting(sys.argv[2])
    user, password = os.environ["USER"], secrets.token_urlsafe(18)
    must("sudo", "chpasswd", stdin=f"{user}:{password}\n")
    must("sudo", "tee", "/etc/ssh/sshd_config.d/00-fleet-test.conf", stdin="PasswordAuthentication yes\nPermitRootLogin prohibit-password\n")
    must("sudo", "systemctl", "restart", "ssh")
    key = HOME / "key"
    must("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", str(key))
    public = key.with_suffix(".pub").read_text()
    must("sudo", "tee", "-a", "/root/.ssh/authorized_keys", stdin=public)
    (pathlib.Path.home() / ".ssh").mkdir(mode=0o700, exist_ok=True)
    with open(pathlib.Path.home() / ".ssh" / "authorized_keys", "a") as keys:
        keys.write(public)
    os.chmod(pathlib.Path.home() / ".ssh" / "authorized_keys", 0o600)

    code, text = fleet("app", "setup", "--json")
    check("first setup", code == 0 and json.loads(text)["status"] == "initialized", text)
    api = API()
    hello = api.ask("GET", "/api/app/hello")[1]
    check("the daemon offers tasks", "tasks" in hello["features"], hello)
    adding_a_server(api, user, password, key)

    if "real" not in names(api):
        return
    r = api.task("compare", {"what": "system"})
    check("the system has a name", r["state"] == "done" and r["value"]["text"].startswith("Ubuntu "), r)
    services_and_ports(api)
    updates(api)
    history = [f"{e['title']} {e['detail']}" for e in API().ask("GET", "/api/app/history?hours=1")[1]["events"]]
    check("the history speaks of it in plain words", any("nstalled updates" in e for e in history) and not any("fleet:" in e or "apt-get" in e for e in history), history)


try:
    main()
finally:
    fleet("stop")
print("all good" if not failures else f"{failures} problems")
sys.exit(1 if failures else 0)
