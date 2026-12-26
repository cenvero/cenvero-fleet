// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The fleet, or one of its groups: how things are, what needs the user, and
/// every server as a tile.
struct HomeView: View {
    @Environment(AppModel.self) private var model
    @State private var width: CGFloat = 1000

    static let gap: CGFloat = 22
    /// Above this many servers a list is easier to look through.
    private static let many = 40

    private var columns: Int { max(1, Int((width + Self.gap) / (280 + Self.gap))) }
    private func grid(_ count: Int, _ gap: CGFloat) -> [GridItem] { Array(repeating: GridItem(.flexible(), spacing: gap), count: count) }

    var body: some View {
        let servers = model.visibleServers, insights = model.visibleInsights
        Page {
            VStack(alignment: .leading, spacing: 0) {
                hero.onGeometryChange(for: CGFloat.self) { $0.size.width } action: { width = $0 }
                if servers.isEmpty { empty }
                ForEach(model.books.asking) { AskCard(run: $0).padding(.top, 44) }
                if !insights.isEmpty { needs(insights) }
                ForEach(model.generalInsights) { GeneralInsight(insight: $0).padding(.top, 24) }
                let groups = servers.reduce(into: [String]()) { if !$0.contains($1.group) { $0.append($1.group) } }
                ForEach(groups, id: \.self) { name in
                    section(name, servers.filter { $0.group == name }, list: servers.count > Self.many, wired: insights.isEmpty && name == groups.first)
                }
            }
            .wired(paused: !model.path.isEmpty)
        }
        .overlay(alignment: .bottom) { if !model.marked.isEmpty { actions.transition(.move(edge: .bottom).combined(with: .opacity)) } }
    }

    private func needs(_ insights: [Insight]) -> some View {
        let count = width > 760 && insights.count > 1 ? 2 : 1
        return LazyVGrid(columns: grid(count, 24), spacing: 24) {
            ForEach(Array(insights.enumerated()), id: \.element.id) { index, insight in
                let server = model.server(insight.server)
                NeedCard(insight: insight, paired: count > 1 && insights.contains { $0.detail.count > 52 })
                    .plugged(insight.server, inset: 62, live: server?.health != .offline, load: server?.cpu ?? 0, when: index < count)
                    .contextMenu { ServerActions(names: model.about(insight.server)) }
            }
        }
        .padding(.top, 44)
    }

    private func section(_ name: String, _ members: [Server], list: Bool, wired: Bool) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            SectionTitle(name, more: members.count == 1 ? "1 server" : "\(members.count) servers")
            if list {
                LazyVStack(spacing: 0) { ForEach(members) { ServerRow(server: $0) } }
            } else {
                LazyVGrid(columns: grid(columns, Self.gap), spacing: Self.gap) {
                    ForEach(Array(members.enumerated()), id: \.element.id) { index, server in
                        ServerTile(server: server).plugged(server.name, inset: 32, live: server.health != .offline, load: server.cpu ?? 0, when: wired && index < min(columns, 3))
                    }
                }
            }
        }
        .padding(.top, Metrics.section)
    }

    private var hero: some View {
        HStack(alignment: .center, spacing: 40) {
            Statement(title: model.headline, subtitle: model.subline, width: 520)
            Spacer(minLength: 0)
            if width > 720 {
                Computer(connected: model.online).frame(width: 212)
                    .shadow(color: Color(hex: 0xFF7832, opacity: 0.22), radius: 46, y: 18)
                    .anchorPreference(key: Plugs.self, value: .bounds) { .init(foot: $0) }
                    .padding(.trailing, 68)
            }
        }
        .frame(minHeight: 214)
    }

    /// What can be done with the marked servers.
    private var actions: some View {
        let names = model.marked.sorted(), servers = names.compactMap(model.server), jobs = model.jobs
        return HStack(spacing: 10) {
            Text(names.count == 1 ? names[0] : "\(names.count) servers").font(.system(size: 16, weight: .semibold)).contentTransition(.numericText()).padding(.leading, 18).padding(.trailing, 8)
            if jobs.can("install-updates", servers) { Button("Install updates") { jobs.ask("install-updates", on: names, in: model) } }
            if jobs.can("service", servers) { Button("Restart a service") { jobs.ask("service", on: names, with: ["action": "restart"], in: model) } }
            if jobs.can("restart", servers) { Button("Restart") { jobs.ask("restart", on: names, in: model) } }
            Menu { ServerActions(names: names) } label: { Image(systemName: "ellipsis") }.menuIndicator(.hidden).menuStyle(.button).fixedSize().accessibilityLabel("More")
            Button { withAnimation(.smooth(duration: 0.2)) { model.marked = [] } } label: { Image(systemName: "xmark") }.accessibilityLabel("Mark none").keyboardShortcut(.cancelAction)
        }
        .buttonStyle(.pill(.soft, 42)).padding(9)
        .glassEffect(.regular, in: Capsule()).shadow(color: .black.opacity(0.28), radius: 30, y: 12).padding(.bottom, 30)
    }

    private var empty: some View {
        VStack(alignment: .leading, spacing: 26) {
            Text("Give Fleet the address of a server you can sign in to. It installs a small agent there, and from then on the server is wired to this Mac.")
                .font(.system(size: 17)).foregroundStyle(Ink.text2).lineSpacing(4).frame(maxWidth: 480, alignment: .leading)
            Button("Add a server") { model.addingServer = true }.buttonStyle(.pill(.main, 52))
        }
        .padding(.top, 30)
    }
}

/// Something that needs the user: what it is, how it came, what helps.
private struct NeedCard: View {
    @Environment(AppModel.self) private var model
    @Environment(\.colorScheme) private var scheme
    @Environment(\.colorSchemeContrast) private var contrast
    var insight: Insight
    /// Another one stands beside it, whose buttons are at the same height.
    var paired = false

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: Metrics.hero, style: .continuous), course = insight.series.compactMap(\.self).count > 1
        VStack(alignment: .leading, spacing: 0) {
            Text(insight.title).font(.title).tracking(-0.45).lineLimit(2).fixedSize(horizontal: false, vertical: true)
            Text(insight.detail).font(.system(size: 16)).foregroundStyle(scheme == .dark ? Color(hex: 0xD3C5BF) : Color(hex: 0x6D4A44)).lineLimit(2).frame(minHeight: paired ? 42 : nil, alignment: .top).help(insight.detail).padding(.top, 8)
            HStack(spacing: 12) {
                ForEach(Array(insight.actions.prefix(2).enumerated()), id: \.element) { index, action in
                    Button(action.title) { model.act(insight, action) }.buttonStyle(.pill(index == 0 ? .hot : .soft, 42))
                }
            }
            .padding(.top, 24)
            Spacer(minLength: 0)
        }
        .padding(.horizontal, 34).padding(.top, 34).padding(.bottom, course ? 0 : 34)
        .frame(maxWidth: .infinity, minHeight: course ? 316 : 200, alignment: .topLeading)
        .background(alignment: .bottom) { if course { Curve(series: insight.series, tint: Ink.red, limit: insight.kind == .diskFull).frame(height: 128) } }
        .background { shape.fill(LinearGradient(colors: scheme == .dark ? [Color(hex: 0xFF7A72, opacity: 0.17), Color(hex: 0xFF7A72, opacity: 0.06)] : [Color(hex: 0xFFE3DE), Color(hex: 0xFFF0EC)], startPoint: .topLeading, endPoint: .bottomTrailing)) }
        .clipShape(shape)
        .overlay { if contrast == .increased { shape.strokeBorder(Ink.red) } }
        .contentShape(shape).onTapGesture { model.open(insight.server) }
        .accessibilityElement(children: .contain).accessibilityAction(named: "Open \(insight.server)") { model.open(insight.server) }
    }
}

/// One server: its name, what it does, how busy it is. More shows under the pointer.
private struct ServerTile: View {
    @Environment(AppModel.self) private var model
    var server: Server
    @State private var hovering = false

    var body: some View {
        let marked = model.marked.contains(server.name)
        // With the command key, as in the Finder, a click marks instead of opening.
        Button { if NSEvent.modifierFlags.contains(.command) { model.mark(server.name) } else { model.open(server.name) } } label: {
            VStack(alignment: .leading, spacing: 0) {
                HStack {
                    Text(server.name).font(.heading).tracking(-0.2).lineLimit(1)
                    Spacer(minLength: 10)
                    if hovering || !model.marked.isEmpty { MarkSign(name: server.name) } else { Light(health: server.health).frame(width: 9, height: 20) }
                }
                Text(second).font(.reading).foregroundStyle(server.health == .offline ? Ink.red : Ink.text2).lineLimit(1).contentTransition(.opacity).padding(.top, 3)
                Spacer(minLength: 0)
                HStack(alignment: .bottom, spacing: 20) {
                    Slats(value: server.cpu ?? 0, count: 30, dimmed: server.cpu == nil).frame(height: 14).padding(.bottom, 4)
                    if let cpu = server.cpu {
                        Text("\(Text("\(Int((cpu * 100).rounded()))").font(.system(size: 30, weight: .medium)).tracking(-0.9))\(Text("% busy").font(.reading).foregroundStyle(Ink.text2))")
                            .monospacedDigit().contentTransition(.numericText()).fixedSize()
                    }
                }
                .animation(.smooth, value: server.cpu)
            }
            .frame(height: 134).panel(padding: 26, lifted: hovering || marked)
            .overlay { if marked { RoundedRectangle(cornerRadius: Metrics.tile, style: .continuous).strokeBorder(Ink.accent, lineWidth: 2) } }
            .offset(y: hovering ? -2 : 0)
            .contentShape(RoundedRectangle(cornerRadius: Metrics.tile, style: .continuous))
        }
        .buttonStyle(.plain).onHover { hovering = $0 }.animation(.smooth(duration: 0.2), value: hovering)
        .contextMenu { ServerActions(names: model.about(server.name)) }
        .accessibilityLabel("\(server.name), \(server.doing), \(server.readings)")
    }

    private var second: String { hovering && server.memory != nil ? server.readings : server.doing }
}

private extension Server {
    var readings: String { "Memory \(memory?.percent ?? "unknown"), disk \(disk?.percent ?? "unknown")" }
}

/// Marks a server, to do something with several at once.
private struct MarkSign: View {
    @Environment(AppModel.self) private var model
    var name: String
    var body: some View {
        let marked = model.marked.contains(name)
        Image(systemName: marked ? "checkmark.circle.fill" : "circle").font(.system(size: 18)).foregroundStyle(marked ? Ink.accent : Ink.text3)
            .frame(width: 20, height: 20).contentShape(Rectangle().inset(by: -14)).onTapGesture { model.mark(name) }
            .accessibilityLabel(marked ? "Marked" : "Mark \(name)").accessibilityAddTraits(.isButton)
    }
}

/// A server in the list that takes the place of the tiles when there are many.
private struct ServerRow: View {
    @Environment(AppModel.self) private var model
    var server: Server
    @State private var hovering = false

    var body: some View {
        let marked = model.marked.contains(server.name)
        Button { if NSEvent.modifierFlags.contains(.command) { model.mark(server.name) } else { model.open(server.name) } } label: {
            HStack(spacing: 18) {
                if hovering || !model.marked.isEmpty { MarkSign(name: server.name) } else { Light(health: server.health).frame(width: 20) }
                Text(server.name).font(.system(size: 16, weight: .semibold)).lineLimit(1).frame(width: 190, alignment: .leading)
                Text(hovering && server.memory != nil ? server.readings : server.doing).font(.reading).foregroundStyle(Ink.text2).lineLimit(1)
                Spacer(minLength: 16)
                Slats(value: server.cpu ?? 0, dimmed: server.cpu == nil).frame(width: 150, height: 12)
                Text(server.cpu?.percent ?? "").font(.unit(15, .medium)).frame(width: 48, alignment: .trailing)
            }
            .padding(.horizontal, 14).frame(height: 56).background(marked ? Ink.accent.opacity(0.14) : hovering ? Ink.panel : .clear, in: RoundedRectangle(cornerRadius: Metrics.field, style: .continuous)).contentShape(Rectangle())
        }
        .buttonStyle(.plain).onHover { hovering = $0 }.contextMenu { ServerActions(names: model.about(server.name)) }
        .accessibilityLabel("\(server.name), \(server.doing), \(server.readings)")
    }
}

/// Something about the fleet itself, such as an update or a request.
private struct GeneralInsight: View {
    @Environment(AppModel.self) private var model
    var insight: Insight

    var body: some View {
        HStack(spacing: 20) {
            Image(systemName: insight.kind == .update ? "arrow.down.circle" : insight.kind == .approval ? "checkmark.circle" : "info.circle").font(.system(size: 22)).foregroundStyle(Ink.accent)
            VStack(alignment: .leading, spacing: 3) {
                Text(insight.title).font(.system(size: 17, weight: .semibold))
                if !insight.detail.isEmpty { Text(insight.detail).font(.reading).foregroundStyle(Ink.text2) }
            }
            Spacer()
            ForEach(insight.actions, id: \.self) { action in Button(action.title) { model.act(insight, action) }.buttonStyle(.soft) }
        }
        .panel(padding: 24)
    }
}

/// How a reading went, from edge to edge of what it lies in.
struct Curve: View {
    var series: [Double?]
    var tint: Color
    /// Shows it against the upper end, where it would be full.
    var limit = false

    var body: some View {
        Canvas { context, size in
            guard series.count > 1 else { return }
            let known = series.compactMap(\.self)
            let low = limit ? max(0, (known.min() ?? 0) - 0.05) : 0, high = limit ? min(1, (known.max() ?? 1) + 0.04) : max(0.4, (known.max() ?? 1) * 1.1)
            let step = size.width / CGFloat(series.count - 1)
            var points: [CGPoint] = []
            for (i, value) in series.enumerated() { if let value { points.append(CGPoint(x: CGFloat(i) * step, y: size.height - 6 - CGFloat((value - low) / max(0.01, high - low)) * (size.height - 12))) } else { break } }
            guard points.count > 1, let last = points.last else { return }
            let line = Path { path in
                path.move(to: points[0])
                for (a, b) in zip(points, points.dropFirst()) {
                    let middle = (a.x + b.x) / 2
                    path.addCurve(to: b, control1: CGPoint(x: middle, y: a.y), control2: CGPoint(x: middle, y: b.y))
                }
            }
            var area = line
            area.addLine(to: CGPoint(x: last.x, y: size.height)); area.addLine(to: CGPoint(x: 0, y: size.height)); area.closeSubpath()
            context.fill(area, with: .linearGradient(Gradient(colors: [tint.opacity(0.32), tint.opacity(0)]), startPoint: .zero, endPoint: CGPoint(x: 0, y: size.height)))
            context.stroke(line, with: .color(tint), style: StrokeStyle(lineWidth: 2.4, lineCap: .round, lineJoin: .round))
            if points.count < series.count { // nothing came in after that
                context.stroke(Path { $0.move(to: last); $0.addLine(to: CGPoint(x: size.width, y: last.y)) }, with: .color(tint), style: StrokeStyle(lineWidth: 2, lineCap: .round, dash: [2, 7]))
                context.fill(Path(ellipseIn: CGRect(x: last.x - 5, y: last.y - 5, width: 10, height: 10)), with: .color(tint))
            }
        }
        .accessibilityHidden(true)
    }
}
