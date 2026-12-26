// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Charts
import FleetKit
import SwiftUI

struct ServerView: View {
    @Environment(AppModel.self) private var model
    var name: String
    @State private var tool = Tool.workbench
    @State private var day: API.History.Row?

    enum Tool: String, CaseIterable { case workbench = "Files and terminal", services = "Services", logs = "Logs" }

    var body: some View {
        if let server = model.server(name) {
            Page {
                Stage { front(of: server) }
                if let insight = model.insight(for: name), !model.isDemo { note(insight) }
                HStack(spacing: 16) {
                    MeterPanel(title: "Processor", value: server.cpu, series: share(day?.cpu) ?? server.cpuHistory, tint: Ink.accent)
                    MeterPanel(title: "Memory", value: server.memory, series: share(day?.memory) ?? demo(21, server.memory, 0.02), tint: (server.memory ?? 0) > 0.92 ? Ink.red : Ink.accent)
                    MeterPanel(title: "Disk", value: server.disk, series: share(day?.disk) ?? demo(9, server.disk, 0.002), tint: (server.disk ?? 0) > 0.85 ? Ink.red : Ink.accent)
                }
                Picker("Tool", selection: $tool) { ForEach(Tool.allCases, id: \.self) { Text($0.rawValue).tag($0) } }
                    .pickerStyle(.segmented).labelsHidden().controlSize(.large).fixedSize()
                Group {
                    switch tool {
                    case .workbench:
                        HStack(spacing: 16) {
                            FilesPanel(server: name)
                            TerminalPanel(server: name)
                        }
                    case .services: ServicesPanel(server: name)
                    case .logs: LogsPanel(server: name)
                    }
                }
                .frame(height: 468)
            }
            .navigationTitle(name)
            .task(id: model.history.to) {
                guard let client = model.client else { return }
                day = try? await client.history(hours: 24, buckets: 96, server: name).servers.first
            }
        } else {
            ContentUnavailableView("There is no server named \(name)", systemImage: "server.rack")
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
                    Text(server.name).font(.unit(34, .semibold)).tracking(-0.8).textSelection(.enabled)
                    Text(server.health == .offline ? "\(server.system), \(server.doing.lowercased())" : "\(server.system), up \(server.uptime), \(server.group)")
                        .font(.system(size: 14)).foregroundStyle(Glow.text2)
                }
            }
            Spacer(minLength: 20)
            if server.health == .offline {
                Button("Try to reconnect") { model.reconnect(server.name) }.buttonStyle(PlateButton(prominent: true))
            } else {
                VStack(alignment: .trailing, spacing: 8) {
                    Slats(value: server.cpu ?? 0, count: 56).frame(width: 420, height: 44).animation(.smooth, value: server.cpu)
                    Text("Processor \(server.cpu?.percent ?? "unknown")").font(.unit(12)).foregroundStyle(Glow.text3)
                }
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
            ForEach(insight.actions.filter { !["open-files", "open-terminal", "view-logs"].contains($0.id) }, id: \.self) { action in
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
