# Codex subscription quota

`internal/codexquota` reads Codex subscription usage from the installed `codex`
CLI. The helper discovers the executable automatically from `PATH`, common
per-user locations, or the standard system locations. No opt-in file is needed.

The adapter uses the CLI's documented app-server protocol over local stdio with
the login user's existing managed ChatGPT authentication. It sends only
`initialize` (opting out of automatic gateway login), `initialized`,
`account/read` with `refreshToken: false`, and `account/rateLimits/read`. It
selects the managed `chatgpt` account type before requesting quota. An API key or
cloud account is reported as `pay_per_use`.

The adapter discards account details, app-server diagnostics, credits, plan
fields, and model-specific buckets. A server-initiated request for a client
reply ends the read. The child receives a minimal environment with the login
home and system PATH, and all I/O is bounded.

## Source and freshness

The adapter reads the `codex` bucket from `rateLimitsByLimitId` when present. A
response without the map may use the historical `rateLimits` snapshot if its ID
is `codex` or omitted. It keeps the native `primary` and `secondary` slot names,
converts reported minutes to seconds and Unix reset seconds to UTC, and derives
remaining percentage from reported usage. A full window becomes `limited`.

The observation time is when the adapter receives and parses the response; the
response carries no backend sample timestamp. Each sample expires after three
minutes or at an earlier reported reset. An expired percentage is suppressed. A
read has an eight-second deadline and bounded frames and bytes.

Missing CLI, missing managed session, unsupported account type, and malformed
output map to fixed absence or error reasons; raw diagnostics never reach the
snapshot.

## Local verification

```sh
go test ./internal/codexquota
```

The tests use a synthetic app-server transcript and check the exact requests,
redaction, window mapping, expiry, and failure reasons. A live check can be
done by comparing the snapshot produced by the helper with Codex CLI `/status`
(without submitting a model prompt).
