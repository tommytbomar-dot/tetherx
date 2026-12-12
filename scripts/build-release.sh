#!/bin/sh
# Build a TetherX release: the Linux daemon binary (version + build time stamped with -ldflags)
# and the Android APK. Outputs go to dist/. Builds only; installs nothing.
#
#   sh scripts/build-release.sh              # daemon + APK
#   sh scripts/build-release.sh --no-apk     # daemon only
#   TAGS=aoa sh scripts/build-release.sh     # USB AOA support (needs libusb-1.0-0-dev, cgo)
#   VERSION=1.3.0 sh scripts/build-release.sh   # override internal/version.Version
#
# Install afterwards with: sudo dist/tetherx setup-linux --bin dist/tetherx
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
APK=1
for arg in "$@"; do
    case "$arg" in
        --no-apk) APK=0 ;;
        -h|--help) sed -n '2,10p' "$0"; exit 0 ;;
        *) echo "Unknown option: $arg" >&2; exit 2 ;;
    esac
done

[ -x "$HOME/.local/go/bin/go" ] && PATH="$HOME/.local/go/bin:$PATH"
PKG=github.com/tetherx/tetherx/internal/version
BUILD_TIME=$(date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS="-s -w -X $PKG.BuildTime=$BUILD_TIME"
if [ -n "${VERSION:-}" ]; then
    LDFLAGS="$LDFLAGS -X $PKG.Version=$VERSION"
fi
TAGS="${TAGS:-}"
if [ -z "$TAGS" ]; then
    export CGO_ENABLED="${CGO_ENABLED:-0}"
fi

mkdir -p dist
echo "==> daemon (tags='$TAGS')"
go build -trimpath -tags "$TAGS" -ldflags "$LDFLAGS" -o dist/tetherx ./cmd/tetherx
./dist/tetherx version

if [ "$APK" = 1 ]; then
    echo "==> Android APK"
    export JAVA_HOME="${JAVA_HOME:-/usr/lib/jvm/java-17-openjdk-amd64}"
    (cd android && ./gradlew --offline assembleRelease)
    for f in android/app/build/outputs/apk/release/*.apk; do
        [ -f "$f" ] && cp "$f" dist/ && echo "    $f -> dist/"
    done
fi
echo "Done: $(ls dist | tr '\n' ' ')"
