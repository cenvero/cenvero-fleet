// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Charts
import FleetKit
import SwiftUI

/// The whole fleet as a rack: every server is a unit, wired to this Mac.
struct Rack: View {
    @Environment(AppModel.self) private var model
    var servers: [Server]
    var insights: [Insight]
    var open: (Server) -> Void
    var act: (Insight, Insight.Action) -> Void

    enum Slot: Identifiable {
        case group(String)
        case unit(Server)
        case alarm(Server, Insight)

        var id: String {
            switch self {
            case .group(let name): "group " + name
            case .unit(let server), .alarm(let server, _): server.name
            }
        }
        var height: CGFloat {
            switch self {
            case .group: 30
            case .unit: 44
            case .alarm: 126
            }
        }
        var server: Server? {
            switch self {
            case .group: nil
            case .unit(let server), .alarm(let server, _): server
            }
        }
    }

    static let gap: CGFloat = 6
    private static let cableWidth: CGFloat = 300

    /// Servers with a problem first, then the rest by group.
    private var slots: [Slot] {
        let troubled = insights.compactMap { insight in servers.first { $0.name == insight.server }.map { Slot.alarm($0, insight) } }
        let names = Set(insights.map(\.server))
        var out = troubled
        var seen: [String] = []
        for server in servers where !names.contains(server.name) && !seen.contains(server.group) { seen.append(server.group) }
        for group in seen {
            out.append(.group(group))
            out += servers.filter { $0.group == group && !names.contains($0.name) }.map(Slot.unit)
        }
        return out
    }

    var body: some View {
        let slots = slots
        HStack(alignment: .top, spacing: 0) {
            Color.clear.frame(width: Self.cableWidth)
            VStack(spacing: Self.gap) {
                ForEach(slots) { slot in
                    Group {
                        switch slot {
                        case .group(let name): GroupLabel(name: name)
                        case .unit(let server): UnitPlate(server: server) { open(server) }.contextMenu { ServerActions(names: model.about(server.name)) }
                        case .alarm(let server, let insight): AlarmPlate(server: server, insight: insight, open: { open(server) }) { act(insight, $0) }.contextMenu { ServerActions(names: model.about(server.name)) }
                        }
                    }
                    .frame(height: slot.height)
                }
            }
        }
        .background(alignment: .leading) {
            Harness(ends: ends(of: slots), height: height(of: slots), width: Self.cableWidth)
        }
        .padding(.vertical, 26)
        .padding(.horizontal, 26)
    }

    private func height(of slots: [Slot]) -> CGFloat {
        slots.reduce(0) { $0 + $1.height } + Self.gap * CGFloat(max(0, slots.count - 1))
    }

    private func ends(of slots: [Slot]) -> [Wiring.End] {
        var y: CGFloat = 0
        return slots.compactMap { slot in
            defer { y += slot.height + Self.gap }
            guard let server = slot.server else { return nil }
            return Wiring.End(name: server.name, y: y + slot.height / 2, live: server.health != .offline, load: server.cpu ?? 0)
        }
    }
}

/// This Mac with all cables. It stays in view while the rack scrolls by, and the
/// cables follow.
private struct Harness: View {
    var ends: [Wiring.End]
    var height, width: CGFloat
    @State private var middle: CGFloat?

    var body: some View {
        let room: CGFloat = 84 // half the height of the computer with its label
        let y = min(max(middle ?? height / 2, min(room, height / 2)), max(height - room, height / 2))
        ZStack(alignment: .topLeading) {
            Wiring(ends: ends, origin: y, height: height, width: width)
            VStack(spacing: 12) {
                Computer().frame(width: 132)
                Text("This Mac").font(.system(size: 12.5, weight: .medium)).foregroundStyle(Glow.text3)
            }
            .padding(.leading, 6)
            .offset(y: y - 62)
        }
        .frame(width: width, height: height, alignment: .topLeading)
        .onGeometryChange(for: CGFloat.self) { proxy in
            (proxy.bounds(of: .scrollView) ?? CGRect(origin: .zero, size: proxy.size)).midY
        } action: { middle = $0 }
    }
}

/// The cables, with signals that travel along them while the servers answer.
struct Wiring: View {
    struct End: Hashable { var name: String; var y: CGFloat; var live: Bool; var load: Double }
    var ends: [End]
    /// Where the cables leave the computer.
    var origin: CGFloat
    var height, width: CGFloat
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.controlActiveState) private var activeState

    var body: some View {
        TimelineView(.animation(minimumInterval: 1 / 30, paused: reduceMotion || activeState == .inactive || ProcessInfo.processInfo.isLowPowerModeEnabled)) { timeline in
            let now = timeline.date.timeIntervalSinceReferenceDate
            Canvas { context, _ in
                let start = CGPoint(x: 140, y: origin)
                for end in ends {
                    let cable = Cable(start: start, bendX: 172, end: CGPoint(x: width, y: end.y))
                    let path = Path {
                        $0.move(to: cable.start)
                        $0.addLine(to: cable.bend)
                        $0.addCurve(to: cable.end, control1: cable.control1, control2: cable.control2)
                    }
                    if end.live {
                        context.stroke(path, with: .color(Glow.cable), lineWidth: 1)
                    } else {
                        context.stroke(path, with: .color(Glow.red.opacity(0.75)), style: StrokeStyle(lineWidth: 1.2, dash: [3, 6]))
                        continue
                    }
                    guard !reduceMotion else { continue }
                    // Every server at its own pace, a busy one faster.
                    let seed = Double(end.name.unicodeScalars.reduce(7) { ($0 &* 31 &+ Int($1.value)) % 997 }) / 997
                    let period = 4.6 - 2.4 * end.load
                    let t = (now / period + seed).truncatingRemainder(dividingBy: 1)
                    let fade = min(1, min(t, 1 - t) * 8)
                    let point = cable.point(at: t)
                    context.fill(Path(ellipseIn: CGRect(x: point.x - 6, y: point.y - 6, width: 12, height: 12)),
                                 with: .radialGradient(Gradient(colors: [Glow.accent.opacity(0.55 * fade), .clear]), center: point, startRadius: 0, endRadius: 6))
                    context.fill(Path(ellipseIn: CGRect(x: point.x - 1.7, y: point.y - 1.7, width: 3.4, height: 3.4)), with: .color(Glow.bright.opacity(fade)))
                }
            }
        }
        .frame(width: width, height: height)
        .accessibilityHidden(true)
    }
}

private struct GroupLabel: View {
    var name: String
    var body: some View {
        HStack {
            Text(name).font(.system(size: 12, weight: .medium)).foregroundStyle(Glow.text3)
            Spacer()
        }
        .padding(.leading, 16)
        .frame(maxHeight: .infinity, alignment: .bottom)
        .padding(.bottom, 3)
    }
}

private struct UnitPlate: View {
    @Environment(AppModel.self) private var model
    var server: Server
    var open: () -> Void
    @State private var hovering = false

    var body: some View {
        let marked = model.marked.contains(server.name)
        // With the command key, as in the Finder, a click marks instead of opening.
        Button { if NSEvent.modifierFlags.contains(.command) { model.mark(server.name) } else { open() } } label: {
            HStack(spacing: 0) {
                ZStack {
                    if hovering || !model.marked.isEmpty {
                        Image(systemName: marked ? "checkmark.circle.fill" : "circle").font(.system(size: 15)).foregroundStyle(marked ? Glow.accent : Glow.text3)
                            .contentShape(Rectangle().inset(by: -10)).onTapGesture { model.mark(server.name) }
                            .accessibilityLabel(marked ? "Marked" : "Mark \(server.name)").accessibilityAddTraits(.isButton)
                    } else { Light(health: server.health) }
                }
                .frame(width: 20).padding(.leading, 10).padding(.trailing, 9)
                Text(server.name).font(.system(size: 14, weight: .semibold)).lineLimit(1).frame(width: 104, alignment: .leading)
                Text(server.doing).font(.reading).foregroundStyle(Glow.text2).lineLimit(1)
                Spacer(minLength: 16)
                Slats(value: server.cpu ?? 0).frame(width: 156, height: 15)
                Text((server.cpu ?? 0).percent).font(.unit(12.5)).foregroundStyle(Glow.text2).frame(width: 46, alignment: .trailing)
                reading("Memory", server.memory)
                reading("Disk", server.disk)
                Text(server.uptime).font(.unit(12.5)).foregroundStyle(Glow.text3).frame(width: 92, alignment: .trailing).padding(.trailing, 18)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .modifier(Plate(lifted: hovering || marked))
            .overlay { if marked { RoundedRectangle(cornerRadius: Metrics.plate, style: .continuous).strokeBorder(Glow.accent, lineWidth: 1.5) } }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .animation(.smooth(duration: 0.18), value: hovering)
        .accessibilityLabel("\(server.name), \(server.doing), processor \((server.cpu ?? 0).percent), memory \((server.memory ?? 0).percent), disk \((server.disk ?? 0).percent)")
    }

    private func reading(_ name: String, _ value: Double?) -> some View {
        HStack(spacing: 7) {
            Text(name).font(.system(size: 11.5)).foregroundStyle(Glow.text3)
            Text(value?.percent ?? "–").font(.unit(12.5)).foregroundStyle(Glow.text2)
        }
        .frame(width: 94, alignment: .trailing)
    }
}

private struct AlarmPlate: View {
    var server: Server
    var insight: Insight
    var open: () -> Void
    var act: (Insight.Action) -> Void

    var body: some View {
        HStack(alignment: .top, spacing: 0) {
            Light(health: .attention, size: 9).padding(.leading, 16).padding(.trailing, 12).padding(.top, 21)
            VStack(alignment: .leading, spacing: 4) {
                Text(insight.title).font(.system(size: 16, weight: .semibold))
                Text(insight.detail).font(.reading).foregroundStyle(Glow.text2).lineLimit(2).help(insight.detail)
                Spacer(minLength: 0)
                HStack(spacing: 8) {
                    ForEach(Array(insight.actions.enumerated()), id: \.element) { index, action in
                        Button(action.title) { act(action) }
                            .buttonStyle(PlateButton(prominent: index == 0))
                    }
                }
            }
            .padding(.vertical, 15)
            Spacer(minLength: 20)
            if insight.series.compactMap(\.self).count > 1 {
                Trace(series: insight.series, limit: insight.kind == .diskFull)
                    .frame(width: 236, height: 78)
                    .padding(.vertical, 20)
                    .padding(.trailing, 22)
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .modifier(Plate(alarm: true))
        .accessibilityElement(children: .contain)
    }
}

struct PlateButton: ButtonStyle {
    var prominent = false
    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(.system(size: 12.5, weight: .semibold))
            .foregroundStyle(prominent ? Color(hex: 0x1C0B08) : Glow.text)
            .padding(.horizontal, 13)
            .frame(height: 28)
            .background(prominent ? AnyShapeStyle(Color(hex: 0xFF9A8E)) : AnyShapeStyle(.white.opacity(0.12)), in: Capsule())
            .opacity(configuration.isPressed ? 0.7 : 1)
            .contentShape(Capsule())
    }
}

/// The readings behind a problem: a line with a gap where nothing came in.
struct Trace: View {
    var series: [Double?]
    /// Draws the upper edge and where the line would reach it.
    var limit: Bool

    var body: some View {
        Canvas { context, size in
            guard series.count > 1 else { return }
            let known = series.compactMap(\.self)
            let low = limit ? max(0, (known.min() ?? 0) - 0.12) : 0, high = limit ? 1 : max(0.5, (known.max() ?? 1) * 1.15)
            let usable = limit ? size.width * 0.86 : size.width
            let step = usable / CGFloat(series.count - 1)
            func y(_ value: Double) -> CGFloat { size.height - CGFloat((value - low) / (high - low)) * (size.height - 4) }
            if limit {
                context.stroke(Path { $0.move(to: .init(x: 0, y: 4)); $0.addLine(to: .init(x: size.width, y: 4)) }, with: .color(Glow.red.opacity(0.6)), style: StrokeStyle(lineWidth: 1, dash: [2, 4]))
            }
            var line = Path(), last: CGPoint?
            for (i, value) in series.enumerated() {
                guard let value else { break }
                let point = CGPoint(x: CGFloat(i) * step, y: y(value))
                last == nil ? line.move(to: point) : line.addLine(to: point)
                last = point
            }
            guard let last else { return }
            var area = line
            area.addLine(to: CGPoint(x: last.x, y: size.height)); area.addLine(to: CGPoint(x: 0, y: size.height)); area.closeSubpath()
            context.fill(area, with: .linearGradient(Gradient(colors: [Glow.red.opacity(0.42), Glow.red.opacity(0.03)]), startPoint: .zero, endPoint: CGPoint(x: 0, y: size.height)))
            context.stroke(line, with: .color(Glow.red), style: StrokeStyle(lineWidth: 2, lineCap: .round, lineJoin: .round))
            let onward = Path {
                $0.move(to: last)
                $0.addLine(to: limit ? CGPoint(x: size.width * 0.97, y: 4) : CGPoint(x: size.width, y: last.y))
            }
            context.stroke(onward, with: .color(Glow.red), style: StrokeStyle(lineWidth: 1.6, lineCap: .round, dash: [2, 5]))
            context.fill(Path(ellipseIn: CGRect(x: last.x - 4, y: last.y - 4, width: 8, height: 8)), with: .color(Glow.red))
        }
        .accessibilityHidden(true)
    }
}
