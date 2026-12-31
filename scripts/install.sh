#!/bin/sh
# Install the prebuilt app for the current macOS user.
set -eu
. "$(dirname -- "$0")/lib.sh"

usage() {
    cat <<'USAGE'
Usage: install.sh [--version TAG | --archive ZIP] [--yes] [--no-login]

  --version TAG  GitHub release tag to install (default: latest)
  --archive ZIP  install from a local release zip instead of downloading
  --no-login     install without a login LaunchAgent
  --yes          answer yes to the trust and start-at-login questions
USAGE
}

version= archive= login=1
while [ "$#" -gt 0 ]; do
    case "$1" in
        --version) [ "$#" -ge 2 ] && [ -n "$2" ] || die "--version requires a tag"; version=$2; shift 2 ;;
        --archive) [ "$#" -ge 2 ] && [ -n "$2" ] || die "--archive requires a zip file"; archive=$2; shift 2 ;;
        --no-login) login=0; shift ;;
        --yes) assume_yes=1; shift ;;
        -h | --help) usage; exit 0 ;;
        *) usage >&2; exit 2 ;;
    esac
done
[ -z "$archive" ] || [ -z "$version" ] || die "--archive and --version cannot be combined"

require_macos
if [ -n "$archive" ]; then
    [ -f "$archive" ] || die "archive not found: $archive"
    case "$archive" in /*) ;; *) archive="$PWD/$archive" ;; esac
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/ai-usage-bridge-install.XXXXXX")
install_tmp= agent_tmp=
cleanup() {
    unlock_installation
    rm -rf "$work"
    [ -z "$install_tmp" ] || rm -rf "$install_tmp"
    [ -z "$agent_tmp" ] || rm -rf "$agent_tmp"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

if [ -n "$archive" ]; then
    extract_release "$archive" "$work"
else
    fetch_release "$version" "$work"
fi
check_app_bundle "$fetched_app"

lock_installation
require_no_pending_update
[ ! -e "$app" ] && [ ! -L "$app" ] || die "$app already exists. Use update.sh."
if [ "$login" -eq 1 ] && ! confirm "Start AIUsageBridge now and at every login?"; then
    login=0
fi

if [ "$login" -eq 1 ]; then
    mkdir -p "$agents_dir"
    agent_tmp=$(mktemp -d "$agents_dir/.ai-usage-bridge.XXXXXX")
    plist="$agent_tmp/$label.plist"
    plutil -create xml1 "$plist" &&
        plutil -insert Label -string "$label" "$plist" &&
        plutil -insert ProgramArguments -json '[]' "$plist" &&
        plutil -insert ProgramArguments.0 -string "$app/$app_exe" "$plist" &&
        plutil -insert RunAtLoad -bool YES "$plist" &&
        plutil -insert KeepAlive -bool NO "$plist" &&
        plutil -insert LimitLoadToSessionType -string Aqua "$plist" &&
        plutil -insert ProcessType -string Interactive "$plist" &&
        plutil -lint "$plist" >/dev/null || die "could not generate the login item"
    if [ -e "$agent" ] || [ -L "$agent" ]; then
        [ ! -L "$agent" ] && cmp -s "$plist" "$agent" || die "a different login item exists at $agent"
    fi
fi

install_tmp=$(mktemp -d "$app_dir/.install.XXXXXX")
clear_quarantine "$fetched_app"
ditto "$fetched_app" "$install_tmp/$app_name" || die "could not copy the app bundle"
mv "$install_tmp/$app_name" "$app"
say "Installed $app"

if [ "$login" -eq 0 ]; then
    say "Open $app when you're ready."
    exit 0
fi
created=0
if [ ! -e "$agent" ]; then
    ln "$plist" "$agent"
    created=1
fi
if [ "$staging" -eq 1 ]; then
    say "Staging mode: registered the LaunchAgent file only."
elif job_loaded || launchctl bootstrap "$domain" "$agent"; then
    say "AIUsageBridge is set to start at login."
else
    [ "$created" -eq 0 ] || rm -f "$agent"
    say "The app is installed, but the login item could not be started. Open $app in Finder."
fi
