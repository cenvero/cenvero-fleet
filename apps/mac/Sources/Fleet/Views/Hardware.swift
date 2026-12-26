// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// A status light. Its color is always repeated in words next to it.
struct Light: View {
    var health: Health
    var size: CGFloat = 8

    private var color: Color {
        switch health {
        case .ok: Glow.green
        case .attention, .offline: Glow.red
        case .pending: Glow.text3
        }
    }

    var body: some View {
        Circle()
            .fill(RadialGradient(colors: [.white.opacity(0.9), color], center: .init(x: 0.35, y: 0.3), startRadius: 0, endRadius: size * 0.7))
            .frame(width: size, height: size)
            .shadow(color: color.opacity(0.8), radius: size * 0.6)
            .accessibilityHidden(true)
    }
}

/// The vents of a server unit, lit up as far as it is busy.
struct Slats: View, Animatable {
    var value: Double
    var count = 28
    var dimmed = false
    var animatableData: Double {
        get { value }
        set { value = newValue }
    }

    var body: some View {
        Canvas { context, size in
            let step = size.width / CGFloat(count), width = max(1.5, step * 0.42)
            let lit = value * Double(count)
            for i in 0..<count {
                let rect = CGRect(x: CGFloat(i) * step, y: 0, width: width, height: size.height)
                let slat = Path(roundedRect: rect, cornerRadius: width / 2)
                context.fill(slat, with: .color(.white.opacity(dimmed ? 0.07 : 0.13)))
                let share = min(1, max(0, lit - Double(i)))
                if share > 0 {
                    let heat = Double(i) / Double(count)
                    let color = Glow.accent.mix(with: Glow.bright, by: max(0, heat - 0.45) * 1.6)
                    context.fill(slat, with: .color(color.opacity(0.25 + 0.75 * share)))
                }
            }
        }
        .accessibilityHidden(true)
    }
}

/// The metal front of a unit in the rack.
struct Plate: ViewModifier {
    var alarm = false
    var lifted = false

    func body(content: Content) -> some View {
        let shape = RoundedRectangle(cornerRadius: Metrics.plate, style: .continuous)
        let top = alarm ? Color(hex: 0x3B2623) : Color(hex: lifted ? 0x3A3B36 : 0x2E2F2B)
        let bottom = alarm ? Color(hex: 0x2B1D1B) : Color(hex: lifted ? 0x2F302C : 0x252622)
        content
            .background {
                shape.fill(LinearGradient(colors: [top, bottom], startPoint: .top, endPoint: .bottom))
                    .shadow(color: .black.opacity(0.35), radius: lifted ? 9 : 3, y: lifted ? 5 : 2)
            }
            .overlay {
                shape.strokeBorder(LinearGradient(colors: [(alarm ? Glow.red : .white).opacity(alarm ? 0.42 : 0.20), (alarm ? Glow.red : .white).opacity(alarm ? 0.14 : 0.05)], startPoint: .top, endPoint: .bottom))
            }
    }
}

/// The controller, drawn in the line style of the website.
struct Computer: View {
    var connected = true

    var body: some View {
        Canvas { context, size in
            let k = size.width / 130
            func p(_ x: CGFloat, _ y: CGFloat) -> CGPoint { CGPoint(x: x * k, y: y * k) }
            func shape(_ points: [CGPoint]) -> Path { Path { $0.addLines(points); $0.closeSubpath() } }
            let line = GraphicsContext.Shading.color(Glow.text), thin = StrokeStyle(lineWidth: 1.1 * k, lineJoin: .round)
            let body = Color(hex: 0x1B1C19)

            let side = shape([p(100, 16), p(122, 7), p(122, 78), p(100, 91)])
            context.fill(side, with: .color(body)); context.stroke(side, with: line, style: thin)
            context.drawLayer { hatch in
                hatch.clip(to: side)
                for i in stride(from: CGFloat(0), to: 150, by: 3.4) {
                    hatch.stroke(Path { $0.move(to: p(98, i)); $0.addLine(to: p(124, i - 22)) }, with: .color(Glow.text.opacity(0.45)), lineWidth: 0.6 * k)
                }
            }
            let lid = shape([p(10, 16), p(30, 7), p(122, 7), p(100, 16)])
            context.fill(lid, with: .color(body)); context.stroke(lid, with: line, style: thin)
            let front = Path(roundedRect: CGRect(origin: p(8, 16), size: CGSize(width: 92 * k, height: 75 * k)), cornerRadius: 5 * k)
            context.fill(front, with: .color(body)); context.stroke(front, with: line, style: thin)
            let screen = Path(roundedRect: CGRect(origin: p(17, 24), size: CGSize(width: 74 * k, height: 50 * k)), cornerRadius: 5 * k)
            context.fill(screen, with: .color((connected ? Glow.accent : Glow.text3).opacity(0.13)))
            context.drawLayer { lines in
                lines.clip(to: screen)
                for y in stride(from: CGFloat(26), to: 74, by: 3) {
                    lines.stroke(Path { $0.move(to: p(17, y)); $0.addLine(to: p(91, y)) }, with: .color(Glow.accent.opacity(connected ? 0.16 : 0)), lineWidth: 0.8 * k)
                }
            }
            let light = connected ? Glow.accent : Glow.text3
            context.stroke(screen, with: .color(light), lineWidth: 1.5 * k)
            // The pulse of the fleet; flat while there is no connection.
            let pulse = connected ? [p(24, 50), p(38, 50), p(43, 43), p(48, 58), p(54, 34), p(60, 62), p(64, 50), p(84, 50)] : [p(24, 50), p(84, 50)]
            context.stroke(Path { $0.addLines(pulse) }, with: .color(light), style: StrokeStyle(lineWidth: 2.6 * k, lineCap: .round, lineJoin: .round))
            context.stroke(Path { $0.move(to: p(18, 83)); $0.addLine(to: p(34, 83)); $0.move(to: p(66, 83)); $0.addLine(to: p(78, 83)) }, with: line, lineWidth: 1.2 * k)
            context.fill(Path(ellipseIn: CGRect(origin: p(86, 81), size: CGSize(width: 4 * k, height: 4 * k))), with: .color(light))
            context.stroke(Path { $0.move(to: p(44, 91)); $0.addLine(to: p(44, 96)); $0.move(to: p(66, 91)); $0.addLine(to: p(66, 96)) }, with: line, style: thin)
            let keys = shape([p(10, 96), p(98, 96), p(106, 110), p(2, 110)])
            context.fill(keys, with: .color(body)); context.stroke(keys, with: line, style: thin)
            for (i, y) in [CGFloat(100), 103.2, 106.4].enumerated() {
                let inset = CGFloat(i) * 2
                context.stroke(Path { $0.move(to: p(13 - inset, y)); $0.addLine(to: p(95 + inset, y)) }, with: .color(Glow.text.opacity(0.7)), style: StrokeStyle(lineWidth: 1.3 * k, dash: [3.2 * k, 1.6 * k]))
            }
            context.stroke(Path { $0.move(to: p(0, 117)); $0.addLine(to: p(128, 117)) }, with: .color(Glow.cable), lineWidth: 0.9 * k)
        }
        .aspectRatio(130 / 119, contentMode: .fit)
        .accessibilityHidden(true)
    }
}
