# Transport Modes

Cenvero Fleet supports two transport modes: direct and reverse.

The controller can manage a mixed fleet where some servers are direct and others are reverse.

## Direct Mode

Direct mode means the controller opens an SSH session to the agent.

Use direct mode when:

- the controller can reach the remote host on an SSH port
- you want on-demand connections from the controller side
- the remote server already has a stable reachable address

Typical command:

```bash
fleet server add web-01 192.0.2.10 --mode direct --port 2222
```

### Direct-mode behavior

- the controller dials the agent as an SSH client
- the agent runs an SSH server on the fleet port (default 2222)
- the agent's host key is pinned in the controller `known_hosts`: by the installation, or, for an agent installed by hand, on first connect, once the agent has accepted the controller's key; subsequent connects match silently (see [Host-key pins](#host-key-pins))
- live RPCs for services, logs, metrics, firewall, and ports run over that session
- a controller process keeps one pooled SSH connection per server and multiplexes RPC channels
  (including file-transfer streams) over it; pooled connections are probed with SSH keepalives
  every 15 seconds and retired after 3 missed replies, so a peer that vanished without closing the
  connection is noticed within about a minute instead of hanging the next call
- when a `fleet daemon` is running, one-shot CLI commands hand their direct-mode calls to it over
  the mutually authenticated loopback control socket (see below), reusing the daemon's warm connection (one round
  trip instead of a fresh handshake, roughly 550 ms → 90 ms at 50 ms latency). Every RBAC,
  cmd-policy, redaction and audit decision still happens in the CLI first; the daemon refuses and
  the CLI dials itself if the daemon's view of the server (address, port, user, key, known_hosts)
  differs, or if the daemon is older. Set `FLEET_NO_DAEMON_RELAY=1` to always dial directly.
- the commands of an Ansible run ([ansible.md](ansible.md)) are streamed: each has an SSH channel of
  its own (`fleet-exec`) on the same connection, without the size and time limits of
  `fleet exec`. Agents up to v2.7.0 do not have that channel, and get them through the one
  for interactive shells

## Reverse Mode

Reverse mode means the agent dials out to the controller and keeps a reverse session open.

Use reverse mode when:

- the agent is behind NAT or a firewall with no inbound access
- the controller does not have a stable public address reachable from outside
- you want a roaming controller laptop to keep working against outward-dialing nodes

Typical registration and startup:

```bash
fleet server add edge-01 unknown --mode reverse
fleet start        # the controller daemon, in the background (or `fleet daemon` in the foreground)
fleet-agent reverse --controller controller.example.net:9443 --server-name edge-01 \
  --enroll-token-file /root/enroll.token --controller-fingerprint SHA256:…
```

`fleet server bootstrap edge-01 --controller controller.example.net:9443 …` does the agent side for you over SSH.

### Enrolment tokens

`fleet server add --mode reverse` prints a one-time token that lets one agent register under that server name. The agent needs it on its first connect only.

- **Pass it in a file** that only its owner can read (`--enroll-token-file`); the agent removes the file once it has registered. `--enroll-token <token>` still works, but other users of the machine can read it from the process list, and the agent warns.
- **It expires** after 7 days. `--ttl` on `server add`, `server bootstrap` and `server enroll-token` sets another lifetime, with a unit (`30m`, `12h`, `7d`; at most `365d`).
- **It is spent only by an agent that proves it holds its key.** A connection that knows the token but can't sign for its key registers nothing and leaves the token valid.
- `fleet server enroll-token <server>` prints a new token, for an expired one or to give an already registered server a new agent key (after a reinstall, say). The new key then replaces the pinned one.
- **In the apps**, *Add a server*, *It is behind a firewall* makes a token and one line to paste on the new server. The
  line installs the agent, checks it against the signed list of releases and asks for the token (the app calls it a code),
  which is good for 24 hours. See [Adding a server](apps.md#a-server-behind-a-firewall).
- The first connect also needs `--controller-fingerprint`, the fingerprint of the controller's host key, so the agent registers only with your controller. `server add` and `enroll-token` print it with the token.

### Reverse-mode behavior

- the controller runs an SSH listener (default port 9443)
- the agent authenticates with its own key; the controller pins that key in `keys/agents/<name>.pub`
- the agent pins the controller host key in its own `known_hosts`
- the agent reconnects automatically on disconnect with built-in backoff (±20% jitter, so a fleet
  does not reconnect in lockstep); after a session that was healthy, such as a controller restart,
  it reconnects within about a second instead of waiting out an old backoff; several short sessions in
  a row back off up to `--retry-max`
- both sides send SSH keepalives, so a dead tunnel is detected within about a minute
- while disconnected the agent queues a metrics snapshot every `--offline-metrics-interval`; the
  queue is capped (10,000 snapshots / 4 MiB, thinning the oldest half when full) and is replayed
  in pages after the session registers, each page saved in one transaction and acknowledged
  separately, so a long outage replays reliably and a lost acknowledgement never duplicates history.
  Damaged lines are set aside in `<queue>.corrupt`, and a server can replay at most 40,000 snapshots or
  32 MiB in 24 hours; the rest stays queued on the agent
- the agent accepts pins for the controller's key only for the controller address it was started with,
  and its list of trusted controller keys never becomes empty
- a call through the daemon ends at the caller's own deadline (`exec --timeout`, for example), and after
  24 hours at the latest
- other `fleet` processes (the CLI, the web UI) reach reverse agents through the daemon's loopback
  control socket; the daemon queues bursts of connections instead of dropping them, and file
  chunks cross it as binary frames when both ends support it
- a reverse agent that cannot connect says why on stderr (controller unreachable, controller
  fingerprint mismatch with both fingerprints, rejected enrollment or server name) together with
  the next retry delay; identical failures are logged once every 5 minutes, and a line is logged
  when it finally connects

### Local control socket

The daemon listens on a loopback control address (`control_address`, default `127.0.0.1:9444`)
and writes a per-run secret to `data/control.token` (owner-only). The secret never crosses the
socket: each connection starts with a challenge-response in which the daemon first proves it
holds the secret (HMAC-SHA256 over fresh nonces from both sides), and only then does the caller
send its request, authenticated the same way. The proofs name the address the connection was made to,
so a program on another port can't pass the handshake on. Something else listening on the port while the
daemon is down therefore learns nothing and cannot answer calls.

A connection that has not proved itself within 5 seconds is closed. At most 128 such connections are
kept; when another one arrives, the oldest is told `control_busy` and closed, so local programs that
connect and say nothing don't hold up real callers. The daemon removes the token
file when it stops (on Ctrl-C or `SIGTERM`).

Current daemons mark their token (`ma1-` prefix, and a `-v2` ending for proofs that name the address),
and a caller holding a marked token never falls back to the older protocol. The CLI and the daemon of
v2.5 to v2.7 still work with this release, with the handshake they know. A token written by an older daemon makes the CLI speak that daemon's
original protocol for reverse-mode calls and skip the direct-mode relay, so mixed versions keep
working during an upgrade.

## Host-key pins

The controller keeps the agents' host keys in `keys/known_hosts`; each check reads the file again under
a lock (`known_hosts.lock`, next to it).

- **The installation pins the key.** After `server add` or `server bootstrap` (or *New server* in the apps) has started
  the agent, the server reports the agent's host key over the same SSH connection, and only that agent is accepted from the
  first connection on. `server bootstrap` shows it as `agent_host_key`.
- **Not confirmed.** An agent installed by hand, or an `--agent-binary` from before this release, reports nothing. Then the
  first agent that answers at the address is pinned, and the installation says so. To be sure, compare
  the key with the one the server has: `fleet-agent host-key --host-key FILE` prints it, with the file the agent is started
  with (`/var/lib/cenvero-fleet-agent/ssh_host_ed25519_key` after an installation by Fleet).
- **A changed key is refused.** An installation does not replace a key that is pinned already either: it says which key the
  new agent has, and with which command to accept it. The exception is a server whose own changed SSH host key you have
  checked and accepted in the same command. Check the new fingerprint on the server itself, then accept exactly that
  key: `fleet server reconnect web-01 --accept-new-host-key=SHA256:…` (with the `=`). Without a
  fingerprint the flag accepts whatever key is presented, with a warning.
- **A line that can't be read** blocks the server it names. Fix or remove the line, or re-pin the key.
- Re-pinning and `server remove` drop every form of the entry, hashed names and lists included. A
  wildcard line stays for the other hosts and gets a `!host` exception.
- A `known_hosts` that is a symlink stays one.

## Per-Server Override

The controller has a global default mode, but each server can override it individually.

Examples:

```bash
fleet server add web-01 10.0.0.10 --mode direct
fleet server add edge-01 unknown --mode reverse
fleet server mode edge-01 reverse
```

Servers configured with `--mode per-server` (or the global default `per-server`) inherit the controller's `default_transport_mode` setting.

## Shell Sessions

`fleet ssh <server>` opens a persistent interactive shell through the fleet agent on a
direct-mode server. Reverse-mode servers are refused straight away (the agent has no inbound
port); use `fleet exec` for them.

Once a shell is established, the session survives network drops. If the connection is lost,
fleet reconnects automatically:

```
Connection lost. Reconnecting in 5s... (1/3)
```

Up to 3 retries are attempted with a 5-second gap. If the first connection fails, `fleet ssh`
reports why and exits without retrying. An agent that still
holds the old connection hands the shell over to the new one. Typing `exit` ends the session cleanly — no
retry loop is triggered — and `fleet ssh` exits with the remote shell's exit status (agents older than this
release always report 0), so `echo 'make test' | fleet ssh web-01` can be used in scripts.

What you type while the connection is down reaches the shell after the reconnect. That includes the
time before the loss is noticed, which can take half a minute: the agent tells `fleet` how much input the
shell got, so nothing is lost and no command runs twice. (An agent older than this release does not
count; with one, input typed before the loss was noticed is lost.)

The remote terminal has the size of your window and follows it while you resize, so full-screen
programs and wide tables use all of it. In Git Bash's own window (mintty) there is no Windows
console to measure: use Windows Terminal, or run `winpty fleet ssh web-01`.

The host fingerprint is shown only the first time a host is pinned. Subsequent connects to the same server print nothing unless the key has changed.

Ending `fleet ssh` yourself (Ctrl-C with piped input, SIGTERM, or closing the window) ends the remote
shell at once. Only a dropped connection keeps it for the reconnect grace; see
[Shell Access](operations.md#shell-access).

## Key Rotation

`fleet key rotate` supports both direct and reverse fleets. It asks first (`--yes` skips the question),
and refuses while a server can't be reached unless you pass `--skip-unreachable`. See
[Keys](operations.md#rotating-the-controller-key) for what happens to servers left out.

**Direct mode:** the controller pushes the new public key to the agent's `authorized_keys`, verifies a live test connection with the new key, then removes the old key.

**Reverse mode:** the controller sends the new host key to the agent (agent now trusts both), promotes the new key locally, disconnects the reverse session, waits for the agent to reconnect under the new key (up to 45 s), then removes the old host key from the agent's trusted list.

The rotation output includes `verified_servers` — the subset of rotated servers where the new key was confirmed working before the old key was removed.

## Security Notes

Both transport modes share the same core security posture:

- post-quantum key exchange (`mlkem768x25519-sha256`) between current peers; an agent from 2.7.0 or older still connects over a classical exchange and is listed by `fleet errors`. SHA-1 key exchange is refused
- controller key: the post-quantum hybrid `mldsa44-ed25519` by default (Ed25519 also available; RSA-4096 is legacy). An RSA key signs in with SHA-2 only, so a server whose OpenSSH is older than 7.2 can't be reached with one
- host keys stay Ed25519 for now — agent host keys in direct mode, the controller's host key in reverse mode — so existing pins keep working
- AEAD-only SSH ciphers (`chacha20-poly1305`, `aes256-gcm`)
- host-key pinning instead of blind trust on every reconnect
- typed controller↔agent RPCs instead of arbitrary shell strings
- the local control socket is protected by a per-run secret stored in `data/control.token`, which both ends prove they hold without sending it

What the agent does with its own keys and connections:

- It refuses an `authorized_keys` file, or a folder on its path, that everyone may write to.
- In `authorized_keys` it honours `from=` (addresses and CIDR ranges), `expiry-time=`, `restrict`,
  `no-port-forwarding` and `no-pty`. A key with any other option, or a certificate authority, is refused
  with a logged warning. Comments, options and unknown key types survive a key rotation.
- Removing a key closes the connections opened with it and ends its shells.
- One key may hold 64 connections, and one source address 16 unfinished logins at a time.
- It logs connections and changes of trust to stderr, which is the journal under systemd
  (`fleet journal <server> --unit cenvero-fleet-agent`), and stops cleanly on SIGTERM.

## Operational Tradeoffs

Direct mode is often simpler when the controller has stable connectivity.

Reverse mode is often easier when:

- the agent is behind NAT
- the controller moves between networks
- you want the remote node to maintain the connection

The right choice depends on reachability, trust boundaries, and operational preference, not on a single global rule.
