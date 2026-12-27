// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Every server, or those of a group, in one table.
struct ServersView: View {
    @Environment(AppModel.self) private var model
    @State private var words = ""
    @State private var only = Only.all
    @AppStorage("serversAs") private var shown = "load"

    private enum Only: Hashable { case all, problems, updates }

    private func fits(_ server: Server, _ only: Only) -> Bool {
        switch only {
        case .all: true
        case .problems: server.health == .offline || server.health == .attention || model.insight(for: server.name) != nil
        case .updates: model.updates(server.name) > 0
        }
    }

    var body: some View {
        let all = model.visibleServers, looked = words.lowercased().split(separator: " ")
        let fitting = all.filter { server in fits(server, only) && looked.allSatisfy { "\(server.name) \(server.group) \(server.system) \(server.doing)".lowercased().contains($0) } }
        Split {
            VStack(spacing: 0) {
                HStack(spacing: 8) {
                    FilterField(prompt: "Filter by name, role or system", text: $words).frame(maxWidth: 260)
                    Switcher(options: [(.all, "All \(all.count)"), (.problems, "Problems \(all.count { fits($0, .problems) })"), (.updates, "Updates \(all.count { fits($0, .updates) })")], chosen: $only)
                    Spacer(minLength: 0)
                    if model.features.has("inventory") {
                        if shown == "machines" {
                            Menu("Save as") { Button("Table (CSV)") { MachineTable.save("csv", model) }; Button("JSON") { MachineTable.save("json", model) } }.menuStyle(.button).buttonStyle(.normal).menuIndicator(.hidden).fixedSize()
                        }
                        Switcher(options: [("load", "Load"), ("machines", "Machines")], chosen: $shown)
                    }
                }
                .padding(.horizontal, Metrics.edge).frame(height: 48)
                if fitting.isEmpty {
                    Beginning(title: all.isEmpty ? "No servers here" : "Nothing fits", text: all.isEmpty ? "Fleet needs an address and a way to sign in once." : "No server has this in its name, role or system.") {
                        if all.isEmpty { Button("Add a server") { model.addingServer = true }.buttonStyle(.strong) } else { Button("Show all") { words = ""; only = .all }.buttonStyle(.normal) }
                    }
                } else if shown == "machines", model.features.has("inventory") { MachineTable(servers: fitting) } else { ScrollView { ServerTable(servers: fitting) } }
            }
        } details: {
            if model.marked.count > 1 { SeveralDetails() } else if let server = model.taken { ServerDetails(server: server) } else {
                Text("Pick a server to see its details here. Return or a double-click opens it").font(.reading).foregroundStyle(Ink.text3).lineSpacing(2)
            }
        }
        // The one that needs somebody is picked already.
        .onAppear { if model.marked.isEmpty, let first = all.first(where: { $0.health == .offline }) ?? all.first(where: { model.insight(for: $0.name) != nil }) ?? all.first { model.pick(first.name) } }
    }
}

/// Servers under each other, by group, with their readings on one scale.
struct ServerTable: View {
    @Environment(AppModel.self) private var model
    var servers: [Server]
    /// How wide the last one was, so that a new one is laid out only once.
    private static var known: CGFloat = 900
    @State private var width = Self.known
    @AppStorage("serverOrder") private var order = Order.name
    @FocusState private var focused: Bool
    @Namespace private var glide

    enum Order: String { case name, cpu, memory, disk, updates }

    private func sorted(_ servers: [Server]) -> [Server] {
        switch order {
        case .name: servers
        case .cpu: servers.sorted { ($0.cpu ?? -1) > ($1.cpu ?? -1) }
        case .memory: servers.sorted { ($0.memory ?? -1) > ($1.memory ?? -1) }
        case .disk: servers.sorted { ($0.disk ?? -1) > ($1.disk ?? -1) }
        case .updates: servers.sorted { model.updates($0.name) > model.updates($1.name) }
        }
    }

    var body: some View {
        // In another order than by name the groups would tear apart what is compared.
        let groups = order == .name ? servers.reduce(into: [String]()) { if !$0.contains($1.group) { $0.append($1.group) } } : [""]
        LazyVStack(alignment: .leading, spacing: 0, pinnedViews: .sectionHeaders) {
            heads
            ForEach(groups, id: \.self) { name in
                let members = order == .name ? servers.filter { $0.group == name } : sorted(servers)
                Section {
                    ForEach(members) { ServerLine(server: $0, width: width, glide: model.marked.count == 1 ? glide : nil) }
                } header: {
                    if groups.count > 1 {
                        HStack(spacing: 7) { Text(name).foregroundStyle(Ink.text2); Text("\(members.count)").foregroundStyle(Ink.text3) }
                            .font(.sized(12.5, .medium)).padding(.horizontal, Metrics.edge).frame(maxWidth: .infinity, alignment: .leading).frame(height: 30)
                            .background(Ink.hover).background(Ink.ground).overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
                    }
                }
            }
        }
        .moves(.pick, model.marked)
        .onGeometryChange(for: CGFloat.self) { $0.size.width } action: { width = $0; Self.known = $0 }
        .focusable().focused($focused).focusEffectDisabled()
        .onMoveCommand { direction in move(direction, groups.flatMap { name in order == .name ? servers.filter { $0.group == name } : sorted(servers) }.map(\.name)) }
        .onKeyPress(.return) { if let name = model.taken?.name { model.open(name); return .handled }; return .ignored }
        .onKeyPress(.escape) { model.marked = []; return .handled }
        .onChange(of: model.marked) { focused = true }
    }

    private func move(_ direction: MoveCommandDirection, _ names: [String]) {
        guard direction == .up || direction == .down, !names.isEmpty else { return }
        guard let now = model.taken.flatMap({ names.firstIndex(of: $0.name) }) else { return model.marked = [names[0]] }
        model.marked = [names[min(names.count - 1, max(0, now + (direction == .down ? 1 : -1)))]]
    }

    private var heads: some View {
        HStack(spacing: 0) {
            head("Name", .name).frame(width: 140 * Metrics.zoom, alignment: .leading)
            Text("Role")
            Spacer(minLength: 8)
            head("CPU", .cpu).frame(width: Self.gauge, alignment: .trailing); head("Memory", .memory).frame(width: Self.gauge, alignment: .trailing); head("Disk", .disk).frame(width: Self.gauge, alignment: .trailing)
            if width > 780 { Text("CPU, 24 h").frame(width: 128, alignment: .leading).padding(.leading, 20) }
            if width > 640 { head("Updates", .updates).frame(width: 74, alignment: .trailing) }
        }
        .font(.label).foregroundStyle(Ink.text3).padding(.horizontal, Metrics.edge).frame(height: 28).overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
    }
    static var gauge: CGFloat { 119 * Metrics.zoom }

    private func head(_ title: String, _ by: Order) -> some View {
        Button { order = by } label: { HStack(spacing: 3) { Text(title); if order == by, by != .name { Image(systemName: "chevron.down").font(.sized(8, .bold)) } }.contentShape(Rectangle()) }
            .buttonStyle(.plain).foregroundStyle(order == by && by != .name ? Ink.text : Ink.text3).help(by == .name ? "By group and name" : "\(Glossary.explain(title)). Click for the highest first")
    }
}

private struct ServerLine: View {
    @Environment(AppModel.self) private var model
    var server: Server
    var width: CGFloat
    var glide: Namespace.ID?

    var body: some View {
        let picked = model.marked.contains(server.name), updates = model.updates(server.name)
        Line(picked: picked, glide: glide) {
            Sign(server.health).padding(.trailing, 9)
            Text(server.name).fontWeight(.medium).frame(width: 119 * Metrics.zoom, alignment: .leading)
            Text(server.doing).foregroundStyle(server.health == .offline ? Ink.red : Ink.text2)
            Spacer(minLength: 8)
            Gauge(value: server.cpu, limit: model.features.limits.cpu, usual: server.cpuHistory.usual, name: "CPU").frame(width: ServerTable.gauge, alignment: .trailing)
            Gauge(value: server.memory, limit: model.features.limits.memory, name: "Memory").frame(width: ServerTable.gauge, alignment: .trailing)
            Gauge(value: server.disk, limit: model.features.limits.disk, name: "Disk").frame(width: ServerTable.gauge, alignment: .trailing)
            if width > 780 { Spark(series: server.cpuHistory.isEmpty ? [] : server.cpuHistory + (server.health == .offline ? [nil] : [])).frame(width: 128, height: 18).padding(.leading, 20) }
            if width > 640 { Text(updates > 0 ? "\(updates)" : "–").monospacedDigit().foregroundStyle(updates > 0 ? Ink.text2 : Ink.text3).frame(width: 74, alignment: .trailing) }
        }
        .gesture(TapGesture(count: 2).onEnded { model.open(server.name) })
        .simultaneousGesture(TapGesture().onEnded { if NSEvent.modifierFlags.contains(.command) { model.mark(server.name) } else { model.pick(server.name) } })
        .contextMenu { ServerActions(names: model.about(server.name)) }
        .accessibilityElement(children: .combine).accessibilityLabel("\(server.name), \(server.words), \(server.doing)").accessibilityAddTraits(picked ? .isSelected : []).accessibilityAction { model.open(server.name) }
    }
}

extension Server {
    /// How it is, in words, for those who do not see the sign.
    var words: String {
        switch health {
        case .ok: "fine"
        case .attention: "needs attention"
        case .offline: "unreachable"
        case .pending: "waiting for its first reading"
        }
    }
}

/// The details of the server that is picked, and what can be done with it.
struct ServerDetails: View {
    @Environment(AppModel.self) private var model
    var server: Server
    @State private var detail: API.ServerDetail?
    @State private var day: API.History.Row?

    var body: some View {
        let insight = model.insight(for: server.name), offline = server.health == .offline
        Parts {
            HStack {
                Text(server.name).font(.title).textSelection(.enabled)
                Spacer()
                Menu { ServerActions(names: [server.name]) } label: { Image(systemName: "ellipsis").frame(width: 26, height: 22).contentShape(Rectangle()) }.menuStyle(.button).buttonStyle(.plain).menuIndicator(.hidden).fixedSize().foregroundStyle(Ink.text2).accessibilityLabel("More for \(server.name)")
            }
            Text(insight?.words ?? (server.doing.isEmpty ? server.system : server.doing)).foregroundStyle(offline ? Ink.red : insight == nil ? Ink.text2 : Ink.amber).fixedSize(horizontal: false, vertical: true).padding(.top, 2)
            HStack(spacing: 6) {
                if offline { Button("Reconnect") { model.reconnect(server.name) }.buttonStyle(.strong) } else {
                    if server.hasTerminal { Button("Shell") { model.terminal(on: server.name) } }
                    Button("Files") { model.files.begin(server.name); model.show(.files) }
                    if model.features.has("tunnels") && server.hasTunnels { Button("Tunnel") { model.tunnelTo = server.name; model.show(.tunnels) } }
                }
                Button("Open") { model.open(server.name) }
            }
            .buttonStyle(.normal).padding(.top, 13)
            if let insight { AdviceParts(insight: insight, skip: ["reconnect"]) }
            if !offline {
                Part(title: "Load, 24 hours") { load("CPU", server.cpuHistory, server.cpu, model.features.limits.cpu); load("Memory", shares(day?.memory), server.memory, model.features.limits.memory); load("Disk", day == nil && insight?.kind == .diskFull ? insight?.series ?? [] : shares(day?.disk), server.disk, model.features.limits.disk) }
            }
            let services = (detail?.services ?? []).filter(\.matters).sorted { ($0.failed ? 0 : 1, $0.title) < ($1.failed ? 0 : 1, $1.title) }.prefix(5)
            if !services.isEmpty {
                Part(title: "Services") {
                    ForEach(services) { service in
                        HStack(spacing: 9) {
                            Sign(kind: service.failed ? .failed : service.isRunning ? .fine : .waiting)
                            Text(service.title).lineLimit(1)
                            Spacer(minLength: 4)
                            if service.failed { Button("Restart") { model.jobs.ask("service", on: [server.name], with: ["unit": service.name, "action": "restart"], in: model) }.buttonStyle(.plain).fontWeight(.medium) }
                        }
                        .frame(height: 27 * Metrics.zoom)
                    }
                }
            }
            Part(title: "Server") { ServerFacts(server: server, row: detail?.server, ports: detail?.record?.openPorts ?? []) }
        }
        .font(.reading)
        .task(id: server.name) {
            (detail, day) = (model.isDemo && server.name == "db-01" ? Demo.detail : nil, nil)
            guard let client = model.client else { return }
            // Whoever runs through the list with the arrows does not ask every server.
            try? await Task.sleep(for: .milliseconds(180))
            if Task.isCancelled { return }
            detail = try? await client.server(server.name)
            day = try? await client.history(hours: 24, buckets: 48, server: server.name).servers.first
        }
    }
    private func shares(_ percents: [Double?]?) -> [Double?] { (percents ?? []).map { $0.map { $0 / 100 } } }

    private func load(_ title: String, _ series: [Double?], _ value: Double?, _ limit: Feature.Limits.Limit) -> some View {
        let tint = limit.tint(value)
        return HStack(spacing: 10) {
            Text(title).foregroundStyle(Ink.text2).frame(width: 58, alignment: .leading).help(Glossary.explain(title))
            Spark(series: series, tint: tint ?? Ink.text2, filled: true).frame(height: 18)
            Text(value?.percent ?? "–").monospacedDigit().foregroundStyle(tint ?? Ink.text).frame(width: 40, alignment: .trailing)
        }
        .frame(height: 26)
    }
}

/// What a problem means and what helps, with the ways to do it.
struct AdviceParts: View {
    @Environment(AppModel.self) private var model
    var insight: Insight
    /// Actions that stand elsewhere already.
    var skip: Set<String> = []

    var body: some View {
        let advice = Advice(insight.kind), actions = insight.actions.filter { !skip.contains($0.id) && $0.title != "Open \(insight.server)" }.prefix(2)
        Part(title: "What this means") {
            VStack(alignment: .leading, spacing: 6) {
                Text(insight.detail)
                if let advice { Text(advice.means).foregroundStyle(Ink.text2) }
            }
            .lineSpacing(2).fixedSize(horizontal: false, vertical: true)
        }
        if advice != nil || !actions.isEmpty {
            Part(title: "What helps") {
                if let advice { Text(advice.helps).foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true) }
                if !actions.isEmpty {
                    HStack(spacing: 4) {
                        ForEach(Array(actions.enumerated()), id: \.element) { index, action in Button(action.title) { model.act(insight, action) }.buttonStyle(Press(kind: index == 0 ? .normal : .quiet)) }
                    }
                    .padding(.top, 10)
                }
            }
        }
    }
}

/// What kind of machine it is.
struct ServerFacts: View {
    @Environment(AppModel.self) private var model
    var server: Server
    var row: API.ServerRow?
    var ports: [Int] = []

    var body: some View {
        let updates = model.updates(server.name), tags = (row?.tags ?? [:]).sorted { $0.key < $1.key }.map { "\($0.key)=\($0.value)" }.joined(separator: " ")
        Facts(rows: [("System", server.system, false), ("Address", row?.address ?? "", true), ("Uptime", server.health == .offline ? "" : server.uptime, false), ("Agent", row?.agentVersion ?? "", true),
                     ("Open ports", ports.sorted().map(String.init).joined(separator: " "), true), ("Tags", tags, true), ("Updates", updates > 0 ? "\(updates)" : "", false)])
    }
}

/// When several servers are picked: what can be done with all of them.
private struct SeveralDetails: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        let names = model.marked.sorted(), servers = names.compactMap(model.server), jobs = model.jobs
        VStack(alignment: .leading, spacing: 0) {
            Text("\(names.count) servers").font(.title)
            Text(names.joined(separator: ", ")).foregroundStyle(Ink.text2).lineLimit(4).padding(.top, 2).padding(.bottom, 14)
            VStack(alignment: .leading, spacing: 6) {
                Button("Run a command") { model.show(.run) }
                if jobs.can("install-updates", servers) { Button("Install updates") { jobs.ask("install-updates", on: names, in: model) } }
                if jobs.can("service", servers) { Button("Restart a service") { jobs.ask("service", on: names, with: ["action": "restart"], in: model) } }
                Button("Compare") { model.show(.compare) }
                if jobs.can("restart", servers) { Button("Restart \(names.count) servers") { jobs.ask("restart", on: names, in: model) } }
            }
            .buttonStyle(.normal)
        }
        .font(.reading)
    }
}
