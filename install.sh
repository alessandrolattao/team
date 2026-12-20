#!/bin/sh
# Installs or updates `team`, the team plugin's command, from the plugin's GitHub releases: the binary for this
# platform (linux or darwin, amd64 or arm64), checked against the release's checksums.txt (sha256) before it
# replaces anything.
#   curl -fsSL https://raw.githubusercontent.com/alessandrolattao/team/main/install.sh | sh
#                                  installs the latest release
#   sh install.sh <version>        installs that release (0.9.0 or v0.9.0)
#   sh install.sh --if-needed      installs the release of the plugin this file belongs to (version in its
#                                  .claude-plugin/plugin.json), only when `team` is missing or `team version`
#                                  says an older one (major, minor and patch compared as numbers; a version that
#                                  cannot be read counts as older): a session on an older plugin leaves a newer
#                                  team and its daemon as they are. No network call otherwise. A build from
#                                  source (`team version` prints dev) counts as current. The plugin's
#                                  SessionStart hook runs it.
# It installs into ~/.local/bin/team, or $TEAM_BIN_DIR/team, and says when that folder is not on PATH. Run again,
# it updates.
# Each time it installs a binary it registers the daemon's user service (team daemon: a systemd user unit,
# team.service, on Linux; a launch agent, team.daemon, on macOS) with this PATH, and restarts it on the new
# binary; a daemon stopped by hand (team daemon stop) stays stopped. A PATH never shortens the service's: a service
# already registered keeps its own PATH, order included, when it has every entry of this one; otherwise it gets
# this PATH followed by the entries of its own this one lacks. No firewall rule: the daemon listens on port 47100,
# TCP and UDP, and finds the LAN's machines with mDNS.
set -eu

repo=alessandrolattao/team
dir=${TEAM_BIN_DIR:-$HOME/.local/bin}

fail() {
	echo "team install: $*" >&2
	exit 1
}

# triple <version>: whether it is major.minor.patch, three numbers joined by dots.
triple() {
	case "$1" in
	*[!0-9.]* | .* | *. | *..* | *.*.*.*) return 1 ;;
	*.*.*) return 0 ;;
	esac
	return 1
}

# older <a> <b>: whether version <a> is older than <b> (major.minor.patch), its parts compared as numbers one by
# one; an <a> that is not major.minor.patch counts as older.
older() {
	triple "$1" || return 0
	# The parts still to compare, each followed by its dot.
	set -- "$1." "$2."
	while [ -n "$1" ]; do
		[ "${1%%.*}" -eq "${2%%.*}" ] || {
			[ "${1%%.*}" -lt "${2%%.*}" ]
			return
		}
		set -- "${1#*.}" "${2#*.}"
	done
	return 1
}

# service_path <its PATH>: the PATH the daemon's service gets, given the one it has (empty when it is not
# registered yet, or has none). Its own, order included, when it has every entry of this PATH: the sessions the
# daemon starts install with the daemon's PATH, and a shorter one never replaces it. Otherwise this PATH,
# followed by the service's entries it lacks, in their order. With none: this PATH.
service_path() {
	svc=$1
	new=$PATH
	[ -n "$svc" ] || {
		printf '%s' "$new"
		return
	}
	# Each entry in turn, the colon added after the last one ending it too.
	rest=$new:
	all=1
	while [ -n "$rest" ]; do
		e=${rest%%:*}
		rest=${rest#*:}
		case ":$svc:" in *":$e:"*) ;; *) all=0 ;; esac
	done
	[ "$all" = 0 ] || {
		printf '%s' "$svc"
		return
	}
	rest=$svc:
	while [ -n "$rest" ]; do
		e=${rest%%:*}
		rest=${rest#*:}
		case ":$new:" in *":$e:"*) ;; *) new=$new:$e ;; esac
	done
	printf '%s' "$new"
}

version=""
case "${1:-}" in
--if-needed)
	manifest="$(cd "$(dirname "$0")" && pwd)/.claude-plugin/plugin.json"
	[ -f "$manifest" ] || fail "--if-needed: no $manifest beside this file"
	version=$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$manifest" | head -1)
	[ -n "$version" ] || fail "--if-needed: no version in $manifest"
	triple "$version" || fail "--if-needed: version $version in $manifest is not major.minor.patch"
	# The team that runs: the one on PATH, else the one this file installs.
	current=$(command -v team 2>/dev/null || true)
	[ -n "$current" ] || [ ! -x "$dir/team" ] || current="$dir/team"
	# A build from source, or the plugin's version or a newer one: left as it is, its daemon too.
	if [ -n "$current" ]; then
		have=$("$current" version 2>/dev/null || true)
		[ "$have" != dev ] && older "$have" "$version" || exit 0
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

# The daemon's user service, on the binary just installed. Its failures do not fail the install: team daemon
# status says how it stands.
stopped=${XDG_STATE_HOME:-$HOME/.local/state}/team/cluster/stopped
case "$os" in
linux)
	if command -v systemctl >/dev/null 2>&1; then
		# systemd's specifiers and quotes: % doubled, \ and " escaped, inside the double quotes of each value.
		unit_value() { printf '%s' "$1" | sed 's/%/%%/g; s/\\/\\\\/g; s/"/\\"/g'; }
		if [ -n "${TEAM_BIN_DIR:-}" ]; then
			exec_start="\"$(unit_value "$dir/team")\" daemon"
		else
			exec_start="%h/.local/bin/team daemon"
		fi
		unit_dir=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user
		# The unit's PATH until now, its quotes and specifiers undone, as systemd reads it.
		was=""
		[ ! -f "$unit_dir/team.service" ] ||
			was=$(sed -n 's/^Environment="PATH=\(.*\)"$/\1/p' "$unit_dir/team.service" | head -1 | sed 's/\\\(.\)/\1/g; s/%%/%/g')
		mkdir -p "$unit_dir"
		{
			echo "[Unit]"
			echo "Description=team: the team plugin's daemon (the LAN's cluster, the scheduler, each repository's cycle)"
			echo
			echo "[Service]"
			echo "ExecStart=$exec_start"
			echo "Restart=always"
			echo "RestartSec=5"
			# A stop or restart signals the daemon alone: the Claude sessions and processes it started stay up.
			echo "KillMode=process"
			# When the kernel's OOM killer kills one of its processes, the others go on.
			echo "OOMPolicy=continue"
			echo "Environment=\"PATH=$(unit_value "$(service_path "$was")")\""
			# The team's state and data folders, where the sessions have them.
			for v in XDG_STATE_HOME XDG_DATA_HOME; do
				eval "val=\${$v:-}"
				[ -z "$val" ] || echo "Environment=\"$v=$(unit_value "$val")\""
			done
			echo
			echo "[Install]"
			echo "WantedBy=default.target"
		} >"$unit_dir/.team.service.$$"
		mv -f "$unit_dir/.team.service.$$" "$unit_dir/team.service"
		if ! systemctl --user daemon-reload 2>/dev/null; then
			echo "the daemon's service is in $unit_dir/team.service, but systemd's user manager does not answer: team daemon start starts it"
		elif [ -f "$stopped" ]; then
			echo "the daemon was stopped by hand: it stays stopped (team daemon start starts it)"
		elif systemctl --user enable team.service >/dev/null 2>&1 && systemctl --user restart team.service 2>/dev/null; then
			echo "the daemon runs as the user service team.service"
		else
			echo "the daemon's service did not start: team daemon status says how it stands"
		fi
	else
		echo "no systemd here: the daemon is not registered as a service, run team daemon yourself"
	fi
	;;
darwin)
	# XML's own characters, escaped.
	plist_value() { printf '%s' "$1" | sed 's/&/\&amp;/g; s/</\&lt;/g; s/>/\&gt;/g'; }
	plist=$HOME/Library/LaunchAgents/team.daemon.plist
	# The launch agent's PATH until now, its XML characters undone.
	was=""
	[ ! -f "$plist" ] ||
		was=$(sed -n 's#.*<key>PATH</key><string>\([^<]*\)</string>.*#\1#p' "$plist" | head -1 | sed 's/&lt;/</g; s/&gt;/>/g; s/&amp;/\&/g')
	mkdir -p "$(dirname "$plist")"
	{
		echo '<?xml version="1.0" encoding="UTF-8"?>'
		echo '<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">'
		echo '<plist version="1.0">'
		echo '<dict>'
		echo '	<key>Label</key><string>team.daemon</string>'
		echo "	<key>ProgramArguments</key><array><string>$(plist_value "$dir/team")</string><string>daemon</string></array>"
		echo '	<key>EnvironmentVariables</key><dict>'
		echo "		<key>PATH</key><string>$(plist_value "$(service_path "$was")")</string>"
		for v in XDG_STATE_HOME XDG_DATA_HOME; do
			eval "val=\${$v:-}"
			[ -z "$val" ] || echo "		<key>$v</key><string>$(plist_value "$val")</string>"
		done
		echo '	</dict>'
		echo '	<key>RunAtLoad</key><true/>'
		echo '	<key>KeepAlive</key><true/>'
		echo '</dict>'
		echo '</plist>'
	} >"$plist.$$"
	mv -f "$plist.$$" "$plist"
	domain="gui/$(id -u)"
	if [ -f "$stopped" ]; then
		echo "the daemon was stopped by hand: it stays stopped (team daemon start starts it)"
	else
		launchctl bootout "$domain/team.daemon" >/dev/null 2>&1 || true
		if launchctl bootstrap "$domain" "$plist" 2>/dev/null || launchctl kickstart -k "$domain/team.daemon" >/dev/null 2>&1; then
			echo "the daemon runs as the launch agent team.daemon"
		else
			echo "the daemon's launch agent did not start: team daemon status says how it stands"
		fi
	fi
	;;
esac
case ":$PATH:" in
*":$dir:"*) ;;
*) echo "$dir is not on PATH: add it (export PATH=\"$dir:\$PATH\" in your shell's profile), the plugin runs team from there" ;;
esac
