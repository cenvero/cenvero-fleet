#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
"""Uses the app's interface against a real server: this machine.

For machines that are thrown away afterwards (.github/workflows/tasks.yml): it
puts the agent on them as root, restarts a service, changes the firewall, runs
playbooks (the starters, too), makes a user who means no good and installs
updates. Run it as a user who may use sudo without a password:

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

    def playbook(self, path, answer=True, during=None, **options):
        """Runs a playbook as the apps do and returns the run at its end."""
        body = {"playbook": path, "servers": ["real"], **options}
        status, run = self.ask("POST", "/api/app/playbooks/runs", body)
        if status == 409 and run["error"]["code"] == "confirm-required":
            status, run = self.ask("POST", "/api/app/playbooks/runs", {**body, "confirm": True})
        if status != 202:
            return {"state": "not started", "error": str(run), "recap": [{}], "plays": []}
        for event, data in self.stream(f"/api/app/playbooks/run/stream?id={run['id']}"):
            if event == "run" and data["run"]["state"] == "asking":
                self.ask("POST", "/api/app/playbooks/run/answer", {"id": run["id"], "yes": answer})
            if event == "result" and during:
                during(run["id"], data["result"])
        run = self.ask("GET", f"/api/app/playbooks/run?id={run['id']}")[1]
        print(f"     {run['title']}{' (trial)' if run['check'] else ''}: {run['state']}", flush=True)
        for task in run["plays"][0]["tasks"]:
            for r in task["results"]:
                undo = f"; {r['undo']['status']}: {r['undo']['message']}" if "undo" in r else ""
                print(f"       {task['name']}: {r['status']}, {r.get('message', '')}{undo}", flush=True)
                if r["status"] in ("failed", "unreachable"):
                    print("         " + (r.get("stdout", "") + r.get("stderr", ""))[-1500:].replace("\n", "\n         "), flush=True)
        return run

    def starter(self, starter, title, then_fails=False):
        """Makes a playbook from a starter, on request with a last step that fails."""
        view = self.ask("POST", "/api/app/playbooks/playbook/new", {"title": title, "from": starter})[1]
        if then_fails:
            view["steps"].append({"name": "Fails on purpose", "kind": "command", "fields": {"apply": "exit 1"}, "options": {}})
            view["on_fail"] = "rollback"
            view = self.ask("POST", "/api/app/playbooks/playbook", {"path": view["path"], "digest": view["digest"], "playbook": view})[1]
        return view["path"]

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
    # What Fleet hands to systemd is written for this: a service gets $ from $$.
    said = must("sudo", "systemd-run", "--quiet", "--collect", "--wait", "--pipe", "/bin/sh", "-c", 'a=1; echo "$${a}-$$a"')
    check("systemd makes one dollar of two", said == "1-1", said)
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


def twice(api, what, path, **options):
    """The second time, there is nothing left to do."""
    first = api.playbook(path, **options)
    check(f"{what}: it works", first["state"] == "succeeded", first.get("error"))
    second = api.playbook(path, **options)
    check(f"{what}: a second time nothing changes", second["state"] == "succeeded" and second["recap"][0].get("changed") == 0, second["recap"])


def undone(run):
    """Whether a run failed and everything it changed was taken back."""
    changed = [r for task in run["plays"][0]["tasks"] for r in task["results"] if r["status"] == "changed"] if run["plays"] else []
    return run["state"] == "failed" and changed and all(r.get("undo", {}).get("status") == "undone" for r in changed)


def root(*args):
    return sh("sudo", *args)


def playbooks(api):
    check("the daemon offers playbooks", "playbooks" in api.ask("GET", "/api/app/hello")[1]["features"])

    page = {"inputs": {"heading": "Ada & Co", "text": "Hello.", "port": "8081"}}
    before = root("systemctl", "is-active", "nginx")[1], root("systemctl", "is-enabled", "nginx")[1], root("md5sum", "/var/www/html/index.html")[1]
    trial = api.playbook(api.starter("web-server", "Try a page"), check=True, **page)
    check("web server: a trial changes nothing", trial["state"] == "succeeded" and root("test", "-e", "/etc/nginx/conf.d/fleet-page.conf")[0] != 0)
    run = api.playbook(api.starter("web-server", "Undo a page", then_fails=True), **page)
    after = root("systemctl", "is-active", "nginx")[1], root("systemctl", "is-enabled", "nginx")[1], root("md5sum", "/var/www/html/index.html")[1]
    check("web server: undone", undone(run) and after == before and root("test", "-e", "/etc/nginx/conf.d/fleet-page.conf")[0] != 0, (before, after))
    twice(api, "web server", api.starter("web-server", "A page"), **page)
    code, text = sh("curl", "-fsS", "http://127.0.0.1:8081/")
    check("web server: the page is there", code == 0 and "<h1>Ada & Co</h1>" in text, text)

    person = {"inputs": {"person": "ada", "key": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEXAMPLE someone's key", "admin": "yes"}}
    run = api.playbook(api.starter("add-person", "Undo a person", then_fails=True), **person)
    check("a person: undone", bool(undone(run)) and sh("id", "ada")[0] != 0 and root("test", "-e", "/etc/sudoers.d/fleet-ada")[0] != 0 and root("test", "-e", "/home/ada")[0] != 0)
    twice(api, "a person", api.starter("add-person", "Add Ada"), **person)
    there = [root("cat", "/home/ada/.ssh/authorized_keys")[1], root("stat", "-c", "%U %a", "/home/ada/.ssh/authorized_keys")[1], root("sudo", "-u", "ada", "sudo", "-n", "true")]
    check("a person: the key and the rights are there", there[:2] == [person["inputs"]["key"], "ada 600"] and there[2][0] == 0, there)
    run = api.playbook(api.starter("add-person", "Not a name"), inputs={**person["inputs"], "person": "x; touch /tmp/evil"})
    check("a person: a name that is none", run["state"] == "failed" and not os.path.exists("/tmp/evil"))

    must("sudo", "sh", "-c", "touch -d '40 days ago' /var/log/fleet-old.log.gz; touch /var/log/fleet-new.log.gz")
    twice(api, "free space", api.starter("free-space", "Free space"))
    check("free space: only what is old is gone", root("test", "-e", "/var/log/fleet-old.log.gz")[0] != 0 and root("test", "-e", "/var/log/fleet-new.log.gz")[0] == 0)

    web = HOME / "web"
    for version in ("1.0", "2.0", "3.0"):
        (web / version).mkdir(parents=True)
        (web / version / "VERSION").write_text(version + "\n")
        must("tar", "-czf", str(web / f"{version}.tar.gz"), "-C", str(web / version), "VERSION")
    server = subprocess.Popen([sys.executable, "-m", "http.server", "8090", "--bind", "127.0.0.1", "--directory", str(web)], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    must("sudo", "tee", "/etc/systemd/system/fleet-app.service", stdin="[Service]\nExecStart=/bin/sh -c 'cp /srv/app/current/VERSION /run/fleet-app; exec sleep infinity'\n")
    must("sudo", "systemctl", "daemon-reload")
    try:
        release = api.starter("new-version", "Release")

        def version(number):
            return {"inputs": {"version": number, "archive": f"http://127.0.0.1:8090/{number}.tar.gz", "service": "fleet-app"}}
        time.sleep(1)
        api.playbook(release, **version("1.0"))
        twice(api, "a new version", release, **version("2.0"))
        check("a new version: it runs", root("cat", "/run/fleet-app")[1] == "2.0")
        run = api.playbook(release, answer=False, **version("3.0"))
        check("a new version: no brings the former one back", run["state"] == "canceled" and root("cat", "/run/fleet-app")[1] == "2.0"
              and root("readlink", "/srv/app/current")[1] == "releases/2.0" and root("test", "-e", "/srv/app/releases/3.0")[0] != 0)
        run = api.playbook(release, **version("4.0"))
        check("a new version: one that is not there", run["state"] == "failed" and root("cat", "/run/fleet-app")[1] == "2.0")
    finally:
        server.terminate()

    own = api.ask("POST", "/api/app/playbooks/playbook/new", {"title": "Every kind"})[1]
    (HOME / "motd").write_text("Hello from {{server}}, version {{version}}\n")
    copied = api.ask("POST", "/api/app/playbooks/playbook/file", {"path": own["path"], "source": str(HOME / "motd")})[1]["from"]
    fleet_secret = secrets.token_urlsafe(20)
    subprocess.run([str(BIN / "fleet"), "secret", "set", "deploy-token", "--value-file", "-"], env=ENV, input=fleet_secret + "\n", text=True, check=True, capture_output=True)
    steps = [
        {"name": "Software", "kind": "package", "fields": {"name": ["{{tool}}"]}},
        {"name": "File", "kind": "file", "fields": {"to": "/etc/fleet-test", "from": copied, "values": True, "mode": "0640", "owner": "root", "group": "adm"}},
        {"name": "Secret", "kind": "command", "fields": {"check": "test -e /etc/fleet-token", "apply": 'umask 077; printf %s "$token" > /etc/fleet-token; echo "$token"', "rollback": "rm /etc/fleet-token"}},
        {"name": "Service", "kind": "service", "fields": {"name": "cron", "state": "restarted"}, "options": {"if_changed": ["File"]}},
        {"name": "Port", "kind": "wait", "fields": {"port": 22}},
        {"name": "Page", "kind": "wait", "fields": {"url": "http://127.0.0.1:8081/", "status": 200}},
        {"name": "Not here", "kind": "command", "fields": {"apply": "exit 1"}, "options": {"systems": ["windows"]}},
    ]
    document = {"title": "Every kind", "inputs": [{"name": "version", "label": "Version", "required": True}, {"name": "tool", "label": "Tool", "default": "cowsay"}, {"name": "token", "label": "Token", "secret": "deploy-token"}], "steps": steps}
    failing = {**document, "on_fail": "rollback", "steps": steps + [{"name": "Fails on purpose", "kind": "command", "fields": {"apply": "exit 1"}}]}
    saved = api.ask("POST", "/api/app/playbooks/playbook", {"path": own["path"], "digest": own["digest"], "playbook": failing})[1]
    must("sudo", "tee", "/etc/fleet-test", stdin="the former one\n")
    must("sudo", "chmod", "600", "/etc/fleet-test")
    run = api.playbook(own["path"], inputs={"version": "7"})
    check("every kind: undone", undone(run) and root("cat", "/etc/fleet-test")[1] == "the former one" and root("stat", "-c", "%U %G %a", "/etc/fleet-test")[1] == "root root 600"
          and root("test", "-e", "/etc/fleet-token")[0] != 0 and sh("dpkg", "-s", "cowsay")[0] != 0)
    api.ask("POST", "/api/app/playbooks/playbook", {"path": own["path"], "digest": saved["digest"], "playbook": document})
    twice(api, "every kind", own["path"], inputs={"version": "7"})
    check("every kind: the file is as it should be", root("cat", "/etc/fleet-test")[1] == "Hello from real, version 7" and root("stat", "-c", "%U %G %a", "/etc/fleet-test")[1] == "root adm 640")
    check("every kind: the secret arrived", root("cat", "/etc/fleet-token")[1] == fleet_secret)
    logs = "".join(p.read_text(errors="replace") for p in (HOME / "config").rglob("*") if p.is_file() and p.stat().st_size < 50 << 20)
    check("every kind: the secret is written down nowhere", fleet_secret not in logs)

    slow = api.ask("POST", "/api/app/playbooks/playbook/new", {"title": "Slow"})[1]
    slow = api.ask("POST", "/api/app/playbooks/playbook", {"path": slow["path"], "digest": slow["digest"], "text": "name: Slow\nsteps:\n  - name: sleep\n    apply: exec sleep 4242\n"})[1]

    def stop(run, result):
        if result["status"] == "running":
            time.sleep(2)
            api.ask("POST", "/api/app/playbooks/run/cancel", {"id": run})
    run = api.playbook(slow["path"], during=stop)
    check("a run that is stopped stops the command", run["state"] == "canceled" and sh("pgrep", "-f", "sleep 4242")[0] != 0)

    code, text = fleet("run", release, "real", "--set", "version=2.0", "--set", "archive=x", "--set", "service=fleet-app", "--yes")
    check("the command line runs them too", code == 0 and "Release [" not in text and "satisfied" in text, text)
    history = [f"{e['title']} {e['detail']}" for e in api.ask("GET", "/api/app/history?hours=1")[1]["events"] if e["kind"] == "playbook"]
    check("the history speaks of them in plain words", any(e.startswith("Ran the playbook A page") for e in history) and not any("$" in e or "apt-get" in e for e in history), history)


def beside_others(api):
    """Files in the folder of a user of the server who does what they can to be given another one."""
    must("sudo", "useradd", "--create-home", "--shell", "/bin/sh", "mallory")
    home, victim = "/home/mallory", "/etc/fleet-not-theirs"
    target = f"{home}/app.conf"

    def file(path, text, owner="root:root", mode="600"):
        must("sudo", "tee", path, stdin=text)
        must("sudo", "chown", owner, path)
        must("sudo", "chmod", mode, path)

    def state(path):
        return root("stat", "-c", "%F %U %G %a", path)[1], root("cat", path)[1]

    def mallory(script):
        return sh("sudo", "-u", "mallory", "sh", "-c", script)[1]

    file(victim, "not theirs\n")
    untouched = state(victim)

    book = api.ask("POST", "/api/app/playbooks/playbook/new", {"title": "A file of theirs"})[1]
    digest = book["digest"]

    def put(fields, more=""):
        nonlocal digest
        text = f'name: A file of theirs\non_fail: rollback\nsteps:\n  - name: conf\n    file: {{to: {target}, text: "theirs\\n", {fields}}}\n{more}'
        digest = api.ask("POST", "/api/app/playbooks/playbook", {"path": book["path"], "digest": digest, "text": text})[1]["digest"]
        return api.playbook(book["path"])

    run = put("owner: mallory, group: mallory, mode: '0640'")
    check("a file is given to its owner", run["state"] == "succeeded" and state(target) == ("regular file mallory mallory 640", "theirs"), state(target))
    run = put("owner: mallory, group: mallory, mode: '0640'")
    check("and that is found the second time", run["recap"][0].get("changed") == 0, run["recap"])
    file(target, "the former one\n", "mallory:mallory", "4755")
    run = put("owner: root", "  - {name: fails, apply: exit 1}\n")
    check("undone, it is the former owner's again", undone(run) and state(target) == ("regular file mallory mallory 4755", "the former one"), state(target))
    put("owner: root")
    check("another owner gets no set-uid bit along", state(target) == ("regular file root mallory 755", "theirs"), state(target))
    run = put("owner: nobody-there")
    message = run["plays"][0]["tasks"][0]["results"][0].get("message")
    check("an owner that does not exist changes nothing", message == "There is no user nobody-there on the server" and state(target) == ("regular file root mallory 755", "theirs"), (message, state(target)))

    swap = f"cd {home}; while :; do if [ -f app.conf ] && [ ! -L app.conf ]; then ln -sfn {victim} .swap && mv -f .swap app.conf; fi; done 2>/dev/null"
    attack = subprocess.Popen(["sudo", "-u", "mallory", "sh", "-c", swap], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        for _ in range(8):
            root("rm", "-f", target)
            put("owner: mallory, group: mallory, mode: '0666'")
    finally:
        root("pkill", "-KILL", "-u", "mallory")
        attack.wait()
    check("a link swapped in gives them nothing", state(victim) == untouched, state(victim))

    # A file that is looked after, with its owner, its permissions and where it leads.
    kept = f"{home}/kept.conf"

    def drift(what, **more):
        return api.ask("POST", f"/api/app/drift/{what}", {"server": "real", "path": kept, **more})

    def settled():
        for _ in range(60):
            answer = api.ask("GET", "/api/app/drift/list")[1]
            if not answer["refreshing"]:
                return next(f for s in answer["servers"] for f in s["files"] if f["path"] == kept)
            time.sleep(1)
        return {"state": "never answered"}

    def look():
        settled()  # a look on its way may be from before a change
        api.ask("POST", "/api/app/drift/check", {})
        return settled()

    captured = ("regular file root root 600", "as captured")
    file(kept, "as captured\n")
    status, answer = drift("capture", paths=[kept])
    seen = look()
    check("a file is captured in a folder of theirs", status == 200 and seen["state"] == "unchanged" and "content_only" not in seen, (answer, seen))
    root("chown", "mallory", kept)
    root("chmod", "666", kept)
    seen = look()
    check("another owner is seen, and that everybody may write to it", seen["state"] == "changed" and seen["changes"][0] == "belongs to mallory now, not to root"
          and any(change.startswith("everybody may") for change in seen["changes"]), seen)
    status, answer = drift("restore", minutes=1)
    check("both are brought back", status == 200 and state(kept) == captured, (answer, state(kept)))
    mallory(f"cd {home}; rm -f kept.conf; ln -s /etc/shadow kept.conf")
    seen, diff = look(), api.ask("GET", f"/api/app/drift/diff?server=real&path={kept}")[1]
    check("a link of theirs is shown and not followed", seen["state"] == "changed" and seen["changes"] == ["is a link to /etc/shadow now"] and "root:" not in json.dumps([seen, diff]), (seen, diff))
    status, answer = drift("restore", minutes=1)
    check("nor is it written through", status == 409 and root("test", "-L", kept)[0] == 0, answer)
    status, answer = drift("accept")
    check("nor accepted", status == 409, answer)
    mallory(f"ln -s /etc/shadow {home}/new.conf")
    status, answer = drift("capture", paths=[kept, f"{home}/new.conf"])
    check("nor captured", status == 502 and "another user" in json.dumps(answer), answer)
    root("rm", "-f", kept)
    status, answer = drift("restore", minutes=1)
    check("a file that is gone comes back as it was", status == 200 and state(kept) == captured, (answer, state(kept)))

    # Restored files go back by the timer of the server, with nobody of Fleet there.
    paths = {name: f"{home}/{name}.conf" for name in ("link", "own", "folder/file", "gone")}
    paths["plain"] = "/etc/fleet-drift.conf"
    must("sudo", "-u", "mallory", "mkdir", f"{home}/folder")
    for path in paths.values():
        file(path, "as captured\n")
    status, answer = api.ask("POST", "/api/app/drift/capture", {"server": "real", "paths": sorted(paths.values())})
    check("files are captured", status == 200, answer)
    file(paths["link"], "* * * * * root touch /run/fleet-evil\n", "mallory:mallory", "644")
    file(paths["own"], "TOP-SECRET\n")
    file(paths["folder/file"], "theirs\n", "mallory:mallory", "644")
    file(paths["plain"], "changed\n", "root:adm", "640")
    root("rm", "-f", paths["gone"])
    for name, path in paths.items():
        status, answer = api.ask("POST", "/api/app/drift/restore", {"server": "real", "path": path, "minutes": 1})
        check(f"{name}: restored", status == 200 and answer.get("changed") is True and state(path)[1] == "as captured", answer)
    evil = "/etc/cron.d/fleet-evil"
    mallory(f"cd {home}; rm -f link.conf; ln -s {evil} link.conf; mv own.conf away; echo mine > own.conf; chmod 666 own.conf; mv folder was; mkdir other; ln -s /etc folder")
    file("/etc/file.conf", "not theirs either\n")
    code, text = fleet("stop")
    check("the daemon stops", code == 0, text)
    time.sleep(80)
    check("nothing is written through a link", root("test", "-e", evil)[0] != 0 and root("test", "-L", paths["link"])[0] == 0, state(paths["link"]))
    check("nor through one for the folder", state("/etc/file.conf") == ("regular file root root 600", "not theirs either"), state("/etc/file.conf"))
    seen = mallory(f"cat {home}/own.conf {home}/away 2>&1")
    check("what only root could read stays so", "TOP-SECRET" not in seen and state(paths["own"]) == ("regular file root root 600", "TOP-SECRET"), (seen, state(paths["own"])))
    check("a file goes back with its owner and permissions", state(paths["plain"]) == ("regular file root adm 640", "changed"), state(paths["plain"]))
    check("one that was not there goes", root("test", "-e", paths["gone"])[0] != 0)
    kept = root("stat", "-c", "%U %a", "/var/lib/cenvero-fleet-agent/replaced")[1]
    check("what is kept is only the agent's", kept == "root 700", kept)
    root("rm", "-f", "/etc/file.conf", paths["plain"], victim)
    return API()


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
    twice(api, "update all", api.starter("update-all", "Update all"))
    always = api.ask("POST", "/api/app/playbooks/playbook/new", {"title": "Restart"})[1]
    document = {"title": "Restart", "steps": [{"name": "Restart", "kind": "restart", "fields": {"how": "always"}},
                                              {"name": "After it", "kind": "command", "fields": {"apply": "cat /proc/sys/kernel/random/boot_id"}}]}
    api.ask("POST", "/api/app/playbooks/playbook", {"path": always["path"], "digest": always["digest"], "playbook": document})
    boot = must(*ssh, "cat /proc/sys/kernel/random/boot_id")
    run = api.playbook(always["path"])
    check("a playbook goes on after the restart", run["state"] == "succeeded" and run["plays"][0]["tasks"][1]["results"][0]["stdout"].strip() not in ("", boot), run)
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
    playbooks(api)
    api = beside_others(api)
    updates(api)
    history = [f"{e['title']} {e['detail']}" for e in API().ask("GET", "/api/app/history?hours=1")[1]["events"]]
    check("the history speaks of it in plain words", any("nstalled updates" in e for e in history) and not any("fleet:" in e or "apt-get" in e for e in history), history)


try:
    main()
finally:
    fleet("stop")
print("all good" if not failures else f"{failures} problems")
sys.exit(1 if failures else 0)
