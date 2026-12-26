#!/usr/bin/env bash
# Builds the Windows release files from the Go app, in Git Bash:
#   build/release/LowMail-<v>-windows-x64-setup.exe     NSIS setup (updater file)
#   build/release/LowMail-<v>-windows-x64-portable.zip  LowMail.exe, README, licences
# Needs the interface (bun install, bun run build), Go and makensis (MAKENSIS
# overrides the path).
set -euo pipefail
cd "$(dirname "$0")/../.."
source packaging/common.sh

version="$(app_version)"
require_interface
work=build/windows
rm -rf "$work"
mkdir -p "$work" "$RELEASE_DIR"

# Icon, version information and manifest (DPI awareness, Common Controls 6),
# compiled into a .syso that go build links into package main. Wails' own
# build generates it the same way and deletes it afterwards.
render packaging/windows/info.json "$version" "$work/info.json"
render packaging/windows/lowmail-desktop.exe.manifest "$version" "$work/lowmail-desktop.exe.manifest"
syso="$PWD/wails_windows_amd64.syso"
trap 'rm -f "$syso"' EXIT
wails3 generate syso -arch amd64 -icon packaging/icons/icon.ico \
	-manifest "$work/lowmail-desktop.exe.manifest" -info "$work/info.json" -out "$syso"

GOOS=windows GOARCH=amd64 go build -tags production -trimpath \
	-ldflags "$(app_ldflags) -H windowsgui" -o "$work/lowmail-desktop.exe" .
rm -f "$syso"

portable="$work/portable"
add_notices "$portable"

makensis="${MAKENSIS:-}"
if [ -z "$makensis" ]; then
	for candidate in makensis "/c/Program Files (x86)/NSIS/makensis.exe" "/c/Program Files/NSIS/makensis.exe"; do
		if command -v "$candidate" >/dev/null 2>&1; then
			makensis="$candidate"
			break
		fi
	done
fi
if [ -z "$makensis" ]; then
	echo "makensis not found: install NSIS 3 or set MAKENSIS." >&2
	exit 1
fi
setup="$RELEASE_DIR/LowMail-$version-windows-x64-setup.exe"
MSYS_NO_PATHCONV=1 "$makensis" -V3 -WX -INPUTCHARSET UTF8 \
	"-DVERSION=$version" \
	"-DAPPEXE=$(cygpath -w "$PWD/$work/lowmail-desktop.exe")" \
	"-DNOTICES=$(cygpath -w "$PWD/$portable")" \
	"-DOUTFILE=$(cygpath -w "$PWD/$setup")" \
	"$(cygpath -w "$PWD/packaging/windows/installer.nsi")"

cp "$work/lowmail-desktop.exe" "$portable/LowMail.exe"
cp README.md LICENSE "$portable/"
zip="$RELEASE_DIR/LowMail-$version-windows-x64-portable.zip"
rm -f "$zip"
powershell.exe -NoProfile -NonInteractive -Command \
	"Compress-Archive -Path '$(cygpath -w "$PWD/$portable")\\*' -DestinationPath '$(cygpath -w "$PWD/$zip")'"

ls -l "$RELEASE_DIR"
