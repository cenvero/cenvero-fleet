// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Which servers have updates, and the button that installs them.
struct UpdatesView: View {
    @Environment(AppModel.self) private var model
    @State private var all = false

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

    var body: some View {
        let rows = rows, behind = rows.filter { $0.count > 0 }, last = model.jobs.last("check-updates")
        let busy = rows.filter { $0.count == 0 && ($0.installed ?? $0.found)?.state.isOver == false }
        let silent = rows.filter { row in row.count == 0 && !busy.contains { $0.id == row.id } && ((row.installed ?? row.found).map { $0.state != .done } ?? true) }
        let fine = rows.filter { row in row.count == 0 && !busy.contains { $0.id == row.id } && !silent.contains { $0.id == row.id } }
        Page {
            if model.jobs.offer("check-updates") == nil {
                PageHeader(title: "Updates need a newer Fleet", subtitle: "Update the Fleet controller on this Mac, and they show up here.")
            } else if let last {
                PageHeader(title: title(behind.count, last), subtitle: last.isOver ? "Looked \(model.ago(last.startedAt))" : "Asking \(last.total) servers") {
                    Button("Look again") { look() }.buttonStyle(.pill(.soft, 46)).disabled(!last.isOver)
                    if !behind.isEmpty { Button("Install all") { model.jobs.ask("install-updates", on: behind.map(\.server.name), in: model) }.buttonStyle(.main) }
                }
                VStack(alignment: .leading, spacing: 0) {
                    ForEach(behind + busy + silent) { row in
                        line(row)
                        if row.id != (behind + busy + silent).last?.id { Ink.line.frame(height: 1) }
                    }
                    if !fine.isEmpty { summary(fine).padding(.top, behind.isEmpty && busy.isEmpty && silent.isEmpty ? 0 : 38) }
                }
            } else {
                PageHeader(title: "Which servers have updates?", subtitle: "Fleet asks each of them. Nothing is installed until you say so.")
                Button("Look for updates") { look() }.buttonStyle(.pill(.main, 52)).disabled(model.servers.isEmpty)
            }
        }
    }

    /// What is fine takes one line; a click names the servers.
    private func summary(_ fine: [Row]) -> some View {
        VStack(alignment: .leading, spacing: 18) {
            Button { withAnimation(.smooth(duration: 0.2)) { all.toggle() } } label: {
                HStack(spacing: 14) {
                    Light(health: .ok)
                    Text(fine.count == 1 ? "\(fine[0].server.name) is up to date" : "\(Wording.spelled(fine.count)) servers are up to date").font(.system(size: 17)).foregroundStyle(Ink.text2)
                    Image(systemName: "chevron.right").font(.system(size: 12, weight: .semibold)).foregroundStyle(Ink.text3).rotationEffect(.degrees(all ? 90 : 0))
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            if all {
                ForEach(fine.filter(\.restart)) { row in line(row) }
                ServerChips(names: fine.map(\.server.name), limit: 60)
            }
        }
    }

    private func look() { model.jobs.ask("check-updates", on: model.servers.filter { $0.health != .offline }.map(\.name), in: model) }

    private func title(_ behind: Int, _ last: Job.Run) -> String {
        if behind == 0 { return last.isOver ? "Everything is up to date" : "Looking for updates" }
        return behind == 1 ? "One server has updates" : "\(Wording.spelled(behind)) servers have updates"
    }

    private func line(_ row: Row) -> some View {
        let result = row.installed ?? row.found
        return HStack(spacing: 34) {
            Group {
                if row.count > 0 { Text(row.count > 999 ? "999+" : "\(row.count)").font(.system(size: 46, weight: .medium)).tracking(-1.8).monospacedDigit().lineLimit(1).minimumScaleFactor(0.5).foregroundStyle(row.security > 0 ? Ink.red : Ink.accent) }
                else { StateSign(state: result?.state ?? .pending).scaleEffect(1.4) }
            }
            .frame(width: 84, alignment: .trailing)
            VStack(alignment: .leading, spacing: 4) {
                Button(row.server.name) { model.open(row.server.name) }.buttonStyle(.plain).font(.heading).help(row.server.system)
                Text(sentence(row, result)).font(.system(size: 15.5)).foregroundStyle(result?.state == .failed ? Ink.red : Ink.text2).lineLimit(1).truncationMode(.tail)
            }
            Spacer(minLength: 20)
            if row.restart, row.installed?.state.isOver != false { Button("Restart to finish") { model.jobs.ask("restart", on: [row.server.name], in: model) }.buttonStyle(.bare) }
            if row.installed?.state.isOver == false { ProgressView().controlSize(.small) } else if row.count > 0 { Button("Install") { model.jobs.ask("install-updates", on: [row.server.name], in: model) }.buttonStyle(.soft) }
        }
        .frame(height: 104)
    }

    private func sentence(_ row: Row, _ result: Job.Result?) -> String {
        guard let result else { return row.server.health == .offline ? "No answer" : "Not asked yet" }
        guard row.count > 0, let names = result.value?.names, !names.isEmpty else {
            if let summary = result.summary, !summary.isEmpty { return summary }
            return result.state == .pending ? "Waiting for its turn" : result.state == .running ? "Working" : ""
        }
        let shown = names.prefix(3).joined(separator: ", "), rest = row.count - min(3, names.count)
        return (row.security > 0 ? (row.security == row.count ? "All for security: " : "\(row.security) for security: ") : "") + shown + (rest > 0 ? " and \(rest) more" : "")
    }
}
