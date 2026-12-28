// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The open terminals. They go on while another page is shown.
@Observable
final class TerminalCenter {
    struct Tab: Identifiable {
        let id = UUID()
        let server: String
        let session = TerminalSession()
        func lastLines(_ count: Int) -> String { session.lastLines(count) }
    }

    private(set) var sessions: [Tab] = []
    var chosen: UUID?
    private var work: [UUID: Task<Void, Never>] = [:]

    /// The one that is shown beside the chosen one.
    var beside: UUID?
    /// The servers whose floating terminal stays above all other windows.
    var inFront = Set(UserDefaults.standard.stringArray(forKey: "terminalsInFront") ?? []) { didSet { UserDefaults.standard.set(inFront.sorted(), forKey: "terminalsInFront") } }

    var current: Tab? { sessions.first { $0.id == chosen } ?? sessions.last }
    var second: Tab? { beside == current?.id ? nil : sessions.first { $0.id == beside } }
    /// Shows a session; the one beside it changes places with it.
    func choose(_ id: UUID) { if id == beside { beside = current?.id }; chosen = id }
    /// Opens a second one beside what is shown.
    func open(beside server: String, _ client: FleetClient?) {
        let first = current?.id
        open(on: server, client)
        (beside, chosen) = (chosen, first)
    }

    func open(on server: String, _ client: FleetClient?) {
        let tab = Tab(server: server)
        sessions.append(tab)
        chosen = tab.id
        run(tab, client)
    }
    /// Begins again in a tab whose session is over.
    func run(_ tab: Tab, _ client: FleetClient?) {
        work[tab.id]?.cancel()
        work[tab.id] = Task { await tab.session.run(on: tab.server, client: client) }
    }
    func close(_ id: UUID) {
        guard let index = sessions.firstIndex(where: { $0.id == id }) else { return }
        work.removeValue(forKey: id)?.cancel()
        sessions.remove(at: index)
        if chosen == id { chosen = sessions.isEmpty ? nil : sessions[min(index, sessions.count - 1)].id }
    }
}

/// A terminal in a window of its own has the same name and picture everywhere.
struct FloatingLabel: View {
    static let symbol = "macwindow.on.rectangle"
    var short = false
    var body: some View {
        if short { Image(systemName: Self.symbol).accessibilityLabel("Floating terminal") } else { HStack(spacing: 6) { Image(systemName: Self.symbol).font(.sized(12.5)); Text("Floating terminal") } }
    }
}

/// Terminals in tabs, with what belongs to their server beside them.
struct TerminalPage: View {
    @Environment(AppModel.self) private var model

    /// Whether what belongs to the server stands beside its terminal.
    @AppStorage("terminalAbout") private var about = false

    private var possible: [Server] { model.servers.filter { $0.hasTerminal && $0.health != .offline } }
    /// Nobody can check what is typed into a shell, so a rule for commands keeps all of them closed.
    private var ruled: Bool { !model.isDemo && !(model.features.rules.never + model.features.rules.ask).isEmpty }

    var body: some View {
        if let tab = model.terminals.current {
            Split(beside: about, close: { about = false }) {
                VStack(spacing: 0) {
                    tabs(tab)
                    GeometryReader { box in
                        let layout = box.size.width >= 700 ? AnyLayout(HStackLayout(spacing: 0)) : AnyLayout(VStackLayout(spacing: 0))
                        layout {
                            face(tab, second == nil ? "" : tab.server)
                            if let second { Ink.line.frame(width: box.size.width >= 700 ? 1 : nil, height: box.size.width >= 700 ? nil : 1); face(second, second.server) }
                        }
                    }
                }
            } details: { TerminalDetails(server: tab.server).id(tab.server) }
        } else { beginning }
    }

    @Environment(\.pageWidth) private var width
    private var second: TerminalCenter.Tab? { model.terminals.second }
    private func face(_ tab: TerminalCenter.Tab, _ name: String) -> some View {
        VStack(spacing: 0) {
            if !name.isEmpty { Text(name).font(.sized(12.5, .semibold)).foregroundStyle(Ink.text2).frame(maxWidth: .infinity, alignment: .leading).padding(.horizontal, 14).frame(height: 28).background(Ink.hover) }
            TerminalFace(tab: tab).id(tab.id)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    private func tabs(_ current: TerminalCenter.Tab) -> some View {
        HStack(spacing: 0) {
            ScrollView(.horizontal) {
                HStack(spacing: 0) {
                    ForEach(model.terminals.sessions) { tab in
                        let on = tab.id == current.id || tab.id == second?.id
                        HStack(spacing: 8) {
                            if tab.session.ended != nil { Sign(kind: .waiting) }
                            Text(tab.server).foregroundStyle(on ? Ink.text : Ink.text2)
                            // Whoever types has to know where.
                            Text(model.server(tab.server)?.group ?? "").foregroundStyle(Ink.text3)
                            Button { model.terminals.close(tab.id) } label: { Image(systemName: "xmark").font(.sized(9, .bold)).foregroundStyle(Ink.text3).frame(width: 18, height: 18).contentShape(Rectangle()) }
                                .buttonStyle(.plain).accessibilityLabel("Close the session on \(tab.server)")
                        }
                        .font(.reading).lineLimit(1).padding(.leading, 15).padding(.trailing, 8).frame(height: 42 * Metrics.zoom).background(on ? Ink.terminal : .clear).environment(\.colorScheme, on ? .dark : scheme)
                        .overlay(alignment: .trailing) { Ink.line.frame(width: 1) }.contentShape(Rectangle()).onTapGesture { model.terminals.choose(tab.id) }
                        .accessibilityElement(children: .contain).accessibilityAddTraits(on ? .isSelected : [])
                    }
                    Menu { ForEach(possible) { server in Button(server.name) { model.terminal(on: server.name) } } } label: { Image(systemName: "plus").font(.sized(12, .medium)).frame(width: 34, height: 34).contentShape(Rectangle()) }
                        .menuStyle(.button).buttonStyle(.plain).menuIndicator(.hidden).foregroundStyle(Ink.text2).disabled(ruled).help(ruled ? TerminalSession.ruled : "New session").accessibilityLabel("New session")
                }
            }
            .scrollIndicators(.never)
            Menu {
                if second != nil { Button("Only One") { model.terminals.beside = nil }; Divider() }
                ForEach(model.terminals.sessions.filter { $0.id != current.id && $0.id != second?.id }) { tab in Button("\(tab.server) (open)") { model.terminals.beside = tab.id } }
                Section("A new session on") { ForEach(possible) { server in Button(server.name) { model.terminals.open(beside: server.name, model.client) } } }
            } label: { Label("Side by Side", systemImage: "rectangle.split.2x1").labelStyle(.iconOnly) }.menuStyle(.button).buttonStyle(.borderless).fixedSize().help("A second terminal beside this one").padding(.leading, 10)
            Button { about.toggle() } label: { Text("Details") }
                .buttonStyle(.quiet).help("About \(current.server)").accessibilityLabel("About \(current.server)")
            // By its name while there is room: an icon alone is not found.
            Button { model.openTerminal(current.server) } label: { FloatingLabel(short: width < 620) }
                .buttonStyle(.normal).disabled(ruled).help("A second shell on \(current.server) in a window of its own. It stays while you do something else (⇧⌘T)").padding(.leading, 6).padding(.trailing, 10)
        }
        .overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
    }
    @Environment(\.colorScheme) private var scheme

    /// Before the first session: where to?
    @ViewBuilder private var beginning: some View {
        if ruled {
            Beginning(title: "No shells while there are rules for commands", text: "What is typed into a shell cannot be checked against them. A command you run from here is checked, and shells open again when there is no rule for commands any more") {
                Button("Run a command") { model.show(.run) }.buttonStyle(model.primary)
                Button("See the rules") { model.show(security: .rules) }.buttonStyle(.normal)
            }
        } else if possible.isEmpty {
            Beginning(title: "No server to sign in to", text: "A shell needs a server that answers, that Fleet can connect to and that does not run Windows") {
                if model.servers.isEmpty { Button("Add a server") { model.addingServer = true }.buttonStyle(model.primary) }
            }
        } else { servers }
    }

    private var servers: some View {
        VStack(alignment: .leading, spacing: 0) {
            Head(text: "Open a shell on", more: "", height: 48) { Button("Run on several servers") { model.show(.run) }.buttonStyle(.quiet) }
            Ink.line.frame(height: 1)
            ScrollView {
                LazyVStack(spacing: 0) {
                    ForEach(possible) { server in
                        Line {
                            Sign(server.health).padding(.trailing, 9)
                            Text(server.name).fontWeight(.medium).frame(width: 150 * Metrics.zoom, alignment: .leading)
                            if width > 560 { Text(server.group).foregroundStyle(Ink.text2).frame(width: 130 * Metrics.zoom, alignment: .leading) }
                            if width > 760 { Text(server.system).foregroundStyle(Ink.text3) }
                            Spacer(minLength: 8)
                            Button("Open") { model.terminal(on: server.name) }.buttonStyle(.normal).accessibilityLabel("Open a shell on \(server.name)")
                            Button { model.openTerminal(server.name) } label: { FloatingLabel() }.buttonStyle(.normal).help("In a window of its own. It stays while you do something else").accessibilityLabel("Floating terminal on \(server.name)").padding(.leading, 8)
                        }
                        .onTapGesture { model.terminal(on: server.name) }
                    }
                }
            }
        }
    }
}

/// The terminal itself, with a word over it when its session is over.
private struct TerminalFace: View {
    @Environment(AppModel.self) private var model
    var tab: TerminalCenter.Tab

    var body: some View {
        TerminalSurface(session: tab.session).id(tab.id).padding(.leading, 18).padding(.vertical, 12).padding(.trailing, 4)
            .overlay {
                if let ended = tab.session.ended {
                    VStack(spacing: 12) {
                        Text(ended).font(.reading).foregroundStyle(Ink.text2).multilineTextAlignment(.center).frame(maxWidth: 340)
                        HStack { Button("Open again") { model.terminals.run(tab, model.client) }.buttonStyle(.normal); Button("Close") { model.terminals.close(tab.id) }.buttonStyle(.quiet) }
                    }
                    .frame(maxWidth: .infinity, maxHeight: .infinity).background(Ink.terminal.opacity(0.92))
                }
            }
            .background(Ink.terminal).environment(\.colorScheme, .dark).accessibilityLabel("Terminal on \(tab.server)")
    }
}

/// What belongs to the server one types on.
private struct TerminalDetails: View {
    @Environment(AppModel.self) private var model
    var server: String
    @State private var listeners: [Feature.Listener] = []

    var body: some View {
        let row = model.server(server), insight = model.insight(for: server)
        Parts {
            Text(server).font(.title)
            Text([row?.group ?? "", row?.system ?? ""].filter { !$0.isEmpty }.joined(separator: ", ")).foregroundStyle(Ink.text2).padding(.top, 2)
            if let insight { Text(insight.words).foregroundStyle(insight.kind == .offline ? Ink.red : Ink.amber).padding(.top, 2) }
            HStack(spacing: 6) {
                Button("Files") { model.files.begin(server); model.show(.files) }
                Button("Logs") { model.open(server, .logs) }
                Button("Open") { model.open(server) }
            }
            .buttonStyle(.normal).padding(.top, 13)
            if let row, row.cpu != nil {
                Part(title: "Load") { HStack { Text("CPU").foregroundStyle(Ink.text2); Spacer(); Gauge(value: row.cpu, limit: model.features.limits.cpu, usual: row.cpuHistory.usual, width: 110, name: "CPU") }.frame(height: 27 * Metrics.zoom)
                    HStack { Text("Memory").foregroundStyle(Ink.text2); Spacer(); Gauge(value: row.memory, limit: model.features.limits.memory, width: 110, name: "Memory") }.frame(height: 27 * Metrics.zoom)
                    HStack { Text("Disk").foregroundStyle(Ink.text2); Spacer(); Gauge(value: row.disk, limit: model.features.limits.disk, width: 110, name: "Disk") }.frame(height: 27 * Metrics.zoom) }
            }
            if !listeners.isEmpty {
                Part(title: "Listening") {
                    ForEach(listeners.prefix(5)) { item in
                        HStack(spacing: 8) {
                            Text(verbatim: "\(item.port)").font(.code())
                            Text(item.name ?? item.program ?? "").foregroundStyle(Ink.text2).lineLimit(1)
                            Spacer(minLength: 4)
                            Button("Tunnel") { model.tunnelTo = server; model.show(.tunnels) }.buttonStyle(.plain).foregroundStyle(Ink.text3)
                        }
                        .frame(height: 27 * Metrics.zoom)
                    }
                }
            }
            if model.features.has("guards") {
                Part(title: "Try something risky") {
                    Text("Give a command that takes it back. If you do not confirm in time, the server runs it by itself").foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
                    Button("Try something") { model.guardedServer = server }.buttonStyle(.normal).padding(.top, 9)
                }
            }
            if !model.features.scripts.isEmpty { Part(title: "Scripts") { ForEach(model.features.scripts.prefix(6)) { Fact(name: $0.name, about: $0.title ?? "") } } }
        }
        .font(.reading)
        .task { listeners = model.isDemo ? DemoFeatures().listeners : model.features.has("tunnels") ? (try? await model.client?.listeners(on: server)) ?? [] : [] }
    }
}
