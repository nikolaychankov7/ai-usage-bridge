#!/bin/sh
# Run the expiry and display rules in Checks/main.swift. Needs only swiftc.
set -eu
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)
stage=$(mktemp -d "${TMPDIR:-/tmp}/ai-usage-bridge-quota-check.XXXXXX")
trap 'rm -rf "$stage"' EXIT
swiftc -target "$(uname -m)-apple-macos13.0" \
    "$here/Sources/QuotaModel.swift" "$here/Checks/main.swift" -o "$stage/check"
"$stage/check"
