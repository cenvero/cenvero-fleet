// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI
import UniformTypeIdentifiers

/// What the servers are made of, to look up and to take along.
struct MachineTable: View {
    @Environment(AppModel.self) private var model
    var servers: [Server]
    @State private var asking = false

    private struct Row: Identifiable { var server: Server; var machine: Feature.Machine?; var id: String { server.name } }

    var body: some View {
        let machines = Dictionary(model.features.machines.map { ($0.server, $0) }, uniquingKeysWith: { a, _ in a }), rows = servers.map { Row(server: $0, machine: machines[$0.name]) }
        Rows(items: rows, selection: Binding(get: { model.marked.count == 1 ? model.marked.first : nil }, set: { model.marked = $0.map { [$0] } ?? [] }), width: 820, open: { model.open($0.id) }) {
            Columns {
                Text("Name").column(140)
                Text("System").column()
                Text("Processors").column(84, end: true)
                Text("Memory").column(88, end: true)
                Text("Disk").column(96, end: true)
                Text("Address").padding(.leading, 22).column(170)
                Text("Agent").column(74, end: true)
            }
        } cells: { row in
            Sign(row.server.health).padding(.trailing, 9)
            Text(row.server.name).fontWeight(.medium).column(119)
            Text(row.machine.map(\.system).flatMap { $0.isEmpty ? nil : $0 } ?? row.server.system).foregroundStyle(Ink.text2).padding(.trailing, 10).column()
            Text(row.machine?.cpuCount.map(String.init) ?? "–").column(84, end: true)
            Text(row.machine?.memoryBytes?.formatted(.byteCount(style: .memory)) ?? "–").column(88, end: true)
            Text(row.machine?.diskBytes?.size ?? "–").column(96, end: true)
            Text(row.machine?.addresses.first ?? "–").font(.code()).foregroundStyle(Ink.text2).help(row.machine?.addresses.joined(separator: "\n") ?? "").textSelection(.enabled).padding(.leading, 22).column(170)
            Text(row.machine?.agentVersion ?? "–").font(.code()).foregroundStyle(Ink.text3).column(74, end: true)
        }
    }

    /// Saves the table as a file.
    static func save(_ format: String, _ model: AppModel) {
        guard let client = model.client else { return }
        let panel = NSSavePanel()
        panel.nameFieldStringValue = "servers.\(format)"
        panel.allowedContentTypes = [format == "csv" ? .commaSeparatedText : .json]
        guard panel.runModal() == .OK, let file = panel.url else { return }
        model.attempt("Saved as \(file.lastPathComponent)") { try await client.machinesFile(format).write(to: file, options: .atomic) }
    }
}
