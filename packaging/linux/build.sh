#!/usr/bin/env bash
# Builds the Linux release files from the Go app (x86_64):
#   build/release/LowMail-<v>-linux-x64.deb               (updater file)
#   build/release/LowMail-<v>-linux-x64.rpm               (updater file)
#   build/release/LowMail-<v>-linux-x64.AppImage          (updater file)
#   build/release/LowMail-<v>-linux-x64-portable.tar.gz   LowMail, README, licences
# and build/linux/lowmail-desktop, which packaging/arch/build.sh packages for
# pacman. Needs the interface (bun install, bun run build), Go, a C compiler,
# libgtk-3-dev and libwebkit2gtk-4.1-dev. Build on the oldest distro the AppImage should run on
# (the release uses Ubuntu 22.04, as the Tauri builds did).
set -euo pipefail
cd "$(dirname "$0")/../.."
source packaging/common.sh

NFPM_VERSION=v2.48.0
LINUXDEPLOY_TAG=1-alpha-20251107-1
LINUXDEPLOY_SHA256=c20cd71e3a4e3b80c3483cef793cda3f4e990aca14014d23c544ca3ce1270b4d

version="$(app_version)"
require_interface
work=build/linux
rm -rf "$work"
mkdir -p "$work" "$RELEASE_DIR"

# gtk3: WebKitGTK 4.1 and GTK 3, which the Tauri builds used; Wails' default
# Linux backend is GTK 4 with WebKitGTK 6.0.
CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build -tags production,gtk3 -trimpath \
	-ldflags "$(app_ldflags)" -o "$work/lowmail-desktop" .

add_notices "$work/notices"

# .deb and .rpm (package low-mail, /usr/bin/lowmail-desktop, as Tauri's).
export VERSION="$version"
for format in deb rpm; do
	go run "github.com/goreleaser/nfpm/v2/cmd/nfpm@$NFPM_VERSION" package \
		--config packaging/linux/nfpm.yaml --packager "$format" \
		--target "$RELEASE_DIR/LowMail-$version-linux-x64.$format"
done

# AppImage: wails3 copies the WebKit helper processes in and runs linuxdeploy
# with its GTK plugin. linuxdeploy is pinned here; wails3 would otherwise
# download the "continuous" build. What wails3 finds under that name is a
# script that adds the notices to the folder wails3 made before linuxdeploy
# packs it.
appimage="$work/appimage"
mkdir -p "$appimage"
curl -fsSL -o "$appimage/linuxdeploy.AppImage" \
	"https://github.com/linuxdeploy/linuxdeploy/releases/download/$LINUXDEPLOY_TAG/linuxdeploy-x86_64.AppImage"
echo "$LINUXDEPLOY_SHA256  $appimage/linuxdeploy.AppImage" | sha256sum -c -
chmod 755 "$appimage/linuxdeploy.AppImage"
doc="$PWD/$appimage/lowmail-desktop-x86_64.AppDir/usr/share/doc/low-mail"
cat > "$appimage/linuxdeploy-x86_64.AppImage" <<EOF
#!/bin/sh
set -e
mkdir -p "$doc"
cp "$PWD/$work/notices"/* "$doc/"
exec "$PWD/$appimage/linuxdeploy.AppImage" "\$@"
EOF
# Named as Icon= in the desktop file.
cp packaging/icons/128x128@2x.png "$work/lowmail-desktop.png"
wails3 generate appimage -binary "$work/lowmail-desktop" -icon "$work/lowmail-desktop.png" \
	-desktopfile packaging/linux/LowMail.desktop -outputdir "$work" -builddir "$appimage"
mv "$work/lowmail-desktop-x86_64.AppImage" "$RELEASE_DIR/LowMail-$version-linux-x64.AppImage"
chmod 755 "$RELEASE_DIR/LowMail-$version-linux-x64.AppImage"

portable="$work/portable"
mkdir -p "$portable"
cp "$work/lowmail-desktop" "$portable/LowMail"
chmod 755 "$portable/LowMail"
cp README.md LICENSE "$work/notices"/* "$portable/"
pack "$RELEASE_DIR/LowMail-$version-linux-x64-portable.tar.gz" "$portable"

ls -l "$RELEASE_DIR"
