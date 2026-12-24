#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Run prepare-winget-submission.sh and submit-winget-release.sh from start to
end with local stand-ins for GitHub, gh and minisign.

Nothing here reaches the network: git is told to use local repositories for the
two GitHub addresses, and gh and minisign are stubs. It checks that a run whose
pull request could not be opened can be repeated, that a branch with other
content is left alone, and that the manifests which are pushed are the release
workflow's.
"""

import hashlib
import json
import os
import pty
import shutil
import subprocess
import sys
import tempfile
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
TAG, VERSION = "v9.8.7", "9.8.7"
MANIFESTS = f"manifests/c/Cenvero/Fleet/{VERSION}"
BRANCH = "new-cenvero-fleet-9-8-7"

GH = r'''#!/usr/bin/env python3
import json, os, shutil, subprocess, sys
S = os.environ["STUB"]
state = json.load(open(S + "/state.json"))
a = sys.argv[1:]
def opt(name): return a[a.index(name) + 1]
def git(*args): return subprocess.run(["git", "-C", S + "/fork.git", *args], check=True, capture_output=True, text=True).stdout
if a[:2] == ["auth", "status"]: pass
elif a[:2] == ["api", "user"]: print("tester")
elif a[:2] == ["repo", "view"]: print("microsoft/winget-pkgs")
elif a[:2] == ["release", "view"]: print(json.dumps(state["release"]))
elif a[:2] == ["run", "list"]: print(json.dumps(state["runs"]))
elif a[:2] == ["run", "download"]: shutil.copytree(S + "/artifact", opt("--dir"), dirs_exist_ok=True)
elif a[:2] == ["release", "download"]: shutil.copytree(S + "/assets", opt("--dir"), dirs_exist_ok=True)
elif a[:2] == ["pr", "list"]: print("[]")
elif a[:2] == ["pr", "create"]:
    if os.path.exists(S + "/pr-fails"): sys.exit("HTTP 502")
    open(S + "/pr", "a").write(opt("--head") + "\n"); print("https://example.invalid/pull/1")
elif a[0] == "api" and "/actions/runs/" in a[1]: print(json.dumps(state["run"]))
elif a[0] == "api" and "/compare/master..." in a[1]:
    head = a[1].rsplit(":", 1)[1]
    files = [dict(status={"A": "added"}.get(l[0], "modified"), filename=l.split("\t")[1]) for l in git("diff", "--name-status", "master", head).splitlines()]
    print(json.dumps(dict(ahead_by=int(git("rev-list", "--count", "master.." + head)), files=files)))
elif a[0] == "api" and "-i" in a: print("HTTP/2.0 404 Not Found"); sys.exit(1)
else: sys.exit("gh stub: unexpected " + " ".join(a))
'''


def run(*cmd, cwd=None, env=None):
    return subprocess.run(cmd, cwd=cwd, env=env, check=True, capture_output=True, text=True).stdout


def main():
    work = Path(tempfile.mkdtemp(prefix="winget-submit-test."))
    try:
        check(work)
    finally:
        shutil.rmtree(work)
    print("WinGet submit flow checks passed")


def check(work):
    stub, bins = work / "stub", work / "bin"
    for d in (stub, bins, work / "home", work / "tmp"):
        d.mkdir()
    (bins / "gh").write_text(GH)
    (bins / "minisign").write_text("#!/bin/sh\nexit 0\n")
    for tool in bins.iterdir():
        tool.chmod(0o755)

    env = {k: v for k, v in os.environ.items() if k != "CI" and not k.startswith(("GH_", "GITHUB_", "GIT_"))}
    env.update(
        PATH=f"{bins}:{env['PATH']}", HOME=str(work / "home"), TMPDIR=str(work / "tmp"), STUB=str(stub),
        GIT_CONFIG_GLOBAL=str(work / "gitconfig"), GIT_CONFIG_NOSYSTEM="1",
    )
    (work / "gitconfig").write_text(
        "[user]\n name = Test\n email = test@example.invalid\n[init]\n defaultBranch = master\n"
        "[protocol \"file\"]\n allow = always\n[uploadpack]\n allowFilter = true\n allowAnySHA1InWant = true\n"
        f"[url \"file://{stub}/fork.git\"]\n insteadOf = https://github.com/tester/winget-pkgs.git\n"
        f"[url \"file://{stub}/upstream.git\"]\n insteadOf = https://github.com/microsoft/winget-pkgs.git\n"
    )

    # The Fleet repository: this tree's scripts, tagged and pushed to an origin.
    fleet = work / "fleet"
    shutil.copytree(ROOT / "scripts", fleet / "scripts")
    (fleet / "public").mkdir()
    (fleet / "public" / "signing.pub").write_text("untrusted comment: test\nTESTKEY\n")
    run("git", "init", "-q", "-b", "main", cwd=fleet, env=env)
    run("git", "add", "-A", cwd=fleet, env=env)
    run("git", "commit", "-qm", "release", cwd=fleet, env=env)
    run("git", "tag", TAG, cwd=fleet, env=env)
    run("git", "clone", "-q", "--bare", str(fleet), str(stub / "fleet.git"), env=env)
    run("git", "remote", "add", "origin", str(stub / "fleet.git"), cwd=fleet, env=env)
    sha = run("git", "rev-parse", "HEAD", cwd=fleet, env=env).strip()

    # winget-pkgs and its fork.
    seed = work / "seed"
    (seed / "manifests").mkdir(parents=True)
    (seed / "manifests" / "README").write_text("catalog\n")
    run("git", "init", "-q", cwd=seed, env=env)
    run("git", "add", "-A", cwd=seed, env=env)
    run("git", "commit", "-qm", "catalog", cwd=seed, env=env)
    for name in ("upstream.git", "fork.git"):
        run("git", "clone", "-q", "--bare", str(seed), str(stub / name), env=env)

    # The release: two archives, their signatures and the workflow's manifests.
    hashes = []
    for arch in ("amd64", "arm64"):
        archive = stub / "assets" / f"fleet_{VERSION}_windows_{arch}.zip"
        archive.parent.mkdir(exist_ok=True)
        with zipfile.ZipFile(archive, "w") as z:
            z.writestr("fleet.exe", arch)
        Path(f"{archive}.minisig").write_text(f"untrusted comment: x\nSIG\ntrusted comment: cenvero-fleet fleet {TAG} windows-{arch}\nSIG\n")
        hashes.append(hashlib.sha256(archive.read_bytes()).hexdigest())
    base = f"https://github.com/cenvero/cenvero-fleet/releases/download/{TAG}/fleet_{VERSION}_windows"
    artifact = stub / "artifact" / "c" / "Cenvero" / "Fleet" / VERSION
    run(str(ROOT / "scripts/generate-winget-manifests.sh"), VERSION, f"{base}_amd64.zip", hashes[0],
        f"{base}_arm64.zip", hashes[1], str(artifact), "2026-01-02", env=env)
    url = "https://example.invalid/runs/7"
    (stub / "state.json").write_text(json.dumps(dict(
        release=dict(tagName=TAG, isDraft=False, isPrerelease=False, url="https://example.invalid/release"),
        runs=[dict(databaseId=7, headBranch=TAG, headSha=sha, status="completed", conclusion="success", url=url)],
        run=dict(id=7, path=".github/workflows/release.yml", event="push", head_branch=TAG, head_sha=sha,
                 status="completed", conclusion="success", html_url=url),
    )))

    def prepare(*args, **extra):
        return subprocess.run([str(fleet / "scripts/prepare-winget-submission.sh"), TAG, *args],
                              env={**env, **extra}, capture_output=True, text=True)

    # Prepare: a private directory, never one that exists; not /tmp by default.
    prepared = work / "prepared"
    result = prepare(str(prepared))
    assert result.returncode == 0, result.stdout + result.stderr
    assert prepared.stat().st_mode & 0o777 == 0o700
    assert sorted(p.name for p in prepared.iterdir()) == ["assets", "manifests", "submission.json"]
    assert not list((work / "tmp").iterdir()), "prepare left temporary files behind"
    assert prepare(str(prepared)).returncode != 0, "prepare accepted an existing output"
    no_tmpdir = {k: v for k, v in env.items() if k != "TMPDIR"}
    result = subprocess.run([str(fleet / "scripts/prepare-winget-submission.sh"), TAG], env=no_tmpdir, capture_output=True, text=True)
    assert (work / "home/.cache" / f"cenvero-fleet-winget-{TAG}" / "submission.json").exists(), result.stdout + result.stderr

    def submit(answer=f"submit Cenvero.Fleet {VERSION}"):
        """Run the submit helper in a terminal; return (exit code, output)."""
        pid, fd = pty.fork()
        if pid == 0:
            os.execve(str(fleet / "scripts/submit-winget-release.sh"), ["submit", TAG, str(prepared)], env)
        out, sent = b"", False
        while True:
            try:
                chunk = os.read(fd, 4096)
            except OSError:
                break
            if not chunk:
                break
            out += chunk
            if not sent and b"open the Microsoft PR: " in out:
                os.write(fd, answer.encode() + b"\n")
                sent = True
        code = os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1])
        os.close(fd)
        return code, out.decode(errors="replace")

    fork = str(stub / "fork.git")

    def branch_tip():
        return subprocess.run(["git", "-C", fork, "rev-parse", "--verify", "-q", BRANCH], capture_output=True, text=True).stdout.strip()

    # Another answer pushes nothing.
    code, out = submit("yes")
    assert code != 0 and not branch_tip(), out

    # The push works and the pull request does not: the next run finishes it.
    (stub / "pr-fails").touch()
    code, out = submit()
    tip = branch_tip()
    assert code != 0 and tip and "run this command again" in out, out
    for f in artifact.iterdir():
        assert run("git", "-C", fork, "show", f"{BRANCH}:{MANIFESTS}/{f.name}") == f.read_text()
    (stub / "pr-fails").unlink()
    code, out = submit("no")
    assert code != 0 and not (stub / "pr").exists(), out
    code, out = submit()
    assert code == 0 and "Only the pull request is left" in out, out
    assert (stub / "pr").read_text() == f"tester:{BRANCH}\n" and branch_tip() == tip

    # A branch with other content is never used or changed.
    other = work / "other"
    run("git", "clone", "-q", "-b", BRANCH, fork, str(other), env=env)
    for name, change in (("another commit", "README"), ("another manifest", f"{MANIFESTS}/Cenvero.Fleet.yaml")):
        run("git", "reset", "-q", "--hard", tip, cwd=other, env=env)
        with open(other / ("manifests/README" if change == "README" else change), "a") as f:
            f.write("# changed\n")
        amend = [] if change == "README" else ["--amend"]
        run("git", "commit", "-qam", name, *amend, cwd=other, env=env)
        run("git", "push", "-qf", "origin", BRANCH, cwd=other, env=env)
        changed = branch_tip()
        code, out = submit()
        assert code != 0 and "already exists with other content" in out, f"{name}: {out}"
        assert branch_tip() == changed and (stub / "pr").read_text().count("\n") == 1, name


if __name__ == "__main__":
    sys.exit(main())
