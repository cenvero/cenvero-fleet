// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Which servers have updates, and the button that installs them.
struct UpdatesView: View {
    @Environment(AppModel.self) private var model
    @State private var selected: String?
    @State private var demoRestart = "Ask"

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
        let others = all.filter { !names.contains($0.id) && (!model.isDemo || $0.found != nil) }
        let first = chosen.first { $0.installed?.state == .running } ?? chosen.first ?? others.first
        WorkSplit {
            if model.jobs.offer("check-updates") == nil {
                Beginning(title: "Updates unavailable", text: "Update the Fleet controller on this Mac") { Button("Settings") { model.settings() }.buttonStyle(.normal) }
            } else if let last = model.jobs.last("check-updates") {
                table(chosen, others, last)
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
            if !chosen.isEmpty { Head("Installing", more: "\(started) of \(chosen.count) servers", height: 48) }
            else {
                Head(text: last.isOver ? "Available updates" : "Looking for updates", more: model.ago(last.startedAt), height: 48) {
                    Button("Look again") { look() }.buttonStyle(.normal).disabled(!last.isOver)
                }
            }
            Ink.line.frame(height: 1)
            Columns {
                Text("Server").column(160)
                Text("Updates").column(80, end: true)
                Text("Security").column(90, end: true)
                Text("Restart").padding(.leading, 20).column(110)
                Text("State").column()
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
        HStack(spacing: 9) { Sign(kind: sign); Text(row.id).fontWeight(.medium) }.column(160)
        Text(count == 0 ? "–" : "\(count)").column(80, end: true)
        Text(security == 0 ? "–" : "\(security)").foregroundStyle(security == 0 ? Ink.text3 : Ink.text).column(90, end: true)
        Text(row.restart ? "Yes" : count > 0 ? "No" : "").foregroundStyle(Ink.text2).padding(.leading, 20).column(110)
        HStack(spacing: 8) {
            if state == .running, model.isDemo, let progress = DemoFeatures.installProgress[row.id] {
                Track(value: progress, width: 120)
            }
            Text(stateText(row, result)).foregroundStyle(failed ? Ink.red : chosen && state != .pending ? Ink.text : Ink.text3)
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
        if model.isDemo && active != nil {
            Text("One after the other").font(.title)
            Text("Fleet looks at each server after its updates. If something is wrong, the next one waits.")
                .foregroundStyle(Ink.text2).padding(.top, 3).padding(.bottom, 16)
        } else if let active {
            Text("Installing updates").font(.title)
            Fact(name: "Servers", value: "\(active.total)")
            Track(value: active.progress, width: 120).padding(.bottom, 16)
        }
        Part(title: row.id) {
            ForEach(names, id: \.self) { name in
                Fact(name: name, value: model.isDemo ? DemoFeatures.versions[name] ?? "" : "", code: true)
            }
            if row.count > names.count { Text("\(row.count - names.count) more").foregroundStyle(Ink.text2) }
            if let detail = (row.installed ?? row.found)?.details { Text(detail).font(.code()).textSelection(.enabled) }
        }
        if model.isDemo && active != nil {
            Part(title: "If a restart is needed") {
                Switcher(options: ["Ask", "Restart", "Leave it"].map { ($0, $0) }, chosen: $demoRestart)
            }
        }
        VStack(alignment: .leading, spacing: 8) {
            if let active, active.canStop {
                let running = active.results?.filter { $0.state == .running } ?? []
                let stop = running.count == 1 ? "Stop after \(running[0].server)" : "Stop pending installs"
                Button(stop) { model.jobs.stop(active, in: model) }.buttonStyle(.normal)
            }
            if row.installed?.state.isOver != false {
                if row.restart { Button("Restart to finish") { model.jobs.ask("restart", on: [row.id], in: model) }.buttonStyle(.normal) }
                if row.count > 0 { Button("Install on \(row.id)") { model.jobs.ask("install-updates", on: [row.id], in: model) }.buttonStyle(.normal) }
            }
            if !behind.isEmpty && (!model.isDemo || active == nil || selected != nil) {
                Button(active == nil ? "Install all" : "Install on \(behind.count) other servers") {
                    model.jobs.ask("install-updates", on: behind, in: model)
                }.buttonStyle(active == nil ? model.primary : .normal)
            }
            if active != nil && (!model.isDemo || selected != nil) { Button("Look again") { look() }.buttonStyle(.quiet).disabled(model.jobs.last("check-updates")?.isOver == false) }
        }
    }

    private func look() { model.jobs.ask("check-updates", on: model.servers.filter { $0.health != .offline }.map(\.name), in: model) }
}
