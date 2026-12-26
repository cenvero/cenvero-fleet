#!/usr/bin/env python3
"""Write the pinned requirements `fleet ansible install` uses.

Asks PyPI and Ansible Galaxy (nothing is installed) and writes, for each
supported Python version, internal/ansible/requirements/python3.N.txt with the
exact versions and the SHA-256 of every wheel, and posix.json with the version,
address and SHA-256 of the ansible.posix collection. Run it by hand to move to
newer releases, and review the difference.

A project may stop building for one of the platforms Fleet runs on. That
platform then gets the newest version that is built for it, and the script says
so, with the vulnerabilities PyPI knows of in it.
"""
import json
import pathlib
import urllib.request

# The newest ansible-core series that runs on each Python version.
CORE = {"3.11": "2.19", "3.12": "2.21", "3.13": "2.22"}
DEPENDENCIES = ["jinja2", "markupsafe", "pyyaml", "cryptography", "cffi", "pycparser", "packaging", "resolvelib"]
LIMITS = {"resolvelib": (2,)}  # ansible-core: resolvelib<2.0.0
# Where the controller runs, as (sys_platform, platform_machine).
PLATFORMS = [("linux", "x86_64"), ("linux", "aarch64"), ("darwin", "arm64"), ("darwin", "x86_64")]
GALAXY = "https://galaxy.ansible.com/api/v3/plugin/ansible/content/published/collections/index/ansible/posix/"
TARGET = pathlib.Path(__file__).resolve().parent.parent / "internal" / "ansible" / "requirements"


def fetch(url):
    request = urllib.request.Request(url, headers={"User-Agent": "requirements-update"})
    with urllib.request.urlopen(request, timeout=60) as reply:
        return json.load(reply)


def numbers(version):
    return tuple(int(part) for part in version.split("."))


def runs_on(requires, python):
    """Whether a requires-python such as '>=3.9, !=3.9.0' admits python."""
    have = numbers(python) + (99,)
    for clause in filter(None, (c.strip() for c in (requires or "").split(","))):
        if clause.startswith(">=") and have < numbers(clause[2:]):
            return False
        if clause.startswith("<") and not clause.startswith("<=") and have >= numbers(clause[1:]):
            return False
    return True


def built_for(filename, platform):
    """Whether a wheel can be used on that platform."""
    system, machine = platform
    for tag in filename[: -len(".whl")].split("-")[-1].split("."):
        if tag == "any":
            return True
        if system == "darwin" and tag.startswith("macosx") and tag.endswith((machine, "universal2")):
            return True
        if system == "linux" and tag.startswith("manylinux") and tag.endswith(machine):
            return True
    return False


def newest(releases, python, series=None, below=None, fits=lambda wheels: True):
    """The newest release for python, of series, before below, whose wheels fit."""
    best = None
    for version, files in releases.items():
        if not version.replace(".", "").isdigit():
            continue  # a pre-release
        wheels = [f for f in files if f["packagetype"] == "bdist_wheel" and not f["yanked"]]
        if not wheels or not runs_on(wheels[0]["requires_python"], python):
            continue
        parts = numbers(version)
        if series and parts[: len(numbers(series))] != numbers(series) or below and parts >= below:
            continue
        if (best is None or parts > numbers(best[0])) and fits(wheels):
            best = (version, wheels)
    return best


def tag_fits(filename, python):
    """Whether a wheel can be used by CPython of that version."""
    tags, abi = filename[: -len(".whl")].split("-")[-3:-1]
    wanted = "cp" + python.replace(".", "")
    if abi.endswith("t"):
        return False  # free-threaded builds
    for tag in tags.split("."):
        if tag in ("py3", wanted):
            return True
        if abi == "abi3" and tag.startswith("cp3") and int(tag[3:]) <= int(python.split(".")[1]):
            return True
    return False


def main():
    TARGET.mkdir(parents=True, exist_ok=True)
    projects = {name: fetch(f"https://pypi.org/pypi/{name}/json")["releases"] for name in ["ansible-core", *DEPENDENCIES]}
    pythons = {"3.11": ["3.11"], "3.12": ["3.12"], "3.13": ["3.13", "3.14"]}
    for python, series in CORE.items():
        lines = [
            "# Written by scripts/update-ansible-requirements.py; do not edit.",
            "# Fleet does not contain this software: pip fetches it from PyPI when asked to.",
        ]
        for name in ["ansible-core", *DEPENDENCIES]:
            wanted = (series if name == "ansible-core" else None, LIMITS.get(name))

            def usable(wheels, platform):
                return all(any(tag_fits(w["filename"], p) and built_for(w["filename"], platform) for w in wheels) for p in pythons[python])

            def pin(version, wheels, marker=""):
                hashes = sorted({w["digests"]["sha256"] for w in wheels if any(tag_fits(w["filename"], p) for p in pythons[python])})
                lines.append(f"{name}=={version}{marker} \\")
                lines.extend(f"    --hash=sha256:{h}" + (" \\" if h != hashes[-1] else "") for h in hashes)

            version, wheels = newest(projects[name], python, *wanted)
            without = [platform for platform in PLATFORMS if not usable(wheels, platform)]
            if len(without) == len(PLATFORMS):
                raise SystemExit(f"{name} {version} has no wheel for Python {python}")
            others = " and ".join(f'(sys_platform != "{system}" or platform_machine != "{machine}")' for system, machine in without)
            pin(version, wheels, f" ; {others}" if without else "")
            for platform in without:
                found = newest(projects[name], python, *wanted, fits=lambda wheels, platform=platform: usable(wheels, platform))
                if not found:
                    raise SystemExit(f"{name} has no wheel for Python {python} on {platform}")
                pin(*found, f' ; sys_platform == "{platform[0]}" and platform_machine == "{platform[1]}"')
                known = [f"{v['id']} (fixed in {', '.join(v['fixed_in'])}): {v.get('summary') or v['details'][:200]}" for v in fetch(f"https://pypi.org/pypi/{name}/{found[0]}/json")["vulnerabilities"]]
                print(f"note: {name} {version} is not built for {platform[0]} {platform[1]}; that gets {found[0]}. Known vulnerabilities: {known or 'none'}")
        (TARGET / f"python{python}.txt").write_text("\n".join(lines) + "\n")
        print(python, [line.split(" ")[0] for line in lines if "==" in line])
    latest = fetch(GALAXY)["highest_version"]["version"]
    detail = fetch(f"{GALAXY}versions/{latest}/")
    posix = {"version": latest, "url": detail["download_url"], "sha256": detail["artifact"]["sha256"]}
    (TARGET / "posix.json").write_text(json.dumps(posix, indent=2) + "\n")
    print(posix)


if __name__ == "__main__":
    main()
