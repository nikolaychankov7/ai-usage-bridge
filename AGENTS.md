# AGENTS.md

Engineering notes for contributors and coding agents. User-facing documentation
is in [README.md](README.md) and `docs/`.

## Repository layout

| Path | Purpose |
| -- | -- |
| `cmd/ai-usage-bridge-helper/` | Go helper entry point, provider detection, snapshot assembly |
| `internal/quota/` | Normalized quota contract, validation, freshness/status rules |
| `internal/codexquota/` | Codex app-server adapter and window parsing |
| `internal/codexrpc/` | Minimal JSON-RPC stdio client for the Codex app-server |
| `internal/claudeusage/` | Claude `/usage` reader with a local request guard |
| `internal/agyquota/` | Antigravity `agy usage --json` parser |
| `internal/childpath/` | PATH for the provider CLIs, with an npm install's own node |
| `internal/privatefs/` | Strict private state directory and file access |
| `macos/AIUsageBridge/` | SwiftUI `MenuBarExtra` app, build/check scripts, `Info.plist` |
| `scripts/` | Install, update, status, uninstall, and release packaging |
| `docs/` | Contract and provider documentation, `preview.svg` |

## Data flow

```
AIUsageBridge.app --every 60 s--> ai-usage-bridge-helper
                                      |
                +---------------------+---------------------+
                v                     v                     v
        codex app-server       claude /usage         agy usage --json
                |                     |                     |
                +-------------> normalized snapshot JSON <---+
```

- The app spawns `Contents/Helpers/ai-usage-bridge-helper` with no shell, caps
  stdout at 64 KiB and bounds the read and exit wait by the same deadline.
- The helper prints one snapshot to stdout and atomically saves the same
  snapshot to `~/Library/Application Support/AIUsageBridge/quota-snapshot.json`
  (mode `0600`).
- `--refresh-claude` queues an early read for the active Claude profile even
  when the reader lock is held. It respects the minimum interval and failure
  backoff, except that a reader without a subscription sign-in can retry after the minimum interval. Claude's fallback readings come from its profile state, never from
  the shared snapshot.
- `--snapshot PATH` runs the app against a local snapshot instead of the helper
  for synthetic checks.
- Per-provider CLI overrides for tests: `AI_USAGE_BRIDGE_CODEX`,
  `AI_USAGE_BRIDGE_CLAUDE`, `AI_USAGE_BRIDGE_AGY`. `AI_USAGE_BRIDGE_STATE_DIR`
  overrides the state directory.

## Contract rules

- Three providers only: `Codex`, `Claude Code`, `Antigravity`.
- Sources: `codex_app_server`, `claude_usage_report`, `agy_usage`.
- Readings are bounded to `[0, 100]`, use fixed reason codes, and contain no raw
  CLI output or account identity.
- A window expires at the earlier of `observed_at + max_age` and its reset time.
  Expired windows become `stale` and lose percentages; a passed reset never
  implies replenishment.
- Estimated readings (Claude) stay `unknown` as current usable quota but may be
  displayed as fresh percentages with their age.
- The app re-evaluates freshness against its own clock; stale values are gray,
  never colored.
- See `docs/quota.md` for the full contract.

## Security and privacy constraints

- Never access provider tokens directly. Don't log or persist account IDs,
  emails, plan names, prompts, or raw CLI payloads.
- Keep protocol output on stdout and diagnostics sanitized on stderr.
- Treat repository and agent output as untrusted.
- Keep credentials, host secrets, personal paths, and internal workflow notes
  out of the repository, fixtures, history, and release artifacts.
- State directory access is strict: owned by the current user, mode `0700`,
  no extended ACLs.

## Local build

Needs Go 1.26+, macOS command line tools (`swiftc`, `lipo`, `codesign`), and
`ditto`/`plutil`.

```sh
scripts/package-release.sh dist
scripts/install.sh --archive dist/AIUsageBridge-macos-universal.zip

# Bundle only
macos/AIUsageBridge/build.sh /tmp/AIUsageBridge.app
open /tmp/AIUsageBridge.app
```

`build.sh` cross-compiles the helper for `arm64` and `x86_64`, compiles the
Swift app for both architectures, combines them with `lipo`, and ad-hoc signs
the helper and bundle. `package-release.sh` produces the zip, its `.sha256`,
and self-contained copies of `install.sh`, `update.sh`, and `uninstall.sh`.

## Verification

Run from the repository root:

```sh
gofmt -l .
go mod verify
go test ./...
go test -race ./...
go vet ./...
macos/AIUsageBridge/check.sh
for script in scripts/*.sh macos/AIUsageBridge/*.sh; do
    sh -n "$script" || exit 1
done
git diff --check
```

Smoke-test the helper with missing synthetic CLIs:

```sh
tmp=$(mktemp -d)
macos/AIUsageBridge/build.sh "$tmp/AIUsageBridge.app"
AI_USAGE_BRIDGE_CODEX="$tmp/missing" \
AI_USAGE_BRIDGE_CLAUDE="$tmp/missing" \
AI_USAGE_BRIDGE_AGY="$tmp/missing" \
  "$tmp/AIUsageBridge.app/Contents/Helpers/ai-usage-bridge-helper" \
  --home "$tmp/home" --state-dir "$tmp/state" > "$tmp/snapshot.json"
```

Script staging uses `AI_USAGE_BRIDGE_APP_DIR` and
`AI_USAGE_BRIDGE_LAUNCH_AGENTS_DIR` together; both must be absolute, must differ
from each other, and must not point at the real installation. Staging disables
every `launchctl` call.

## Packaging and releases

- `.github/workflows/release.yml` runs checks, packaging, and installation
  smoke tests on pull requests, `v*` tags, and manual dispatch. Tags such as
  `v1.2.3` set the bundle version and publish a GitHub Release; a suffix such
  as `-rc.1` publishes a prerelease. Manual dispatch from a branch builds the
  artifact without publishing.
- Release assets: `AIUsageBridge-macos-universal.zip`,
  `AIUsageBridge-macos-universal.zip.sha256`, `install.sh`, `update.sh`,
  `uninstall.sh`.
- The installer and updater download release assets with `curl`, or `gh` when the
  repository is private, verify the checksum with `shasum -a 256`, verify bundle
  signatures with `codesign`, and install into `/Applications`. An existing
  `~/Applications` installation stays there.
- They ask before clearing a browser download's quarantine. macOS suspends an
  unapproved quarantined app and its helper before `main`, without an error.
- Login item: `~/Library/LaunchAgents/io.ai-usage-bridge.quota-menubar.plist`.
- The mutating scripts lock the per-user installation. `update.sh` moves the
  original bundle into a pending transaction next to the app. It rolls back
  on failure and recovers pending transactions before retrying. Successful
  updates rename the transaction to `.AIUsageBridge.rollback.*`.
- `uninstall.sh` removes the app and LaunchAgent but preserves local state and
  rollback copies.
- Release builds are ad-hoc signed; Developer ID signing and notarization are
  not configured.

## Documentation policy

- `README.md` is the friendly, visual entry point for users; keep installation
  steps and screenshots/preview current.
- `AGENTS.md` holds engineering, build, release, and safety details.
- `docs/` holds the precise contract and per-provider behavior.
