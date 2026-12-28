// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import AppKit
import SwiftUI

/// The mark of Fleet: a slanted F whose second arm stands apart. The same shapes as
/// in docs/images/icon.svg.
struct FleetMark: Shape {
    enum Piece { case letter, arm, small }
    var piece: Piece
    /// The part of a field of 100 by 100 that it fills.
    static let field = CGRect(x: 2.5, y: 7, width: 95, height: 86)

    func path(in rect: CGRect) -> Path {
        let scale = min(rect.width / Self.field.width, rect.height / Self.field.height)
        func at(_ x: CGFloat, _ y: CGFloat) -> CGPoint { CGPoint(x: rect.midX + (x - Self.field.midX) * scale, y: rect.midY + (y - Self.field.midY) * scale) }
        var p = Path()
        switch piece {
        case .letter:
            p.move(to: at(21.5, 8.48)); p.addQuadCurve(to: at(23.35, 7), control: at(21.84, 7)); p.addLine(to: at(95.15, 7))
            p.addQuadCurve(to: at(97, 9.31), control: at(97.52, 7)); p.addLine(to: at(93.4, 25.3))
            p.addQuadCurve(to: at(91.55, 26.78), control: at(93.06, 26.78)); p.addLine(to: at(39.54, 26.78))
            p.addQuadCurve(to: at(37.69, 28.26), control: at(38.02, 26.78)); p.addLine(to: at(23.46, 91.52))
            p.addQuadCurve(to: at(21.61, 93), control: at(23.12, 93)); p.addLine(to: at(4.85, 93)); p.addQuadCurve(to: at(3, 90.69), control: at(2.48, 93))
            p.closeSubpath()
        case .arm:
            p.move(to: at(43.69, 36)); p.addQuadCurve(to: at(45.54, 34.52), control: at(44.02, 34.52)); p.addLine(to: at(74.34, 34.52))
            p.addQuadCurve(to: at(76.18, 36.83), control: at(76.7, 34.52)); p.addLine(to: at(72.58, 52.82))
            p.addQuadCurve(to: at(70.74, 54.3), control: at(72.25, 54.3)); p.addLine(to: at(41.94, 54.3))
            p.addQuadCurve(to: at(40.09, 51.99), control: at(39.57, 54.3)); p.closeSubpath()
        case .small: // for the menu bar: wider gaps
            p.move(to: at(21.59, 8.07)); p.addQuadCurve(to: at(22.94, 7), control: at(21.84, 7)); p.addLine(to: at(95.8, 7))
            p.addQuadCurve(to: at(97.14, 8.68), control: at(97.52, 7)); p.addLine(to: at(93.31, 25.71))
            p.addQuadCurve(to: at(91.96, 26.78), control: at(93.06, 26.78)); p.addLine(to: at(39.99, 26.78))
            p.addQuadCurve(to: at(38.64, 27.85), control: at(38.88, 26.78)); p.addLine(to: at(24.23, 91.93))
            p.addQuadCurve(to: at(22.88, 93), control: at(23.98, 93)); p.addLine(to: at(4.2, 93)); p.addQuadCurve(to: at(2.86, 91.32), control: at(2.48, 93))
            p.closeSubpath(); p.move(to: at(46.64, 38.17)); p.addQuadCurve(to: at(47.98, 37.1), control: at(46.88, 37.1)); p.addLine(to: at(78.7, 37.1))
            p.addQuadCurve(to: at(80.04, 38.78), control: at(80.42, 37.1)); p.addLine(to: at(76.21, 55.81))
            p.addQuadCurve(to: at(74.87, 56.88), control: at(75.97, 56.88)); p.addLine(to: at(44.15, 56.88))
            p.addQuadCurve(to: at(42.81, 55.2), control: at(42.43, 56.88)); p.closeSubpath()
        }
        return p
    }

    /// In one colour, which the menu bar chooses.
    static let menuBar: NSImage = {
        let image = NSImage(size: NSSize(width: 19, height: 17), flipped: true) { rect in
            NSColor.black.setFill()
            NSBezierPath(cgPath: FleetMark(piece: .small).path(in: rect).cgPath).fill()
            return true
        }
        image.isTemplate = true
        image.accessibilityDescription = "Fleet"
        return image
    }()
}

/// The mark with the name beside it.
struct Logo: View {
    var height: CGFloat = 20

    /// The mark alone, in its colours.
    struct Symbol: View {
        var height: CGFloat
        var body: some View {
            ZStack {
                FleetMark(piece: .letter).fill(Color.adaptive(light: 0x171814, dark: 0xF4F3EB))
                FleetMark(piece: .arm).fill(Color.adaptive(light: 0xF5792B, dark: 0xFF883E))
            }
            .frame(width: height * FleetMark.field.width / FleetMark.field.height, height: height).accessibilityHidden(true)
        }
    }

    var body: some View {
        HStack(spacing: height * 0.45) {
            Symbol(height: height * 1.2)
            Text("Cenvero \(Text("Fleet").fontWeight(.bold).foregroundStyle(Ink.text))").font(.sized(height, .medium)).tracking(-0.025 * height).foregroundStyle(Ink.text2)
        }
        .accessibilityElement(children: .ignore).accessibilityLabel("Cenvero Fleet")
    }
}
