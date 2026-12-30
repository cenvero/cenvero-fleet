# Operations Guide

This guide covers the main day-to-day operator workflows in Cenvero Fleet.

## Controller Daemon

The controller daemon accepts reverse-mode agents, serves the loopback control socket that
one-shot CLI commands use to reach them (and to reuse warm direct-mode connections), polls
metrics and keeps the update check warm. It is optional: the [background helper](#background-helper),
which starts by itself, does the rest of the background work. Run the daemon in the background or
in the foreground:

```bash
fleet start     # launch it detached; waits until it is listening, then prints its pid
fleet status    # "daemon": {"running": true, "pid": 12345, ...}
fleet stop      # SIGTERM (Windows: terminate), wait up to 15s for it to exit
fleet daemon    # run it in the foreground (for systemd, launchd, a container, or debugging)
```

- `fleet start` runs `fleet --config-dir <dir> daemon` in its own session with no terminal,
  appends its output to `<config-dir>/logs/daemon.log` (`0600`), and waits up to 10 seconds for
  it to accept connections on `runtime.control_address`. If the daemon exits during start-up
  (for example because its port is taken) the command fails and prints the last lines of the
  log. When a daemon is already running for the config dir it says so and exits 0, naming its
  version when that is not this binary's. When another program answers on
  `runtime.control_address`, it says so and starts nothing. Your `--token` / `FLEET_TOKEN` is
  not passed on to the daemon.
- Every daemon, however it was started, records its pid in `<config-dir>/data/daemon.pid` and its
  version in `data/daemon.version`, and holds a lock on `data/daemon.lock` while it runs, so a
  second `fleet daemon` for
  the same config dir is refused with a clear error, and a daemon started by a service manager
  is visible to `fleet status` and stoppable with `fleet stop`.
- `fleet stop` only signals the process that still holds the config dir's daemon lock, and only if
  it is a fleet process that started before its pid was recorded, so a stale pid file never leads
  to killing an unrelated process; a stale pid file is removed and the command reports `fleet
  daemon is not running`.
- The `daemon` object of `fleet status` also has the daemon's `version`, and `unknown` with the
  reason when fleet cannot tell whether a daemon runs (its lock file cannot be read, say).
- **Restart it after an update.** A running daemon keeps running the old binary, and so does a
  background web console: run `fleet stop && fleet start`, and `fleet console stop` before you
  start the console again. `fleet errors` lists either one while it runs another release.
- The daemon exits cleanly on SIGINT (Ctrl-C) and SIGTERM, removing its pid file and
  `data/control.token`. It prints its "listening on ..." lines only once its listeners are bound.
- A daemon started by a release from before the pid file existed has none: `fleet status` still
  reports it as running when its control address answers, but `fleet stop` asks you to stop it
  yourself.

### The Mac and Windows apps

The Fleet apps are user interface only. They work through this daemon, over a Unix domain socket in the
config directory (`data/app.sock`) that only your own user can connect to. There is no network port, and
nothing a web browser could reach. The daemon opens the socket by itself; the rest of the endpoint is loaded when an app connects.

```bash
fleet app connect    # start the daemon if needed, and print where the socket is
fleet app status     # the same without starting anything
fleet app setup      # first-time setup without questions, for the app's welcome screen
fleet config set app.enabled off   # turn the endpoint off (takes effect within seconds)
```

The apps run `fleet app connect` themselves. After an update of fleet it restarts a daemon that still runs the
older release. If the daemon is busy (transfers, commands, terminals, or calls of other fleet commands), it is left alone and
`restart_pending` is set. What is done in an app is checked and recorded like the same thing on the command line; the audit log names the operator with `(app)` behind it. [App API](app-api.md) has the
details, for anyone who writes a client.

When a server stops answering, answers again or has been restarted, the daemon also records that in the audit log (`server.offline`,
`server.online`, `server.reboot`), which is where the apps' timeline gets it from.

## Web Console and Notices

```bash
fleet console               # the web console in your browser (alias: fleet web)
fleet console --background  # keep it running after the terminal closes
fleet console open          # open the background console (--files: on the file manager)
fleet console status        # {"running": true, "address": "http://127.0.0.1:9445/", ...}
fleet console stop
fleet errors                # what needs attention, and the command that fixes each item
```

- `fleet console` is the localhost web UI with every view (Fleet, Files, Control,
  Terminal); `fleet file ui` is the same console on the file manager with Control and
  Terminal opt-in. On a terminal it shows a panel: open it in the browser, show the access
  link, keep it running in the background, or stop it. It has nothing to do with
  `fleet start`, which runs the controller daemon.
- A background console is one `fleet console serve` process per config dir, holding
  `data/console.lock`; its address and limits are in `data/console.json` and its launch key in
  `data/console.key` (both `0600`), and its output goes to `data/console.log`. It stops after an
  hour without use and 8 hours at most (30 minutes and 1 hour with Control or Terminal on),
  and on SIGTERM. The page refreshing itself is not use, so it can stop while a command it
  started still runs. `fleet console stop` signals only the process holding that lock whose
  command line is `console serve`. It is refused under `--token` / `FLEET_TOKEN`.
- Moving a console from the terminal to the background ends the commands and shells still running
  in it. It says how many there are and asks first.
- Commands do not print notices before their output. `fleet errors` lists them with their fixes
  (`--json` for scripts); bare `fleet` lists them after the help and `fleet status` prints a
  count on stderr. They are worked out from the controller's state each time, so each disappears
  once fixed. Scoped tokens cannot run `fleet errors`, because the list names servers fleet-wide.
- When a server is offline or an alert is open and no [notification target](#notifications) exists,
  `fleet errors` and `fleet status` end with a one-line hint on stderr that suggests `fleet notify add`
  (`fleet status` only on a terminal). `--json` output never has it.

What `fleet errors` can report:

- **Updates:** a newer release, a daemon or background console that still runs an older release.
- **Configuration:** a config that cannot be read, a pending `adjust-init`, a remote database whose
  connection does not have to be encrypted.
- **Keys:** a controller key you can replace with the post-quantum one, an unfinished rotation or
  move, servers a rotation left out, keys with a passphrase, and servers that still connect with a
  classical key exchange.
- **Background work:** a failed agent sync, a helper that does not run, a helper task that fails,
  reverse-mode servers waiting for the daemon.

## Background helper

Besides the optional daemon, Fleet runs one small **background helper** per config dir. It does
the work that should happen without anyone asking:

| Task | What it does | How often |
|---|---|---|
| `jobs` | Checks running [background jobs](#scheduled-jobs-and-background-jobs), so `fleet jobs` shows them done (or lost) and `job-failed` notifications fire without anyone polling. | Each job about 10s after it starts, then less often, up to once a minute; an unreachable server is retried with backoff, up to every 5 minutes. |
| `agent-sync` | The hourly [automatic agent sync](releases-and-updates.md#automatic-agent-sync). It updates agents only when `updates.policy` is `auto-update`; otherwise it only reports which are behind. | Checks every 5 minutes whether the hourly run is due. |
| `key-migration` | While a [move to the post-quantum controller key](#moving-to-the-post-quantum-controller-key) is unfinished, re-runs it (servers whose agents were updated since get the new key) and retires the old key once every server has the new one. Idle otherwise. | Hourly. |
| `key-catch-up` | Moves servers that [`key rotate --skip-unreachable`](#rotating-the-controller-key) left out to the current key, once they are back. Idle otherwise. | Hourly. |
| `job-log-prune` | Removes job records and remote job logs older than `job-log-retention`. | Daily. |
| `backup` | Makes the backups of [`fleet backup schedule`](configuration-and-storage.md#backups-by-a-schedule) and deletes its own oldest ones. Idle without a schedule. | Checks every 5 minutes whether one is due; tries again after an hour when one failed. |

**It starts itself and there is nothing to turn on or off.** Every `fleet` command checks whether
the helper is running (one lock probe; it costs nothing measurable) and starts it when it isn't.
The helper runs until it is killed, and exits by itself when the `fleet` binary is replaced (an
upgrade) or the config dir is removed, so the next command starts a fresh one from the new
binary. If the old executable is still in place, a command of the newer release asks the older
helper to exit. `fleet self-uninstall`, `fleet update apply`/`rollback`, `fleet recover`, `fleet
database shift` and `fleet config restore` stop it, keep it from starting while they work, and
fail if it does not stop. Starting it never prints anything; the command that starts it waits up
to a second, and if the helper cannot start, the reason is recorded for `fleet helper status` and
`fleet errors`.

```bash
fleet helper status          # running? pid, uptime, and each task's last run, next run and last error
fleet helper status --json   # the same as JSON
fleet helper restart         # restart it (for example after changing its environment)
```

- **Each task follows its own setting**, not a switch on the helper: `fleet sync-agent auto off`
  (or `updates.agent_auto_sync = false`) stops the agent sync, and `job-log-retention 0` stops the
  pruning. `FLEET_AGENT_AUTOSYNC=off` in the environment the helper is started from (your shell
  profile, say) also keeps it from syncing agents; run `fleet helper restart` for a change to
  reach a helper that is already running.
- **While the daemon runs**, the helper leaves the agent sync and the job-log pruning to it (the
  daemon runs both itself) and keeps tracking jobs. Jobs on reverse-mode servers are only checked
  while a daemon is running, since that is the only way to reach them; without one they wait.
- **Scoped tokens.** A command run with `--token` / `FLEET_TOKEN` never starts the helper: a scoped
  credential must not start fleet-wide work, even indirectly. A job started under a token is still
  recorded, and is tracked as soon as any command without a token (or the daemon) runs and the
  helper is up. `fleet helper restart` refuses to run under a token, and scoped tokens cannot run
  `fleet helper` at all.
- **Files.** It runs as `fleet --config-dir <dir> __helper` in its own session (on Windows, with no
  console), with your token removed from its environment. It holds `data/helper.lock` while it runs
  (so there is never more than one) and records its pid in `data/helper.pid`. Its output goes to
  `logs/helper.log` (rotated to `helper.log.1` at 5 MiB), the agent sync's to
  `logs/agent-sync.log`, and its state to `data/helper-status.json`.
- **Problems** go to `data/helper-status.json`, not to your terminal: each task's last error and
  when it happened, plus any failure to start the helper. `fleet helper status` shows them; the
  file's format is documented on `HelperStatus` in `internal/core/helper.go` for tools that want
  to read it.

### Adding a task (developers)

A task is a `HelperTask` in `helperRegistry` (`internal/core/helper.go`): a name, an interval, an
optional cheap `Pending` check, and a `func(ctx context.Context, app *App) error`. The helper opens
a fresh `App` for every run (so config changes are picked up and the databases are not held open),
applies the task's timeout, recovers a panic, never runs a task twice at once, and records the
outcome in the status file. A task should check its own on/off setting on every run and return
`nil` with a `helperSay` note when it is off, return an error only for something an operator
should see, say what it did with `helperSay`, honour `ctx`, and leave work the daemon does to the
daemon (`daemonLockHeld`). The package comment in `helper.go` has the details.

## Servers

Add, inspect, reconnect, or remove servers:

```bash
fleet server add web-01 192.0.2.10 --mode direct
fleet server list
fleet server show web-01
fleet server reconnect web-01
fleet server remove web-01
```

- The address is a host name or an IP address only; the port goes in `--port`.
- Without `--mode`, the server gets the controller's `default_transport_mode` (`reverse` unless you
  chose another at `init`), and the command prints the mode it used.
- `server list` and `server show` leave out a reverse server's pending enrolment token.
  `--show-secret` includes it, and `server show` says when it expires (`enroll_secret_expires`).
- A server record that cannot be read is listed as unreadable instead of failing the command. Fix
  it, or delete it with `fleet server remove <name> --force`. `key rotate` and `config export`
  refuse to run while there is one.

For Linux-first remote bootstrap with automatic agent installation:

```bash
fleet server add web-01 192.0.2.10 --mode direct --login-user root --login-key ~/.ssh/id_ed25519
```

For a password login, pass it on standard input with `--login-password-stdin`; a value given to
`--login-password` can be seen by other users of the machine.

This SSHes into the server, detects its architecture, and makes the target download only the matching `fleet-agent` archive, signature, and release manifest (`wget` first, with `curl` fallback and retries). The archive stays in a private staging directory on the target, which reports its size and its BLAKE2b-512 and SHA-256 digests through the pinned SSH connection. The controller verifies the minisign signature against the BLAKE2b-512 digest (release signatures sign that digest), the trusted version/target binding, the size, and the SHA-256; only then does the target check the digests again, unpack the binary to `/opt/cenvero-fleet/`, and start it as a systemd service. The controller machine does not download agent archives from GitHub during auto-install, and neither the archive nor the binary crosses the SSH connection. A target without `b2sum`, `openssl` or `python3`, or without `tar`, streams the archive back for the controller to verify and unpack instead, as does one whose reported digests do not verify, so a release is accepted exactly when it would be if verified whole. A controller build that trusts an ML-DSA-87 release key also requires the archive's [post-quantum signature](releases-and-updates.md#signature-and-integrity-model).

`fleet server bootstrap <server>` runs the same installer for a server that is already registered,
and re-running it restarts the agent. What it needs and does:

- **The target must run systemd**, and needs `curl` or `wget` and access to GitHub releases. A target
  without systemd is refused before anything on it changes.
- **`--agent-binary <file>`** uploads a local agent instead of the signed release. It has to be a
  Linux program for amd64, arm64 or armv7. A build in `dist/`
  is used only when you name it. A development build of the controller has no release to
  download and uploads the agent built next to it.
- **The target's sshd** must offer a key exchange and a host-key signature newer than SHA-1. One with
  only SHA-1 key exchange, or only an `ssh-rsa` host-key signature (OpenSSH before 7.2 with just an
  RSA host key), is refused.
- **It must stay up.** The new agent has to run on the target and stay active for a few seconds. When
  a step fails, the previous agent is put back.
- **The agent's identity** is confirmed: the server reports the agent's host key over the SSH connection of the
  installation, and Fleet pins it before it connects to the agent. When that is not possible, such as with an older
  `--agent-binary`, a note says so (see [Host-key pins](transport-modes.md#host-key-pins)).
- **Reverse mode:** give the address agents can reach with `--controller`; a loopback address is never
  used as the default. `--ttl` sets how long an enrolment token minted here stays valid.
- `server bootstrap` uses `sudo` on the target unless you pass `--sudo=false`; `server add` uses it
  only with `--sudo`.

**Changed bootstrap host key.** The bootstrap SSH host key is pinned on first install. If a
later install finds a *different* key (the box was reinstalled or re-keyed — or, rarely, a
man-in-the-middle), the install does not silently trust it. On a terminal you are prompted —
`host key for X has CHANGED (pinned A → presented B); replace and continue? [y/N]` (default
No) — and answering yes re-pins the new key in `bootstrap_known_hosts` and continues. For
non-interactive use, pass `--accept-new-host-key=SHA256:…` with the fingerprint you verified out
of band (keep the `=`); only that key is accepted:

```bash
fleet server add web-01 192.0.2.10 --login-user root --accept-new-host-key=SHA256:…
fleet server bootstrap web-01 --login-user root --accept-new-host-key=SHA256:…   # retry an existing server
fleet server reconnect web-01 --accept-new-host-key=SHA256:…                     # the agent's own host key
```

Without a fingerprint the flag accepts whatever key the server presents, and says so in a warning.
The fingerprint also counts on the first connection to a server: with another key nothing is pinned, and
no password is sent. Without the flag, a first connection pins the key it gets.

Removing a server with a managed agent tears it down on the remote host and removes the stored host-key entry:

```bash
fleet server remove web-01
```

The teardown goes through the agent's existing, already-authenticated connection, so it needs no login credentials — it works for an agent installed with a password, whose stored login key was never authorized for sshd. The agent starts the removal as a transient systemd unit (`cenvero-fleet-teardown-<token>`), which outlives the agent's own service being stopped; it removes the unit and the binary first and stops the agent last. The record is deleted only once the agent stops answering. If the agent cannot be reached or cannot start the unit, fleet falls back to SSH with the stored login credentials; `--via-ssh` uses SSH with the credentials you give instead.

To remove the local record without contacting the server (e.g. the server is gone):

```bash
fleet server remove web-01 --force
```

Removing a server also deletes what the controller kept about it: its alerts, tags, edit history and
metrics history. The host-key pin stays only if another server uses the same address and port.

Reverse-mode servers should be registered before the agent dials in:

```bash
fleet server add edge-01 unknown --mode reverse              # prints a one-time enrolment token
fleet server add edge-02 unknown --mode reverse --ttl 12h    # valid for 12 hours instead of 7 days
fleet server enroll-token edge-01                            # mint a new one
```

See [Transport Modes](transport-modes.md#enrolment-tokens) for how the token is used.

## Shell Access

Open an interactive shell on any managed server:

```bash
fleet ssh web-01
```

This connects through the fleet agent using the fleet controller key — no need to manage separate SSH credentials. The host fingerprint is shown only the first time it is pinned; subsequent connects to the same server print nothing unless the key has changed.

The shell session is persistent: if the network drops mid-session, fleet prints a reconnect notice and retries automatically:

```
Connection lost. Reconnecting in 5s... (1/3)
```

What you type while the connection is down is sent once it is back.

Typing `exit` ends the session cleanly with no retry, even while background jobs of that shell still
run. So does ending `fleet ssh` yourself: Ctrl-C when its input is a pipe, SIGTERM, or closing the
terminal window or the web console's terminal tab ends the remote shell at once, and `fleet ssh`
exits with 128 plus the signal number. Only a dropped connection keeps the shell alive. (An agent
from before this release keeps the shell for the reconnect grace in every case.)

`fleet ssh` is refused while a [command policy](#command-policy-and-approvals) is set, because
commands typed into a shell cannot be checked.

On the **server** side the session is kept alive after an unexpected disconnect (internet drop,
crash) for the configured **reconnect grace** (default `10m`) so a reconnect re-attaches to the
same live shell and replays what you missed. While you are away a program goes on, and the agent
keeps the last 4 MiB it prints for you. If the shell exits meanwhile, you get that and its exit
status. While you are connected nothing is lost, however slowly you read. The controller sends this value per-connection, so
changing it takes effect on the next connect with no agent re-bootstrap:

```bash
fleet config set session-grace 15m             # keep dropped sessions alive 15 minutes
fleet config set session-grace 0               # off: a dropped connection ends the shell
```

The value needs a unit and is at most 30 days. An agent keeps up to 64 shells per controller key and
256 in all, and removing a key from the agent ends its shells.

It is asked during `fleet init` (and offered to existing installs via `fleet adjust-init`).

Run a one-off command on a single server:

```bash
fleet exec web-01 uptime
fleet exec web-01 "df -h /"
fleet exec web-01 "cat /etc/os-release"
```

Run a command across all servers at once, or across a tag group:

```bash
fleet exec --all uptime
fleet exec --all "free -m"
fleet exec --group role=web "uname -r"
```

Results are shown per-server with the exit code. Non-zero exits are reported as errors.

### Shell, scripts and input

A command runs as the agent's user (root, unless you installed the agent otherwise) as
`/bin/sh -c '<command>'`. On Debian and Ubuntu that is `dash`, so bash syntax such as `<( )` or `[[ ]]`
fails. `HOME`, `USER`, `LOGNAME` and `SHELL` are set as for `ssh host cmd`. It is not a login shell, so
tools that a profile adds to `PATH` (nvm with pm2, pyenv) are not found. Choose what you need:

```bash
fleet exec web-01 --shell bash 'diff <(ls /a) <(ls /b)'
fleet exec web-01 --login 'pm2 list'                     # the user's own login shell, with its profile
fleet exec web-01 --script ./deploy.sh -- v2.1 --force   # run a local script, with arguments
fleet exec web-01 --stdin 'tar -xz -C /srv/app' < app.tar.gz
fleet exec web-01 --env MODE=fast './build.sh'
```

- `--script FILE` (`-` for standard input, at most 1 MiB) copies the script to a private file on the
  server and deletes it afterwards, also when the command is stopped. `--shell` runs it, else the
  interpreter its first line names, else `/bin/sh`. With `--all` or `--group`, all words are its
  arguments.
- `--stdin` reads standard input to its end, at most 8 MiB, and gives it to the command. Without it the
  command reads nothing, and `exec` warns when something is piped in. It is not sent unasked, because
  fleet would eat the input of a `while read` loop around it.
- Some profiles stop early in a shell that is not interactive (Ubuntu's `~/.bashrc`). What they set
  after that point is missing with `--login` too.
- `--login` runs the profile of the agent's user. On a server where others can change that file, don't
  use it.
- These options stand before the server or after a quoted command.
- They need an agent of this release or later. An older one is not sent the command. `--env` works with
  older Linux and macOS agents too. Windows servers run commands through `cmd.exe` and take only
  `--stdin` and `--env`.

A command killed by a signal is reported as such: `killed by signal 15 (SIGTERM)`, with exit code 128
plus the number and `"signal": "SIGTERM"` in the JSON. SIGKILL is often the kernel, out of memory.
`pkill -f name` also matches the shell of its own command line, and kills it; write `pkill -f '[n]ame'`.

### Structured execution

For anything a script or agent will parse or gate on, use the structured flags:

```bash
fleet exec web-01 "systemctl is-active nginx" --json     # {stdout, stderr, exit_code, duration_ms, …}
fleet exec web-01 "./migrate.sh" --timeout 5m --retry 2 --backoff 2s
fleet exec web-01 "rm -rf /tmp/cache" --dry-run          # prints "would run: …" and exits
fleet exec web-01 "./deploy.sh" --propagate-exit         # exit with the remote command's code
fleet exec web-01 "./deploy.sh" --idempotency-key v3-2026-06-11   # cached result on retry
```

`--json` emits a structured result: `stdout`, `stderr`, `exit_code`, `duration_ms`, `timed_out`,
`signal` (when one killed the command) and `agent_error`, plus `on_fail` with the outcome of an `--on-fail` command that ran. `--timeout`
aborts a hung command (reported as `timed_out`, whichever side notices the deadline first) and
keeps the output it had printed; `--retry`/`--backoff` retry failures that
certainly never reached the server (it could not be reached, the SSH handshake failed, a
reverse agent was not connected, the daemon was busy) and never a command that ran or might
have: if the connection drops while the command runs, exec fails with "may have run; check
before retrying" instead of running it again; `--dry-run` previews; `--propagate-exit` returns the remote exit code (a code above 255 becomes 1); and
`--idempotency-key KEY` returns the cached result for `KEY`, with its exit code, instead of
re-running. A result is kept for an hour, a retry waits for a run of the same key that is still
going, and a run that never reached the server is not cached.

Quote the remote command or put `--` before it. An option of fleet inside an unquoted command, as in
`fleet exec web-01 docker ps --all`, is refused, because fleet can't tell whose it is.
A command that starts something in the background (`./server &`) returns about 2 seconds
after its shell exits; the background process keeps running, but output it writes after
that is not collected, so redirect it (`nohup ./server >/var/log/server.log 2>&1 &`) or use
`fleet job run` to keep and follow it. Output too large for one reply (over 16 MiB) is
trimmed and ends with `[output truncated: exceeded 16 MiB limit]`.
The safety flags (`--secret`, `--guard`, `--confirm`, `--require-approval`) are covered under
[Operating safely and unattended](#operating-safely-and-unattended).

Fan-out runs (`--all`, `--group EXPR`) execute on up to 16 servers at once; `--parallel N`
changes that (`--parallel 1` runs one server at a time). Output is still printed per server in
the same order as a sequential run. A fan-out exits non-zero when any server failed (blocked by
policy, unreachable, timed out, or a non-zero exit); with `--propagate-exit` the first non-zero
remote exit code, in target order, becomes the exit status. With `--json` the array lists every
target: servers where the command did not run carry `"status"` (`blocked`, `staged`, `dry-run`
or `cached`) and, when blocked, `"error"`; in `--json` mode only a policy block makes the exit
status non-zero, and informational notes go to stderr so stdout stays valid JSON. A `--group`
that matches no server is an error.

```bash
fleet exec --group role=web --parallel 32 -- "systemctl reload nginx"
fleet exec --all --json -- uptime | jq '.[] | select(.status == null) | .server'
```

## Services

Track services you care about:

```bash
fleet service add web-01 nginx.service --log /var/log/nginx/access.log --critical
fleet service list web-01
```

Control them on Linux agents:

```bash
fleet service start web-01 nginx.service
fleet service restart web-01 nginx.service
fleet service stop web-01 nginx.service
```

## Logs

Read a tracked log live:

```bash
fleet service logs web-01 nginx.service
```

Follow a log:

```bash
fleet service logs web-01 nginx.service --follow
```

Ctrl-C ends a follow; a second one ends the command at once.

Tailing reads backwards from the end of the file, so it stays fast on multi-gigabyte logs, and
line numbers are exact. Following resumes each poll from a cursor on the agent, so only newly
written bytes are read and no line is lost or repeated during bursts; a truncated or rotated
file is detected and read again from its start. (Agents older than this release are still
followed the previous way: a fresh tail each poll.)

Read the controller-cached copy:

```bash
fleet service logs web-01 nginx.service --cached
```

The aggregated cache is useful when:

- you want a quick local tail in the dashboard
- the service was already observed earlier
- you want bounded local retention instead of permanent raw log hoarding

## Metrics

Collect a live snapshot:

```bash
fleet server metrics web-01
```

The daemon also polls metrics on a schedule (`runtime.metrics_poll_interval`, default `1m`) and
feeds alert evaluation. A server counts as offline after 2 failed polls in a row and as back online
after 2 good ones. Each cycle collects from up to 16 servers at once with a 20-second limit
per server, so a hung agent can no longer stall the poller. Every sample is kept as history
(used by the dashboard's sparklines) for 30 days; the daemon prunes older samples hourly.

A reading the agent could not take is shown as unavailable (`-`), not as zero, and neither raises
nor clears an alert.

## Alerts

View alerts:

```bash
fleet alerts
fleet alerts --server web-01
fleet alerts --severity critical
```

Acknowledge or suppress them:

```bash
fleet alerts ack <alert-id>
fleet alerts suppress <alert-id> --for 6h
fleet alerts unsuppress <alert-id>
```

An acknowledged alert stays acknowledged while its condition holds, and opens again when it gets
worse.

Current alert coverage includes:

- metric thresholds
- metrics collection failures
- Slack/webhook [notifications](#notifications) for critical alerts, through targets subscribed to the
  `alert` event (desktop pop-ups are paused until a dependency-free native implementation lands)
- suppression windows and cooldown reminders

An alert opens when a reading reaches a limit:

| Reading | Warning from | Critical from |
|---|---|---|
| Processor | 80% | 90% |
| Memory | 85% | 95% |
| Disk | 85% | 95% |

Change them in `config.toml` (`fleet config edit`) or, in the apps, under Settings, *Warnings*. What you leave out
keeps the value above. A warning can't be higher than critical.

```toml
[alerts.disk]
warning = 80
critical = 92
```

`alert_notify_cooldown` in the section `[runtime]` says how soon an alert that stays open is sent again (`6h`; `0s`: only
once). A running daemon uses the new values at once.

## Firewall and Ports

These flows are Linux-first today.

```bash
fleet firewall status web-01
fleet firewall enable web-01
fleet firewall add web-01 "allow 443/tcp"
fleet port list web-01
fleet port open web-01 443
fleet port close web-01 443
```

`port list` and `firewall status` show the ports that are open for inbound traffic (`ALLOW` and
`LIMIT` rules; lists are expanded, and ranges of up to 1024 ports). `port close` removes every ufw
rule for exactly that port, whatever its protocol, source or address family. When a list or range
rule still opens the port, it fails and names that rule. A change that was made but whose result
could not be read back is recorded in the audit log as made, with the error.

On unsupported platforms, the agent returns typed unsupported-capability errors instead of pretending success.

### Agent-lockout check

Every command that can block traffic first reads the server's rules and refuses if the change would
cut fleet off from the agent. The check covers `firewall enable`, `firewall add`, `port close`, the
firewall settings in `template apply`, and `fw enable --safe`. The refusal names the command to run
first, and both the refusal and any override are written to the audit log:

```bash
fleet firewall enable web-01
# refusing to enable the firewall on web-01: port 2222/tcp, which fleet uses to reach the agent,
# is not allowed by the rules that would be in force ... Run this first, then retry: fleet port open web-01 2222
fleet port open web-01 2222
fleet firewall enable web-01
```

- **Direct mode:** the agent's port must be allowed for inbound TCP, ahead of any rule that may block
  it. That is the server record's `port` or, behind port forwarding, the port the agent really listens
  on; `--json` output then has the recorded one as `record_port`. fleet parses the rules in the order the firewall
  applies them: ufw's from `ufw show added` (active or not), iptables' `INPUT` chain, the nftables
  chain fleet manages, and firewalld's zones (the zone that takes the controller's connection, by
  its source or interface, or every active zone when fleet cannot tell).
  - **Counts as blocking:**
    - a deny, reject or limit on the port, or on a range or list including it;
    - a block of all traffic from an address or on an interface;
    - a jump to another chain;
    - a service name fleet does not resolve;
    - any line it cannot read.
  - **Allowing it only for your controller is fine, and safer:** `ufw allow from 203.0.113.7 to any port
    2222`, an allow for the controller's network, or one only on the interface its connection arrives
    on (`ufw allow in on tailscale0 to any port 2222`). While the check runs, fleet is connected to the
    agent port, so it lists the server's connections to it (`ss`, or `netstat`) and `ip addr`. That
    shows where the server sees fleet coming from (after any NAT) and on which interface. A restricted
    allow is confirmed when every connection to the agent port matches it. A block that matches none
    of them, such as a blocklist entry for some other host, does not stand in the way.
  - An allow for one address family counts only for that family, and one on an interface only when
    the server's route back to the controller uses that interface.
  - **Not enough:** an allow for some traffic that does not include the controller's connection, one
    fleet cannot check (it could not list the connections, or the rule uses a named set or a rate
    limit), or one only outbound or for forwarding. The refusal names that rule and the address the
    server sees fleet connecting from.
  - `port close` on the agent port is refused.
  - `firewall add` refuses deny, reject or limit rules on the agent port, and any rule it can't read.
  - Some agent versions accept rules that block by address without naming a port; the current agent
    does not. Such a rule goes through only once the agent port is allowed ahead of it.
- **Reverse mode:** the agent dials out and listens on no port. Enabling must keep established/related
  traffic accepted (ufw's stock `before.rules` does) and outgoing traffic allowed: ufw `out` rules
  that deny, reject or limit, and firewalld policies or direct rules for outgoing traffic that may
  block the agent's connection, are refused.
- **Fail closed:** if fleet can't read the state, it refuses.
- **Override:** `--force-i-have-console` skips the refusal. It is only for a person with out-of-band
  console access who accepts losing the agent, never for scripts or AI agents. Under any `--token` /
  `FLEET_TOKEN` it is refused, and the web console's Control view does not offer or accept it.

`fleet fw` drives nftables, iptables, firewalld or ufw directly:

```bash
fleet fw status web-01
fleet fw allow web-01 2222/tcp
fleet fw enable web-01 --safe            # human summary; add --json for JSON only
```

`fw enable --safe` runs the same check, so in direct mode the refusal names
`fleet fw allow web-01 2222/tcp`.

- **nftables and iptables:** established/related and loopback traffic are accepted before the drop
  policy.
- **IPv6:** the nftables rules cover it and accept ICMPv6. With iptables, `enable` does the same in
  ip6tables: it accepts loopback, established/related and ICMPv6 and then drops. The agent port must
  be allowed there too, which `fw allow` does along with iptables. Where ip6tables can't be used, the
  output warns that IPv6 is not filtered.
- **firewalld:** can be enabled from a stopped state. The agent port is read from the offline permanent
  config, and `fw allow` writes it there with `firewall-offline-cmd`. `fw allow` never runs
  `firewall-cmd --reload`.
- **Self-revert timer:** armed before the change, using `systemd-run`, or `setsid` where systemd isn't
  available.
  - After `--undo-after` seconds (default 60, at least 30) it restores the earlier state unless you
    cancel it.
  - Nothing cancels it automatically. The summary prints the cancel command, for example
    `fleet exec web-01 'systemctl stop fleet-fw-safe-revert-….timer'`. It is also printed when fleet
    could not confirm that the timer was armed.
  - Cancel it once `fleet server reconnect web-01` succeeds.
- **What the undo restores:** the policy, and only the rules this run added. When the policy already
  dropped traffic before the run, the undo changes nothing.
- **What it can't restore:**
  - changes made by anyone else in the meantime;
  - ufw rules, which stay in ufw's config;
  - firewalld zone changes.
- **Persistence:** nftables and iptables changes aren't persisted, so a reboot also drops them.

## Tags and Groups

Label servers with `key=value` tags and target the matching set with `--group`:

```bash
fleet tag web-01 role=web env=prod      # set tags (an empty value, key=, deletes it)
fleet tag web-01                        # show one server's tags
fleet tag --list                        # all servers and their tags
```

A *group expression* is one or more `key=value` pairs joined by commas (AND): `role=web` or
`role=web,env=prod`. Many commands accept `--group EXPR` to fan out across the matching
servers — `fleet exec`, `fleet run`, `fleet health`, `fleet top`, `fleet agent update`, and
`fleet file diff` among them.

## Fleet Health and Observability

Get a per-server health view across the whole fleet:

```bash
fleet health                     # table: offline, no-swap, disk-full, reboot, clock-skew, high-load
fleet health --json              # machine-readable report
fleet health --group role=web --watch --disk 90 --load 1.5
```

A reading that could not be taken (no `/proc` or `df` on the server, for example) is reported as the
problem `unknown`, and `--json` lists the readings in `unknown` (`swap`, `disk`, `reboot`, `load`,
`clock`). Such a server is not counted as healthy. A `--group` that matches no server is an error.

A live resource table and a single-server checklist:

```bash
fleet top                        # live CPU/mem/swap/disk/load across servers (--once for one frame)
fleet top --group role=web       # only the servers matching a tag expression
fleet doctor web-01              # agent/ports/disk/swap/reboot/clock checklist (--json)
```

`top` reads swap from the agent's metrics snapshot (agents older than this release fall back to
`free -b`), shows `-` for a reading it does not have, and does not write an audit entry per refresh.
`doctor` exits 1 when a check fails, and says `unknown` when it cannot tell whether a reboot is needed.

A machine-readable snapshot of the fleet (hostname, IPs, OS, resources, ports, services, tags),
cached under `data/inventory.json`:

```bash
fleet inventory --json
fleet inventory --refresh        # re-probe every server and rewrite the cache
```

Structured systemd control and journal access for any unit:

```bash
fleet svc status web-01 nginx.service --json
fleet svc restart web-01 nginx.service
fleet journal web-01 --unit nginx.service --since 1h --grep error
fleet journal web-01 --unit nginx.service --follow
```

`svc status` exits 1 when the unit does not exist or its state cannot be read; with `--json` it still
prints the state first, with systemd's `load_state`.

For `journal`:

- `--since` takes how far back to start, with a unit (`30m`, `1h`, `2d`, `1h30m`), or anything
  journalctl accepts (`'2026-01-31 08:00'`, `yesterday`). A bare number is refused.
- `--grep` keeps the lines that contain the text, in any case, anywhere in the printed line: time,
  host, program or message. `-n` counts matching lines. The search goes through the unit's newest
  20,000 entries (more when `-n` is larger) and says so when it stopped there.
- `--follow` resumes from journalctl's cursor on every poll, so bursts are not truncated and nothing
  is printed twice. Ctrl-C ends it.

Capture a config baseline and detect drift later:

```bash
fleet drift capture web-01 --paths /etc/ssh/sshd_config,/etc/fstab
fleet drift web-01               # report what changed since the baseline
```

| Exit status of `fleet drift` | Meaning |
|---|---|
| 0 | Nothing changed. |
| 1 | A file changed or is missing. |
| 2 | It could not be checked: the server was not reachable, there is no baseline, or a file is `unknown` (see below). No `drift` notification is sent. |

A baseline has the content of each file, its owner, group and permissions, and, if the path is a link,
where it leads. A change of any of them is drift, and is said in words (`belongs to www-data now, not to
root`). A baseline from v2.7 or older has only the content; `drift` says so, and a new capture adds the
rest.

Whoever can write to a folder decides what a name in it leads to. So a link is followed only when
nobody but root and the agent's user can have made it or can put another one in its place. Capture
refuses any other: name the file itself. When a captured file has become such a link, that is the
change that is shown, and what it leads to is not read. An agent of v2.7 or older can only be sure of files in
folders that nobody else can write to, like `/etc`; others are `unknown` until it is updated.

Files that are large or not text are compared by their SHA-256, computed on the server. If an older
baseline holds only part of such a file, `drift` says so: capture it again.

### Notifications

Send fleet events to Slack or a webhook:

```bash
fleet notify add slack https://hooks.slack.com/... --on offline,alert,job-failed,drift
fleet notify list                       # scheme and host only; --show-urls prints the full URLs
fleet notify test --event offline
```

| Event | Sent when |
|---|---|
| `offline`, `online` | A server stops answering (2 failed polls in a row), or answers again. At most one `offline` per server every 30 minutes. |
| `alert` | A critical CPU, memory or disk alert opens. While it stays open and is not acknowledged, it is sent again at most once per `runtime.alert_notify_cooldown` (default `6h`). The limits are in `[alerts]` of `config.toml`. |
| `job-failed` | A tracked background job fails or is lost. |
| `drift` | `fleet drift` finds a change. |
| `destructive` | A destructive command succeeded (see below). |

A webhook URL is a credential: whoever has it can post to the channel. That is why `notify list` shows
only its scheme and host. `notify rm` takes the number from that list or the exact URL.

The `destructive` event fires after a destructive CLI command succeeds (for example
`server remove`, `file rm`, firewall changes, `secret` changes, `sync`, `key rotate` or setting
tags). The message names the command, the target server and the operator, never other
arguments. `exec`, `ssh` and `job run` do not fire it. Destructive actions in the web console do.

Targets on loopback, private or link-local addresses, and on `100.64.0.0/10` (carrier-grade NAT, also
used by Tailscale), are refused unless added with `--allow-internal` (for a webhook receiver on the
controller's own network); cloud metadata and credential endpoints stay blocked either way.
Re-adding a target replaces its events and this setting.

A delivery that fails with a connection error or status 429 or 5xx is tried again after 1 and 3
seconds. One that still fails is written to the audit log as `notify.failed`. Deliveries use the proxy
from `HTTPS_PROXY` / `HTTP_PROXY`.

**Signed webhooks.** With a secret, the receiver can check that a message came from this controller:

```bash
fleet notify add webhook https://ops.example.com/fleet --on alert,offline --signing-secret-file ./hook.secret
```

The file (`-` for standard input) holds at least 16 characters. The secret is kept in `notify.json`,
readable only by you, is never printed, and stays when you re-add the target without the flag. Slack
targets can't be signed. Every delivery then has two headers:

- `X-Fleet-Timestamp`: when it was sent, in Unix seconds.
- `X-Fleet-Signature`: `sha256=` and the hex HMAC-SHA256, keyed with the secret, of the timestamp, a `.`
  and the exact request body.

The receiver computes the same HMAC, compares the two in constant time, and refuses a timestamp more
than a few minutes old.

## Operating Safely and Unattended

Fleet provides guardrails so a script or AI agent can make changes without a human on every
keystroke, while keeping a constrained credential from doing more than intended.

### Scoped RBAC tokens

Mint a token scoped to a set of servers (or a tag group) and a list of commands, then present
it with `--token <id>` or the `FLEET_TOKEN` environment variable:

```bash
fleet token create --name deploy --group role=web --allow exec,service --destructive --expires 90d
fleet token list                 # IDs are shown as a short prefix only
fleet token revoke <id>

FLEET_TOKEN=<id> fleet exec web-01 "./deploy.sh"
```

`--config-dir` and `--token` must come before the command name, once each: `fleet --token <id> exec
web-01 uptime`. Anywhere else they are refused, with or without a token.

A token's name starts with a letter or digit, uses letters, digits, `.`, `_`, `-` and single spaces (at
most 64 characters) and is unique. `token revoke` takes the ID prefix `token list` shows, the name, or the
secret itself.

Token flags: `--servers` (named servers), `--group EXPR` (tag scope), `--allow` / `--deny`
(top-level commands), `--allow-secret <name>` (repeatable — secrets this token may inject),
`--read-only-default` (deny non-read commands unless allowed), `--destructive` (permit
destructive operations), `--expires` (when it stops working: `12h`, `30d`; without it, never) and
`--kind` (`person`, `script` or `agent`, only shown in lists). An expired token is refused everywhere,
and what it asked for can no longer be approved. Enforcement is **controller-side and fails closed**: a server-scoped
token may run **only** an in-scope server command or a small set of safe local commands —
anything else (controller management like `config`/`key`/`backup`, interactive multi-server
UIs, fan-out reads, or cross-server transfers it can't fully vet) is denied, it can never mint
or modify tokens, and it can inject **only** the secrets in its `--allow-secret` list (an
unscoped admin token is unrestricted). Token IDs are stored hashed at rest.

- Running a command counts as destructive, so a token that uses `exec` needs `--destructive`.
- `--deny` covers only the command it names. Commands that do the same thing are separate: deny `fw`
  as well as `firewall`, `svc` as well as `service`, and `ssh`, `cron`, `guard` and `job` as well as
  `exec`.
- `--read-only-default` also refuses the changing parts of commands that mostly read: `port open` and
  `port close`, `drift capture`, and `alerts ack`, `suppress` and `unsuppress`.
- A server-scoped token can never run `server add` or `server remove`, and no scoped token can run
  `audit`, edit a file interactively, open the web file manager (`file ui`) or send an agent of its own
  with `server bootstrap --agent-binary`.
- A token that is revoked, or whose time is over, also ends what goes on for long: `tunnel`, `sync`, `ssh`, `top`,
  followed logs, `dashboard`, the file managers and a console that was started with it.

A scoped token also cannot use the controller's own files as the local side of a command: the
configuration directory (token store, secrets, policies, server records), private keys,
`known_hosts`, data, logs and databases, the backups of all that wherever they are, and what `fleet config
restore` has put aside are refused as a source or destination for `file
upload`/`download`, `sync`, `service logs --export`, `exec --script/--secret-file`, `file edit --content/--edits` and the key
files of `server add`, `bootstrap` and `remove`, as is a
directory tree that contains them. So are the dot-files and dot-folders of your home directory and the
folder of the `fleet` binary, and what the system shows of running programs (`/proc`, `/dev/fd`; for standard
input use `-`). Nothing is written where something is started from: folders in `PATH`, `~/bin`,
`~/go/bin`, start-up and autostart folders, and the settings and program folders of the system. That stops, for example, uploading the controller key to an
in-scope server or downloading over `tokens.json`. What counts is the file or folder that was really
opened, so a link that is put in the way in the meantime does not help. Refusals are audited as
`rbac.denied`.

Tokens bound what an automation — an AI agent, a CI job — can do **through `fleet`**. They are
not an operating-system security boundary: a process running as the same OS user as the
controller can read its key files directly, drop the token, or point `--config-dir` at a
directory of its own. To contain an agent you do not fully trust, run it as a separate OS user
that cannot read the controller's configuration directory, and give it only the `fleet`
invocations it needs, for example through a wrapper or `sudo` rule. The wrapper should pass both
`--config-dir` and `--token` first, put the caller's arguments after the command name, and set
`FLEET_CONFIG_DIR` and `FLEET_TOKEN` too.

### Named secrets

Store credentials by name (never echoed) and inject them per-command as environment variables;
exact copies of the value are masked in stdout, stderr and the audit log:

```bash
fleet secret set deploy_key                    # asks for the value, without showing it
fleet secret set deploy_key --value-file ./key # or from a file ('-' = standard input)
fleet secret set deploy_key --generate 40      # or a random one
fleet secret list                              # names and creation times only
fleet secret rotate deploy_key --length 40
fleet secret rm deploy_key

fleet exec web-01 "./deploy.sh" --secret DEPLOY_KEY=@deploy_key
fleet exec web-01 "./deploy.sh" --secret-file DEPLOY_KEY=./key   # from a file ('-' = standard input)
```

`VAR=@name` resolves a stored secret into `$VAR`. `VAR=literal` injects a literal, but like `secret set
--value` it puts the value on your command line, where other users of the machine can read it; both
warn about that. One line ending at the end of a file or of standard input is removed. Each stored value is
encrypted and tied to its name, so a value copied to another name in `secrets.json` is refused. A
store from before encryption is encrypted the first time it is read; older backups still hold the plain
values.

The variable
is set in the environment of the whole remote command (every part of `a; b`, pipelines and
subshells), and agents with the `exec.env` capability receive it outside the command line, so the
value never shows up in the remote process list. Older Linux/macOS agents get an
`export VAR='…';` prefix instead, with a warning; older Windows agents refuse `--secret` with an error
asking for an agent update.

Redaction patterns mask what looks like a credential in the output of `exec`, `job logs`, `run` and
`guard` / `confirm` / `revert`, and in audited commands:

```bash
fleet policy set redact-pattern 'AKIA[0-9A-Z]{16}' 'ghp_[A-Za-z0-9]{36}'   # one regex per argument
fleet policy set redact-pattern ''                                       # clear them
fleet policy set redact-defaults on                                      # the built-in patterns
fleet policy show
```

Each argument is one pattern, commas included, and setting patterns replaces the stored list. The
built-in patterns cover `KEY=value` and `key: value` for names such as `password`, `token` or
`api_key` (also quoted and in JSON), private keys, AWS key IDs, JWTs, bearer tokens and passwords in
URLs. **Redaction is a guard rail that works as well as its patterns, not a security boundary:** a
command that encodes or splits a value prints it unmasked. The output of `logs`, `journal`, `ssh` and
the file commands is **not** masked.

If the stored policy (`policy.json`) can't be read, `exec` and `run` refuse to start. Confirming or
reverting a guard still goes on, but its output is withheld.

### Audit trail

Every state-changing action is appended to a hash-chained audit log (`logs/_audit.log`), readable
with `fleet logs` and shown in the dashboard's **Ops** view. Its `--server` and `--service` filters
match an entry's target exactly, `--search` finds text in any field, and `--last 12h` keeps only
the entries of that period. Alongside server, file, key and
config changes it records:

- `exec.run.start` and `exec.run` — each remote command per server, before it runs and after, with its
  exit code, `timed_out=true` or the error (secret values appear only as `VAR=@name`; `on_fail=true`
  marks `--on-fail` runs)
- `job.run.start`, `job.run`, `cron.add`, `cron.rm`, `guard.arm`, `guard.confirm`, `guard.revert` — jobs,
  cron changes and guards; the cron and guard actions have a `.start` entry too
- `playbook.run`, `playbook.exec`, `playbook.file`, `playbook.undo`, `playbook.answer`, `playbook.result`,
  `playbook.end`, `tunnel.open`, `tunnel.connect` — a playbook or tunnel does not start when its entry can't be
  written. For the steps that are not commands, `playbook.exec` says what they did (`does="package nginx
  installed"`)
- `playbook.stage`, `playbook.approve`, `playbook.reject`, `playbook.cancel`, and `playbook.create`, `playbook.save`,
  `playbook.delete`, `playbook.addfile` for changes of the playbooks themselves
- `approval.stage`, `approval.approve`, `approval.reject` — the approval id and command
- `cmd-policy.set`, `policy.set` (the redaction pattern count only)
- `secret.set`, `secret.rotate`, `secret.remove` — the secret's name, never its value
- `token.create`, `token.revoke` — the token name and its short display id, never the full id
- `notify.add`, `notify.remove`, `notify.failed`, `automation.set`, `automation.remove`
- `config.set`, `config.export`, `config.import`, `config.backup`, `key.rotate`, `key.migrate` and their
  `.failed` or `.start` entries
- `server.enroll_token`, `server.host_key.pinned`, `server.host_key.replaced`, and `server.reverse.*` for
  reverse agents (connected, refused, enrolled, given a new key, replaced, disconnected)
- `firewall.enable.attempt`, `port.open.attempt` and their `.failed` entries; a change whose result could
  not be read carries `outcome=` and `error=`
- `file.download.failed`, `file.upload.failed`, `file.copy.failed`, `file.delete.failed` (and other
  `*.failed` file actions) for refused or failed attempts
- `webui.command` and `webui.terminal` — what the web console ran, refused or cancelled, and when a
  shell ended

Check that the log is as fleet wrote it:

```bash
fleet audit verify             # exit 1, with the problems, when the log is not intact
fleet audit verify --json
fleet audit reseal             # after you reviewed a problem: accept the log as it is now
```

`verify` checks the hash chain and the head record `logs/_audit.log.head`, which holds the number of
entries and the last hash. It finds entries that were edited, reordered, removed or cut off. A half
written last line, after a crash or a full disk, is moved to `logs/_audit.log.torn`, and logging goes on.

The log is **corruption-evident, not tamper-proof**: the chain uses no key, so someone who can write to
the config directory and rewrites the log and its head record together is not detected. Ship the log to
another machine if you need more than that.

### Dead-man's-switch (auto-rollback)

Run a risky change behind a detached, server-side timer that auto-reverts unless you confirm in
time — so a botched firewall or sshd change can't lock you out:

```bash
fleet guard web-01 "ufw default deny incoming && ufw reload" \
  --revert-after 2m \
  --revert-cmd "ufw default allow incoming && ufw reload"
fleet confirm <id>               # keep the change (cancels the revert)
fleet revert  <id>               # undo it now
```

- **The revert is armed first, and the countdown starts then.** If it can't be armed, the risky command
  does not run. A risky command that takes longer than `--revert-after` is reverted while it runs.
- **It survives a reboot on systemd servers.** The timer is a unit,
  `/etc/systemd/system/fleet-guard-<id>.timer`; after a reboot it fires `--revert-after` after boot.
  Without that, fleet falls back to a transient timer or a background process, warns, and the revert is
  lost if the server reboots first.
- **A failed risky command exits 1 and leaves the revert armed.** The error says so. Still run `fleet
  confirm` or `fleet revert`.
- `fleet confirm` fails (exit 1) when the revert has already fired. `fleet revert` after that runs
  nothing.
- The state of a guard is kept on the server in `/var/lib/cenvero-fleet-agent/guards/<id>/`.

The command policy (`fleet cmd-policy`) applies to the `--revert-cmd` as well as to the risky
command: the revert runs on the server too, so a denied command cannot be passed as the undo.

`fleet exec ... --guard` is a lighter check: it refuses commands that could lock the controller
out of the server (downgrade to a warning with `--guard-warn`).

### Command policy and approvals

Deny or confirm-gate dangerous commands fleet-wide, and stage commands for human sign-off:

```bash
fleet cmd-policy set deny "rm -rf /,of=/dev/sd*"     # substring, or glob when * / ? present
fleet cmd-policy set confirm "reboot,shutdown*"
fleet cmd-policy show

fleet exec web-01 "reboot" --confirm           # required for a confirm-flagged command
fleet service restart web-01 nginx --confirm   # the same for services, ports, firewalls and templates
fleet exec web-01 "./deploy.sh" --require-approval   # stage instead of running
fleet approvals list
fleet approve <id>                             # review, confirm and run it; or: fleet approvals reject <id>
```

A pattern matches anywhere in the command, whatever its spacing and quoting. The policy covers `exec`,
`job run`, `cron add`, `guard` (with its `--revert-cmd`), playbook steps of every kind, `chmod` from the file
managers, and changes of services, ports, firewalls and templates, wherever they are made: on the command line, in the
web console or in the apps. For these it looks at the command they come down to:

| Change | Command the patterns are tried on |
|---|---|
| `service` and `svc` | `systemctl stop nginx` |
| `port open`, `port close` | `ufw allow 443`, `ufw --force delete allow 443` |
| `firewall enable`, `disable`, `add` | `ufw --force enable`, `ufw disable`, `ufw deny 8443/tcp` |
| `fw allow`, `fw enable` | the command for the firewall that is there, such as `ufw allow '443/tcp'` or `systemctl enable --now firewalld` |
| `template apply` | all of the above that the template does, before any of it is done |

`--confirm` agrees to what the policy asks about. In the apps, a yes to their question is the same.

While there is any pattern, of either kind, no shell is opened: `fleet ssh`, `s` in `fleet dashboard`, the
Terminal view of `fleet console` and the terminals of the apps are refused for every server, since what is typed in a shell cannot
be checked. Run single commands with `fleet exec`, or clear both lists (`fleet cmd-policy set deny ''`, and the same for
`confirm`) to open shells again. For `--script` and `--stdin` it also looks at the
text of the script and of the input, as `--guard` does.

**It is a guard rail against mistakes, not a security boundary.** The controller checks it before it
sends a command; the agent enforces nothing, and a command written to avoid the patterns gets past them.
Use a separate account or a [scoped token](#scoped-rbac-tokens) to limit what someone may do. If
`cmd-policy.json` is damaged or has no pattern lists, commands are refused until you fix it.

`--require-approval` stages the command together with its exec options (`--timeout`, `--retry`,
`--backoff`, `--guard`, `--confirm`, `--on-fail`, `--idempotency-key`, and secrets as
`VAR=@name` references — a literal `--secret` value is refused, so no secret value is written to
`approvals.json`), and records who staged it. A `--script` (up to 256 KiB) is staged with its text, which
`fleet approve` shows in full and then runs, whatever has become of the local file. `--stdin` can't be
staged; only a registered server can be staged.
`fleet approvals list` shows every staged option. `fleet approve <id>` first prints the full
request — server, command, every option, who staged it and when — and asks for confirmation.
Anything in the staged text that would not display as itself (control characters, carriage
returns, bidi overrides, zero-width characters, invalid UTF-8) is shown escaped, with a warning,
so a staged command cannot pose as a different one on the approver's terminal
(without a terminal, pass `--yes` after reviewing it). It then runs the command once, through the
normal `fleet exec` path, so cmd-policy, guard, redaction, audit and RBAC apply again at run
time. The outcome is recorded on the approval (`executed` or `failed`, with the exit code) and
shown by `fleet approvals list`, with who approved it. A scoped RBAC token cannot approve. A request
is refused if the token that staged it has been revoked, or if its server name now points to another
address.

## Playbooks

Apply a multi-step change as a playbook. A step runs a command, or puts a package, a service or a file
into a state, installs updates, restarts the server, waits or asks. What is done already is left alone,
and with `--on-fail rollback` a failed step undoes what the steps before it changed. The file is described in
[Playbooks](playbooks.md).

```bash
fleet playbook new "Web server" --from web-server           # begin with a starter
fleet run deploy.yaml --group role=web --dry-run            # print the resolved plan
fleet run deploy.yaml --group role=web --trial              # ask the servers what would change
fleet run deploy.yaml --group role=web --on-fail rollback   # apply transactionally
fleet run deploy.yaml web-01                                # a single named server
fleet run deploy.yaml --all --at-once 25% --set version=4.12
fleet playbook runs                                         # what was run, and what came of it
```

Targets resolve from a positional server, else `--group EXPR` or `--all`, else the playbook's own `hosts`
expression.

- A key fleet does not know, in the playbook or a step, is an error, so a misspelled `rollback:` can't
  go unnoticed.
- A `check` that gives no answer (it timed out, or the server could not be reached) fails the step; its
  `apply` does not run.
- Steps go through the command policy. `--confirm` allows the ones it marks confirm-required.
- `--require-approval` stages the run for `fleet approve`. `--json` prints what happens as one JSON event a
  line.
- A playbook that asks needs a terminal, or `--yes`.

Existing Ansible playbooks run with `fleet ansible run`; see [Ansible Playbooks](ansible.md).

## Scheduled Jobs and Background Jobs

Manage cron jobs on a server:

```bash
fleet cron add web-01 --name nightly-backup --schedule "0 3 * * *" --cmd "/usr/local/bin/backup.sh"
fleet cron list web-01
fleet cron rm web-01 --name nightly-backup
```

Fleet escapes `%` in `--cmd` for cron, so write the command as you would in a shell. When the end
marker of a fleet block is missing from the crontab, `cron add` and `cron rm` refuse to change it.

Run and track detached background jobs (they keep running on the server independent of your
session):

```bash
fleet job run web-01 "./long-import.sh" --name nightly-import   # optional --name label
fleet jobs                                     # list tracked jobs (ID, NAME, server, status…)
fleet job status <id>                          # detects completion + exit code
fleet job logs   <id> --follow                 # stream captured output
fleet job wait   <id> --timeout 30m            # block until it finishes (see the exit status below)
fleet job run web-01 --script ./migrate.sh -- --from v1
fleet job run web-01 --secret PGPASSWORD=@db 'pg_dump -h db app > /backup/app.sql'
```

The optional `--name` label is shown in the `NAME` column of `fleet jobs` so a long-running
job is easy to recognize. Captured output goes to a `0600`, per-job unpredictably-named
logfile on the server (not world-readable).

- `--shell`, `--login`, `--script` and `--env` work as for [`exec`](#shell-scripts-and-input). The copy of a
  script stays on the server until the job ends.
- `--secret VAR=@name` gives the job a stored secret as an environment variable, under the same token rules
  as `exec`. `fleet job logs` hides exact copies of its value, as the secret is now: after a change, an
  old log can show the former value. The log file on the server is not changed; only the agent's user
  can read it.
- `fleet job wait` exits 0 when the job succeeded, 1 when it failed, 2 when it was lost or somebody stopped it in an app, 3 when it could not
  be waited for (no such job, or the server can't be reached) and 124 when `--timeout` passed while the
  job still runs. `--json` then has `"wait_timed_out": true`.
- `--confirm` agrees to a command that the [command policy](#command-policy-and-approvals) asks about.
- When the server can't start the job (it has neither `setsid` nor Perl, or it is a Windows server), `job run` fails
  with "nothing was started" and records no job. Macs use Perl.
- On systemd servers a job runs in its own unit, so it goes on when the agent restarts or is updated.
- `job logs` masks output with the same [redaction patterns](#named-secrets) as `exec`, and is refused
  when they can't be loaded. While patterns are set, `--follow` prints whole lines only.
- `job logs` shows up to 4 MiB and says when the start of a log is left out.
- `--poll` (`job logs --follow`, `job wait`) is at least `500ms`.

The [background helper](#background-helper) keeps checking running jobs, so `fleet jobs` shows a
finished job as `done` and a failed one fires the `job-failed` notification (once) without anyone
running `job status`. A check brings back only the last 512 bytes of the log (once the job's
process is gone, the server searches the rest of the log for the exit marker, so output a job's
leftover child writes afterwards doesn't hide it); `fleet job logs` reads the output itself. A
job that can never report back is marked **`lost`**, with the reason in `fleet job status`:

- its server was removed from the fleet;
- its log file is gone (deleted, or swept), seen on 3 checks in a row;
- no process on the server runs it any more although its log has no exit marker — the server
  rebooted, or the job was killed — seen on 3 checks in a row. Linux servers are asked through
  `/proc`, others through `ps`; a server that can't tell is never held against the job.

A job is not given up on within a minute of starting, and an unreachable server is retried, never
counted against its jobs. `fleet job wait` ends on a lost job with exit status 2, `fleet job logs
--follow` stops, a lost job fires `job-failed`, and lost jobs are pruned like finished ones.

**Job-log retention.** Detached-job logs are auto-deleted once they pass the configured
retention window (default `7d`) — the background helper (daily) or, while it runs, the daemon
(hourly) removes the finished and lost job records and their remote `/var/tmp/fleet-job-*.log`
files on each server, plus an mtime sweep that cleans up orphans. Change it any time:

```bash
fleet config set job-log-retention 30d         # keep job logs 30 days (7d/30d/12h… or 0=never)
```

The value needs a unit (`h`, `d`, `w`, …) and is at most 10 years. A bare number that an earlier
release stored still means days. A running daemon uses a new value at its next hourly run. Logs of
jobs that still run are kept.

It is also asked during `fleet init` (and offered to existing installs via `fleet adjust-init`).

## Port Tunnels

Forward a local (loopback-only) port to a host:port reachable from a server:

```bash
fleet tunnel web-01 5432:db.internal:5432      # localhost:5432 → db.internal:5432 via web-01
fleet tunnel web-01 8080:80                     # shorthand: target host = localhost on web-01
fleet tunnel web-01 15432:[fd00::2]:5432        # an IPv6 target goes in brackets
```

The tunnel runs until Ctrl-C. When the connection to the server is lost, it ends with an error.

## Agents

Check agent versions and roll out updates in a health-gated canary order:

```bash
fleet agent version --all                      # report versions, flag mismatches
fleet agent update --group role=web --canary 1 # update 1, health-check, then the rest
```

`--canary N` updates a small batch of `N` servers first and only proceeds to the remainder once
every canary agent has reconnected, answers, and reports the new version (it retries for up to
90 seconds while the agent restarts). Host health problems on a canary (no swap, high load, a
full disk, a pending reboot, clock skew) are printed but do not stop the rollout; add
`--strict-health` to also require a healthy host (a reading that is `unknown` then counts as a
failure). Servers that are already up to date are not used as canaries.

| Exit status of `agent update`, `sync-agent` and `update apply` | Meaning |
|---|---|
| 0 | Every server succeeded. |
| 1 | Nothing succeeded, or a canary failed. |
| 3 | Some servers were updated and some failed; the output names them. |

## Shell Integration

Store named shell scripts and load the latest into every new terminal:

```bash
fleet automation set deploy --file ./deploy.sh # or pipe via stdin
fleet automation list
fleet shell-init --install                     # append the loader snippet to your shell rc
fleet autocomplete install                     # cached tab-completion (no per-shell fleet fork)
```

`shell-init` writes fish syntax when `$SHELL` is fish; a stored script is loaded as it is, so for fish
it has to be fish code. `automation set` refuses an empty script. When `shell-init --install`,
`autocomplete install` or `fleet skill` changes a file you already have, the old version stays next to
it as `<file>.fleet-backup-<time>`.

`fleet autocomplete install` writes a completion file your shell loads **once** (a `_fleet`
function in zsh's `$fpath`, a fish completions file, or a sourced bash file) rather than
re-running `fleet completion` on every new shell. Completion includes **live server names** —
`fleet exec <tab>`, `fleet ssh <tab>`, `fleet file list <tab>`, etc. suggest the servers in
your fleet (with their address and transport mode).

## Templates

List and apply templates:

```bash
fleet template list
fleet template apply web-01 web.toml
```

The current template flow can:

- register tracked services
- perform service start/stop/restart actions
- enable or disable the firewall
- open ports
- add firewall rules

A key fleet does not know in a template is an error, and nothing is applied.

## Keys

Inspect and rotate controller keys:

```bash
fleet key fingerprint
fleet key export-pub
fleet key audit
fleet key rotate                     # shows the plan and asks; --yes skips the question
fleet key rotate --skip-unreachable  # leave out servers that can't be reached
fleet key rotate --catch-up          # only move servers an earlier rotation left out
```

### Moving to the post-quantum controller key

New installs use the hybrid post-quantum controller key `mldsa44-ed25519` (ML-DSA-44 + Ed25519,
OpenSSH's `ssh-mldsa44-ed25519`). `fleet init` also offers `ed25519` (classical); `rsa-4096` and `both`
are legacy and need `--accept-legacy-crypto`. Fleet can't load keys with a passphrase, so `init
--passphrase` is refused. An install made before it existed keeps its classical key until
you re-select: `fleet errors` says so, `fleet adjust-init` asks once, and `fleet key migrate` asks
at any time (`--yes` skips the question; an answer piped in has to be `1` or `2`).

```bash
fleet key migrate                    # choose the algorithm; choosing post-quantum starts the rotation
fleet key migrate                    # run again to resume / pick up servers whose agents were updated
fleet key migrate --retire-old-key   # optional: only the retirement step (it also happens by itself)
```

What it does, and does not do:

- generates `keys/id_mldsa44_ed25519` next to the current key; the current key is never deleted
- adds the new key to each direct-mode server whose agent advertises support for it, then tests a
  login with it; the old key stays authorized, and the controller offers both, until every server
  has the new key
- leaves a server with an older agent untouched and lists it under `pending_agent_update` — it
  keeps working on the old key until its agent is updated, and the next run (yours or the
  background helper's) picks it up
- does nothing to reverse-mode servers: they verify the controller's host key, which stays the
  existing (Ed25519 or RSA) key
- does not touch stored secrets: their encryption key still comes from the old key file, which is
  why that file must stay in `keys/` (and in backups) even after the old key is retired
- `fleet key rotate` is refused from the start of a migration until the old key is retired, and a
  migration does not start or go on while a rotation is unfinished
- a direct-mode agent installed on a post-quantum controller also gets a classical key at first, in case
  it can't use the new one yet; fleet records that as an unfinished migration, which then ends by itself

Retiring the old key is automatic. The first run that finds every server on the new key — every
server record readable, and every direct-mode server that uses the controller key accepting a
login with the new key alone — checks each server once more, removes the old key from their
`authorized_keys` and stops offering it. A run that leaves servers pending retires nothing; the
background helper's `key-migration` task re-runs the migration hourly while it is unfinished, so
the old key goes as soon as the last pending agent has been updated (or run `fleet key migrate`
yourself). `--retire-old-key` runs only the retirement step, under the same rule: it refuses while
any server still needs the old key. Long-running processes (the daemon) follow the change without
a restart.

What is post-quantum afterwards: the key exchange of every session with an updated agent
(`mlkem768x25519-sha256`), and the controller's login to direct-mode agents. Host keys are not yet. An
agent from 2.7.0 or older uses a classical key exchange and the classical key until you update it.

### Rotating the controller key

`fleet key rotate` replaces the controller key on every direct and reverse server. On a terminal it
shows what it will do and asks. It keeps a journal in `data/key-rotation.json`; a failure or Ctrl-C
rolls every server back, and if fleet itself is killed, the next `fleet key rotate` finishes that
rotation or rolls it back first.

A server that can't be reached stops the rotation before anything changes. When a key may be
compromised and one dead server must not keep it in use, add `--skip-unreachable`. A server left out
still trusts the retired key until fleet has moved it: the background helper does that once the server
is back, the next rotation does it too, and `--catch-up` does it right away. A reverse-mode server left
out has to be enrolled again.

The result (JSON) includes:

- `rotated_servers` — servers whose authorized keys were updated
- `verified_servers` — servers where the new key was confirmed working via a live test connection before the old key was removed
- `unreachable_servers` — servers left out by `--skip-unreachable`, with the reason
- `caught_up_servers` — servers an earlier rotation had left out and this one moved
- `warnings` — what needs a look although the rotation succeeded

For reverse-mode servers, the rotation flow is:
1. Sends the new controller host key to the agent (agent now trusts both old and new)
2. Promotes the new key files on the controller
3. Disconnects the reverse session — agent reconnects under the new key
4. Verifies reconnect succeeded within 45 s
5. Removes the old controller host key from the agent's trusted list

## Backup and Recovery

Create a timestamped backup of the entire config directory:

```bash
fleet backup
fleet backup --output /backups/fleet-$(date +%Y%m%d).tar.gz
fleet backup schedule day     # one every day by itself; week, off, --keep, --folder
```

The archive includes server records, keys, audit logs, and a consistent snapshot of the SQLite databases. Lock files, database journals and in-progress temp files are left out. Keep the archive private: it holds the controller's keys.

Restore from a backup. The restore refuses while the daemon or a web console in the background runs, so quit the Fleet app (it would start the daemon again) and stop both first:

```bash
fleet stop
fleet console stop
fleet config restore /backups/fleet-20260417.tar.gz
```

What a backup leads to outside of the config directory is listed, and what Fleet would do by itself comes back paused when the backup is not known to be of this controller. The archive is checked before anything changes. The config directory it replaces is kept as `<config-dir>.pre-restore-<time>`, and the command prints that path; delete it when you no longer need it. See [Backup and Restore](configuration-and-storage.md#backup-and-restore) for the limits and for databases outside the config directory.

After reinstalling the OS or moving to a new machine, re-attach fleet to an existing config directory:

```bash
fleet recover --from-dir /mnt/old-drive/.cenvero-fleet
```

`fleet recover` connects to the database and fails when it can't, verifies the config is readable, warns about paths in it that point outside the directory, and prints the exact `--config-dir` flag and `FLEET_CONFIG_DIR` export for your shell profile. `--db-backend`, `--db-dsn` and `--db-dsn-file` name another database for that check only; they are not saved. If the config was written by a different fleet version, it tells you which version to match before proceeding. Use `--skip-version-check` only if you know what you are doing.

## Config Migrations

After upgrading fleet, `fleet errors` may say that the controller config needs updating. Run:

```bash
fleet adjust-init
```

This walks through every pending change interactively:

- `[✕] removed field` — shows what was removed and why, cleans up the config entry
- `[+] added field` — prompts for a value for the new option

The config is saved and stamped with the current `init_version` when done. It is safe to run at any time, and it also repairs a config that other commands refuse because a required setting is missing.

## Dashboard

Launch the TUI:

```bash
fleet dashboard
```

The dashboard is a live operations console. It refreshes in the background every 5 seconds
(`+`/`-` change the interval, `p` pauses, `r` refreshes now); the header shows how old the data
is and keeps the last good snapshot on screen if a refresh fails. A server not seen for a few poll
intervals is marked stale (`◌`), and its services show their last known state. A reading the agent
could not take shows as `-` or "unknown" and leaves a gap in the graphs; it is never counted as 0. It fits any terminal from
80×24 up, works with the keyboard and the mouse, and stays readable on 256- and 16-colour
terminals and with `NO_COLOR`.

The dashboard picks a palette for a light or a dark terminal background by asking the terminal.
Inside tmux or screen the terminal can't be asked, so the dashboard assumes a dark background
unless `COLORFGBG` says otherwise. On a light terminal there, set `FLEET_THEME=light` (or
`FLEET_THEME=dark` to force the dark palette). The file manager (`fleet files`) always draws its
own dark background, so it looks the same on light and dark terminals.

Tabs:

- **Overview** — online/degraded/offline counts, alert counts by severity and state, fleet
  resource averages with p95, top CPU/memory/disk servers, open alerts, recent activity
- **Servers** — a sortable table (`o`/`O` or click a column header) with an incremental filter
  (`/`; words are ANDed, `tag=value` works); `enter` opens a detail pane with CPU/memory/disk
  history sparklines from the metrics history. The age of the metrics
  stands out when they are much older than the last contact, and a server whose clock is wrong is named
- **Services** — tracked services with the state fleet last read and, under READ, how long ago
- **Logs** (a scrollable, searchable log viewer), **Alerts** (`v`/`t` filter by severity/state),
  **Ops** (the audit trail)

When a server record can't be read, Overview and Servers show how many ("2 unreadable"), and Ops lists
them with the reason.

Actions re-run the same `fleet` binary, so RBAC tokens, cmd-policy, host-key pinning and audit
apply exactly as they do on the command line: `s` opens an SSH shell, `f` the file manager and
`L` follows a log (the dashboard suspends meanwhile); `c` reconnects a server, `R` restarts a
service, `m` collects metrics, and on the Alerts tab `a`/`z`/`u` acknowledge, suppress and
unsuppress (each asks for confirmation first). Press `?` for the full key reference.
