#!/usr/bin/env python3
"""Names the functions behind a crash of the Swift compiler.

When it dies "while emitting IR SIL function X", it does not say which code
needs X. This runs the same command only up to SIL, which works, and prints
the functions that refer to X.   who-crashed.py < output of swift build
"""
import re, shlex, subprocess, sys, tempfile

text = sys.stdin.read()
command = re.search(r'Program arguments: (\S*swift-frontend.*)', text)
symbols = set(re.findall(r'SIL function "@([^"]+)"', text))
if not command or not symbols:
    sys.exit("no crash of the compiler in there")
arguments, kept, skip = shlex.split(command.group(1)), [], False
for argument in arguments:
    if skip:
        skip = False
    elif argument in ("-o", "-num-threads", "-supplementary-output-file-map", "-output-filelist", "-index-store-path", "-index-unit-output-path") or re.fullmatch(r"-emit-[a-z-]+-path|-serialize-diagnostics-path", argument):
        skip = True
    elif argument in ("-c", "-emit-module", "-emit-dependencies", "-index-system-modules") or argument.startswith("-serialize-diagnostics"):
        pass
    else:
        kept.append(argument)
with tempfile.NamedTemporaryFile(suffix=".sil") as out:
    done = subprocess.run([*kept[:2], "-emit-silgen", *kept[2:], "-o", out.name], capture_output=True, text=True)
    if done.returncode:
        sys.exit(done.stderr[-3000:])
    current = comment = ""
    for line in open(out.name, encoding="utf-8", errors="replace"):
        if line.startswith("//"):
            comment = line.strip()
        elif line.startswith("sil "):
            current = comment
        elif any("@" + symbol in line for symbol in symbols):
            print(current)
