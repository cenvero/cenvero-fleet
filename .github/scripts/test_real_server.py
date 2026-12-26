#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
"""Uses the app's interface against a real server: this machine.

For machines that are thrown away afterwards (.github/workflows/tasks.yml): it
puts the agent on them as root, restarts a service, changes the firewall and
installs updates. Run it as a user who may use sudo without a password:

    test_real_server.py FOLDER_WITH_FLEET_AND_FLEET_AGENT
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
    # This version is not released, so its agent cannot be downloaded; that must
    # be what fails, after the sign-in.
    for how, secret in {"a password": {"password": password}, "a key": {"key": str(key)}}.items():
        stages, end = api.add(name="new", address="127.0.0.1", port=22, user=user, sudo=True, **secret)
        check(f"signing in with {how} works", stages.get("connect", {}).get("state") == "done", (stages, end))
        check("the missing download is said so", end.get("ok") is False and end["error"]["code"] == "download-failed" and "new" not in names(api), (stages, end, names(api)))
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


def main():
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

    code, text = fleet("server", "add", "real", "127.0.0.1", "--mode", "direct", "--no-agent")
    check("a server on the list", code == 0, text)
    code, text = fleet("server", "bootstrap", "real", "--login-user", "root", "--login-port", "22", "--login-key", str(key), "--agent-binary", str(BIN / "fleet-agent"))
    if not check("the agent runs as a service of root", code == 0, text[-1500:]):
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
