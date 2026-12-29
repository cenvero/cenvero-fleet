// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// This Mac, the groups and their servers, on lines along which signals run. The
/// ring of a server is how busy it is, and a busier one gets its signals faster.
/// The line to a lost server is broken.
struct FleetTree: View {
    @Environment(AppModel.self) private var model
    @Environment(\.accessibilityReduceMotion) private var reduced
    @Environment(\.controlActiveState) private var active
    var servers: [Server]
    /// Above this many, a group is one circle.
    static let most = 40

    var body: some View {
        GeometryReader { proxy in
            let plan = Plan(servers: servers, width: proxy.size.width)
            ZStack(alignment: .topLeading) {
                // The lines stand still; only the signals are drawn again and again.
                Canvas { context, _ in lines(plan, in: context) }
                TimelineView(.animation(minimumInterval: 1 / 30, paused: resting)) { timeline in
                    Canvas { context, _ in if !still { signals(plan, at: timeline.date.timeIntervalSinceReferenceDate, in: context) } }
                }
                .allowsHitTesting(false)
                Origin(online: model.online).position(plan.origin)
                ForEach(plan.groups) { group in GroupMark(group: group).position(group.at) }
                ForEach(plan.leaves) { leaf in
                    if let server = leaf.server { ServerMark(server: server, named: plan.step > 58, room: plan.step).position(x: leaf.at.x, y: leaf.at.y + 14) }
                }
            }
        }
        .frame(height: servers.count > Self.most ? Plan.middle + 40 : Plan.height).accessibilityElement(children: .contain).accessibilityLabel("This Mac and its servers")
    }

    /// The pictures for reviews show the signals, whatever the build machine wants.
    private var still: Bool { reduced && !model.isDemo }
    private var resting: Bool { reduced || active == .inactive || model.page != .home || !model.path.isEmpty || ProcessInfo.processInfo.isLowPowerModeEnabled }

    private func lines(_ plan: Plan, in context: GraphicsContext) {
        for group in plan.groups { context.stroke(plan.way(to: group), with: .color(Ink.edge), lineWidth: 1.2) }
        for leaf in plan.leaves {
            let lost = leaf.server?.health == .offline
            context.stroke(plan.way(to: leaf), with: .color(lost ? Ink.red.opacity(0.75) : Ink.edge), style: StrokeStyle(lineWidth: 1.2, lineCap: .round, dash: lost ? [2, 5] : []))
        }
    }

    private func signals(_ plan: Plan, at now: TimeInterval, in context: GraphicsContext) {
        guard model.online else { return }
        for (index, group) in plan.groups.enumerated() where !group.lost {
            dot(on: plan.way(to: group), (now / (2.6 + Double(group.count) * 0.1) + Double(index) * 0.37).truncatingRemainder(dividingBy: 1), 2.3, in: context)
        }
        for leaf in plan.leaves {
            guard let server = leaf.server, server.health != .offline, server.health != .pending else { continue }
            // Each at its own moment, a busy one faster.
            let seed = Double(server.name.unicodeScalars.reduce(7) { ($0 &* 31 &+ Int($1.value)) % 997 }) / 997
            dot(on: plan.way(to: leaf), (now / (3.4 - 2 * (server.cpu ?? 0)) + seed).truncatingRemainder(dividingBy: 1), 2, in: context)
        }
    }
}

/// A signal on its way along a line.
private func dot(on way: Path, _ share: Double, _ size: CGFloat, in context: GraphicsContext) {
    guard share > 0.01, let point = way.trimmedPath(from: 0, to: share).currentPoint else { return }
    let seen = min(1, min(share, 1 - share) * 9)
    context.fill(Path(ellipseIn: CGRect(x: point.x - 7, y: point.y - 7, width: 14, height: 14)), with: .radialGradient(Gradient(colors: [Ink.signal.opacity(0.45 * seen), .clear]), center: point, startRadius: 0, endRadius: 7))
    context.fill(Path(ellipseIn: CGRect(x: point.x - size, y: point.y - size, width: 2 * size, height: 2 * size)), with: .color(Ink.signal.opacity(seen)))
}

/// The tree before there are servers: this Mac and three places for them. While
/// Fleet is being installed its lines grow, and then the first signals run.
struct Sprout: View {
    @Environment(\.accessibilityReduceMotion) private var reduced
    @Environment(\.controlActiveState) private var active
    /// How much of Fleet is there, from 0 to 1.
    var grown = 1.0

    private static let origin = CGPoint(x: 170, y: 20), places = [CGPoint(x: 34, y: 140), CGPoint(x: 170, y: 140), CGPoint(x: 306, y: 140)]

    var body: some View {
        ZStack(alignment: .topLeading) {
            ForEach(Array(Self.places.enumerated()), id: \.offset) { _, place in
                way(to: place).stroke(Ink.edge, style: StrokeStyle(lineWidth: 1.3, lineCap: .round, dash: [2, 5]))
                way(to: place).trim(from: 0, to: grown).stroke(Ink.text3, style: StrokeStyle(lineWidth: 1.4, lineCap: .round))
                Circle().fill(Ink.ground).strokeBorder(grown >= 1 ? Ink.text3 : Ink.edge, style: StrokeStyle(lineWidth: 1.4, lineCap: .round, dash: grown >= 1 ? [] : [2, 4.2])).frame(width: 32, height: 32).position(place)
            }
            TimelineView(.animation(minimumInterval: 1 / 30, paused: grown < 1 || reduced || active == .inactive)) { timeline in
                Canvas { context, _ in
                    guard grown >= 1, !reduced else { return }
                    let now = timeline.date.timeIntervalSinceReferenceDate
                    for (i, place) in Self.places.enumerated() { dot(on: way(to: place), (now / 2.6 + Double(i) * 0.36).truncatingRemainder(dividingBy: 1), 2.2, in: context) }
                }
            }
            Origin(online: grown >= 1).position(Self.origin)
        }
        .frame(width: 340, height: 160).animation(.smooth(duration: 0.9), value: grown).accessibilityHidden(true)
    }

    private func way(to place: CGPoint) -> Path {
        Path { path in
            let start = CGPoint(x: Self.origin.x, y: Self.origin.y + 19), end = CGPoint(x: place.x, y: place.y - 16), bend = (end.y - start.y) * 0.62
            path.move(to: start)
            path.addCurve(to: end, control1: CGPoint(x: start.x, y: start.y + bend), control2: CGPoint(x: end.x, y: end.y - bend))
        }
    }
}

extension Ink {
    /// Only in the tree: a signal on its way.
    static let signal = Color.adaptive(light: 0xE06A1F, dark: 0xFF9A5C)
}

/// Where everything in the tree stands.
private struct Plan {
    struct Branch: Identifiable { var id: String { name }; var name: String; var count: Int; var worst: Health; var at: CGPoint; var lost: Bool }
    struct Leaf: Identifiable { var id: String; var server: Server?; var at: CGPoint; var from: CGPoint }

    static let height: CGFloat = 286
    static let all = "Servers"
    static let middle: CGFloat = 124
    private static let top: CGFloat = 42, bottom: CGFloat = 216, edge: CGFloat = 26, gap: CGFloat = 24
    var origin = CGPoint.zero
    var groups: [Branch] = []
    var leaves: [Leaf] = []
    /// How much room a server has.
    var step: CGFloat = 0

    init(servers: [Server], width: CGFloat) {
        origin = CGPoint(x: width / 2, y: Self.top)
        let names = AppModel.groups(of: servers)
        guard !names.isEmpty else { return }
        let whole = servers.count <= FleetTree.most, count = whole ? servers.count : names.count
        step = (width - 2 * Self.edge - Self.gap * CGFloat(names.count - 1)) / CGFloat(count)
        var x = Self.edge
        for name in names {
            let members = servers.filter { $0.group == name }, wide = step * CGFloat(whole ? members.count : 1), at = CGPoint(x: x + wide / 2, y: Self.middle)
            let worst: Health = members.contains { $0.health == .offline } ? .offline : members.contains { $0.health == .attention } ? .attention : .ok
            // Without any group they are simply the servers.
            groups.append(Branch(name: names == [Server.withoutGroup] ? Self.all : name, count: members.count, worst: worst, at: at, lost: members.allSatisfy { $0.health == .offline }))
            if whole { for (i, server) in members.enumerated() { leaves.append(Leaf(id: server.name, server: server, at: CGPoint(x: x + step * (CGFloat(i) + 0.5), y: Self.bottom), from: at)) } }
            x += wide + Self.gap
        }
    }

    private func way(_ a: CGPoint, _ b: CGPoint) -> Path {
        Path { path in
            path.move(to: a)
            path.addCurve(to: b, control1: CGPoint(x: a.x, y: a.y + (b.y - a.y) * 0.62), control2: CGPoint(x: b.x, y: b.y - (b.y - a.y) * 0.62))
        }
    }
    func way(to group: Branch) -> Path { way(CGPoint(x: origin.x, y: origin.y + 19), CGPoint(x: group.at.x, y: group.at.y - 14)) }
    func way(to leaf: Leaf) -> Path { way(CGPoint(x: leaf.from.x, y: leaf.from.y + 14), CGPoint(x: leaf.at.x, y: leaf.at.y - 16)) }
}

/// This Mac, on top of the tree. Its little screen shows a pulse while Fleet is
/// connected.
private struct Origin: View {
    var online: Bool
    var body: some View {
        HStack(spacing: 9) {
            Canvas { context, _ in
                context.stroke(Path(roundedRect: CGRect(x: 3, y: 1, width: 16, height: 11), cornerRadius: 2), with: .color(Ink.onStrong), lineWidth: 1.4)
                context.stroke(Path { $0.move(to: CGPoint(x: 0.7, y: 14.4)); $0.addLine(to: CGPoint(x: 21.3, y: 14.4)) }, with: .color(Ink.onStrong), style: StrokeStyle(lineWidth: 1.4, lineCap: .round))
                context.stroke(Path { $0.addLines(online ? [.init(x: 5, y: 6.5), .init(x: 8, y: 6.5), .init(x: 9.6, y: 3.8), .init(x: 12, y: 9.2), .init(x: 13.6, y: 6.5), .init(x: 17, y: 6.5)] : [.init(x: 5, y: 6.5), .init(x: 17, y: 6.5)]) }, with: .color(Ink.signal), style: StrokeStyle(lineWidth: 1.3, lineCap: .round, lineJoin: .round))
            }
            .frame(width: 22, height: 16)
            Text("This Mac").font(.sized(13.5, .semibold)).foregroundStyle(Ink.onStrong)
        }
        .padding(.horizontal, 17).frame(height: 38).background(Ink.strong, in: Capsule())
        .help(online ? "Fleet runs here and looks after your servers" : "Fleet is connecting again").accessibilityElement(children: .combine)
    }
}

private struct GroupMark: View {
    @Environment(AppModel.self) private var model
    var group: Plan.Branch
    @State private var hovering = false

    var body: some View {
        Button { model.show(group.name == Plan.all && !model.groups.contains(group.name) ? .servers : .group(group.name)) } label: {
            HStack(spacing: 6) {
                if group.worst != .ok && model.servers.count > FleetTree.most { Sign(group.worst) }
                Text(group.name).fontWeight(.medium)
                Text("\(group.count)").foregroundStyle(Ink.text3).monospacedDigit()
            }
            .font(.sized(12.5)).lineLimit(1).fixedSize().padding(.horizontal, 13).frame(height: 27).background(hovering ? Ink.raised : Ink.ground, in: Capsule()).overlay { Capsule().strokeBorder(hovering ? Ink.text3 : Ink.edge) }.contentShape(Capsule())
        }
        .buttonStyle(.plain).onHover { hovering = $0 }.animation(.easeOut(duration: 0.14), value: hovering).help("Show \(group.name)")
        .accessibilityLabel("\(group.name), \(group.count) servers")
    }
}

/// A server at the end of its line.
private struct ServerMark: View {
    @Environment(AppModel.self) private var model
    var server: Server
    var named: Bool
    var room: CGFloat
    @State private var hovering = false

    var body: some View {
        let picked = model.marked.contains(server.name), size: CGFloat = min(32, max(16, room - 6)), insight = model.insight(for: server.name)
        let warned = server.health == .attention || insight != nil && server.health != .offline
        VStack(spacing: 6) {
            ZStack {
                Circle().fill(Ink.ground)
                Circle().strokeBorder(Ink.edge, lineWidth: 1)
                if server.health == .offline {
                    Circle().strokeBorder(Ink.red, style: StrokeStyle(lineWidth: 1.4, dash: [3, 4]))
                    Image(systemName: "xmark").font(.sized(size * 0.34, .semibold)).foregroundStyle(Ink.red)
                } else {
                    Circle().inset(by: 1.2).trim(from: 0, to: server.cpu ?? 0).stroke(warned ? Ink.amber : Ink.text2, style: StrokeStyle(lineWidth: 2.4, lineCap: .round)).rotationEffect(.degrees(-90))
                    if warned { Image(systemName: "triangle.fill").font(.sized(size * 0.32)).foregroundStyle(Ink.amber) } else if let cpu = server.cpu, size > 26 { Text("\(Int((cpu * 100).rounded()))").font(.sized(11)).monospacedDigit().foregroundStyle(Ink.text2).contentTransition(.numericText()) }
                }
            }
            .frame(width: size, height: size).scaleEffect(hovering ? 1.08 : 1)
            Text(named ? server.name : " ").font(.sized(12)).foregroundStyle(picked || hovering ? Ink.text : Ink.text2).lineLimit(1).truncationMode(.middle).frame(maxWidth: max(20, room - 4))
        }
        .padding(.vertical, 8).frame(width: max(20, room - 4)).background(picked ? Ink.picked : .clear, in: RoundedRectangle(cornerRadius: 10, style: .continuous)).contentShape(Rectangle())
        .animation(.smooth(duration: 0.3), value: server.cpu).animation(.easeOut(duration: 0.14), value: hovering).animation(.easeOut(duration: 0.14), value: picked)
        .onHover { hovering = $0 }
        .gesture(TapGesture(count: 2).onEnded { model.open(server.name) })
        .simultaneousGesture(TapGesture().onEnded { if NSEvent.modifierFlags.contains(.command) { model.mark(server.name) } else { model.pick(server.name) } })
        .contextMenu { ServerActions(names: model.about(server.name)) }
        .help([server.name, insight?.words ?? server.doing, server.cpu.map { "CPU \($0.percent), memory \(server.memory?.percent ?? "unknown"), disk \(server.disk?.percent ?? "unknown")" } ?? ""].filter { !$0.isEmpty }.joined(separator: "\n"))
        .accessibilityElement().accessibilityLabel("\(server.name), \(insight?.words ?? server.words)").accessibilityAddTraits(picked ? [.isButton, .isSelected] : .isButton).accessibilityAction { model.pick(server.name) }
    }
}
