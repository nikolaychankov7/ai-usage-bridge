#!/bin/sh
# Shared helpers for installation and maintenance.
# Sourced, not executed. POSIX sh, no build tools required.

label=io.ai-usage-bridge.quota-menubar
app_name=AIUsageBridge.app
user_app_dir="$HOME/Applications"
real_agents="$HOME/Library/LaunchAgents"
user_agent_exe=$(plutil -extract ProgramArguments.0 raw -o - "$real_agents/$label.plist" 2>/dev/null) || user_agent_exe=
# Follow the login item, then keep an existing per-user installation in place.
if [ "$user_agent_exe" = "/Applications/$app_name/Contents/MacOS/AIUsageBridge" ]; then
    real_app_dir=/Applications
elif [ "$user_agent_exe" = "$user_app_dir/$app_name/Contents/MacOS/AIUsageBridge" ] || [ -d "$user_app_dir/$app_name" ] || [ -d "$user_app_dir/.AIUsageBridge.update" ] || [ ! -w /Applications ]; then
    real_app_dir=$user_app_dir
else
    real_app_dir=/Applications
fi
state_dir="$HOME/Library/Application Support/AIUsageBridge"
release_repo=nikolaychankov7/ai-usage-bridge
release_asset=AIUsageBridge-macos-universal.zip

# Staging overrides must be set together and must not point at the real
# installation. They disable every launchctl call.
app_dir=${AI_USAGE_BRIDGE_APP_DIR:-"$real_app_dir"}
agents_dir=${AI_USAGE_BRIDGE_LAUNCH_AGENTS_DIR:-"$real_agents"}
staging=0
if [ -n "${AI_USAGE_BRIDGE_APP_DIR:-}" ] || [ -n "${AI_USAGE_BRIDGE_LAUNCH_AGENTS_DIR:-}" ]; then
    staging=1
    [ -n "${AI_USAGE_BRIDGE_APP_DIR:-}" ] && [ -n "${AI_USAGE_BRIDGE_LAUNCH_AGENTS_DIR:-}" ] ||
        { echo "error: staging needs both AI_USAGE_BRIDGE_APP_DIR and AI_USAGE_BRIDGE_LAUNCH_AGENTS_DIR" >&2; exit 1; }
    case "$app_dir" in /*) ;; *) echo "error: staging app directory must be absolute" >&2; exit 1 ;; esac
    case "$agents_dir" in /*) ;; *) echo "error: staging LaunchAgents directory must be absolute" >&2; exit 1 ;; esac
fi

canon() {
    c_rest= c_path=${1%/}
    [ -n "$c_path" ] || c_path=/
    case "$c_path/" in */../*|*/./*) return 1 ;; esac
    while [ ! -e "$c_path" ]; do
        [ ! -L "$c_path" ] || return 1
        c_rest="/$(basename "$c_path")$c_rest"
        c_path=$(dirname "$c_path")
    done
    c_base=$(CDPATH= cd -- "$c_path" && pwd -P) || return 1
    case "$c_rest" in
        '') printf '%s\n' "$c_base" ;;
        *) printf '%s%s\n' "${c_base%/}" "$c_rest" ;;
    esac
}

if [ "$staging" -eq 1 ]; then
    c_app=$(canon "$app_dir") || { echo "error: invalid staging app directory" >&2; exit 1; }
    c_agents=$(canon "$agents_dir") || { echo "error: invalid staging LaunchAgents directory" >&2; exit 1; }
    c_user_app=$(canon "$user_app_dir") || exit 1
    c_real_agents=$(canon "$real_agents") || exit 1
    [ "$c_app" != "$c_user_app" ] && [ "$c_app" != /Applications ] || { echo "error: staging app directory is the real installation" >&2; exit 1; }
    [ "$c_agents" != "$c_real_agents" ] || { echo "error: staging LaunchAgents directory is the real one" >&2; exit 1; }
    [ "$c_app" != "$c_agents" ] || { echo "error: staging directories must differ" >&2; exit 1; }
    app_dir=$c_app agents_dir=$c_agents
fi

app="$app_dir/$app_name"
pending_update="$app_dir/.AIUsageBridge.update"
agent="$agents_dir/$label.plist"
app_exe="Contents/MacOS/AIUsageBridge"
app_helper="Contents/Helpers/ai-usage-bridge-helper"
domain="gui/$(id -u)"

say() { printf '%s\n' "$*"; }
note() { printf '  %s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

assume_yes=0
confirm() {
    [ "$assume_yes" -eq 1 ] && return 0
    reply=$({ printf '%s [y/N] ' "$1" >&3; IFS= read -r answer <&3 || answer=; printf '%s' "$answer"; } 2>/dev/null 3<>/dev/tty) ||
        return 2
    case "$reply" in y | Y | yes | YES) return 0 ;; *) return 1 ;; esac
}

ask() {
    confirm "$1" || {
        [ "$?" -ne 2 ] || die "confirmation needed but no terminal; rerun with --yes"
        return 1
    }
}

require_macos() {
    [ "$(uname -s)" = Darwin ] || die "AIUsageBridge runs only on macOS"
}

installation_lock=
lock_installation() {
    umask 077
    mkdir -p "$app_dir"
    lock_path="$app_dir/.ai-usage-bridge.lock"
    # macOS 13's lockf requires a command, so it can't hold a lock inside
    # an installer running from stdin.
    /usr/bin/shlock -f "$lock_path" -p "$$" || die "cannot lock the installation; another change may be in progress"
    installation_lock=$lock_path
}

unlock_installation() {
    [ -z "$installation_lock" ] || rm -f "$installation_lock"
}

require_no_pending_update() {
    [ ! -e "$pending_update" ] && [ ! -L "$pending_update" ] ||
        die "an interrupted update needs recovery; run update.sh first"
}

check_app_bundle() {
    [ -d "$1" ] && [ ! -L "$1" ] && [ -x "$1/$app_exe" ] && [ -x "$1/$app_helper" ] ||
        die "incomplete app bundle: $1"
    [ "$(plutil -extract CFBundleIdentifier raw -o - "$1/Contents/Info.plist")" = "$label" ] ||
        die "unexpected app bundle identifier"
    codesign --verify --strict --all-architectures "$1/$app_helper" >/dev/null 2>&1 ||
        die "app helper signature is not valid"
    codesign --verify --strict --all-architectures "$1" >/dev/null 2>&1 ||
        die "app signature is not valid"
}

quarantined() { /usr/bin/xattr -p com.apple.quarantine "$1" >/dev/null 2>&1; }

# macOS suspends an unapproved quarantined bundle, and its helper, before main.
clear_quarantine() {
    quarantined "$1" || return 0
    say "This app was downloaded from the internet and isn't notarized by Apple."
    say "macOS won't run it or its quota helper until you trust it."
    ask "Trust this copy and clear its download quarantine?" || die "cancelled; the app was not trusted"
    /usr/bin/xattr -dr com.apple.quarantine "$1" || die "could not clear the download quarantine"
}

# A private repository needs the signed-in GitHub CLI. Check the file too:
# macOS 27's curl exits 0 on an HTTP error when --retry is set.
download_asset() {
    { curl -fsSL --retry 3 "$r_releases/download/$r_version/$1" -o "$2" 2>/dev/null && [ -s "$2" ]; } ||
        gh release download "$r_version" -R "$release_repo" -p "$1" -O "$2" --clobber </dev/null 2>/dev/null ||
        die "could not download $1; for a private release, sign in with gh auth login"
}

# Fetch a specific release so the archive and checksum can't come from
# different tags if "latest" changes during installation.
fetch_release() {
    r_version=$1 r_out=$2
    r_releases="https://github.com/$release_repo/releases"
    if [ -z "$r_version" ]; then
        r_latest=$(curl -fsSLI --retry 3 -o /dev/null -w '%{url_effective}' "$r_releases/latest" 2>/dev/null) || r_latest=
        # A private repository has no public latest tag.
        case "$r_latest" in
            "$r_releases/tag/"*) r_version=${r_latest#"$r_releases/tag/"} ;;
            *) r_version=$(gh release view -R "$release_repo" --json tagName -q .tagName </dev/null 2>/dev/null) ||
                die "no accessible release; sign in with gh auth login, or use --archive" ;;
        esac
    fi
    case "$r_version" in v[0-9]*) ;; *) die "expected a release tag starting with v and a digit" ;; esac
    case "$r_version" in *[!A-Za-z0-9._-]*) die "invalid release tag" ;; esac
    mkdir -p "$r_out" || die "cannot create $r_out"
    r_zip="$r_out/$release_asset"
    say "Downloading AIUsageBridge from GitHub Releases…"
    download_asset "$release_asset" "$r_zip"
    download_asset "$release_asset.sha256" "$r_zip.sha256"
    read -r r_expected r_name < "$r_zip.sha256" || die "invalid checksum file"
    r_actual=$(shasum -a 256 < "$r_zip")
    [ "$r_name" = "$release_asset" ] && [ "$r_expected" = "${r_actual%% *}" ] || die "checksum verification failed"
    extract_release "$r_zip" "$r_out"
}

extract_release() {
    mkdir -p "$2/extract"
    ditto -x -k "$1" "$2/extract" || die "could not extract the release archive"
    fetched_app="$2/extract/$app_name"
}

job_loaded() { [ "$staging" -eq 0 ] && launchctl print "$domain/$label" >/dev/null 2>&1; }
job_running() { launchctl print "$domain/$label" 2>/dev/null | grep -q 'state = running'; }

wait_job_running() {
    w_i=0
    until job_running || [ "$w_i" -ge 10 ]; do sleep 1; w_i=$((w_i + 1)); done
    job_running
}
