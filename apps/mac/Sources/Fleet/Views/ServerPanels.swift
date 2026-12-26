// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The services that matter here.
struct RunningPanel: View {
    @Environment(AppModel.self) private var model
    var server: String
    /// nil until the server has named them.
    var services: [API.Service]?

    var body: some View {
        let shown = (services ?? []).filter(\.matters).sorted { ($0.failed ? 0 : 1, $0.title.lowercased()) < ($1.failed ? 0 : 1, $1.title.lowercased()) }.prefix(3)
        VStack(alignment: .leading, spacing: 0) {
            SectionTitle(text: "Running here") { Button("All services") { model.part = .services }.buttonStyle(.leads) }
            if services == nil { ProgressView().controlSize(.small) }
            else if shown.isEmpty { Text("No service that needs a look.").font(.reading).foregroundStyle(Ink.text2) }
            ForEach(shown) { ServiceLine(server: server, service: $0) }
        }
    }
}

/// A service with its light and what can be done with it.
struct ServiceLine: View {
    @Environment(AppModel.self) private var model
    var server: String
    var service: API.Service
    @State private var hovering = false

    var body: some View {
        let busy = model.jobs.active.contains { $0.task == "service" && $0.params?["unit"] == service.name && $0.result(for: server)?.state.isOver == false }
        HStack(spacing: 20) {
            Light(health: service.failed ? .attention : service.isRunning ? .ok : .pending)
            VStack(alignment: .leading, spacing: 2) {
                Text(service.title).font(.system(size: 17, weight: .semibold)).lineLimit(1)
                Text(service.failed ? "Has failed" : service.isRunning ? service.description ?? "Running" : "Not running").font(.reading).foregroundStyle(service.failed ? Ink.red : Ink.text2).lineLimit(1)
            }
            Spacer(minLength: 12)
            if busy { ProgressView().controlSize(.small) } else if model.jobs.can("service", [model.server(server)].compactMap(\.self)) {
                HStack(spacing: 10) {
                    if service.isRunning { Button("Stop") { ask("stop") }.buttonStyle(.bare) }
                    Button(service.isRunning ? "Restart" : "Start") { ask(service.isRunning ? "restart" : "start") }.buttonStyle(.soft)
                }
                .opacity(hovering || service.failed ? 1 : 0)
            }
        }
        .frame(height: 72).contentShape(Rectangle()).onHover { hovering = $0 }.animation(.smooth(duration: 0.15), value: hovering)
    }

    private func ask(_ action: String) { model.jobs.ask("service", on: [server], with: ["unit": service.name, "action": action], in: model) }
}

/// How full the disk is, and with what, as one bar.
struct StoragePanel: View {
    @Environment(AppModel.self) private var model
    var server: String
    var metrics: API.Metrics?
    /// Shows a folder.
    var open: (String) -> Void

    private struct Part: Identifiable { var id: String { name }; var name: String; var bytes: Int64; var tint: Color }

    var body: some View {
        let measured = model.jobs.last("disk-space", on: server), items = measured?.result.value?.items ?? []
        let used = metrics?.diskUsedBytes ?? 0, total = metrics?.diskTotalBytes ?? 0, tight = total > 0 && Double(used) / Double(total) > 0.85
        let tints = [tight ? Ink.red : Ink.accent, tight ? Ink.accent : Ink.accent.opacity(0.6), Ink.accent.opacity(tight ? 0.45 : 0.32)]
        let parts = zip(FolderKind.parts(items.map { ($0.path, $0.bytes) }, used: used), tints).map { Part(name: $0.0.name, bytes: $0.0.bytes, tint: $0.1) }
        VStack(alignment: .leading, spacing: 0) {
            SectionTitle(text: "Storage") {
                if measured?.result.state.isOver == false { ProgressView().controlSize(.small) }
                else if items.isEmpty { Button("What takes the space?") { model.jobs.ask("disk-space", on: [server], in: model) }.buttonStyle(.leads) }
                else { Button("Look inside") { open(folder(items)) }.buttonStyle(.leads) }
            }
            if total > 0 {
                Text("\(Text((total - used).size).font(.system(size: 38, weight: .medium)).tracking(-1.1).foregroundStyle(Ink.text)) free of \(total.size)").font(.system(size: 18)).foregroundStyle(Ink.text2)
                GeometryReader { proxy in
                    HStack(spacing: 3) {
                        if parts.isEmpty { Rectangle().fill(tints[0]).frame(width: proxy.size.width * Double(used) / Double(total)) }
                        ForEach(parts) { part in Rectangle().fill(part.tint).frame(width: max(4, proxy.size.width * Double(part.bytes) / Double(total) - 3)) }
                        Spacer(minLength: 0)
                    }
                    .background(Ink.text.opacity(0.08)).clipShape(Capsule())
                }
                .frame(height: 14).padding(.vertical, 22).accessibilityLabel("\((Double(used) / Double(total)).percent) used")
                Flow(spacing: 14) {
                    ForEach(parts) { part in
                        HStack(spacing: 9) {
                            RoundedRectangle(cornerRadius: 4, style: .continuous).fill(part.tint).frame(width: 10, height: 10)
                            Text(part.name).foregroundStyle(Ink.text2)
                            Text(part.bytes.size).fontWeight(.medium)
                        }
                        .font(.reading).padding(.trailing, 14)
                    }
                }
            } else { Text(measured?.result.summary ?? "No reading yet").font(.reading).foregroundStyle(Ink.text2) }
        }
    }

    /// The largest folder, or the one a large file lies in.
    private func folder(_ items: [Job.Value.Item]) -> String {
        guard let first = items.max(by: { $0.bytes < $1.bytes }) else { return "/" }
        return first.folder == false ? (first.path as NSString).deletingLastPathComponent : first.path
    }
}

/// The last things that happened here.
struct RecentPanel: View {
    @Environment(AppModel.self) private var model
    var events: [API.Event]

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            SectionTitle(text: "Lately") { Button("All activity") { model.show(.activity) }.buttonStyle(.leads) }
            if events.isEmpty { Text("Nothing in the last seven days.").font(.reading).foregroundStyle(Ink.text2) }
            ForEach(Array(events.suffix(3).reversed().enumerated()), id: \.offset) { _, event in
                HStack(spacing: 20) {
                    Light(health: ["alert", "offline"].contains(event.kind) ? .attention : .pending)
                    Text("\(Text(event.title).fontWeight(.semibold))\(event.kind == "exec" || event.detail.isEmpty ? "" : ", \(event.detail)")").font(.system(size: 17)).foregroundStyle(Ink.text).lineLimit(1).truncationMode(.middle)
                    Spacer(minLength: 16)
                    Text(model.ago(event.at)).font(.reading).foregroundStyle(Ink.text3)
                }
                .frame(height: 54)
            }
        }
    }
}

/// What kind of machine it is, in one quiet row.
struct AboutPanel: View {
    @Environment(AppModel.self) private var model
    var server: Server
    var row: API.ServerRow?

    var body: some View {
        let updates = model.jobs.last("check-updates", on: server.name)?.result
        Flow(spacing: 24) {
            fact("Address") { Text(row?.address ?? "–").textSelection(.enabled) }
            fact("Group") { Text(server.group) }
            fact("Agent") { Text(row?.agentVersion ?? "–") }
            fact("Updates") {
                if updates?.state.isOver == false { ProgressView().controlSize(.small) }
                else if let updates, (updates.value?.count ?? 0) > 0 { Button("Install \(updates.value?.count ?? 0)") { model.jobs.ask("install-updates", on: [server.name], in: model) }.buttonStyle(.leads) }
                else if let updates { Text(updates.summary ?? "") }
                else { Button("Look for updates") { model.jobs.ask("check-updates", on: [server.name], in: model) }.buttonStyle(.leads) }
            }
        }
    }

    private func fact(_ title: String, @ViewBuilder _ value: () -> some View) -> some View {
        VStack(alignment: .leading, spacing: 5) { Text(title).font(.quiet).foregroundStyle(Ink.text3); value().font(.system(size: 15, weight: .medium)).lineLimit(1) }.frame(minWidth: 150, alignment: .leading)
    }
}

/// What others can reach on a server.
struct NetworkPanel: View {
    @Environment(AppModel.self) private var model
    var server: String
    var record: API.ServerDetail.Record?

    var body: some View {
        let ports = (record?.openPorts ?? []).sorted(), possible = model.jobs.can("open-port", [model.server(server)].compactMap(\.self)), on = record?.firewall?.enabled == true
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 22) {
                Image(systemName: on ? "checkmark.shield" : "shield.slash").font(.system(size: 24, weight: .regular)).foregroundStyle(on ? Ink.green : Ink.text3)
                    .frame(width: 64, height: 64).background((on ? Ink.green : Ink.text3).opacity(0.12), in: RoundedRectangle(cornerRadius: 21, style: .continuous))
                VStack(alignment: .leading, spacing: 4) {
                    Text(on ? "The firewall is on" : "No firewall that Fleet knows of").font(.title).tracking(-0.45)
                    Text(!possible ? "Fleet manages the firewall of Linux servers only." : ports.isEmpty ? "Fleet has opened no ports here." : "Open to others: \(ports.count == 1 ? "one port" : "\(ports.count) ports")").font(.system(size: 16)).foregroundStyle(Ink.text2)
                }
                Spacer()
                if possible { Button("Open a port") { model.jobs.ask("open-port", on: [server], in: model) }.buttonStyle(.pill(.soft, 46)) }
            }
            .padding(.bottom, 34)
            ForEach(ports, id: \.self) { port in
                HStack(spacing: 24) {
                    Text(verbatim: "\(port)").font(.system(size: 28, weight: .medium)).tracking(-0.8).monospacedDigit().foregroundStyle(Ink.accent).frame(width: 104, alignment: .leading)
                    Text(KnownPort.name(port)).font(.system(size: 17, weight: .medium))
                    Spacer()
                    if possible { Button("Close") { model.jobs.ask("close-port", on: [server], with: ["port": "\(port)"], in: model) }.buttonStyle(.soft) }
                }
                .frame(height: 76)
                if port != ports.last { Ink.line.frame(height: 1) }
            }
        }
    }
}
