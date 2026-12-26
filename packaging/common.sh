# Shared by the packaging scripts. Source it from the repository root.
#
# Release files go to build/release/ (git-ignored) under the names the
# releases have always used; intermediate files stay in build/<platform>/.

RELEASE_DIR=build/release

# The Wails version in go.mod, so the wails3 tool matches the library.
wails_version() {
	go list -m -f '{{.Version}}' github.com/wailsapp/wails/v3
}

wails3() {
	local tags=""
	# On Linux the CLI links WebKitGTK through cgo; gtk3 picks WebKitGTK 4.1.
	if [ "$(uname -s)" = Linux ]; then
		tags=gtk3
	fi
	go run -tags "$tags" "github.com/wailsapp/wails/v3/cmd/wails3@$(wails_version)" "$@"
}

# json_version <file>: the first "version" in a JSON file.
json_version() {
	sed -nE '1,/"version"/s/.*"version":[[:space:]]*"([^"]+)".*/\1/p' "$1"
}

# VERSION from the environment (the release passes the checked tag version,
# CI a test version), otherwise package.json.
app_version() {
	local version="${VERSION:-}"
	if [ -z "$version" ]; then
		version="$(json_version package.json)"
	fi
	if ! [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
		echo "Version '$version' is not X.Y.Z." >&2
		return 1
	fi
	printf '%s\n' "$version"
}

# The programs embed the built interface and take their version from it
# (internal/webui), so it has to be built first, from this package.json.
require_interface() {
	local dist=internal/webui/dist
	if [ ! -f "$dist/index.html" ]; then
		echo "$dist/index.html is missing: run 'bun run build' first." >&2
		return 1
	fi
	if [ "$(json_version "$dist/version.json")" != "$(json_version package.json)" ]; then
		echo "$dist/version.json is not of package.json's version: run 'bun run build' again." >&2
		return 1
	fi
}

# add_notices <folder>: the notices and licences of the work of others that is
# in LowMail. Every package carries both files. Needs node_modules.
add_notices() {
	mkdir -p "$1"
	cp THIRD_PARTY_NOTICES.md "$1/"
	go run ./tools/licenses > "$1/THIRD_PARTY_LICENSES.txt"
}

# pack <file.tar.gz> <folder>: the files of a folder, as root's. An administrator
# who unpacks them as root would otherwise give the program to whoever has the
# build machine's user number.
pack() {
	tar --owner=0 --group=0 --numeric-owner -czf "$1" -C "$2" .
}

# Linker flags of the desktop app: no symbols, plus the app registrations for
# "Sign in with Google / Microsoft" when the environment names them (they can
# also be given when the app starts; none is in the source).
app_ldflags() {
	local flags="-s -w" package=github.com/LowBloat/LowMail/internal/desktop pair value
	for pair in \
		builtGoogleClientID=LOWMAIL_GOOGLE_CLIENT_ID \
		builtGoogleClientSecret=LOWMAIL_GOOGLE_CLIENT_SECRET \
		builtMicrosoftClientID=LOWMAIL_MICROSOFT_CLIENT_ID \
		builtMicrosoftTenant=LOWMAIL_MICROSOFT_TENANT; do
		value="${pair#*=}"
		value="${!value:-}"
		if [ -n "$value" ]; then
			flags="$flags -X $package.${pair%%=*}=$value"
		fi
	done
	printf '%s\n' "$flags"
}

# Replaces @VERSION@ in a template.
render() {
	sed "s/@VERSION@/$2/g" "$1" > "$3"
}

# <file>.sha256 next to every release file, in sha256sum's format.
write_checksums() {
	local dir="$1" file hash
	for file in "$dir"/*; do
		case "$file" in *.sig | *.sha256) continue ;; esac
		[ -f "$file" ] || continue
		if command -v sha256sum >/dev/null 2>&1; then
			hash="$(sha256sum "$file" | cut -d ' ' -f 1)"
		else
			hash="$(shasum -a 256 "$file" | cut -d ' ' -f 1)"
		fi
		printf '%s  %s\n' "$hash" "$(basename "$file")" > "$file.sha256"
	done
}
