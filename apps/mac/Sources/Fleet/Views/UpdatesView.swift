// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Which servers have updates, and the button that installs them.
struct UpdatesView: View {
    @Environment(AppModel.self) private var model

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
        Page {
            if model.jobs.offer("check-updates") == nil {
                PageHeader(title: "Updates need a newer Fleet", subtitle: "Update the Fleet controller on this Mac, and they show up here.")
            } else if let last {
                PageHeader(title: title(behind.count, last), subtitle: last.isOver ? "Looked \(model.ago(last.startedAt))" : "Asking \(last.total) servers") {
                    HStack(spacing: 10) {
                        Button("Look again") { look() }.buttonStyle(.glass).disabled(!last.isOver)
                        if !behind.isEmpty { Button("Install all…") { model.jobs.ask("install-updates", on: behind.map(\.server.name), in: model) }.buttonStyle(.glassProminent) }
                    }
                    .controlSize(.large)
                }
                VStack(spacing: 0) {
                    ForEach(rows) { row in
                        line(row)
                        if row.id != rows.last?.id { Divider().padding(.leading, 78) }
                    }
                }
                .modifier(Frame())
            } else {
                PageHeader(title: "Which servers have updates?", subtitle: "Fleet asks each of them. Nothing is installed until you say so.")
                Stage {
                    VStack(spacing: 20) {
                        Image(systemName: "arrow.down.circle").font(.system(size: 46, weight: .light)).foregroundStyle(Glow.accent)
                        Button { look() } label: { Text("Look for updates").fontWeight(.semibold).foregroundStyle(Glow.onAccent).padding(.horizontal, 10) }
                            .buttonStyle(.glassProminent).tint(Glow.accent).controlSize(.extraLarge).disabled(model.servers.isEmpty)
                    }
                    .frame(maxWidth: .infinity).padding(.vertical, 96)
                }
            }
        }
    }

    private func look() { model.jobs.ask("check-updates", on: model.servers.filter { $0.health != .offline }.map(\.name), in: model) }

    private func title(_ behind: Int, _ last: Job.Run) -> String {
        if behind == 0 { return last.isOver ? "Everything is up to date" : "Looking for updates" }
        return behind == 1 ? "One server has updates" : "\(AppModel.spelled(behind)) servers have updates"
    }

    private func line(_ row: Row) -> some View {
        let result = row.installed ?? row.found
        return HStack(spacing: 16) {
            badge(row, result).frame(width: 44, height: 44)
            VStack(alignment: .leading, spacing: 3) {
                HStack(spacing: 8) {
                    Button(row.server.name) { model.open(row.server.name) }.buttonStyle(.plain).font(.system(size: 15, weight: .semibold))
                    Text(row.server.system).font(.system(size: 13)).foregroundStyle(Ink.text3)
                }
                Text(sentence(row, result)).font(.system(size: 13)).foregroundStyle(result?.state == .failed ? Ink.red : Ink.text2).lineLimit(1).truncationMode(.tail)
            }
            Spacer(minLength: 20)
            if row.restart, row.installed?.state.isOver != false { Button("Restart to finish…") { model.jobs.ask("restart", on: [row.server.name], in: model) }.buttonStyle(.glass) }
            if row.installed?.state.isOver == false { ProgressView().controlSize(.small) } else if row.count > 0 { Button("Install…") { model.jobs.ask("install-updates", on: [row.server.name], in: model) }.buttonStyle(.glass) }
        }
        .controlSize(.large).padding(.horizontal, 18).padding(.vertical, 14)
    }

    @ViewBuilder private func badge(_ row: Row, _ result: Job.Result?) -> some View {
        let shape = RoundedRectangle(cornerRadius: 12, style: .continuous), urgent = row.security > 0
        if row.count > 0 {
            Text(row.count > 999 ? "999+" : "\(row.count)").font(.system(size: 17, weight: .semibold)).monospacedDigit().minimumScaleFactor(0.6).foregroundStyle(urgent ? Ink.red : Ink.accent)
                .frame(maxWidth: .infinity, maxHeight: .infinity).background((urgent ? Ink.red : Ink.accent).opacity(0.14), in: shape)
        } else {
            StateSign(state: result?.state ?? .pending).scaleEffect(1.15).frame(maxWidth: .infinity, maxHeight: .infinity).background(Ink.text.opacity(0.05), in: shape)
        }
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
