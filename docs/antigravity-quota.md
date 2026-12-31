# Antigravity quota

`internal/agyquota` reads subscription usage from the installed Antigravity CLI
using its built-in non-inference command:

```sh
agy usage --json
```

The helper discovers `agy` automatically from `PATH`, common per-user locations,
or standard system locations. No opt-in file is needed. The adapter passes a
minimal environment and bounds the command to eight seconds and 64 KiB of
output.

The command must return a successful zero-turn `usage` envelope. The adapter
maps the provider's Gemini buckets to `five_hour` and `weekly`, and optional
Claude/GPT buckets to `third_party_five_hour` and `third_party_weekly`. The
Unix-epoch reset sentinel used for unused pools is dropped.

Values are reported directly from `remaining_fraction`, with reset times parsed
as RFC3339 UTC. The observation expires after three minutes or at an earlier
reset time. Missing CLI, unexpected envelope, unknown buckets, and malformed
output map to fixed absence or error reasons; raw output is never included in
the snapshot.

## Verification

```sh
go test ./internal/agyquota
```

Tests cover the envelope, Gemini and third-party windows, epoch reset handling,
rejection of unexpected turns/commands/status, malformed values, trailing data,
and missing/error outcomes.
