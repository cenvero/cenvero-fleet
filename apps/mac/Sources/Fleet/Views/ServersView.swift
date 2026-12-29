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
    /// Bars, the last day and the updates too, instead of three figures.
    @AppStorage("serversWhole") private var whole = false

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
        Split(beside: !model.marked.isEmpty, close: { model.marked = [] }) {
            VStack(spacing: 0) {
                // The groups are buttons while there is room, then a menu.
                ViewThatFits(in: .horizontal) {
                    if model.groups.count < 6 { head(buttons: true, making: true) }
                    head(buttons: false, making: true)
                    head(buttons: false, making: false)
                    head(buttons: false, making: false, finding: false)
                }
                .padding(.horizontal, Metrics.edge).frame(height: 58)
                if fitting.isEmpty {
                    Beginning(title: all.isEmpty ? "No servers here" : "Nothing fits", text: all.isEmpty ? model.servers.isEmpty ? "Fleet needs an address and a way to sign in once." : "Every server is in a group." : "No server has this in its name, role or system.") {
                        if all.isEmpty { Button("New server") { model.addingServer = true }.buttonStyle(.strong) } else { Button("Show all") { words = ""; only = .all }.buttonStyle(.normal) }
                    }
                } else if shown == "machines", model.features.has("inventory") { MachineTable(servers: fitting) } else { ServerTable(servers: fitting, whole: whole) }
            }
        } details: {
            if model.marked.count > 1 { SeveralDetails() } else if let server = model.taken { ServerDetails(server: server) }
        }
    }

    private func head(buttons: Bool, making: Bool, finding: Bool = true) -> some View {
        HStack(spacing: 10) {
            if finding { FilterField(prompt: "Find a server", text: $words).frame(minWidth: 130, idealWidth: 150, maxWidth: 230) }
            if !model.grouped.isEmpty {
                let group = Binding<String>(get: { if case .group(let name) = model.page { name } else { "" } }, set: { model.show($0.isEmpty ? .servers : .group($0)) })
                if buttons { Switcher(options: [("", "All")] + model.groups.map { ($0, $0) }, chosen: group) } else { Choice("Group", [("", "All")] + model.groups.map { ($0, $0) }, group) }
            }
            if only != .all {
                Button { only = .all } label: { HStack(spacing: 6) { Text(only == .problems ? "With problems" : "With updates"); Image(systemName: "xmark").font(.sized(9, .bold)) } }.buttonStyle(.normal).accessibilityLabel("Show all again")
            }
            Spacer(minLength: 0)
            if making { if case .group(let name) = model.page, name != Server.withoutGroup { Button("Change group") { model.editGroup(name) }.buttonStyle(.normal) } else { Button("New group") { model.newGroup(with: model.marked.sorted()) }.buttonStyle(.normal) } }
            Button("New server") { model.addingServer = true }.buttonStyle(.strong).fixedSize()
            look
        }
    }

    /// What the table shows: seldom changed, so it is one button.
    private var look: some View {
        Menu {
            Picker("Show", selection: $only) { Text("All servers").tag(Only.all); Text("Only with problems").tag(Only.problems); Text("Only with updates").tag(Only.updates) }.pickerStyle(.inline)
            if model.features.has("inventory") { Picker("About them", selection: $shown) { Text("How busy they are").tag("load"); Text("What machines they are").tag("machines") }.pickerStyle(.inline) }
            Divider()
            if shown == "machines" {
                Button("Save as a table (CSV)…") { MachineTable.save("csv", model) }; Button("Save as JSON…") { MachineTable.save("json", model) }
            } else { Toggle("More columns", isOn: $whole) }
        } label: { Text("View") }.menuButton().help("What the list shows").accessibilityLabel("What the list shows")
    }
}

/// The servers in a table of the system: click on a head to sort, with ⌘ or ⇧ pick
/// several. What does not fit into a small window is left out.
struct ServerTable: View {
    @Environment(AppModel.self) private var model
    var servers: [Server]
    /// With the last day and the updates, too.
    var whole = false
    @State private var order = [KeyPathComparator(\Server.name, comparator: .localizedStandard)]
    @Environment(\.pageWidth) private var width
    @Environment(\.colorScheme) private var scheme

    var body: some View {
        @Bindable var model = model
        let limits = model.features.limits, tight = width < 700, name: CGFloat = tight ? 130 : 170
        // What is left for the sentence once the others have what they need.
        let left = max(130, width - name - (width > 520 ? 270 : 0) - (width > 860 ? 130 : 0) - (whole && width > 980 ? 230 : 0) - 40)
        Table(of: Server.self, selection: $model.marked, sortOrder: $order) {
            TableColumn("Name", value: \.name, comparator: .localizedStandard) { server in
                HStack(spacing: 9) { Sign(server.health); Text(server.name).fontWeight(.medium) }.padding(.vertical, 9)
            }
            .width(min: 100, ideal: name)
            TableColumn("How it is", value: \.doing) { server in
                let insight = model.insight(for: server.name)
                Text(insight?.words ?? server.doing).foregroundStyle(server.health == .offline ? Ink.red : insight == nil ? Ink.text2 : Ink.amber)
            }
            .width(min: 120, ideal: left)
            if width > 860 { TableColumn("Group", value: \.group) { Text($0.group).foregroundStyle($0.group == Server.withoutGroup ? Ink.text3 : Ink.text2) }.width(min: 80, ideal: 110) }
            if width > 520 {
                TableColumn("CPU", value: \.cpuOrder) { figure($0.cpu, limits.cpu) }.width(min: 52, ideal: 66).alignment(.trailing)
                TableColumn("Memory", value: \.memoryOrder) { figure($0.memory, limits.memory) }.width(min: 60, ideal: 72).alignment(.trailing)
                TableColumn("Disk", value: \.diskOrder) { figure($0.disk, limits.disk) }.width(min: 52, ideal: 66).alignment(.trailing)
            }
            if whole, width > 980 {
                TableColumn("CPU, 24 h") { server in Spark(series: server.cpuHistory.isEmpty ? [] : server.cpuHistory + (server.health == .offline ? [nil] : [])).frame(height: 18) }.width(min: 90, ideal: 130)
                TableColumn("Updates") { server in let n = model.updates(server.name); Text(n > 0 ? "\(n)" : "–").monospacedDigit().foregroundStyle(n > 0 ? Ink.text2 : Ink.text3) }.width(min: 58, ideal: 66).alignment(.trailing)
            }
        } rows: { ForEach(servers.sorted(using: order)) { TableRow($0) } }
        .font(.reading).lineLimit(1).scrollContentBackground(.hidden).alternatingRowBackgrounds(.disabled)
        // Its head keeps the colours it was made with, also when the Mac turns dark.
        .id(scheme).filling("How it is", least: 120, width: width)
        .contextMenu(forSelectionType: String.self) { if !$0.isEmpty { ServerActions(names: $0.sorted()) } } primaryAction: { if let name = $0.first, $0.count == 1 { model.open(name) } }
        .onKeyPress(.escape) { model.marked = []; return .handled }
    }

    /// A figure, quiet until it is near its limit.
    private func figure(_ value: Double?, _ limit: Feature.Limits.Limit) -> some View { Text(value?.percent ?? "–").monospacedDigit().foregroundStyle(limit.tint(value) ?? Ink.text2).fontWeight(limit.tint(value) == nil ? .regular : .semibold) }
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
    @State private var day: API.History.Row?

    var body: some View {
        let insight = model.insight(for: server.name), offline = server.health == .offline
        Parts {
            HStack {
                Text(server.name).font(.title).textSelection(.enabled)
                Menu { ServerActions(names: [server.name]) } label: { Image(systemName: "ellipsis").frame(width: 26, height: 22).contentShape(Rectangle()) }.menuStyle(.button).buttonStyle(.plain).menuIndicator(.hidden).fixedSize().foregroundStyle(Ink.text2).accessibilityLabel("More for \(server.name)")
            }
            Text(insight?.words ?? (server.doing.isEmpty ? server.system : server.doing)).foregroundStyle(offline ? Ink.red : insight == nil ? Ink.text2 : Ink.amber).fixedSize(horizontal: false, vertical: true).padding(.top, 2)
            HStack(spacing: 6) {
                if offline { Button("Reconnect") { model.reconnect(server.name) }.buttonStyle(.strong); Button("Open") { model.open(server.name) } } else {
                    Button("Open") { model.open(server.name) }.buttonStyle(.strong)
                    if server.hasTerminal { Button("Shell") { model.terminal(on: server.name) } }
                    Button("Files") { model.files.begin(server.name); model.show(.files) }
                }
            }
            .buttonStyle(.normal).padding(.top, 14)
            if model.features.has("connection") { Button("Configuration") { model.configuring = server }.buttonStyle(.normal).padding(.top, 6).help("Address, port, group, and how Fleet signs in") }
            if let insight { AdviceParts(insight: insight, skip: ["reconnect"]) }
            if !offline {
                Part(title: "Load, 24 hours") { load("CPU", server.cpuHistory, server.cpu, model.features.limits.cpu); load("Memory", shares(day?.memory), server.memory, model.features.limits.memory); load("Disk", day == nil && insight?.kind == .diskFull ? insight?.series ?? [] : shares(day?.disk), server.disk, model.features.limits.disk) }
            }
        }
        .font(.reading)
        .task(id: server.name) {
            day = nil
            guard let client = model.client else { return }
            // Whoever runs through the list with the arrows does not ask every server.
            try? await Task.sleep(for: .milliseconds(180))
            if Task.isCancelled { return }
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
                if names.count == 2 { Button("Open side by side") { model.open(names[0], beside: names[1]) } }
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
