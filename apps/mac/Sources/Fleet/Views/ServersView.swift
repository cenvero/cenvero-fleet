// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Every server, or those of a group: as things one can take, or as a list.
struct ServersView: View {
    @Environment(AppModel.self) private var model
    @AppStorage("serversAsList") private var asList = false
    @State private var words = ""
    @State private var health: Health?
    @State private var width: CGFloat = 1000

    /// Above this many a list is easier to look through.
    private static let many = 60

    private var title: String { if case .group(let name) = model.page { name } else { "Servers" } }
    private var found: [Server] {
        let looked = words.lowercased().split(separator: " ")
        return model.visibleServers.filter { server in
            (health == nil || health == server.health) && looked.allSatisfy { "\(server.name) \(server.group) \(server.system) \(server.doing)".lowercased().contains($0) }
        }
    }

    var body: some View {
        let servers = found, all = model.visibleServers, list = asList || servers.count > Self.many
        Page(spacing: 28) {
            PageHeader(title: title, subtitle: all.count == 1 ? "1 server" : "\(all.count) servers") {
                SearchField(prompt: "Name, system or what it does", text: $words).frame(width: 250)
                Switcher(options: [(false, "Tiles"), (true, "List")], chosen: $asList)
            }
            .onGeometryChange(for: CGFloat.self) { $0.size.width } action: { width = $0 }
            if all.isEmpty {
                Beginning(symbol: "server.rack", text: "There is no server here yet. Fleet needs an address and a way to sign in once.") { Button("Add a server") { model.addingServer = true }.buttonStyle(.main) }
            } else if servers.isEmpty {
                ContentUnavailableView.search(text: words).frame(maxWidth: .infinity)
            }
            let groups = servers.reduce(into: [String]()) { if !$0.contains($1.group) { $0.append($1.group) } }
            ForEach(groups, id: \.self) { name in
                let members = servers.filter { $0.group == name }
                VStack(alignment: .leading, spacing: 0) {
                    if groups.count > 1 { SectionTitle(name, more: members.count == 1 ? "1 server" : "\(members.count) servers") }
                    if list {
                        LazyVStack(spacing: 0) { ForEach(members) { ServerRow(server: $0) } }.panel(padding: 7)
                    } else {
                        LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: 16), count: max(1, Int((width + 16) / 260))), spacing: 16) { ForEach(members) { ServerCard(server: $0) } }
                    }
                }
            }
        }
        // Next to the things: nothing is taken any more.
        .background { Color.clear.contentShape(Rectangle()).onTapGesture { withAnimation(.snappy(duration: 0.2)) { model.marked = [] } } }
    }
}

/// A server as a thing on a tile. One click takes it, the next opens it.
struct ServerCard: View {
    @Environment(AppModel.self) private var model
    var server: Server
    @State private var hovering = false

    var body: some View {
        let taken = model.marked.contains(server.name), tone = model.tone(server.name), shape = RoundedRectangle(cornerRadius: Metrics.tile, style: .continuous)
        Button { choose() } label: {
            VStack(alignment: .leading, spacing: 0) {
                HStack(alignment: .top, spacing: 13) {
                    Machine(tone: tone, width: 64, lit: server.health != .offline).padding(.leading, -4)
                    VStack(alignment: .leading, spacing: 3) {
                        Text(server.name).font(.heading).tracking(-0.4).foregroundStyle(Ink.text).lineLimit(1)
                        Text(server.doing).font(.quiet).foregroundStyle(server.health == .offline ? Ink.red : Ink.text2).lineLimit(1)
                    }
                    .padding(.top, 3)
                    Spacer(minLength: 0)
                    Light(health: server.health, size: 8).padding(.top, 9)
                }
                Spacer(minLength: 0)
                if let cpu = server.cpu {
                    HStack(spacing: 7) {
                        Text("Processor").font(.quiet).foregroundStyle(Ink.text2)
                        Text(cpu.percent).font(.unit(14.5, .semibold)).foregroundStyle(Ink.text).contentTransition(.numericText())
                    }
                    .padding(.bottom, 42)
                }
            }
            .padding(.horizontal, 18).padding(.vertical, 17)
            .frame(height: 168, alignment: .top).frame(maxWidth: .infinity, alignment: .leading)
            .background(alignment: .bottom) { if server.cpuHistory.count > 1 { Curve(series: server.cpuHistory, tint: tone.ink).frame(height: 42).padding(.bottom, 5) } }
            .clipShape(shape)
            .panel(padding: 0, lifted: hovering, tint: tone.ink)
            .overlay { if taken { RoundedRectangle(cornerRadius: Metrics.tile + 4, style: .continuous).strokeBorder(Ink.accent, lineWidth: 2).padding(-4) } }
            .contentShape(shape)
        }
        .buttonStyle(.plain).onHover { hovering = $0 }.animation(.smooth(duration: 0.18), value: hovering)
        .contextMenu { ServerActions(names: model.about(server.name)) }
        .accessibilityLabel("\(server.name), \(server.words), \(server.doing)").accessibilityHint(taken ? "Opens it" : "Takes it").accessibilityAddTraits(taken ? .isSelected : [])
        .accessibilityAction(named: "Open") { model.open(server.name) }
    }

    private func choose() { if NSEvent.modifierFlags.contains(.command) || NSEvent.modifierFlags.contains(.shift) { model.mark(server.name) } else { model.pick(server.name) } }
}

extension Server {
    /// How it is, in words, for those who do not see the light.
    var words: String {
        switch health {
        case .ok: "healthy"
        case .attention: "needs attention"
        case .offline: "offline"
        case .pending: "waiting for its first reading"
        }
    }
}

/// A server in the list that takes the place of the tiles when there are many.
struct ServerRow: View {
    @Environment(AppModel.self) private var model
    var server: Server
    @State private var hovering = false

    var body: some View {
        let taken = model.marked.contains(server.name)
        Button { if NSEvent.modifierFlags.contains(.command) || NSEvent.modifierFlags.contains(.shift) { model.mark(server.name) } else { model.pick(server.name) } } label: {
            HStack(spacing: 14) {
                Machine(tone: model.tone(server.name), width: 32, lit: server.health != .offline)
                Text(server.name).font(.system(size: 14.5, weight: .semibold)).lineLimit(1).frame(width: 150, alignment: .leading)
                Light(health: server.health, size: 7)
                Text(server.doing).font(.system(size: 14)).foregroundStyle(server.health == .offline ? Ink.red : Ink.text2).lineLimit(1)
                Spacer(minLength: 12)
                Text(server.system).font(.quiet).foregroundStyle(Ink.text3).lineLimit(1).frame(width: 150, alignment: .leading)
                reading("Processor", server.cpu); reading("Memory", server.memory); reading("Disk", server.disk)
            }
            .foregroundStyle(Ink.text).padding(.horizontal, 13).frame(height: 48)
            .background(taken ? Ink.accent.opacity(0.17) : hovering ? Ink.text.opacity(0.05) : .clear, in: RoundedRectangle(cornerRadius: 15, style: .continuous)).contentShape(Rectangle())
        }
        .buttonStyle(.plain).onHover { hovering = $0 }.contextMenu { ServerActions(names: model.about(server.name)) }
        .accessibilityLabel("\(server.name), \(server.words), \(server.doing)").accessibilityAddTraits(taken ? .isSelected : [])
    }

    private func reading(_ name: String, _ value: Double?) -> some View {
        VStack(alignment: .trailing, spacing: 0) {
            Text(value?.percent ?? "–").font(.unit(13.5, .medium)).foregroundStyle((value ?? 0) > 0.85 ? Ink.amber : Ink.text)
            Text(name).font(.system(size: 10.5)).foregroundStyle(Ink.text3)
        }
        .frame(width: 62, alignment: .trailing)
    }
}
