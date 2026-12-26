// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Charts
import FleetKit
import SwiftUI

struct ServerView: View {
    @Environment(AppModel.self) private var model
    var name: String
    @State private var browser: Browser
    @State private var day: API.History.Row?
    @State private var detail: API.ServerDetail?
    @State private var services: [API.Service]?

    init(name: String) {
        self.name = name
        _browser = State(initialValue: Browser(server: name))
    }

    var body: some View {
        @Bindable var model = model
        if let server = model.server(name) {
            Page {
                Stage { front(of: server) }
                if let insight = model.insight(for: name), !model.isDemo { note(insight) }
                Picker("Part", selection: $model.part) { ForEach(AppModel.Part.allCases, id: \.self) { Text($0.rawValue).tag($0) } }
                    .pickerStyle(.segmented).labelsHidden().controlSize(.large).fixedSize()
                switch model.part {
                case .overview: overview(server)
                case .files: FilesPanel(browser: browser).frame(height: 560)
                case .services: ServicesPanel(server: name).frame(height: 560)
                case .logs: LogsPanel(server: name).frame(height: 560)
                case .network: NetworkPanel(server: name, record: detail?.record)
                }
            }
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

    private func overview(_ server: Server) -> some View {
        VStack(alignment: .leading, spacing: 16) {
            HStack(spacing: 16) {
                MeterPanel(title: "Processor", value: server.cpu, series: share(day?.cpu) ?? server.cpuHistory, tint: Ink.accent)
                MeterPanel(title: "Memory", value: server.memory, series: share(day?.memory) ?? demo(21, server.memory, 0.02), tint: (server.memory ?? 0) > 0.92 ? Ink.red : Ink.accent)
                MeterPanel(title: "Disk", value: server.disk, series: share(day?.disk) ?? demo(9, server.disk, 0.002), tint: (server.disk ?? 0) > 0.85 ? Ink.red : Ink.accent)
            }
            HStack(alignment: .top, spacing: 16) {
                VStack(spacing: 16) {
                    RunningPanel(server: name, services: services)
                    RecentPanel(events: detail?.events ?? [])
                }
                VStack(spacing: 16) {
                    StoragePanel(server: name, metrics: detail?.metrics ?? detail?.server.metrics) { browser.wanted = $0; model.part = .files }
                    AboutPanel(server: server, row: detail?.server)
                }
            }
        }
    }

    private func share(_ percents: [Double?]?) -> [Double]? { percents.map { $0.compactMap { $0.map { $0 / 100 } } } }
    private func demo(_ seed: UInt64, _ base: Double?, _ swing: Double) -> [Double] {
        model.isDemo ? (seed == 9 ? model.insight(for: name)?.series.compactMap(\.self) : nil) ?? Demo.wave(seed: seed, base: base ?? 0, swing: swing) : []
    }

    private func front(of server: Server) -> some View {
        HStack(alignment: .center, spacing: 36) {
            HStack(alignment: .firstTextBaseline, spacing: 16) {
                Light(health: server.health, size: 12).alignmentGuide(.firstTextBaseline) { $0[.bottom] - 1 }
                VStack(alignment: .leading, spacing: 6) {
                    Text(server.name).font(.system(size: 34, weight: .semibold)).tracking(-0.8).textSelection(.enabled)
                    Text(server.health == .offline ? "\(server.system), \(server.doing.lowercased())" : "\(server.system), up \(server.uptime), \(server.group)")
                        .font(.system(size: 14)).foregroundStyle(Glow.text2)
                }
            }
            Spacer(minLength: 20)
            if server.health != .offline { Slats(value: server.cpu ?? 0, count: 40).frame(width: 260, height: 40).animation(.smooth, value: server.cpu) }
            HStack(spacing: 10) {
                if server.health == .offline {
                    Button("Try to reconnect") { model.reconnect(server.name) }.buttonStyle(PlateButton(prominent: true))
                } else if server.hasTerminal {
                    Button { model.openTerminal(server.name) } label: { Label("Terminal", systemImage: "apple.terminal") }.buttonStyle(PlateButton()).help("Opens a terminal in a window of its own")
                }
                Menu { ServerActions(names: [server.name]) } label: { Image(systemName: "ellipsis").font(.system(size: 14, weight: .semibold)).frame(width: 28, height: 28).background(.white.opacity(0.12), in: Circle()) }
                    .menuStyle(.borderlessButton).menuIndicator(.hidden).fixedSize().accessibilityLabel("More for \(server.name)")
            }
        }
        .padding(.horizontal, 30).padding(.vertical, 28)
    }

    private func note(_ insight: Insight) -> some View {
        HStack(spacing: 14) {
            Image(systemName: "exclamationmark.triangle.fill").font(.system(size: 17)).foregroundStyle(Ink.red)
            VStack(alignment: .leading, spacing: 2) {
                Text(insight.title).font(.system(size: 14, weight: .semibold))
                Text(insight.detail).font(.system(size: 13)).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true)
            }
            Spacer()
            ForEach(insight.actions.filter { $0.title != "Open \(name)" }, id: \.self) { action in
                Button(action.title) { model.act(insight, action) }.buttonStyle(.glass)
            }
        }
        .panel(padding: 16)
    }
}

/// One reading with its last day.
struct MeterPanel: View {
    var title: String
    var value: Double?
    var series: [Double]
    var tint: Color

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(alignment: .firstTextBaseline) {
                Text(title).font(.system(size: 13, weight: .medium)).foregroundStyle(Ink.text2)
                Spacer()
                Text(value?.percent ?? "–").font(.system(size: 24, weight: .semibold)).monospacedDigit().tracking(-0.5)
                    .foregroundStyle(tint == Ink.red ? Ink.red : Ink.text).contentTransition(.numericText())
            }
            Chart(Array(series.enumerated()), id: \.offset) { index, value in
                AreaMark(x: .value("Time", index), y: .value(title, value))
                    .foregroundStyle(LinearGradient(colors: [tint.opacity(0.30), tint.opacity(0.01)], startPoint: .top, endPoint: .bottom))
                LineMark(x: .value("Time", index), y: .value(title, value))
                    .foregroundStyle(tint).lineStyle(StrokeStyle(lineWidth: 1.8, lineCap: .round, lineJoin: .round))
            }
            .chartXAxis(.hidden).chartYAxis(.hidden).chartYScale(domain: 0...1)
            .frame(height: 62)
            .overlay { if series.count < 2 { Text(value == nil ? "No reading" : "The curve starts with the next readings").font(.system(size: 12)).foregroundStyle(Ink.text3) } }
            .accessibilityLabel("\(title) in the last 24 hours, now \(value?.percent ?? "unknown")")
        }
        .panel(padding: 18)
    }
}

/// A panel whose content reaches its edges.
struct Frame: ViewModifier {
    func body(content: Content) -> some View {
        let shape = RoundedRectangle(cornerRadius: Metrics.panel, style: .continuous)
        content.background(Ink.panel, in: shape).clipShape(shape).overlay { shape.strokeBorder(Ink.line) }
    }
}
