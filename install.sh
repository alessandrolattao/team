#!/bin/sh
# Installs or updates `team`, the team plugin's command, from the plugin's GitHub releases: the binary for this
# platform (linux or darwin, amd64 or arm64), checked against the release's checksums.txt (sha256) before it
# replaces anything.
#   curl -fsSL https://raw.githubusercontent.com/alessandrolattao/team/main/install.sh | sh
#                                  installs the latest release
#   sh install.sh <version>        installs that release (0.9.0 or v0.9.0)
#   sh install.sh --if-needed      installs the release of the plugin this file belongs to (version in its
#                                  .claude-plugin/plugin.json), only when `team` is missing or `team version`
#                                  says another one; no network call otherwise. A build from source (`team
#                                  version` prints dev) counts as current. The plugin's SessionStart hook runs it.
# It installs into ~/.local/bin/team, or $TEAM_BIN_DIR/team, and says when that folder is not on PATH. Run again,
# it updates.
set -eu

repo=alessandrolattao/team
dir=${TEAM_BIN_DIR:-$HOME/.local/bin}

fail() {
	echo "team install: $*" >&2
	exit 1
}

version=""
case "${1:-}" in
--if-needed)
	manifest="$(cd "$(dirname "$0")" && pwd)/.claude-plugin/plugin.json"
	[ -f "$manifest" ] || fail "--if-needed: no $manifest beside this file"
	version=$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$manifest" | head -1)
	[ -n "$version" ] || fail "--if-needed: no version in $manifest"
	# The team that runs: the one on PATH, else the one this file installs.
	current=$(command -v team 2>/dev/null || true)
	[ -n "$current" ] || [ ! -x "$dir/team" ] || current="$dir/team"
	if [ -n "$current" ]; then
		have=$("$current" version 2>/dev/null || true)
		[ "$have" != dev ] && [ "$have" != "$version" ] || exit 0
	fi
	;;
"") ;;
-*) fail "usage: install.sh [<version> | --if-needed]" ;;
*) version=${1#v} ;;
esac

case "$(uname -s)" in
Linux) os=linux ;;
Darwin) os=darwin ;;
*) fail "no build for $(uname -s): linux and darwin only" ;;
esac
case "$(uname -m)" in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) fail "no build for $(uname -m): amd64 and arm64 only" ;;
esac
command -v curl >/dev/null 2>&1 || fail "curl is needed to download team"

file="team_${os}_${arch}"
if [ -n "$version" ]; then
	url="https://github.com/$repo/releases/download/v$version"
else
	url="https://github.com/$repo/releases/latest/download"
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL -o "$tmp/$file" "$url/$file" || fail "cannot download $url/$file"
curl -fsSL -o "$tmp/checksums.txt" "$url/checksums.txt" || fail "cannot download $url/checksums.txt"

# The release's checksum of this file: its line in checksums.txt, as sha256sum writes it (a path before its name
# is allowed).
want=$(awk -v f="$file" '{ n = $2; sub(/^\*/, "", n); sub(/.*\//, "", n); if (n == f) { print $1; exit } }' "$tmp/checksums.txt")
[ -n "$want" ] || fail "checksums.txt has no line for $file"
if command -v sha256sum >/dev/null 2>&1; then
	got=$(sha256sum "$tmp/$file" | cut -d' ' -f1)
elif command -v shasum >/dev/null 2>&1; then
	got=$(shasum -a 256 "$tmp/$file" | cut -d' ' -f1)
else
	fail "sha256sum or shasum is needed to check the download"
fi
[ "$got" = "$want" ] || fail "$file does not match its checksum in the release (got $got, want $want): not installed"

# Into the folder first, then renamed onto team in one step: a team running meanwhile keeps its file, and two
# installs at the same time leave one whole binary.
mkdir -p "$dir"
chmod 755 "$tmp/$file"
cp "$tmp/$file" "$dir/.team.$$"
mv -f "$dir/.team.$$" "$dir/team"
echo "team $("$dir/team" version) installed in $dir/team"
case ":$PATH:" in
*":$dir:"*) ;;
*) echo "$dir is not on PATH: add it (export PATH=\"$dir:\$PATH\" in your shell's profile), the plugin runs team from there" ;;
esac
