// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct ServerView: View {
    @Environment(AppModel.self) private var model
    var name: String
    @State private var browser: Browser
    @State private var day: API.History.Row?
    @State private var detail: API.ServerDetail?
    @State private var services: [API.Service]?
    @State private var narrow = false

    init(name: String) {
        self.name = name
        _browser = State(initialValue: Browser(server: name))
    }

    var body: some View {
        @Bindable var model = model
        if let server = model.server(name) {
            Page(spacing: 24) {
                HStack(spacing: 20) {
                    Machine(tone: model.tone(name), width: 112, lit: server.health != .offline, glows: true).padding(.leading, -4)
                    VStack(alignment: .leading, spacing: 6) {
                        Text(server.name).font(.statement).tracking(-1.4).lineLimit(1).minimumScaleFactor(0.6).accessibilityAddTraits(.isHeader)
                        Text(about(server)).font(.system(size: 15)).foregroundStyle(server.health == .offline ? Ink.red : Ink.text2).lineLimit(1).textSelection(.enabled)
                    }
                    Spacer(minLength: 12)
                    HStack(spacing: 10) { controls(server) }.fixedSize()
                }
                .frame(height: 104)
                Tabs(options: AppModel.Part.allCases.map { ($0, $0.rawValue) }, chosen: $model.part)
                switch model.part {
                case .overview: overview(server)
                case .files: FilesPanel(browser: browser).frame(height: 560)
                case .services: ServicesPanel(server: name)
                case .logs: LogsPanel(server: name).frame(height: 560)
                case .network: NetworkPanel(server: name, record: detail?.record)
                }
            }
            .onGeometryChange(for: Bool.self) { $0.size.width < 860 } action: { narrow = $0 }
            .navigationTitle(name)
            .task(id: model.jobs.active.count) { // asks again when something was done to them
                guard let client = model.client else { return }
                if let now = try? await client.services(name).services { services = now }
            }
            .task(id: model.history.to) {
                guard let client = model.client else {
                    if model.isDemo { (detail, services) = (Demo.detail, Demo.detail.services) }
                    return
                }
                day = try? await client.history(hours: 24, buckets: 96, server: name).servers.first
                if let now = try? await client.server(name) { detail = now }
            }
        } else {
            ContentUnavailableView("There is no server named \(name)", systemImage: "server.rack")
        }
    }

    private func about(_ server: Server) -> String {
        [server.system, detail?.server.address ?? "", server.health == .offline ? "no answer" : "up \(server.uptime)"].filter { !$0.isEmpty }.joined(separator: "  ·  ")
    }

    @ViewBuilder private func controls(_ server: Server) -> some View {
        if server.health == .offline { Button { model.reconnect(server.name) } label: { Label("Reconnect", systemImage: "arrow.clockwise") }.buttonStyle(.main) }
        let starred = model.starred.contains(name)
        Button { model.star(name) } label: { Image(systemName: starred ? "star.fill" : "star").foregroundStyle(starred ? Ink.amber : Ink.text) }
            .buttonStyle(.pill(.soft, 36)).help(starred ? "Not a favorite any more" : "Show it on the first page").accessibilityLabel(starred ? "Favorite" : "Make it a favorite")
        Menu { ServerActions(names: [server.name]) } label: { Image(systemName: "ellipsis") }
            .menuStyle(.button).buttonStyle(.pill(.soft, 36)).menuIndicator(.hidden).fixedSize().accessibilityLabel("More for \(server.name)")
    }

    private func overview(_ server: Server) -> some View {
        let disk = share(day?.disk) ?? demo(9, server.disk, 0.002), memory = share(day?.memory) ?? demo(21, server.memory, 0.012), cpu = share(day?.cpu) ?? server.cpuHistory
        let metrics = detail?.metrics ?? detail?.server.metrics
        return VStack(alignment: .leading, spacing: 20) {
            if let insight = model.insight(for: name) { note(insight) }
            let columns = narrow ? AnyLayout(VStackLayout(alignment: .leading, spacing: 18)) : AnyLayout(HStackLayout(alignment: .top, spacing: 18))
            columns {
                Reading(title: "Storage", value: server.disk, words: free ?? Course.disk.words(disk), series: disk, tint: Ink.blue, large: true, limit: 0.85, amount: amount(metrics?.diskUsedBytes, metrics?.diskTotalBytes)) {
                    Button { model.part = .files } label: { Label("Explore files", systemImage: "folder") }.buttonStyle(.soft)
                }
                VStack(spacing: 18) {
                    Reading(title: "Processor", value: server.cpu, words: Course.processor.words(cpu), series: cpu, tint: Ink.blue) { EmptyView() }
                    Reading(title: "Memory", value: server.memory, words: amount(metrics?.memoryUsedBytes, metrics?.memoryTotalBytes).map { "\($0.used) of \($0.total)" } ?? Course.memory.words(memory), series: memory, tint: Ink.purple, limit: 0.92) { EmptyView() }
                }
                .frame(maxWidth: narrow ? .infinity : 376)
            }
            columns {
                RunningPanel(server: name, services: services).frame(maxWidth: .infinity, alignment: .topLeading).panel()
                StoragePanel(server: name, metrics: metrics) { browser.wanted = $0; model.part = .files }.frame(maxWidth: .infinity, alignment: .topLeading).panel()
            }
            RecentPanel(events: detail?.events ?? []).panel()
            AboutPanel(server: server, row: detail?.server).panel()
        }
    }

    private func amount(_ used: Int64?, _ total: Int64?) -> (used: String, total: String)? {
        guard let used, let total, total > 0 else { return nil }
        return (used.size, total.size)
    }
    private var free: String? {
        guard let metrics = detail?.metrics ?? detail?.server.metrics, let used = metrics.diskUsedBytes, let total = metrics.diskTotalBytes, total > used else { return nil }
        return "\((total - used).size) free"
    }
    private func share(_ percents: [Double?]?) -> [Double]? { percents.map { $0.compactMap { $0.map { $0 / 100 } } } }
    private func demo(_ seed: UInt64, _ base: Double?, _ swing: Double) -> [Double] {
        model.isDemo ? (seed == 9 ? model.insight(for: name)?.series.compactMap(\.self) : nil) ?? Demo.wave(seed: seed, base: base ?? 0, swing: swing) : []
    }

    private func note(_ insight: Insight) -> some View {
        let tint = insight.kind == .offline || insight.kind == .serviceFailed ? Ink.red : Ink.amber
        return HStack(spacing: 15) {
            Medal(symbol: insight.kind == .offline ? "wifi.slash" : insight.kind == .diskFull ? "internaldrive" : "bell", tint: tint, size: 42)
            VStack(alignment: .leading, spacing: 3) {
                Text(insight.title).font(.system(size: 16, weight: .semibold)).fixedSize(horizontal: false, vertical: true)
                Text(insight.detail).font(.reading).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true)
            }
            Spacer(minLength: 20)
            ForEach(Array(insight.actions.filter { $0.title != "Open \(name)" && $0.id != "reconnect" }.prefix(2).enumerated()), id: \.element) { index, action in
                Button(action.title) { model.act(insight, action) }.buttonStyle(.pill(index == 0 ? .soft : .bare, 34))
            }
        }
        .panel(padding: 18, tint: tint)
    }
}

/// One reading: the figure, a sentence about it, and its last day.
private struct Reading<Trailing: View>: View {
    var title: String
    var value: Double?
    var words: String
    var series: [Double]
    var tint: Color
    /// The one that gets the most room, with hours below its course.
    var large = false
    /// Above this share it is a warning.
    var limit = 1.1
    var amount: (used: String, total: String)?
    @ViewBuilder var trailing: Trailing

    private var trouble: Bool { (value ?? 0) > limit }
    private var ink: Color { trouble ? Ink.amber : tint }

    var body: some View {
        Group { if large { wide } else { small } }.frame(maxWidth: .infinity, alignment: .leading).panel(padding: large ? 24 : 22, tint: large && trouble ? Ink.amber : nil).accessibilityElement(children: .combine)
    }

    private var figure: some View {
        Group {
            if large, let amount {
                Text("\(Text(amount.used).font(.system(size: 36, weight: .semibold)).tracking(-1.1)) \(Text("of \(amount.total)").font(.system(size: 19, weight: .medium)).foregroundStyle(Ink.text2))")
            } else if let value {
                Text("\(Text("\(Int((value * 100).rounded()))").font(.system(size: large ? 36 : 32, weight: .semibold)).tracking(-1.1))\(Text("%").font(.system(size: 19, weight: .medium)).foregroundStyle(Ink.text2))")
            } else { Text("–").font(.system(size: 32, weight: .medium)).foregroundStyle(Ink.text3) }
        }
        .monospacedDigit().contentTransition(.numericText())
    }

    private var wide: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 12) {
                Text(title).font(.heading).tracking(-0.4)
                Spacer()
                if trouble { Label("Above \(limit.percent)", systemImage: "bell").font(.system(size: 13.5, weight: .medium)).foregroundStyle(Ink.amber) }
                trailing
            }
            .frame(height: 34)
            figure.padding(.top, 10)
            Text(words).font(.reading).foregroundStyle(Ink.text2).lineLimit(1).padding(.top, 1)
            if series.count > 1 {
                Curve(series: series, tint: ink, limit: true, ends: true).frame(height: 112).padding(.top, 12)
                HStack { ForEach(["24 hours ago", "18", "12", "6", "now"], id: \.self) { Text($0).frame(maxWidth: $0.count < 3 ? .infinity : nil) } }.font(.system(size: 12, weight: .medium)).foregroundStyle(Ink.text3).padding(.top, 10)
            } else { Spacer(minLength: 0) }
        }
        .frame(minHeight: 252, alignment: .top)
    }

    private var small: some View {
        HStack(alignment: .bottom, spacing: 16) {
            VStack(alignment: .leading, spacing: 2) {
                Text(title).font(.system(size: 14.5, weight: .semibold))
                figure
                Text(words).font(.system(size: 13.5)).foregroundStyle(Ink.text2).lineLimit(1)
            }
            Spacer(minLength: 0)
            if series.count > 1 { Curve(series: series, tint: ink).frame(width: 150, height: 54) }
        }
        .frame(height: 97)
    }
}
