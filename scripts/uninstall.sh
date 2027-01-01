#!/bin/sh
# Stop and remove AIUsageBridge.app and its login LaunchAgent. Local state and
# rollback copies are preserved. Usage: scripts/uninstall.sh [--yes]
set -eu
. "$(dirname -- "$0")/lib.sh"

usage() {
    printf 'Usage: uninstall.sh [--yes]\n'
}

while [ "$#" -gt 0 ]; do
    case "$1" in
        --yes) assume_yes=1; shift ;;
        -h | --help) usage; exit 0 ;;
        *) usage >&2; exit 2 ;;
    esac
done

require_macos
[ -e "$agent" ] || [ -d "$app" ] || [ -e "$pending_update" ] || die "AIUsageBridge is not installed in $app"
trap unlock_installation EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
lock_installation
require_no_pending_update
[ -e "$agent" ] || [ -d "$app" ] || die "AIUsageBridge is not installed in $app"
say "This will stop and delete:"
[ ! -e "$agent" ] || note "$agent"
[ ! -d "$app" ] || note "$app"
ask "Uninstall AIUsageBridge?" || die "cancelled"

if job_loaded; then
    launchctl bootout "$domain/$label" || die "could not stop the app; nothing removed"
fi
if [ "$staging" -eq 0 ] && launchctl print "$domain/$label" >/dev/null 2>&1; then
    die "the app job is still loaded; nothing removed"
fi
[ ! -e "$agent" ] || rm "$agent"
[ ! -d "$app" ] || rm -rf "$app"
say "Removed. Kept state in $state_dir and any rollback copies."
