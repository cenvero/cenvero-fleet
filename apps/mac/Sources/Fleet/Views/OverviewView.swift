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
        Split {
            if model.servers.isEmpty {
                Beginning(title: "No servers yet", text: "Give Fleet an address and a way to sign in once. It installs a small agent there, and the server appears here.") { Button("Add a server") { model.addingServer = true }.buttonStyle(.strong) }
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
        let why = model.visibleInsights.sorted { ($0.kind == .offline ? 0 : 1) < ($1.kind == .offline ? 0 : 1) }.prefix(2).map(\.title).joined(separator: ", ")
        return VStack(alignment: .leading, spacing: 2) {
            Text(Wording.fine(model.servers.count { !troubled.contains($0.name) }, of: model.servers.count)).font(.sized(22, .semibold)).tracking(-0.4).contentTransition(.opacity).accessibilityAddTraits(.isHeader)
            Text(why.isEmpty ? "Nothing needs you right now" : why).font(.reading).foregroundStyle(Ink.text2).lineLimit(2)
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
                        Text(insight.detail).foregroundStyle(Ink.text3).truncationMode(.middle).help(insight.detail)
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
        guard !server.isEmpty, title.hasPrefix(server + " ") else { return title }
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
        let events = model.history.events.sorted { $0.at < $1.at }, new = events.filter { $0.at > model.looked }.suffix(10), old = events.filter { $0.at <= model.looked }.suffix(new.isEmpty ? 6 : 3).reversed()
        // First what one has missed: on a live display most changes go unseen.
        if !new.isEmpty { Part(title: "Since you last looked, \(model.looked.formatted(.dateTime.hour().minute()))") { ForEach(Array(new)) { Happened(event: $0) } } }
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
        Part(title: new.isEmpty ? "Recent" : "Before") {
            if events.isEmpty { Text("Nothing in the last day").font(.reading).foregroundStyle(Ink.text2) }
            ForEach(Array(old)) { Happened(event: $0) }
        }
    }
}

private extension FleetDetails {
    /// What else there is to know in one look, each a way to its page.
    @ViewBuilder var glance: some View {
        let glance = model.features.glance, updates = model.waitingUpdates
        if updates > 0 || glance.schedules != nil || glance.backup != nil || glance.secrets != nil {
            Part(title: "At a glance") {
                if updates > 0 { lead("Updates", model.securityUpdates > 0 ? "\(model.securityUpdates) for security" : "", "\(updates)") { model.show(.updates) } }
                if let schedules = glance.schedules, schedules.total > 0 { lead("Schedules", "", "\(schedules.total)") { model.automation = .schedules; model.show(.automation) } }
                if let tokens = glance.tokens, tokens.total > 0 { lead("Access", "for people, scripts and agents", "\(tokens.total)") { model.security = .access; model.show(.security) } }
                if let secrets = glance.secrets, secrets.total > 0 { lead("Secrets", "", "\(secrets.total)") { model.security = .secrets; model.show(.security) } }
                if let last = glance.backup?.last { lead("Backup of Fleet", "", model.ago(last)) { model.settings() } }
            }
        }
    }
    func lead(_ name: String, _ about: String, _ value: String, _ go: @escaping () -> Void) -> some View {
        Button(action: go) { Fact(name: name, about: about, value: value).contentShape(Rectangle()) }.buttonStyle(.plain)
    }
}

/// Something that happened, and a way to the server it was about.
private struct Happened: View {
    @Environment(AppModel.self) private var model
    var event: ActivityEvent
    var body: some View {
        Button { if let server = event.server, model.server(server) != nil { model.pick(server) } else { model.show(.activity) } } label: {
            HStack(spacing: 8) {
                if event.kind == .offline || event.kind == .alert { Sign(kind: event.kind == .offline ? .failed : .warning) }
                Text(event.title)
                Text(event.detail).foregroundStyle(Ink.text2).truncationMode(.middle)
                Spacer(minLength: 6)
                Text(event.at, format: .dateTime.hour().minute()).foregroundStyle(Ink.text3).monospacedDigit().layoutPriority(1)
            }
            .font(.reading).lineLimit(1).frame(height: 27 * Metrics.zoom).contentShape(Rectangle())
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
