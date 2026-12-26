// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// One server: its readings with their limits, its services, and everything else
/// about it behind the tabs.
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
        if let server = model.server(name) {
            VStack(spacing: 0) {
                Tabs(options: parts, chosen: Binding(get: { model.part }, set: { model.part = $0 }))
                switch model.part {
                case .overview: summary(server)
                case .services: ServicesPanel(server: name)
                case .files: FilesPanel(browser: browser)
                case .logs: LogsPanel(server: name)
                case .network: NetworkPanel(server: name, record: detail?.record)
                case .health: HealthPanel(server: name)
                case .changes: ChangesPanel(server: name)
                }
            }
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
            Beginning(title: "No server named \(name)", text: "It may have been removed or renamed.") { Button("All servers") { model.show(.servers) }.buttonStyle(.normal) }
        }
    }

    private var parts: [(value: AppModel.Part, title: String, count: Int)] {
        AppModel.Part.allCases.filter { ($0 != .health || model.features.has("health")) && ($0 != .changes || model.features.has("drift")) }.map { part in
            let count = switch part {
            case .services: services?.filter(\.matters).count ?? 0
            case .network: detail?.record?.openPorts?.count ?? 0
            case .health: model.features.health?.servers.first { $0.server == name }?.checks.count { $0.state == "problem" } ?? 0
            case .changes: model.features.drift?.servers.first { $0.server == name }?.files.count { $0.state != "same" } ?? 0
            default: 0
            }
            return (part, part.rawValue, count)
        }
    }

    // MARK: Summary

    private func summary(_ server: Server) -> some View {
        let metrics = detail?.metrics ?? detail?.server.metrics
        let cpu = shares(day?.cpu) ?? server.cpuHistory, memory = shares(day?.memory) ?? demo(21, server.memory, 0.012), disk = shares(day?.disk) ?? model.insight(for: name)?.series ?? demo(9, server.disk, 0.002)
        return Split {
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    // Always in this order, so that the eye finds them without reading.
                    HStack(spacing: 0) {
                        Reading(title: "CPU", value: server.cpu, about: Course.processor.words(cpu.compactMap(\.self)), series: cpu, limit: 0.95)
                        Ink.line.frame(width: 1)
                        Reading(title: "Memory", value: server.memory, about: amount(metrics?.memoryUsedBytes, metrics?.memoryTotalBytes) ?? "", series: memory, limit: 0.92)
                        Ink.line.frame(width: 1)
                        Reading(title: "Disk", value: server.disk, about: amount(metrics?.diskUsedBytes, metrics?.diskTotalBytes) ?? "", series: disk, limit: 0.85)
                    }
                    .fixedSize(horizontal: false, vertical: true)
                    Ink.line.frame(height: 1)
                    let shown = (services ?? []).filter(\.matters).sorted { ($0.failed ? 0 : 1, $0.title.lowercased()) < ($1.failed ? 0 : 1, $1.title.lowercased()) }, failed = shown.count(where: \.failed)
                    Head(text: "Services", more: services == nil ? "" : failed > 0 ? "\(failed) of \(shown.count) failed" : "\(shown.count)") { Button("All services") { model.part = .services }.buttonStyle(.quiet) }
                    Ink.line.frame(height: 1)
                    if services == nil { ProgressView().controlSize(.small).padding(Metrics.edge) }
                    ForEach(shown.prefix(12)) { ServiceLine(server: name, service: $0) }
                }
            }
        } details: { beside(server, metrics) }
    }

    @ViewBuilder private func beside(_ server: Server, _ metrics: API.Metrics?) -> some View {
        if let insight = model.insight(for: name) {
            Part(title: "Problem") {
                Text(insight.words).foregroundStyle(insight.kind == .offline ? Ink.red : Ink.amber)
                Text(insight.detail).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true).padding(.top, 2)
                HStack(spacing: 4) {
                    ForEach(Array(insight.actions.filter { $0.title != "Open \(name)" }.prefix(2).enumerated()), id: \.element) { index, action in Button(action.title) { model.act(insight, action) }.buttonStyle(Press(kind: index == 0 ? .normal : .quiet)) }
                }
                .padding(.top, 10)
            }
            .font(.reading)
        }
        let measured = model.jobs.last("disk-space", on: name), folders = measured?.result.value?.items ?? []
        if server.health != .offline {
            Part(title: "Largest folders") {
                if measured?.result.state.isOver == false { ProgressView().controlSize(.small) }
                else if folders.isEmpty { Button("Measure") { model.jobs.ask("disk-space", on: [name], in: model) }.buttonStyle(.normal) }
                ForEach(folders.prefix(5)) { item in
                    Button { browser.wanted = item.folder == false ? (item.path as NSString).deletingLastPathComponent : item.path; model.part = .files } label: { Fact(name: item.path, value: item.bytes.size, code: true).contentShape(Rectangle()) }.buttonStyle(.plain)
                }
            }
        }
        Part(title: "Server") { ServerFacts(server: server, row: detail?.server, ports: detail?.record?.openPorts ?? []) }
        let events = (detail?.events ?? []).suffix(6).reversed()
        if !events.isEmpty { Part(title: "Recent") { ForEach(Array(events.enumerated()), id: \.offset) { Fact(name: $0.element.title, about: $0.element.kind == "exec" ? "" : $0.element.detail, value: model.ago($0.element.at)) } } }
    }

    private func amount(_ used: Int64?, _ total: Int64?) -> String? {
        guard let used, let total, total > 0 else { return nil }
        return "\(used.size) of \(total.size)"
    }
    private func shares(_ percents: [Double?]?) -> [Double?]? { percents.map { $0.map { $0.map { $0 / 100 } } } }
    private func demo(_ seed: UInt64, _ base: Double?, _ swing: Double) -> [Double?] { model.isDemo ? Demo.wave(seed: seed, base: base ?? 0, swing: swing) : [] }
}

/// One reading over a day: the figure, what it is of, and its course against its
/// limit.
private struct Reading: View {
    var title: String
    var value: Double?
    var about: String
    var series: [Double?]
    var limit: Double

    var body: some View {
        let much = (value ?? 0) >= limit
        VStack(alignment: .leading, spacing: 0) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                Text(title).fontWeight(.medium)
                Text(value?.percent ?? "–").font(.sized(17, .semibold)).tracking(-0.3).monospacedDigit().foregroundStyle(much ? Ink.amber : Ink.text)
                Text(about).foregroundStyle(Ink.text3)
            }
            .font(.reading).lineLimit(1)
            Spark(series: series, tint: much ? Ink.amber : Ink.text2, filled: true, limit: much ? limit : nil, ruled: true).moves(.value, series).frame(height: 96).padding(.top, 9)
            HStack { Text("24 h ago"); Spacer(); Text("12 h"); Spacer(); Text("now") }.font(.sized(11)).foregroundStyle(Ink.text3).padding(.top, 5)
        }
        .padding(.horizontal, Metrics.edge).padding(.top, 14).padding(.bottom, 11).frame(maxWidth: .infinity, alignment: .leading).accessibilityElement(children: .combine)
    }
}

/// A service with its sign and what can be done with it.
struct ServiceLine: View {
    @Environment(AppModel.self) private var model
    var server: String
    var service: API.Service

    var body: some View {
        let busy = model.jobs.active.contains { $0.task == "service" && $0.params?["unit"] == service.name && $0.result(for: server)?.state.isOver == false }
        Line {
            Sign(kind: service.failed ? .failed : service.isRunning ? .fine : .waiting).padding(.trailing, 9)
            Text(service.title).fontWeight(.medium).frame(width: 190, alignment: .leading).help(service.name)
            Text(service.failed ? "Failed" : service.isRunning ? service.description ?? "Running" : "Not running").foregroundStyle(service.failed ? Ink.red : Ink.text2)
            Spacer(minLength: 12)
            if busy { ProgressView().controlSize(.small) } else if model.jobs.can("service", [model.server(server)].compactMap(\.self)) {
                if service.isRunning { Button("Stop") { ask("stop") }.buttonStyle(.quiet) }
                Button(service.isRunning ? "Restart" : "Start") { ask(service.isRunning ? "restart" : "start") }.buttonStyle(Press(kind: service.failed ? .normal : .quiet))
            }
        }
    }

    private func ask(_ action: String) { model.jobs.ask("service", on: [server], with: ["unit": service.name, "action": action], in: model) }
}

/// What others can reach on a server.
struct NetworkPanel: View {
    @Environment(AppModel.self) private var model
    var server: String
    var record: API.ServerDetail.Record?
    @State private var listeners: [Feature.Listener] = []

    var body: some View {
        let ports = (record?.openPorts ?? []).sorted(), possible = model.jobs.can("open-port", [model.server(server)].compactMap(\.self)), on = record?.firewall?.enabled == true
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                Head(text: "Open ports", more: "\(ports.count), \(on ? "firewall on" : "no firewall that Fleet knows of")", height: 48) { if possible { Button("Open a port") { model.jobs.ask("open-port", on: [server], in: model) }.buttonStyle(.normal) } }
                Ink.line.frame(height: 1)
                if ports.isEmpty { Text(possible ? "Fleet has opened no ports here" : "Fleet manages the firewall of Linux servers only").font(.reading).foregroundStyle(Ink.text2).padding(Metrics.edge) }
                ForEach(ports, id: \.self) { port in line(port, KnownPort.name(port), possible ? ("Close", { model.jobs.ask("close-port", on: [server], with: ["port": "\(port)"], in: model) }) : nil) }
                let closed = listeners.filter { !ports.contains($0.port) }
                if !closed.isEmpty {
                    Head("Listening, but closed", more: "\(closed.count)", height: Metrics.tall)
                    Ink.line.frame(height: 1)
                    ForEach(closed) { item in line(item.port, item.name ?? item.program ?? "", possible ? ("Open", { model.jobs.ask("open-port", on: [server], with: ["port": "\(item.port)"], in: model) }) : nil) }
                }
            }
        }
        .task { listeners = model.isDemo ? DemoFeatures().listeners : model.features.has("tunnels") ? (try? await model.client?.listeners(on: server)) ?? [] : [] }
    }

    private func line(_ port: Int, _ name: String, _ action: (title: String, run: () -> Void)?) -> some View {
        Line {
            Text(verbatim: "\(port)").font(.code()).frame(width: 90, alignment: .leading)
            Text(name)
            Spacer(minLength: 12)
            if model.features.has("tunnels") { Button("Tunnel") { model.tunnelTo = server; model.show(.tunnels) }.buttonStyle(.quiet) }
            if let action { Button(action.title, action: action.run).buttonStyle(.quiet) }
        }
    }
}

/// The checks of a server, what is wrong first.
struct HealthPanel: View {
    @Environment(AppModel.self) private var model
    var server: String

    var body: some View {
        let row = model.features.health?.servers.first { $0.server == server }
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                Head(text: "Checks", more: row?.asOf.map { "from \(model.ago($0))" } ?? "", height: 48) { Button("Check now") { model.attempt { _ = try await model.client?.health(refresh: true) } }.buttonStyle(.normal) }
                Ink.line.frame(height: 1)
                if let problem = row?.error { Text(problem).font(.reading).foregroundStyle(Ink.red).padding(Metrics.edge) }
                ForEach((row?.checks ?? []).sorted { ($0.state == "ok" ? 1 : 0, $0.title) < ($1.state == "ok" ? 1 : 0, $1.title) }) { check in
                    Line(height: check.detail == nil ? Metrics.row : Metrics.tall) {
                        Sign(kind: check.state == "ok" ? .done : check.state == "problem" ? .warning : .waiting).padding(.trailing, 9)
                        VStack(alignment: .leading, spacing: 1) { Text(check.title); if let detail = check.detail { Text(detail).foregroundStyle(Ink.text3) } }
                        Spacer(minLength: 12)
                        if let task = check.fix?.task, let offer = model.jobs.offer(task) { Button(offer.title) { model.jobs.ask(task, on: [server], in: model) }.buttonStyle(.normal) }
                    }
                }
            }
        }
    }
}

/// Configuration files that Fleet remembers, and which of them have changed.
struct ChangesPanel: View {
    @Environment(AppModel.self) private var model
    var server: String

    var body: some View {
        let row = model.features.drift?.servers.first { $0.server == server }
        if let row, !row.files.isEmpty {
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    Head(text: "Remembered files", more: row.captured.map { "as they were \(model.ago($0))" } ?? "", height: 48) { EmptyView() }
                    Ink.line.frame(height: 1)
                    ForEach(row.files.sorted { ($0.state == "same" ? 1 : 0, $0.path) < ($1.state == "same" ? 1 : 0, $1.path) }) { file in
                        Line {
                            Sign(kind: file.state == "same" ? .fine : .warning).padding(.trailing, 9)
                            Text(file.path).font(.code())
                            Spacer(minLength: 12)
                            Text(file.state == "same" ? "Unchanged" : "Changed\(file.seen.map { " " + model.ago($0) } ?? "")").foregroundStyle(file.state == "same" ? Ink.text3 : Ink.amber)
                        }
                    }
                }
            }
        } else {
            Beginning(title: "No files remembered", text: "Fleet can keep how configuration files look now, and tell you when one of them changes.") { EmptyView() }
        }
    }
}
