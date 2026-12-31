# Claude usage reader

`internal/claudeusage` reads Claude subscription quota from the installed
`claude` CLI by sending its built-in `/usage` command. It uses the user's
existing Claude Code sign-in and never reads or stores a token.

## When it reads

A normal read happens at most every 10 minutes, across helper invocations and
restarts. The reader keeps separate `state-*.json` files in
`~/Library/Application Support/AIUsageBridge/claude-usage/` (mode `0600`, inside a
private `0700` directory). The filename is keyed to the local home and Claude
profile. The implicit default is separate from an explicit configuration
directory, even when both use `~/.claude`. The file records quota and backoff
only. Switching profiles never displays the other profile's last reading.
Legacy unscoped samples are ignored; legacy safety stops still apply.

The helper's `--refresh-claude` flag (used by the app's **Refresh** button)
records a one-shot request for the active profile, even when another process
holds the reader lock. It allows an early read after one minute when the last
read succeeded or ended at the sign-in check, and waits for normal backoff after
any other failure. The app tells you if the request was queued. Failed reads are
retried after 10, 20, 40 minutes, then hourly, but sign-in is checked every 10
minutes; an accepted read resets the backoff. A security or
cost guard failure stops that profile until its state file is removed.

## One read

1. Lock the private reader state so only one read runs at a time.
2. Run `claude auth status --json` with the user's profile and
   verify a `claude.ai` first-party subscription sign-in is logged in.
3. Start `claude -p --input-format stream-json --output-format stream-json`
   in a minimal environment with external tools, integrations, settings sources,
   session persistence, and Chrome disabled.
4. Initialize the session and verify the built-in `usage` command is available.
   Nothing is sent unless that command exists and is built in.
5. Send `/usage` and accept only `usage_report.rate_limits.limits`.
6. Accept only one row each for `session` (five-hour) and `weekly_all`
   (weekly), with percentages in [0, 100] and valid reset times.

## Guards

| Risk | Guard |
| -- | -- |
| Inference | Command discovery first. Model requests point at a loopback port that is bound and never listens. Any model reply, turn, API time, or cost rejects the read |
| Inherited settings | Environment is built from scratch; settings sources, tools, integrations, plugins, session persistence, and Chrome are disabled |
| Bad output | Bounded time (30 s), frames, bytes, and process output; only the built-in usage report's rate-limit rows are parsed |
| Concurrent reads | A non-blocking lock on the reader state; a second helper can queue a manual request without starting another read |
| Data retention | State contains only fixed codes, timestamps, and quota percentages |

The Claude CLI does not report when the provider measured a value, so the
observation time is the local read start and every reading is marked
`estimated`. Its normalized provider status therefore stays `unknown` rather
than `available`, while the app displays the fresh percentage with its age. A
reading is kept for 15 minutes and never past its reset time.

## State and failures

`claude_reader` in the snapshot is one of:

| Value | Meaning |
| -- | -- |
| `ok` | A current reading exists |
| `no reading yet` | No read has finished |
| `reading expired` | Last reading is older than 15 minutes |
| `retrying (code)` | Last read failed; next attempt waits for backoff |
| `stopped (code)` | A guard violation; remove the affected profile's state file to reset (legacy stops are stored in `state.json`) |
| `configuration not usable` | `CLAUDE_CONFIG_DIR` is not a clean absolute path, for example it ends in `/` |
| `state unreadable`, `state unavailable` | State file or lock cannot be used |

Common failure codes include `not_signed_in`, `pay_per_use` (an API key or cloud
account), `not_a_subscription_sign_in`,
`quota_not_returned`, `timeout`, `output_not_json`,
`usage_command_unavailable`, `unexpected_inference`, and
`directory_not_private`. No account ID, organization, email, token, or raw CLI
diagnostic is persisted or printed in the snapshot.

## Configuration

None is required. The helper prefers the native installation in
`~/.local/bin/claude`, also finds npm installs under common node managers, and lets Claude select its default profile. If
`CLAUDE_CONFIG_DIR` is set in the helper's environment, it selects that profile
for both sign-in status and `/usage`.

## Verification

```sh
go test ./internal/claudeusage
```

The tests use a synthetic stand-in CLI and check a successful read, redaction of
identity from state, signed-out handling, and the interval cache.
