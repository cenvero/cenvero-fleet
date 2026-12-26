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

    var current: Tab? { sessions.first { $0.id == chosen } ?? sessions.last }

    func open(on server: String, _ client: FleetClient?) {
        let tab = Tab(server: server)
        withAnimation(.snappy(duration: 0.22)) { sessions.append(tab); chosen = tab.id }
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
        withAnimation(.snappy(duration: 0.22)) {
            sessions.remove(at: index)
            if chosen == id { chosen = sessions.isEmpty ? nil : sessions[min(index, sessions.count - 1)].id }
        }
    }
}

/// Terminals in tabs, with what belongs to their server beside them.
struct TerminalPage: View {
    @Environment(AppModel.self) private var model
    @State private var width: CGFloat = 1000

    var body: some View {
        let terminals = model.terminals
        VStack(alignment: .leading, spacing: 22) {
            PageHeader(title: "Terminal", subtitle: terminals.sessions.isEmpty ? "A shell on any of your servers" : terminals.sessions.count == 1 ? "1 session open" : "\(terminals.sessions.count) sessions open") {
                Button { model.show(.run) } label: { Label("Run on several servers", systemImage: "square.stack") }.buttonStyle(.pill(.soft, 36))
                if !terminals.sessions.isEmpty { newSession }
            }
            if let tab = terminals.current {
                HStack(spacing: 0) {
                    VStack(spacing: 0) {
                        tabs(tab)
                        Ink.line.frame(height: 1)
                        TerminalFace(tab: tab)
                        Ink.line.frame(height: 1)
                        HStack(spacing: 9) {
                            Image(systemName: "lock").foregroundStyle(tab.session.ended == nil ? Ink.green : Ink.text3)
                            Text("SSH")
                            Text(model.server(tab.server)?.system ?? "").foregroundStyle(Ink.text3)
                            Spacer()
                        }
                        .font(.quiet).foregroundStyle(Ink.text2).padding(.horizontal, 20).frame(height: 40)
                    }
                    .background(Ink.terminal).environment(\.colorScheme, .dark)
                    if width > 900 { Inspector(server: tab.server).id(tab.server).frame(width: 288) }
                }
                .clipShape(RoundedRectangle(cornerRadius: Metrics.tile, style: .continuous)).panel(padding: 0)
            } else { beginning }
        }
        .foregroundStyle(Ink.text).padding(.horizontal, width < 900 ? Metrics.narrow : Metrics.page).padding(.top, Metrics.top).padding(.bottom, 24)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .onGeometryChange(for: CGFloat.self) { $0.size.width } action: { width = $0 }
    }

    private var possible: [Server] { model.servers.filter { $0.hasTerminal && $0.health != .offline } }

    private var newSession: some View {
        Menu {
            ForEach(possible) { server in Button(server.name) { model.terminal(on: server.name) } }
        } label: { Label("New session", systemImage: "plus") }
        .menuStyle(.button).buttonStyle(.main).menuIndicator(.hidden).fixedSize()
    }

    private func tabs(_ current: TerminalCenter.Tab) -> some View {
        HStack(spacing: 6) {
            ScrollView(.horizontal) {
                HStack(spacing: 6) {
                    ForEach(model.terminals.sessions) { tab in
                        let on = tab.id == current.id
                        HStack(spacing: 10) {
                            Light(health: tab.session.ended == nil ? .ok : .pending, size: 8)
                            Text(tab.server).font(.system(size: 14, weight: .medium)).foregroundStyle(on ? Ink.text : Ink.text2).lineLimit(1)
                            Button { model.terminals.close(tab.id) } label: { Image(systemName: "xmark").font(.system(size: 10, weight: .bold)).foregroundStyle(Ink.text3).frame(width: 20, height: 20).contentShape(Rectangle()) }
                                .buttonStyle(.plain).accessibilityLabel("Close the session on \(tab.server)")
                        }
                        .padding(.leading, 14).padding(.trailing, 8).frame(height: 36)
                        .background(on ? Color.white.opacity(0.10) : .clear, in: RoundedRectangle(cornerRadius: 11, style: .continuous))
                        .contentShape(Rectangle()).onTapGesture { model.terminals.chosen = tab.id }
                        .accessibilityElement(children: .contain).accessibilityAddTraits(on ? .isSelected : [])
                    }
                }
            }
            .scrollIndicators(.never)
            Spacer(minLength: 0)
            Button { model.openTerminal(current.server) } label: { Image(systemName: "macwindow.badge.plus").font(.system(size: 14, weight: .medium)).foregroundStyle(Ink.text2).frame(width: 34, height: 34).contentShape(Rectangle()) }
                .buttonStyle(.plain).help("A session in a window of its own").accessibilityLabel("Open a window")
        }
        .padding(.horizontal, 10).frame(height: 54)
    }

    /// Before the first session: the servers themselves.
    private var beginning: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 18) {
                Text("Where to?").font(.title).tracking(-0.6)
                LazyVGrid(columns: [GridItem(.adaptive(minimum: 150), spacing: 16)], spacing: 16) {
                    ForEach(possible) { server in
                        Button { model.terminal(on: server.name) } label: {
                            VStack(spacing: 9) {
                                Machine(tone: model.tone(server.name), width: 73)
                                Text(server.name).font(.system(size: 15, weight: .semibold)).lineLimit(1)
                                Text(server.system).font(.quiet).foregroundStyle(Ink.text3).lineLimit(1)
                            }
                            .frame(maxWidth: .infinity).frame(height: 146).panel(padding: 0)
                        }
                        .buttonStyle(.plain)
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
        TerminalSurface(session: tab.session).id(tab.id).padding(.leading, 18).padding(.vertical, 14).padding(.trailing, 6)
            .overlay {
                if let ended = tab.session.ended {
                    VStack(spacing: 14) {
                        Text(ended).font(.system(size: 15)).foregroundStyle(Ink.text2).multilineTextAlignment(.center).frame(maxWidth: 340)
                        HStack { Button("Open again") { model.terminals.run(tab, model.client) }.buttonStyle(.soft); Button("Close") { model.terminals.close(tab.id) }.buttonStyle(.bare) }
                    }
                    .frame(maxWidth: .infinity, maxHeight: .infinity).background(Ink.terminal.opacity(0.9))
                }
            }
            .accessibilityLabel("Terminal on \(tab.server)")
    }
}

/// What belongs to the server one types on.
private struct Inspector: View {
    @Environment(AppModel.self) private var model
    var server: String
    @State private var listeners: [Feature.Listener] = []

    var body: some View {
        let row = model.server(server)
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                HStack(spacing: 13) {
                    Machine(tone: model.tone(server), width: 54)
                    VStack(alignment: .leading, spacing: 2) { Text(server).font(.heading).tracking(-0.4).lineLimit(1); Text(row?.group ?? "").font(.quiet).foregroundStyle(Ink.text2).lineLimit(1) }
                    Spacer(minLength: 0)
                    Menu { ServerActions(names: [server]) } label: { Image(systemName: "ellipsis").foregroundStyle(Ink.text2).frame(width: 28, height: 28).contentShape(Rectangle()) }.menuStyle(.button).buttonStyle(.plain).menuIndicator(.hidden).fixedSize().accessibilityLabel("More for \(server)")
                }
                .padding(.bottom, 20)
                part("On this server") {
                    lead("Browse files", "folder", Ink.blue) { model.files.begin(server); model.show(.files) }
                    lead("Services", "gearshape.2", Ink.purple) { model.open(server, .services) }
                    lead("Logs", "doc.text", Ink.accent) { model.open(server, .logs) }
                    lead("Health", "heart.text.square", Ink.green) { model.open(server) }
                }
                if !listeners.isEmpty {
                    part("Listens here") {
                        ForEach(listeners.prefix(3)) { item in
                            HStack(spacing: 11) {
                                Image(systemName: "point.3.connected.trianglepath.dotted").font(.system(size: 14, weight: .medium)).foregroundStyle(Ink.purple).frame(width: 20)
                                VStack(alignment: .leading, spacing: 1) { Text(item.name ?? item.program ?? "Something").font(.system(size: 14, weight: .medium)).lineLimit(1); Text(verbatim: "Port \(item.port)").font(.quiet).foregroundStyle(Ink.text3) }
                                Spacer(minLength: 4)
                                Button("Tunnel") { model.tunnelTo = server; model.show(.tunnels) }.buttonStyle(.pill(.soft, 28))
                            }
                            .frame(height: 48)
                        }
                    }
                }
            }
            .padding(18)
        }
        .scrollBounceBehavior(.basedOnSize)
        .overlay(alignment: .leading) { Ink.line.frame(width: 1) }
        .task { listeners = model.isDemo ? DemoFeatures().listeners : model.features.has("tunnels") ? (try? await model.client?.listeners(on: server)) ?? [] : [] }
    }

    private func part(_ title: String, @ViewBuilder _ content: () -> some View) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Ink.line.frame(height: 1).padding(.bottom, 17)
            Text(title).font(.system(size: 13, weight: .medium)).foregroundStyle(Ink.text3).padding(.bottom, 6)
            content()
        }
        .padding(.bottom, 17)
    }

    private func lead(_ title: String, _ symbol: String, _ tint: Color, _ action: @escaping () -> Void) -> some View {
        Button(action: action) {
            HStack(spacing: 11) {
                Image(systemName: symbol).font(.system(size: 14, weight: .medium)).foregroundStyle(tint).frame(width: 20)
                Text(title).font(.system(size: 14.5, weight: .medium))
                Spacer()
                Image(systemName: "chevron.right").font(.system(size: 10.5, weight: .bold)).foregroundStyle(Ink.text3)
            }
            .frame(height: 41).contentShape(Rectangle())
        }
        .buttonStyle(.plain)
    }
}
