#!/bin/sh
# Read-only local view of the AIUsageBridge installation.
set -u
. "$(dirname -- "$0")/lib.sh"

require_macos
say "Host: $(sw_vers -productVersion), $(uname -m)"
if [ -d "$app" ]; then
    version=$(plutil -extract CFBundleShortVersionString raw -o - "$app/Contents/Info.plist" 2>/dev/null || printf 'unknown')
    say "App: $app (version $version)"
    for file in "$app_exe" "$app_helper"; do
        if [ -x "$app/$file" ]; then
            note "$(basename "$file"): present (sha256 $(shasum -a 256 < "$app/$file" | cut -c1-12)…)"
        else
            note "$(basename "$file"): missing"
        fi
    done
else
    say "App: not installed ($app)"
fi

if [ -e "$agent" ]; then say "LaunchAgent: registered ($agent)"; else say "LaunchAgent: not registered"; fi
if [ "$staging" -eq 1 ]; then
    say "App job: not checked (staging mode)"
elif info=$(launchctl print "$domain/$label" 2>&1); then
    say "App job: loaded"
    printf '%s\n' "$info" | grep -m2 -E '^[[:space:]]*(state|pid) =' | sed 's/^[[:space:]]*/  /'
else
    say "App job: not loaded"
fi

snapshot="$state_dir/quota-snapshot.json"
if [ -f "$snapshot" ]; then
    say "Last quota snapshot: $(( $(date +%s) - $(stat -f %m "$snapshot") )) s ago ($snapshot)"
else
    say "Last quota snapshot: absent ($snapshot)"
fi
say "CLIs on PATH (no credentials read):"
for cli in codex claude agy; do
    if command -v "$cli" >/dev/null 2>&1; then note "$cli: found"; else note "$cli: not found"; fi
done
