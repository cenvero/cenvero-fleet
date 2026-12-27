// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package helpers

// AgentsMarker is where the part of an AGENTS.md begins that Fleet writes.
const AgentsMarker = "<!-- cenvero-fleet -->"

// guidance is what every one of them says.
func guidance() string {
	return "Cenvero Fleet (`fleet`) is a self-hosted fleet manager for Linux, macOS, and Windows\n" +
		"servers, operated over an authenticated SSH transport.\n\n" +
		"**Before doing anything, run:**\n\n" +
		"```bash\nfleet context\n```\n\n" +
		"That prints the complete, always-current command reference, concepts, and workflows\n" +
		"(generated from the installed binary). Use `fleet context --json` for a structured\n" +
		"command tree. If it is too long for your tool output, run `fleet context --summary`\n" +
		"and then `fleet context --section <group>` for the command groups you need. Use\n" +
		"`fleet ai <command>` (e.g. `fleet ai file upload`, add `--json`)\n" +
		"to get the full help for any single command. Then operate with\n" +
		"`fleet <group> <subcommand> ...`.\n\n" +
		"Guidance:\n" +
		"- Most commands print JSON to stdout — parse it.\n" +
		"- Check state first: `fleet status` and `fleet server list`.\n" +
		"- Add `--config-dir <path>` for a non-default controller location.\n" +
		"- Confirm before destructive actions: `server remove`, `file rm`, `key rotate`,\n" +
		"  `update apply`, `self-uninstall`, `config restore`.\n" +
		"- Edit files on a server in place: `fleet file view <server> <path>` (numbered\n" +
		"  lines + sha256), then `fleet file edit <server> <path> --old '<exact text>'\n" +
		"  --new '<text>' --expect-sha256 <sha256>` (or --insert-after N --text, --edits,\n" +
		"  --dry-run, --undo). Never download/re-upload a file to change it, and never\n" +
		"  rewrite files with `fleet exec` + sed/echo — `file edit` keeps owner, mode,\n" +
		"  ACLs and SELinux labels and never leaves a half-written file.\n" +
		"- If an edit fails with `cannot_replace` (e.g. a file bind-mounted into a\n" +
		"  container), nothing changed: repeat it with `--in-place`. That is not atomic;\n" +
		"  Fleet saves the current version first, and `--undo --force` restores it if\n" +
		"  the write was interrupted (`write_incomplete`).\n" +
		"- Move files with `fleet file upload|download|list`; interactive UIs are\n" +
		"  `fleet files <server>` (terminal) and `fleet file ui` (browser).\n"
}

func claudeSkill() string {
	return "---\n" +
		"name: cenvero-fleet\n" +
		"description: Operate Cenvero Fleet — a self-hosted SSH-based fleet manager (servers, services, logs, metrics, firewall, files and transfers) via the `fleet` CLI. Use whenever the user mentions Cenvero Fleet, the `fleet` command, or managing their fleet of servers.\n" +
		"---\n\n" +
		"# Cenvero Fleet\n\n" +
		guidance()
}

func claudeCommand() string {
	return "---\n" +
		"description: Load the Cenvero Fleet CLI and operate the user's fleet for this session\n" +
		"---\n\n" +
		"Run `fleet context` now (with the Bash tool) and read its full output. It is the\n" +
		"complete, self-describing reference for the Cenvero Fleet CLI — every command,\n" +
		"concept, and safety rule — generated live from the installed binary. Keep it in\n" +
		"mind for the rest of this session; you do not need to reload it unless the context\n" +
		"is compacted. If it is too long for your tool output, run `fleet context --summary`\n" +
		"and then `fleet context --section <group>` for the command groups you need.\n\n" +
		"You are now the user's fleet operator:\n\n" +
		"- Inspect and control their servers with `fleet <group> <subcommand> ...`; most\n" +
		"  commands print JSON to stdout — parse it.\n" +
		"- For the full help of any one command, run `fleet ai <command>` (add `--json`).\n" +
		"- Check state first (`fleet status`, `fleet server list`). Confirm before\n" +
		"  destructive or outward-facing actions (`server remove`, `file rm`, `key rotate`,\n" +
		"  `update apply`, `self-uninstall`).\n\n" +
		"Then help with this request — if it is empty, summarize the fleet's current state\n" +
		"and suggest next steps:\n\n" +
		"$ARGUMENTS\n"
}

func codexPrompt() string {
	return "Run `fleet context` to load the full Cenvero Fleet command reference and concepts,\n" +
		"then help with the request below.\n\n" +
		"$ARGUMENTS\n\n" +
		"---\n\n" +
		guidance()
}

// AgentsText is that part.
func AgentsText() string {
	return AgentsMarker + "\n# Cenvero Fleet\n\n" + guidance()
}
