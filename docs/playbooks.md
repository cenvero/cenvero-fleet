# Playbooks

A playbook is a file with steps that Fleet does on servers, one after the other: install a
package, write a file, restart a service, run a command. A step that is done already is
left alone, so a playbook can be run as often as you like, and what it changed can be
undone when a later step fails.

Playbooks need nothing installed, neither on your computer nor on the servers, and they run
on every controller, Windows included. The Mac and Windows apps make and run the same
files without showing them. (Playbooks of Ansible are something else; see
[Ansible playbooks](ansible.md).)

```bash
fleet playbook new "Set up the shop" --from web-server   # make one from a starter; prints its path
fleet playbook check shop.yaml                           # is it right?
fleet run shop.yaml --group role=web --dry-run           # the plan; asks no server
fleet run shop.yaml --group role=web --trial             # what would change? changes nothing
fleet run shop.yaml --group role=web --set version=4.12
fleet playbook runs                                      # past and current runs
fleet playbook show <id>                                 # every step on every server
fleet playbook cancel <id>
```

## An example

```yaml
name: Release the shop
about: Takes one web server after the other, updates it and checks it.
hosts: role=web
inputs:
  version: {label: Version, default: "4.12"}
rollout:
  first: 1
  at_once: 25%
  stop_after: 1
on_fail: rollback
steps:
  - name: Install the web server
    package: {name: nginx}
  - name: Its configuration
    file: {to: /etc/nginx/conf.d/shop.conf, from: files/shop.conf, values: true}
  - name: Load the configuration
    service: {name: nginx, state: reloaded}
    if_changed: Its configuration
  - name: Migrate
    check: test -e /srv/shop/.migrated-$version
    apply: /srv/shop/migrate "$version"
    rollback: /srv/shop/migrate --back
    timeout: 5m
  - name: It answers
    wait: {url: "http://localhost/health", status: 200, for: 2m}
  - name: Look at it
    ask: Is the shop fine there?
```

| key | meaning |
|---|---|
| `name` | required |
| `about` | what it is for |
| `hosts` | the servers it is for when a run names none: a tag expression such as `role=web,env=prod` |
| `inputs` | values that are asked for before a run, see [Inputs](#inputs) |
| `rollout` | in which groups the servers are taken, see [Several servers](#several-servers) |
| `on_fail` | `stop` (the default) or `rollback`; `--on-fail` wins |
| `steps` | the steps |

A key Fleet does not know is an error, so a misspelled `rollback:` can't go unnoticed.

## Steps

Every step has a `name` and does one thing.

### A command

```yaml
- name: Migrate
  check: test -e /srv/shop/.migrated
  apply: /srv/shop/migrate
  rollback: /srv/shop/migrate --back
```

When `check` succeeds (exit 0), the step is done already and `apply` does not run. When
`check` gives no answer, because it timed out or the connection was lost, the step fails and
`apply` does not run either. `check` and `rollback` are optional; without `rollback` the step
can't be undone. Commands run as the agent's user, with `/bin/sh`, and with `cmd.exe` on
Windows. They can take up to 10 minutes; with a longer `timeout` the command runs as a
background job of the server (not on Windows).

### A package (Linux)

```yaml
- name: Software
  package: {name: [nginx, curl], state: installed}
```

`state` is `installed` (the default), `latest` or `removed`. Fleet uses apt, dnf, yum, zypper,
pacman or apk, whichever the server has. Your configuration files are never replaced. The
package manager runs as a background job, so a lost connection does not break it off.
Undoing removes what this step installed, but not what came with it.

### A file

```yaml
- name: Configuration
  file:
    to: /etc/shop.conf
    text: |
      port = {{port}}
    values: true
    mode: "0644"
    owner: shop
    group: shop
```

The content is `text`, or a file beside the playbook: `from: files/shop.conf`. It has to be in
the playbook's folder; a link that leads out of it is refused. With `values: true`,
`{{name}}` in it is replaced (see [Inputs](#inputs)). Without `mode`, `owner` and `group`, a
file that is there keeps its own. The new file takes the place of the old one in one piece,
and has its content, its owner and its permissions from its first moment.
The folder has to exist. A file can have up to 8 MB. Undoing brings the former file back
with the owner and the permissions it had, or deletes the new one; a file that was changed by
something else since is left alone.

- `owner` and `group` are names or numbers the server knows. One that it does not know
  changes nothing. Another owner takes the set-uid and set-gid bits off, unless `mode` sets
  them, and does not keep an access list (ACL) that the former one made.
- With any of `mode`, `owner` and `group`, the path cannot lead through a link that belongs to
  another user than root and the agent's, or that is in a folder such a user can write to:
  name the real path.
- Setting them on a file that is there, or an owner on a new one, needs an agent of this
  release. With an older one the step says so and changes nothing (update it with
  `fleet agent update <server>`).

### A service (Linux with systemd, Windows)

```yaml
- name: Web server
  service: {name: nginx, state: running, at_boot: true}
```

`state` is `running`, `stopped`, `restarted` or `reloaded` (reads its settings again; not on
Windows). `at_boot` says whether it starts with the server. At least one of them is needed.
Undoing brings the service back to the state it was in. One that was restarted or
reloaded is so once more at the very end, when the former files are back.

### Updates and restarts

```yaml
- name: Updates
  updates: all
- name: Restart
  restart: if_needed
```

`updates: all` installs what the system has ready. It goes on at the server when Fleet is
stopped or the connection ends, and it can't be undone. `restart` is `if_needed` (the
default) or `always`; the playbook goes on once the server is back.

### Waiting

```yaml
- name: It answers
  wait: {url: "http://localhost/health", status: 200, for: 2m}
```

Waits for one of these: `port` (a program on the server listens on it), `url` (asked from the
server, with curl or wget; without `status`, everything below 400 is good) or `command` (it
succeeds). `for` is how long at most, one minute if you don't say.

### Asking

```yaml
- name: Look at it
  ask: Is the shop fine there?
```

The run stops once for each group of servers until somebody says yes, in the terminal or
in an app. "No", or no answer within 24 hours, ends the run. It undoes this group's changes
only if `on_fail` is `rollback`. `--yes` answers every question in advance; without it and
without a terminal, `fleet run` refuses such a playbook before it starts.

### Options of every step

| key | meaning |
|---|---|
| `when: role=web` | only on servers with these tags |
| `systems: [linux, darwin]` | only on these systems (`linux`, `darwin` for macOS, `windows`) |
| `if_changed: Its configuration` | only if one of these earlier steps changed something on this server |
| `timeout: 5m` | give up after this time |
| `retry: {times: 3, wait: 5s}` | try again after a failure, up to this many times |
| `ignore_failure: true` | go on even if it fails |

A command without `check` is not tried again after the connection was lost: nobody knows
whether it ran.

## Inputs

```yaml
inputs:
  version: {label: Version, default: "4.12"}
  channel: {label: Channel, choices: [stable, beta], default: stable}
  token:   {label: Token, secret: deploy-token}
```

Give them with `--set version=4.13`. An input without a `default` is required. Write
`default: ""` if it may be empty, or `required: false`.

- **In commands** an input is an environment variable of the same name: `"$version"`, or
  `%version%` on Windows. Its value is never put into the command's text, so it can't become a
  part of the command. Commands are left exactly as they are; `{{.Names}}` of docker works.
- **Everywhere else**, and in files with `values: true`, `{{version}}` is replaced.
- Also there: `server`, `server_address`, and `tag_<key>` for each tag of the server.
- Names that change how programs run, such as `PATH` or `LD_PRELOAD`, are refused.
- **A `secret`** comes from Fleet's store (`fleet secret set deploy-token`) and is hidden in
  output, results and the audit log. It can be used in commands and in the content of files.
  A command that encodes or splits it can still show it.

On Windows, `cmd.exe` reads `%name%` before it runs the command, so a value with characters
such as `&` or `"` is refused there. Use `$env:name` in PowerShell for such values.

## Several servers

Servers are taken one after the other, and a failure on one does not stop the others. A
`rollout` changes that; all of its keys are optional.

| key | meaning |
|---|---|
| `first: 1` | these first, and the others only if nothing failed on them |
| `at_once: 25%` | how many at a time, as a number or a share; `--at-once` wins |
| `stop_after: 1` | begin no more servers once this many failed |
| `pause: 30s` | wait between the groups |

With `on_fail: rollback`, a failure stops the other servers of the same group too, and what
was done is undone on the whole group. Groups that were finished before stay as they are.

## Trying it first

`--trial` asks the servers and changes nothing. Only `check` commands run. Files are compared
and shown as a diff, and packages, services and updates are looked at. What depends on an
earlier step can't always be known; the result says so.

## Rules

- The [command policy](operations.md#command-policy-and-approvals) sees every command, the scripts the
  other steps come down to, and a line such as `package nginx installed`, `service nginx stopped`,
  `file /etc/shop.conf mode=0644`, `updates all` or `restart always`. A pattern can name any of them.
  `--confirm` allows what the policy wants confirmed.
- `--require-approval` stages the run. The playbook and all files it names are copied at once, and that copy
  is what `fleet approve <id>` shows and runs. It says when the playbook is another one by now. The approval covers
  the tags of the servers too: if one has changed, it is refused.
- Every run is in the [audit log](operations.md#audit-trail), and its results are kept in
  `<config dir>/data/playbooks/runs`: the last 200 runs, readable only by you.
- Ctrl-C and `fleet playbook cancel` stop the commands on the servers. Updates and packages that are
  being installed go on. Nothing is undone then, and more servers are not begun.
- A result never says more than is known. When the connection was lost in the middle, it says
  that nobody knows whether the step was done.
- A scoped token can't run playbooks. From the web console, a playbook that uses a secret is
  refused.

## Starters

`fleet playbook new NAME --from STARTER` makes a playbook in `<config dir>/playbooks`, Fleet's own
folder. Playbooks there can be run by name: `fleet run set-up-the-shop`.

| starter | what it does |
|---|---|
| `update-all` | one server at a time: installs updates, restarts if needed, waits until it answers |
| `web-server` | nginx with a page of your own |
| `new-version` | fetches an archive, switches to it on one server, asks, then does the others |
| `free-space` | deletes the installation files of packages, and old logs |
| `add-person` | an account with an SSH key |
