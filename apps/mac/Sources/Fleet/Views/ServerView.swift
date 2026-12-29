// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// One server: its readings with their limits, its services, and everything else
/// about it behind the tabs.
struct ServerView: View {
    @Environment(AppModel.self) private var model
    var name: String
    /// Beside another one: the bar with the pages stands above both.
    var inPair = false
    @State private var browser: Browser
    @State private var day: API.History.Row?
    @State private var detail: API.ServerDetail?
    @State private var services: [API.Service]?
    /// What takes the room, what kind of machine it is, and what happened there.
    @AppStorage("serverMore") private var more = false
    @Environment(\.pageWidth) private var width
    /// Beside another one, or in a small window.
    private var tight: Bool { width < 460 }

    init(name: String, inPair: Bool = false) {
        (self.name, self.inPair) = (name, inPair)
        _browser = State(initialValue: Browser(server: name))
    }

    var body: some View {
        if let server = model.server(name) {
            VStack(spacing: 0) {
                if model.part != .overview, !inPair { ServerBar(parts: parts) }
                switch model.part {
                case .overview: summary(server)
                case .services: ServicesPanel(server: name)
                case .files: FilePane(browser: browser, hasTools: true)
                case .logs: LogsPanel(server: name)
                case .network: NetworkPanel(server: name, record: detail?.record)
                case .health: HealthPanel(server: name)
                case .changes: ChangesPanel(server: name)
                }
            }
            .task(id: model.jobs.active.count) { // asks again when something was done to them
                guard let client = model.client else { return }
                if let now = try? await client.services(name).services { services = now }
            }
            .task(id: model.history.to) {
                guard let client = model.client else {
                    if model.isDemo { let own = Demo.detail(of: name); (detail, services) = (own, own.services) }
                    return
                }
                day = try? await client.history(hours: 24, buckets: 96, server: name).servers.first
                if let now = try? await client.server(name) { detail = now }
            }
        } else {
            Beginning(title: "No server named \(name)", text: "It may have been removed or renamed.") { Button("All servers") { model.show(.servers) }.buttonStyle(.normal) }
        }
    }

    /// A figure only where something is wrong.
    private var parts: [(value: AppModel.Part, title: String, count: Int)] {
        AppModel.Part.allCases.filter { ($0 != .health || model.features.has("health")) && ($0 != .changes || model.features.has("drift")) }.map { part in
            let count = switch part {
            case .services: services?.count { $0.matters && $0.failed } ?? 0
            case .health: model.features.health?.servers.first { $0.server == name }?.checks.count { $0.state == "problem" } ?? 0
            case .changes: model.features.drift?.servers.first { $0.server == name }?.files.count { !$0.isAsItWas && $0.state != "unknown" } ?? 0
            default: 0
            }
            return (part, part.rawValue, count)
        }
    }

    // MARK: Summary

    private func summary(_ server: Server) -> some View {
        let metrics = detail?.metrics ?? detail?.server.metrics
        let cpu = shares(day?.cpu) ?? server.cpuHistory, memory = shares(day?.memory) ?? demo(21, server.memory, 0.012), disk = shares(day?.disk) ?? model.insight(for: name)?.series ?? demo(9, server.disk, 0.002)
        let insight = model.insight(for: name), shown = (services ?? []).filter(\.matters), failed = shown.filter(\.failed)
        return Split(beside: more, close: { more = false }) {
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    VStack(alignment: .leading, spacing: 5) {
                        Text(insight?.words ?? (server.health == .offline ? "It does not answer" : server.health == .pending ? "Waits for its first reading" : failed.isEmpty ? "It is fine" : "It needs a look")).font(.sized(tight ? 22 : 30, .semibold)).tracking(-0.4).foregroundStyle(insight == nil && server.health != .offline ? Ink.text : server.health == .offline ? Ink.red : Ink.amber)
                        if let insight {
                            Text(insight.detail).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true)
                            if let advice = Advice(insight.kind) { Text(advice.helps).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true) }
                            HStack(spacing: 6) { ForEach(Array(insight.actions.filter { $0.title != "Open \(name)" }.prefix(2).enumerated()), id: \.element) { index, action in Button(action.title) { model.act(insight, action) }.buttonStyle(Press(kind: index == 0 ? .strong : .quiet)) } }.padding(.top, 9)
                        } else { Text([server.doing, server.uptime.isEmpty || server.health == .offline ? "" : "runs for \(server.uptime)"].filter { !$0.isEmpty }.joined(separator: ", ")).foregroundStyle(Ink.text2) }
                    }
                    .font(.reading).lineSpacing(2).frame(maxWidth: 680, alignment: .leading).padding(.horizontal, Metrics.edge).padding(.top, tight ? 22 : 38).padding(.bottom, tight ? 20 : 32)
                    if !failed.isEmpty {
                        Head(text: failed.count == 1 ? "One service has failed" : "\(Wording.spelled(failed.count)) services have failed") { Button("All services") { model.part = .services }.buttonStyle(.quiet) }
                        Ink.line.frame(height: 1)
                        ForEach(failed) { ServiceLine(server: name, service: $0) }
                    }
                    tiles(server).padding(.top, failed.isEmpty ? 0 : 26)
                    Text("The last 24 hours").font(.heading).padding(.horizontal, Metrics.edge).padding(.top, 34).padding(.bottom, 4)
                    // Always in this order, so that the eye finds them without reading.
                    LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: 0, alignment: .top), count: tight ? 1 : 3), spacing: 18) {
                        Reading(title: "CPU", value: server.cpu, about: Course.processor.words(cpu.compactMap(\.self)), series: cpu, limit: model.features.limits.cpu)
                        Reading(title: "Memory", value: server.memory, about: amount(metrics?.memoryUsedBytes, metrics?.memoryTotalBytes) ?? "", series: memory, limit: model.features.limits.memory)
                        Reading(title: "Disk", value: server.disk, about: amount(metrics?.diskUsedBytes, metrics?.diskTotalBytes) ?? "", series: disk, limit: model.features.limits.disk)
                    }
                    HStack(spacing: 4) {
                        if failed.isEmpty, !shown.isEmpty { Button(shown.count == 1 ? "One service runs" : "All \(shown.count) services run") { model.part = .services }.buttonStyle(.quiet) }
                        if !more { Button("More about this server") { more = true }.buttonStyle(.quiet) }
                    }
                    .padding(.horizontal, Metrics.edge - 8).padding(.vertical, 18)
                }
            }
            .scrollBounceBehavior(.basedOnSize)
        } details: { beside(server, metrics) }
    }

    /// Everything one can do here.
    private func tiles(_ server: Server) -> some View {
        LazyVGrid(columns: [GridItem(.adaptive(minimum: (tight ? 130 : 196) * Metrics.zoom), spacing: tight ? 8 : 12, alignment: .top)], spacing: tight ? 8 : 12) {
            if server.hasTerminal { Small(symbol: "terminal", title: "Terminal", state: "") { model.terminal(on: name) }.disabled(server.health == .offline) }
            ForEach(parts.filter { $0.value != .overview }, id: \.value) { part in
                Small(symbol: Self.symbol(part.value), title: part.title, state: part.count > 0 ? Self.words(part.value, part.count) : "", asks: true) { model.part = part.value }
            }
            if server.hasTunnels, model.features.has("tunnels") { Small(symbol: "point.topleft.down.to.point.bottomright.curvepath", title: "Tunnel", state: "") { model.tunnelTo = name; model.show(.tunnels) } }
            if !inPair, let other = model.partner(of: name) { Small(symbol: "rectangle.split.2x1", title: "Side by side", state: "with \(other)") { model.open(name, beside: other) } }
            if model.features.has("connection") { Small(symbol: "slider.horizontal.3", title: "Configuration", state: "") { model.configuring = server } }
            Small(symbol: "arrow.down.to.line", title: "Updates", state: model.updates(name) > 0 ? "\(model.updates(name)) ready" : "") { model.show(.updates) }
        }
        .padding(.horizontal, Metrics.edge)
    }
    private static func symbol(_ part: AppModel.Part) -> String {
        switch part { case .overview: "house"; case .services: "gearshape.2"; case .files: "folder"; case .logs: "text.alignleft"; case .network: "network"; case .health: "stethoscope"; case .changes: "doc.badge.clock" }
    }
    private static func words(_ part: AppModel.Part, _ n: Int) -> String {
        switch part { case .services: n == 1 ? "1 failed" : "\(n) failed"; case .health: "\(n) to look at"; default: "\(n) changed" }
    }

    private struct Small: View {
        @Environment(\.isEnabled) private var enabled
        @Environment(\.pageWidth) private var width
        var symbol, title, state: String
        var asks = false
        var go: () -> Void
        @State private var over = false
        var body: some View {
            Button(action: go) {
                let tight = width < 460, side = (tight ? 20 : 36) * Metrics.zoom
                HStack(spacing: tight ? 8 : 13) {
                    Image(systemName: symbol).font(.sized(tight ? 13 : 15)).frame(width: side, height: side).background(tight ? .clear : Ink.picked, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                    VStack(alignment: .leading, spacing: 1) { Text(title).font(.sized(tight ? 13.5 : 15, .medium)).minimumScaleFactor(0.9); if !state.isEmpty { Text(state).font(.quiet).foregroundStyle(asks ? Ink.amber : Ink.text3) } }
                    Spacer(minLength: 0)
                }
                .lineLimit(1).padding(.horizontal, tight ? 10 : 14).frame(height: (tight ? 52 : 66) * Metrics.zoom).background(over ? Ink.picked : Ink.hover, in: RoundedRectangle(cornerRadius: 14, style: .continuous)).contentShape(Rectangle()).opacity(enabled ? 1 : 0.45)
            }
            .buttonStyle(.plain).onHover { over = $0 }
        }
    }

    @ViewBuilder private func beside(_ server: Server, _ metrics: API.Metrics?) -> some View {
        let measured = model.jobs.last("disk-space", on: name), folders = measured?.result.value?.items ?? []
        if server.health != .offline {
            Part(title: "Largest folders") {
                if measured?.result.state.isOver == false { ProgressView().controlSize(.small) }
                else if folders.isEmpty { Button("Measure") { model.jobs.ask("disk-space", on: [name], in: model) }.buttonStyle(.normal) }
                ForEach(folders.prefix(5)) { item in
                    Button { browser.wanted = item.folder == false ? (item.path as NSString).deletingLastPathComponent : item.path; model.part = .files } label: { Fact(name: item.path, value: item.bytes.size, code: true).contentShape(Rectangle()) }.buttonStyle(.plain)
                }
            }
        }
        Part(title: "Server") { ServerFacts(server: server, row: detail?.server, ports: detail?.record?.openPorts ?? []) }
        Part(title: "Group and tags") {
            Fact(name: "Group", value: GroupTag(server.tags)?.name ?? "None")
            ForEach(server.tags.sorted { $0.key < $1.key }, id: \.key) { Fact(name: $0.key, value: $0.value, code: true) }
            Button("Change") { model.tagging = server }.buttonStyle(.normal).padding(.top, 6)
        }
        let events = (detail?.events ?? []).suffix(6).reversed()
        if !events.isEmpty { Part(title: "Recent") { ForEach(Array(events.enumerated()), id: \.offset) { _, event in
                Noted(title: event.title, detail: event.kind == "exec" ? "" : event.detail, time: model.ago(event.at))
            } } }
    }

    private func amount(_ used: Int64?, _ total: Int64?) -> String? {
        guard let used, let total, total > 0 else { return nil }
        return "\(used.size) of \(total.size)"
    }
    private func shares(_ percents: [Double?]?) -> [Double?]? { percents.map { $0.map { $0.map { $0 / 100 } } } }
    private func demo(_ seed: UInt64, _ base: Double?, _ swing: Double) -> [Double?] { model.isDemo ? Demo.wave(seed: seed, base: base ?? 0, swing: swing) : [] }
}

/// One reading over a day: the figure, what it is of, and its course against its
/// limit.
private struct Reading: View {
    var title: String
    var value: Double?
    var about: String
    var series: [Double?]
    var limit: Feature.Limits.Limit

    var body: some View {
        let tint = limit.tint(value)
        VStack(alignment: .leading, spacing: 0) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                Text(title).fontWeight(.medium)
                Text(value?.percent ?? "–").font(.sized(17, .semibold)).tracking(-0.3).monospacedDigit().foregroundStyle(tint ?? Ink.text)
                Text(about).foregroundStyle(Ink.text3)
            }
            .font(.reading).lineLimit(1)
            Spark(series: series, tint: tint ?? Ink.text2, filled: true, limit: tint == nil ? nil : limit.warning / 100, ruled: true).moves(.value, series).frame(height: 96).padding(.top, 9)
            HStack { Text("24 h ago"); Spacer(); Text("12 h"); Spacer(); Text("now") }.font(.sized(11)).foregroundStyle(Ink.text3).padding(.top, 5)
        }
        .padding(.horizontal, Metrics.edge).padding(.top, 14).padding(.bottom, 11).frame(maxWidth: .infinity, alignment: .leading).accessibilityElement(children: .combine)
    }
}

/// A service with its sign and what can be done with it.
struct ServiceLine: View {
    @Environment(AppModel.self) private var model
    var server: String
    var service: API.Service

    var body: some View {
        let busy = model.jobs.active.contains { $0.task == "service" && $0.params?["unit"] == service.name && $0.result(for: server)?.state.isOver == false }
        Line {
            Sign(kind: service.failed ? .failed : service.isRunning ? .fine : .waiting).padding(.trailing, 9)
            Text(service.title).fontWeight(.medium).frame(minWidth: 80, idealWidth: 190, maxWidth: 190, alignment: .leading).help(service.name)
            Text(service.failed ? "Failed" : service.isRunning ? service.description ?? "Running" : "Not running").foregroundStyle(service.failed ? Ink.red : Ink.text2)
            Spacer(minLength: 12)
            if busy { ProgressView().controlSize(.small) } else if model.jobs.can("service", [model.server(server)].compactMap(\.self)) {
                if service.isRunning { Button("Stop") { ask("stop") }.buttonStyle(.quiet) }
                Button(service.isRunning ? "Restart" : "Start") { ask(service.isRunning ? "restart" : "start") }.buttonStyle(Press(kind: service.failed ? .normal : .quiet))
            }
        }
    }

    private func ask(_ action: String) { model.jobs.ask("service", on: [server], with: ["unit": service.name, "action": action], in: model) }
}

/// Above the pages of a server: all of them, and the way back to the first.
struct ServerBar: View {
    @Environment(AppModel.self) private var model
    var parts: [(value: AppModel.Part, title: String, count: Int)]
    /// Above two servers the first page is one of them like the others.
    var whole = false
    var body: some View {
        ScrollView(.horizontal) {
            HStack(spacing: 6) {
                ForEach(parts, id: \.value) { part in
                    let here = part.value == model.part
                    Button { model.part = part.value } label: {
                        HStack(spacing: 7) { if part.value == .overview, !whole { Image(systemName: "chevron.left").font(.sized(11, .semibold)) }; Text(part.title); if part.count > 0 { Text("\(part.count)").foregroundStyle(Ink.amber) } }
                            .font(.sized(14, here ? .semibold : .regular)).foregroundStyle(here ? Ink.text : Ink.text2).padding(.horizontal, 14).frame(height: 34 * Metrics.zoom).background(here ? Ink.picked : .clear, in: Capsule()).contentShape(Capsule())
                    }
                    .buttonStyle(.plain).accessibilityAddTraits(here ? .isSelected : [])
                }
            }
            .padding(.horizontal, Metrics.edge - 6).padding(.vertical, 12)
        }
        .scrollIndicators(.never).overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
    }
}
