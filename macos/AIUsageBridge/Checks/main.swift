import Foundation

// Focused checks of the rules in QuotaModel.swift: what may be shown as
// current, and when it must stop. Synthetic data only.

var failures = 0
func check(_ condition: Bool, _ message: String, line: Int = #line) {
    if !condition { failures += 1; print("FAIL (line \(line)): \(message)") }
}

let now = parseTime("2026-12-12T01:00:00Z")
func at(_ offset: TimeInterval) -> String {
    let f = ISO8601DateFormatter()
    return f.string(from: now.addingTimeInterval(offset))
}

func snapshotJSON(codexPrimary: String, codexSecondary: String, claude: String, written: String, reader: String = "ok", antigravity: String = "") -> Data {
    """
    {"version":1,"written_at":"\(written)","claude_reader":"\(reader)","providers":[
     {"provider":"Codex","status":"available","capability":"native","source":"codex_app_server","account_scope":"subscription",
      "observed_at":"\(at(-12).dropLast()).558576Z","fresh_until":"\(at(168))","windows":[\(codexPrimary),\(codexSecondary)]},
     {"provider":"Claude Code","status":"unknown","capability":"native","source":"claude_usage_report","account_scope":"subscription",
      "observed_at":"\(at(-60))","fresh_until":"\(at(840))","windows":[\(claude)]},
     {"provider":"Antigravity","status":"available","capability":"native","source":"agy_usage","account_scope":"subscription",
      "observed_at":"\(at(-12))","fresh_until":"\(at(168))","windows":[\(antigravity)]}]}
    """.data(using: .utf8)!
}

func window(_ id: String, duration: Int, remaining: Double?, reset: TimeInterval, fresh: TimeInterval, evidence: String = "reported") -> String {
    var fields = "\"id\":\"\(id)\",\"status\":\"available\",\"duration_seconds\":\(duration),\"reset_at\":\"\(at(reset))\",\"fresh_until\":\"\(at(fresh))\",\"evidence\":\"\(evidence)\""
    if let remaining { fields += ",\"used_percent\":\(100 - remaining),\"remaining_percent\":\(remaining)" }
    return "{\(fields)}"
}

// Time parsing, including Go's nanosecond fractions and numeric offsets.
check(parseTime("2026-12-12T00:47:22.558576Z").timeIntervalSince1970 - parseTime("2026-12-12T00:47:22Z").timeIntervalSince1970 > 0.55, "fraction kept")
check(parseTime("2026-12-12T02:47:22+02:00") == parseTime("2026-12-12T00:47:22Z"), "offset")
check(parseTime("garbage") == .distantPast, "unreadable time is never fresh")

// A normal snapshot.
let ok = snapshotJSON(
    codexPrimary: window("primary", duration: 18000, remaining: 98, reset: 3600, fresh: 168),
    codexSecondary: window("secondary", duration: 604800, remaining: 3, reset: 300000, fresh: 168),
    claude: window("five_hour", duration: 18000, remaining: 14, reset: 1200, fresh: 840, evidence: "estimated")
        + "," + window("weekly", duration: 604800, remaining: 37, reset: 200000, fresh: 840, evidence: "estimated"),
    written: at(-5),
    antigravity: window("five_hour", duration: 18000, remaining: 55, reset: 2400, fresh: 180)
        + "," + window("third_party_five_hour", duration: 18000, remaining: 2, reset: 2400, fresh: 180)
        + "," + window("third_party_weekly", duration: 604800, remaining: 98, reset: 400000, fresh: 180)
        + "," + window("weekly", duration: 604800, remaining: 19, reset: 400000, fresh: 180))
guard case .snapshot = decodeSnapshot(ok) else { fatalError("snapshot did not decode") }
for (outcome, message) in [
    ("queued", "Claude refresh queued."),
    ("failed", "Could not refresh Claude."),
    ("unavailable", "Claude refresh unavailable."),
    ("updated", "Updated.")
] {
    let response = String(decoding: ok, as: UTF8.self)
        .replacingOccurrences(of: "\"version\":1", with: "\"version\":1,\"claude_refresh\":\"\(outcome)\"")
    if case .snapshot(let snapshot) = decodeSnapshot(Data(response.utf8)) {
        check(refreshMessage(snapshot) == message, "manual refresh reports \(outcome)")
    } else {
        check(false, "manual refresh status did not decode")
    }
}
var view = evaluate(decodeSnapshot(ok), now: now)
check(view.banner == nil, "no banner for a recent snapshot")
check(view.codex.five.remaining == 98 && view.codex.week.remaining == 3, "Codex remaining 98 / 3")
check(view.claude.five.remaining == 14 && view.claude.week.remaining == 37, "Claude remaining 14 / 37")
check(view.antigravity.five.remaining == 55 && view.antigravity.week.remaining == 19, "Antigravity remaining 55 / 19")
check(health(view.codex.week) == .low && health(view.codex.five) == .healthy, "below 20% is low, otherwise healthy")
check(health(view.claude.five) == .low && health(view.claude.week) == .healthy, "Claude 14% low, 37% healthy")
check(health(view.antigravity.five) == .healthy && health(view.antigravity.week) == .low, "Antigravity 55% healthy, 19% low")
check(labelPercent(view.claude.five) == "14%", "label shows no tilde")
check(view.codex.observedAt != nil && view.claude.observedAt != nil && view.antigravity.observedAt != nil, "observation times kept")

// Percentages are never shown past a deadline: the earlier of fresh_until and reset.
view = evaluate(decodeSnapshot(ok), now: now.addingTimeInterval(168))
check(view.codex.five.isCurrent == false, "Codex stops being current at fresh_until")
check(view.codex.five == .lastKnown(remaining: 98, checkedAt: view.codex.observedAt!), "the last reading is kept, with its check time")
check(labelPercent(view.codex.five) == "98%" && health(view.codex.five) == .gray, "a past reading keeps its value, in gray")
check(view.claude.five.remaining == 14, "Claude stays inside its own deadline")
view = evaluate(decodeSnapshot(ok), now: now.addingTimeInterval(1200))
check(view.claude.five.isCurrent == false && view.claude.five.remaining == 14, "Claude keeps its last reading after fresh_until")

// A reset time that passes before fresh_until ends the reading too, and is not a refill.
let early = snapshotJSON(
    codexPrimary: window("primary", duration: 18000, remaining: 40, reset: 60, fresh: 168),
    codexSecondary: window("secondary", duration: 604800, remaining: 50, reset: 300000, fresh: 168),
    claude: "", written: at(-5))
view = evaluate(decodeSnapshot(early), now: now.addingTimeInterval(60))
check(view.codex.five.isCurrent == false, "reset passing ends the current reading")
check(view.codex.five.remaining == 40, "the last value stays, dated, and is not shown as a refill")

// A window the service carried over (stale, or missing from a failed read) keeps its last reading.
let carried = snapshotJSON(
    codexPrimary: "{\"id\":\"primary\",\"status\":\"stale\",\"duration_seconds\":18000,\"fresh_until\":\"\(at(-100))\",\"last_remaining_percent\":61,\"last_observed_at\":\"\(at(-3000))\"}",
    codexSecondary: "{\"id\":\"secondary\",\"status\":\"stale\",\"duration_seconds\":604800,\"last_remaining_percent\":7,\"last_observed_at\":\"\(at(-9000))\"}",
    claude: "", written: at(-5))
view = evaluate(decodeSnapshot(carried), now: now)
check(view.codex.five == .lastKnown(remaining: 61, checkedAt: now.addingTimeInterval(-3000)), "carried reading shows its own check time")
check(view.codex.week.remaining == 7, "carried weekly reading without a deadline is kept")

// Windows are told apart by length first, then by name.
let swapped = snapshotJSON(
    codexPrimary: window("primary", duration: 604800, remaining: 70, reset: 300000, fresh: 168),
    codexSecondary: window("secondary", duration: 18000, remaining: 20, reset: 3600, fresh: 168),
    claude: "", written: at(-5))
view = evaluate(decodeSnapshot(swapped), now: now)
check(view.codex.five.remaining == 20 && view.codex.week.remaining == 70, "slots follow the window length")

// A missing or partial provider is unavailable, not guessed.
check(view.claude.five.remaining == nil && view.claude.note != nil, "Claude without windows is unavailable with a note")
check(view.antigravity.five.remaining == nil && view.antigravity.note != nil, "Antigravity without windows is unavailable with a note")

// Only providers that are installed, signed in and able to report quota are shown.
func connection(_ provider: String, _ status: String, _ reason: String, reader: String? = nil) -> QuotaView {
    let readerField = reader.map { "\"claude_reader\":\"\($0)\"," } ?? ""
    let json = "{\"version\":1,\"written_at\":\"\(at(-5))\",\(readerField)\"providers\":[{\"provider\":\"\(provider)\",\"status\":\"\(status)\",\"capability\":\"native\",\"reason\":\"\(reason)\"}]}"
    return evaluate(decodeSnapshot(Data(json.utf8)), now: now)
}
check(!connection("Codex", "unknown", "unavailable").codex.connected, "a missing CLI is hidden")
check(!connection("Codex", "unknown", "no_session").codex.connected, "a signed-out CLI is hidden")
check(!connection("Antigravity", "unknown", "source_unsupported").antigravity.connected, "a CLI without quota is hidden")
check(connection("Codex", "error", "read_failed").codex.connected, "a failed read stays visible")
check(!connection("Claude Code", "unknown", "unavailable").claude.connected, "missing Claude is hidden")
check(connection("Claude Code", "unknown", "unavailable", reader: "retrying (timeout)").claude.connected, "a failing Claude reader stays visible")
check(connection("Claude Code", "unknown", "unavailable", reader: "stopped (unexpected_inference)").claude.connected, "a stopped Claude reader stays visible")
check(!connection("Claude Code", "unknown", "no_session", reader: "retrying (not_signed_in)").claude.connected, "signed-out Claude is hidden")

let disconnected = """
{"version":1,"written_at":"\(at(-5))","claude_reader":"retrying (not_signed_in)","providers":[
  {"provider":"Codex","status":"unknown","capability":"native","reason":"unavailable"},
  {"provider":"Claude Code","status":"unknown","capability":"native","reason":"no_session"},
  {"provider":"Antigravity","status":"unknown","capability":"unsupported_in_this_release","reason":"source_unsupported"}]}
"""
view = evaluate(decodeSnapshot(Data(disconnected.utf8)), now: now)
check(view.banner == "No connected providers.", "the empty banner does not assume a missing sign-in")
check(view.connectionDetails == [
    "Codex: CLI not found or unavailable.",
    "Claude: Sign in with claude auth login.",
    "Antigravity: This CLI or account does not report quota."
], "the empty popover distinguishes an unavailable CLI, a missing session, and unsupported quota")
check(evaluate(decodeSnapshot(ok), now: now).connectionDetails.isEmpty, "a normal reading has no setup messages")
check(evaluate(.failed(.missing), now: now).connectionDetails.isEmpty, "a missing snapshot does not imply missing CLIs")

view = connection("Claude Code", "unknown", "pay_per_use", reader: "retrying (pay_per_use)")
check(view.claude.connected && view.claude.payPerUse && view.claude.note == nil && view.banner == nil, "a pay-per-use sign-in is shown without quota or a warning")
check(!evaluate(.failed(.missing), now: now).claude.connected, "no cards before the first reading")

// The file itself.
view = evaluate(decodeSnapshot(ok), now: now.addingTimeInterval(400))
check(view.banner?.hasPrefix("Quota has not updated since") == true, "old snapshot gets a banner")
check(view.claude.five.remaining == 14, "windows still follow their own deadline")
check(evaluate(.failed(.missing), now: now).banner != nil, "missing file says so")
check(evaluate(.failed(.missing), now: now).codex.five.remaining == nil, "missing file shows no values")
check(evaluate(.failed(.helperFailed), now: now).banner != nil, "helper failure says so")
check(decodeSnapshot(Data("{".utf8)) == .failed(.malformed), "malformed")
check(decodeSnapshot(Data("{\"version\":2}".utf8)) == .failed(.unsupportedVersion), "unknown version refused")
check(decodeSnapshot(Data("{\"version\":1}".utf8)) == .failed(.malformed), "version 1 without content is malformed")
let future = snapshotJSON(
    codexPrimary: window("primary", duration: 18000, remaining: 90, reset: 3600, fresh: 168),
    codexSecondary: window("secondary", duration: 604800, remaining: 90, reset: 300000, fresh: 168),
    claude: "", written: at(3600))
view = evaluate(decodeSnapshot(future), now: now)
check(view.banner != nil && view.codex.five.remaining == nil, "future-dated snapshot is flagged and hidden")

// The Claude reader's state is shown when it is not ok.
let stopped = snapshotJSON(codexPrimary: window("primary", duration: 18000, remaining: 90, reset: 3600, fresh: 168),
    codexSecondary: window("secondary", duration: 604800, remaining: 90, reset: 300000, fresh: 168),
    claude: "", written: at(-5), reader: "stopped (profile_stopped)")
check(evaluate(decodeSnapshot(stopped), now: now).claude.note?.contains("stopped") == true, "reader state shown")

// Missing percentages, bad percentages and a missing deadline never become values.
let bad = Snapshot.Window(id: "weekly", status: "available", reason: nil, durationSeconds: 604800, resetAt: nil,
                          freshUntil: now.addingTimeInterval(60), usedPercent: nil, remainingPercent: 140, evidence: "reported")
check(evaluate(bad, observedAt: nil, now: now).remaining == nil, "out of range percentage refused")
var noDeadline = bad; noDeadline.remainingPercent = 50; noDeadline.freshUntil = nil
check(evaluate(noDeadline, observedAt: nil, now: now).isCurrent == false, "a value without a deadline is not current")
var threshold = bad
threshold.remainingPercent = 19.8
let nearLimit = evaluate(threshold, observedAt: now, now: now)
check(health(nearLimit) == .low && labelPercent(nearLimit) == "20%", "color uses the value before rounding")
check(!evaluate(threshold, observedAt: now.addingTimeInterval(60), now: now).isCurrent, "future reading is not current")
threshold.status = "stale"
check(!evaluate(threshold, observedAt: now, now: now).isCurrent, "stale status remains stale after clock changes")

// Oversized output and a process that keeps running after stdout closes.
check(readHelper(path: "/usr/bin/yes", refreshClaude: false, timeout: 2) == .failed(.malformed),
      "helper output is capped during the read")
do {
    let url = FileManager.default.temporaryDirectory.appendingPathComponent("quota-check-\(UUID())")
    defer { try? FileManager.default.removeItem(at: url) }
    try Data("#!/bin/sh\nexec >&-\nexec /bin/sleep 10\n".utf8).write(to: url)
    try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: url.path)
    let began = DispatchTime.now()
    check(readHelper(path: url.path, refreshClaude: false, timeout: 0.25) == .failed(.helperFailed),
          "the timeout also covers waiting for the helper to exit")
    check(DispatchTime.now().uptimeNanoseconds - began.uptimeNanoseconds < 3_000_000_000,
          "a stalled helper returns promptly")
} catch {
    check(false, "could not prepare the synthetic helper")
}

// Text.
check(countdownText(to: now.addingTimeInterval(4320), now: now) == "1 h 12 m", "hours and minutes")
check(countdownText(to: now.addingTimeInterval(86400 * 3 + 3600 * 21), now: now) == "3 d 21 h", "days and hours")
check(countdownText(to: now.addingTimeInterval(33 * 60), now: now) == "33 m", "minutes")
check(countdownText(to: now.addingTimeInterval(-1), now: now) == "now", "past")
check(ageText(since: now.addingTimeInterval(-12), now: now) == "12 s ago" && ageText(since: now.addingTimeInterval(-90), now: now) == "1 min ago", "age")

if failures == 0 { print("all checks passed") } else { print("\(failures) check(s) failed"); exit(1) }
