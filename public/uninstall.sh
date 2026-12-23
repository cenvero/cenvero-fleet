#!/bin/sh
# Removes the fleet binary that install.sh (or install.ps1) put on this
# machine, after asking. --yes, or FLEET_UNINSTALL_YES=1, skips the question.
set -eu

ASSUME_YES="${FLEET_UNINSTALL_YES:-0}"
for arg in "$@"; do
  case "$arg" in
    -y|--yes) ASSUME_YES=1 ;;
    *) echo "usage: uninstall.sh [--yes]" >&2; exit 2 ;;
  esac
done

# >>> homebrew helpers
# public/uninstall.sh carries this block unchanged (a test compares the two).
#
# is_homebrew_path PATH: whether PATH lies in a Homebrew prefix, keg or cask.
# Fleet knows its own executable by the same layouts
# (internal/core/install_manager.go) and leaves such a copy to brew for updates
# and removal, so the installer must neither put its own copy there nor replace
# a Homebrew link.
is_homebrew_path() {
  _lower="$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')"
  case "${_lower}" in
    /opt/homebrew/*|*/.linuxbrew/*|*/cellar/*/*/bin/*|*/caskroom/*/*/*) return 0 ;;
  esac
  return 1
}

# homebrew_owns PATH: whether PATH is, or is a link into, a Homebrew install.
homebrew_owns() {
  is_homebrew_path "$1" && return 0
  if [ -L "$1" ]; then
    _link="$(readlink "$1" 2>/dev/null || true)"
    case "${_link}" in /*) ;; *) _link="$(dirname "$1")/${_link}" ;; esac
    is_homebrew_path "${_link}" && return 0
  fi
  return 1
}
# <<< homebrew helpers


# is_fleet_binary PATH: whether PATH is a Cenvero Fleet binary. Every build
# carries the names of its Go packages; the file is only read, never run, as
# another program called fleet may do anything when started.
is_fleet_binary() {
  LC_ALL=C grep -q 'github\.com/cenvero/fleet/internal/' "$1" 2>/dev/null
}

confirm() {
  [ "$ASSUME_YES" = "1" ] && return 0
  printf 'Remove %s? [y/N]: ' "$1"
  # Not standard input: that is this script when it is piped into sh.
  reply=""
  { read -r reply </dev/tty; } 2>/dev/null || {
    echo
    echo "no terminal to ask on; run again with --yes to remove it" >&2
    failed=1
    return 1
  }
  case "$reply" in [Yy]|[Yy][Ee][Ss]) return 0 ;; esac
  return 1
}

# remove_binary PATH: removing a file needs write access to its directory.
remove_binary() {
  if [ -w "$(dirname "$1")" ] || [ "$(id -u)" = "0" ]; then rm -f -- "$1"
  elif command -v sudo >/dev/null 2>&1; then sudo rm -f -- "$1"
  else echo "cannot remove $1 without root privileges (sudo is unavailable)" >&2; return 1
  fi
}

found=0
removed=0
failed=0
for target in "/usr/bin/fleet" "/usr/local/bin/fleet" "/opt/homebrew/bin/fleet" "${HOME:-}/.local/bin/fleet" "${HOME:-}/.local/bin/fleet.exe"; do
  [ -f "$target" ] || continue
  # Homebrew only ever puts links in its bin directory: a plain file there was
  # copied in by an earlier version of install.sh, and brew cannot remove it.
  if [ -L "$target" ] && homebrew_owns "$target"; then
    echo "$target is managed by Homebrew and was left in place; remove it with: brew uninstall cenvero-fleet"
    found=1
    continue
  fi
  if ! is_fleet_binary "$target"; then
    echo "$target is not a Cenvero Fleet binary (or cannot be read) and was left in place"
    continue
  fi
  found=1
  if ! confirm "$target"; then
    echo "kept $target"
    continue
  fi
  if remove_binary "$target"; then
    echo "removed $target"
    removed=1
  else
    failed=1
  fi
done

if [ "$removed" -eq 1 ]; then
  echo "Configuration directories are left intact."
elif [ "$found" -eq 0 ]; then
  echo "No Cenvero Fleet binary found in a standard install path."
fi
exit "$failed"
