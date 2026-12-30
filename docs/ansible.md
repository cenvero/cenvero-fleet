# Ansible playbooks

`fleet ansible run` runs your existing, unmodified Ansible playbooks on Fleet's servers.
Ansible is your own program; Fleet tells it which servers there are and carries its
commands over the connections it already has. The servers need no SSH access of their own,
and servers behind a NAT (reverse mode) work the same way.

```bash
fleet ansible doctor                                             # can playbooks run here?
fleet ansible install                                            # if Ansible is missing
fleet ansible run site.yml --group role=web --check --diff       # what would change?
fleet ansible run site.yml --group role=web
fleet ansible runs                                               # past and current runs
fleet ansible show <id>                                          # tasks, results, recap
```

`fleet run` is something else: it runs [Fleet's own playbooks](playbooks.md), which need no Ansible.

## Ansible itself

Fleet does not contain Ansible. It uses the `ansible-playbook` on your PATH
(ansible-core 2.12 or later), or one it has installed for itself when you asked for that:

- `fleet ansible install` creates a private Python environment under
  `<config dir>/data/ansible` and installs `ansible-core` from PyPI into it, and the
  collection `ansible.posix` from Ansible Galaxy. The versions are fixed by the Fleet
  release, and every file is checked against its SHA-256. It needs Python 3.11 or later;
  on Debian and Ubuntu also the package `python3-venv`.
- On a Mac with an Intel processor it gets `cryptography` 48.0.1, the last version that is
  built for those. Three vulnerabilities known in it (checking chains of certificates and
  decrypting PKCS#7) were fixed later. Ansible itself uses the package for encrypted vault
  files only, which they do not affect. If your playbooks work with certificates on the
  controller, use an Ansible of your own there.
- That environment is then used instead of the one on the PATH, until
  `fleet ansible uninstall`. Playbooks that need more collections or Python packages than
  these are better off with an Ansible of your own.
- The collection has the callback `ansible.posix.jsonl`, which prints results as JSON. If
  your Ansible does not have it, Fleet reads the ordinary output instead; everything works,
  with less detail in the results.

**Ansible does not run on Windows**, which is a limitation of Ansible. On a Windows
controller `fleet ansible` says so; run Fleet in WSL to use playbooks from there.

## Servers, groups and variables

Say which servers a run is for: `--servers web-01,web-02`, `--group` with a tag expression
(`role=web,env=prod`), or `--all`. Ansible is told about these servers only. The
playbook's `hosts:` and `--limit` choose among them.

- A server's name in Fleet is its name in Ansible (`inventory_hostname`).
- A tag `role=web` makes the group `role_web`. Characters that Ansible does not allow in a
  group name become `_`.
- For playbooks that already have group names, list them in the tag `ansible_groups`:
  `fleet tag web-01 ansible_groups=webservers+eu` puts the server into `webservers` and
  `eu`.
- `ansible_host` is the server's address, where only one server of the run has it.
  `fleet_tags`, `fleet_mode` and `fleet_os` say what Fleet knows. They are text and never
  templates, whatever is in them. A tag whose name begins with `__` or has brackets or quotes in it is
  left out.
- Everything else comes from the `group_vars` and `host_vars` next to the playbook, as
  usual.

`fleet ansible inventory` shows the result; with `--list` in the format of an Ansible
inventory program.

## How a run works

Ansible runs in the playbook's **project folder**: the nearest folder above the playbook
that has an `ansible.cfg`, else the playbook's own. Your `ansible.cfg` and `ANSIBLE_*`
variables apply. Fleet sets only what it needs, as environment variables of that one
process: the SSH program, the way files are copied, the output callback, and no colours.
A play with `connection: local`, and tasks delegated to `localhost`, run on the controller
as always.

- Commands run as the agent's user, which is root unless you installed it otherwise. A
  `remote_user` is honoured when the agent runs as root; if it can't be, the server is
  reported as unreachable with the reason, rather than running as somebody else.
- `become` works. `--ask-become-pass` and `--ask-vault-pass` ask before the run starts;
  `--become-pass-secret` and `--vault-pass-secret` take the password from `fleet secret`.
  Passwords never appear on a command line or in what is stored.
- Nobody can type during a run: variables of `vars_prompt` take their defaults unless given
  with `-e`, and `pause` does not wait for a key.
- **Ctrl-C** (or `fleet ansible cancel <id>`) stops Ansible and the commands it is running on
  the servers. Tasks started with `async` and `poll: 0` are meant to outlive the run, and do.
- The exit status is that of `ansible-playbook`.

**Speed.** Ansible makes five or six calls for each task, and each needs a few round trips to
the server. With pipelining it is one call: `--pipelining`, or `pipelining = True` in
`ansible.cfg`. That is the setting that counts for servers far away. It does not work where
sudo has `requiretty`. Fleet itself adds about 10 ms to a call.

### What a run may do

The code that Ansible generates for a task can't be judged command by command, as
`fleet exec` does. So the run is what is decided about:

- The command policy (`fleet cmd-policy`) is applied to the run as a command line
  (`fleet ansible run /path/site.yml --tags …`) and to the text of the playbook file. It does
  not look into roles.
- `--require-approval` stages the run. The project folder and the files with extra variables are
  copied at once into a private folder of the run, and that copy is what `fleet approve <id>`
  shows and starts: the text of the playbook, the other files with their sizes, and where to
  read them. It also says when there is something else in the project folder by now. The approval
  is for the tags the servers had as well, which decide their groups. No program of
  Ansible is started before somebody has approved, not even to ask for its version, and none in the
  folder itself. The copy is deleted when the request is decided about or expires, and with it
  the files that such a run writes next to the playbook; write to an absolute path.
  Links and settings in `ansible.cfg` that lead out of the folder and could lead back to it are refused:
  write `./roles`, not `../project/roles` or a whole path. Roles and collections from
  elsewhere, such as `~/.ansible/roles`, are not covered by the approval. Settings that name such a
  place are listed; in a playbook or a role Fleet can't see a whole path, so keep what matters in
  the project (`roles/`, `collections/`) and name it by a relative one.
- A **scoped token** can only request runs, for servers in its scope, and an operator has to
  approve them. A playbook can run things on the controller too, so a scope could not hold it.
- Ansible reaches the servers through a private program that works only while the run is
  going on, only with the run's ticket (a random value that is never stored), and only for
  the run's servers. It can't be used to get around the rules of `fleet exec`.
- The audit log has the start of every run with the SHA-256 of its project folder, the result
  on each server, and the end.

### What is kept

The last 200 runs, in `<config dir>/data/ansible/runs`, readable by you only: the recap and,
for every task and server, the status, message, output and diff. Texts go through the output
policy (`fleet policy`) before they are stored or shown, and are cut to a bounded length.
Tasks with `no_log` have no texts. What Ansible itself works with is not changed.

## The playbook library

```bash
fleet ansible add ~/ansible          # register a folder
fleet ansible list                   # its playbooks, with their last run
fleet ansible remove ~/ansible       # forget it; the files stay
```

The app shows this library and runs playbooks from it. In a terminal any path works.

## Which servers

| server | playbooks |
|---|---|
| Linux, macOS, FreeBSD; agent of this release or later | everything |
| agent up to v2.7.0, direct mode | everything, except `remote_user` for another user; when a run is stopped, a command without a terminal goes on until it ends |
| agent up to v2.7.0, reverse mode | not possible: update the agent (`fleet update apply --server NAME`) |
| Windows; agent of this release or later | modules for Windows, as Ansible sends them over the connection. Copying files to the server (`win_copy`, `win_template`, `script`) does not work, because Ansible needs SFTP or SCP for that. Not tested yet |

A server also needs what the modules need, which for most is Python 3.

If `fleet daemon` is from an older release than `fleet`, restart it (`fleet stop`,
`fleet start`) before running playbooks on reverse-mode servers.

## Licence and trademark

Ansible is free software under the GPL, by its own publishers. Fleet contains none of it,
nor any plugin for it: it starts `ansible-playbook` as a separate program and uses only
interfaces that Ansible documents for other programs.

Ansible is a trademark of Red Hat, Inc. Cenvero Fleet is not affiliated with, endorsed or
sponsored by Red Hat.
