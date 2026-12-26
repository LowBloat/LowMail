#!/usr/bin/env bash
# Usage: android_smoke.sh <out-dir> [old.apk]
# Tests the debug APK on the running emulator (android_smoke.mjs drives the
# page): a new installation adds an account, reads mail and saves a file, and
# the app lives through Android making its activity again. With old.apk, the
# last Tauri release signed with this build's debug key, it also installs over
# that one and must find the account and password kept there. Screenshots and
# the log go to <out-dir>.
set -euo pipefail
out="$1"
old="${2:-}"
apk=packaging/android/app/build/outputs/apk/debug/app-debug.apk
package=dev.lowbloat.lowmail
mkdir -p "$out"

finish() {
	local status=$?
	adb exec-out screencap -p > "$out/last.png" || true
	adb logcat -d > "$out/logcat.txt" || true
	if [ "$status" -ne 0 ]; then
		echo "--- log of $package and crashes"
		grep -E "LowMail|Wails|GoLog| Go +:|AndroidRuntime|chromium|DEBUG +:" "$out/logcat.txt" | tail -n 80 || true
	fi
}
trap finish EXIT

process() {
	adb shell pidof "$package" | tr -d '\r'
}

open_app() {
	adb shell am start -W -a android.intent.action.MAIN -c android.intent.category.LAUNCHER -n "$package/.MainActivity"
}

# Opens the app and forwards its DevTools socket, which has the process id.
start() {
	local pid=""
	open_app
	for _ in $(seq 1 60); do
		pid="$(process || true)"
		if [ -n "$pid" ] && adb shell grep -q "webview_devtools_remote_$pid" /proc/net/unix; then
			adb forward tcp:9222 "localabstract:webview_devtools_remote_$pid"
			return
		fi
		sleep 2
	done
	echo "LowMail did not start" >&2
	return 1
}

step() {
	bun .github/scripts/android_smoke.mjs "$@"
}

screenshot() {
	adb exec-out screencap -p > "$out/$1.png"
}

# Play services sets itself up on a new emulator and restarts within a minute,
# and Android then ends every app whose WebView got fonts from it.
adb shell pm disable-user --user 0 com.google.android.gms

echo "== New installation"
adb logcat -c || true
adb install -r "$apk"
start
screenshot 1-start
step add-account
screenshot 2-inbox
step inbox
screenshot 3-message
step save

echo "== Another activity in the same process"
pid="$(process)"
# Android makes the activity again when the size of the letters changes.
adb shell settings put system font_scale 1.15
sleep 5
step inbox
adb shell settings put system font_scale 1.0
sleep 5
adb shell input keyevent KEYCODE_BACK # nothing to go back to: leaves the app
sleep 2
open_app
step inbox
if [ "$(process)" != "$pid" ]; then
	echo "LowMail started again instead of going on" >&2
	exit 1
fi

if [ -n "$old" ]; then
	echo "== Over the last Tauri release"
	adb uninstall "$package"
	adb install "$old"
	open_app
	sleep 20 # it makes its database
	screenshot 4-old
	adb shell am force-stop "$package"
	adb install -r "$apk"

	# run-as works for a debug build, in the folder of the app. The account
	# goes in from here because the old release cannot be driven.
	data="$(mktemp -d)"
	# Android takes a moment to know that the app is a debug build now.
	for _ in $(seq 1 30); do
		if adb shell run-as "$package" true; then break; fi
		sleep 1
	done
	for file in lowmail.db lowmail.db-wal; do
		adb shell -T "run-as $package sh -c 'if [ -f $file ]; then cat $file; fi'" > "$data/$file"
	done
	if [ "$(head -c 15 "$data/lowmail.db")" != "SQLite format 3" ]; then
		echo "The old release made no database where it should:" >&2
		adb shell run-as "$package" ls -la >&2
		head -c 300 "$data/lowmail.db" >&2
		exit 1
	fi
	[ -s "$data/lowmail.db-wal" ] || rm "$data/lowmail.db-wal"
	id="$(step seed "$data/lowmail.db")"
	adb shell run-as "$package" rm -f lowmail.db-wal lowmail.db-shm
	adb shell -T "run-as $package sh -c 'cat > lowmail.db'" < "$data/lowmail.db"
	printf alice | adb shell -T "run-as $package sh -c 'mkdir -p secrets && cat > secrets/$id'"
	rm -r "$data"

	start
	step inbox
	screenshot 5-upgraded
fi
echo "Everything works"
