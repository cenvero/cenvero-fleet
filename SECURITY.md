# Security Policy

Security matters more than convenience in Cenvero Fleet. The project manages remote infrastructure, key material, logs, and update flows, so security issues should be handled deliberately and privately.

## Supported Versions

Until the first real public release is cut, security fixes land on the latest development line in this repository.

Once public releases begin, the intended support posture is:

- latest stable release: supported
- latest beta or release candidate: supported for security fixes relevant to testing that line
- older unstable snapshots: best effort only

If a vulnerability requires an immediate operator action, the release manifest can be used to raise the minimum supported version for the affected channel.

## Reporting a Vulnerability

Please do **not** open a public issue for a suspected vulnerability.

Send a private report to `security@cenvero.org` with:

- a short summary of the issue
- affected versions, tags, or commits
- reproduction steps or a proof of concept
- impact assessment if you have one
- any suggested mitigation or patch direction

If you are unsure whether something is security-relevant, report it anyway.

## What to Expect After Reporting

Current response targets:

- acknowledgement within 72 hours
- triage and severity discussion as soon as practical after acknowledgement
- a private coordination loop if more detail is needed

The exact disclosure timeline will depend on impact, reproducibility, and whether a fix is ready.

## Disclosure Policy

The normal policy is:

1. receive the report privately
2. confirm and scope the issue
3. prepare a fix or mitigation
4. release the fix
5. disclose enough detail for operators to assess exposure

Please avoid public disclosure before a fix or mitigation is available unless there is a compelling safety reason to do otherwise.

## Current Security Posture

The current repository already includes several core protections:

- sessions between a current controller and agent use the hybrid post-quantum key exchange `mlkem768x25519-sha256` (classical exchanges remain only for agents from 2.7.0 or older, and such sessions are reported; SHA-1 is refused)
- the default controller key is `mldsa44-ed25519`, the hybrid post-quantum signature key OpenSSH calls `ssh-mldsa44-ed25519` (Ed25519 also available; RSA-4096 is legacy and needs an explicit acknowledgement)
- host keys (agents, and the controller's reverse-mode host key) are Ed25519 and not yet post-quantum
- SSH transport is limited to AEAD ciphers; host keys are pinned (an agent's by its installation over SSH, others on first use) and mismatches are treated as critical failures
- the local control socket proves both ends to each other, bound to the address dialled, without sending its secret
- controller and agent RPCs use typed payloads instead of shell-string commands
- controller-owned state stays inside the configured local directory
- releases and the release manifest carry two signatures, minisign (Ed25519) and ML-DSA-87; a build requires the second one as soon as it has an ML-DSA-87 key built in. The manifest expires after 30 days, and a client refuses one that is unsigned, expired or older than one it has seen
- updates verify a minisign signature **fail-closed on every channel** (a checksum alone is never accepted), enforce **anti-rollback** (no downgrade below the running version or the channel `min_supported`), and confine downloads to an `https`-only scheme allowlist with size/decompression bounds
- scoped RBAC tokens are **fail-closed**: a server-scoped token may run only an in-scope server command or a small safe-local set; controller-management, fan-out, and cross-server operations are denied, per-token secret access is allowlisted, token IDs are stored hashed at rest, and denied attempts are audit-logged
- reverse-mode agents must present a one-time enrollment token on first connect before their key is pinned (closes the rogue-agent TOFU race); the token expires (7 days by default) and is spent only by an agent that proves it holds its key
- agents honour the restrictions in `authorized_keys` (`from=`, `expiry-time=`, `restrict`, `no-port-forwarding`, `no-pty`) and refuse a key with an option they don't know
- the agent can be confined with `--file-root` (file operations stay inside allowlisted directories), and file transfers resolve symlinks and block `/proc`, `/sys`, and `/dev`; without `--file-root` an agent still refuses to change files through a symlink that belongs to another non-root user; archive extraction refuses `..` and absolute paths, links and special files. Commands (`exec`, `ssh`, jobs) are not confined by `--file-root`
- the localhost web console (`fleet console`, `fleet file ui`) binds loopback only, requires a per-process token, enforces an Origin/CSRF and DNS-rebinding `Host` check, and sets a strict CSP; a browser tab cannot read or plant the controller's keys, tokens or secrets through it. The browser is opened with a one-time, 30-second launch code rather than the token, so the token never appears in a process list; a console kept in the background holds its token in memory only, publishes just its address and an owner-only launch key, is refused under an RBAC token, and stops after a period without use and a fixed maximum lifetime (shorter with Control or Terminal on)
- the web UI's **Control** (run fleet commands) and **Terminal** (`fleet ssh` shells) views are **off unless the UI is started with `--control` / `--terminal`**. With either on, the session token acts with the authority of the `fleet file ui` invocation across the fleet; every run and shell is still the `fleet` binary itself under the same token, so RBAC, command policy, redaction and audit apply as in a terminal. Control runs only commands on an allow list; those that read or write the controller's keys, tokens or secrets, or loosen its guardrails, are not on it. Idle terminal sessions are ended
- the audit log is **corruption-evident**: its entries form a hash chain that `fleet audit verify` checks. Someone who can write the controller's files can also rebuild the chain, so send the log to another machine if you need proof against that
- controller key rotation is implemented for both direct and reverse fleets
- aggregated logs are controller-owned and retained with bounded cache policies

Some features are **guard rails against mistakes, not security boundaries**: `fleet cmd-policy`, `exec --guard`, and the redaction of secrets in output. Command policy matches text on the controller and the agent enforces none of it; redaction finds exact copies and known patterns only. To limit what someone can do, use a scoped token and a restricted agent user.

These protections raise the bar against the threats above; they are not a guarantee that the software is free of vulnerabilities. Report anything suspect through the private channel below.

## Maintainer-Sensitive Material

Some security procedures are intentionally not public:

- signing key custody details
- emergency rotation notes
- release-environment secrets handling
- incident runbooks that should stay local

Those belong in the local `_private/` maintainer material and should not be committed.

## Security Guidance for Operators

Operators should:

- review installer and update scripts before using them in production
- prefer explicit updates over unattended updates (`updates.policy = "notify-only"`, the default)
- require TLS with certificate checks for a database on another machine (`sslmode=verify-full`, or `tls=true` for MySQL and MariaDB)
- protect the controller config directory and private keys with standard OS controls
- verify release signatures before trusting a published binary
- treat reverse-mode controller reachability and DNS exposure as part of their threat model
- keep the web console's Control and Terminal views on only when needed (`fleet console --control=false --terminal=false`, or `fleet file ui`, where they are opt-in), launch it with a scoped `--token` to bound what the browser can do, and treat the access link it can show (which carries the token) like a password

## Out of Scope for Public Issues

The following should still go through private reporting if there is any security angle:

- suspicious update behavior
- host-key pinning bypasses
- key-rotation rollback failures
- privilege-escalation paths in bootstrap or service control
- release-signing or manifest-integrity issues

Regular support questions, documentation bugs, and non-security feature requests can use the normal issue tracker.
