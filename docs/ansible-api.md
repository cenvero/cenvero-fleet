# Ansible API for the app

Endpoints under `/api/app/ansible/` of the app's socket, whose conventions apply (see
[app-api.md](app-api.md)); `hello` lists the feature as `ansible`. They do what
`fleet ansible` does in a terminal (see [ansible.md](ansible.md)), with the same
rules, and runs started in one place show up in the other.

- Requests and answers are JSON. Times are RFC 3339 in UTC.
- Unknown members must be ignored, by both sides.
- Lists are always arrays, never `null`. A member marked *optional* below is left
  out when it is empty.
- All texts that came from Ansible or a server (names, messages, output, diffs)
  are redacted by the output policy and cut to a bounded length. Show them as
  plain text.

An error is an HTTP status with

```json
{"error": {"code": "confirm-required", "message": "site.yml matches the command policy's confirm pattern \"reboot\"", "hint": "Send \"confirm\": true to run it anyway."}}
```

| status | code | meaning |
|---|---|---|
| 400 | `bad-request` | the request is malformed, or names something that is not there |
| 403 | `blocked` | the command policy forbids it |
| 404 | `not-found` | no such run |
| 409 | `confirm-required` | the policy wants an explicit confirmation: ask, then send `"confirm": true` |
| 409 | `not-installed` | Ansible is not installed: offer the installation |
| 409 | `conflict` | the run is not in a state for this, or an installation is already going on |
| 429 | `busy` | too many runs at once |
| 503 | `stopping` | the daemon is stopping; nothing was started |
| 501 | `unsupported` | this controller cannot run Ansible (Windows) |
| 500 | `internal` | anything else |

## Events

The app's event stream (`GET /api/app/events`) reports these topics:

| topic | read again |
|---|---|
| `ansible.runs` | `GET runs` (a run was created, ended or was decided about) |
| `ansible.library` | `GET library` |
| `ansible.status` | `GET status` (an installation made progress or ended) |

## GET status

Can Ansible run here, and which one is used?

```json
{
  "supported": true,
  "ready": true,
  "ansible": {
    "path": "/Users/ada/.cenvero-fleet/data/ansible/env-2.22.1-5f3a/bin/ansible-playbook",
    "version": "2.22.1",
    "origin": "fleet",
    "structured": true
  },
  "installable": true,
  "install": {"state": "idle", "log": []},
  "checks": [
    {"name": "ansible-playbook", "ok": true, "detail": "2.22.1, installed by Fleet"},
    {"name": "live results", "ok": true, "detail": "ansible.posix.jsonl"},
    {"name": "servers", "ok": false, "detail": "1 of 12 cannot run playbooks", "hint": "old-1: its agent is too old for a reverse connection; update it with `fleet update apply --server old-1`"}
  ]
}
```

- `supported` is false on a Windows controller, with the reason in `checks`.
- `ready`: a run can be started. `ansible` is `null` when none was found.
- `origin`: `fleet` (installed by Fleet) or `system` (found on this computer).
- `structured`: results arrive as Ansible produces them. When false, Fleet reads them
  from Ansible's ordinary output; everything works, with less detail.
- `installable`: a suitable Python was found. If not, a check says what is needed.
- `install.state`: `idle`, `running`, `done` or `failed` (then with `error`).
  `log` holds the lines so far.

## POST install

Installs `ansible-core` from PyPI into a private environment of Fleet. Only do this
when the user asked for it. No body. Answers `202` with the `install` object; follow it
with `GET status` on every `ansible.status` event.

```json
{"state": "running", "log": ["Python 3.13.5 at /opt/homebrew/bin/python3.13"]}
```

## GET library

The playbooks in the folders the user registered.

```json
{
  "folders": [
    {
      "path": "/Users/ada/ansible",
      "name": "ansible",
      "playbooks": [
        {
          "path": "/Users/ada/ansible/site.yml",
          "name": "site.yml",
          "plays": [{"name": "Web servers", "hosts": "role_web"}],
          "prompts": false,
          "modified_at": "2026-12-20T09:12:44Z",
          "last_run": {"id": "20261226-101500-3fa9c1d2", "state": "succeeded", "check": false, "created_at": "2026-12-26T10:15:00Z"}
        }
      ]
    },
    {"path": "/Volumes/usb/ansible", "name": "ansible", "playbooks": [], "error": "the folder does not exist"}
  ]
}
```

- `plays[].hosts` is the play's host pattern as written; `""` for an `import_playbook`.
- `prompts`: the playbook has `vars_prompt`. Nobody can be asked during a run, so
  these variables take their defaults unless given in `extra_vars`.
- *optional*: `last_run`, `error`, and `truncated` when a folder has more than 500
  playbooks.

## POST library

`{"path": "/Users/ada/ansible"}` registers a folder; `POST library/remove` with the
same body forgets it (the files stay). Both answer like `GET library`.

## GET inventory

`?servers=web-01,web-02`, `?group=role=web` or `?all=1`: what Ansible will be told
about these servers.

```json
{
  "servers": [
    {"name": "web-01", "groups": ["env_prod", "role_web"], "vars": {"ansible_host": "10.0.0.11", "fleet_mode": "direct", "fleet_os": "linux", "fleet_tags": {"env": "prod", "role": "web"}}}
  ],
  "groups": [
    {"name": "env_prod", "servers": ["web-01"]},
    {"name": "role_web", "servers": ["web-01"]}
  ],
  "unsupported": [
    {"server": "old-1", "reason": "its agent is too old for a reverse connection; update it with `fleet update apply --server old-1`"}
  ]
}
```

A tag `role=web` makes the group `role_web`. The tag `ansible_groups=webservers+eu`
puts a server into the groups `webservers` and `eu`, for playbooks that already use
such names. Every server is in `all`.

## POST check

The same body as `POST runs`. Starts nothing; says what a run would be, for a
confirmation.

```json
{
  "name": "site.yml",
  "project": "/Users/ada/ansible",
  "digest": "9c1e0d5b7a...",
  "servers": ["web-01", "web-02"],
  "config": "/Users/ada/ansible/ansible.cfg",
  "confirm_required": false,
  "warnings": ["old-1 cannot run playbooks: its agent is too old for a reverse connection; update it with `fleet update apply --server old-1`"]
}
```

*optional*: `digest`, `config` (the `ansible.cfg` in force) and `confirm_reason`.

## POST runs

```json
{
  "playbook": "/Users/ada/ansible/site.yml",
  "servers": ["web-01", "web-02"],
  "check": false,
  "diff": true,
  "tags": ["nginx"],
  "extra_vars": ["release=2.4.1"],
  "vars": {"motd": "hello"},
  "become": true,
  "become_password": "…",
  "require_approval": false,
  "confirm": false
}
```

Only `playbook` and one of `servers`, `group` (a tag expression) and `all` (`true`) are
required. The playbook must be in a registered folder.

| member | like |
|---|---|
| `check`, `diff` | `--check`, `--diff` |
| `limit` | `--limit` |
| `tags`, `skip_tags` | `--tags`, `--skip-tags` (arrays) |
| `extra_vars` | `-e` (array of `key=value`, JSON or `@file`) |
| `vars` | an object with extra variables; wins over `extra_vars` |
| `become`, `become_user` | `--become`, `--become-user` |
| `become_password`, `vault_password` | typed in by the user; used once, never stored |
| `become_password_secret`, `vault_password_secret` | the name of a secret in Fleet's store |
| `vault_password_file` | `--vault-password-file` |
| `forks`, `start_at_task`, `verbosity` (0 to 4), `pipelining` | the option of the same name |
| `require_approval` | stage the run; somebody has to approve it first |
| `confirm` | the user confirmed what `confirm-required` was about |

Answers `202` with the run:

```json
{
  "id": "20261226-101500-3fa9c1d2",
  "state": "running",
  "playbook": "/Users/ada/ansible/site.yml",
  "name": "site.yml",
  "project": "/Users/ada/ansible",
  "digest": "9c1e0d5b7a...",
  "servers": ["web-01", "web-02"],
  "check": false,
  "diff": true,
  "options": ["--tags", "nginx", "-e", "release=2.4.1", "--become"],
  "requested_by": "ada (app)",
  "source": "app",
  "ansible_version": "2.22.1",
  "created_at": "2026-12-26T10:15:00.602Z",
  "started_at": "2026-12-26T10:15:01.257Z",
  "duration_ms": 0,
  "recap": []
}
```

States: `waiting` (for approval), `running`, `succeeded`, `failed` (a task failed or a
server was unreachable), `error` (Ansible could not run the playbook at all; see
`error`), `canceled`, `rejected`, `expired` (not approved in time) and `interrupted`
(the fleet process that ran it went away).

*optional*: `digest`, `digest_note`, `approval_id`, `approved_by`, `ansible_version`,
`started_at`, `ended_at`, `exit_code`, `error`, `current_task`, `truncated`.

With `require_approval` a run needs its passwords as `*_secret`, because typed ones are
not stored.

## GET runs

`?limit=50&before=<id>&playbook=<path>`, all optional. Newest first; `before` is the
`id` of the last run of the previous page.

```json
{"runs": [ {"id": "20261226-101500-3fa9c1d2", "state": "succeeded", "...": "as above"} ], "more": false}
```

## GET run

`?id=…`: the run with its plays, tasks and results. The matrix of tasks and servers is
`plays[].tasks[].results[]`.

```json
{
  "id": "20261226-101500-3fa9c1d2",
  "state": "failed",
  "...": "as above",
  "ended_at": "2026-12-26T10:15:09Z",
  "duration_ms": 9120,
  "exit_code": 2,
  "recap": [
    {"server": "web-01", "status": "changed", "ok": 3, "changed": 1, "failed": 0, "skipped": 0, "unreachable": 0, "ignored": 0, "rescued": 0},
    {"server": "web-02", "status": "failed", "ok": 1, "changed": 0, "failed": 1, "skipped": 0, "unreachable": 0, "ignored": 0, "rescued": 0}
  ],
  "plays": [
    {
      "id": 1,
      "name": "Web servers",
      "tasks": [
        {
          "id": 2,
          "play": 1,
          "name": "Install the config",
          "action": "template",
          "path": "roles/nginx/tasks/main.yml:4",
          "started_at": "2026-12-26T10:15:02Z",
          "results": [
            {"task": 2, "server": "web-01", "status": "changed", "action": "template", "diff": "--- before\n+++ after\n@@ -1 +1 @@\n-worker 1;\n+worker 4;\n", "duration_ms": 812},
            {"task": 2, "server": "web-02", "status": "failed", "action": "template", "message": "Destination directory /etc/nginx does not exist", "duration_ms": 640}
          ]
        }
      ]
    }
  ],
  "output": [{"stream": "stderr", "text": "[WARNING]: Platform linux on host web-01 is using the discovered Python interpreter"}],
  "last_seq": 11
}
```

- `status`: `ok`, `changed`, `failed`, `skipped` or `unreachable`. A failure with
  `"ignored": true` did not stop the server (`ignore_errors` or `rescue`); this is known
  once the run has ended.
- A server without a result for a task has not got there yet or never ran it.
- `duration_ms` of a result counts from the task's start, as Ansible reports it.
- `recap` is empty until Ansible prints it at the end; while a run is going on,
  count `results`.
- *optional* in a result: `ignored`, `action`, `message`, `stdout`, `stderr`,
  `exit_code`, `diff`, `items` (of a loop) and `hidden` (the task has `no_log`).
- *optional* in a task: `action`, `path`, `handler` (`true` for a handler).
- Only the run's servers and the controller itself (`localhost`) have results. What Ansible prints about
  other names, such as hosts that a playbook adds itself, is in `output`.

**A run that waits for approval** (`waiting`) has `requested`: the copy that was made when it was
requested, which is what will run. Show it before asking.

```json
"requested": {
  "folder": "/Users/ada/.cenvero-fleet/data/ansible/runs/20261226-101500-3fa9c1d2/requested",
  "playbook": "- hosts: web\n  roles: [nginx]\n",
  "files": [
    {"path": "project/ansible.cfg", "bytes": 41},
    {"path": "project/roles/nginx/tasks/main.yml", "bytes": 512},
    {"path": "project/latest", "bytes": 0, "link": "roles"},
    {"path": "vars-0.yml", "bytes": 12}
  ],
  "changed": false
}
```

- `folder` is where the files can be read; `files` are all but the playbook, at most 2000, and `more` is how
  many there are besides. `vars-N` are files with extra variables.
- `changed`: there is something else in the project folder now. The copy runs, not that. `changed_note` says why
  the folder can't be compared any more.
- `unusual_characters`: the playbook holds characters that do not show, or make it look different.
- *optional*: `more`, `changed_note`, `unusual_characters`, `link`. Without `requested` the request is from an older Fleet, and approving it answers 409
  `conflict`.

## GET run/stream

`?id=…&after=<last_seq>`: the run as server-sent events, from the first one after
`after` (default 0: all of them). Read `GET run` first and continue with its `last_seq`,
or build everything from the stream. After a lost connection, `Last-Event-ID` does the
same as `after`.

```
id: 9
event: play
data: {"seq":9,"at":"2026-12-26T10:15:01Z","type":"play","play":{"id":1,"name":"Web servers"}}

id: 10
event: task
data: {"seq":10,"at":"2026-12-26T10:15:02Z","type":"task","task":{"id":2,"play":1,"name":"Install the config","path":"roles/nginx/tasks/main.yml:4"}}

id: 11
event: result
data: {"seq":11,"at":"2026-12-26T10:15:03Z","type":"result","result":{"task":2,"server":"web-01","status":"changed","action":"template","duration_ms":812}}
```

| event | member | meaning |
|---|---|---|
| `run` | `run` | the run changed state or got its recap; replaces the one you have |
| `play` | `play` | a play began |
| `task` | `task` | a task began |
| `result` | `result` | a task ended on a server |
| `output` | `output` | other text from Ansible, such as a warning |

The stream ends after the `run` event with a finished state. A comment line
(`: ping`) comes at least every 15 seconds.

## POST run/cancel

`{"id": "…"}`. Stops the run and what it is running on the servers. Answers `202` with
the run, which is `canceled` a moment later. A waiting run is withdrawn.

## POST run/approve and run/reject

`{"id": "…"}`, the id of a waiting **run**. Approving starts it, with the content it was requested
with, and answers like `POST runs`. Show `requested` of `GET run`, `servers`, `check` and `options`
before asking.

Such requests are also in the general list of approvals (`GET /api/app/approvals`), with an
`ansible` member that holds the `run_id`. Rejecting works there too; approving is only
possible here.
