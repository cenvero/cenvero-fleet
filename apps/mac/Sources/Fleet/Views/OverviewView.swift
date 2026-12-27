// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// How the fleet is, in one look: a sentence, the tree, what needs somebody, and
/// everything there is to do.
struct OverviewView: View {
    @Environment(AppModel.self) private var model
    @State private var width: CGFloat = 900
    /// Beside it what runs, what comes next and what happened.
    @AppStorage("overviewMore") private var more = false

    var body: some View {
        Split(beside: !model.servers.isEmpty && (model.taken != nil || more), close: { if model.taken != nil { model.marked = [] } else { more = false } }) {
            if model.servers.isEmpty {
                VStack(spacing: 0) {
                    Sprout().padding(.bottom, 26)
                    Text("Connect your first server").font(.sized(24, .semibold))
                    Text("Give Fleet an address and a way to sign in once. It puts a small agent there, and from then on the server hangs on a line here.").font(.sized(15)).foregroundStyle(Ink.text2).multilineTextAlignment(.center).lineSpacing(3).frame(maxWidth: 430).padding(.top, 8)
                    Button("Add a server") { model.addingServer = true }.buttonStyle(.strong).controlSize(.large).padding(.top, 20)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                ScrollView {
                    VStack(spacing: 0) {
                        greeting
                        if width >= 560 { FleetTree(servers: model.servers).moves(.value, model.servers.map(\.name)).padding(.top, 10) }
                        Needs(wide: width >= 1040).padding(.horizontal, Metrics.edge + 8).padding(.top, 18)
                        Button("What happened lately") { model.marked = []; more = true }.buttonStyle(.quiet).padding(.top, 10).opacity(more && model.taken == nil ? 0 : 1)
                        Everything().padding(.horizontal, Metrics.edge + 8).padding(.top, 14)
                    }
                    .frame(maxWidth: .infinity).padding(.bottom, 34)
                }
                .scrollBounceBehavior(.basedOnSize)
                .onGeometryChange(for: CGFloat.self) { $0.size.width } action: { width = $0 }
            }
        } details: {
            if let server = model.taken { ServerDetails(server: server) } else { FleetDetails() }
        }
    }

    /// How things are, for everyone: one sentence, and one about what is not fine.
    private var greeting: some View {
        let troubled = Set(model.insights.map(\.server)).union(model.servers.filter { $0.health != .ok }.map(\.name)).subtracting([""])
        let lost = model.servers.count { $0.health == .offline && model.insight(for: $0.name) == nil }
        return VStack(spacing: 5) {
            Text(Wording.fine(model.servers.count { !troubled.contains($0.name) }, of: model.servers.count)).font(.sized(27, .semibold)).tracking(-0.3).foregroundStyle(Ink.text).contentTransition(.opacity).accessibilityAddTraits(.isHeader)
            if troubled.isEmpty { Text("Nothing needs you right now") } else if lost > 0 { Text(Wording.lost(lost)) } else if model.insights.isEmpty { Text("The others wait for their first reading") }
        }
        .font(.sized(15)).foregroundStyle(Ink.text2).multilineTextAlignment(.center).padding(.horizontal, Metrics.edge).padding(.top, 34)
    }
}

/// What needs a person: one card for each, in a sentence, with the one thing
/// that helps most.
private struct Needs: View {
    @Environment(AppModel.self) private var model
    /// Whether two cards fit beside each other.
    var wide: Bool
    @State private var all = false

    var body: some View {
        let insights = model.insights.sorted { ($0.kind == .offline ? 0 : 1, $0.server) < ($1.kind == .offline ? 0 : 1, $1.server) }
        let waiting = model.approvals.count { $0.status == "pending" }, asking = model.books.asking, updates = model.waitingUpdates
        let cards = min(insights.count, 3) + asking.count + (waiting > 0 ? 1 : 0) + (updates > 0 ? 1 : 0), two = wide && cards > 1
        LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: 10), count: two ? 2 : 1), spacing: 8) {
            ForEach(insights.prefix(all ? .max : 3)) { insight in
                Card(kind: insight.kind == .offline || insight.kind == .serviceFailed ? .failed : insight.server.isEmpty ? .fine : .warning, title: insight.title, detail: insight.detail) {
                    if let first = insight.actions.first { Button(first.title) { model.act(insight, first) }.buttonStyle(.normal) }
                    if insight.actions.count > 1 {
                        Menu { ForEach(insight.actions.dropFirst(), id: \.self) { action in Button(action.title) { model.act(insight, action) } } } label: { Image(systemName: "ellipsis").frame(width: 26, height: 26).contentShape(Rectangle()) }
                            .menuStyle(.button).buttonStyle(.plain).menuIndicator(.hidden).fixedSize().foregroundStyle(Ink.text2).accessibilityLabel("More for \(insight.title)")
                    }
                }
                .onTapGesture { if !insight.server.isEmpty { model.pick(insight.server) } }
            }
            if insights.count > 3 && !all { Button("\(insights.count - 3) more") { all = true }.buttonStyle(.quiet) }
            ForEach(asking) { run in Card(kind: .warning, title: "A playbook has a question", detail: run.title ?? "") { Button("Answer") { model.remembered = .fleet; model.show(.automation); model.books.open(run: run.id, in: model) }.buttonStyle(.normal) } }
            if waiting > 0 { Card(kind: .warning, title: waiting == 1 ? "One request waits for your yes" : "\(Wording.spelled(waiting)) requests wait for your yes", detail: "Somebody, a script or an AI agent wants to do something") { Button("Look at them") { model.show(.approvals) }.buttonStyle(.normal) } }
            if updates > 0 { Card(kind: .fine, title: updates == 1 ? "One update is ready" : "\(updates) updates are ready", detail: model.securityUpdates > 0 ? "\(model.securityUpdates) of them for security" : "") { Button("Show them") { model.show(.updates) }.buttonStyle(.normal) } }
        }
        .environment(\.besideAnother, two).frame(maxWidth: two ? 1240 : 680).moves(.slide, insights.map(\.id)).moves(.slide, all)
    }
}

/// Two cards beside each other are of one height.
private struct BesideAnother: EnvironmentKey { static let defaultValue = false }
private extension EnvironmentValues { var besideAnother: Bool { get { self[BesideAnother.self] } set { self[BesideAnother.self] = newValue } } }

/// A calm box with one thing in it.
private struct Card<Actions: View>: View {
    var kind: Sign.Kind
    var title, detail: String
    @Environment(\.besideAnother) private var besideAnother
    @ViewBuilder var actions: Actions
    @State private var over = false
    var body: some View {
        let shape = RoundedRectangle(cornerRadius: 11, style: .continuous)
        HStack(spacing: 13) {
            Sign(kind: kind)
            VStack(alignment: .leading, spacing: 2) {
                Text(title).font(.sized(14.5, .medium))
                if !detail.isEmpty { Text(detail).font(.reading).foregroundStyle(Ink.text2).lineLimit(2) }
            }
            .help(detail)
            Spacer(minLength: 12)
            HStack(spacing: 4) { actions }
        }
        .padding(.horizontal, 16).padding(.vertical, 12).frame(maxWidth: .infinity, minHeight: (besideAnother ? 76 : 58) * Metrics.zoom, alignment: .leading)
        .background(over ? Ink.picked : Ink.hover, in: shape).contentShape(shape).onHover { over = $0 }.accessibilityElement(children: .contain)
    }
}

extension Insight {
    /// Its title without the name of the server, which stands beside it.
    var words: String {
        guard !server.isEmpty else { return title }
        guard title.hasPrefix(server + " ") else { return title.replacing(" of \(server) ", with: " ") }
        let rest = title.dropFirst(server.count + 1)
        return rest.prefix(1).uppercased() + rest.dropFirst()
    }
}

/// Beside the overview while no server is picked: what runs, what is next, what
/// is open and what happened.
private struct FleetDetails: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        let features = model.features, now = model.isDemo ? Demo.now : .now
        let events = Occasion.all(model.history.events), new = events.filter { $0.at > model.looked }.suffix(9), old = events.filter { $0.at <= model.looked }.suffix(new.isEmpty ? 6 : 3).reversed()
        // First what one has missed: on a live display most changes go unseen.
        if !new.isEmpty { Part(title: "Since you last looked, \(model.looked.formatted(.dateTime.hour().minute()))") { ForEach(Array(new)) { Happened(what: $0) } } }
        let running = features.jobs.filter { !$0.isOver }, next = features.schedules.schedules.compactMap { item in item.next?.first.map { (item, $0) } }.sorted { $0.1 < $1.1 }.prefix(4)
        if !model.jobs.active.isEmpty || !running.isEmpty || !model.moving.isEmpty {
            Part(title: "Running") {
                ForEach(model.jobs.active) { Fact(name: $0.words, about: $0.total == 1 ? $0.results?.first?.server ?? "" : "\($0.total) servers", value: $0.total > 1 ? $0.progress.percent : "") }
                ForEach(running) { Fact(name: $0.title, about: $0.server, value: span(now.timeIntervalSince($0.started))) }
                ForEach(model.moving) { Fact(name: $0.title, about: $0.way, value: $0.progress.percent) }
            }
        }
        if !next.isEmpty { Part(title: "Next") { ForEach(Array(next), id: \.0.id) { Fact(name: $0.0.name, about: $0.0.server, value: $0.1.formatted(.dateTime.hour().minute())) } } }
        let open = features.tunnels.filter(\.isOpen)
        if !open.isEmpty { Part(title: "Tunnels") { ForEach(open.prefix(4)) { Fact(name: ":\($0.localPort)", about: "\($0.server):\($0.port)", value: $0.since.map { span(now.timeIntervalSince($0)) } ?? "", code: true) } } }
        if new.isEmpty || !old.isEmpty {
            Part(title: new.isEmpty ? "Recent" : "Before") {
                if events.isEmpty { Text("Nothing in the last day").font(.reading).foregroundStyle(Ink.text2) }
                ForEach(Array(old)) { Happened(what: $0) }
            }
        }
    }
}

/// All of Fleet in the order of the side bar, each with how it stands.
private struct Everything: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        LazyVGrid(columns: [GridItem(.adaptive(minimum: 200 * Metrics.zoom), spacing: 0, alignment: .topLeading)], alignment: .leading, spacing: 24) {
            column("Servers") {
                ForEach(Destination.main.dropFirst(), id: \.self) { place($0) }
                Entry(symbol: "plus", title: "Add a server") { model.addingServer = true }
                Entry(symbol: "folder.badge.plus", title: "New group") { model.newGroup() }
            }
            ForEach(Destination.sections, id: \.title) { section in
                column(section.title) { ForEach(section.places.filter(model.offers), id: \.self) { place($0) } }
            }
        }
        .padding(.top, 20).overlay(alignment: .top) { Ink.line.frame(height: 1) }
    }

    private func column(_ title: String, @ViewBuilder _ entries: () -> some View) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Text(title).font(.label).foregroundStyle(Ink.text3).padding(.leading, 8).padding(.bottom, 5).accessibilityAddTraits(.isHeader)
            entries()
        }
        .frame(maxWidth: .infinity, alignment: .topLeading)
    }

    private func place(_ place: Destination) -> some View {
        let state = state(place)
        return Entry(symbol: place.symbol, title: place.title, state: state.words, asks: state.asks) { model.visit(place) }
    }

    /// How it stands there, in a word or two; nothing where there is nothing to say.
    private func state(_ place: Destination) -> (words: String, asks: Bool) {
        let f = model.features, glance = f.glance
        func count(_ n: Int?, _ word: String = "") -> (String, Bool) { ((n ?? 0) == 0 ? "" : word.isEmpty ? "\(n!)" : "\(n!) \(word)", false) }
        switch place.page {
        case .servers: return count(model.servers.count)
        case .approvals: let n = model.approvals.count { $0.status == "pending" }; return (n == 0 ? "" : "\(n) waiting", n > 0)
        case .terminal: return count(model.terminals.sessions.count, "open")
        case .files: return count(model.moving.count, "copying")
        case .tunnels: return count(f.tunnels.count(where: \.isOpen), "open")
        case .health: guard let health = glance.health else { return ("", false) }; return health.problems > 0 ? ("\(health.problems) to look at", true) : (health.ok > 0 ? "Fine" : "", false)
        case .updates: return count(model.waitingUpdates, "ready")
        case .watched: guard let drift = glance.drift else { return ("", false) }; return drift.changed > 0 ? ("\(drift.changed) changed", true) : (drift.servers > 0 ? "As they were" : "", false)
        case .backups: return (glance.backup?.last.map { model.ago($0) } ?? "None yet", false)
        case .notices: return count(f.notices?.targets.count)
        case .automation:
            switch place.automation {
            case .playbooks: return model.books.asking.isEmpty ? count(model.books.library.playbooks.count + model.playbooks.library.playbooks.count) : ("Asks you", true)
            case .schedules: return count(f.schedules.schedules.count)
            case .scripts: return count(f.scripts.count)
            case .jobs: return count(f.jobs.count { !$0.isOver }, "active")
            case .templates: return count(f.templates.count)
            case nil: return ("", false)
            }
        case .security:
            switch place.security {
            case .access: return count(f.tokens.count)
            case .secrets: return count(f.secrets.count)
            case .rules: return count(f.rules.never.count + f.rules.ask.count + f.rules.hide.count)
            case .keys: return (glance.keys?.postQuantum == true ? "Quantum-safe" : "", false)
            default: return ("", false)
            }
        default: return ("", false)
        }
    }

    private struct Entry: View {
        var symbol, title: String
        var state = ""
        var asks = false
        var go: () -> Void
        @State private var over = false
        var body: some View {
            Button(action: go) {
                HStack(spacing: 9) {
                    Image(systemName: symbol).font(.sized(12)).foregroundStyle(Ink.text3).frame(width: 18)
                    Text(title).layoutPriority(1)
                    Spacer(minLength: 6)
                    Text(state).foregroundStyle(asks ? Ink.amber : Ink.text3).monospacedDigit()
                }
                .font(.reading).lineLimit(1).padding(.leading, 8).padding(.trailing, 12).frame(height: 29 * Metrics.zoom)
                .background(over ? Ink.hover : .clear, in: RoundedRectangle(cornerRadius: Metrics.radius, style: .continuous)).contentShape(Rectangle())
            }
            .buttonStyle(.plain).onHover { over = $0 }
        }
    }
}

/// Something that happened, on one server or the same on several at once.
struct Occasion: Identifiable {
    var event: ActivityEvent
    var servers: [String]
    var id: String { event.id }
    var at: Date { event.at }

    static func all(_ events: [ActivityEvent]) -> [Occasion] {
        events.sorted { $0.at < $1.at }.reduce(into: []) { all, event in
            let server = event.server.map { [$0] } ?? []
            if let i = all.lastIndex(where: { $0.event.kind == event.kind && $0.event.title == event.title && $0.event.detail == event.detail && event.at.timeIntervalSince($0.at) < 600 }) {
                all[i].servers += server.filter { !all[i].servers.contains($0) }
            } else { all.append(Occasion(event: event, servers: server)) }
        }
    }
}

/// An occasion in one line, and a way to the server it was about.
private struct Happened: View {
    @Environment(AppModel.self) private var model
    var what: Occasion
    var body: some View {
        let event = what.event
        // Where comes first: in a narrow column the end is cut off.
        let place = what.servers.count > 1 ? "\(what.servers.count) servers" : what.servers.first.map { event.title.contains($0) ? "" : $0 } ?? ""
        let more = [place, event.brief].filter { !$0.isEmpty }.joined(separator: ", ")
        Button { if what.servers.count == 1, model.server(what.servers[0]) != nil { model.pick(what.servers[0]) } else { model.show(.activity) } } label: {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                if event.kind == .offline || event.kind == .alert { Sign(kind: event.kind == .offline ? .failed : .warning) }
                Text("\(event.title) \(Text(more).foregroundStyle(Ink.text2))").lineLimit(2).fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 6)
                Text(event.at, format: .dateTime.hour().minute()).foregroundStyle(Ink.text3).monospacedDigit().lineLimit(1).fixedSize()
            }
            .font(.reading).padding(.vertical, 4).contentShape(Rectangle()).help(event.detail)
        }
        .buttonStyle(.plain)
    }
}

/// A length of time, short: "41 s", "18 min", "2 h", "3 d".
func span(_ seconds: TimeInterval) -> String {
    switch seconds {
    case ..<60: "\(max(0, Int(seconds))) s"
    case ..<3600: "\(Int(seconds / 60)) min"
    case ..<172_800: "\(Int(seconds / 3600)) h"
    default: "\(Int(seconds / 86_400)) d"
    }
}
