// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Charts
import FleetKit
import SwiftUI

struct ServerView: View {
    @Environment(AppModel.self) private var model
    var name: String
    @State private var tool = Tool.workbench

    enum Tool: String, CaseIterable { case workbench = "Files and terminal", services = "Services", logs = "Logs", firewall = "Firewall" }

    var body: some View {
        if let server = model.server(name) {
            Page {
                Stage { front(of: server) }
                HStack(spacing: 16) {
                    MeterPanel(title: "Processor", value: server.cpu, series: server.cpuHistory, tint: Ink.accent)
                    MeterPanel(title: "Memory", value: server.memory, series: Demo.wave(seed: 21, base: server.memory ?? 0, swing: 0.02), tint: Ink.accent)
                    MeterPanel(title: "Disk", value: server.disk, series: model.insight(for: name)?.series.compactMap(\.self) ?? Demo.wave(seed: 9, base: server.disk ?? 0, swing: 0.002), tint: (server.disk ?? 0) > 0.85 ? Ink.red : Ink.accent)
                }
                Picker("Tool", selection: $tool) {
                    ForEach(Tool.allCases, id: \.self) { Text($0.rawValue).tag($0) }
                }
                .pickerStyle(.segmented).labelsHidden().controlSize(.large).fixedSize()
                HStack(spacing: 16) {
                    FilesPanel(path: "/var/log/postgresql", entries: Demo.logFiles)
                    TerminalPanel(server: name)
                }
                .frame(height: 452)
            }
            .navigationTitle(name)
        } else {
            ContentUnavailableView("No server named \(name)", systemImage: "server.rack")
        }
    }

    private func front(of server: Server) -> some View {
        HStack(alignment: .center, spacing: 36) {
            HStack(alignment: .firstTextBaseline, spacing: 16) {
                Light(health: server.health, size: 12).alignmentGuide(.firstTextBaseline) { $0[.bottom] - 1 }
                VStack(alignment: .leading, spacing: 6) {
                    Text(server.name).font(.unit(34, .semibold)).tracking(-0.8)
                    Text("\(server.system), up \(server.uptime), \(server.group)").font(.system(size: 14)).foregroundStyle(Glow.text2)
                }
            }
            Spacer(minLength: 20)
            VStack(alignment: .trailing, spacing: 8) {
                Slats(value: server.cpu ?? 0, count: 56).frame(width: 420, height: 44)
                Text("Processor \((server.cpu ?? 0).percent), 8 cores").font(.unit(12)).foregroundStyle(Glow.text3)
            }
        }
        .padding(.horizontal, 30).padding(.vertical, 28)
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
        }
        .panel(padding: 18)
    }
}

struct FilesPanel: View {
    var path: String
    var entries: [FileEntry]
    @State private var selection: Set<String> = Set(Demo.logFiles.prefix(5).map(\.name))

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 6) {
                ForEach(Array(path.split(separator: "/").enumerated()), id: \.offset) { index, part in
                    if index > 0 { Image(systemName: "chevron.right").font(.system(size: 9, weight: .semibold)).foregroundStyle(Ink.text3) }
                    Text(part).font(.system(size: 13, weight: index == path.split(separator: "/").count - 1 ? .semibold : .regular))
                }
                Spacer()
            }
            .padding(.horizontal, 16).frame(height: 44)
            Table(entries, selection: $selection) {
                TableColumn("Name") { entry in
                    Label(entry.name, systemImage: entry.isFolder ? "folder.fill" : "doc.text").font(.unit(12.5))
                }
                TableColumn("Size") { Text($0.size, format: .byteCount(style: .file)).monospacedDigit() }.width(80).alignment(.trailing)
                TableColumn("Changed") { Text($0.changed).foregroundStyle(.secondary) }.width(90).alignment(.trailing)
            }
            .scrollContentBackground(.hidden)
            Divider()
            HStack(spacing: 8) {
                Text(summary).font(.system(size: 13, weight: .medium))
                Spacer()
                Button("Compress") {}
                Button("Delete…", role: .destructive) {}
            }
            .controlSize(.large).padding(.horizontal, 16).frame(height: 56)
        }
        .background(Ink.panel, in: RoundedRectangle(cornerRadius: Metrics.panel, style: .continuous))
        .clipShape(RoundedRectangle(cornerRadius: Metrics.panel, style: .continuous))
        .overlay { RoundedRectangle(cornerRadius: Metrics.panel, style: .continuous).strokeBorder(Ink.line) }
    }

    private var summary: String {
        let chosen = entries.filter { selection.contains($0.name) }
        guard !chosen.isEmpty else { return "\(entries.count) items" }
        return "\(chosen.count) selected, \(chosen.reduce(0) { $0 + $1.size }.formatted(.byteCount(style: .file)))"
    }
}
