// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import SwiftUI

/// Where a cable ends: the light of a server in the first row below the computer.
nonisolated struct Plug: Equatable, Sendable {
    var id: String
    var at: Anchor<CGPoint>
    var live = true
    var load = 0.0
}

nonisolated struct Plugs: PreferenceKey {
    struct Value: Equatable, Sendable { var ends: [Plug] = []; var foot: Anchor<CGRect>? }
    static let defaultValue = Value()
    static func reduce(value: inout Value, nextValue: () -> Value) {
        let next = nextValue()
        value.ends += next.ends
        value.foot = value.foot ?? next.foot
    }
}

extension View {
    /// Plugs a cable in at the top edge, inset from its end as the light below is.
    func plugged(_ id: String, inset: CGFloat, live: Bool, load: Double, when shown: Bool) -> some View {
        overlay(alignment: .topTrailing) {
            Color.clear.frame(width: 1, height: 1).padding(.trailing, inset)
                .anchorPreference(key: Plugs.self, value: .top) { shown ? .init(ends: [Plug(id: id, at: $0, live: live, load: load)]) : .init() }
        }
    }
    /// Draws the cables behind everything that was plugged in within this view.
    func wired(paused: Bool) -> some View {
        overlayPreferenceValue(Plugs.self) { plugs in
            GeometryReader { proxy in
                if let foot = plugs.foot { Cables(foot: proxy[foot], ends: plugs.ends.map { .init(id: $0.id, at: proxy[$0.at], live: $0.live, load: $0.load) }, paused: paused) }
            }
            .allowsHitTesting(false)
        }
    }
}

/// The cables from the computer to the servers, with signals that travel along
/// them while the servers answer.
private struct Cables: View {
    struct End: Equatable { var id: String; var at: CGPoint; var live: Bool; var load: Double }
    var foot: CGRect
    var ends: [End]
    var paused: Bool
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.controlActiveState) private var activeState

    var body: some View {
        TimelineView(.animation(minimumInterval: 1 / 30, paused: paused || reduceMotion || activeState == .inactive || ProcessInfo.processInfo.isLowPowerModeEnabled)) { timeline in
            let now = timeline.date.timeIntervalSinceReferenceDate
            Canvas { context, _ in
                for end in ends {
                    let path = route(to: end.at)
                    context.stroke(path, with: .color(end.live ? Ink.cable : Ink.red), style: StrokeStyle(lineWidth: 1.3, lineCap: .round, dash: end.live ? [] : [2.5, 7]))
                    let color = end.live ? Ink.accent : Ink.red
                    context.fill(Path(ellipseIn: CGRect(x: end.at.x - 10, y: end.at.y - 10, width: 20, height: 20)), with: .radialGradient(Gradient(colors: [color.opacity(0.5), .clear]), center: end.at, startRadius: 1, endRadius: 10))
                    context.fill(Path(ellipseIn: CGRect(x: end.at.x - 4, y: end.at.y - 4, width: 8, height: 8)), with: .color(end.live ? Ink.bright : Ink.red))
                    guard end.live, !reduceMotion else { continue }
                    // Every server at its own pace, a busy one faster.
                    let seed = Double(end.id.unicodeScalars.reduce(7) { ($0 &* 31 &+ Int($1.value)) % 997 }) / 997
                    let t = (now / (5.6 - 2.6 * end.load) + seed).truncatingRemainder(dividingBy: 1)
                    guard t > 0.01, let point = path.trimmedPath(from: 0, to: t).currentPoint else { continue }
                    let fade = min(1, min(t, 1 - t) * 8)
                    context.fill(Path(ellipseIn: CGRect(x: point.x - 8, y: point.y - 8, width: 16, height: 16)), with: .radialGradient(Gradient(colors: [Ink.accent.opacity(0.55 * fade), .clear]), center: point, startRadius: 0, endRadius: 8))
                    context.fill(Path(ellipseIn: CGRect(x: point.x - 2.2, y: point.y - 2.2, width: 4.4, height: 4.4)), with: .color(Ink.bright.opacity(fade)))
                }
            }
        }
        .accessibilityHidden(true)
    }

    /// To the right of the computer straight down, to its left along below it.
    private func route(to end: CGPoint) -> Path {
        let y = foot.maxY, mid = y + (end.y - y) * 0.52
        return Path { path in
            if end.x > foot.midX {
                let start = CGPoint(x: min(foot.maxX - 14, end.x), y: y)
                path.move(to: start)
                path.addCurve(to: end, control1: CGPoint(x: start.x + 34, y: y), control2: CGPoint(x: end.x, y: y + 20))
            } else {
                let start = CGPoint(x: foot.minX + 4, y: y), room = start.x - end.x
                path.move(to: start)
                guard room > 150 else { return path.addCurve(to: end, control1: CGPoint(x: start.x - max(20, room * 0.6), y: y), control2: CGPoint(x: end.x, y: y + 20)) }
                let bend = CGPoint(x: start.x - min(130, room - 60), y: mid)
                path.addCurve(to: bend, control1: CGPoint(x: start.x - 60, y: y), control2: CGPoint(x: start.x - 50, y: mid))
                path.addLine(to: CGPoint(x: end.x + 54, y: mid))
                path.addCurve(to: end, control1: CGPoint(x: end.x + 14, y: mid), control2: CGPoint(x: end.x, y: min(end.y, mid + 20)))
            }
        }
    }
}
