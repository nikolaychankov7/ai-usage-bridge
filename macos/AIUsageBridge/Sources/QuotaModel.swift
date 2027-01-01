import Foundation

// Read-only view of the quota snapshot produced by the helper or a snapshot file.
// This file holds all decisions about what may be shown as current, so that
// the UI cannot show an expired value by accident. It has no UI code.

enum SnapshotError: Error, Equatable {
    case missing
    case unreadable
    case malformed
    case unsupportedVersion
    case helperFailed
}

struct Snapshot: Decodable, Equatable {
    struct Window: Decodable, Equatable {
        var id: String
        var status: String
        var reason: String?
        var durationSeconds: Int64?
        var resetAt: Date?
        var freshUntil: Date?
        var usedPercent: Double?
        var remainingPercent: Double?
        var evidence: String?
        /// The last percentage the helper read for this window, and when.
        var lastRemainingPercent: Double?
        var lastObservedAt: Date?
    }

    struct Provider: Decodable, Equatable {
        var provider: String
        var status: String
        var capability: String
        var reason: String?
        var observedAt: Date?
        var windows: [Window]
    }

    var version: Int
    var writtenAt: Date
    var providers: [Provider]
    var claudeReader: String?
    var claudeRefresh: String?

    enum CodingKeys: String, CodingKey {
        case version, providers
        case writtenAt = "written_at"
        case claudeReader = "claude_reader"
        case claudeRefresh = "claude_refresh"
    }
}

extension Snapshot.Window {
    enum CodingKeys: String, CodingKey {
        case id, status, reason, evidence
        case durationSeconds = "duration_seconds"
        case resetAt = "reset_at"
        case freshUntil = "fresh_until"
        case usedPercent = "used_percent"
        case remainingPercent = "remaining_percent"
        case lastRemainingPercent = "last_remaining_percent"
        case lastObservedAt = "last_observed_at"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        status = try c.decode(String.self, forKey: .status)
        reason = try c.decodeIfPresent(String.self, forKey: .reason)
        durationSeconds = try c.decodeIfPresent(Int64.self, forKey: .durationSeconds)
        resetAt = try c.decodeIfPresent(String.self, forKey: .resetAt).map(parseTime)
        freshUntil = try c.decodeIfPresent(String.self, forKey: .freshUntil).map(parseTime)
        usedPercent = try c.decodeIfPresent(Double.self, forKey: .usedPercent)
        remainingPercent = try c.decodeIfPresent(Double.self, forKey: .remainingPercent)
        evidence = try c.decodeIfPresent(String.self, forKey: .evidence)
        lastRemainingPercent = try c.decodeIfPresent(Double.self, forKey: .lastRemainingPercent)
        lastObservedAt = try c.decodeIfPresent(String.self, forKey: .lastObservedAt).map(parseTime)
    }
}

extension Snapshot.Provider {
    enum CodingKeys: String, CodingKey {
        case provider, status, capability, reason, windows
        case observedAt = "observed_at"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        provider = try c.decode(String.self, forKey: .provider)
        status = try c.decode(String.self, forKey: .status)
        capability = try c.decode(String.self, forKey: .capability)
        reason = try c.decodeIfPresent(String.self, forKey: .reason)
        observedAt = try c.decodeIfPresent(String.self, forKey: .observedAt).map(parseTime)
        windows = try c.decodeIfPresent([Snapshot.Window].self, forKey: .windows) ?? []
    }
}

extension Snapshot {
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        version = try c.decode(Int.self, forKey: .version)
        writtenAt = parseTime(try c.decode(String.self, forKey: .writtenAt))
        providers = try c.decode([Provider].self, forKey: .providers)
        claudeReader = try c.decodeIfPresent(String.self, forKey: .claudeReader)
        claudeRefresh = try c.decodeIfPresent(String.self, forKey: .claudeRefresh)
    }
}

func refreshMessage(_ snapshot: Snapshot) -> String {
    switch snapshot.claudeRefresh {
    case "queued": return "Claude refresh queued."
    case "updated": return "Updated."
    case "failed": return "Could not refresh Claude."
    case "unavailable": return "Claude refresh unavailable."
    default: return "Quota checked."
    }
}

/// RFC 3339 as Go writes it, with up to nanosecond fractions. A value that
/// cannot be read becomes the distant past, so it can never look fresh.
func parseTime(_ text: String) -> Date {
    var whole = text
    var fraction = 0.0
    if let dot = text.firstIndex(of: ".") {
        let tail = text[text.index(after: dot)...]
        let digits = tail.prefix(while: { $0.isNumber })
        let rest = tail.dropFirst(digits.count)
        whole = String(text[..<dot]) + rest
        fraction = Double("0." + digits) ?? 0
    }
    let formatter = ISO8601DateFormatter()
    formatter.formatOptions = [.withInternetDateTime]
    guard let date = formatter.date(from: whole) else { return .distantPast }
    return date.addingTimeInterval(fraction)
}

// MARK: - Loading

enum Loaded: Equatable {
    case failed(SnapshotError)
    case snapshot(Snapshot)
}

let maxSnapshotBytes = 64 * 1024
/// A snapshot older than this means the helper has not produced a reading.
let snapshotStaleAfter: TimeInterval = 5 * 60

/// Reads the one file. It must be a regular file of this user that others
/// cannot write, and small. A symbolic link is refused.
func loadSnapshot(path: String) -> Loaded {
    let fd = open(path, O_RDONLY | O_NOFOLLOW | O_CLOEXEC | O_NONBLOCK)
    if fd < 0 { return .failed(errno == ENOENT ? .missing : .unreadable) }
    defer { close(fd) }
    var info = stat()
    guard fstat(fd, &info) == 0, (info.st_mode & S_IFMT) == S_IFREG, info.st_uid == getuid(),
          info.st_mode & 0o022 == 0, info.st_size <= maxSnapshotBytes
    else { return .failed(.unreadable) }
    var data = Data()
    var buffer = [UInt8](repeating: 0, count: 8192)
    while true {
        let n = read(fd, &buffer, buffer.count)
        if n < 0 { return .failed(.unreadable) }
        if n == 0 { break }
        data.append(contentsOf: buffer[0..<n])
        if data.count > maxSnapshotBytes { return .failed(.unreadable) }
    }
    return decodeSnapshot(data)
}

func decodeSnapshot(_ data: Data) -> Loaded {
    struct Version: Decodable { var version: Int }
    guard let header = try? JSONDecoder().decode(Version.self, from: data) else { return .failed(.malformed) }
    guard header.version == 1 else { return .failed(.unsupportedVersion) }
    guard let snapshot = try? JSONDecoder().decode(Snapshot.self, from: data),
          snapshot.writtenAt != .distantPast else { return .failed(.malformed) }
    return .snapshot(snapshot)
}

/// Reads at most one snapshot and waits for a successful helper exit. Use the
/// same monotonic deadline for both, even if a child inherits the output pipe.
func readHelper(path: String, refreshClaude: Bool, timeout: TimeInterval = 55) -> Loaded {
    let process = Process()
    process.executableURL = URL(fileURLWithPath: path)
    process.arguments = refreshClaude ? ["--refresh-claude"] : []
    let stdout = Pipe()
    process.standardOutput = stdout
    process.standardInput = FileHandle.nullDevice
    process.standardError = FileHandle.nullDevice
    let exited = DispatchSemaphore(value: 0)
    process.terminationHandler = { _ in exited.signal() }
    let deadline = DispatchTime.now() + timeout
    do { try process.run() } catch { return .failed(.helperFailed) }

    let input = stdout.fileHandleForReading
    defer {
        try? input.close()
        if process.isRunning {
            process.terminate()
            if exited.wait(timeout: .now() + 1) == .timedOut && process.isRunning {
                kill(process.processIdentifier, SIGKILL)
            }
        }
    }

    var pollFD = pollfd(fd: input.fileDescriptor, events: Int16(POLLIN), revents: 0)
    var data = Data()
    var buffer = [UInt8](repeating: 0, count: 8192)
    while true {
        let now = DispatchTime.now().uptimeNanoseconds
        guard now < deadline.uptimeNanoseconds else { return .failed(.helperFailed) }
        let remainingMs = (deadline.uptimeNanoseconds - now + 999_999) / 1_000_000
        let ready = poll(&pollFD, 1, Int32(remainingMs))
        if ready < 0 && errno == EINTR { continue }
        guard ready > 0 else { return .failed(.helperFailed) }
        let count = read(pollFD.fd, &buffer, min(buffer.count, maxSnapshotBytes + 1 - data.count))
        if count < 0 && errno == EINTR { continue }
        guard count >= 0 else { return .failed(.helperFailed) }
        if count == 0 { break }
        data.append(contentsOf: buffer[..<count])
        guard data.count <= maxSnapshotBytes else { return .failed(.malformed) }
    }
    guard exited.wait(timeout: deadline) == .success, process.terminationStatus == 0 else {
        return .failed(.helperFailed)
    }
    return decodeSnapshot(data)
}

// MARK: - Evaluation

enum Slot: Int { case fiveHour = 0, weekly = 1 }

enum Health { case healthy, low, gray }

enum WindowState: Equatable {
    /// A reading that is still inside its own deadline.
    case current(remaining: Double, resetAt: Date?, until: Date)
    /// Its deadline passed, or nothing could be read since. The last reading
    /// stays visible with the time it was checked, and is never shown as current.
    case lastKnown(remaining: Double, checkedAt: Date)
    /// Its deadline passed and no earlier reading exists.
    case expired(at: Date)
    case unavailable(String)

    var remaining: Double? {
        switch self {
        case .current(let remaining, _, _), .lastKnown(let remaining, _): return remaining
        default: return nil
        }
    }

    var isCurrent: Bool {
        if case .current = self { return true }
        return false
    }
}

struct ProviderView: Equatable {
    var name: String
    /// When AIUsageBridge saw the values. Nil when there is nothing to date.
    var observedAt: Date?
    var five: WindowState
    var week: WindowState
    /// Why nothing is shown, or the reader state worth showing.
    var note: String?
    /// False hides the quota card. A failed read keeps its card visible.
    var connected = true
    /// The sign-in is billed by usage, so there is no quota to show.
    var payPerUse = false
}

struct QuotaView: Equatable {
    var codex: ProviderView
    var claude: ProviderView
    var antigravity: ProviderView
    /// Why nothing can be shown, or when the last update is too old.
    var banner: String?

    var connectionDetails: [String] {
        let providers = [codex, claude, antigravity]
        guard !providers.contains(where: \.connected) else { return [] }
        return providers.compactMap { provider in
            provider.note.map { "\(provider.name): \($0)" }
        }
    }
}

let lowRemaining = 20.0

func health(_ state: WindowState) -> Health {
    guard state.isCurrent, let remaining = state.remaining else { return .gray }
    return remaining < lowRemaining ? .low : .healthy
}

func slot(of window: Snapshot.Window) -> Slot? {
    // Third-party pools are part of the snapshot, not the subscription cards.
    switch window.id {
    case "primary", "secondary", "five_hour", "weekly": break
    default: return nil
    }
    if let seconds = window.durationSeconds, seconds > 0 {
        if seconds <= 6 * 3600 { return .fiveHour }
        if seconds >= 6 * 86400 { return .weekly }
    }
    switch window.id {
    case "primary", "five_hour": return .fiveHour
    case "secondary", "weekly": return .weekly
    default: return nil
    }
}

/// The latest percentage known for a window: the one in the file, dated by the
/// provider's observation, or else the one the helper carried over.
func lastReading(_ window: Snapshot.Window, observedAt: Date?, now: Date) -> WindowState? {
    var value = window.remainingPercent
    var seen = observedAt
    if value == nil, let used = window.usedPercent { value = 100 - used }
    if value == nil || seen == nil || (window.lastObservedAt ?? .distantPast) > (seen ?? .distantPast) {
        value = window.lastRemainingPercent
        seen = window.lastObservedAt
    }
    guard let remaining = value, remaining >= 0, remaining <= 100, let at = seen,
          at != .distantPast, at <= now.addingTimeInterval(5) else { return nil }
    return .lastKnown(remaining: remaining, checkedAt: at)
}

func evaluate(_ window: Snapshot.Window, observedAt: Date?, now: Date) -> WindowState {
    let known = lastReading(window, observedAt: observedAt, now: now)
    if window.status == "error" { return known ?? .unavailable("Read failed") }
    guard var deadline = window.freshUntil else { return known ?? .unavailable(reasonText(window.reason) ?? "No reading") }
    if let reset = window.resetAt, reset < deadline { deadline = reset }
    if now >= deadline { return known ?? .expired(at: deadline) }
    if window.status == "stale" { return known ?? .unavailable("No current reading") }
    var remaining = window.remainingPercent
    if remaining == nil, let used = window.usedPercent { remaining = 100 - used }
    guard let observedAt, observedAt != .distantPast, observedAt <= now.addingTimeInterval(5),
          let value = remaining, value >= 0, value <= 100 else {
        return known ?? .unavailable(reasonText(window.reason) ?? "No reading")
    }
    return .current(remaining: value, resetAt: window.resetAt, until: deadline)
}

func reasonText(_ reason: String?) -> String? {
    switch reason {
    case "no_observation": return "No reading yet"
    case "no_session": return "No current reading"
    case "unavailable": return "Unavailable"
    case "source_unsupported": return "Not supported"
    case "read_failed": return "Read failed"
    case "malformed": return "Unreadable reading"
    case .some: return "Unavailable"
    case .none: return nil
    }
}

func evaluate(_ provider: Snapshot.Provider?, name: String, signInCommand: String, readerNote: String?, now: Date) -> ProviderView {
    var view = ProviderView(name: name, observedAt: nil, five: .unavailable("No reading"), week: .unavailable("No reading"), note: nil, connected: false)
    guard let provider else { return view }
    switch provider.reason {
    case "no_session":
        view.note = "Sign in with \(signInCommand)."
        return view
    case "source_unsupported":
        view.note = "This CLI or account does not report quota."
        return view
    // The Claude reader also uses this code for its own failures; keep those visible.
    case "unavailable" where readerNote == nil:
        view.note = "CLI not found or unavailable."
        return view
    default: break
    }
    if provider.capability == "unsupported_in_this_release" {
        view.note = "Quota is not supported in this release."
        return view
    }
    view.connected = true
    if provider.reason == "pay_per_use" {
        view.payPerUse = true
        return view
    }
    if let seen = provider.observedAt, seen != .distantPast, seen <= now.addingTimeInterval(5) { view.observedAt = seen }
    for window in provider.windows {
        let state = evaluate(window, observedAt: view.observedAt, now: now)
        switch slot(of: window) {
        case .fiveHour? where !view.five.isCurrent || state.isCurrent: view.five = state
        case .weekly? where !view.week.isCurrent || state.isCurrent: view.week = state
        default: break
        }
    }
    if provider.status == "error" { view.note = reasonText(provider.reason) ?? "Read failed" }
    else if provider.windows.isEmpty { view.note = reasonText(provider.reason) ?? "No reading yet" }
    if let readerNote, readerNote != "ok" { view.note = [view.note, "Claude reader: " + readerNote].compactMap { $0 }.joined(separator: " · ") }
    return view
}

func evaluate(_ loaded: Loaded, now: Date) -> QuotaView {
    func empty(_ banner: String) -> QuotaView {
        func provider(_ name: String) -> ProviderView {
            ProviderView(name: name, observedAt: nil, five: .unavailable("No data"), week: .unavailable("No data"), note: nil, connected: false)
        }
        return QuotaView(codex: provider("Codex"), claude: provider("Claude"), antigravity: provider("Antigravity"), banner: banner)
    }
    switch loaded {
    case .failed(let error):
        let text: String
        switch error {
        case .missing: text = "No quota reading yet."
        case .unreadable: text = "The quota snapshot cannot be read."
        case .malformed: text = "The quota snapshot is malformed."
        case .unsupportedVersion: text = "The quota snapshot has an unsupported version. Update this app."
        case .helperFailed: text = "The quota helper could not be run."
        }
        return empty(text)
    case .snapshot(let snapshot):
        guard snapshot.writtenAt <= now.addingTimeInterval(60) else {
            return empty("The snapshot is dated in the future. Check the clock.")
        }
        func find(_ name: String) -> Snapshot.Provider? { snapshot.providers.first { $0.provider == name } }
        var banner: String?
        if now.timeIntervalSince(snapshot.writtenAt) > snapshotStaleAfter {
            banner = "Quota has not updated since " + clockText(snapshot.writtenAt)
        }
        var view = QuotaView(
            codex: evaluate(find("Codex"), name: "Codex", signInCommand: "codex login", readerNote: nil, now: now),
            claude: evaluate(find("Claude Code"), name: "Claude", signInCommand: "claude auth login", readerNote: snapshot.claudeReader, now: now),
            antigravity: evaluate(find("Antigravity"), name: "Antigravity", signInCommand: "agy login", readerNote: nil, now: now),
            banner: banner)
        if banner == nil, ![view.codex, view.claude, view.antigravity].contains(where: \.connected) {
            view.banner = "No connected providers."
        }
        return view
    }
}

// MARK: - Text

private func formatter(_ format: String) -> DateFormatter {
    let f = DateFormatter()
    f.locale = Locale(identifier: "en_US_POSIX")
    f.timeZone = .autoupdatingCurrent
    f.dateFormat = format
    return f
}

/// 24-hour local time. The interface text is English, so the format is fixed.
private let clockFormatter = formatter("HH:mm")
private let weekdayFormatter = formatter("EEE HH:mm")
func clockText(_ date: Date) -> String { clockFormatter.string(from: date) }

/// Time of day, with the weekday when it is not today.
func resetText(_ date: Date, now: Date, calendar: Calendar = .current) -> String {
    if calendar.isDate(date, inSameDayAs: now) { return clockText(date) }
    return weekdayFormatter.string(from: date)
}

func countdownText(to date: Date, now: Date) -> String {
    let seconds = Int(date.timeIntervalSince(now).rounded(.up))
    if seconds <= 0 { return "now" }
    let days = seconds / 86400, hours = seconds % 86400 / 3600, minutes = seconds % 3600 / 60
    if days > 0 { return "\(days) d \(hours) h" }
    if hours > 0 { return "\(hours) h \(minutes) m" }
    if minutes > 0 { return "\(minutes) m" }
    return "<1 m"
}

func ageText(since date: Date, now: Date) -> String {
    let seconds = max(0, Int(now.timeIntervalSince(date)))
    if seconds < 60 { return "\(seconds) s ago" }
    if seconds < 3600 { return "\(seconds / 60) min ago" }
    return "\(seconds / 3600) h ago"
}

/// One slot of the menu bar label: the remaining percentage, or a dash.
func labelPercent(_ state: WindowState) -> String {
    guard let remaining = state.remaining else { return "—" }
    return "\(Int(remaining.rounded()))%"
}
