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
            Page(spacing: 44) {
                PageHeader(title: server.name, subtitle: server.health == .offline ? "\(server.system), no answer" : "\(server.system), running for \(server.uptime)") { controls(server) }
                VStack(alignment: .leading, spacing: 44) {
                    Tabs(options: AppModel.Part.allCases.map { ($0, $0.rawValue) }, chosen: $model.part)
                    switch model.part {
                    case .overview: overview(server)
                    case .files: FilesPanel(browser: browser).frame(height: 600)
                    case .services: ServicesPanel(server: name)
                    case .logs: LogsPanel(server: name).frame(height: 600)
                    case .network: NetworkPanel(server: name, record: detail?.record)
                    }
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

    @ViewBuilder private func controls(_ server: Server) -> some View {
        if server.health == .offline {
            Button("Try to reconnect") { model.reconnect(server.name) }.buttonStyle(.main)
        } else if server.hasTerminal {
            Button { model.openTerminal(server.name) } label: { Label("Terminal", systemImage: "apple.terminal") }.buttonStyle(.pill(.soft, 46)).help("Opens a terminal in a window of its own")
        }
        Menu { ServerActions(names: [server.name]) } label: { Image(systemName: "ellipsis") }
            .menuStyle(.button).buttonStyle(.pill(.soft, 46)).menuIndicator(.hidden).fixedSize().accessibilityLabel("More for \(server.name)")
    }

    private func overview(_ server: Server) -> some View {
        VStack(alignment: .leading, spacing: Metrics.section) {
            if let insight = model.insight(for: name) { note(insight) }
            let readings = narrow ? AnyLayout(VStackLayout(alignment: .leading, spacing: 44)) : AnyLayout(HStackLayout(alignment: .top, spacing: 56))
            let disk = share(day?.disk) ?? demo(9, server.disk, 0.002), memory = share(day?.memory) ?? demo(21, server.memory, 0.012), cpu = share(day?.cpu) ?? server.cpuHistory
            readings {
                Reading(title: "Processor", value: server.cpu, words: Course.processor.words(cpu), series: cpu)
                Reading(title: "Memory", value: server.memory, words: Course.memory.words(memory), series: memory, trouble: (server.memory ?? 0) > 0.92)
                Reading(title: "Disk", value: server.disk, words: free ?? Course.disk.words(disk), series: disk, trouble: (server.disk ?? 0) > 0.85)
            }
            let columns = narrow ? AnyLayout(VStackLayout(alignment: .leading, spacing: Metrics.section)) : AnyLayout(HStackLayout(alignment: .top, spacing: 84))
            columns {
                RunningPanel(server: name, services: services).frame(maxWidth: .infinity, alignment: .leading)
                StoragePanel(server: name, metrics: detail?.metrics ?? detail?.server.metrics) { browser.wanted = $0; model.part = .files }.frame(maxWidth: .infinity, alignment: .leading)
            }
            RecentPanel(events: detail?.events ?? [])
            AboutPanel(server: server, row: detail?.server)
        }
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
        HStack(spacing: 24) {
            VStack(alignment: .leading, spacing: 5) {
                Text(insight.title).font(.heading).fixedSize(horizontal: false, vertical: true)
                Text(insight.detail).font(.reading).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true)
            }
            Spacer(minLength: 20)
            ForEach(Array(insight.actions.filter { $0.title != "Open \(name)" && $0.id != "reconnect" }.prefix(2).enumerated()), id: \.element) { index, action in
                Button(action.title) { model.act(insight, action) }.buttonStyle(.pill(index == 0 ? .hot : .soft, 42))
            }
        }
        .padding(.horizontal, 30).padding(.vertical, 26)
        .background(Ink.red.opacity(0.11), in: RoundedRectangle(cornerRadius: Metrics.tile, style: .continuous))
    }
}

/// One reading: the figure, a sentence about it, and its last day.
private struct Reading: View {
    var title: String
    var value: Double?
    var words: String
    var series: [Double]
    var trouble = false

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text(title).font(.system(size: 16, weight: .medium)).foregroundStyle(Ink.text2)
            if let value {
                Text("\(Text("\(Int((value * 100).rounded()))").font(.system(size: 60, weight: .medium)).tracking(-2.6))\(Text(" %").font(.system(size: 25, weight: .medium)).foregroundStyle(trouble ? Ink.red.opacity(0.7) : Ink.text2))")
                    .monospacedDigit().foregroundStyle(trouble ? Ink.red : Ink.text).contentTransition(.numericText()).padding(.top, 2)
            } else { Text("–").font(.system(size: 60, weight: .medium)).foregroundStyle(Ink.text3) }
            Text(words).font(.reading).foregroundStyle(Ink.text2).lineLimit(1)
            Curve(series: series, tint: trouble ? Ink.red : Ink.accent).frame(height: 96).padding(.top, 20).opacity(series.count > 1 ? 1 : 0)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .combine)
    }
}
