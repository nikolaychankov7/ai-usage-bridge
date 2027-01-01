# Menu bar app

AIUsageBridge.app is a macOS 13+ `MenuBarExtra` app that shows remaining quota
for Codex, Claude, and Antigravity.

```
GPT 98% · 3% | CL 14% · 37% | AG 55% · 19%
```

Each provider pair is the five-hour window first, then the weekly window.
Only connected providers appear; one is hidden when its CLI is missing, signed
out, or has no quota command. A failed read stays visible. An API key or cloud
account shows **Pay per use · no limits** in the popover and stays out of the
label. With nothing to show, the label is `AI —`. When no provider is connected,
the popover distinguishes an unavailable CLI, a missing sign-in, and a CLI or
account that does not report quota. Connected providers have cards with a bar,
percentage, reset time, countdown, and last observation time. **Refresh** asks
the helper to attempt an early Claude read; **Quit** exits the app.

## Data flow

The app embeds `Contents/Helpers/ai-usage-bridge-helper`. On launch it runs the
helper asynchronously, decodes stdout as a quota snapshot, and repeats every 60
seconds. The helper itself reads the installed CLIs; the app makes no network or
provider request. It does not read any configuration file.

The helper also saves its latest snapshot to
`~/Library/Application Support/AIUsageBridge/quota-snapshot.json`; the app does
not depend on that file being present. `--snapshot PATH` runs the app against a
snapshot file instead of the helper, for synthetic checks.

## What is shown as current

The app re-evaluates every window against its own clock:

- A window is current only before the earlier of its `fresh_until` and
  `reset_at`. After that its last reading is shown in gray with "Last checked
  HH:mm · N ago"; it is never colored green, orange, or red. A dash appears only
  when no reading exists.
- The two slots are told apart by duration (up to 6 hours is 5-hour, at least
  6 days is weekly), then by window ID (`primary`/`five_hour` and
  `secondary`/`weekly`).
- A failed provider shows an unavailable note from its fixed reason code. A Claude reader note is shown when it is not `ok`.
- The popover warns when a snapshot is missing, cannot be decoded, has an
  unsupported version, is dated in the future, or is older than 5 minutes.

## Colors

Healthy Codex is green, healthy Claude is muted orange, healthy Antigravity is
blue, remaining quota below 20% is red, and stale or unavailable values are gray.
The menu bar label is drawn into one image because the menu bar draws a text
label in a single color. Colors adapt to light and dark appearances.

## Install and build

After a release is published, GitHub Releases contains a universal
(`arm64` + `x86_64`) app bundle as `AIUsageBridge-macos-universal.zip`,
its `.sha256` checksum, and standalone `install.sh` and `update.sh` scripts.
Installing doesn't require Go, Xcode or a source checkout:

```sh
curl -fsSL https://github.com/nikolaychankov7/ai-usage-bridge/releases/latest/download/install.sh | sh
# If you downloaded the archive in a browser:
sh install.sh --archive AIUsageBridge-macos-universal.zip
```

`install.sh` verifies the checksum for its own downloads, checks both
architectures' executable signatures, copies the bundle to
`/Applications/AIUsageBridge.app` and offers to register the per-user
LaunchAgent `~/Library/LaunchAgents/io.ai-usage-bridge.quota-menubar.plist`,
which starts the app at login. The job uses `Aqua` and `Interactive` session
settings and does not restart the app after Quit. Release builds are ad-hoc
signed and not notarized. A ZIP downloaded in a browser is quarantined, and
macOS suspends the app and its helper until they are approved; `install.sh` and
`update.sh` ask before clearing that quarantine (`--yes` accepts). For a manually
downloaded archive, you can verify its checksum yourself with
`shasum -a 256 -c AIUsageBridge-macos-universal.zip.sha256` from the download
directory.

An existing installation in `~/Applications` stays there, and that folder is also
used when `/Applications` isn't writable.

From a source checkout, `scripts/status.sh` is read-only. `update.sh`
replaces the app from a release (`--version TAG` or `--archive ZIP` are optional)
and keeps a rollback copy. If the machine or update process stops mid-update,
rerunning `update.sh` restores the previous app before trying the update again.
Quit and reopen a manually started copy after updating. If the old copy was
blocked by macOS, close its warning; macOS can keep blocking that location.

Maintainers package a release with `scripts/package-release.sh dist`; the
GitHub Actions workflow builds and tests pull requests, and publishes the assets
when a `v*` tag is pushed. Building locally needs the macOS command line tools
(`swiftc`, `lipo`, `codesign`) plus Go 1.26+:

```sh
macos/AIUsageBridge/build.sh /tmp/AIUsageBridge.app
macos/AIUsageBridge/check.sh
```

### Uninstall

Quit AIUsageBridge and open the [GitHub Releases page](https://github.com/nikolaychankov7/ai-usage-bridge/releases).

- If your release lists `uninstall.sh` under **Assets**, download it and run
  `sh uninstall.sh` from the download folder.
- Otherwise, download **Source code (zip)** from that release and unzip it. In
  Terminal, go to the extracted folder and run `sh scripts/uninstall.sh`.

The script removes the app and its LaunchAgent after confirmation and keeps
saved quota readings and rollback copies.

## Limitations

- Values are only as fresh as the last successful provider read and an awake
  Mac. After sleep or after a failed read, last values stay gray with their last
  checked time.
- The app is not sandboxed. It invokes its embedded helper without shell
  expansion, bounds helper output to 64 KiB, and refuses a helper that does not
  exit successfully.
- Antigravity third-party windows stay in the JSON snapshot but are not shown as
  extra rows; the app shows the same two rows for all three providers.
- macOS may show a background-item notice when the login LaunchAgent is added.
