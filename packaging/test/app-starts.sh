#!/usr/bin/env bash
# Usage: packaging/test/app-starts.sh <program> [screenshot.png]
# Starts the desktop app with an empty data folder and checks that it creates
# its database and keeps running. On Linux it runs on a virtual display and
# also checks that the window shows a painted interface, not a blank page
# (WebKit's helper programs missing or crashing leave one); it needs xvfb,
# xdotool, imagemagick and dbus.
set -euo pipefail

program="$1"
screenshot="${2:-}"

if [ "$(uname -s)" = Linux ] && [ -z "${APP_STARTS_INSIDE:-}" ]; then
	export APP_STARTS_INSIDE=1
	exec xvfb-run -a -s "-screen 0 1400x900x24" dbus-run-session -- bash "$0" "$@"
fi

folder="$(mktemp -d)"
export LOWMAIL_DATA_DIR="$folder/data" LOWMAIL_KEYRING_SERVICE="LowMail test"
"$program" > "$folder/log" 2>&1 &
pid=$!

finish() {
	local status=$?
	kill "$pid" 2>/dev/null || true
	if [ "$status" -ne 0 ]; then
		echo "--- output of $program"
		cat "$folder/log"
	fi
	rm -rf "$folder" || true
}
trap finish EXIT

running() {
	kill -0 "$pid" 2>/dev/null
}

# until_ok <what> <command...>: waits up to a minute for the command to succeed.
until_ok() {
	local what="$1"
	shift
	for _ in $(seq 1 60); do
		if "$@"; then
			echo "ok: $what"
			return
		fi
		if ! running; then
			echo "FAILED: $program exited before: $what" >&2
			exit 1
		fi
		sleep 1
	done
	echo "FAILED: $what" >&2
	exit 1
}

database_created() {
	[ -f "$LOWMAIL_DATA_DIR/lowmail.db" ]
}

window_visible() {
	xdotool search --onlyvisible --name '^LowMail' > /dev/null 2>&1
}

# A blank page has a handful of colors, smoothed text and icons far more.
interface_painted() {
	local colors
	import -window root "$shot" || return 1
	colors="$(identify -format '%k' "$shot")"
	[ "$colors" -gt 50 ]
}

until_ok "database created" database_created
if [ "$(uname -s)" = Linux ]; then
	shot="${screenshot:-$folder/screen.png}"
	mkdir -p "$(dirname "$shot")"
	until_ok "window visible" window_visible
	until_ok "interface painted" interface_painted
fi
sleep 5
if ! running; then
	echo "FAILED: $program did not keep running" >&2
	exit 1
fi
echo "ok: $program started"
