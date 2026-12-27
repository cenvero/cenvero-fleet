// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// What is wrong, then every server on one scale. Beside it what runs, what
/// comes next and what happened.
struct OverviewView: View {
    @Environment(AppModel.self) private var model
    @State private var width: CGFloat = 900

    var body: some View {
        Split(beside: !model.servers.isEmpty) {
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
                    VStack(alignment: .leading, spacing: 0) {
                        greeting
                        if width >= 560 { FleetTree(servers: model.servers).moves(.value, model.servers.map(\.name)) }
                        if !model.visibleInsights.isEmpty || !model.generalInsights.isEmpty { Problems() }
                        Head("All servers", more: "\(model.servers.count)")
                        ServerTable(servers: model.servers)
                    }
                }
                .onGeometryChange(for: CGFloat.self) { $0.size.width } action: { width = $0 }
            }
        } details: {
            if let server = model.taken { ServerDetails(server: server) } else { FleetDetails() }
        }
    }

    /// How things are, for everyone: one sentence, and one about what is not fine.
    private var greeting: some View {
        let troubled = Set(model.insights.map(\.server)).union(model.servers.filter { $0.health != .ok }.map(\.name)).subtracting([""])
        let why = model.visibleInsights.sorted { ($0.kind == .offline ? 0 : 1) < ($1.kind == .offline ? 0 : 1) }.prefix(2).map(\.title)
        let lost = model.servers.count { $0.health == .offline }
        return VStack(alignment: .leading, spacing: 2) {
            Text(Wording.fine(model.servers.count { !troubled.contains($0.name) }, of: model.servers.count)).font(.sized(22, .semibold)).contentTransition(.opacity).accessibilityAddTraits(.isHeader)
            Text(!why.isEmpty ? Wording.both(why) : lost > 0 ? Wording.lost(lost) : troubled.isEmpty ? "Nothing needs you right now" : "The others wait for their first reading").font(.reading).foregroundStyle(Ink.text2).lineLimit(2)
        }
        .padding(.horizontal, Metrics.edge).padding(.top, 20)
    }
}

/// What needs a person: where, what, since when, and what helps.
private struct Problems: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        let insights = model.visibleInsights.sorted { ($0.kind == .offline ? 0 : 1, $0.server) < ($1.kind == .offline ? 0 : 1, $1.server) } + model.generalInsights
        VStack(alignment: .leading, spacing: 0) {
            Head("Needs attention", more: "\(insights.count)")
            Ink.line.frame(height: 1)
            ForEach(insights) { insight in
                Line(picked: !insight.server.isEmpty && model.marked == [insight.server], height: Metrics.tall) {
                    Sign(kind: insight.kind == .offline || insight.kind == .serviceFailed ? .failed : insight.server.isEmpty ? .fine : .warning).padding(.trailing, 9)
                    Text(insight.server.isEmpty ? "Fleet" : insight.server).fontWeight(.medium).frame(width: 119 * Metrics.zoom, alignment: .leading)
                    VStack(alignment: .leading, spacing: 1) {
                        Text(insight.words)
                        Text(insight.detail).foregroundStyle(Ink.text3).truncationMode(.tail).help(insight.detail)
                    }
                    Spacer(minLength: 16)
                    HStack(spacing: 4) {
                        ForEach(Array(insight.actions.prefix(2).enumerated()), id: \.element) { index, action in
                            Button(action.title) { model.act(insight, action) }.buttonStyle(Press(kind: index == 0 ? .normal : .quiet))
                        }
                    }
                }
                .onTapGesture { if !insight.server.isEmpty { model.pick(insight.server) } }
                .accessibilityElement(children: .contain)
            }
        }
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
        // Of a long path only the end says something here.
        let event = what.event, detail = event.detail.hasPrefix("/") ? event.detail.split(separator: "/").last.map(String.init) ?? event.detail : event.detail
        // Where comes first: in a narrow column the end is cut off.
        let place = what.servers.count > 1 ? "\(what.servers.count) servers" : what.servers.first.map { event.title.contains($0) ? "" : $0 } ?? ""
        let more = [place, detail].filter { !$0.isEmpty }.joined(separator: ", ")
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
