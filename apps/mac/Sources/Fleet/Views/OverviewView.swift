// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// How the fleet is, in one look: a sentence, the tree, and what needs somebody.
/// Everything else is one click away.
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
                        Needs().frame(maxWidth: 680).padding(.horizontal, Metrics.edge).padding(.top, 22)
                        if !more || model.taken != nil { Button("What else goes on") { model.marked = []; more = true }.buttonStyle(.quiet).padding(.top, 14) }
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
    @State private var all = false

    var body: some View {
        let insights = model.insights.sorted { ($0.kind == .offline ? 0 : 1, $0.server) < ($1.kind == .offline ? 0 : 1, $1.server) }
        let waiting = model.approvals.count { $0.status == "pending" }, asking = model.books.asking, updates = model.waitingUpdates
        VStack(spacing: 8) {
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
        .moves(.slide, insights.map(\.id)).moves(.slide, all)
    }
}

/// A calm box with one thing in it.
private struct Card<Actions: View>: View {
    var kind: Sign.Kind
    var title, detail: String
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
        .padding(.horizontal, 16).padding(.vertical, 12).frame(maxWidth: .infinity, minHeight: 58 * Metrics.zoom, alignment: .leading)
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
        glance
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

private extension FleetDetails {
    /// What else there is to know in one look, each a way to its page.
    @ViewBuilder var glance: some View {
        let glance = model.features.glance, updates = model.waitingUpdates
        let counts = [updates, glance.health?.problems, glance.drift?.changed, glance.schedules?.total, glance.tokens?.total, glance.secrets?.total]
        if glance.backup?.last != nil || counts.contains(where: { ($0 ?? 0) > 0 }) {
            Part(title: "At a glance") {
                if updates > 0 { lead("Updates", model.securityUpdates > 0 ? "\(model.securityUpdates) for security" : "", "\(updates)") { model.show(.updates) } }
                if let health = glance.health, health.problems > 0 { lead("Checks", health.problems == 1 ? "one server has something" : "\(health.problems) servers have something", "") { if let first = model.features.health?.servers.first(where: { $0.state == "problem" && $0.error == nil }) { model.open(first.server, .health) } } }
                if let drift = glance.drift, drift.changed > 0 { lead("Changed files", "", "\(drift.changed)") { if let first = model.features.drift?.servers.first(where: { $0.files.contains { !$0.isAsItWas && $0.state != "unknown" } }) { model.open(first.server, .changes) } } }
                if let schedules = glance.schedules, schedules.total > 0 { lead("Schedules", "", "\(schedules.total)") { model.automation = .schedules; model.show(.automation) } }
                if let tokens = glance.tokens, tokens.total > 0 { lead("Access", "people, scripts, agents", "\(tokens.total)") { model.security = .access; model.show(.security) } }
                if let secrets = glance.secrets, secrets.total > 0 { lead("Secrets", "", "\(secrets.total)") { model.security = .secrets; model.show(.security) } }
                if let last = glance.backup?.last { lead("Backup of Fleet", "", model.ago(last)) { model.settings() } }
            }
        }
    }
    func lead(_ name: String, _ about: String, _ value: String, _ go: @escaping () -> Void) -> some View {
        Button(action: go) { Fact(name: name, about: about, value: value).contentShape(Rectangle()) }.buttonStyle(.plain)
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
