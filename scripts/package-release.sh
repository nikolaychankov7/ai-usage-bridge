#!/bin/sh
# Build the universal app bundle and package the release assets into OUT_DIR.
# Usage: scripts/package-release.sh OUT_DIR [TAG]
set -eu
[ "$#" -ge 1 ] && [ "$#" -le 2 ] || { echo "usage: $0 OUT_DIR [TAG]" >&2; exit 2; }
out=$1
tag=${2:-}
version=
if [ -n "$tag" ]; then
    if ! printf '%s\n' "$tag" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9]+([.-][A-Za-z0-9]+)*)?$'; then
        echo "error: expected vMAJOR.MINOR.PATCH (optional prerelease suffix)" >&2
        exit 2
    fi
    version=${tag#v}
    version=${version%%-*}
fi
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)
repo_root=$(CDPATH= cd -- "$here/.." && pwd -P)
stage=$(mktemp -d "${TMPDIR:-/tmp}/ai-usage-bridge-release.XXXXXX")
trap 'rm -rf "$stage"' EXIT

"$repo_root/macos/AIUsageBridge/build.sh" "$stage/AIUsageBridge.app" "$version"
archive=AIUsageBridge-macos-universal.zip
ditto -c -k --sequesterRsrc --keepParent "$stage/AIUsageBridge.app" "$stage/$archive"
(
    cd "$stage"
    shasum -a 256 "$archive" > "$archive.sha256"
)
# Inline the shared functions so the release scripts are self-contained. Wrap
# them in a function so a piped download that is cut off runs nothing.
for script in install.sh update.sh uninstall.sh; do
    {
        printf '#!/bin/sh\nmain() {\n'
        sed -e '/^\. .*\/lib\.sh"$/r '"$here/lib.sh" -e '/^\. .*\/lib\.sh"$/d' \
            "$here/$script"
        printf '}\nmain "$@"\n'
    } > "$stage/$script"
    chmod 0755 "$stage/$script"
    sh -n "$stage/$script"
    sh "$stage/$script" --help >/dev/null
done
mkdir -p "$out"
mv -f "$stage/$archive" "$stage/$archive.sha256" "$stage/install.sh" "$stage/update.sh" "$stage/uninstall.sh" "$out/"
printf 'Packaged %s\n' "$out/$archive"
