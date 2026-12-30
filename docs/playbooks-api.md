# Playbooks API for the app

Endpoints under `/api/app/playbooks/` of the app's socket, for Fleet's own playbooks (see
[playbooks.md](playbooks.md)). `hello` lists the feature as `playbooks`. The conventions of
[app-api.md](app-api.md) apply.

They have the same paths, JSON, states, errors and events as those for
[Ansible](ansible-api.md), so one view can show the results of both. This page describes what
differs and what is only here.

| endpoint | |
|---|---|
| `GET library`, `POST library`, `POST library/remove` | [the playbooks](#library) |
| `GET catalog` | what a step can be |
| `GET starters`, `GET secrets` | for the editor |
| `GET playbook`, `POST playbook`, `POST playbook/new`, `POST playbook/remove`, `POST playbook/file` | [the editor](#the-editor) |
| `POST check`, `POST runs` | [starting](#starting) |
| `GET runs`, `GET run`, `GET run/stream`, `POST run/cancel`, `POST run/approve`, `POST run/reject` | as for Ansible |
| `POST run/answer` | [answering a question](#post-runanswer) |

Topics of the event stream: `playbooks.runs` (a run was created, asked something, was answered,
ended or was decided about) and `playbooks.library` (also when another program changed a playbook).

More errors than Ansible's:

| status | code | meaning |
|---|---|---|
| 400 | `bad-playbook` | something is wrong with the playbook; `step` (from 0) and `field` say where |
| 409 | `changed` | the file is not the one with that digest any more |

`not-installed` and `unsupported` do not occur: these playbooks run everywhere.

## Library

As for Ansible, except that the first folder is always Fleet's own. It is made when needed
and can't be removed.

```json
{
  "folders": [
    {
      "path": "/Users/ada/.cenvero-fleet/playbooks",
      "name": "My playbooks",
      "own": true,
      "playbooks": [
        {
          "path": "/Users/ada/.cenvero-fleet/playbooks/release-the-shop.yaml",
          "name": "release-the-shop.yaml",
          "title": "Release the shop",
          "about": "Takes one web server after the other.",
          "hosts": "role=web",
          "steps": 5,
          "kinds": ["package", "file", "service", "command"],
          "modified_at": "2026-12-26T09:12:44Z",
          "last_run": {"id": "20261226-101500-3fa9c1d2", "state": "succeeded", "check": false, "created_at": "2026-12-26T10:15:00Z"}
        }
      ]
    }
  ]
}
```

- `steps` is their number, `kinds` their kinds in order, each once.
- *optional*: `last_run`, and `error`, a sentence that says why the playbook can't be run.
- In registered folders only YAML files with `steps` at the top are listed.

## GET catalog

What a step can be. An editor builds its menu and forms from this.

```json
{
  "steps": [
    {
      "kind": "package",
      "title": "Software",
      "about": "Installs, updates or removes a package.",
      "systems": ["linux"],
      "undo": "Fleet removes it again if this step installed it.",
      "fields": [
        {"id": "name", "title": "Package", "kind": "list", "optional": false},
        {"id": "state", "title": "It should be", "kind": "choice", "optional": true, "default": "installed",
         "choices": [{"id": "installed", "title": "Installed"}, {"id": "latest", "title": "Up to date"}, {"id": "removed", "title": "Removed"}]}
      ]
    }
  ],
  "options": [{"id": "timeout", "title": "Give up after", "kind": "duration", "optional": true}]
}
```

- `undo` is empty when a step of this kind can't be undone.
- `one_of`: of the fields with the same value exactly one is filled in. `needs`: only together with
  that other field. `about` explains a field further. All three are *optional*.
- Kinds of fields: `text`, `list` (of texts; with `choices` only those), `long` (several lines),
  `command`, `choice`, `toggle`, `number`, `duration` (`"5m"`), `path` (on the server), `file` (in the
  playbook's folder), `service`, `steps` (names of earlier steps), `tags` (a tag expression) and
  `retry` (`{"times": 3, "wait": "5s"}`).
- A `toggle` that is not there says nothing: `at_boot` of a service is then left as it is.
- `restart` has the field `how`, `ask` the field `question`, `updates` has none.

## The editor

### GET playbook

`?path=…`, a playbook in a library folder.

```json
{
  "path": "/Users/ada/.cenvero-fleet/playbooks/release-the-shop.yaml",
  "name": "release-the-shop.yaml",
  "digest": "9c1e0d5b7a...",
  "title": "Release the shop",
  "about": "",
  "hosts": "role=web",
  "on_fail": "rollback",
  "inputs": [{"name": "version", "label": "Version", "about": "", "default": "4.12", "choices": [], "required": false, "secret": ""}],
  "rollout": {"first": 1, "at_once": "25%", "stop_after": 1, "pause": "30s"},
  "steps": [
    {
      "name": "Install the web server",
      "kind": "package",
      "summary": "Installs nginx",
      "undo": true,
      "fields": {"name": ["nginx"], "state": "installed"},
      "options": {"if_changed": [], "timeout": "5m"}
    }
  ],
  "servers": ["web-01", "web-02"],
  "text": "name: Release the shop\n...",
  "comments": false,
  "own": true
}
```

- `fields` and `options` hold what the file says, and the defaults of fields. `summary` and
  `undo` are for display.
- `rollout`: what is not set is `0` or `""`. `at_once` is a string, also for a number.
- `servers`: the ones `hosts` means at the moment.
- `comments`: the file has comments. Saving it as `playbook` loses them, so ask first.
- `error` (*optional*) says why it can't be run. A file that can't be read as a playbook answers with
  its `text`, `digest` and `error`, so that it can be repaired.

### POST playbook

Saves and answers like `GET playbook`. Send what the editor has:

```json
{"path": "…", "digest": "9c1e…", "playbook": {"title": "…", "about": "", "hosts": "", "on_fail": "stop", "inputs": [], "rollout": {}, "steps": []}}
```

or the file itself: `{"path": "…", "digest": "9c1e…", "text": "name: …"}`.

- `digest` is the one of the file that was read. If the file has changed since, the answer is
  409 `changed`.
- `summary` and `undo` of steps are ignored. Empty texts, `false` and `null` mean "not set".
- A playbook without steps can be saved, but not run.
- Nothing is saved with a 400 `bad-playbook`:

```json
{"error": {"code": "bad-playbook", "message": "\"99999\" is not a port from 1 to 65535", "step": 1, "field": "port"}}
```

`step` counts from 0. `field` is the id of a field or an option of that step, or `name` or `kind`.
Without `step` it is `title`, `hosts`, `on_fail`, `rollout.first`, `rollout.at_once`,
`rollout.stop_after`, `rollout.pause`, or for example `inputs.0.label`. When `text` was sent, `message`
begins with the line. If the file can't be read at all, `message` says what is usually wrong there, and
`hint` what the parser said.

### POST playbook/new

`{"title": "Release the shop", "from": "new-version"}` makes a playbook in the own folder, from a
starter or, with an empty `from`, without steps. Answers like `GET playbook`.

### POST playbook/remove

`{"path": "…"}` deletes a playbook of the own folder. Answers like `GET library`. The files beside
it stay.

### POST playbook/file

`{"path": "…", "source": "/Users/ada/shop.conf"}` copies a file of this computer to `files/` beside a
playbook of the own folder and answers with what goes into a step: `{"from": "files/shop.conf"}`.
The file can have up to 8 MB. If another file has the name already, the copy is called
`shop-2.conf`.

### GET starters and GET secrets

```json
{"starters": [{"id": "update-all", "title": "Update all servers", "about": "…", "steps": 3}]}
```

```json
{"secrets": ["deploy-token"]}
```

Only names of secrets, never values.

## Starting

`POST check` and `POST runs` take

```json
{
  "playbook": "/Users/ada/.cenvero-fleet/playbooks/release-the-shop.yaml",
  "servers": ["web-01", "web-02"],
  "check": false,
  "inputs": {"version": "4.13"},
  "on_fail": "rollback",
  "at_once": "25%",
  "require_approval": false,
  "confirm": false
}
```

Only `playbook` is required. The servers are `servers`, `group` or `all`, and without any of them
the playbook's own `hosts`. `check` is a trial: nothing is changed, and the results say what would
be. `inputs` are texts; those that are secrets can't be given. `on_fail` and `at_once` win over the
playbook's.

`POST check` answers with `name`, `title`, `project`, `digest`, `servers`, `confirm_required`,
`confirm_reason` (*optional*) and `warnings`. `POST runs` answers `202` with the run.

## Runs

A run has more than one of Ansible:

```json
{
  "id": "20261226-101500-3fa9c1d2",
  "state": "asking",
  "title": "Release the shop",
  "on_fail": "rollback",
  "inputs": [{"label": "Version", "value": "4.13"}, {"label": "Token", "value": "from deploy-token"}],
  "question": {"id": 1, "text": "Is the shop fine there?", "servers": ["web-01"]},
  "recap": [{"server": "web-01", "status": "", "ok": 4, "changed": 2, "failed": 0, "skipped": 0, "unreachable": 0, "ignored": 0, "rescued": 0}],
  "...": "as for Ansible"
}
```

- One more state: `asking`. The run waits for an answer to `question`, which is only there in this
  state. It is not a finished state. `GET runs` has it, too.
- A run that was ended by an answer is `canceled`, and `error` says so in words.
- A run ends as `interrupted` when the daemon stops. Updates and packages that are being
  installed go on at the server.
- `recap` has all servers from the start and is kept up to date, about once a second. `status` is
  `""` while the run goes on. It has one more value than Ansible's: `skipped`, when nothing at all
  was done on a server.
- There is one play. All steps come as tasks at the start, numbered from 1; `action` is the kind.
- `digest` covers the playbook and all files it names.
- `ansible_version`, `exit_code` and `diff` have no meaning here.

Results:

```json
{"task": 2, "server": "web-01", "status": "changed", "action": "file", "message": "Replaced the file", "diff": "--- …", "duration_ms": 212,
 "undo": {"status": "undone", "message": "Brought the former file back"}}
```

- `status` can also be `running`: the step has begun there. It is sent at once. More of them may
  follow with another `message` ("Installing 5 updates"). **A later result for the same task and
  server takes the place of the former one**, in the stream; `GET run` has only the latest.
- `message` is one plain sentence, for people. `stdout`, `stderr` and `diff` are for those who
  want to know more.
- `undo` (*optional*): `status` is `undone`, `failed` or `none` (there is no way back). It comes in a
  result of its own after the first one.
- A step that was not done says why in `message`, with the status `skipped`.

### POST run/answer

`{"id": "…", "yes": true}` answers the question. The answer is the run as it goes on. 409
`conflict` when nothing is asked, or somebody else was faster. "No" ends the run; what was done
is undone only if `on_fail` is `rollback`. No answer within 24 hours counts as no.

## Approvals

Requests are in the general list (`GET /api/app/approvals`) with a `playbook` member that has the
`run_id` and the `title`. Rejecting works there too. Approving answers 409 `playbook-run` there:
use `POST run/approve`. What runs is the copy that was made when the run was requested. `GET run` has it as
[`requested`](ansible-api.md#get-run) while the run waits; show it before asking.
