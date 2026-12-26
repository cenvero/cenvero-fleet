// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// What is wrong, then every server on one scale. Beside it what runs, what
/// comes next and what happened.
struct OverviewView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        Split {
            if model.servers.isEmpty {
                Beginning(title: "No servers yet", text: "Give Fleet an address and a way to sign in once. It installs a small agent there, and the server appears here.") { Button("Add a server") { model.addingServer = true }.buttonStyle(.strong) }
            } else {
                ScrollView {
                    VStack(alignment: .leading, spacing: 0) {
                        counts
                        if !model.visibleInsights.isEmpty || !model.generalInsights.isEmpty { Problems() }
                        Head("Servers", more: "\(model.servers.count)")
                        ServerTable(servers: model.servers)
                    }
                }
            }
        } details: {
            if let server = model.taken { ServerDetails(server: server) } else { FleetDetails() }
        }
    }

    private struct Count: Identifiable { var id: String { words }; var figure, words: String; var tint = Ink.text; var page: AppModel.Page }

    private var figures: [Count] {
        let glance = model.features.glance, lost = model.servers.count { $0.health == .offline }, warned = Set(model.insights.filter { $0.kind != .offline }.map(\.server)).subtracting([""]).count
        var all = [Count(figure: "\(model.servers.count)", words: model.servers.count == 1 ? "server" : "servers", page: .servers)]
        if lost > 0 { all.append(Count(figure: "\(lost)", words: "unreachable", tint: Ink.red, page: .servers)) }
        if warned > 0 { all.append(Count(figure: "\(warned)", words: warned == 1 ? "warning" : "warnings", tint: Ink.amber, page: .servers)) }
        if model.waitingUpdates > 0 { all.append(Count(figure: "\(model.waitingUpdates)", words: model.securityUpdates > 0 ? "updates, \(model.securityUpdates) for security" : "updates", page: .updates)) }
        if let schedules = glance.schedules, schedules.total > 0 { all.append(Count(figure: "\(schedules.total)", words: "scheduled", page: .automation)) }
        if let secrets = glance.secrets, secrets.total > 0 { all.append(Count(figure: "\(secrets.total)", words: "secrets", page: .security)) }
        if let last = glance.backup?.last { all.append(Count(figure: model.isDemo || Calendar.current.isDateInToday(last) ? last.formatted(.dateTime.hour().minute()) : last.formatted(.dateTime.day().month()), words: "last backup of Fleet", page: .home)) }
        return all
    }

    private var counts: some View {
        HStack(alignment: .top, spacing: 34) {
            ForEach(figures) { count in
                Button { if count.page == .home { model.settings() } else { model.show(count.page) } } label: {
                    VStack(alignment: .leading, spacing: 1) {
                        Text(count.figure).font(.sized(21, .semibold)).tracking(-0.4).monospacedDigit().foregroundStyle(count.tint)
                        Text(count.words).font(.quiet).foregroundStyle(Ink.text3)
                    }
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
            }
        }
        .lineLimit(1).padding(.horizontal, Metrics.edge).padding(.top, 16).padding(.bottom, 14).frame(maxWidth: .infinity, alignment: .leading).overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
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
