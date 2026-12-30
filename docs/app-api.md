# App API

This is the reference for the local API that the Mac and Windows apps use. The apps are user
interface only: everything they show and do goes through the fleet daemon on the same machine
(`fleet start`), over this API.

- [Connecting](#connecting)
- [Conventions](#conventions)
- [Security](#security)
- [App endpoints](#app-endpoints): `/api/app/...`
- [Tasks](#tasks): `/api/app/tasks/...`
- [Now and glance](#now-and-glance): what goes on, and the first page
- [Tunnels](#tunnels), [Background jobs](#background-jobs), [Changes that go back](#changes-that-go-back), [Schedules](#schedules), [Ports](#ports)
- [Notifications](#notifications), [Backups](#backups), [Templates](#templates), [Scripts](#scripts), [Agents](#agents), [New servers that connect to Fleet](#new-servers-that-connect-to-fleet), [Settings](#settings), [Helpers](#helpers)
- [Shared endpoints](#shared-endpoints): the web console's handlers, `/api/...`
- [Adding endpoints](#adding-endpoints)

## Connecting

The app runs one command itself, and only to find or start the daemon:

```bash
fleet app connect --json
```

It starts the daemon when none runs, restarts one that still runs an older release (when nothing would be
interrupted), waits until the endpoint answers and prints one JSON object on standard output:

```json
{
  "status": "ready",
  "socket": "/Users/ada/Library/Application Support/Cenvero Fleet/data/app.sock",
  "api": 1,
  "version": "v3.0.0",
  "daemon_version": "v3.0.0",
  "config_dir": "/Users/ada/Library/Application Support/Cenvero Fleet",
  "restart_pending": false,
  "message": ""
}
```

| Field | Meaning |
|---|---|
| `status` | `ready`, `not-initialized` (run `fleet app setup`), `disabled` (`app.enabled` is off) or `error` |
| `socket` | Path of the Unix domain socket. Only set with `ready`. Never build this path yourself |
| `api` | API version the daemon speaks. Only set with `ready` |
| `version` | Release of the `fleet` binary that was run |
| `daemon_version` | Release of the daemon that answers. Empty when none answers |
| `config_dir` | The controller's config directory |
| `restart_pending` | The daemon runs another release and was left alone, because transfers, commands, terminals or calls are in progress. The endpoint works; run `connect` again later |
| `message` | What is wrong, for people. Empty when nothing is |

A daemon from before this endpoint existed (v2.7 and older) cannot say whether it is busy, so it is restarted at once.

The exit status is 0, except with `error` (1). Without `--json` it prints one line of text.

`fleet app status [--json]` prints the same object and changes nothing: it starts no daemon. When none runs,
`status` is `error` and `message` says so.

`fleet app setup --json` does the first-time setup without questions, for the app's welcome screen:

```json
{
  "status": "initialized",
  "config_dir": "/Users/ada/Library/Application Support/Cenvero Fleet",
  "mode": "direct",
  "message": ""
}
```

`status` is `initialized`, `already-initialized` (nothing was changed, exit status 0) or `error` (exit status 1).
Options: `--mode direct|reverse|per-node` (default `direct`, the mode in which the controller connects to its
servers), `--agent-port`, `--listen-address` and `--operator-name`.

## Conventions

- HTTP/1.1 over the socket. The host in the URL does not matter; `http://fleet/api/app/hello` is fine.

  ```bash
  curl --unix-socket "$SOCKET" http://fleet/api/app/hello
  ```

- Requests need no credentials (see [Security](#security)). Do not send an `Origin` header.
- Answers are JSON unless stated otherwise. **Ignore fields you do not know**; a field that is optional here is
  left out when it is empty. A change that breaks clients raises `api`.
- Times are RFC 3339. They can carry any number of fractional digits (0 to 9), and file times can carry an offset
  other than `Z`, so use a parser that accepts both.
- `server` is a server's name. In the file endpoints an empty `server` means this machine ("Local").
- **Errors** always have this form, whatever the endpoint:

  ```json
  {"error": {"code": "unknown-server", "message": "there is no server named \"web-09\"", "hint": ""}}
  ```

  `message` is for people. `hint` (optional) says what to do about it, or has the technical text. Decide on `code`:

  | Status | Code |
  |---|---|
  | 400 | `bad-request`, `unknown-server` (a name in the request body), `cannot-run` |
  | 403 | `forbidden` (a protected location, or a request a browser sent), `blocked` (command policy) |
  | 404 | `not-found`, `unknown-server` |
  | 405 | `method-not-allowed` |
  | 409 | `conflict`, `exists` (the name is taken), `cannot_replace` (see `/api/write`), `confirm-required`, `not-pending`, `managed`, `lockout` (Fleet would lose the server) |
  | 413 | `too-large` |
  | 415 | `unsupported` |
  | 429 | `busy` |
  | 500 | `internal` |
  | 501 | `unsupported` |
  | 502 | `failed`: the server or its agent refused, or could not be reached |

  `confirm-required` can have `conditions`: what the user is asked to agree to, as a list of `{"label": "This would run", "value": "reboot", "code": true}`
  like those of an approval. Show `message` and all of them, then send the request again with `"confirmed": true` (the
  older endpoints: `"confirm": true`). It lifts a question, never a `blocked`.

- **Event streams** are `text/event-stream`. The server sends a comment line (`: ping`) at least every
  15 seconds; treat 45 seconds without any byte as a lost connection. A stream ends when what it reports is over,
  or after 30 minutes for the ones that never are; reconnect then. Every stream uses its own connection.

## Security

- The endpoint is a Unix domain socket, also on Windows. There is no TCP port, no token and nothing a browser could
  reach. A request with an `Origin` or `Sec-Fetch-Site` header is refused.
- **macOS and Linux:** the socket file belongs to you (`0600`), and every connection's user, as the system
  reports it, must be the one the daemon runs as. Other accounts are turned away, `root` included.
- **Windows:** the socket is in a folder whose access list admits only you, SYSTEM and the administrators.
  Windows applies it when a program connects.
- The path is `<config dir>/data/app.sock` (Windows: `<config dir>\data\app\app.sock`). Systems limit the length of
  a socket's path to about 100 characters. If the config directory is too deep, or is on a disk that cannot
  hold a socket, the daemon uses a private folder of yours, `cenvero-fleet-app` in your cache folder or, failing that, the temporary one. `fleet app connect` says where
  it is.
- Everything runs through the same code as the command line and the web console: command policy, approvals,
  redaction, the protected locations of the file manager and the audit log. The audit log marks these entries: the
  operator is `ada (app)` instead of `ada`.
- `fleet config set app.enabled off` closes the endpoint within a few seconds, `on` opens it again.
- A token (`fleet token`) limits what a fleet command does, not your account. A program that runs as you can use the
  socket, as it can run `fleet` without the token. Run an agent you do not trust as another user.
- The endpoint has your full authority over the fleet, like a terminal in which you type `fleet`. A daemon that was
  started with a token (`--token`, `FLEET_TOKEN`) does not offer it.

## App endpoints

### GET /api/app/hello

Who answers, and what it can do.

```json
{
  "api": 1,
  "version": "v3.0.0",
  "pid": 4242,
  "started_at": "2026-12-26T09:00:00Z",
  "os": "darwin",
  "arch": "arm64",
  "config_dir": "/Users/ada/Library/Application Support/Cenvero Fleet",
  "features": ["agents", "alerts", "approvals", "backups", "copies", "drift", "enroll", "events", "exec", "files", "glance", "guards", "health", "helpers", "history", "insights", "inventory", "jobs", "keys", "log", "logs", "notify", "now", "overview", "ports", "rules", "runs", "schedules", "scripts", "secrets", "server", "services", "settings", "syncs", "tags", "tasks", "templates", "terminal", "tokens", "transfers", "tunnels", "updates"],
  "controller": {"alias": "fleet", "default_mode": "direct", "metrics_poll_seconds": 60},
  "update": {"available": true, "current": "v3.0.0", "latest": "v3.1.0", "checked_at": "2026-12-26T09:50:00Z"},
  "busy": {"transfers": 0, "runs": 0, "terminals": 1, "exec": 0, "tasks": 0, "calls": 0}
}
```

- `features` lists what this daemon offers. `terminal` is missing where the controller has no pseudo-terminals
  (Windows). `ansible` and `playbooks` are added by their own extensions (see [ansible-api.md](ansible-api.md) and [playbooks-api.md](playbooks-api.md)).
- `update` is what the daemon already knows; asking does not contact anything. `latest` and `checked_at` are left out until the first check.
- `busy` counts what a restart of the daemon would interrupt. `calls` are the calls to servers it makes for other fleet
  commands; `extensions` (optional) is what extensions have in progress. `tasks` are tasks, servers being added and an
  update of fleet. Installing updates and a restart that has begun are not counted: they go on without the daemon.

### GET /api/app/events (stream)

Tells the app what changed, so that it fetches only that. It carries no data itself.

```
event: ready
data: {"rev":17}

id: 18
event: changed
data: {"topics":["overview","insights"],"rev":18}
```

`ready` comes first, once. After it (so also after every reconnect) fetch everything you show: changes made while
you were not connected are not repeated. Changes are collected, so at most about three `changed` events arrive per
second. A change made by another fleet process (a command in a terminal) shows up within two seconds.

| Topic | Fetch again |
|---|---|
| `overview` | `/api/overview`, `/api/servers`, `/api/app/server` |
| `insights` | `/api/app/insights` |
| `history` | `/api/app/history` |
| `alerts` | `/api/app/alerts/list`, and `/api/overview` (it lists the open alerts) |
| `approvals` | `/api/app/approvals` |
| `runs` | `/api/runs` |
| `exec` | `/api/app/exec` |
| `tasks` | `/api/app/tasks/runs`, when a run starts or ends |
| `transfers` | `/api/transfers` (progress itself comes from `/api/transfers/stream`) |
| `terminals` | `/api/term` |
| `updates` | `/api/app/updates` |
| `config` | `/api/app/hello`, `/api/app/alerts/limits` |
| `now` | `/api/app/now` |
| `glance` | `/api/app/glance`. At most once a second |
| `tunnels` | `/api/app/tunnels/list`. Not when only the numbers of bytes change |
| `jobs` | `/api/app/jobs/list` |
| `guards` | `/api/app/guards/list` |
| `schedules` | `/api/app/schedules/list` |
| `ports` | `/api/app/ports/list`, `/api/app/ports/firewall` and `/api/app/tunnels/suggest`, for the server that is shown |
| `secrets`, `tokens`, `rules`, `keys`, `tags` | `/list` of that feature. How often a token was used changes with `log` |
| `log` | `/api/app/log/list` |
| `health`, `inventory`, `drift`, `syncs` | `/list` of that feature, and `/api/app/health/doctor` |
| `notify`, `backups`, `templates`, `scripts`, `settings`, `enroll` | `/list` of that feature |
| `connection` | `/api/app/connection/server`, for the server that is shown |
| `agents`, `helpers` | `/api/app/agents/list` and `/api/app/agents/auto`; `/api/app/helpers/agents` |

Extensions add topics; ignore the ones you do not know.

### GET /api/app/insights

What needs the user, most urgent first. An empty list means that nothing does.

```json
{
  "generated_at": "2026-12-26T10:00:00Z",
  "insights": [
    {
      "id": "disk-full:db-01",
      "server": "db-01",
      "kind": "disk-full",
      "severity": "warning",
      "title": "The disk of db-01 will be full around 2 January",
      "detail": "It is 81.4% full and has grown by 2.6 points a day since 19 December.",
      "since": "2026-12-19T10:00:00Z",
      "metric": "disk",
      "value": 81.4,
      "series": [{"at": "2026-12-25T10:00:00Z", "value": 78.9}, {"at": "2026-12-26T09:00:00Z", "value": 81.4}],
      "forecast_full_at": "2027-01-02T13:45:00Z",
      "basis": {"method": "theil-sen", "from": "2026-12-19T10:00:00Z", "to": "2026-12-26T09:00:00Z", "points": 167, "percent_per_day": 2.6, "fit_error": 0.3},
      "alert_ids": [],
      "actions": [
        {"id": "open-files", "label": "Show files", "server": "db-01"},
        {"id": "open-terminal", "label": "Open terminal", "server": "db-01"}
      ]
    },
    {
      "id": "offline:web-02",
      "server": "web-02",
      "kind": "offline",
      "severity": "critical",
      "title": "web-02 is offline",
      "detail": "Last seen 09:41. It answers, but nothing listens on the agent's port. 09:39: a command was run.",
      "since": "2026-12-26T09:41:00Z",
      "alert_ids": ["metrics-web-02-collect-failed"],
      "event": {"at": "2026-12-26T09:39:00Z", "kind": "exec", "server": "web-02", "title": "Ran a command", "detail": "reboot (exit 0)", "ref": "audit:4b1f0c2a9e7d"},
      "actions": [{"id": "ack-alerts", "label": "Acknowledge", "alert_ids": ["metrics-web-02-collect-failed"]}]
    }
  ]
}
```

| Field | Meaning |
|---|---|
| `title`, `detail` | One line and one or two sentences, with times as on this machine. `detail` can be empty |
| `pattern`, `times` | Optional: `detail` with `{0}`, `{1}` and so on in the place of the times, and the times. Put them in as the user's settings have them |
| `id` | Stable while the matter lasts, so an app can remember what was dismissed |
| `server` | Optional: an update or a request has none or names it in `detail` |
| `kind` | `disk-full`, `offline`, `memory`, `service-failed`, `update`, `approval` or `alert` (any other open alert) |
| `severity` | `critical`, `warning` or `info` |
| `since` | When it began, as far as fleet knows. Optional |
| `metric`, `value`, `series` | Optional: the reading it is about, in percent, and its recent course |
| `forecast_full_at`, `basis` | Only `disk-full` with a clear trend: when the disk will be full if it goes on growing like this, and what that is computed from. Without a clear trend there is no date |
| `alert_ids` | The open alerts this includes. An offline server and its alert are one insight |
| `event` | Optional: something recorded for that server in the 10 minutes before `since`. It is a fact about time, not a cause; word it that way. `detail` names a task ("restarted the server"); of any other command it only says that one was run. The text is in `event` |
| `actions` | What the app can offer: `ack-alerts` (`alert_ids`), `open-files`, `open-terminal`, `restart-service` (`unit`), `view-logs` (`unit`), `review-approval` (`approval_id`), `apply-update`. All with `server` where one is meant |

Acknowledged and suppressed alerts are left out, together with what they are about. `problems` (optional) lists
what could not be read, as text; the insights shown are then incomplete.

### GET /api/app/history

`?hours=24&buckets=48`, optionally `&server=NAME` and `&events=N`.

`hours` is 1 to 720 (30 days, which is as long as fleet keeps readings), `buckets` 1 to 720, `events` 0 to 2000 (default 500).

```json
{
  "from": "2026-12-25T10:30:00Z",
  "to": "2026-12-26T10:30:00Z",
  "bucket_seconds": 1800,
  "sampled": false,
  "servers": [
    {"name": "web-01", "cpu": [12.5, null, 14.1], "memory": [61, null, 61.3], "disk": [40.2, null, 40.2]}
  ],
  "events": [
    {"at": "2026-12-26T09:39:00Z", "kind": "exec", "server": "web-02", "title": "Ran a command", "detail": "reboot (exit 0)", "operator": "ada (app)", "ref": "audit:4b1f0c2a9e7d"}
  ],
  "events_truncated": false
}
```

- Every array has exactly `buckets` values, oldest first (the example is shortened). Bucket `i` starts at
  `from + i * bucket_seconds`. A value is the average of the bucket's readings, in percent with one decimal;
  `null` means that there is none (the server was offline, or the bucket is still to come), so draw a gap.
- Buckets start at round times, so `from` can be a little later than `hours` ago and `to` a little in the future.
- `sampled` is true when there are too many readings to average all of them. Each value is then the average
  of up to 12 readings spread over the bucket.
- `events` is oldest first. `kind` is `exec`, `playbook`, `deploy`, `transfer`, `service`, `alert`, `offline`, `online`, `reboot` or `config`.
  `server` is empty for the controller itself. The same thing done to several servers within a minute is one event with
  `servers` instead (`"server": "", "servers": ["web-01", "web-02"]`). `task` (optional) is the id of the [task](#tasks) that did it;
  the title is then what was done ("Restarted the server", "Installed updates"), without the script. `operator` says who did it. `detail` can be empty. `ref` is `audit:<id>`, `job:<number>` or `alert:<alert id>`.
  With `events_truncated` there were more, and these are the newest.

### GET /api/app/server

`?name=NAME`. One server in detail.

```json
{
  "server": {"name": "web-01", "status": "online", "reachable": true, "mode": "direct", "address": "192.0.2.10", "os": "linux", "system": "Debian 13", "arch": "amd64", "node": "web-01", "agent_version": "v3.0.0", "last_seen": "2026-12-26T10:00:00Z", "tags": {"role": "web"}, "alerts": {"critical": 0, "warning": 1, "info": 0}},
  "record": {"port": 2222, "user": "root", "capabilities": ["file.edit"], "open_ports": [22, 443], "firewall": {"enabled": true, "rules": ["allow 443/tcp"]}, "last_template": "", "agent_managed": true, "agent_service": "fleet-agent", "created_at": "2026-01-10T08:00:00Z", "updated_at": "2026-12-26T10:00:00Z"},
  "metrics": {"timestamp": "2026-12-26T10:00:00Z", "cpu_percent": 12.5, "memory_percent": 61, "memory_used_bytes": 5100273664, "memory_total_bytes": 8361160704, "disk_path": "/", "disk_percent": 40.2, "disk_used_bytes": 32212254720, "disk_total_bytes": 80530636800, "load1": 0.4, "load5": 0.5, "load15": 0.5, "uptime_seconds": 864000, "process_count": 143},
  "services": [{"name": "nginx.service", "active_state": "active", "sub_state": "running", "load_state": "loaded", "description": "nginx", "critical": true, "tracked": true, "failed": false, "log_path": "/var/log/nginx/error.log", "observed_at": "2026-12-26T09:00:00Z"}],
  "alerts": [{"id": "metrics-web-01-disk-warning", "server": "web-01", "severity": "warning", "code": "metrics.disk.warning", "message": "disk usage is 86.0% on web-01", "created_at": "2026-12-26T08:00:00Z", "updated_at": "2026-12-26T10:00:00Z", "occurrences": 12}],
  "events": []
}
```

- `server` has the fields of a server in [`/api/overview`](#get-apioverview).
- `record.agent_error` (optional) is why installing the agent failed.
- `metrics` is left out until there is a reading. In it `cpu_unavailable`, `memory_unavailable`, `disk_unavailable`,
  `load_unavailable`, `uptime_unavailable` and `processes_unavailable` are true for a reading the agent could not
  take; its value is then 0 and means nothing. With `swap_reported`, `swap_used_bytes` and `swap_total_bytes` count.
- `services` are the services fleet tracks there, as last seen. For the live list ask `/api/app/services`.
- `events` are the newest 50 of the last 7 days, oldest first, in the form of `/api/app/history`.
- 404 `unknown-server`.

### GET /api/app/services

`?server=NAME`. Asks the server for its services.

```json
{
  "server": "web-01",
  "live": true,
  "services": [
    {"name": "nginx.service", "load_state": "loaded", "active_state": "active", "sub_state": "running", "description": "nginx", "critical": true, "tracked": true, "failed": false, "log_path": "/var/log/nginx/error.log", "observed_at": "2026-12-26T10:00:00Z"}
  ]
}
```

When the server cannot be asked, `live` is false, `error` says why and `services` are the tracked ones as last
seen (`observed_at` says when; it is left out when they never were). `last_action` (optional) is what fleet last did to
the service.

### POST /api/app/services

```json
{"server": "web-01", "unit": "nginx.service", "action": "restart"}
```

`action` is `start`, `stop`, `restart`, `enable` or `disable`. Answer:

```json
{"server": "web-01", "action": "restart", "service": {"name": "nginx.service", "load_state": "loaded", "active_state": "active", "sub_state": "running", "description": "nginx", "critical": true, "tracked": true, "failed": false, "observed_at": "2026-12-26T10:00:02Z"}}
```

`service` is left out when its new state could not be read. The command policy applies as to
`systemctl <action> <unit>`, here and on the command line: 403 `blocked`, or 409 `confirm-required`; send the request again with
`"confirm": true` once the user has agreed. 502 `failed` when the server refused.

### GET /api/app/logs/stream (stream)

`?server=NAME&unit=UNIT`, optionally `&lines=200` (1 to 5000), `&search=TEXT` and `&source=auto|file|journal`.

Follows a service's log: the last `lines` lines, then every new one. `auto` reads the log file of a service that
is tracked with one, and the systemd journal of the unit otherwise.

```
event: source
data: {"source":"journal","server":"web-01","unit":"nginx.service"}

event: lines
data: {"lines":["Dec 26 10:00:01 web-01 nginx[811]: started"],"dropped":0}

event: end
data: {"error":{"code":"failed","message":"journal read on web-01 failed: No journal files were found."}}
```

`dropped` counts lines left out before these because they came faster than the app read them. `end` is last; it has no `error` when the 30 minutes were over.

### POST /api/app/exec

Runs a command on several servers.

```json
{"servers": ["web-01", "web-02"], "command": "df -h /", "timeout_s": 30}
```

| Field | Meaning |
|---|---|
| `servers` | Names; or `"expr": "role=web,env=prod"` (tags, a comma means "and"); or `"all": true`. Exactly one of the three |
| `command` | The command line, at most 16 KiB |
| `shell`, `login` | Optional: the shell to use instead of `/bin/sh`, and whether it is a login shell |
| `timeout_s` | Optional, 1 to 86400. Without it the agent's own limit (10 minutes) applies |
| `confirm` | Optional: the user agreed to a command the policy asks about |
| `require_approval` | Optional: stage it for approval instead of running it |
| `secrets` | Optional: `["TOKEN=@deploy-token"]` gives the command a [stored secret](#secrets) as a variable. A value itself is refused. It is hidden in the output |
| `script` | Instead of `command`: the name of a [stored script](#scripts). The status has it as `script` |

Answer: `{"id": "6f1c2a9e7d4b1f0c", "servers": ["web-01", "web-02"]}`.

The command runs through `fleet exec`, one per server and up to 8 at once, so policy, approvals, redaction and audit are the same. Before anything
starts: 403 `blocked` or 409 `confirm-required` (ask, then send it again with `"confirm": true`), 400 `unknown-server`, 429 `busy`
when 8 of these are running already. Do not put secrets into `command`, but name them in `secrets`: `command` is recorded in the audit log, and other
accounts on this machine can see it while it runs.

### GET /api/app/exec

`?id=ID` returns one:

```json
{
  "id": "6f1c2a9e7d4b1f0c",
  "command": "df -h /",
  "state": "running",
  "started_at": "2026-12-26T10:00:00Z",
  "total": 3,
  "counts": {"ok": 2},
  "groups": [
    {"id": 1, "servers": ["web-01", "web-02"], "status": "ok", "exit_code": 0, "stdout": "Filesystem ...\n", "stderr": ""}
  ],
  "results": [
    {"server": "web-01", "group": 1, "status": "ok", "exit_code": 0, "duration_ms": 212},
    {"server": "web-02", "group": 1, "status": "ok", "exit_code": 0, "duration_ms": 240}
  ],
  "pending": ["web-03"]
}
```

- `state` is `running`, `done` or `cancelled`; `ended_at` is set once it is over.
- Servers with the same answer (`status`, `exit_code`, `stdout`, `stderr`, `error`) are in one group. Groups are in
  the order in which they first appeared.
- `status` is `ok` (exit code 0), `failed` (another exit code; `signal` names the signal that ended it), `timeout`, `error` (the server could not be reached or its agent failed; see `error`),
  `blocked` (see `error`), `staged` (waiting for approval; the result has an `approval_id`) or `cancelled`.
- `truncated` is true in a group of which only the first 256 KiB of each output were kept.
- 404 once it is gone: the last 50 are kept while the daemon runs, fewer when they are large.

Without `id`: `{"execs": [...]}`, newest first, each without `groups`, `results` and `pending`.

### GET /api/app/exec/stream (stream)

`?id=ID`, optionally `&after=SEQ` (or `Last-Event-ID`) to go on where a stream broke off.

```
id: 1
event: group
data: {"id":1,"servers":["web-01"],"status":"ok","exit_code":0,"stdout":"Filesystem ...\n","stderr":""}

id: 2
event: result
data: {"server":"web-01","group":1,"status":"ok","exit_code":0,"duration_ms":212}

event: done
data: {"id":"6f1c2a9e7d4b1f0c","command":"df -h /","state":"done","started_at":"2026-12-26T10:00:00Z","ended_at":"2026-12-26T10:00:01Z","total":1,"counts":{"ok":1}}
```

`group` comes before the first `result` that belongs to it; its `servers` then holds only that first one, and
every later `result` adds its server. `done` is last.

### POST /api/app/exec/cancel

`?id=ID`. Stops what runs and starts no more. Answer: `{"status": "cancelling"}`; 409 `conflict` when it is over already.

### GET /api/app/approvals

```json
{
  "approvals": [
    {"id": "9b7e4d21", "server": "db-01", "command": "systemctl restart postgresql", "status": "pending", "requested": "2026-12-26T09:55:00Z", "expires": "2026-12-26T10:55:00Z", "requested_by": "token:ci", "exec": {"timeout": "30s"}}
  ]
}
```

Newest first, at most 200. `status` is `pending`, `approved`, `rejected`, `expired`, `executed` or `failed`; a decided one can have
`approved_by`, `approved_at`, `executed_at`, `exit_code` and `error`. `target` is where the server's name led when it was
requested; if that has changed, approving fails. `exec` holds the options it will run with
(`timeout`, `retry`, `backoff`, `guard`, `guard_warn`, `confirm`, `on_fail`, `idempotency_key`, `secrets` by reference, `shell`,
`login`, `env`, `script`, `script_args`). `conditions` says the same in words, as a list of `{"label": "Stopped after", "value": "30 seconds"}`;
with `"code": true` the value is text for a computer. Every variable (`Variable`), argument of a script (`Argument 1`, …) and option of an Ansible run
(`Option -e`) is one of its own; a value with a line break or characters that do not show is quoted there. Nothing is cut: a request with more
text than somebody could look through is refused when it is made. Show all of it before the user decides: a request can come from an AI agent. `unusual_characters` is
true when the text holds control or invisible characters, or a variable, argument or option a line break; show it escaped then. `task` (optional) is the id of the [task](#tasks) that `command` is, unchanged; its
title says more to a person than the script.

### POST /api/app/approvals

```json
{"id": "9b7e4d21", "decision": "approve", "reason": ""}
```

`decision` is `approve` or `reject`. Rejecting answers `{"approval": {...}}`; `reason` (optional, 500 characters) goes into the audit log.
Approving runs the command at once, with the options it was staged with, and answers
`{"approval": {...}, "exec_id": "6f1c2a9e7d4b1f0c"}`, where the approval is as it was before; follow the command with `/api/app/exec/stream`. 404 `not-found`, 409
`not-pending`.

A request with an `ansible` member is for an Ansible run. It can be rejected here; approving it answers 409
`ansible-run`, as that is done with `/api/app/ansible/run/approve` (see [ansible-api.md](ansible-api.md)). The same goes for one with a
`playbook` member, a run of one of Fleet's own playbooks: `playbook-run`, and `/api/app/playbooks/run/approve`
(see [playbooks-api.md](playbooks-api.md)).

### POST /api/app/alerts

```json
{"ids": ["metrics-web-01-disk-warning"], "action": "later", "minutes": 120}
```

`action` is `ack`, `later` (needs `minutes`, 1 to 43200; also called `suppress`) or `unsuppress`. Answer: `{"status": "ok"}`. 404 `not-found`.

### GET /api/app/alerts/list

```json
{"alerts": [{"id": "metrics-web-01-disk-warning", "server": "web-01", "severity": "warning", "metric": "disk", "title": "The disk of web-01 is nearly full", "detail": "86% used", "since": "2026-12-26T08:00:00Z", "last": "2026-12-26T09:58:00Z", "count": 118}]}
```

All of them, the urgent ones first and those put aside last. `metric` is `cpu`, `memory`, `disk` or `answer` (the server does not answer). `count` says how often it was seen, `seen` (optional)
when somebody acknowledged it, and `until` (optional) when one that was put off comes back.

### GET /api/app/alerts/limits, POST /api/app/alerts/limits

```json
{"cpu": {"warning": 80, "critical": 90}, "memory": {"warning": 85, "critical": 95}, "disk": {"warning": 85, "critical": 95}, "repeat_hours": 6, "usual": {"cpu": {"warning": 80, "critical": 90}}}
```

From how many percent on there is an alert, and after how many hours a [notification](#notifications) about the same alert comes again (0: never). `usual` has Fleet's own values for all four. `POST` needs the
first four fields, and optionally `previous`: 409 `conflict` when they are others by now. They count from the next reading on.

### GET /api/app/updates

About fleet itself, not the app. `?check=1` asks the update server now (at most every 10 minutes); otherwise
it is what the daemon last found.

```json
{
  "current": "v3.0.0",
  "latest": "v3.1.0",
  "available": true,
  "channel": "stable",
  "policy": "notify-only",
  "checked_at": "2026-12-26T09:50:00Z",
  "managed_by": "",
  "command": "fleet update apply",
  "can_apply": true
}
```

`error` (optional) says why the last check failed. `managed_by` is `Homebrew` or `WinGet` when that installed fleet; `can_apply` is false then, and
`command` is what the user runs instead.

### POST /api/app/updates/apply

Updates fleet and the agents of all servers. Answer: `{"id": "b0c1d2e3f4a5b6c7"}`; follow it as described under [Stages](#stages),
with `/api/app/updates/apply/stream?id=ID`. 409 `managed` when Homebrew or WinGet has to do it (`hint` is the command), 409
`conflict` when an update is running already.

| Stage | What happens |
|---|---|
| `download` | The new fleet is downloaded. Its only stage, with "Fleet v3.1.0 is the newest already", when there is nothing to do |
| `verify` | Its signatures are checked |
| `install` | It replaces the present one |
| `agents` | The agents get the same version. `done` and `total` count them. Left out without managed servers |

Once `install` is done, run `fleet app connect` when the stream has ended: it restarts the daemon on the new release. That holds too
when the end is not `ok` with the code `partial` (some agents were not updated; `details` has a line for each); any
other failure is `failed`.

### POST /api/app/servers/add

Puts a server on the list and installs the agent on it over SSH.

```json
{"name": "web-01", "address": "192.0.2.10", "port": 22, "user": "root", "password": "...", "sudo": false}
```

| Field | Meaning |
|---|---|
| `name`, `address` | Required |
| `port`, `user` | Optional: the SSH port (22) and the user to sign in with (`root`) |
| `key` | The path of a private key on this machine, from `/` or `~/` on. Without a key and a password fleet's own key is used |
| `password` | Instead of `key`. It is used for this one sign-in and not stored; it is on no command line, in no file and in no log |
| `sudo` | The user is not root and may use `sudo` without a password |
| `agent_port` | Optional: the port the agent will listen on. Left out, it is the setting `agent-port` (2222) |

Answer: `{"id": "9a8b7c6d5e4f3a2b"}`; follow it as described under [Stages](#stages), with
`/api/app/servers/add/stream?id=ID`. Before anything starts: 400 `bad-request`, 409 `exists` (the name is taken), 409 `conflict` (it is
being added right now).

| Stage | What happens |
|---|---|
| `connect` | Fleet signs in |
| `install` | The server gets the agent, with its signatures checked |
| `start` | It is put in place and started |
| `answer` | Fleet waits for its answer. Its `summary` says so when the installation could not confirm the agent's identity |

Codes of a failure: `sign-in-failed`, `unreachable` (nothing answers at the address and port), `bad-key`, `host-key-changed`, `not-allowed` (the user
may not install software), `unsupported` (no systemd), `download-failed`, `no-answer` (the agent runs, but a firewall is in the way), `failed`,
`internal`. When it failed before anything was changed there, the server is off the list again. After that it stays
on it as `install-failed`, and the same request with the same name and address tries again.

### POST /api/app/servers/setup

Sets the agent up again on a server of the list, over SSH: after its firewall or its disk was changed, or to move the agent to another port. The fields are those of
`servers/add` without `address`, and the answer is followed in the same way, under `/api/app/servers/add/stream?id=ID`. What is left out stays as it was at the last time; an empty `key` is Fleet's own.

With another `agent_port` Fleet looks for the agent there afterwards. When it does not answer there but still does at the port from before, that one stays, and the failure says so.

404 `unknown-server`, 409 `conflict` for a server that connects to Fleet itself (it gets a [new code](#post-apiappenrollstart) instead), 400 `bad-request`.

### Stages

`servers/add` and `updates/apply` consist of stages. Their streams send the state of one stage whenever it changes:

```
id: 1
event: stage
data: {"stage":"connect","state":"running","summary":"Signing in"}

id: 3
event: stage
data: {"stage":"install","state":"running","summary":"Copying the agent"}

id: 9
event: stage
data: {"stage":"agents","state":"running","summary":"Updating the agents","done":3,"total":12}

event: done
data: {"ok":true}
```

- `state` is `running`, `done` or `failed`. Stages that have not begun are not sent. States that were passed
  while the app was not reading are left out, so expect a stage to begin with `done`.
- `done` is last: `{"ok": true}`, or `{"ok": false, "error": {"code", "message", "hint"}, "details": "..."}`. `details` is technical text.
- `&after=SEQ` (or `Last-Event-ID`) goes on where a stream broke off.
- Without `/stream`, `GET /api/app/servers/add?id=ID` and `GET /api/app/updates/apply?id=ID` answer
  `{"id", "state": "running|done", "stages": [...], "result": {"ok": true}}`; `result` is there once it is over.
- 404 `not-found` once it is gone. They are kept while the daemon runs, the last 20 of each.

## Tasks

What the apps offer as buttons. The daemon knows how each is done on every system; the apps show results as data, never a
command or its output.

### GET /api/app/tasks/catalog

```json
{
  "tasks": [
    {
      "id": "install-updates",
      "title": "Install updates",
      "about": "Installs what the system has ready.",
      "confirm": "Services may restart while updates are installed. Once it has begun on a server, it cannot be stopped.",
      "systems": ["linux", "darwin", "windows"],
      "params": [],
      "value": "updates"
    },
    {
      "id": "service",
      "title": "Start or stop a service",
      "about": "Starts, stops or restarts one service.",
      "systems": ["linux"],
      "params": [
        {"id": "unit", "title": "Service", "kind": "service", "optional": false},
        {"id": "action", "title": "Action", "kind": "choice", "optional": false, "choices": [{"id": "start", "title": "Start"}, {"id": "stop", "title": "Stop"}, {"id": "restart", "title": "Restart"}]}
      ],
      "value": "none"
    }
  ]
}
```

- The order is that of display. `confirm` (optional) is what to ask before every run.
- `systems` are the values `os` can have for which the task exists. On any other server it is `refused`.
- `kind` of a parameter: `service` (a unit name), `text`, `port`, `choice` (with `choices`) or `path`.
- `value` says what a result carries: `none`, `text`, `updates` or `sizes`.

| Task | Parameters | Value |
|---|---|---|
| `check-updates` | | `updates`: what is ready. apt, dnf, yum, zypper, pacman, apk, macOS and Windows Update |
| `install-updates` | | `updates`: what was installed |
| `restart` | | |
| `service` | `unit`, `action`: `start`, `stop`, `restart` | |
| `compare` | `what`: `system`, `kernel`, `timezone`, `agent`, `package`; `name` of the program with `package` | `text`. A program that is not there is "Not installed", not a failure. On a Mac, programs are those of Homebrew |
| `disk-space` | `path` (optional; without it the fullest disk) | `sizes`: the 12 largest entries, of one file system |
| `open-port`, `close-port` | `port`: `443`, or `53/udp` | |

### POST /api/app/tasks/run

```json
{"task": "service", "servers": ["web-01"], "params": {"unit": "nginx.service", "action": "restart"}, "confirm": false}
```

`servers`, `expr` and `all` as for [`/api/app/exec`](#post-apiappexec). `params` is an object of strings. Answer: `{"id": "6f1c2a9e7d4b1f0c"}`.

- `at_once` (optional) is how many servers are worked on at a time; left out or 0, as many as Fleet does (8).
- `stop_on_failure` (optional): the servers that have not begun are left alone once one has failed. After each server Fleet waits until it answers again, and
  looks whether a service has failed that was fine before; that counts as a failure too. The rest is then `cancelled`, and `summary` says why: "Not started, because
  web-02 did not come back". A server that is `refused` stops nothing, as nothing was done there. Not together with `require_approval`.

Before anything starts: 403 `blocked` (command policy), 409 `confirm-required` when the task has a `confirm` text or the policy asks for it (`message` is
the question; send the request again with `"confirm": true` once the user has agreed), 400 `bad-request` and `unknown-server`, 429 `busy` when 8
tasks are running. `require_approval` (optional) stages `check-updates`, `compare`, `disk-space` and `restart` for approval
instead; the others cannot wait for one.

Everything goes the way of the command line (`fleet exec`, `fleet job run`, `fleet service`, `fleet fw`),
with the same policy, redaction and audit log; the audit log names the task (`task="restart"`) beside what was run.

### POST /api/app/tasks/preview

The same body as `tasks/run`. Says what would run, for a person who wants to see it. Nothing starts, no server is asked, and nothing is logged.

```json
{"commands": [
  {"system": "Linux", "servers": ["web-01", "web-02"], "command": "systemctl restart nginx.service"},
  {"system": "Linux", "servers": ["db-01"], "command": "ufw allow 443/tcp", "note": "This is how ufw does it. With another firewall it is that one's command"}
]}
```

One entry for each different command, without the servers on which the task does not exist. `commands` is empty when nothing runs for it. What the rules hide is hidden here too.

### GET /api/app/tasks/run

`?id=ID`:

```json
{
  "id": "6f1c2a9e7d4b1f0c",
  "task": "check-updates",
  "title": "Look for updates",
  "params": {},
  "state": "done",
  "started_at": "2026-12-26T10:00:00Z",
  "ended_at": "2026-12-26T10:00:09Z",
  "total": 3,
  "counts": {"done": 1, "failed": 1, "refused": 1},
  "results": [
    {"server": "web-01", "state": "done", "summary": "2 updates, 1 for security", "value": {"count": 2, "security": 1, "restart_needed": false, "names": ["openssl", "zstd"], "packages": [{"name": "openssl", "version": "3.5.10-1"}, {"name": "zstd", "version": "1.5.8-1"}]}, "details": "Reading package lists...\n..."},
    {"server": "web-02", "state": "failed", "summary": "No answer", "value": null, "details": "dial tcp 192.0.2.11:2222: connect: connection refused"},
    {"server": "db-01", "state": "refused", "summary": "Needs an agent that runs as root", "value": null, "details": ""}
  ]
}
```

- `state` of the run: `running`, `done` or `cancelled`. `title` says what it does: "Restart nginx", "Open port 443".
- `results` has every server from the start. Its `state`:

  | State | Meaning |
  |---|---|
  | `pending` | Not begun |
  | `running` | `summary` says how far it is: "Installing 12 updates", "Restarting" |
  | `done` | |
  | `failed` | It was tried and did not work, or there was no answer |
  | `refused` | Nothing was done: the policy, the protection against locking fleet out, a system without this task, an agent without the rights, or updates that are being installed |
  | `approval` | It waits for an approval; `approval_id` is its id in `/api/app/approvals`. The run does not learn how that ends |
  | `cancelled` | |

- `progress` (optional) is from 0 to 1 while it runs. It is there only when it is really known: while updates are installed by a package manager that says how far it is.
- `summary` is one short sentence for a person. `details` is the technical text, at most 16 KiB, redacted like the output of a command.
- `value` is `null` when there is none:
  - `{"text": "Debian 13.2"}`
  - `{"count": 12, "security": 3, "restart_needed": false, "names": ["openssl"]}`. `security` is `null` when the system does not say; on SUSE it is the number of security
    patches. `restart_needed` means now. `names` has at most 200. `packages` (only of `check-updates`) are the same with the `version` that would be
    installed, which is left out when the system does not say it.
  - `{"path": "/var", "total": 7220248, "items": [{"path": "/var/log", "bytes": 1024000, "folder": true}]}`, sizes in bytes
- 404 once it is gone: the last 50 runs are kept, also when the daemon restarts.

**Up to date** is only said when the update servers were asked and answered. An agent that is not root
can ask on Debian, Ubuntu, Fedora and their relatives; elsewhere it says that it needs root.

**Installing updates** runs as a job of the server itself, so neither a lost connection nor a restart of the daemon or the agent ends
it: the daemon finds it again. There is one at a time on a server, and no restart meanwhile. The package manager gets no
answer but its own defaults and never replaces a configuration file that was changed. On Windows it is a scheduled task.

**A restart** is `running` until the server runs a new start of its system, then `done` with "Back after 48 seconds". After 10 minutes it is `failed`:
"No answer since the restart", or "It did not restart" when it still runs as before.

When the daemon stops, these two go on and are followed again. What had not begun on a server is `cancelled`; what was
in progress otherwise is `failed` with "Fleet was stopped before it knew the outcome".

**Ports** are opened on ufw, firewalld, nftables and iptables. A port is closed when no rule opens it any more; if another rule does,
the result is `failed` and `details` names it. The port through which fleet reaches the agent is never closed (`refused`). On ufw, closing a
TCP port also closes the UDP port of the same number.

### GET /api/app/tasks/stream (stream)

`?id=ID`, optionally `&after=SEQ` (or `Last-Event-ID`). It begins with the present state of every server.

```
id: 4
event: result
data: {"server":"web-01","state":"running","summary":"Looking for updates","value":null,"details":""}

event: done
data: {"id":"6f1c2a9e7d4b1f0c","task":"check-updates","title":"Look for updates","params":{},"state":"done","started_at":"2026-12-26T10:00:00Z","ended_at":"2026-12-26T10:00:09Z","total":1,"counts":{"done":1}}
```

`result` is one server, whenever it changes; states that were passed while the app was not reading are left out. `done` is the run without `results`.

### POST /api/app/tasks/cancel

`?id=ID`. Servers that have not begun are left alone, and looking and counting are stopped. What changes a server is not broken off.
Answer: `{"status": "cancelling"}`; 409 `conflict` when it is over, or when it has begun on every server and cannot be stopped.

### GET /api/app/tasks/runs

`{"runs": [...]}`, newest first, the last 50, each without `results`.

## Now and glance

### GET /api/app/now

Everything that is happening or waits, newest first.

```json
{
  "items": [
    {"id": "web-02-1", "kind": "guard", "title": "Open port 443", "server": "web-02", "state": "waiting", "started": "2026-12-26T10:00:00Z", "until": "2026-12-26T10:03:00Z"},
    {"id": "0123456789abcdef0123456789abcdef", "kind": "transfer", "title": "backup.tar", "server": "web-01", "state": "running", "progress": 0.25, "started": "2026-12-26T09:59:00Z", "detail": "This computer to web-01"}
  ]
}
```

- `kind`: `task`, `command` (`/api/app/exec`), `playbook`, `question` (a playbook asks somebody), `job`, `transfer`, `guard`, `tunnel`, `terminal`, `approval` or `install`
  (a server being added, or an update of fleet). `id` is the one the feature itself uses. Ignore kinds you do not know.
- `state`: `running`, `waiting` (for a person) or `open`.
- `server`, or `servers` when it is on several. Optional: `progress` (0 to 1, only when it is known), `until` (when it ends by itself), `detail`.

### GET /api/app/glance

A line or two about every feature, for the first page. It is read from local files and from what is known already, and asks no server. A part that
cannot be read, or about which nothing is known yet, is left out.

```json
{
  "tunnels": {"open": 1, "first": {"name": "PostgreSQL", "server": "db-01", "port": 5432, "local_port": 5432}},
  "schedules": {"total": 6, "servers": 4, "as_of": "2026-12-26T09:50:00Z", "next": {"name": "backup", "server": "db-01", "at": "2026-12-27T02:00:00+01:00"}},
  "jobs": {"running": 1, "failed_today": 0},
  "guards": {"waiting": 1, "until": "2026-12-26T10:03:00Z"},
  "files": {"moving": 1, "syncs": 0},
  "terminals": {"open": 2},
  "secrets": {"total": 12, "oldest": "2025-03-01T08:00:00Z"},
  "tokens": {"total": 3},
  "rules": {"never": 4, "ask": 3, "hide": 2},
  "keys": {"algorithm": "mldsa44-ed25519", "post_quantum": true, "since": "2026-11-02T08:00:00Z"},
  "backup": {"last": "2026-12-26T02:00:00Z", "bytes": 48000000},
  "notify": {"targets": 1},
  "templates": {"total": 4},
  "scripts": {"total": 5},
  "tags": {"env": {"prod": 7, "staging": 3}}
}
```

`tags` counts the servers for each value of a tag. `as_of` of `schedules` is the oldest answer of a server. `backup` is `{}` before the first one, and has `error` when the last scheduled one could not be made.

## Tunnels

A tunnel leads from a port of this machine to a port that a server can reach. The daemon holds it open; it listens on 127.0.0.1 only.

### GET /api/app/tunnels/list

```json
{
  "tunnels": [
    {"id": "t5f2c9a81b04e", "name": "PostgreSQL", "server": "db-01", "host": "localhost", "port": 5432, "local_port": 15432, "state": "open", "since": "2026-12-26T09:00:00Z", "keep": true, "connections": 2, "sent": 120400, "received": 8812000}
  ]
}
```

- `host` is where `port` is, as the server knows it. `state`: `open`, `connecting` (it tries again, with growing pauses up to a minute, and at once when
  somebody connects), `closed` (by a person) or `failed` (it cannot work any more, `error` says why).
- `error` (optional) also explains an `open` one: "Nothing answers at localhost:5432 there".
- `keep`: it is opened again when the daemon starts, also before an app connects. The others are gone then.
- An open tunnel counts in `busy.extensions` of `hello`, unless it is kept and nobody uses it.

### POST /api/app/tunnels/open

```json
{"name": "PostgreSQL", "server": "db-01", "host": "localhost", "port": 5432, "local_port": 0, "keep": true}
```

Only `server` and `port` are required. `local_port` 0 (or none) picks a free one. One that is taken, also by a program that listens on all
addresses, is replaced by the next free one: read `local_port` of the answer, `{"tunnel": {...}}`. The answer comes within three seconds, with `connecting` when
the server has not answered by then. The same place again is the same tunnel: an open one is returned (with the new `name` and `keep`), a closed one is
opened again. 501 `unsupported` for a server that connects to fleet, 429 `busy` beyond 64.

### POST /api/app/tunnels/close, POST /api/app/tunnels/forget

`?id=ID`. `close` answers `{"tunnel": {...}}`; it stays on the list. `forget` also takes it off. 404 `not-found`.

### GET /api/app/tunnels/suggest

`?server=NAME`, optionally `&refresh=1`. What a tunnel could lead to: the programs that listen on TCP ports of the server.

```json
{"services": [{"port": 5432, "name": "PostgreSQL", "program": "postgres", "web": false}], "as_of": "2026-12-26T10:00:00Z", "refreshing": false}
```

`web`: a browser can open it. `host` (optional) is to be given to `open`, for one that listens only on that address. `error` and the rest as in [`ports/list`](#get-apiappportslist).

## Background jobs

Commands that go on when fleet or the connection ends, as with `fleet job`.

### GET /api/app/jobs/list, GET /api/app/jobs/job

`{"jobs": [...]}`, newest first, or with `job?id=7` one: `{"job": {...}}`. For ten minutes after either, fleet keeps asking the servers of running jobs whether they are over.

```json
{"id": 7, "name": "Import the catalogue", "server": "queue-01", "command": "PW=@db /srv/shop/import.sh --all", "secrets": ["PW=@db"], "status": "running", "exit_code": 0, "started": "2026-12-26T10:00:00Z"}
```

`status`: `running`, `done` (`exit_code` counts), `stopped` (by a person: `stopped_by`) or `lost` (nobody will know how it ended: `lost_reason`). Optional: `name`,
`finished`, `task` (it does one of the [tasks](#tasks)), `run` (it is a step of that playbook run). `command` is redacted.

### POST /api/app/jobs/start

```json
{"server": "queue-01", "name": "Import the catalogue", "command": "/srv/shop/import.sh --all", "secrets": ["PW=@db"]}
```

`secrets` are stored ones, as variables. Answer: `{"job": {...}}`. The command policy applies. 501 `unsupported` for a Windows server. When the
connection is lost during the start, the answer is 502 `failed`, and the job is on the list until its server says whether it runs.

### GET /api/app/jobs/stream (stream)

`?id=7`, optionally `&after=OFFSET` (or `Last-Event-ID`) to go on where a stream broke off.

```
id: 1024
event: chunk
data: {"text":"Reading 1200 products\n","after":1024}

event: done
data: {"job":{"id":7,"status":"done","exit_code":0}}
```

The output is redacted, and secrets of the job are hidden. `skipped` with `{"bytes": 1048576}` comes first when the beginning of a long log is left out (the last 4 MiB
are sent). `offline` with `{"message": "No answer"}` says that the server cannot be asked right now; the stream goes on when it answers.

### POST /api/app/jobs/stop, POST /api/app/jobs/forget

`?id=7`. `stop` ends the job with everything it started, nothing else on the server, and answers `{"job": {...}}`. 409 `conflict` when it is over, and for one that installs updates.
`forget` takes one that is over off the list and deletes its log from the server.

## Changes that go back

A change that goes back by itself unless somebody keeps it in time, as with `fleet guard`. The timer is on the server, so it also works when the change
cuts fleet off.

### GET /api/app/guards/list

```json
{
  "guards": [
    {"id": "web-02-1", "title": "New firewall rules", "server": "web-02", "state": "waiting", "command": "ufw enable", "undo": "ufw disable", "until": "2026-12-26T10:03:00Z", "created": "2026-12-26T10:00:00Z"}
  ]
}
```

- Newest first, at most 100, also those of the command line. `until` is by this machine's clock: fleet asks the server how long its timer has been running.
- `state`: `waiting`, `kept`, `undone` or `unknown` (its time is over, and the server has not said what happened; that can still come).
- `error` (optional) is what went wrong with it: "It did not end well (exit 1: ...)". It goes back all the same.

### POST /api/app/guards/start

```json
{"server": "web-02", "title": "New firewall rules", "command": "ufw enable", "undo": "ufw disable", "minutes": 3}
```

`minutes` is 1 to 1440, without it 3. Answer: `{"guard": {...}}`, at the latest after ten seconds; a command that takes longer goes on. The command policy
applies to both commands. 502 `failed` when the server could not promise to take it back: nothing was changed then. 501 `unsupported` for a Windows server.

### POST /api/app/guards/keep, POST /api/app/guards/undo

`?id=ID`. Answer: `{"guard": {...}}`, also when it was kept or taken back already. 409 `conflict` when it was the other. Before it keeps a change, fleet opens a new
connection to the server; when that fails, nothing is kept (502 `failed`).

## Schedules

What servers do at set times: the crontab of the agent's user, as with `fleet cron`.

### GET /api/app/schedules/list

Optionally `?server=NAME` and `&refresh=1`. It never waits for a server: it answers with what is known, and asks the servers whose answer is older than 15 minutes (with
`refresh=1` all) in the background, 8 at a time.

```json
{
  "schedules": [
    {"server": "db-01", "name": "backup", "schedule": "0 2 * * *", "command": "/usr/local/bin/backup", "words": "Every day at 02:00", "next": ["2026-12-27T02:00:00+01:00", "2026-12-28T02:00:00+01:00", "2026-12-29T02:00:00+01:00"], "zone": "Europe/Berlin", "managed": true}
  ],
  "servers": [{"server": "db-01", "as_of": "2026-12-26T10:00:00Z"}, {"server": "backup-01", "error": "No answer"}],
  "refreshing": false
}
```

- `next` are times of the server, with its offset. `words` is left out when a short sentence does not say it. `error` (optional): the schedule cannot be read.
- `managed` is false for an entry somebody made by hand. Fleet runs it now, but does not change it; its `name` is made from the command.
- `servers` are those that were asked. One with an `error` can still have an `as_of`: its schedules are from then.

### POST /api/app/schedules/save

```json
{"servers": ["db-01"], "name": "backup", "schedule": "0 2 * * *", "command": "/usr/local/bin/backup", "previous": null}
```

- `server`, `servers` or `group` (tags, as `expr` of [`/api/app/exec`](#post-apiappexec)). Answer: `{"status": "ok"}` when all of them have it. Otherwise 502 `failed`, or 409 `conflict`; `message` names the
  servers without it, and the others have it.
- `previous` (optional) is the schedule as the app read it. If the server has another one by now, nothing is written: 409 `conflict`. With another `name` it is
  renamed. `null` says that it is a new one: 409 `exists` if there is one of that name.
- The command policy applies to the command and to `crontab -`.

### POST /api/app/schedules/remove

`{"server": "db-01", "name": "backup"}`, optionally `previous`. 404 `not-found`.

### POST /api/app/schedules/run

`{"server": "db-01", "name": "backup"}`. Runs the command now, as a [background job](#background-jobs), with the variables the crontab sets. Answer: `{"job": {...}}`.

### GET /api/app/schedules/preview

`?schedule=0+2+*+*+*`, optionally `&server=NAME` for its time zone. Answer: `{"schedule", "words", "next", "zone"}`. `words` is left out when a short sentence does not say it, and `zone` when it is not known. 400 `bad-request` says what is wrong with it.

## Ports

What listens on a server, and what its firewall (ufw, firewalld, nftables or iptables) lets in.

### GET /api/app/ports/list

`?server=NAME`, optionally `&refresh=1`. Answers with what is known, and asks the server in the background when that is older than a minute. Only the first time it
waits, for up to two seconds.

```json
{
  "server": "db-01",
  "ports": [
    {"port": 2222, "protocol": "tcp", "open": true, "listening": true, "program": "fleet-agent", "name": "Fleet", "from": "anywhere", "yours": true},
    {"port": 5432, "protocol": "tcp", "open": true, "listening": true, "program": "postgres", "name": "PostgreSQL", "from": "10.0.0.0/8"}
  ],
  "firewall": {"enabled": true, "kind": "ufw"},
  "as_of": "2026-12-26T10:00:00Z",
  "refreshing": false
}
```

- `open`: it can be reached from outside, from where `from` says. Left out when that is not known: on Windows and macOS, and when the agent may not read the firewall
  (`firewall.error`).
- `listening` is false for a port that a rule opens for nobody. `to` (optional) is the last one of several in a row. `local`: only programs of the server itself reach it. `address`: it
  listens only there. `web`: a browser can open it.
- `yours`: fleet reaches the server through it. It cannot be closed.
- `kind` is "" without a firewall that fleet knows. `error` (optional) says why the server did not answer; `ports` are then as before.

### GET /api/app/ports/firewall

`?server=NAME`. The same with `rules` instead of `ports`: the rules as the firewall writes them.

### POST /api/app/ports/set, POST /api/app/ports/firewall, POST /api/app/ports/rule

```json
{"server": "db-01", "port": 443, "protocol": "tcp", "open": true, "minutes": 3}
{"server": "db-01", "enabled": true, "minutes": 3}
{"server": "db-01", "rule": "allow from 10.0.0.0/8 to any port 5432", "minutes": 3}
```

- Every change [goes back by itself](#changes-that-go-back) unless it is kept within `minutes` (3 when left out). Answer: `{"changed": true, "guard": {...}}`, or `{"changed": false}` when it was so already.
- What could cut fleet off is refused: 409 `lockout`, and nothing was changed. To switch a firewall on, fleet first opens its own port where that is needed.
- Before a firewall is switched on: 409 `confirm-required`, with every program that could not be reached any more in `conditions`.
- 409 `conflict` when there is no firewall, or another rule keeps the port open. 501 `unsupported`: switching nftables and iptables off, and rules for anything but ufw.

## Secrets

What `fleet secret` stores. No endpoint gives a value back, and none is in the audit log.

### GET /api/app/secrets/list

`{"secrets": [{"name": "deploy-token", "created": "2026-12-01T09:00:00Z", "used_by": [{"kind": "playbook", "name": "Release the shop"}, {"kind": "token", "name": "ci"}]}]}`. `created` is
also the time of the last new value from `rotate`. `used_by` are playbooks of the library, by their title, and tokens that may read it.

### POST /api/app/secrets/set, /make, /rotate, /remove

```json
{"name": "deploy-token", "value": "...", "new": true}
{"name": "deploy-token", "length": 40}
{"name": "deploy-token"}
```

- `set` stores a value; with `new` it is 409 `exists` if there is one of that name. `make` thinks of one with `length` characters (8 to 4096, 40 when left out): 409 `exists`.
- `rotate` replaces it with a new one it thinks of, `remove` deletes it: 404 `not-found`. Neither asks, so the app does. Answer: `{"status": "ok"}`.

## Tokens

What `fleet token` manages: who may do what with fleet on this computer.

### GET /api/app/tokens/list

```json
{"tokens": [
  {"prefix": "a1b2c3d4", "name": "Build assistant", "kind": "agent", "servers": ["build-01"], "groups": [], "allow_commands": ["logs"], "deny_commands": [], "allow_secrets": [],
   "read_only_default": true, "destructive_allowed": false, "scoped": true, "created": "2026-12-01T09:00:00Z", "expires": "2027-03-01T00:00:00Z", "use": {"count": 41, "last": "2026-12-26T09:00:00Z"}}
]}
```

- `kind` (`person`, `script`, `agent`) is only for showing. `scoped` is false for one that may do everything. `expires` is left out when it never ends; `expired` is true once it is over: it then is refused everywhere.
- `use` counts its entries in the audit log since it was made. `last` is left out when there are none.

### POST /api/app/tokens/create

The fields of the list from `name` to `destructive_allowed`, and `expires`; only `name` is needed. Answer: `{"token": {...}, "value": "..."}`. **`value` is the token itself. It is nowhere else
and never again**: show it once and do not store it. 400 `bad-request` for a command, tag expression or secret that does not exist; 409 `exists` for a name in use.

### POST /api/app/tokens/revoke, GET /api/app/tokens/activity

`?prefix=a1b2c3d4`. `activity` answers `{"entries": [...]}`, the last 200 [entries of the audit log](#get-apiapploglist) of that token.

## Rules

Which commands never run or ask first (`fleet cmd-policy`), and what is hidden wherever fleet shows output (`fleet policy`).

### GET /api/app/rules/list

`{"never": ["rm -rf /"], "ask": ["reboot"], "hide": ["pin=\\d+"], "hide_usual": true}`. `never` and `ask` match a command that contains them. `hide` are regular expressions, `hide_usual` the ones
fleet has itself for passwords, tokens and keys.

### POST /api/app/rules/save

The same four fields, all required, and optionally `previous`, the rules as the app read them: 409 `conflict` when they are others by now. All or nothing is saved. Answer: the rules.

### POST /api/app/rules/try

`{"command": "sudo rm -rf /"}` answers `{"result": "never", "rule": "rm -rf /"}` (or `ask`, or `allow` without `rule`). `{"text": "pin=1234"}` answers `{"text": "***REDACTED***", "hidden": true}`.
Nothing runs and nothing is logged.

## Keys

The key with which fleet signs in to its servers. Private keys never leave the daemon.

### GET /api/app/keys/list

```json
{
  "keys": [{"algorithm": "mldsa44-ed25519", "post_quantum": true, "fingerprint": "SHA256:...", "role": "sign-in", "since": "2026-12-01T09:00:00Z", "current": true}],
  "servers": [{"server": "web-01", "state": "current"}, {"server": "backup-01", "state": "old"}]
}
```

- `role` is `identity` for the key by which servers that connect to fleet recognise it. A key that is not `current` is one some servers still need.
- `state`: `current`, `old` (it accepts only the key from before), `moving` (it is getting a new kind of key) or `own` (a key of its own, which fleet does not change).

### GET /api/app/keys/plan

What a new key would mean: `{"algorithm", "post_quantum", "direct", "reverse", "own", "offline", "on_old_key", "interrupted", "moving", "can_move", "blockers"}`. The lists hold names of servers.
`blockers` say why it is not possible now. `interrupted`: the last change did not end, and `rotate` finishes it first. `can_move`: [`move`](#post-apiappkeysrotate-post-apiappkeysmove) is possible.

### POST /api/app/keys/rotate, POST /api/app/keys/move

`rotate` gives all servers a new key of the same kind: `{"skip_unreachable": false}`. `move` changes to a post-quantum key: `{}`. Both ask first: 409 `confirm-required`; send
`"confirmed": true` after the user agreed.

- Answer: `{"id"}`. `GET /api/app/keys/stream?id=ID` and `GET /api/app/keys/rotate?id=ID` say how far either is, in [stages](#stages): `check`, `spread`, `prove`, `switch`, `clean`, or `back`
  when it goes back to the old key.
- A server that is away stops `rotate`, and the old key stays, unless `skip_unreachable` leaves it out: then the result is `partial`, and the server gets the key once it is back.
- 409 `conflict` while one runs, also one that was started in a terminal.

## Audit log

Everything somebody did with fleet, on the command line too. [`history`](#get-apiapphistory) has only what happened to servers.

### GET /api/app/log/list

`?limit=100` (at most 500), and optionally `before`, `server`, `who`, `kind` and `q` (words that all have to be in the entry).

```json
{
  "entries": [
    {"id": "80412-f01409ac", "at": "2026-12-26T09:00:00Z", "who": "ada (app)", "action": "Restarted nginx", "code": "service.restart", "kind": "service", "server": "web-01", "target": "web-01/nginx", "detail": "..."}
  ],
  "more": true,
  "next": "80412"
}
```

- Newest first. For older ones send `next` as `before`; it is there as long as `more` is true. A page can have fewer entries than `limit`, or none, and still have `more`: one request reads at
  most 32 MB of the log. `before` can also be an `id`, or a time; a time without fractions includes its whole second.
- `action` is for people, `code` what the log calls it. `kind`: `access`, `exec`, `playbook`, `transfer`, `service`, `deploy`, `config` or one of [`history`](#get-apiapphistory). `server` is left out when it
  was none that fleet has.
- What the rules hide is hidden here, and a search does not find it.
- 409 `conflict` when the log is another one by now: begin at its end.

### GET /api/app/log/verify

Whether somebody changed the log: `{"supported": true, "intact": true, "entries": 1204, "unchecked": 0, "problems": [], "checked_at": "..."}`. `unchecked` are entries from before fleet
sealed its log. It reads all of it, so ask only when the user wants to know.

## Tags

### GET /api/app/tags/list

```json
{
  "servers": [{"server": "web-01", "tags": {"env": "prod"}}],
  "tags": {"env": ["prod", "staging"]},
  "groups": [{"name": "Production", "expr": "env=prod", "color": "blue", "servers": ["web-01"]}]
}
```

`tags` are the values in use. `groups` are for the side bar, in their order; `expr` is a tag expression like that of `fleet exec --group`.

### POST /api/app/tags/set

`{"servers": ["web-01"], "tags": {"env": "prod", "old": ""}}`, or `server`. The other tags stay; an empty value takes a tag away.

### POST /api/app/tags/groups

`{"groups": [{"name", "expr", "color"}], "previous": [...]}` replaces all groups. `color` (optional) is a word or `#rrggbb`. 409 `conflict` when they are not `previous` any more.

### GET /api/app/tags/match

`?expr=env=prod,role=web` answers `{"expr", "servers": ["web-01"]}`.

## Health

Whether servers are well: the checks of `fleet health` and `fleet doctor`.

### GET /api/app/health/list, POST /api/app/health/run

`list` answers with what is known and asks servers in the background when that is older than 15 minutes; `run` (or `&refresh=1`) asks now. Both take `?server=NAME` and answer:

```json
{
  "servers": [
    {"server": "db-01", "state": "problem", "as_of": "2026-12-26T10:00:00Z", "checks": [
      {"id": "disk", "state": "problem", "title": "The disk is nearly full", "detail": "91% used", "fix": {"task": "disk-space"}},
      {"id": "load", "state": "ok", "title": "It has time for more", "detail": "0.4 on 4 processors"}
    ]},
    {"server": "backup-01", "state": "problem", "checks": [], "error": "No answer"}
  ],
  "refreshing": false
}
```

- `state` is `ok`, `problem` or `unknown`, of a server the worst of its checks. A server that does not answer is a `problem`; one that was not asked yet is `unknown` without `checks`.
- `id`: `disk`, `load`, `swap`, `restart`, `clock`. A Windows server has one check, `system`, which says that Fleet cannot check it yet.
- `fix` (optional) is a [task](#tasks) that helps. With an `error`, `checks` are those from `as_of`.

### GET /api/app/health/doctor, POST /api/app/health/doctor

`?server=NAME`. One server more thoroughly, in the form of a server of the list, with `refreshing`. It adds the checks `agent`, `agent-port` and `ssh`. `GET` waits up to two seconds for the very first answer; `POST` checks
anew. 501 `unsupported` for Windows.

## Inventory

What servers are made of, as `fleet inventory` shows it. Both use the same cache.

### GET /api/app/inventory/list, POST /api/app/inventory/refresh

Optionally `?server=NAME`. `refresh` (or `&refresh=1`) asks now.

```json
{
  "servers": [
    {"server": "web-01", "hostname": "web-01", "os": "Debian GNU/Linux", "os_version": "13", "arch": "x86_64", "cpu_count": 4, "memory_bytes": 16777216000, "disk_bytes": 160000000000, "disk_used_bytes": 40000000000,
     "public_ips": ["198.51.100.7"], "private_ips": ["10.0.0.5"], "listen_ports": [22, 443], "services": ["nginx.service"], "agent_port": 2222, "agent_version": "v3.0.0", "tags": {"env": "prod"}, "as_of": "2026-12-26T10:00:00Z"}
  ],
  "refreshing": false
}
```

Everything but `server` is left out when it is not known. The disk is that of `/`.

### GET /api/app/inventory/export

`?format=csv` or `?format=json` (`{"servers": [...]}`): a file with what is known, optionally `&server=NAME`.

## Files that should not change

Files of servers that are compared with how they were captured, as with `fleet drift`: their content, owner, group and permissions, and where a link leads.

### GET /api/app/drift/list, POST /api/app/drift/check

`check` (or `?refresh=1`) looks now, `list` in the background when the last look is older than 15 minutes. Both take `?server=NAME`.

```json
{
  "servers": [
    {"server": "web-01", "captured": "2026-12-01T09:00:00Z", "checked": "2026-12-26T10:00:00Z", "files": [
      {"path": "/etc/nginx/nginx.conf", "state": "changed", "seen": "2026-12-26T09:15:00Z", "changes": ["belongs to www-data now, not to root", "everybody may write to it now (0666, before 0644)"]},
      {"path": "/etc/nginx/sites-enabled/shop", "state": "unchanged", "link": "/etc/nginx/sites-available/shop"},
      {"path": "/etc/ssh/sshd_config", "state": "unchanged", "content_only": true}
    ]}
  ],
  "refreshing": false
}
```

- Only servers with files that are looked after. `state`: `unchanged`, `changed`, `missing` (or the agent may not read it; `why` says so) or `unknown`: not looked at yet, or, with a `why`, not looked at because somebody
  on the server could have led the name to another file. `unknown` is no change.
- `changes` (optional) are sentences about the file, without its name: what is different besides the content. Without them a `changed` file has another content; with them that can be different too, which `/diff` says.
- `link` (optional) is where the path leads if it is a link. The file behind it is looked after with it. One that somebody else than root and the agent's user can have made, or can put another in the place of, is not followed:
  the file is `changed` then, `why` says so, and there is nothing to accept or to write back.
- `content_only` (optional): an older Fleet captured only the content. Owner, permissions and links are not compared then. `/accept` of the file as it is now, also when it is `unchanged`, takes them over.
- `seen` is when the change was noticed first. The first notice also goes to the notifications for `drift`.

### GET /api/app/drift/diff

`?server=web-01&path=/etc/nginx/nginx.conf`: the file as in the list, with `server` and `diff`, a unified diff from what was captured to what is there. What the rules hide is hidden in it.
`truncated` (optional): there is more. Without a `diff` of a changed file, `note` says why: it is too large, what has changed is hidden by the rules, or the content is as it was.

### POST /api/app/drift/capture

`{"server": "web-01", "paths": ["/etc/nginx/nginx.conf", "/etc/ssh/sshd_config"]}` sets **all** files that are looked after there, at most 100. Those that are already stay as they were captured,
new ones are captured now, and the others are let go. `[]` ends it. 502 `failed` when one cannot be read, or not without the risk of being led to another file (the hint says why: name the file itself then, or update the
agent); then nothing is changed.

### POST /api/app/drift/accept

`{"server", "path"}`: the file is right as it is now, with its owner, its permissions and where it leads. 409 `conflict` when it is not what the last look saw, or a link that is not followed. One that is missing is let go.

### POST /api/app/drift/restore

`{"server", "path", "minutes": 3}` writes the file as it was captured, with its owner, its group and its permissions. It [goes back by itself](#changes-that-go-back) unless it is kept. Answer: `{"changed": true, "guard": {...}}`, or
`{"changed": false}` when it was so already. `note` (optional) says that only the content was captured: a file that was there keeps its owner and permissions, and a missing one is made for everybody to read. 409 `conflict` when
only a part of the file is known, the agent may not read it, or only a person can put it right: a link is neither made nor taken away.

The agent keeps what was there for two days, in a folder of its own in `/var/lib/cenvero-fleet-agent/replaced` that only root can open, and brings it back itself, with its owner and
permissions; what was in the file by then stays in that folder too. A file whose place something else than a file has taken by then is left alone. 502 `failed`, and nothing is changed,
when the agent is too old for that, or when the path leads through a link that belongs to another user than root and the agent's or is in a folder such a user can write to.

## Comparing folders

### POST /api/app/copies/compare

`{"a": {"server": "", "path": "/Users/ada/site"}, "b": {"server": "web-01", "path": "/srv/site"}}`. An empty `server` is this machine.

```json
{
  "only_a": [{"path": "new", "folder": true, "files": 12, "bytes": 48000}],
  "only_b": [{"path": "old.html", "bytes": 812}],
  "different": [{"path": "index.html", "bytes_a": 2048, "bytes_b": 2050}],
  "same": [{"path": "site.css", "bytes": 640}],
  "unsure": [],
  "counts": {"only_a": 1, "only_b": 1, "different": 1, "same": 1, "unsure": 0},
  "more": false,
  "skipped": 0
}
```

- A folder that is on one side only is one entry for everything in it. `folder_a` or `folder_b` in `different`: it is a folder there and a file on the other side.
- Files of the same size are compared by their content. `unsure` are those that could not be read, or not within 25 seconds.
- At most 5000 entries are listed, what is the same last; `more` says that some are missing, `counts` has all of them. `skipped` counts links and `.git` folders.
- 404 `not-found` when a folder does not exist, 413 `too-large` when the folders cannot even be listed in time, 403 `forbidden` for Fleet's own files. To copy: [`/api/copy`](#post-apicopy-post-apimove).

## Folders that are kept the same

As with `fleet sync`, while the daemon runs: one side is copied to the other whenever something changes.

### GET /api/app/syncs/list

```json
{"syncs": [
  {"id": "k3v9q2mxw7ab", "name": "site", "server": "web-01", "local": "/Users/ada/site", "remote": "/srv/site", "from": "local", "no_delete": false, "keep": true, "state": "watching", "files": 212, "last": "2026-12-26T09:58:00Z", "since": "2026-12-26T08:00:00Z"}
]}
```

- `from` is the side that is copied: `local` or `remote`. What is only on the other side is deleted there, unless `no_delete`. `keep`: it goes on after a restart of the daemon.
- `state`:

  | State | Meaning |
  |---|---|
  | `watching` | Both sides are the same, and changes are looked for |
  | `copying` | `progress` (optional) is from 0 to 1 |
  | `held` | So much would be deleted that a person has to agree: `held` is how many files and folders, `held_why` why. Everything else goes on |
  | `paused` | By a person |
  | `failed` | `error` says why. It is tried again by itself |

- `files` is how many files the copied side has, `last` when something was copied or deleted last, `skipped` (optional) how many links and other things are left alone. All are left out until they are known.

### POST /api/app/syncs/preview

The body of `start`. Says what would happen at first, and changes nothing: `{"copy": 3, "bytes": 4096, "delete": 1, "files": [{"path": "old.html", "action": "delete"}, {"path": "index.html", "action": "copy", "bytes": 4096}], "more": false}`.
Deletions come first, at most 500 files are listed. `held` (optional): why the deletions would wait for a yes. 413 `too-large` when it takes longer than 25 seconds.

### POST /api/app/syncs/start

`{"server": "web-01", "local": "/Users/ada/site", "remote": "/srv/site", "from": "local", "no_delete": false, "keep": true, "name": "site"}`. Answer: `{"sync": {...}}`.

- 409 `confirm-required` when something would be deleted, with its names in `conditions`; send `"confirmed": true` after the user agreed. A lot at once is `held` all the same.
- 409 `conflict` when it would write into the folders of another one. 403 `forbidden` for Fleet's own files, 429 `busy` for more than 32.

### POST /api/app/syncs/pause, /resume, /stop, /allow

`?id=ID`. `allow` lets the deletions through that are held now, once; 409 `conflict` when there are none. `stop` ends it for good and leaves all files as they are: `{"status": "ok"}`. The others answer `{"sync": {...}}`.

## Notifications

Where Fleet sends a message when something happens (`fleet notify`). An address lets anybody who has it write there, so it can be replaced, but no endpoint gives it back.

### GET /api/app/notify/list

```json
{"targets": [{"id": "k3v9q2mxw7ab", "kind": "slack", "shown": "hooks.slack.com/…", "events": ["offline", "job-failed"], "internal": false, "signed": false}],
 "events": [{"id": "offline", "title": "A server stops answering"}]}
```

`kind` is `slack` or `webhook`. `internal`: the address may be inside your own network. `signed`: messages carry a signature. `events` at the end are all there are, in the order to show them.

### POST /api/app/notify/save

`{"kind": "webhook", "url": "https://...", "events": ["offline"], "internal": false, "secret": "..."}` adds one; with `id` it changes that one. Then `url` and `secret` stay what they are when they are left out,
`kind` cannot change, and `"unsigned": true` takes the secret away. A secret has 16 characters or more and is for `webhook` only. Answer: `{"target": {...}}`. 409 `exists` when the address has messages already.

### POST /api/app/notify/test, POST /api/app/notify/remove

`?id=ID`. `test` sends a message now and answers `{"arrived": true}`, or `{"arrived": false, "error": "..."}`.

## Backups

A backup holds the whole controller, with its keys and secrets. Its file can be read by you alone.

### GET /api/app/backups/list

```json
{"backups": [{"file": "/Users/ada/.cenvero-fleet-backups/fleet-backup-20261226-020000.tar.gz", "created": "2026-12-26T02:00:00Z", "bytes": 48000000, "scheduled": true}],
 "schedule": {"every": "day", "keep": 7, "folder": "/Users/ada/.cenvero-fleet-backups", "next": "2026-12-27T02:00:00Z"}, "making": false}
```

The newest first: those Fleet has made, also with `fleet backup`, and whose file is there. A restore keeps the list. `schedule.every` is `day`, `week` or empty for never, and `error` (optional) says why the last one could not be made; it is tried again
every hour. `making`: one is being made now.

### POST /api/app/backups/make

`{"folder": "/Users/ada/Backups"}`, or `{}` for the usual folder beside the controller's. Answer: `{"backup": {...}}`, or `{"making": true}` when it takes longer than 25 seconds; the list has it in the end.
409 `conflict` while one is being made, 403 `forbidden` for a folder of the controller itself.

### GET /api/app/backups/check

`?file=PATH` looks into any file, without unpacking it: `{"created": "...", "bytes": 48000000, "version": "v3.0.0", "alias": "fleet", "servers": 12, "keys": true, "secrets": true}`.
`problem` (optional) says why this Fleet cannot restore it. 400 `bad-request` when it is no backup, or damaged. To restore one, the user quits the app (it would start the daemon again
when the connection ends), then runs `fleet stop` and `fleet config restore FILE` in a terminal. While the daemon runs, that refuses and changes nothing.

### POST /api/app/backups/schedule

`{"every": "day", "keep": 7, "folder": ""}`. The background helper makes them, whether or not the daemon runs, and deletes its own oldest ones beyond `keep`. It never deletes one that a person made. A folder on a disk that is not
connected is an `error`, and is not made anew in its place.

### POST /api/app/backups/remove

`?file=PATH` deletes a backup of the list. 404 `not-found` for every other file.

## Templates

What a kind of server needs: open ports, firewall rules and services to look after (`fleet template`).

### GET /api/app/templates/list, GET /api/app/templates/template

`{"templates": [{"name": "web", "description": "Web server basics", "services": 2, "ports": [80, 443], "rules": 0, "used_by": ["web-01"]}]}`. `error` (optional) says why one cannot be read.

`template?name=web` answers `{"template": {"name": "web", "description": "...", "services": [{"name": "nginx", "critical": true, "log_path": "/var/log/nginx/access.log", "action": "restart"}], "ports": [80, 443], "rules": [], "firewall": true}}`.
`firewall` switches it on or off, and is left out when it stays as it is. `action` is `start`, `stop` or `restart`.

### POST /api/app/templates/save, POST /api/app/templates/remove

`save` takes these fields, and `"new": true` (409 `exists` instead of replacing one) or `previous`, the template as the app read it (409 `conflict` when it is another by now). `remove?name=web` leaves the servers as they are.

### POST /api/app/templates/plan, POST /api/app/templates/apply

`{"name": "web", "server": "web-01"}`. `plan` asks the server what it has, and changes nothing: `{"steps": [{"title": "Open port 80", "state": "same"}, {"title": "Look after the service nginx", "state": "new"}], "changes": 1}`.

`apply` asks first with what changes in `conditions`; send `"confirmed": true` after the user agreed. 409 `lockout` when Fleet would lose the server; 502 `failed` when a step fails. What was done before stays.

## Scripts

What `fleet automation` keeps.

### GET /api/app/scripts/list, GET /api/app/scripts/script

`{"scripts": [{"name": "backup-postgres", "title": "Back up PostgreSQL", "lines": 14, "changed": "2026-12-20T09:00:00Z"}]}`. `title` is the first comment, if there is one. `script?name=` answers `{"script": {...}}` with its `text`.

### POST /api/app/scripts/save, POST /api/app/scripts/remove

`{"name": "backup-postgres", "text": "...", "new": true}`, at most 256 KiB. `new` never replaces one: 409 `exists`. `previous` is the text as the app read it: 409 `conflict` when it is another by now. `remove` takes `{"name"}`.

### POST /api/app/scripts/run

`{"name": "backup-postgres", "servers": ["db-01"], "secrets": ["PGPASSWORD=@db-password"]}`, also with `expr`, `all`, `timeout_s` and `confirmed`. It is started like [a command](#post-apiappexec), with the same answer and refusals, and followed with
`/api/app/exec/stream`. At most 16 KiB, for `sh` or, with such a first line, `bash`; 501 `unsupported` for another language.

## Agents

The agents on the servers, and whether they have this Fleet's version.

### GET /api/app/agents/list

`{"version": "v3.0.0", "agents": [{"server": "web-01", "version": "v2.7.0", "state": "old", "seen": "2026-12-26T09:58:00Z"}]}`. `state` is `current`, `old`, `newer`, `waiting` (the new one is there, and runs once somebody starts it again) or `unknown`.
`offline` is true for a server that does not answer.

### POST /api/app/agents/update

`{"servers": ["web-01", "web-02"], "at_once": 1}`, or `"all": true`. It asks first; send `"confirmed": true`. Answer: `{"id"}`, and `GET /api/app/agents/stream?id=ID` or `GET /api/app/agents/update?id=ID` say how far it is, in one of the [stages](#stages), `agents`.

- One server after the other, or up to 8 with `at_once`. The next ones follow when those before are back with the new version. After the first failure the rest is left alone: the result is `partial`, and `details` says what became of each.
- A server that does not answer stops nothing. An agent that is newer than this Fleet stays.
- 409 `conflict` while one runs. A round that was started in a terminal, or by itself, ends it with `conflict` too. 501 `unsupported` in a development build.

### GET /api/app/agents/auto, POST /api/app/agents/auto

`{"enabled": true, "updates": true, "running": false, "next": "2026-12-26T11:00:00Z", "last": {"at": "2026-12-26T10:00:00Z", "updated": 2, "current": 10, "failed": 0, "left": 0, "failed_on": []}}`: what Fleet does by itself every hour.
With `updates` false it does not update, and `why` (optional) says why. `POST` takes `{"enabled": false}` and answers the same.

## New servers that connect to Fleet

For a server that Fleet cannot reach, such as one behind a firewall: it connects to Fleet, and shows a code the first time.

### POST /api/app/enroll/start

`{"name": "web-09", "address": "fleet.example.com", "hours": 24}`. `address` is where the server finds this computer, with or without a port; left out, it is an address of this computer.

```json
{"server": "web-09", "code": "...", "until": "2026-12-27T10:00:00Z", "controller": "fleet.example.com:9443", "fingerprint": "SHA256:...",
 "line": "f=$(mktemp) && echo H4sI... | base64 -d | gzip -d >\"$f\" && $(command -v sudo) sh \"$f\"; rm -f \"$f\"", "script": "#!/bin/sh\n...", "by_hand": "sudo fleet-agent reverse ..."}
```

- **`code` is shown once, and good once.** It is in none of the other fields: `line` asks for it on the terminal of the new server. So it is in no history, no list of processes and no address.
- `line` is `script`, packed. It is for Linux with systemd: it downloads the agent of this version, compares it with the sum from the signed list of releases, and installs it. When there is none, `note` says why, and only
  `by_hand` is left: for a computer that has the agent already, with the code in the file it names.
- For a server of the list whose agent was here before it asks first: 409 `confirm-required`, then `"confirmed": true`. A new code replaces the last one. 409 `exists` for a server that Fleet connects to.
- 409 `conflict` when only this computer can reach Fleet: change the setting `listen-address`, and start the daemon again.

### GET /api/app/enroll/list, POST /api/app/enroll/cancel

`{"servers": [{"server": "web-09", "state": "waiting", "until": "2026-12-27T10:00:00Z"}], "listening": true, "port": 9443, "addresses": ["192.0.2.10"]}`. `state` is `waiting`, `expired` or `arrived`, with `arrived` as the time, for a day.
`addresses` are those of this computer, for `start`; `listening` is false when others cannot reach it.

`cancel?name=web-09` takes the code back. A server that was never here leaves the list of servers too.

## Configuration of a server

### GET /api/app/connection/server

`?name=NAME`: how Fleet reaches this server, and what it uses there.

```json
{"server": "web-01", "mode": "direct", "address": "192.0.2.10", "port": 2222, "key": "", "identity": "SHA256:...", "managed": true, "default_port": 2222,
 "login": {"user": "root", "port": 22, "key": "/Users/ada/.ssh/id_ed25519", "sudo": false},
 "transfer": {"folder": "/srv/uploads", "streams": 4}}
```

- `mode` is `direct`, or `reverse` for a server that connects to Fleet itself. That one has no `address`, `port` and `key`.
- `port` is where the agent listens, `login` how Fleet signs in over SSH to set it up. A password is never kept.
- `key` is empty for Fleet's own key. `identity` is that of the agent, empty before its first answer.
- `transfer`: the folder for files without one, and how many streams a copy uses at once. Empty and 0 are Fleet's own choice.

### POST /api/app/connection/save

`{"server": "web-01", "address": "192.0.2.11", "port": 2222, "previous": {"address": "192.0.2.10", "port": 2222}}`. Every field of the answer above except `mode`, `identity`, `managed` and `default_port` can be
given; what is left out stays, inside `login` and `transfer`, too. Answer: the same as from `GET`.

Before another `address`, `port` or `key` is saved, Fleet connects with them. Nothing on the server is changed; to move the agent to another port use [`servers/setup`](#post-apiappserverssetup).

- 409 `confirm-required` when nothing answers there. With `"confirmed": true` it is saved all the same, and Fleet still expects the agent it knows.
- 409 `another-server` when an agent with another `identity` answers. It is not saved, whatever is sent.
- 409 `conflict` when address or port are not `previous` any more, or when `address`, `port` or `key` are given for a `reverse` server. 400 `bad-request`, 404 `unknown-server`.

## Settings

The settings of `config.toml` that a person may want to change, those of `fleet config set`.

### GET /api/app/settings/list

```json
{"settings": [{"key": "metrics-interval", "section": "Servers", "title": "Measure servers", "help": "How often Fleet asks every server ...", "kind": "choice", "value": "1m", "default": "1m",
  "choices": [{"value": "30s", "title": "Every 30 seconds"}, {"value": "1m", "title": "Every minute"}], "restart": true}]}
```

- They are in the order to show, those of a `section` together. `kind` is `switch` (`value` is true or false), `number` (with `min` and `max`), `text` or `choice`.
- `restart` (optional): it counts only once the daemon has been started again. All others count at once.
- `warning` (optional): what to know before it is changed.

Rules, limits of alerts, notifications and the schedule of backups are not in it: they have endpoints of their own.

### POST /api/app/settings/save

`{"key": "metrics-interval", "value": "5m", "previous": "1m"}`. Answer: `{"setting": {...}, "restart": true}`; `restart` says that this change needs one.

- 400 `bad-request` for a value it cannot have, 409 `conflict` when it is not `previous` any more.
- 409 `confirm-required` with the warning before `app.enabled` is switched off, after which no app can connect, and before `listen-address` lets other computers in. Send `"confirmed": true` after the user agreed.

## Helpers

Coding agents on this computer, and whether they know how to use Fleet (`fleet skill`).

### GET /api/app/helpers/agents

`{"agents": [{"id": "claude", "name": "Claude Code", "found": true, "state": "current", "files": ["/Users/ada/.claude/commands/fleet.md"]}]}`. `found`: the program is on this computer. `state` is `none`, `current`, `old` (as an earlier Fleet has written it)
or `changed` (somebody has changed a file, or it is not Fleet's).

### POST /api/app/helpers/install, POST /api/app/helpers/remove

`{"id": "claude"}` writes or deletes `files`, and nothing else. When somebody has changed one, nothing is done and it is 409 `confirm-required`; with `"confirmed": true` a copy is kept beside each. Answer: `{"status": "ok", "copies": []}`.

## Shared endpoints

These are the web console's own handlers. Parameters are in the query string unless stated otherwise. All
changes are POST.

### GET /api/overview

The fleet as last seen by the daemon. It contacts no server.

```json
{
  "generated_at": "2026-12-26T10:00:00Z",
  "summary": {"total": 2, "online": 1, "offline": 1, "other": 0, "alerts": {"critical": 1, "warning": 0, "info": 0}},
  "servers": [
    {
      "name": "web-01", "status": "online", "reachable": true, "mode": "direct", "address": "192.0.2.10",
      "os": "linux", "system": "Debian 13", "arch": "amd64", "node": "web-01", "agent_version": "v3.0.0", "last_seen": "2026-12-26T10:00:00Z",
      "metrics": {"at": "2026-12-26T10:00:00Z", "cpu_percent": 12.5, "memory_percent": 61, "disk_percent": 40.2, "memory_used_bytes": 5100273664, "memory_total_bytes": 8361160704, "disk_used_bytes": 32212254720, "disk_total_bytes": 80530636800, "load1": 0.4, "uptime_seconds": 864000},
      "tags": {"role": "web"}, "alerts": {"critical": 0, "warning": 0, "info": 0}
    }
  ],
  "alerts": [
    {"id": "metrics-web-02-collect-failed", "server": "web-02", "severity": "critical", "code": "metrics.collect.failed", "message": "metrics collection failed for web-02: connection refused", "created_at": "2026-12-26T09:42:00Z", "updated_at": "2026-12-26T10:00:00Z", "occurrences": 18}
  ],
  "alert_limits": {"cpu": {"warning": 80, "critical": 90}, "memory": {"warning": 85, "critical": 95}, "disk": {"warning": 85, "critical": 95}}
}
```

- `status`: `online`, `offline`, `pending` (never seen), `install-failed` or `reconcile-required`. `summary.other` counts the last three.
- `system` (optional) is the readable name of the system: "Debian 13", "Ubuntu 26.04", "macOS 26.2", "Windows Server 2025".
  Agents before v3 do not send it.
- `mode`: `direct` or `reverse`. Optional: `address`, `os`, `arch`, `node`, `agent_version`, `last_seen`, `last_error`, `metrics`, `tags`.
- In `metrics` a missing percentage means "unknown", not 0.
- `alert_limits` are the readings, in percent, from which there is an alert; colour a reading by them.
- `alerts` are the open ones: neither acknowledged nor suppressed. `alerts_error` and `tags_error` (optional) say why alerts or tags are missing.

### GET /api/servers

The places the file manager can show.

```json
{
  "local": {"name": "", "reachable": true, "os": "darwin", "path_style": "posix", "initial_root": "/Users/ada", "browse_root": "/", "case_insensitive": true},
  "servers": [
    {"name": "web-01", "reachable": true, "mode": "direct", "os": "linux", "path_style": "posix", "initial_root": "/", "browse_root": "/", "case_insensitive": false}
  ]
}
```

`path_style` is `posix` or `windows`. Start in `initial_root`; `browse_root` is the top.

### GET /api/list

`?server=&path=/srv&hidden=1`. The contents of a folder. `path` must be absolute; for Local an empty one is the start folder. Without `hidden=1` names that begin with a dot are left out.

```json
{
  "path": "/srv",
  "entries": [
    {"name": "app", "path": "/srv/app", "size": 4096, "mode": 2147484141, "type": "directory", "is_dir": true, "mod_time": "2026-12-01T12:00:00Z"},
    {"name": "notes.txt", "path": "/srv/notes.txt", "size": 120, "mode": 420, "type": "file", "is_dir": false, "mod_time": "2026-12-20T08:30:00Z"}
  ],
  "case_insensitive": false
}
```

- `type`: `file`, `directory`, `symlink` or `other`; old agents leave it out. `is_symlink` is set for links. `mode & 0777` are the permission bits.
- A name that is not valid UTF-8 also has `name_b64` and `path_b64`; such an entry can be shown but not opened by its `name`.
- `left_out` is there when a server has named files in a way that no file can be called: how many, with the first of the names in `left_out_names`,
  made safe to show. They are no entries, and a folder that has some can't be copied or moved as a whole.
- A `name` can still hold characters that can't be seen or that turn the order of the letters around. Write those out when you show it, and check a name
  before you join it to the path of another place: it has to be one name there, without `/` or `\`.
- 403 `forbidden` for the controller's own config directory, the backups of it and key files. A folder you chose for backups opens, without
  the backups in it, but cannot be copied, moved, deleted or kept the same as a whole. The [Backups](#backups) endpoints do work with them.

### GET /api/read

`?server=&path=`. A text file of up to 2 MiB, for an editor: `{"content": "...", "size": 120, "sha256": "9f86d0..."}`. A binary or
larger file is a 502 `failed` with a message.

### POST /api/write

`?server=&path=&base=SHA256`, with the new content as the body (at most 2 MiB). `base` is the `sha256` from `/api/read`; with it a file that changed
meanwhile is not overwritten (409 `conflict`). Answer: `{"status": "ok", "sha256": "60303a..."}`. 409 `cannot_replace` means that the
server cannot replace the file atomically; after asking the user, send it again with `&in_place=1`. 413 `too-large`.

### GET /api/preview

`?server=&path=&kind=text`. The first part (at most 256 KiB) of a file as text:

```json
{"content": "line 1\n", "size": 120, "truncated": false, "binary": false}
```

With `binary` true `content` is empty. `kind=image` returns the bytes of a PNG, JPEG, GIF, WebP, AVIF, BMP or ICO file with its
`Content-Type`; 413 `too-large` for one over 25 MiB, 415 `unsupported` for another type.

### GET /api/checksum

`?server=&path=`. Answer: `{"sha256": "9f86d0..."}`.

### GET /api/formats

The archive formats for `/api/compress`: `["zip", "tar.gz", "tar.bz2", "tar.xz", "tar"]`.

### Changing files

All POST, all answer `{"status": "ok"}` unless stated. 409 `exists` when the target name is taken. A path with `.` or `..` as a part is refused (400), on this
machine and on servers.

| Endpoint | Parameters | Notes |
|---|---|---|
| `/api/mkdir` | `server`, `dir`, `name` | A new folder |
| `/api/touch` | `server`, `dir`, `name` | A new empty file |
| `/api/mv` | `server`, `from`, and `name` (rename in place) or `to` | Within one server |
| `/api/rm` | `server`, `path`, `recursive=true` | Without `recursive` a folder must be empty. There is no way back |
| `/api/chmod` | `server`, `path`, `mode` (octal, `644`) | |
| `/api/duplicate` | `server`, `path` | Also returns `path`, the copy |
| `/api/compress` | `server`, `dir`, `archive`, `format`, `name` (repeated), `overwrite=1` | Query or form body |
| `/api/extract` | `server`, `path` | Into the folder the archive is in |

### POST /api/copy, POST /api/move

`?srcServer=&srcPath=&dstServer=&dstPath=&recursive=1`. Between any two places; `recursive=1` for folders. `dstPath` is the full target path. Answer:
`{"id": "0123456789abcdef0123456789abcdef"}`, a transfer.

A file that comes from a server to a Mac or a Windows computer gets the mark that a browser gives to a download (`com.apple.quarantine`, `Zone.Identifier`), so the system
asks before it runs it. What `/api/extract` unpacks from such an archive and what is copied from such a file has the mark, too.

### POST /api/upload

`?server=&dir=&name=`, with the file as the body. Answer: `{"id": "...", "remote_path": "/srv/notes.txt"}`, a transfer that goes on after the answer. For Local
(`server` empty) the file is written when the answer comes: `{"local_path": "/Users/ada/notes.txt"}`. An existing file is replaced; ask first. For a file on this
machine prefer `/api/copy` with an empty `srcServer`: it reads the file directly and shows progress from the start.

### GET /api/download

`?server=&path=`, optionally `&track=ID` (16 to 64 lowercase hex digits you choose) to see it among the transfers and to cancel it. The
file's bytes, with `Content-Length`. A connection that ends early means that the download failed; never keep such a
file. To save a file on this machine prefer `/api/copy` with an empty `dstServer`.

### GET /api/transfers

```json
{
  "transfers": [
    {"bytes_done": 1048576, "total_bytes": 4194304, "rate_per_sec": 524288, "active_streams": 4, "percent": 25, "done": false, "id": "0123456789abcdef0123456789abcdef", "kind": "copy", "label": "backup.tar", "src_path": "/Users/ada/backup.tar", "dst_server": "web-01", "dst_path": "/srv/backup.tar", "started_at": "2026-12-26T10:00:00Z"}
  ]
}
```

Oldest first. `kind`: `upload`, `download`, `copy` or `move`. `error` is set for a failed one, `cancellable` and `cancelled` when true. A finished one stays for 30 seconds.

### GET /api/transfers/stream (stream)

Events without a name: `data:` is an array of transfers as above. The first has all of them, later ones only those that changed.

### GET /api/progress (stream)

`?id=ID`. The same for one transfer; `data:` is one object. It ends after `"done": true`, or with `event: gone` when there is no such transfer.

### POST /api/transfers/cancel

`?id=ID`. `{"status": "cancelling"}`. Only a download that has `cancellable` can be; otherwise 409 `conflict`.

### GET /api/commands

The fleet commands the app can run, from the command line itself: `{"commands": [...]}`.

```json
{
  "path": ["server", "remove"], "use": "remove <name>", "short": "Remove a server",
  "args": [{"name": "name", "required": true, "server": true}],
  "flags": [{"name": "yes", "shorthand": "y", "type": "bool", "usage": "do not ask"}],
  "destructive": true, "mutating": true, "stdin": true
}
```

`unavailable` (optional) says why a command cannot run here. Ask before a `destructive` one. Optional: `long`, `example`; in an argument `variadic` and
`suggest`; in a flag `default`, `required` and `sensitive`.

### POST /api/runs

Starts a fleet command as `fleet <path> <args>`.

```json
{"path": ["server", "reconnect"], "args": ["web-01"], "stdin": "", "background": false}
```

Answer: `{"run": {...}}` as below. `stdin` only for commands that have `stdin`. `background: true` marks a read that only feeds a page. 400 `cannot-run` with the reason,
429 `busy` when 8 are running.

### GET /api/runs

`{"runs": [...]}`, newest first:

```json
{"id": "a1b2c3d4e5f60718", "path": ["server", "reconnect"], "command": ["fleet", "server", "reconnect", "web-01"], "state": "running", "exit_code": 0, "started": "2026-12-26T10:00:00Z", "bytes": 120, "last_seq": 3}
```

`state`: `running`, `ok`, `failed` or `cancelled`. Optional: `error`, `ended`, `truncated`, `background`. With `?id=ID`: `{"run": {...}, "output": [{"seq": 1, "stream": "out", "text": "..."}]}`.
`stream` is `out` or `err`.

### GET /api/runs/stream (stream)

`?id=ID&after=SEQ`. `event: chunk` with `{"seq", "stream", "text"}` and `event: status` with the run. It ends after the status of a finished run.

### POST /api/runs/cancel, POST /api/runs/clear

`?id=ID` stops one: `{"status": "cancelling"}`, or 409 `conflict`. `clear` forgets the finished ones: `{"removed": 3}`.

### GET /api/term

```json
{
  "supported": true,
  "sessions": [{"id": "0f1e2d3c4b5a6978", "server": "web-01", "state": "running", "exit_code": 0, "started": "2026-12-26T10:00:00Z", "cols": 120, "rows": 32}]
}
```

`state`: `running` or `exited`. Optional: `error`, `ended`. `supported` is false on a controller without pseudo-terminals.

### POST /api/term/open

`?server=NAME&cols=120&rows=32`. Opens a shell through `fleet ssh`. Answer: `{"session": {...}}`. Only servers in direct mode (400); 429 `busy`
beyond 8; 501 `unsupported`.

403 `blocked` while the user has any rule for commands (`rules/list`), whether it is one for what never runs or for what asks first: what is
typed in a shell cannot be checked, so none is opened, for any server, and nothing lifts that but taking all rules away. `message` says why and
`hint` what one can do instead. The same goes for `fleet ssh`, for `s` in `fleet dashboard` and for the Terminal view of `fleet console`. A shell
that is open already stays open when a rule is added. When the file with the rules is damaged, it is `blocked` as well.

The app is the terminal: like xterm it has to answer what programs ask it. `fleet ssh` itself asks for the background
colour (`ESC ] 11 ; ? ESC \`) and the cursor position (`ESC [ 6 n`) when it starts. Without an answer it waits up to 5
seconds, and what is typed meanwhile can be lost.

### GET /api/term/stream (stream)

`?id=ID&after=SEQ`. `event: data`: `data:` is the output in base64 (not JSON), `id:` the position to go on from. `event: exit` with the session comes last. A session keeps the last 1 MiB of what it has sent, for a
stream that comes back. While somebody watches, nothing is dropped: when 1 MiB waits to be sent, the program on the
server waits too. While nobody does, the program goes on, and who comes back gets what was not sent yet, at most the newest 8 MiB. A session
that nobody watches is closed after 15 minutes. At most 4 streams per session.

### POST /api/term/input, POST /api/term/resize, POST /api/term/close

- `input?id=ID` with the bytes to type as the body (at most 64 KiB): 204. 409 `conflict` when it has ended.
- `resize?id=ID&cols=&rows=`: 204.
- `close?id=ID`: `{"status": "closed"}`. On an ended session it forgets it.

## Adding endpoints

`internal/appapi` serves `/api/app/...`. Another package adds its own routes and event topics with an
`appapi.Extension`, which `appExtensions` in `internal/cli/app_endpoint.go` lists:

```go
appapi.Extension{
	Feature: "demo", // in hello's features; the routes are below /api/app/demo/
	Register: func(r *appapi.Registrar) error {
		r.Handle(http.MethodGet, "/things", func(w http.ResponseWriter, req *http.Request) {
			appapi.WriteJSON(w, listThings(r.App()))
		})
		r.Watch("demo.things", filepath.Join(r.App().ConfigDir, "things")) // changes by other processes
		return nil
	},
	Busy: func() int { return runningThings() }, // keeps connect from restarting the daemon
}
```

`Extension.Wanted` says that something is to go on before an app connects, such as tunnels that are kept. `Registrar.ShowNow` and
`ShowGlance` (or `ShowGlanceAs`, under another name) add to [now and glance](#now-and-glance); `follows` in `events.go` lists the topics that stand for them. `Registrar.Refused` and `Policy`
apply the command policy, `Failed` answers with an error.

`Watch` looks at files, or at all of a folder. `WatchNames` only at which files a folder has: the records of the servers are written with every reading, so a list
that shows their names uses that. `WatchServers` asks what a list shows of each record, for one that shows more.

`Registrar.Notify` reports a change made in the daemon itself, `Registrar.Context` ends when the daemon stops, and
`Registrar.FleetCommand` builds a fleet command whose audit entries name the app. `appapi.WriteError`, `ReadJSON` and
`OpenStream` keep to the conventions above.
