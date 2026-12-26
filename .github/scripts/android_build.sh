#!/usr/bin/env bash
# Builds the Android app: the Go library for each kind of processor with the
# NDK, then the APK with Gradle (packaging/android).
#
#   .github/scripts/android_build.sh release         unsigned, as released
#   .github/scripts/android_build.sh debug x86_64    signed with the debug key,
#                                                    for one kind of processor
#
# Needs the built interface (`bun install`, `bun run build`), Go, a JDK 17, the
# Android SDK in ANDROID_HOME and its NDK in ANDROID_NDK_LATEST_HOME or
# ANDROID_NDK_HOME. The APK is left in packaging/android/app/build/outputs/apk/.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."
source packaging/common.sh

variant="${1:-}"
case "$variant" in
	debug) task=assembleDebug ;;
	release) task=assembleRelease ;;
	*)
		echo "Usage: $0 debug|release [arm64-v8a|armeabi-v7a|x86_64|x86 ...]" >&2
		exit 2
		;;
esac
shift
# The ones LowMail has always been released for; x86 only when asked for.
[ $# -gt 0 ] || set -- arm64-v8a armeabi-v7a x86_64

project=packaging/android
libraries="$project/app/src/main/jniLibs"

# The Gradle that the Android plugin in packaging/android/build.gradle goes
# with, and the SHA-256 of its -bin.zip from https://gradle.org/release-checksums.
gradle_version=9.6.1
gradle_sha256=9c0f7faeeb306cb14e4279a3e084ca6b596894089a0638e68a07c945a32c9e14

if [ ! -f internal/webui/dist/index.html ]; then
	echo "internal/webui/dist is missing: run 'bun run build' first." >&2
	exit 1
fi

ndk="${ANDROID_NDK_LATEST_HOME:-${ANDROID_NDK_HOME:-}}"
case "$(uname -s)" in
	Darwin) clang="$ndk/toolchains/llvm/prebuilt/darwin-x86_64/bin" ;;
	*) clang="$ndk/toolchains/llvm/prebuilt/linux-x86_64/bin" ;;
esac
if [ ! -d "$clang" ]; then
	echo "No Android NDK: set ANDROID_NDK_HOME (looked in '$clang')." >&2
	exit 1
fi

# The oldest Android the app installs on is also what the library may use.
api="$(sed -nE 's/^[[:space:]]*minSdk = ([0-9]+)$/\1/p' "$project/app/build.gradle")"
[ -n "$api" ]

# build_library <abi>: libwails.so, the name WailsBridge.java loads.
build_library() {
	local arch target
	case "$1" in
		arm64-v8a) arch=arm64 target=aarch64-linux-android ;;
		armeabi-v7a) arch=arm target=armv7a-linux-androideabi ;;
		x86_64) arch=amd64 target=x86_64-linux-android ;;
		x86) arch=386 target=i686-linux-android ;;
		*)
			echo "Unknown kind of processor: $1" >&2
			return 1
			;;
	esac
	echo "Go library for $1"
	# sqlite3_flock: the kernels of some phones with Android 7 and 8 are older
	# than the file locks SQLite would take otherwise (Linux 3.15).
	# max-page-size: phones with 16 KB memory pages load only libraries laid
	# out for them.
	CGO_ENABLED=1 GOOS=android GOARCH="$arch" GOARM=7 CC="$clang/$target$api-clang" \
		go build -buildmode=c-shared -tags production,sqlite3_flock -trimpath -buildvcs=false \
		-ldflags="-s -w -extldflags=-Wl,-z,max-page-size=16384" \
		-o "$libraries/$1/libwails.so" .
	rm -f "$libraries/$1/libwails.h" # for C programs
}

# Runs Gradle from its own site, checked against the hash above. There is no
# wrapper in git: its jar is a program nobody would read.
gradle() {
	local folder="${GRADLE_USER_HOME:-$HOME/.gradle}/lowmail"
	local zip="$folder/gradle-$gradle_version-bin.zip"
	if [ ! -f "$folder/gradle-$gradle_version/bin/gradle" ]; then
		mkdir -p "$folder"
		curl --fail --silent --show-error --location --retry 3 --output "$zip" \
			"https://services.gradle.org/distributions/gradle-$gradle_version-bin.zip"
		if command -v sha256sum >/dev/null; then
			echo "$gradle_sha256  $zip" | sha256sum --check
		else
			echo "$gradle_sha256  $zip" | shasum -a 256 --check
		fi
		unzip -q "$zip" -d "$folder"
		rm "$zip"
	fi
	"$folder/gradle-$gradle_version/bin/gradle" "$@"
}

# Everything in jniLibs ends up in the APK, also what an earlier run left.
rm -rf "$libraries"
for abi in "$@"; do
	build_library "$abi"
done
add_notices "$project/app/src/main/assets"
gradle --project-dir "$project" --no-daemon --console=plain ":app:$task"
ls -l "$project/app/build/outputs/apk/$variant"/*.apk
