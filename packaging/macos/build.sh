#!/usr/bin/env bash
# Builds the macOS release files from the Go app, on macOS:
#   build/release/LowMail-<v>-macos-universal.app.tar.gz  (updater file)
#   build/release/LowMail-<v>-macos-universal.dmg         (skipped with MACOS_DMG=0)
# LowMail.app is universal (arm64 + x86_64) and ad-hoc signed; the Tauri
# updater swaps it in for the installed bundle.
# Needs the interface (bun install, bun run build), Go and the Xcode command line
# tools.
set -euo pipefail
cd "$(dirname "$0")/../.."
source packaging/common.sh

version="$(app_version)"
require_interface
work=build/macos
rm -rf "$work"
mkdir -p "$work" "$RELEASE_DIR"

# Wails needs cgo; Go 1.27 needs macOS 13 or later.
export CGO_ENABLED=1 MACOSX_DEPLOYMENT_TARGET=13.0
export CGO_CFLAGS="-mmacosx-version-min=13.0" CGO_LDFLAGS="-mmacosx-version-min=13.0"
for arch in arm64 amd64; do
	GOOS=darwin GOARCH="$arch" go build -tags production -trimpath \
		-ldflags "$(app_ldflags)" -o "$work/lowmail-desktop-$arch" .
done

app="$work/LowMail.app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
lipo -create -output "$app/Contents/MacOS/lowmail-desktop" "$work/lowmail-desktop-arm64" "$work/lowmail-desktop-amd64"
chmod 755 "$app/Contents/MacOS/lowmail-desktop"
cp packaging/icons/icon.icns "$app/Contents/Resources/icon.icns"
add_notices "$app/Contents/Resources"
render packaging/macos/Info.plist "$version" "$app/Contents/Info.plist"
plutil -lint "$app/Contents/Info.plist"

codesign --force --deep --sign - "$app"
codesign --verify --deep --strict --verbose=2 "$app"

# Entries rooted at LowMail.app/ (no ./): the updater drops the first path
# component. COPYFILE_DISABLE keeps AppleDouble (._*) files out.
COPYFILE_DISABLE=1 tar -czf "$RELEASE_DIR/LowMail-$version-macos-universal.app.tar.gz" -C "$work" LowMail.app

if [ "${MACOS_DMG:-1}" != "0" ]; then
	staging="$work/dmg"
	mkdir -p "$staging"
	cp -R "$app" "$staging/"
	ln -s /Applications "$staging/Applications"
	dmg="$RELEASE_DIR/LowMail-$version-macos-universal.dmg"
	# hdiutil fails now and then on CI machines with "Resource busy".
	for attempt in 1 2 3; do
		if hdiutil create -volname LowMail -srcfolder "$staging" -fs HFS+ -format UDZO -ov "$dmg"; then
			break
		fi
		[ "$attempt" = 3 ] && exit 1
		sleep 10
	done
fi

ls -l "$RELEASE_DIR"
