# Quota contract and snapshot format

The Go packages in `internal/quota` define the normalized boundary between the
provider adapters and the app. Adapters read a provider's own local CLI output
and return only bounded, redacted fields.

## Provider observations

`quota.Provider.Observe(ctx)` returns a `quota.Observation`:

| Field | Meaning |
| -- | -- |
| `source` | Allowlisted source: `codex_app_server`, `claude_usage_report`, or `agy_usage` |
| `scope` | `subscription` when confirmed by the adapter, otherwise `unknown` |
| `observed_at`, `max_age` | When the source reported the sample and how long it stays fresh |
| `windows` | Stable window IDs with optional duration and UTC reset time |
| `used_percent`, `remaining_percent`, `evidence` | Finite percentages in [0, 100] with `reported` or `estimated` evidence |

Window IDs are `primary`/`secondary` for Codex's named slots, and
`five_hour`/`weekly` for period-named windows. Antigravity may also report
`third_party_five_hour` and `third_party_weekly`; these stay in the JSON snapshot
and are not rendered as separate rows in the menu bar.

`quota.Normalize` validates the observation and evaluates it at an explicit
clock instant:

- A window expires at the earlier of its source deadline (`observed_at +
  max_age`) and its known reset time.
- An expired window is marked `stale` and loses its percentages. A passed reset
  never implies replenishment.
- A fresh reported window with zero remaining is `limited`; one with positive
  remaining is `available`.
- Estimated readings keep their evidence but remain `unknown` as current usable
  quota.
- Provider status summarizes windows in this order: `limited`, `error`,
  `stale`, `available`, `unknown`.

Reason codes are fixed and reveal no raw error text: `no_observation`,
`no_session`, `unavailable`, `source_unsupported`, `pay_per_use` (an API key or
cloud account, which has no quota), and `read_failed`.
Malformed input becomes `error` with `malformed`.

## Helper invocation

```sh
ai-usage-bridge-helper [--home PATH] [--state-dir PATH] [--refresh-claude]
```

- No flags are required. By default the helper uses the current user's home and
  `~/Library/Application Support/AIUsageBridge` (via the OS user config
  directory) for its small cache and Claude retry state.
- The helper prints one JSON snapshot to stdout and saves the same snapshot
  atomically to `quota-snapshot.json` in the state directory (mode `0600`).
- `--refresh-claude` asks the Claude reader to allow an early read before its
  normal interval.
- Provider CLI overrides for advanced setups and tests:
  `AI_USAGE_BRIDGE_CODEX`, `AI_USAGE_BRIDGE_CLAUDE`, and
  `AI_USAGE_BRIDGE_AGY` set absolute executable paths.
- `AI_USAGE_BRIDGE_STATE_DIR` overrides the state directory.

The helper runs the three providers concurrently with a bounded collection
window. A missing CLI becomes `unknown / unavailable`; one provider failing does
not suppress the others.

## Snapshot JSON

```json
{
  "version": 1,
  "written_at": "2026-12-12T00:47:22Z",
  "providers": [
    {
      "provider": "Codex",
      "status": "available",
      "capability": "native",
      "source": "codex_app_server",
      "account_scope": "subscription",
      "observed_at": "2026-12-12T00:47:10Z",
      "fresh_until": "2026-12-12T00:50:10Z",
      "windows": [
        {
          "id": "primary",
          "status": "available",
          "duration_seconds": 18000,
          "reset_at": "2026-12-12T01:47:22Z",
          "fresh_until": "2026-12-12T00:50:10Z",
          "used_percent": 2,
          "remaining_percent": 98,
          "evidence": "reported"
        }
      ]
    }
  ],
  "claude_reader": "ok"
}
```

Extra fields:

- `claude_reader` is a short state for the Claude reader (`ok`, `no reading
  yet`, `reading expired`, `retrying (code)`, `stopped (code)`,
  `configuration not usable`, or a state error). It contains no account data.
- `claude_refresh`, present for manual requests, reports `updated`, `queued`,
  `failed`, or `unavailable`.
- A window that has expired or is missing from a failed/empty read keeps its
  deadline and adds `last_remaining_percent` and `last_observed_at` from the
  previous reading. For Claude, this comes from the current profile's reader
  state. The app shows it in gray as a last reading.
- The snapshot is capped at 64 KiB and decoded by the app only if it is a
  regular file owned by the user, not writable by group or others, and not a
  symbolic link (when read from disk).
