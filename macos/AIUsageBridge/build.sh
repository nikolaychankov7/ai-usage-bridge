#!/bin/sh
# Build a universal (arm64 + x86_64) AIUsageBridge.app with the Go quota helper
# embedded. Usage: build.sh OUT_APP [VERSION]
# OUT_APP must not exist. The bundle is signed ad hoc for local use.
set -eu
[ "$#" -ge 1 ] && [ "$#" -le 2 ] || { echo "usage: $0 OUT_APP [VERSION]" >&2; exit 2; }
out=$1
version=${2:-}
if [ -n "$version" ] && ! printf '%s\n' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$'; then
    echo "error: app version must be MAJOR.MINOR.PATCH" >&2
    exit 2
fi
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)
repo_root=$(CDPATH= cd -- "$here/../.." && pwd -P)
[ ! -e "$out" ] && [ ! -L "$out" ] || { echo "error: $out already exists" >&2; exit 1; }
for tool in swiftc lipo codesign plutil; do
    command -v "$tool" >/dev/null 2>&1 || { echo "error: $tool is missing (xcode-select --install)" >&2; exit 1; }
done
command -v go >/dev/null 2>&1 || { echo "error: Go is missing (https://go.dev/dl/)" >&2; exit 1; }

stage=$(mktemp -d "${TMPDIR:-/tmp}/ai-usage-bridge-quota-app.XXXXXX")
trap 'rm -rf "$stage"' EXIT
app="$stage/AIUsageBridge.app"
built="$stage/built"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Helpers" "$built"
cp "$here/Info.plist" "$app/Contents/Info.plist"
if [ -n "$version" ]; then
    plutil -replace CFBundleShortVersionString -string "$version" "$app/Contents/Info.plist"
fi

for arch in arm64 x86_64; do
    case "$arch" in
        arm64) goarch=arm64 ;;
        x86_64) goarch=amd64 ;;
    esac
    (
        cd "$repo_root"
        CGO_ENABLED=0 GOOS=darwin GOARCH="$goarch" GOAMD64=v1 \
            GOFLAGS= GOWORK=off go build -mod=readonly -trimpath -buildvcs=false \
            -o "$built/helper-$arch" ./cmd/ai-usage-bridge-helper
    )
    swiftc -O -parse-as-library -target "$arch-apple-macos13.0" \
        "$here/Sources/QuotaModel.swift" "$here/Sources/QuotaApp.swift" \
        -o "$built/app-$arch"
done

lipo -create "$built/helper-arm64" "$built/helper-x86_64" \
    -output "$app/Contents/Helpers/ai-usage-bridge-helper"
lipo -create "$built/app-arm64" "$built/app-x86_64" \
    -output "$app/Contents/MacOS/AIUsageBridge"
chmod 0755 "$app/Contents/Helpers/ai-usage-bridge-helper" "$app/Contents/MacOS/AIUsageBridge"
codesign --force --sign - "$app/Contents/Helpers/ai-usage-bridge-helper" >/dev/null 2>&1
codesign --force --sign - "$app" >/dev/null 2>&1
codesign --verify --strict --all-architectures "$app"
codesign --verify --strict --all-architectures "$app/Contents/Helpers/ai-usage-bridge-helper"
plutil -lint "$app/Contents/Info.plist" >/dev/null
mkdir -p "$(dirname "$out")"
mv "$app" "$out"
