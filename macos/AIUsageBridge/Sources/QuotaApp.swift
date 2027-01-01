import AppKit
import Foundation
import SwiftUI

// Menu bar indicator for Codex, Claude and Antigravity quota. It runs the
// bundled read-only helper and shows the snapshot it returns. It makes no
// network or provider request of its own.

private let autoRefreshSeconds: TimeInterval = 60
private let fileRefreshSeconds: TimeInterval = 30

private func snapshotOverride() -> String? {
    let args = CommandLine.arguments
    if let index = args.firstIndex(of: "--snapshot"), index + 1 < args.count { return args[index + 1] }
    return nil
}

private func helperPath() -> String? {
    if let override = ProcessInfo.processInfo.environment["AI_USAGE_BRIDGE_HELPER"], !override.isEmpty {
        return FileManager.default.isExecutableFile(atPath: override) ? override : nil
    }
    let url = Bundle.main.bundleURL
        .appendingPathComponent("Contents")
        .appendingPathComponent("Helpers")
        .appendingPathComponent("ai-usage-bridge-helper")
    return FileManager.default.isExecutableFile(atPath: url.path) ? url.path : nil
}

private func defaultSource() -> QuotaModel.Source {
    if let path = snapshotOverride() { return .file(path) }
    return .helper(helperPath() ?? "")
}

// MARK: - Colors

private func dynamic(light: NSColor, dark: NSColor) -> Color {
    Color(nsColor: NSColor(name: nil) { $0.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua ? dark : light })
}

private let codexGreen = dynamic(light: NSColor(srgbRed: 0.13, green: 0.55, blue: 0.27, alpha: 1),
                                 dark: NSColor(srgbRed: 0.30, green: 0.78, blue: 0.45, alpha: 1))
private let claudeOrange = dynamic(light: NSColor(srgbRed: 0.76, green: 0.46, blue: 0.18, alpha: 1),
                                   dark: NSColor(srgbRed: 0.90, green: 0.62, blue: 0.36, alpha: 1))
private let antigravityBlue = dynamic(light: NSColor(srgbRed: 0.22, green: 0.42, blue: 0.78, alpha: 1),
                                      dark: NSColor(srgbRed: 0.47, green: 0.65, blue: 0.98, alpha: 1))
private let lowRed = dynamic(light: NSColor(srgbRed: 0.80, green: 0.16, blue: 0.14, alpha: 1),
                             dark: NSColor(srgbRed: 1.00, green: 0.38, blue: 0.34, alpha: 1))
private let staleGray = Color.secondary

private func healthyColor(_ provider: ProviderKind) -> Color {
    switch provider {
    case .codex: return codexGreen
    case .claude: return claudeOrange
    case .antigravity: return antigravityBlue
    }
}

private func barColor(_ state: WindowState, provider: ProviderKind) -> Color {
    switch health(state) {
    case .healthy: return healthyColor(provider)
    case .low: return lowRed
    case .gray: return staleGray
    }
}

// MARK: - Model

enum ProviderKind { case codex, claude, antigravity }

/// What the menu bar label shows. It is recomputed every second, from the
/// last snapshot, so that an expired value leaves the label at its deadline.
struct LabelParts: Equatable {
    struct Entry: Equatable {
        var text: String
        var health: Health
    }
    struct Group: Equatable {
        var provider: ProviderKind
        var name: String
        var five: Entry
        var week: Entry
    }
    var groups: [Group]
    /// The system appearance the colors were chosen for.
    var dark: Bool
}

private func connected(_ view: QuotaView) -> [(kind: ProviderKind, view: ProviderView)] {
    [(.codex, view.codex), (.claude, view.claude), (.antigravity, view.antigravity)].filter { $0.1.connected }
}

@MainActor
private func labelParts(_ view: QuotaView) -> LabelParts {
    func entry(_ state: WindowState) -> LabelParts.Entry {
        LabelParts.Entry(text: labelPercent(state), health: health(state))
    }
    return LabelParts(
        groups: connected(view).filter { !$0.view.payPerUse }.map {
            LabelParts.Group(provider: $0.kind, name: $0.view.name, five: entry($0.view.five), week: entry($0.view.week))
        },
        dark: NSApp.effectiveAppearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua)
}

@MainActor
final class QuotaModel: ObservableObject {
    enum Source {
        case file(String)
        case helper(String)
    }

    @Published private(set) var loaded: Loaded
    @Published private(set) var label: LabelParts
    @Published private(set) var refreshNote: String?
    private let source: Source
    private var busy = false
    private var refreshPending = false
    private var noteTimer: Timer?

    init(source: Source) {
        self.source = source
        let first: Loaded
        switch source {
        case .file(let path):
            first = loadSnapshot(path: path)
        case .helper:
            first = .failed(.missing)
        }
        loaded = first
        label = labelParts(evaluate(first, now: Date()))
        Timer.scheduledTimer(withTimeInterval: 1, repeats: true) { [weak self] _ in
            Task { @MainActor in self?.refreshLabel() }
        }
        switch source {
        case .file:
            Timer.scheduledTimer(withTimeInterval: fileRefreshSeconds, repeats: true) { [weak self] _ in
                Task { @MainActor in self?.reloadFile() }
            }
        case .helper:
            refreshHelper(refreshClaude: false, manual: false)
            Timer.scheduledTimer(withTimeInterval: autoRefreshSeconds, repeats: true) { [weak self] _ in
                Task { @MainActor in self?.refreshHelper(refreshClaude: false, manual: false) }
            }
        }
    }

    func refresh() {
        guard case .helper = source else { return }
        setNote("Refreshing…")
        if busy {
            refreshPending = true
        } else {
            refreshHelper(refreshClaude: true, manual: true)
        }
    }

    private func reloadFile() {
        guard case .file(let path) = source else { return }
        let next = loadSnapshot(path: path)
        if next != loaded { loaded = next }
        refreshLabel()
    }

    private func refreshHelper(refreshClaude: Bool, manual: Bool) {
        guard case .helper(let path) = source else { return }
        if busy { return }
        if path.isEmpty {
            if case .snapshot = loaded {} else { loaded = .failed(.helperFailed) }
            if manual { setNote("Could not refresh.", clearAfter: 5) }
            refreshLabel()
            return
        }
        busy = true
        DispatchQueue.global(qos: .utility).async {
            let result = readHelper(path: path, refreshClaude: refreshClaude)
            DispatchQueue.main.async { [weak self] in
                self?.finishHelper(result, manual: manual)
            }
        }
    }

    private func finishHelper(_ result: Loaded, manual: Bool) {
        busy = false
        switch result {
        case .snapshot(let snapshot):
            loaded = result
            if manual { setNote(refreshMessage(snapshot), clearAfter: 5) }
        case .failed:
            // Keep the last readable snapshot; its age will flag it.
            if case .failed = loaded { loaded = result }
            if manual { setNote("Could not refresh.", clearAfter: 5) }
        }
        refreshLabel()
        if refreshPending {
            refreshPending = false
            refreshHelper(refreshClaude: true, manual: true)
        }
    }

    private func setNote(_ text: String, clearAfter seconds: TimeInterval? = nil) {
        noteTimer?.invalidate()
        refreshNote = text
        guard let seconds else { return }
        noteTimer = Timer.scheduledTimer(withTimeInterval: seconds, repeats: false) { [weak self] _ in
            MainActor.assumeIsolated { self?.refreshNote = nil }
        }
    }

    private func refreshLabel() {
        let next = labelParts(evaluate(loaded, now: Date()))
        if next != label { label = next }
    }
}

// MARK: - Menu bar label

/// The menu bar draws a label's text in one color of its own, so the label is
/// drawn into a single image to keep the colors. Provider names carry their
/// color and the separators are a mid gray, which reads on a light and a dark bar.
@MainActor
private func labelImage(_ parts: LabelParts) -> NSImage {
    func color(_ entry: LabelParts.Entry, _ provider: ProviderKind) -> Color {
        switch entry.health {
        case .healthy: return healthyColor(provider)
        case .low: return lowRed
        case .gray: return staleGray
        }
    }
    func short(_ provider: ProviderKind) -> String {
        switch provider {
        case .codex: return "GPT "
        case .claude: return "CL "
        case .antigravity: return "AG "
        }
    }
    func piece(_ text: String, _ color: Color) -> Text { Text(text).foregroundColor(color) }
    let separator = Color(white: 0.55)
    var line = parts.groups.isEmpty ? piece("AI —", separator) : Text("")
    for (index, group) in parts.groups.enumerated() {
        if index > 0 { line = line + piece(" | ", separator) }
        line = line + piece(short(group.provider), healthyColor(group.provider))
            + piece(group.five.text, color(group.five, group.provider)) + piece(" · ", separator)
            + piece(group.week.text, color(group.week, group.provider))
    }
    let renderer = ImageRenderer(content:
        line.font(.system(size: 13, weight: .medium)).monospacedDigit()
            .environment(\.colorScheme, parts.dark ? .dark : .light))
    renderer.scale = NSScreen.main?.backingScaleFactor ?? 2
    let image = renderer.nsImage ?? NSImage()
    image.isTemplate = false
    return image
}

private func spokenLabel(_ parts: LabelParts) -> String {
    func word(_ entry: LabelParts.Entry) -> String { entry.text == "—" ? "unavailable" : entry.text + " remaining" }
    if parts.groups.isEmpty { return "AI quota unavailable" }
    return parts.groups.map { "\($0.name) five-hour \(word($0.five)), weekly \(word($0.week))" }.joined(separator: ". ")
}

private struct BarLabel: View {
    @ObservedObject var model: QuotaModel

    var body: some View {
        Image(nsImage: labelImage(model.label)).accessibilityLabel(spokenLabel(model.label))
    }
}

// MARK: - Popover

/// A plain progress bar. It draws nothing but its track when there is no value.
private struct Bar: View {
    var fraction: Double
    var color: Color

    var body: some View {
        GeometryReader { box in
            ZStack(alignment: .leading) {
                Capsule().fill(Color.secondary.opacity(0.22))
                if fraction > 0 {
                    Capsule().fill(color).frame(width: max(6, box.size.width * min(fraction, 1)))
                }
            }
        }
        .frame(height: 6)
        .accessibilityHidden(true)
    }
}

private struct WindowRow: View {
    var title: String
    var state: WindowState
    var provider: ProviderKind
    var now: Date

    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            HStack {
                Text(title)
                Spacer()
                Text(labelPercent(state)).monospacedDigit().fontWeight(.semibold)
                    .foregroundStyle(barColor(state, provider: provider))
            }
            Bar(fraction: (state.remaining ?? 0) / 100, color: barColor(state, provider: provider))
            Text(detail).font(.caption).foregroundStyle(.secondary)
        }
        .accessibilityElement(children: .combine)
    }

    private var detail: String {
        switch state {
        case .current(_, let reset?, _):
            return "Resets \(resetText(reset, now: now)) · in \(countdownText(to: reset, now: now))"
        case .current:
            return "Reset time unknown"
        case .lastKnown(_, let checkedAt):
            return "Last checked \(resetText(checkedAt, now: now)) · \(ageText(since: checkedAt, now: now))"
        case .expired(let at):
            return "Expired \(clockText(at)) · waiting for a new reading"
        case .unavailable(let reason):
            return reason
        }
    }
}

private struct ProviderSection: View {
    var view: ProviderView
    var provider: ProviderKind
    var now: Date

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .firstTextBaseline) {
                Text(view.name).font(.headline)
                Spacer()
                if let seen = view.observedAt {
                    Text("Updated \(clockText(seen)) · \(ageText(since: seen, now: now))")
                        .font(.caption).foregroundStyle(.secondary)
                }
            }
            if view.payPerUse {
                Text("Pay per use · no limits").foregroundStyle(.secondary)
            } else {
                WindowRow(title: "5-hour", state: view.five, provider: provider, now: now)
                WindowRow(title: "Weekly", state: view.week, provider: provider, now: now)
            }
            if let note = view.note {
                Text(note).font(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }
}

private struct PopoverContent: View {
    @ObservedObject var model: QuotaModel

    var body: some View {
        TimelineView(.periodic(from: .now, by: 1)) { context in
            let now = context.date
            let view = evaluate(model.loaded, now: now)
            VStack(alignment: .leading, spacing: 12) {
                if let banner = view.banner {
                    Label(banner, systemImage: "exclamationmark.triangle")
                        .font(.caption).foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                ForEach(view.connectionDetails, id: \.self) { detail in
                    Text(detail).font(.caption).foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                ForEach(connected(view), id: \.kind) { item in
                    ProviderSection(view: item.view, provider: item.kind, now: now)
                    Divider()
                }
                HStack {
                    Button("Refresh") { model.refresh() }
                        .controlSize(.small).disabled(model.refreshNote == "Refreshing…")
                    if let note = model.refreshNote {
                        Text(note).font(.caption).foregroundStyle(.secondary)
                    }
                }
                Divider()
                HStack {
                    Text("Remaining quota.").font(.caption2).foregroundStyle(.secondary)
                    Spacer()
                    Button("Quit") { NSApplication.shared.terminate(nil) }
                        .buttonStyle(.link).font(.caption)
                }
            }
            .padding(14)
            .frame(width: 300)
        }
    }
}

// MARK: - App

@main
struct AIUsageBridgeApp: App {
    @StateObject private var model = QuotaModel(source: defaultSource())

    var body: some Scene {
        MenuBarExtra {
            PopoverContent(model: model)
        } label: {
            BarLabel(model: model)
        }
        .menuBarExtraStyle(.window)
    }
}
