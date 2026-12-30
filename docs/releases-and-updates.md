# Releases and Updates

This guide covers the current update model, local preflight checks, and the release workflow used by Cenvero Fleet.

## Update Model

The default controller posture is intentionally conservative:

- channel: `stable`
- policy: `notify-only`

That means Cenvero Fleet does not update anything by itself by default. Operators explicitly choose when to apply updates, and out-of-date agents are only reported. With `auto-update`, Fleet also updates managed **agents** by itself (see [Automatic agent sync](#automatic-agent-sync)); the **controller** is never replaced without a command.

`updates.policy` in `config.toml` (asked at `fleet init`, or `fleet init --policy`) has three values:

| `updates.policy` | Newer releases | Managed agents |
|---|---|---|
| `notify-only` (default) | Reported by `fleet errors` and bare `fleet`. | Only reported when they are behind. |
| `auto-update` | Reported the same way. | Updated automatically. |
| `disabled` | Not looked for. | Only reported when they are behind. |

`fleet init` refuses any other value. One found in `config.toml` is read as `notify-only`, with a warning.

Current commands:

```bash
fleet update check
fleet update apply
fleet update rollback
fleet update channel stable
fleet update channel beta
fleet sync-agent                 # bring every agent up to the controller version
fleet sync-agent --server web-01 # or just one (repeatable)
fleet sync-agent auto status     # automatic hourly agent sync: status
fleet sync-agent auto off        # ...or turn it off (on by default)
```

`fleet update apply` updates the controller first and then rolls updates across managed agents. On a terminal it asks first; `--yes` (`-y`) skips the question. Without a terminal it goes ahead, but warns when `--yes` is missing: a later release will require it.

Partial agent failures are reported instead of bricking the whole rollout. The exit status is 0 when everything succeeded, 3 when some servers failed and 1 when nothing succeeded; `fleet sync-agent` and `fleet agent update` use the same ones. When you interrupt a rollout, the result names the servers it did not reach in `not_started`. A `--server` name fleet does not know changes nothing.

**Restart the daemon and the web console afterwards.** They keep running the old binary: `fleet stop && fleet start`, and `fleet console stop` before you start the console again. The output and `fleet errors` say which one still needs it. The background helper restarts by itself.

On **package-manager installs** the controller executable remains owned by the package manager. `fleet update apply` is informational only and does **not** roll out agents; it prints the correct controller command and points to `fleet sync-agent`. Only `fleet update check` performs a release check; `apply`, `channel`, and rollback are blocked for the package-owned controller.

- Homebrew controller: `brew update && brew upgrade cenvero-fleet`
- WinGet controller: `winget upgrade --id Cenvero.Fleet --exact --source winget`
- Managed agents under either install method: `fleet sync-agent`

WinGet installs `Cenvero.Fleet` as a per-user ZIP/portable package for x64 or ARM64, registers it in Apps & Features, and creates the `fleet` alias. `fleet self-uninstall` may clear controller data but never deletes the WinGet-owned executable; finish package removal with `winget uninstall --id Cenvero.Fleet --exact --source winget`.

`fleet sync-agent` brings managed agents up to the controller's version. It syncs servers **in parallel** (bounded concurrency) and streams **per-server progress** as each finishes — `→ checking`, `✓ updated X → Y`, `• up to date`, `✗ error` — followed by a one-line summary, while `stdout` stays clean JSON for scripting. It runs **synchronously** (it waits for every server before returning), so there are no detached, orphaned, half-updated agents. Limit it to one or more servers with `--server <name>` (repeatable).

### Automatic agent sync

Agents that drift behind the controller cause subtle failures, and operators rarely remember to run `fleet sync-agent` after upgrading. With **`updates.policy = "auto-update"`**, Fleet does it for you, whatever the install method. With `notify-only` (the default) or `disabled` the hourly run only reports which agents are behind and changes none.

- **The background helper.** Its `agent-sync` task checks every 5 minutes whether the last agent sync started more than an hour ago, and if so runs one. No command waits for it or prints anything about it; its output goes to `logs/agent-sync.log`, and `fleet helper status` and `fleet errors` show how it went (see [the background helper](operations.md#background-helper)).
- **The daemon (`fleet start`).** The daemon checks the same hourly schedule, so with a daemon running the fleet is synced hourly even when nobody runs a command. When an agent **connects** running an older version, the daemon syncs it within seconds instead of waiting for the next hourly run (at most once an hour per server).

The CLI and the daemon share one schedule (`data/agent-sync.json`), and a lock ensures that background, daemon and manual (`fleet sync-agent`) runs never update agents at the same time. A manual `fleet sync-agent` that finds one in progress waits for it.

**One agent goes first.** An automatic run updates a single agent and waits up to 3 minutes for it to come back on the new version. Only then does it update the others; otherwise they are held back until the next run.

Automatic runs install the release your update channel serves, and only touch agents **known to be older** than the controller: agents that are current, newer, or have never reported a version are left alone. An agent whose new binary was delivered but cannot be activated unattended (Windows, macOS) is not re-sent every hour; it is listed under "Awaiting restart" in `fleet sync-agent auto status` until its service is restarted. Without a daemon, reverse-mode agents are skipped (they are reached through the daemon).

A command run with a `--token` / `FLEET_TOKEN` never starts the helper (a scoped credential must not be able to trigger a fleet-wide agent update, even indirectly), and neither does shell completion, a command that replaces the controller's config or binary (`init`, `backup`, `recover`, `update`, `config restore`/`import`, …), or a development build.

```bash
fleet sync-agent auto              # status: last run, result, failures, next run, log path
fleet sync-agent auto off          # turn it off under any policy (stored as updates.agent_auto_sync = false)
fleet sync-agent auto on           # turn it back on
fleet config set agent-auto-sync off   # same switch
FLEET_AGENT_AUTOSYNC=off               # in the environment the helper starts from; then `fleet helper restart`
```

With `fleet sync-agent auto off`, nothing updates agents by itself, on connect either. The same goes while `config.toml` can't be read, because Fleet can't tell then whether you still want updates.

### Update notice

With the default `notify-only` posture you are never auto-updated, but you are told when a newer release exists. The daemon re-checks the configured channel's manifest every **10 minutes** and caches the result. `fleet errors` and bare `fleet` then list the newer version, with the correct command for how you installed it (other commands no longer print it before their output; `fleet status` counts it on stderr):

- `brew update && brew upgrade cenvero-fleet` for a Homebrew install
- `winget upgrade --id Cenvero.Fleet --exact --source winget` for a WinGet install
- `fleet update apply` for a self-managed install

The check is cached, so it never hammers the CDN, and it is skipped entirely for dev/unversioned builds or when the update policy is disabled.

### Auto-update policy

`auto-update` turns on [automatic agent sync](#automatic-agent-sync) for agents that Fleet can restart and reverify without operator action (**currently Linux managed agents**). Windows replacement delivery needs your part: after `fleet sync-agent`, restart the Windows service, reconnect, and verify the live version. The daemon's controller update checker remains notice-only; it does not replace the running controller binary. Apply controller updates explicitly with `fleet update apply` for a self-managed install or the package-manager command shown by Fleet.

WinGet does not run background package upgrades merely because its source metadata refreshes. For unattended controller upgrades, schedule `winget upgrade --id Cenvero.Fleet --exact --source winget --silent --accept-source-agreements --accept-package-agreements --disable-interactivity` under the same Windows user that installed the portable package. Stop any long-running `fleet daemon` process first so the in-use executable can be replaced.

### The apps update separately

The [Mac and Windows apps](apps.md#the-two-updates) have versions and updates of their own. An app looks once a day in the same signed manifest and shows a new version in its settings; it installs one only when you ask. It
checks both signatures of the archive, and nothing can turn that off. *Update Fleet* in an app does what `fleet update apply` does.

The apps follow the stable channel only. A beta of an app doesn't offer the next beta.

## Signature and Integrity Model

The release design uses:

- `manifest.json` for version and asset discovery, itself signed and valid for a limited time
- SHA-256 checksums for integrity
- minisign (Ed25519) signatures for authenticity
- ML-DSA-87 signatures next to them, so that a release stays trustworthy against a quantum attacker
- pinned public keys in installers and updater logic

Checksums alone are not enough for Fleet's direct installer and built-in updater. If both the artifact and the Fleet manifest were tampered with together, a checksum-only model could still pass. The pinned minisign public key is what proves the release was signed by the project.

The **WinGet package path is intentionally different**: WinGet downloads the immutable GitHub release ZIP, verifies it against `InstallerSha256` in Microsoft's catalog metadata, and subjects the submission to Microsoft validation and malware scanning. WinGet does not consume Fleet's `.minisig` sidecar. Direct installs and Fleet-managed updates continue to require minisign.

### Two signatures

Every release archive and the manifest are signed twice:

| File | Signature |
|---|---|
| `<file>.minisig` | minisign (Ed25519), with a trusted comment that names the product, version and target |
| `<file>.mldsa87.sig` | ML-DSA-87 (post-quantum), bound to the file's purpose and name |

The trusted keys are built into `fleet` and `fleet-agent` (`internal/update/signing_key.go` and `signing.pub`), as lists with room for the next key, so a key can be replaced without reinstalling everything. A build that has an ML-DSA-87 key in its list needs **both** signatures; the first key is `ec33bc98886e5cb1`. Releases up to v2.7.0 have none and check minisign only, so they can still update. The install scripts check the minisign signature.

### The signed manifest

`fleet` and `fleet-agent` refuse a manifest that

- has no valid signature,
- has expired: it is valid for 30 days, and a weekly job signs it again, or
- is older than one they have already accepted.

So nobody can feed a controller an old or changed manifest to hold back an update. If you see the expiry error, check the clock of the machine first.

### Checking where a release was built

Each release archive also has a public build record on GitHub, independent of the signing keys. It ties the archive to the commit and the workflow run that built it:

```bash
gh attestation verify fleet_<version>_linux_amd64.tar.gz --repo cenvero/cenvero-fleet
```

Signature verification is **fail-closed on every channel**: an update whose manifest entry carries no minisign signature is **refused**. There is no exempt channel — an empty or ad-hoc channel name does not silently disable verification. A SHA-256 checksum alone is never accepted as a substitute, because a manifest-level attacker can rewrite both the binary and its checksum together; only the pinned minisign key proves authenticity. The single, explicit escape hatch is the updater's `AllowUnsigned` opt-in (surfaced as `--allow-unsigned`) — for applying an unsigned local/ad-hoc build — and it is never the silent default. It also turns a failed manifest check into a warning, and the override is recorded in the audit log.

The download path is hardened independently of the signature check. Both the manifest fetch and the artifact download are confined to an **`https`-only scheme allowlist** (`http://` is permitted only for an explicit loopback mirror; `file://`, `ftp://`, and every other scheme are rejected), requests only follow redirects to a host the manifest names (GitHub's own download hosts included), the manifest and artifact bodies are read under **maximum-size bounds** so an oversized response cannot exhaust memory before verification, and the decompressed binary is capped to defuse a **decompression bomb** (a small archive that inflates to gigabytes).

If you set a **custom `manifest_url`**, give its final address: one that redirects to another host is refused. Your manifest needs the project's signatures as well.

## Minimum Supported Version and Anti-Rollback

The manifest tracks `min_supported` per channel. Fleet keeps a rolling window of the 10 most recent releases; the minimum supported version is always the oldest in that window.

Updates are **anti-rollback protected**: `fleet update apply` refuses to install a target version **older than the currently-running version**, or **below the channel's `min_supported`** — so a replayed or stale (but validly signed) manifest cannot downgrade the binary to a known-vulnerable release. A deliberate downgrade requires the updater's explicit `AllowDowngrade` opt-in (`--allow-downgrade`); it is never the default. It takes the agents back to the channel's version too. An agent from before this release can't do that; it is reported as too old and has to be reinstalled. (Note: this is distinct from `fleet update rollback`, which restores the last backup binary and is the supported way to revert a bad update — see below.)

## Rollback

If an update causes a problem:

```bash
fleet update rollback
```

This restores the backup binary saved during the last `fleet update apply`. The rollback state is stored in `data/update-rollback.json` and is removed after a successful rollback.

- `backups/updates` keeps the 3 newest backups.
- Only one update or rollback runs at a time per config directory (`data/update.lock`). One that was cut off, by a power loss say, is finished or undone by the next `update apply` or `update rollback`.
- Rollback refuses when the binary was replaced after the update (by the installer, for example), when a backup no longer matches its recorded checksum, and when the config directory or its update files belong to another user or can be written by others.
- `sudo fleet --config-dir <your dir> update apply` keeps its rollback data in `/var/lib/cenvero-fleet/update-state/`, which belongs to root. Roll such an update back with `sudo` too.
- Builds for ARMv5 and ARMv6 are not updated: releases have only ARMv7 and ARM64 archives.
- Restart the daemon and the console after a rollback as well.

## Removing Fleet

`fleet self-uninstall --yes` removes the binary and the whole config directory, with the copies kept by `config restore`; managed agents stay as they are. For an install made by the script there is also an uninstaller, which only removes the binary:

```bash
curl -fsSL https://fleet.cenvero.org/uninstall.sh | sh               # asks first
curl -fsSL https://fleet.cenvero.org/uninstall.sh | sh -s -- --yes   # without a terminal
```

It leaves a Homebrew-managed fleet and any program that is not Cenvero Fleet alone. `FLEET_UNINSTALL_YES=1` does the same as `--yes`.

## Repo-Side Validation

Before a real tag release, the repo can already validate almost everything locally.

Run:

```bash
make release-ready
```

That command runs:

- release helper script syntax checks
- `go test ./...`
- controller and agent builds
- release-tooling smoke tests
- the 100-agent scale validation harness

It ends as not ready while no ML-DSA-87 release key is built in (see [Release signing keys](#release-signing-keys)).

## Scale Validation

For the performance and fleet-smoke path specifically:

```bash
make scale
```

That runs:

- the reverse-mode 100-agent smoke test
- the dashboard snapshot benchmark

Useful environment variables:

```bash
FLEET_SCALE_AGENT_COUNT=100
FLEET_SCALE_COLLECTION_ROUNDS=2
FLEET_SCALE_ASSERT_ALLOC_MB=100
```

## GitHub Release Workflow

The repository already includes the code-side release plumbing for:

- Goreleaser packaging
- signature sync
- manifest generation
- release asset validation and a smoke test; the manifest names a release only after both passed
- build provenance records
- WinGet 1.12 portable-manifest generation and real Windows lifecycle validation
- Pages deployment workflow

How the website is published, always after `scripts/check-public-site.sh` has checked it:

- An ordinary push to `main` is published by `ci.yml`, once its checks have passed.
- `pages.yml` runs on request, for `main` only. The release workflow starts it.
- `pages-sync.yml` looks every 5 minutes whether the live manifest is behind, and publishes only when `main` already names the latest release.

For every stable tag, follow [Publishing Stable Releases to WinGet](winget-publishing.md). The release workflow uploads a `winget-manifests-v<version>` artifact and proves it on `windows-latest`, but Microsoft catalog publication remains an explicit maintainer step with external validation and moderation.

Prepare the exact successful release artifact without mutating GitHub:

```bash
./scripts/prepare-winget-submission.sh v2.4.2 ~/cenvero-fleet-winget-v2.4.2
```

After reviewing the resulting metadata and three manifests, use the interactive local-credential helper:

```bash
./scripts/submit-winget-release.sh \
  v2.4.2 \
  ~/cenvero-fleet-winget-v2.4.2
```

The submit helper revalidates signatures, trusted comments, archives, and hashes; stages exactly three files; shows the complete diff; and requires typed confirmation before it pushes a fork branch or opens the Microsoft pull request. It refuses CI/non-interactive use and never handles a bot token. A release is not officially available from the `winget` source until Microsoft merges that pull request and its catalog propagates.

Maintainers should provision the signing key, release secrets, and GitHub release environment before publishing public tags. The local maintainer material is the right place for the exact operational checklist. `secrets-preflight.yml` checks the secrets weekly and on demand, so run it before you tag.

### Release signing keys

The signing keys are secrets of the `release` environment on GitHub, which [has to be protected](#the-release-environment): `MINISIGN_SECRET_KEY`, `MINISIGN_PASSWORD` and `MINISIGN_PUBLIC_KEY`, and `RELEASE_MLDSA87_SECRET_KEY` for ML-DSA-87. A release is refused while no ML-DSA-87 public key is built in, or when a secret does not match its public key.

To set up the ML-DSA-87 key:

1. Run `go run ./tools/releasesign keygen -out <file outside the repo>`. It writes the private key to that file and prints one line.
2. Paste that line into `trustedMLDSA87Keys` in `internal/update/signing_key.go`.
3. Store the file's content as the `RELEASE_MLDSA87_SECRET_KEY` secret, then archive the file offline or delete it.

`releasesign` can also `sign`, `verify`, `check-key` and print the `trusted-keys`.

To replace a key, ship its successor first: add the new ML-DSA-87 key with status `next-reserved`, or the new minisign key to `nextMinisignPublicKeys`, one or more releases before you sign with it. `scripts/sync-signing-key.sh` refuses to replace the committed minisign key unless `FLEET_ROTATE_MINISIGN_KEY=1` is set; the release workflow never sets it.

The weekly `resign-manifest` job in `release.yml` renews the manifest's 30 days (`FLEET_MANIFEST_LIFETIME_DAYS`, 1 to 90). Like every job with the keys it runs in the `release` environment, so if that needs approval, approve it. When nobody does for 30 days, the manifest expires and clients stop updating until it is signed again.

### The release environment

Whoever can use the `release` environment can sign as Fleet. Who that is, is a setting of the repository. **No workflow file can enforce it:** who may push
a branch can push a workflow of their own with it. So set it on GitHub before the first release, and look at it again when somebody gets write access.

1. *Settings → Environments → release*: allow only selected branches and tags: `main`, `v*` and `app-v*`.
2. In the same place, add a **required reviewer**. Then nothing uses the keys before somebody has looked at the run. This is the safest setting, and it
   costs an approval for each job that uses the environment, also every week for the two scheduled workflows (`resign-manifest` and `secrets-preflight.yml`).
3. *Settings → Rules*: protect `main` against force pushes and deletion, and let only maintainers make tags that begin with `v` or `app-v`. Without a required reviewer
   this step is not optional, or the first one is worth nothing. The release jobs push the manifest to `main` with the token of the workflow, so a rule that asks
   for a pull request there needs an exception for them.
4. Give nobody else write access who should not be able to release.

`scripts/check-release-environment.sh` runs first in both release workflows and stops them while neither a reviewer nor step 1 with rules for `main` and for tags is set.
It finds a setting that was forgotten; it doesn't replace one. The weekly signing of the manifest does not stop for it, because clients could not update any more after 30 days;
`secrets-preflight.yml` reports it every week and at every push to `main`, without failing. When GitHub does not answer, the check fails and says so: run the job again.

What the workflows do themselves: no job that builds or signs something restores a cache, programs of other projects are named by their hash, and the Mac app is built in a job without
secrets and signed in another one that runs only scripts of this repository and tools of the system.

### Releasing the desktop apps

The [apps](apps.md) have versions of their own. The tag `app-v1.2.3` starts `release-apps.yml`, which builds the Mac app and the Windows app, signs every archive twice like fleet's, publishes them, and adds them to the same signed manifest as `app_channels` and `apps`. Nothing about fleet changes, and a release of fleet changes nothing about the apps. The channel follows from the tag by the same rule (`app-v1.2.3-beta.1` is a beta).

A stable Mac app must be signed with a Developer ID and notarized by Apple, or macOS refuses to open it. That needs these secrets in the `release` environment: `APPLE_CERTIFICATE` (the certificate as a base64 `.p12`), `APPLE_CERTIFICATE_PASSWORD`, `APPLE_NOTARY_KEY` (the text of an App Store Connect `.p8` key), `APPLE_NOTARY_KEY_ID` and `APPLE_NOTARY_ISSUER`. The Windows app has no code signing certificate yet, so Windows warns about an unknown publisher when it is first started. The workflow signs it as soon as one is configured (`apps/windows/scripts/sign.ps1`): it uses Microsoft's signing service with `ARTIFACT_SIGNING_ENDPOINT`, `ARTIFACT_SIGNING_ACCOUNT`, `ARTIFACT_SIGNING_PROFILE`, `AZURE_TENANT_ID` and `AZURE_CLIENT_ID` in the same environment. With the variable `WINDOWS_SIGNING_REQUIRED` set to `true` a stable version without a signature is stopped. A signed app accepts only updates of the same publisher.

People download the disk image and the installers (`Fleet-1.2.3.dmg`, `Fleet-1.2.3-setup-x64.exe`, `Fleet-1.2.3-setup-arm64.exe`). The apps update themselves with the zip archives, so only those have the project's two signatures and are in the manifest; all of them have a build provenance record.

Release fleet before the first app: *Install Fleet CLI* in an app installs the newest stable fleet, and that one has to know the command `fleet app`, which v2.7.0 and older do not.

## Practical Release Sequence

Once GitHub is configured, a sensible release sequence is:

```bash
make release-ready
git tag -s v0.1.0 -m "Release v0.1.0"
git push origin v0.1.0
```

Then verify the live release before announcing it.

### Which channel a tag publishes to

`scripts/release-channel.sh` is the one rule the release workflow uses, checked before
anything is built or published:

| Tag | Channel |
|---|---|
| `v2.6.2` | stable |
| `v3.0.0-beta.2`, `v3.0.0-rc.1` | beta |
| `v3.0.0-alpha.1` | alpha |

Any other pre-release suffix (`v3.0.0-preview.1`, `v3.0.0-rc` with no number) stops the
release, so a tag GitHub marks as a pre-release can never land in the stable manifest that
installers and `fleet update` read by default. WinGet jobs run only for stable tags.

## Rollback Guidance

If a release is broken but not security-critical:

- leave the bad release available for forensics
- ship a fixed release as soon as possible
- tell operators to run `fleet update rollback` in the meantime

The manifest can't be pointed back by hand: it is signed, and `scripts/update-manifest.sh` never moves a channel to an older release.

If the broken release contains a critical security fix, roll forward with a hotfix instead of pointing operators back to a vulnerable build.
