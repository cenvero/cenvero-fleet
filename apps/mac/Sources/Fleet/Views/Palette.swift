// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Everything the app can do, by typing.
struct Palette: View {
    @Environment(AppModel.self) private var model
    @State private var chosen = 0
    @FocusState private var typing: Bool

    struct Entry: Identifiable {
        var id: String { title }
        var symbol, title, hint: String
        var action: @MainActor () -> Void
    }

    private var entries: [Entry] {
        var all: [Entry] = []
        for server in model.servers {
            all.append(Entry(symbol: "server.rack", title: server.name, hint: server.doing) { model.open(server.name) })
            all.append(Entry(symbol: "folder", title: "Files on \(server.name)", hint: "") { model.open(server.name, .files) })
            all.append(Entry(symbol: "arrow.down.circle", title: "Install updates on \(server.name)…", hint: "") { model.jobs.ask("install-updates", on: [server.name], in: model) })
            all.append(Entry(symbol: "arrow.clockwise", title: "Restart \(server.name)…", hint: "") { model.jobs.ask("restart", on: [server.name], in: model) })
            if server.hasTerminal { all.append(Entry(symbol: "apple.terminal", title: "Terminal on \(server.name)", hint: "") { model.openTerminal(server.name) }) }
            if server.health == .offline { all.append(Entry(symbol: "arrow.clockwise", title: "Reconnect \(server.name)", hint: "") { model.reconnect(server.name) }) }
        }
        for book in model.books.library.playbooks { all.append(Entry(symbol: "book.closed", title: book.title, hint: "Playbook") { UserDefaults.standard.set("fleet", forKey: "playbooks"); model.books.open(book.path, in: model); model.show(.playbooks) }) }
        for playbook in model.playbooks.library.playbooks { all.append(Entry(symbol: "book.closed", title: "Playbook \(playbook.name)", hint: "Ansible") { UserDefaults.standard.set("ansible", forKey: "playbooks"); model.playbooks.choose(playbook.path, in: model); model.show(.playbooks) }) }
        all.append(Entry(symbol: "plus", title: "Add a server", hint: "") { model.addingServer = true })
        all.append(Entry(symbol: "arrow.down.circle", title: "Look for updates on all servers", hint: "") { model.show(.updates); model.jobs.ask("check-updates", on: model.servers.filter { $0.health != .offline }.map(\.name), in: model) })
        all.append(Entry(symbol: "square.on.square", title: "Compare servers", hint: "") { model.show(.compare) })
        all.append(Entry(symbol: "ellipsis.curlybraces", title: "Run a command…", hint: "For engineers") { model.show(.run) })
        let words = model.query.lowercased().split(separator: " ")
        return Array(all.filter { entry in words.allSatisfy { (entry.title + " " + entry.hint).lowercased().contains($0) } }.prefix(6))
    }

    var body: some View {
        @Bindable var model = model
        let entries = entries
        VStack(spacing: 0) {
            HStack(spacing: 18) {
                Image(systemName: "magnifyingglass").font(.system(size: 22, weight: .medium)).foregroundStyle(.secondary)
                TextField("Find a server or something to do", text: $model.query).textFieldStyle(.plain).font(.system(size: 24)).focused($typing)
            }
            .padding(.horizontal, 30).frame(height: 84)
            if !entries.isEmpty {
                VStack(spacing: 2) {
                    ForEach(Array(entries.enumerated()), id: \.element.id) { index, entry in
                        HStack(spacing: 18) {
                            Image(systemName: entry.symbol).font(.system(size: 17)).frame(width: 24).foregroundStyle(Ink.accent)
                            Text(entry.title).font(.system(size: 17, weight: .medium))
                            Spacer()
                            Text(entry.hint).font(.reading).foregroundStyle(.secondary).lineLimit(1)
                        }
                        .padding(.horizontal, 18).frame(height: 56)
                        .background(index == chosen ? Ink.text.opacity(0.10) : .clear, in: RoundedRectangle(cornerRadius: 18, style: .continuous))
                        .contentShape(Rectangle())
                        .onTapGesture { run(entry) }
                    }
                }
                .padding(.horizontal, 12).padding(.bottom, 14)
            }
        }
        .frame(width: 720)
        .glassEffect(.regular, in: RoundedRectangle(cornerRadius: 34, style: .continuous))
        .shadow(color: .black.opacity(0.35), radius: 40, y: 20)
        .onAppear { typing = true }
        .onChange(of: model.query) { chosen = 0 }
        .onKeyPress(.downArrow) { chosen = min(chosen + 1, max(0, entries.count - 1)); return .handled }
        .onKeyPress(.upArrow) { chosen = max(chosen - 1, 0); return .handled }
        .onKeyPress(.escape) { model.paletteOpen = false; return .handled }
        .onSubmit { if entries.indices.contains(chosen) { run(entries[chosen]) } }
    }

    private func run(_ entry: Entry) {
        model.paletteOpen = false
        entry.action()
    }
}
