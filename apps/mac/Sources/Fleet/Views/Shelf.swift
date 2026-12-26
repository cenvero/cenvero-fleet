

import FleetKit
import SwiftUI

/// Where a server lies that one has taken, with what can be done with it. On the
/// page of a server it is that server.
struct Shelf: View {
    @Environment(AppModel.self) private var model
    @Environment(\.accessibilityReduceMotion) private var still

    private var shown: Bool {
        if model.current != nil { return true }
        switch model.page {
        case .home, .servers, .group: return !model.marked.isEmpty
        default: return false
        }
    }

    var body: some View {
        let servers = model.inHand
        ZStack {
            if shown, !servers.isEmpty {
                HStack(spacing: 2) {
                    target(servers).padding(.trailing, 8)
                    Ink.line.frame(width: 1, height: 42).padding(.trailing, 6)
                    if servers.count == 1 { one(servers[0]) } else { many(servers) }
                }
                .padding(.leading, 17).padding(.trailing, 12).frame(height: 84)
                .glassEffect(.regular, in: RoundedRectangle(cornerRadius: 30, style: .continuous))
                .shadow(color: .black.opacity(0.24), radius: 24, y: 10)
                .padding(.bottom, 22)
                .transition(still ? .opacity : .move(edge: .bottom).combined(with: .opacity))
            }
        }
        .animation(still ? nil : .snappy(duration: 0.26), value: shown)
        .animation(.snappy(duration: 0.2), value: servers.map(\.name))
    }

    /// What the shelf is about, always with its name.
    @ViewBuilder private func target(_ servers: [Server]) -> some View {
        if servers.count == 1, let server = servers.first {
            Menu {
                Section("Color") {
                    ForEach(Tone.allCases) { tone in
                        Toggle(tone.name, isOn: Binding(get: { model.tone(server.name) == tone }, set: { _ in model.paint(server.name, tone) }))
                    }
                }
                Divider()
                ServerActions(names: [server.name])
            } label: {
                HStack(spacing: 13) {
                    Machine(tone: model.tone(server.name), width: 43, lit: server.health != .offline)
                    VStack(alignment: .leading, spacing: 1) {
                        Text(server.name).font(.system(size: 15, weight: .semibold)).lineLimit(1)
                        Text(server.doing).font(.system(size: 12)).foregroundStyle(server.health == .offline ? Ink.red : Ink.text2).lineLimit(1)
                    }
                    .frame(maxWidth: 150, alignment: .leading)
                    Image(systemName: "chevron.down").font(.system(size: 10, weight: .bold)).foregroundStyle(Ink.text3)
                }
                .contentShape(Rectangle())
            }
            .menuStyle(.button).buttonStyle(.plain).menuIndicator(.hidden).fixedSize().help("More about \(server.name)")
        } else {
            HStack(spacing: 13) {
                ZStack {
                    ForEach(Array(servers.prefix(3).enumerated()), id: \.element.id) { index, server in
                        Machine(tone: model.tone(server.name), width: 36, lit: server.health != .offline).offset(x: CGFloat(index) * 15 - 15, y: CGFloat(index % 2) * 7 - 3)
                    }
                }
                .frame(width: 70)
                Text("\(servers.count) servers").font(.system(size: 15, weight: .semibold)).contentTransition(.numericText()).fixedSize()
                    .help(servers.map(\.name).joined(separator: ", "))
            }
        }
    }

    @ViewBuilder private func one(_ server: Server) -> some View {
        let jobs = model.jobs
        if model.current == nil { ShelfAction("Open", "arrow.up.forward.square") { model.open(server.name) } }
        if server.health == .offline {
            ShelfAction("Reconnect", "arrow.clockwise", Ink.accent) { model.reconnect(server.name) }
        } else {
            if server.hasTerminal { ShelfAction("Terminal", "apple.terminal") { model.openTerminal(server.name) } }
            ShelfAction("Files", "folder", Ink.blue) { model.open(server.name, .files) }
            if jobs.can("install-updates", [server]) { ShelfAction("Updates", "arrow.down.circle", Ink.purple) { jobs.ask("install-updates", on: [server.name], in: model) } }
        }
        ShelfAction("Compare", "square.split.2x1", Ink.green) { model.show(.compare) }
        more([server.name])
    }

    @ViewBuilder private func many(_ servers: [Server]) -> some View {
        let names = servers.map(\.name), jobs = model.jobs
        if jobs.can("install-updates", servers) { ShelfAction("Updates", "arrow.down.circle", Ink.purple) { jobs.ask("install-updates", on: names, in: model) } }
        if jobs.can("service", servers) { ShelfAction("Service", "gearshape.2", Ink.blue) { jobs.ask("service", on: names, with: ["action": "restart"], in: model) } }
        ShelfAction("Compare", "square.split.2x1", Ink.green) { model.show(.compare) }
        if jobs.can("restart", servers) { ShelfAction("Restart", "arrow.clockwise", Ink.accent) { jobs.ask("restart", on: names, in: model) } }
        more(names)
        Button { withAnimation(.snappy(duration: 0.2)) { model.marked = [] } } label: { Image(systemName: "xmark").font(.system(size: 11, weight: .bold)).foregroundStyle(Ink.text3).frame(width: 28, height: 28).contentShape(Rectangle()) }
            .buttonStyle(.plain).keyboardShortcut(.cancelAction).accessibilityLabel("Take none")
    }

    private func more(_ names: [String]) -> some View {
        Menu { ServerActions(names: names) } label: { ShelfFace(title: "More", symbol: "ellipsis", tint: Ink.text) }
            .menuStyle(.button).buttonStyle(.plain).menuIndicator(.hidden).fixedSize()
    }
}

/// One thing to do, as a sign with its name below it.
private struct ShelfAction: View {
    var title, symbol: String
    var tint: Color
    var action: () -> Void
    init(_ title: String, _ symbol: String, _ tint: Color = Ink.text, action: @escaping () -> Void) { (self.title, self.symbol, self.tint, self.action) = (title, symbol, tint, action) }

    var body: some View { Button(action: action) { ShelfFace(title: title, symbol: symbol, tint: tint) }.buttonStyle(.plain) }
}

private struct ShelfFace: View {
    var title, symbol: String
    var tint: Color
    @State private var hovering = false

    var body: some View {
        VStack(spacing: 6) {
            Image(systemName: symbol).font(.system(size: 19, weight: .medium)).foregroundStyle(tint).frame(height: 23)
            Text(title).font(.system(size: 12, weight: .medium)).foregroundStyle(Ink.text).lineLimit(1)
        }
        .frame(minWidth: 72).frame(height: 62)
        .background(hovering ? Ink.text.opacity(0.08) : .clear, in: RoundedRectangle(cornerRadius: 17, style: .continuous))
        .contentShape(Rectangle()).onHover { hovering = $0 }.animation(.smooth(duration: 0.15), value: hovering)
    }
}
