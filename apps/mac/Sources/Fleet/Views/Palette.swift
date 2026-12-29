// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Everything there is and everything the app can do, by typing. What concerns
/// the server that was found comes right after it.
struct Palette: View {
    @Environment(AppModel.self) private var model
    @State private var chosen = 0
    @FocusState private var typing: Bool

    struct Entry: Identifiable {
        var id: String { group + title + about }
        var group: String
        var symbol = ""
        var sign: Sign.Kind?
        var title: String
        var about = ""
        var keys = ""
        /// Other words people look for it with.
        var also = ""
        var action: @MainActor () -> Void
    }

    // MARK: What there is

    private func about(_ server: Server) -> [Entry] {
        let group = "On \(server.name)", jobs = model.jobs, updates = model.updates(server.name)
        var all: [Entry] = []
        if server.health == .offline { all.append(Entry(group: group, symbol: "arrow.clockwise", title: "Reconnect") { model.reconnect(server.name) }) } else {
            if server.hasTerminal { all.append(Entry(group: group, symbol: "terminal", title: "Open a shell", keys: "⌘T") { model.terminal(on: server.name) }) }
            if server.hasTerminal { all.append(Entry(group: group, symbol: FloatingLabel.symbol, title: "Open a floating terminal", about: "a window of its own", keys: "⇧⌘T", also: "shell second window detach") { model.openTerminal(server.name) }) }
            all.append(Entry(group: group, symbol: "folder", title: "Browse files", keys: "⇧⌘F") { model.files.begin(server.name); model.show(.files) })
            if model.features.has("tunnels") && server.hasTunnels { all.append(Entry(group: group, symbol: "point.topleft.down.to.point.bottomright.curvepath", title: "Open a tunnel") { model.tunnelTo = server.name; model.show(.tunnels) }) }
            all.append(Entry(group: group, symbol: "text.alignleft", title: "Read logs") { model.open(server.name, .logs) })
            if model.features.has("ports") { all.append(Entry(group: group, symbol: "network", title: "See its ports and firewall", also: "ufw open close port") { model.open(server.name, .network) }) }
            if model.features.has("health") { all.append(Entry(group: group, symbol: "checklist", title: "Check it thoroughly", also: "health doctor") { model.open(server.name, .health) }) }
            if model.features.has("drift") { all.append(Entry(group: group, symbol: "doc.badge.clock", title: "Watch files on it", also: "drift changed configuration") { model.open(server.name, .changes) }) }
            if model.features.has("guards") { all.append(Entry(group: group, symbol: "arrow.uturn.backward", title: "Try something risky", about: "goes back by itself", also: "guard undo dead man") { model.guardedServer = server.name }) }
            if model.features.has("connection") { all.append(Entry(group: group, symbol: "slider.horizontal.3", title: "Configuration", about: "address, port, group", also: "settings config ssh key move") { model.configuring = server }) }
            if jobs.can("install-updates", [server]) { all.append(Entry(group: group, symbol: "arrow.down.to.line", title: updates > 0 ? "Install \(updates) updates" : "Install updates", about: "asks first") { jobs.ask("install-updates", on: [server.name], in: model) }) }
            if jobs.can("restart", [server]) { all.append(Entry(group: group, symbol: "power", title: "Restart", about: "asks first", keys: "⇧⌘R") { jobs.ask("restart", on: [server.name], in: model) }) }
        }
        return all
    }

    private var things: [Entry] {
        var all = Destination.main.map { place in Entry(group: "Pages", symbol: place.symbol, title: place.title, also: place.also) { model.visit(place) } }
        for room in Room.allCases {
            for place in model.pages(of: room) { all.append(Entry(group: "Pages", symbol: place.symbol, title: place.title, about: room.title, also: "\(place.also) \(place.about)") { model.visit(place) }) }
        }
        for group in model.grouped { all.append(Entry(group: "Pages", symbol: "folder", title: group.name, about: group.servers.count == 1 ? "group with 1 server" : "group with \(group.servers.count) servers", also: group.tag.expression) { model.show(.group(group.name)) }) }
        all.append(Entry(group: "Do", symbol: "plus", title: "New server", keys: "⌘N", also: "add host enroll") { model.addingServer = true })
        all.append(Entry(group: "Do", symbol: "folder.badge.plus", title: "New group", keys: "⇧⌘N", also: "make tag servers together") { model.newGroup() })
        all.append(Entry(group: "Do", symbol: "square.stack", title: "Run a command on several servers", also: "exec ssh all") { model.show(.run) })
        all.append(Entry(group: "Do", symbol: "square.split.2x1", title: "Compare servers", also: "diff version package") { model.show(.compare) })
        all.append(Entry(group: "Do", symbol: "arrow.down.to.line", title: "Look for updates on all servers", also: "apt patch upgrade") { model.show(.updates); model.jobs.ask("check-updates", on: model.servers.filter { $0.health != .offline }.map(\.name), in: model) })
        if model.features.has("backups") { all.append(Entry(group: "Do", symbol: "externaldrive", title: "Back up Fleet now", also: "export save") { model.attempt("Fleet is backed up") { try await model.client?.makeBackup() } }) }
        if model.features.has("tokens") { all.append(Entry(group: "Do", symbol: "person.badge.key", title: "Give somebody access", also: "token permission script agent") { model.show(security: .access); model.newAccess = true }) }
        if model.features.has("syncs") { all.append(Entry(group: "Do", symbol: "arrow.triangle.2.circlepath", title: "Keep a folder the same", also: "sync mirror rsync") { model.files.same = true; model.show(.files); model.files.beginning = FilesModel.Pair.empty }) }
        if model.features.has("inventory") { all.append(Entry(group: "Do", symbol: "tablecells", title: "Save a table of all servers", also: "inventory csv export") { MachineTable.save("csv", model) }) }
        for (tab, feature, title, also) in [(1, "notify", "Tell a chat when something happens", "slack webhook notification"), (5, "alerts", "Change when Fleet warns", "limit threshold alert"), (6, "helpers", "Teach an AI helper to use Fleet", "claude codex skill agent"), (4, "settings", "All settings of Fleet", "config")] where model.features.has(feature) {
            all.append(Entry(group: "Do", symbol: "gearshape", title: title, about: "Settings", also: also) { model.settingsTab = tab; model.settings() })
        }
        for book in model.books.library.playbooks { all.append(Entry(group: "Playbooks", symbol: "list.bullet.rectangle", title: book.title, about: book.name) { model.remembered = .fleet; model.books.open(book.path, in: model); model.show(.automation) }) }
        for book in model.playbooks.library.playbooks { all.append(Entry(group: "Playbooks", symbol: "list.bullet.rectangle", title: book.name, about: "Ansible") { model.remembered = .ansible; model.playbooks.choose(book.path, in: model); model.show(.automation) }) }
        for item in model.features.schedules.schedules { all.append(Entry(group: "Elsewhere", symbol: "clock", title: item.name, about: "schedule on \(item.server)", also: item.command) { model.show(automation: .schedules) }) }
        for tunnel in model.features.tunnels { all.append(Entry(group: "Elsewhere", symbol: "point.topleft.down.to.point.bottomright.curvepath", title: tunnel.name, about: "tunnel to \(tunnel.server):\(tunnel.port)") { model.show(.tunnels) }) }
        for secret in model.features.secrets { all.append(Entry(group: "Elsewhere", symbol: "lock", title: secret.name, about: "secret") { model.show(security: .secrets) }) }
        for script in model.features.scripts { all.append(Entry(group: "Elsewhere", symbol: "text.alignleft", title: script.title ?? script.name, about: "script", also: script.name) { model.show(automation: .scripts) }) }
        for sync in model.features.syncs { all.append(Entry(group: "Elsewhere", symbol: "arrow.triangle.2.circlepath", title: sync.name ?? sync.local, about: "folder kept the same", also: sync.server) { model.files.same = true; model.show(.files) }) }
        return all
    }

    private var entries: [Entry] {
        let words = model.query.lowercased().split(separator: " ")
        func fits(_ text: String) -> Bool { let text = text.lowercased(); return words.allSatisfy { text.contains($0) } }
        let servers = model.servers.map { server in Entry(group: "Servers", sign: server.health == .offline ? .failed : model.insight(for: server.name) != nil ? .warning : .fine, title: server.name, about: [server.doing, server.group].filter { !$0.isEmpty }.joined(separator: ", ")) { model.open(server.name) } }
        guard !words.isEmpty else { return Array((model.taken.map(about) ?? []) + things.filter { $0.group == "Do" } + servers.prefix(6)).prefix(12).map(\.self) }
        // Words can name a server and something to do there: "db restart".
        let named = model.servers.first { server in words.contains { server.name.lowercased().hasPrefix($0) } } ?? model.taken
        let found = servers.filter { fits("\($0.title) \($0.about)") }.prefix(5), there = named.map(about)?.filter { entry in found.contains { $0.title == named?.name } && words.count == 1 || fits("\(named?.name ?? "") \(entry.title) \(entry.also)") } ?? []
        return Array((Array(found) + there + things.filter { fits("\($0.title) \($0.about) \($0.also)") }).prefix(13))
    }

    // MARK: How it looks

    var body: some View {
        @Bindable var model = model
        let entries = entries
        VStack(spacing: 0) {
            HStack(spacing: 11) {
                Image(systemName: "magnifyingglass").font(.sized(14, .medium)).foregroundStyle(Ink.text3)
                TextField("Search or run", text: $model.query, prompt: Text("A server, a page, or something to do")).textFieldStyle(.plain).font(.sized(17)).focused($typing)
            }
            .padding(.horizontal, 18).frame(height: 52)
            Ink.line.frame(height: 1)
            if entries.isEmpty { Text("Nothing found").font(.reading).foregroundStyle(Ink.text3).padding(18).frame(maxWidth: .infinity, alignment: .leading) } else {
                VStack(alignment: .leading, spacing: 0) {
                    ForEach(Array(entries.enumerated()), id: \.element.id) { index, entry in
                        if index == 0 || entries[index - 1].group != entry.group { Text(entry.group).font(.label).foregroundStyle(Ink.text3).padding(.horizontal, 12).padding(.top, index == 0 ? 4 : 10).padding(.bottom, 5) }
                        row(entry, index == chosen).onTapGesture { run(entry) }.onHover { if $0 { chosen = index } }
                    }
                }
                .padding(8)
            }
        }
        .frame(maxWidth: 640).background(Ink.raised, in: RoundedRectangle(cornerRadius: 12, style: .continuous)).overlay { RoundedRectangle(cornerRadius: 12, style: .continuous).strokeBorder(Ink.edge) }
        .shadow(color: .black.opacity(0.35), radius: 36, y: 16)
        .onAppear { typing = true }
        .onChange(of: model.query) { chosen = 0 }
        .onKeyPress(.downArrow) { chosen = min(chosen + 1, max(0, entries.count - 1)); return .handled }
        .onKeyPress(.upArrow) { chosen = max(chosen - 1, 0); return .handled }
        .onKeyPress(.escape) { model.paletteOpen = false; return .handled }
        .onSubmit { if entries.indices.contains(chosen) { run(entries[chosen]) } }
    }

    private func row(_ entry: Entry, _ on: Bool) -> some View {
        HStack(spacing: 11) {
            Group { if let sign = entry.sign { Sign(kind: sign) } else { Image(systemName: entry.symbol).font(.sized(13)).foregroundStyle(Ink.text2) } }.frame(width: 18)
            Text(entry.title)
            Text(entry.about).foregroundStyle(Ink.text3)
            Spacer(minLength: 8)
            Text(on ? "↩" : entry.keys).font(.sized(12)).foregroundStyle(Ink.text3)
        }
        .font(.reading).lineLimit(1).padding(.horizontal, 12).frame(height: 35 * Metrics.zoom).background(on ? Ink.picked : .clear, in: RoundedRectangle(cornerRadius: 8, style: .continuous)).contentShape(Rectangle())
        .accessibilityElement(children: .combine).accessibilityAddTraits(on ? [.isButton, .isSelected] : .isButton)
    }

    private func run(_ entry: Entry) {
        model.paletteOpen = false
        entry.action()
    }
}
