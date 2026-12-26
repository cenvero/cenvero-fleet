// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The top line of a panel, with something to do at its end.
private struct PanelTitle<Trailing: View>: View {
    var text: String
    @ViewBuilder var trailing: Trailing
    var body: some View {
        HStack { Text(text).font(.heading); Spacer(); trailing }.frame(minHeight: 24)
    }
}

/// The services that matter here.
struct RunningPanel: View {
    @Environment(AppModel.self) private var model
    var server: String
    /// nil until the server has named them.
    var services: [API.Service]?

    var body: some View {
        let shown = (services ?? []).filter(\.matters).sorted { ($0.failed ? 0 : 1, $0.title.lowercased()) < ($1.failed ? 0 : 1, $1.title.lowercased()) }.prefix(6)
        VStack(alignment: .leading, spacing: 14) {
            PanelTitle(text: "Running here") { Button("All services") { model.part = .services }.buttonStyle(.plain).font(.system(size: 13)).foregroundStyle(Ink.accent) }
            if services == nil { ProgressView().controlSize(.small) }
            else if shown.isEmpty { Text("No service that needs a look. The whole list is under Services.").font(.reading).foregroundStyle(Ink.text2) }
            ForEach(shown) { ServiceLine(server: server, service: $0) }
        }
        .panel()
    }
}

private struct ServiceLine: View {
    @Environment(AppModel.self) private var model
    var server: String
    var service: API.Service
    @State private var hovering = false

    var body: some View {
        let busy = model.jobs.active.contains { $0.task == "service" && $0.params?["unit"] == service.name && $0.result(for: server)?.state.isOver == false }
        HStack(spacing: 13) {
            Image(systemName: service.failed ? "exclamationmark" : service.isRunning ? "checkmark" : "pause").font(.system(size: 11.5, weight: .bold))
                .foregroundStyle(service.failed ? Ink.red : service.isRunning ? Ink.green : Ink.text3)
                .frame(width: 30, height: 30).background((service.failed ? Ink.red : service.isRunning ? Ink.green : Ink.text3).opacity(0.13), in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            VStack(alignment: .leading, spacing: 1) {
                Text(service.title).font(.system(size: 14, weight: .medium)).lineLimit(1)
                Text(service.failed ? "Has failed" : service.isRunning ? service.description ?? "Running" : "Not running").font(.system(size: 12.5)).foregroundStyle(service.failed ? Ink.red : Ink.text3).lineLimit(1)
            }
            Spacer()
            if busy { ProgressView().controlSize(.small) } else if model.jobs.can("service", [model.server(server)].compactMap(\.self)) {
                Button(service.isRunning ? "Restart" : "Start") { model.jobs.ask("service", on: [server], with: ["unit": service.name, "action": service.isRunning ? "restart" : "start"], in: model) }
                    .buttonStyle(.glass).opacity(hovering || service.failed ? 1 : 0)
            }
        }
        .contentShape(Rectangle()).onHover { hovering = $0 }.animation(.smooth(duration: 0.15), value: hovering)
    }
}

/// How full the disk is, and with what.
struct StoragePanel: View {
    @Environment(AppModel.self) private var model
    var server: String
    var metrics: API.Metrics?
    /// Shows a folder.
    var open: (String) -> Void

    var body: some View {
        let measured = model.jobs.last("disk-space", on: server), items = measured?.result.value?.items ?? []
        VStack(alignment: .leading, spacing: 14) {
            PanelTitle(text: "Storage") {
                if measured?.result.state.isOver == false { ProgressView().controlSize(.small) }
                else { Button(items.isEmpty ? "What takes the space?" : "Measure again") { model.jobs.ask("disk-space", on: [server], in: model) }.buttonStyle(.plain).font(.system(size: 13)).foregroundStyle(Ink.accent) }
            }
            if let used = metrics?.diskUsedBytes, let total = metrics?.diskTotalBytes, total > 0 {
                let share = min(1, Double(used) / Double(total)), tight = share > 0.85
                Text("\((total - used).size) free of \(total.size)").font(.system(size: 20, weight: .semibold)).tracking(-0.3).foregroundStyle(tight ? Ink.red : Ink.text)
                GeometryReader { proxy in
                    ZStack(alignment: .leading) {
                        Capsule().fill(Ink.text.opacity(0.09))
                        Capsule().fill(tight ? Ink.red : Ink.accent).frame(width: max(8, proxy.size.width * share))
                    }
                }
                .frame(height: 8).accessibilityLabel("\(share.percent) used")
            } else if measured == nil { Text("No reading yet").font(.reading).foregroundStyle(Ink.text2) }
            if !items.isEmpty {
                let largest = Double(items.map(\.bytes).max() ?? 1)
                VStack(spacing: 11) {
                    ForEach(items.prefix(6)) { item in
                        Button { open(item.folder == false ? (item.path as NSString).deletingLastPathComponent : item.path) } label: {
                            HStack(spacing: 11) {
                                Image(systemName: item.folder == false ? "doc" : "folder.fill").font(.system(size: 13)).foregroundStyle(Ink.accent).frame(width: 18)
                                VStack(alignment: .leading, spacing: 5) {
                                    HStack { Text(item.path).font(.system(size: 13)).lineLimit(1).truncationMode(.middle); Spacer(); Text(item.bytes.size).font(.system(size: 13)).monospacedDigit().foregroundStyle(Ink.text2) }
                                    GeometryReader { proxy in Capsule().fill(Ink.accent.opacity(0.55)).frame(width: max(3, proxy.size.width * Double(item.bytes) / largest)) }.frame(height: 4)
                                }
                            }
                            .contentShape(Rectangle())
                        }
                        .buttonStyle(.plain).help("Show it under Files")
                    }
                }
            } else if let summary = measured?.result.summary, measured?.result.state.isOver == true { Text(summary).font(.reading).foregroundStyle(Ink.text2) }
        }
        .panel()
    }
}

/// The last things that happened here.
struct RecentPanel: View {
    @Environment(AppModel.self) private var model
    var events: [API.Event]

    var body: some View {
        VStack(alignment: .leading, spacing: 13) {
            PanelTitle(text: "Lately") { Button("All activity") { model.show(.activity) }.buttonStyle(.plain).font(.system(size: 13)).foregroundStyle(Ink.accent) }
            if events.isEmpty { Text("Nothing in the last seven days.").font(.reading).foregroundStyle(Ink.text2) }
            ForEach(Array(events.suffix(5).reversed().enumerated()), id: \.offset) { _, event in
                HStack(alignment: .firstTextBaseline, spacing: 12) {
                    Image(systemName: Self.symbol(event.kind)).font(.system(size: 12.5, weight: .medium)).foregroundStyle(["alert", "offline"].contains(event.kind) ? Ink.red : Ink.text3).frame(width: 18)
                    VStack(alignment: .leading, spacing: 1) {
                        Text(event.title).font(.system(size: 13.5, weight: .medium))
                        if event.kind != "exec", !event.detail.isEmpty { Text(event.detail).font(.system(size: 12.5)).foregroundStyle(Ink.text3).lineLimit(1).truncationMode(.middle) }
                    }
                    Spacer()
                    Text(model.ago(event.at)).font(.system(size: 12.5)).foregroundStyle(Ink.text3)
                }
            }
        }
        .panel()
    }

    static func symbol(_ kind: String) -> String {
        ["exec": "bolt", "playbook": "book.closed", "deploy": "shippingbox", "transfer": "doc.on.doc", "service": "gearshape", "alert": "exclamationmark.triangle", "offline": "bolt.slash",
         "online": "checkmark.circle", "reboot": "arrow.clockwise", "config": "slider.horizontal.3"][kind] ?? "circle"
    }
}

/// What kind of machine it is.
struct AboutPanel: View {
    @Environment(AppModel.self) private var model
    var server: Server
    var row: API.ServerRow?

    var body: some View {
        let updates = model.jobs.last("check-updates", on: server.name)?.result
        VStack(alignment: .leading, spacing: 12) {
            PanelTitle(text: "About this server") { EmptyView() }
            line("System", server.system)
            line("Address", row?.address ?? "–")
            line("Running for", server.uptime)
            line("Agent", row?.agentVersion ?? "–")
            HStack {
                Text("Updates").foregroundStyle(Ink.text3)
                Spacer()
                if updates?.state.isOver == false { ProgressView().controlSize(.small) }
                else if let updates { Text(updates.summary ?? ""); if (updates.value?.count ?? 0) > 0 { Button("Install…") { model.jobs.ask("install-updates", on: [server.name], in: model) }.buttonStyle(.plain).foregroundStyle(Ink.accent) } }
                else { Button("Look for updates") { model.jobs.ask("check-updates", on: [server.name], in: model) }.buttonStyle(.plain).foregroundStyle(Ink.accent) }
            }
        }
        .font(.system(size: 13.5)).panel()
    }

    private func line(_ title: String, _ value: String) -> some View {
        HStack { Text(title).foregroundStyle(Ink.text3); Spacer(); Text(value).textSelection(.enabled).lineLimit(1) }
    }
}

/// What others can reach on a server.
struct NetworkPanel: View {
    @Environment(AppModel.self) private var model
    var server: String
    var record: API.ServerDetail.Record?

    var body: some View {
        let ports = (record?.openPorts ?? []).sorted(), possible = model.jobs.can("open-port", [model.server(server)].compactMap(\.self))
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 14) {
                Image(systemName: record?.firewall?.enabled == true ? "checkmark.shield.fill" : "shield.slash").font(.system(size: 20, weight: .medium)).foregroundStyle(record?.firewall?.enabled == true ? Ink.green : Ink.text3)
                VStack(alignment: .leading, spacing: 2) {
                    Text(record?.firewall?.enabled == true ? "The firewall is on" : "No firewall that Fleet knows of").font(.system(size: 15, weight: .semibold))
                    Text(!possible ? "Fleet manages the firewall of Linux servers only." : ports.isEmpty ? "Fleet has opened no ports here." : "Open to others: \(ports.count == 1 ? "one port" : "\(ports.count) ports")").font(.system(size: 13)).foregroundStyle(Ink.text2)
                }
                Spacer()
                if possible { Button("Open a port…") { model.jobs.ask("open-port", on: [server], in: model) }.buttonStyle(.glass).controlSize(.large) }
            }
            .padding(20)
            ForEach(ports, id: \.self) { port in
                Divider()
                HStack(spacing: 14) {
                    Text(verbatim: "\(port)").font(.system(size: 15, weight: .semibold)).monospacedDigit().frame(width: 62, alignment: .leading)
                    Text(KnownPort.name(port)).font(.system(size: 14))
                    Spacer()
                    if possible { Button("Close…") { model.jobs.ask("close-port", on: [server], with: ["port": "\(port)"], in: model) }.buttonStyle(.glass) }
                }
                .padding(.horizontal, 20).padding(.vertical, 12)
            }
        }
        .modifier(Frame())
    }
}
