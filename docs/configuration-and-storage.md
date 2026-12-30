# Configuration and Storage

Cenvero Fleet is designed around local, operator-owned state.

The controller stores its working data inside the chosen config directory instead of pushing it into a hosted control plane.

## Default Layout

The default config directory depends on the platform:

| Platform | Default |
|---|---|
| Linux | `~/.cenvero-fleet` |
| macOS | `~/Library/Application Support/Cenvero Fleet` (an existing `~/.cenvero-fleet` keeps working) |
| Windows | `%LOCALAPPDATA%\Cenvero Fleet` |

`--config-dir <path>` or the `FLEET_CONFIG_DIR` environment variable picks another one.

Typical layout (shown for `~/.cenvero-fleet`):

```text
~/.cenvero-fleet/
├── config.toml
├── instance.id
├── keys/
│   ├── id_mldsa44_ed25519 ← controller key (post-quantum hybrid, the default)
│   ├── id_mldsa44_ed25519.pub
│   ├── id_ed25519         ← host key for reverse-mode agents (the controller key itself on an Ed25519 install)
│   ├── id_ed25519.pub
│   ├── known_hosts
│   ├── known_hosts.lock   ← serializes writers of known_hosts (bootstrap_known_hosts has one too)
│   ├── agents/            ← pinned public keys for reverse-mode agents
│   └── rotations/         ← archived key material from past rotations
├── servers/
├── templates/
├── playbooks/            ← playbooks made with `fleet playbook new` or in an app
├── logs/
│   ├── _aggregated/
│   ├── _audit.log
│   ├── _audit.log.head    ← how many entries the audit log has and the last hash (checked by `fleet audit verify`)
│   ├── _audit.log.lock    ← cross-process lock so concurrent fleet processes never fork the audit hash chain
│   └── helper.log         ← the background helper's output (rotated to helper.log.1 at 5 MiB)
├── alerts/
├── alerts.lock            ← serializes writers of the alerts
├── data/
│   ├── state.db
│   ├── metrics.db
│   ├── events.db
│   ├── update-available.json ← cached update check (a failed check is also recorded, so an offline controller retries at most every 10 minutes)
│   ├── daemon.lock        ← held by the daemon while it runs; daemon.pid and daemon.version describe it
│   ├── app.sock, app.json ← where the daemon serves the Mac and Windows apps, and what it says about that (see [App API](app-api.md))
│   ├── update.lock        ← held during `update apply` and `update rollback`
│   ├── update-rollback.json ← what `update rollback` restores (update-transaction.json: an update in progress)
│   ├── update-manifest-state.json ← the newest release manifest accepted, so an older one is refused
│   ├── agent-sync.json    ← schedule and last result of the automatic agent sync
│   ├── key-rotation.json  ← only while a key rotation is unfinished
│   ├── key-migration.json ← only while the move to a new controller key is unfinished: the servers still to be moved, and since when
│   ├── key-rotation-skipped.json ← servers `key rotate --skip-unreachable` left out
│   ├── backups.json       ← which backups were made, and the schedule for more
│   ├── helpers.json       ← sums of the files `fleet skill` has written, to tell when somebody changed one
│   ├── edit-history/      ← earlier versions of files changed with `file edit`
│   ├── playbooks/         ← runs of Fleet's own playbooks (the last 200)
│   ├── tasks/             ← what the apps asked servers to do (the last 50)
│   ├── tunnels.json, syncs.json ← tunnels and folders the apps keep after a restart
│   ├── health.json, drift.json, inventory.json ← what servers answered last
│   ├── groups.json        ← groups of servers the apps show
│   ├── ansible/           ← `fleet ansible`: runs/ (the last 200), library.json, live/ (only during a run) and, after `ansible install`, a private Python environment in env-*/
│   ├── control.token      ← per-run secret for the daemon's mutually authenticated control socket (removed when the daemon stops)
│   ├── helper.lock        ← held by the background helper while it runs, so there is only ever one
│   ├── helper.pid         ← the running helper's pid (informational; the lock is what counts)
│   ├── helper-status.json ← what the helper is doing: each task's last and next run and last error, and start failures (format documented on HelperStatus in internal/core/helper.go)
│   └── helper-status.lock ← serializes writers of helper-status.json
├── approvals.json         ← staged `exec --require-approval` commands and their outcomes
├── approvals-extra.json   ← copy of the exec options/outcomes, so older fleet binaries rewriting approvals.json cannot drop them
├── tui/
│   └── files-bookmarks.json ← file manager bookmarks
├── backups/
└── tmp/
```

Lock files are never deleted while fleet is in use, and an empty one left behind means nothing. The file
`_audit.log.torn` appears next to the audit log when a half-written line was set aside.

Fleet stores absolute paths: a relative `--config-dir` is resolved against the current folder, and `~`
is your home directory.

The databases open on first use, so commands that never touch them (such as `server list` or
`exec`) do not pay for opening them. Each database records its schema version in a small
`fleet_schema_versions` table; when it is current, the schema migration step is skipped. SQLite
databases run in WAL mode with `synchronous=NORMAL`. The `metric_snapshots` history (used for the
dashboard's sparklines) keeps 30 days; the daemon prunes older rows hourly.

## Config File

`config.toml` stores the controller's persistent settings, including:

- product and instance metadata
- `init_version` — tracks which config migrations have been applied; used by `fleet adjust-init`
- `last_seen_version` — stamped each time a fleet command runs; used by `fleet recover` to detect version mismatches
- default transport mode
- crypto configuration
- update channel and policy
- database backend configuration
- runtime paths and controller listen addresses

Helpful commands:

```bash
fleet config show
fleet config validate
fleet config edit
fleet config export
```

- `config show`, `database show` and `config export` mask passwords, and `config export` leaves out pending
  enrolment tokens too. `--show-secrets` includes them. `config import` refuses a masked export, so use
  `--show-secrets` for one you want to import, and keep that file private.
- `config validate` and `config edit` refuse a setting fleet does not know. Other commands ignore it with
  a warning.
- `config edit` does not save when `config.toml` changed while your editor was open. Your version is kept
  in a separate file, which the error names; copy your change over and try again.
- `job_log_retention` and `session_reconnect_grace` need a unit: `30m`, `12h`, `7d`, `2w`. `0` turns the
  feature off. The longest is 10 years, and 30 days for the session grace. A bare number that an earlier
  release stored still means days.
- `app.enabled` (on by default) says whether the daemon serves the Mac and Windows apps on a local socket
  that only you can use: `fleet config set app.enabled off`. See [App API](app-api.md#security).
- `[alerts.cpu]`, `[alerts.memory]` and `[alerts.disk]` say from how many percent on there is an alert: `warning` and
  `critical`. Left out, they are 80 and 90 for the processor, and 85 and 95 for memory and disk. See
  [Alerts](operations.md#alerts).
- `desktop_notifications` in a file from an earlier release does nothing: Fleet shows no notifications on
  the desktop. New files do not have it. Use [notifications](operations.md#notifications) instead.
- The daemon follows a change of most settings at once. Only `metrics-interval` and `listen-address` need a restart.
- `updates.policy` is `notify-only`, `auto-update` or `disabled`; anything else is read as `notify-only`,
  with a warning. See [Update Model](releases-and-updates.md#update-model).

### Settings you can change with a command

`fleet config set <key> <value>` changes one setting, checks it, and writes it to the audit log:

```bash
fleet config set metrics-interval 5m
fleet config set update-policy auto-update
```

| Key | Default | What it does |
|---|---|---|
| `metrics-interval` | `1m` | How often the daemon measures every server, from `10s` to `24h`. **Needs a restart** |
| `session-grace` | `10m` | How long a server keeps a shell after the connection broke. `0`: not at all |
| `agent-port` | `2222` | Port of the agents of servers added from now on |
| `update-policy` | `notify-only` | `auto-update` keeps the agents current, `notify-only` only reports, `disabled` does not look |
| `update-channel` | `stable` | `stable` or `beta` |
| `agent-auto-sync` | `on` | The hourly look at the agents. It updates them only with `update-policy` `auto-update` |
| `edit-backups` | `10` | How many earlier versions of an edited file are kept for `file edit --undo` |
| `edit-max-size` | `8M` | Largest file `file edit` changes |
| `edit-require-hash` | `off` | `file edit` must name the version it changes (`--expect-sha256`) |
| `transfer-streams` | `8` | Connections used for one file, from 1 to 32 |
| `job-log-retention` | `7d` | How long the output of background jobs is kept. `0`: for good |
| `listen-address` | `127.0.0.1:9443` | Where servers in reverse mode connect. `0.0.0.0:9443` lets other computers in. **Needs a restart** |
| `app.enabled` | `on` | Whether the Mac and Windows apps can connect |

*Needs a restart* means `fleet stop && fleet start`. The rest counts at once. `fleet config edit` changes everything else.

## Config Migrations

When the fleet init wizard gains or removes options across versions, `config.toml` can drift out of sync. Fleet detects this via the `init_version` field, and `fleet errors` lists a pending migration.

To apply pending migrations interactively:

```bash
fleet adjust-init
```

If the config lacks the key algorithm (`crypto.algorithm`), `adjust-init` takes it from the controller key
files that exist. It asks only when there are none.

See [Operations Guide — Config Migrations](operations.md#config-migrations) for details.

## Database Backends

The controller supports:

- SQLite
- PostgreSQL
- MySQL
- MariaDB

SQLite is the default backend and is split into separate workload files:

- `state.db`
- `metrics.db`
- `events.db`

That avoids turning the controller into one giant all-purpose SQLite file.

## Switching Backends

You can move between backends with:

```bash
fleet stop                       # the daemon and the background web console must not run
fleet console stop
fleet database show
fleet database shift --backend postgres --dsn-file ./fleet.dsn
```

`fleet.dsn` holds the connection string, so the password does not show up in the process list (`-` reads it from standard input):

```text
postgres://user:pass@db.example.com:5432/fleet?sslmode=verify-full
```

The database shift flow copies workload data first and only updates controller config after the destination backend is ready. It refuses while the daemon or a background console runs, and refuses the database that is already in use. The background helper is stopped for the time it takes.

### Encrypt a remote database

The controller's state crosses the network, so require TLS and check the server's certificate:

| Backend | Add to the DSN |
|---|---|
| PostgreSQL | `sslmode=verify-full` |
| MySQL, MariaDB | `tls=true` |

`sslmode=require` encrypts but does not check the certificate, so it does not stop someone who can stand between the two machines. `tls=skip-verify` has the same gap. `fleet errors` warns while the connection to a database on another machine does not require TLS at all.

## Aggregated Service Logs

When you read or follow tracked service logs, the controller stores an aggregated cached copy under:

```text
logs/_aggregated/
```

That cache is bounded by:

- maximum file size
- maximum retained rotated backups
- maximum cache age

The current runtime config keys are:

- `aggregated_log_dir`
- `aggregated_log_max_size`
- `aggregated_log_max_files`
- `aggregated_log_max_age`
- `job_log_retention` — how long detached-job logs are kept before the background
  pruner deletes them on the controller and the servers (default `7d`; `7d`/`30d`/
  `12h`… or `0`/`off`/`never` to disable). Change with `fleet config set job-log-retention <d>`.
- `session_reconnect_grace` — how long the agent keeps a session alive after an
  unexpected disconnect so you can reconnect (default `10m`). Change with
  `fleet config set session-grace <d>`.

Both are prompted in the `fleet init` wizard and offered to existing installs via
`fleet adjust-init` (init schema v3).

## Backup and Restore

Create a full backup of the config directory:

```bash
fleet backup
fleet backup --output /path/to/fleet-backup.tar.gz
```

The archive includes server records, keys, audit logs, and a consistent snapshot of the SQLite databases. Lock files, database journals and in-progress temp files are left out. A backup holds the controller's private keys, so treat it like one.

- A SQLite database that you configured outside the config directory is saved under `external-databases/` in the archive. Restore does not write outside the config directory: copy that file back to its place yourself.
- A PostgreSQL, MySQL or MariaDB database is not in the archive. Back it up with its own tools.
- An archive holds at most 512 MiB per file, 2 GiB in all and 100,000 entries. `fleet backup` fails when it would exceed that, so every backup it completes can be restored.

### Backups by a schedule

```bash
fleet backup schedule                          # show it (--json for scripts)
fleet backup schedule day                      # one every day
fleet backup schedule week --keep 8            # one every week, the newest 8 are kept
fleet backup schedule day --folder /mnt/disk/fleet
fleet backup schedule --folder default         # Fleet's own folder again
fleet backup schedule off                      # none any more; what there is stays
```

It is the same schedule as in the apps. The [background helper](operations.md#background-helper) makes them, whether or not the
daemon runs, but the computer has to be on. They go beside the controller's folder (its name with `-backups` at the end) unless you
choose another one; one on another disk also helps when this one breaks. The newest 7 are kept, or as many as you say. It
deletes only files that the schedule made and that are Fleet's backups, never one you made. While a folder you chose is not
there, such as on a disk that is not connected, none is made, and it is tried again every hour. The apps and `fleet errors` say
why one could not be made. The file managers, folder sync and scoped tokens cannot open the backups, as little as the controller's own folder.

### Restoring

Restore from a backup. Quit the Fleet app first, if you use it: it starts the daemon again as soon as that is gone.

```bash
fleet stop
fleet console stop
fleet config restore /path/to/fleet-backup.tar.gz
```

**On a new computer:** install fleet and run only the last line. No `fleet init` is needed before. The paths in the configuration are adjusted to the new place, also between Windows, macOS and Linux.

**A backup is a whole configuration, so restore only one you trust.** Fleet helps you to look at it first:

- The restore lists what leads out of the config directory (your own key files, databases, logs, folders that are kept the same, where notifications go) and the scripts that new shells run. `--json` has the same as `outside`.
- Folders that are kept the same, tunnels, and scheduled backups to a folder of your own come back **paused** (`paused` with `--json`). Turn them on again in the app, or with `fleet backup schedule`. When you restore a backup of the same controller over its own config directory, they go on: Fleet knows it by the private keys that are here.
- An update that was going on, the program versions to go back to, and the Ansible that `fleet ansible install` made are never restored. Run that again if you use it.

**After a change of the key, make a new backup.** After `fleet key rotate`, or once `fleet key migrate` has retired the old key, the servers accept only the new one. A backup from before still brings back your servers and settings, but it can't sign in to them. `fleet errors` says so, and scheduled backups make a new one by themselves.

- While the daemon or a background console uses the directory, the restore refuses, says so and changes nothing, on every system. It never stops them itself, as they may be in the middle of something. The background helper is stopped for it. Open the app or run `fleet start` afterwards.
- On Windows it fails, and changes nothing, while another program has a file of the directory open. Close it and try again.
- The archive is checked first. One that is not a fleet backup, or that was last used by a newer fleet, is refused and nothing changes.
- The config directory it replaces is kept as `<config-dir>.pre-restore-<time>`, and the command prints the path. It holds keys too: delete it when the restored controller works.

Use `fleet config export --show-secrets` and `fleet config import` when you want a JSON export/import path instead of a tarball backup.

## Recovery After Reinstall or Migration

If you reinstall the OS or move the controller to a new machine, re-attach fleet to the existing config directory with:

```bash
fleet recover --from-dir /path/to/old-config
```

`fleet recover` checks:

- database files exist (SQLite) or that it can connect (Postgres/MySQL/MariaDB); it fails when it can't
- paths in the config that point outside the directory, which it warns about
- the config is readable and structurally valid
- the running fleet binary matches the version that last used this config

`--db-backend`, `--db-dsn` and `--db-dsn-file` name another database for this check only; they are not saved.

If a version mismatch is detected, fleet tells you which version to restore before proceeding. Use `--skip-version-check` only if you know what you are doing.

## Ownership Model

The project tries to keep the ownership boundaries simple:

- you choose the config directory
- you choose the database backend
- the controller stores its own logs, alerts, and audit trail
- transport and update behavior is explicit and inspectable

That local-first model is part of the product, not an implementation accident.
