#!/bin/sh
# Replace the installed AIUsageBridge.app with a release build.
# Keeps a rollback copy. Usage: update.sh [--version TAG | --archive ZIP] [--yes]
set -eu
. "$(dirname -- "$0")/lib.sh"

usage() {
    cat <<'USAGE'
Usage: update.sh [--version TAG | --archive ZIP] [--yes]

  --version TAG  GitHub release tag to install (default: latest)
  --archive ZIP  install from a local release zip instead of downloading
  --yes          answer yes to the trust and replacement questions
USAGE
}

version= archive=
while [ "$#" -gt 0 ]; do
    case "$1" in
        --version) [ "$#" -ge 2 ] && [ -n "$2" ] || die "--version requires a tag"; version=$2; shift 2 ;;
        --archive) [ "$#" -ge 2 ] && [ -n "$2" ] || die "--archive requires a zip file"; archive=$2; shift 2 ;;
        --yes) assume_yes=1; shift ;;
        -h | --help) usage; exit 0 ;;
        *) usage >&2; exit 2 ;;
    esac
done
[ -z "$archive" ] || [ -z "$version" ] || die "--archive and --version cannot be combined"

require_macos

started=0
restore_previous() {
    if [ ! -e "$pending_update" ] && [ ! -L "$pending_update" ]; then
        return 0
    fi
    [ -d "$pending_update" ] && [ ! -L "$pending_update" ] || return 1
    previous="$pending_update/$app_name"
    if [ -d "$previous" ]; then
        say "Restoring the previous app."
        if [ -f "$pending_update/restart" ] && job_loaded; then
            launchctl bootout "$domain/$label" || return 1
        fi
        if [ -e "$app" ] || [ -L "$app" ]; then
            [ ! -e "$pending_update/rejected.app" ] || return 1
            mv "$app" "$pending_update/rejected.app" || return 1
        fi
        mv "$previous" "$app" || return 1
    fi
    [ -d "$app" ] || return 1
    if [ "$staging" -eq 0 ] && [ -f "$pending_update/restart" ] && ! job_loaded; then
        launchctl bootstrap "$domain" "$agent" || return 1
    fi
    rm -rf "$pending_update"
}

cleanup() {
    status=$?
    if [ "$started" -eq 1 ] && ! restore_previous; then
        printf 'error: recovery is pending in %s; rerun update.sh\n' "$pending_update" >&2
        status=1
    fi
    unlock_installation
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

lock_installation
restore_previous || die "could not recover the interrupted update in $pending_update"
check_app_bundle "$app"
if [ -n "$archive" ]; then
    [ -f "$archive" ] || die "archive not found: $archive"
    case "$archive" in /*) ;; *) archive="$PWD/$archive" ;; esac
fi
mkdir "$pending_update"
started=1
work="$pending_update/work"

if [ -n "$archive" ]; then
    extract_release "$archive" "$work"
else
    fetch_release "$version" "$work"
fi
check_app_bundle "$fetched_app"

# macOS can refuse to change a quarantined app in place, so replace it instead.
if ! quarantined "$app" && diff -qr "$fetched_app" "$app" >/dev/null; then
    say "The installed app already equals this build. Nothing to do."
    exit 0
fi

was_loaded=0
job_loaded && was_loaded=1
if [ "$was_loaded" -eq 1 ] && [ ! -e "$agent" ]; then
    die "the LaunchAgent is loaded but $agent is missing; nothing changed"
fi
say "Will replace $app and keep the previous version."
ask "Continue?" || die "cancelled"
clear_quarantine "$fetched_app"

backup="$app_dir/.AIUsageBridge.rollback.$(date +%Y%m%d%H%M%S).$$"
[ ! -e "$backup" ] && [ ! -L "$backup" ] || die "rollback directory already exists: $backup"
if [ "$was_loaded" -eq 1 ]; then
    : > "$pending_update/restart"
    launchctl bootout "$domain/$label" || die "could not stop the running app"
fi

was_quarantined=0
quarantined "$app" && was_quarantined=1
mv "$app" "$pending_update/$app_name" || die "could not save the previous app"
mv "$fetched_app" "$app" || die "could not install the new app"
if [ "$was_loaded" -eq 1 ]; then
    launchctl bootstrap "$domain" "$agent" || die "could not restart AIUsageBridge"
    wait_job_running || die "the new app did not start within 10 seconds"
fi
rm -rf "$work"
# Finalize by renaming the whole transaction, so recovery never confuses a
# completed update's backup with an interrupted one.
mv "$pending_update" "$backup"
rm -f "$backup/restart" || true
say "Updated $app. Previous app kept at $backup/$app_name."
[ "$was_loaded" -eq 1 ] || say "If AIUsageBridge is running, quit it and open it again."
[ "$was_quarantined" -eq 0 ] ||
    say "macOS can keep blocking this location until you close its warning about the old copy."
