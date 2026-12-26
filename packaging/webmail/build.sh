#!/usr/bin/env bash
# Builds the webmail server (the Roundcube replacement) as single binaries:
#   build/release/LowMail-<v>-webmail-linux-x64.tar.gz
#   build/release/LowMail-<v>-webmail-linux-arm64.tar.gz
# each with lowmail, README, licences and the guide for replacing Roundcube.
# Static, without cgo, so one Linux machine builds both.
# Needs the interface (bun install, bun run build) and Go.
set -euo pipefail
cd "$(dirname "$0")/../.."
source packaging/common.sh

version="$(app_version)"
require_interface
work=build/webmail
rm -rf "$work"
mkdir -p "$RELEASE_DIR"
add_notices "$work/notices"

for target in amd64:x64 arm64:arm64; do
	folder="$work/${target#*:}"
	mkdir -p "$folder"
	CGO_ENABLED=0 GOOS=linux GOARCH="${target%:*}" go build -trimpath \
		-ldflags "-s -w" -o "$folder/lowmail" ./cmd/lowmail
	chmod 755 "$folder/lowmail"
	cp README.md LICENSE docs/roundcube.pt-BR.md "$work/notices"/* "$folder/"
	pack "$RELEASE_DIR/LowMail-$version-webmail-linux-${target#*:}.tar.gz" "$folder"
done

ls -l "$RELEASE_DIR"
