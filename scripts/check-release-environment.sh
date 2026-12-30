#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# Stop a release while the GitHub environment "release", which holds the signing keys,
# lets every branch use them. Reads the settings of GITHUB_REPOSITORY with gh.
#
# This finds a setting that was forgotten or taken away. It protects nothing by itself:
# whoever may push a branch can also push a workflow without this check. Only the
# settings do that, see "The release environment" in docs/releases-and-updates.md.
#
# Good is one of these:
#   - somebody has to approve each job that uses the environment, or
#   - only named branches and tags may use it, and rules say who may change the main
#     branch and make release tags.
set -euo pipefail
: "${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is required}"

read_setting() { # PATH
  local try
  for try in 1 2 3; do
    gh api "repos/${GITHUB_REPOSITORY}/$1" 2>/dev/null && return 0
    [ "${try}" = 3 ] || sleep "${FLEET_CHECK_PAUSE:-5}"
  done
  echo "::error::the settings of the release environment could not be read ($1). This says nothing about them: run the job again" >&2
  return 1
}
stop() {
  echo "::error::$1 Nothing was built or signed. See \"The release environment\" in docs/releases-and-updates.md" >&2
  exit 1
}

environment="$(read_setting environments/release)" || exit 1
if jq -e '[.protection_rules[]? | select(.type == "required_reviewers")] | length > 0' <<<"${environment}" >/dev/null; then
  echo "the release environment asks for an approval"
  exit 0
fi
jq -e '.deployment_branch_policy != null' <<<"${environment}" >/dev/null ||
  stop "the environment \"release\" is not protected: any branch can use the signing keys."
# There are two kinds of protection for a branch, and either will do.
rules="$(read_setting rules/branches/main)" || exit 1
branch="$(read_setting branches/main)" || exit 1
jq -e 'length > 0' <<<"${rules}" >/dev/null || jq -e '.protected == true' <<<"${branch}" >/dev/null ||
  stop "the environment \"release\" is open to the main branch, and no rule protects that."
rulesets="$(read_setting rulesets)" || exit 1
jq -e '[.[] | select(.target == "tag" and .enforcement == "active")] | length > 0' <<<"${rulesets}" >/dev/null ||
  stop "the environment \"release\" is open to release tags, and no rule says who may make them."
echo "the release environment is open to named branches and tags only, and rules protect those"
