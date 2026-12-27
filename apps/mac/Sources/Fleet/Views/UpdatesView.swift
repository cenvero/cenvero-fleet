// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Which servers have updates, and the button that installs them.
struct UpdatesView: View {
    @Environment(AppModel.self) private var model
    @State private var selected: String?

    private struct Row: Identifiable {
        var id: String { server.name }
        var server: Server
        var found: Job.Result?
        /// The last installation, when it is newer than what was found.
        var installed: Job.Result?
        var count: Int { installed?.state == .done ? 0 : found?.value?.count ?? 0 }
        var security: Int { installed?.state == .done ? 0 : found?.value?.security ?? 0 }
        var restart: Bool { (installed?.state == .done ? installed : found)?.value?.restartNeeded == true }
    }

    private var rows: [Row] {
        model.servers.map { server -> Row in
            let found = model.jobs.last("check-updates", on: server.name), installed = model.jobs.last("install-updates", on: server.name)
            let newer = installed.map { $0.run.startedAt > (found?.run.startedAt ?? .distantPast) } == true
            return Row(server: server, found: found?.result, installed: newer ? installed?.result : nil)
        }
        .sorted { ($1.security, $1.count, $0.server.name) < ($0.security, $0.count, $1.server.name) }
    }

    private var active: Job.Run? { model.jobs.active.first { $0.task == "install-updates" } }

    var body: some View {
        let all = rows, current = active
        let names = current?.results?.map(\.server) ?? []
        let chosen = names.compactMap { name in all.first { $0.id == name } }
        let others = all.filter { !names.contains($0.id) && (current == nil || $0.found != nil) }
        let first = chosen.first { $0.installed?.state == .running } ?? chosen.first ?? others.first
        WorkSplit(beside: selected != nil, close: { selected = nil }) {
            if model.jobs.offer("check-updates") == nil {
                Beginning(title: "Updates unavailable", text: "Update the Fleet controller on this Mac") { Button("Settings") { model.settings() }.buttonStyle(.normal) }
            } else if let last = model.jobs.last("check-updates") {
                table(chosen, others, last)
                if active == nil, let agents = model.features.agents, agents.agents.contains(where: { $0.state != "current" && $0.state != "newer" && $0.state != "unknown" }) {
                    Ink.line.frame(height: 1)
                    AgentsNote(agents: agents).padding(Metrics.edge).frame(maxWidth: 620, alignment: .leading).frame(maxWidth: .infinity, alignment: .leading)
                }
            } else {
                Beginning(title: "No update check yet", text: "Check which updates are available on each server") {
                    Button("Look for updates") { look() }.buttonStyle(model.primary).disabled(model.servers.isEmpty)
                }
            }
        } details: {
            if let row = all.first(where: { $0.id == selected }) ?? first, model.jobs.last("check-updates") != nil {
                details(row, others)
            }
        }.onChange(of: first?.id) { if current != nil { selected = nil } }
    }

    private func table(_ chosen: [Row], _ others: [Row], _ last: Job.Run) -> some View {
        let section = chosen.isEmpty ? nil : others.first.map { ($0.id, "Other servers", others.count) }
        let started = chosen.count { $0.installed?.state != .pending }
        return Rows(items: chosen + others, selection: $selected, width: 720, open: { model.open($0.id) }, section: section) {
            if !chosen.isEmpty {
                Head(text: "Installing", more: "\(started) of \(chosen.count) servers\(active?.atOnce == 1 ? ", one after the other" : "")", height: 54) {
                    if let active, active.canStop {
                        let running = active.results?.filter { $0.state == .running } ?? []
                        Button(running.count == 1 ? "Stop after \(running[0].server)" : "Stop") { model.jobs.stop(active, in: model) }.buttonStyle(.normal).help("Those that have not begun are left alone")
                    }
                }
            }
            else {
                Head(text: last.isOver ? "Available updates" : "Looking for updates", more: model.ago(last.startedAt), height: 48) {
                    Button("Look again") { look() }.buttonStyle(.quiet).disabled(!last.isOver)
                    let ready = others.filter { $0.count > 0 && $0.installed?.state.isOver != false }.map(\.id)
                    if last.isOver, !ready.isEmpty { Button("Install all") { model.jobs.ask("install-updates", on: ready, in: model) }.buttonStyle(model.primary) }
                }
            }
            Ink.line.frame(height: 1)
            Columns {
                Text("Server").column(190)
                Text(chosen.isEmpty ? "What is ready" : "How far it is").column()
            }
        } cells: { row in line(row, chosen.contains { $0.id == row.id }) }
    }

    @ViewBuilder private func line(_ row: Row, _ chosen: Bool) -> some View {
        let result = row.installed ?? row.found
        let count = chosen ? row.found?.value?.count ?? row.count : row.count
        let security = chosen ? row.found?.value?.security ?? row.security : row.security
        let failed = result?.state == .failed || result?.state == .refused || row.server.health == .offline
        let state = result?.state
        let sign: Sign.Kind = failed ? .failed : state == .running ? .running : state == .pending ? .waiting : chosen && state == .done ? .done : .fine
        HStack(spacing: 9) { Sign(kind: sign); Text(row.id).fontWeight(.medium) }.column(190)
        let ready = count == 0 ? "" : ([count == 1 ? "1 update" : "\(count) updates", security > 0 ? "\(security) for security" : "", row.restart ? "needs a restart" : ""].filter { !$0.isEmpty }.joined(separator: ", "))
        HStack(spacing: 8) {
            if state == .running, let progress = result?.progress { Track(value: progress, width: 120) }
            let said = stateText(row, result)
            Text(!chosen && said == "Available" ? ready : said).help(ready).foregroundStyle(failed ? Ink.red : chosen && state != .pending ? Ink.text : Ink.text3)
        }.column()
    }

    private func stateText(_ row: Row, _ result: Job.Result?) -> String {
        guard let result else { return row.server.health == .offline ? "Unreachable" : "Not asked yet" }
        if result.state == .done && row.installed == nil { return row.count == 0 ? "Up to date" : active == nil ? "Available" : "Not chosen" }
        if let summary = result.summary, !summary.isEmpty { return summary }
        return result.state == .pending ? "Waiting for its turn" : result.state.rawValue.capitalized
    }

    @ViewBuilder private func details(_ row: Row, _ others: [Row]) -> some View {
        let names = (row.found?.value?.names ?? []).filter { !$0.isEmpty }
        let behind = others.filter { $0.count > 0 && $0.installed?.state.isOver != false }.map(\.id)
        Text(row.id).font(.title).padding(.bottom, 12)
        if let active, active.atOnce == 1, names.isEmpty == false { Text("Fleet looks at each server after its updates. If something is wrong, the next one waits").foregroundStyle(Ink.text2).padding(.bottom, 14) }
        Part(title: "What is ready") {
            let versions = Dictionary((row.found?.value?.packages ?? []).map { ($0.name, $0.version ?? "") }, uniquingKeysWith: { a, _ in a })
            ForEach(names, id: \.self) { name in Fact(name: name, value: versions[name] ?? "", code: true) }
            if row.count > names.count { Text("\(row.count - names.count) more").foregroundStyle(Ink.text2) }
            if let detail = (row.installed ?? row.found)?.details { Text(detail).font(.code()).textSelection(.enabled) }
        }
        VStack(alignment: .leading, spacing: 8) {
            if row.installed?.state.isOver != false {
                if row.restart { Button("Restart to finish") { model.jobs.ask("restart", on: [row.id], in: model) }.buttonStyle(.normal) }
                if row.count > 0 { Button("Install on \(row.id)") { model.jobs.ask("install-updates", on: [row.id], in: model) }.buttonStyle(.normal) }
            }
            if active != nil, !behind.isEmpty {
                Button("Install on \(behind.count) other servers") {
                    model.jobs.ask("install-updates", on: behind, in: model)
                }.buttonStyle(.normal)
            }
            if active != nil { Button("Look again") { look() }.buttonStyle(.quiet).disabled(model.jobs.last("check-updates")?.isOver == false) }
        }
    }

    private func look() { model.jobs.ask("check-updates", on: model.servers.filter { $0.health != .offline }.map(\.name), in: model) }
}

/// Fleet's own programs on the servers, when some are older than Fleet itself.
private struct AgentsNote: View {
    @Environment(AppModel.self) private var model
    var agents: Feature.Agents
    @State private var request = WorkRequest()
    @State private var said: String?

    var body: some View {
        let old = agents.agents.filter { $0.state == "old" }, waiting = agents.agents.filter { $0.state == "waiting" }
        VStack(alignment: .leading, spacing: 7) {
            Ink.line.frame(height: 1).padding(.vertical, 9)
            Text("Fleet’s own agents").font(.label).foregroundStyle(Ink.text3)
            if !old.isEmpty {
                Text("\(old.count == 1 ? "One server has" : "\(old.count) servers have") an older agent than Fleet \(agents.version)").foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
                Button("Update \(old.count == 1 ? "it" : "them")") {
                    let names = old.filter { $0.offline != true }.map(\.server)
                    request.send(model) { client, confirmed in
                        let id = try await client.updateAgents(names, confirmed: confirmed)
                        try await client.stages("/api/app/agents/stream", id) { said = $0.summary }
                        try await model.features.refresh(["agents"])
                    }
                }.buttonStyle(.normal).disabled(request.busy || old.allSatisfy { $0.offline == true })
            }
            if !waiting.isEmpty { Text("\(waiting.map(\.server).joined(separator: ", ")): the new agent is there and begins with the next restart").foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true) }
            if request.busy, let said { HStack(spacing: 8) { ProgressView().controlSize(.small); Text(said).foregroundStyle(Ink.text2) } }
            if !request.busy { WorkStatus(request: request) } else if request.retry != nil { WorkStatus(request: request) }
        }
        .font(.reading)
    }
}
