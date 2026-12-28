// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import AppKit
import SwiftUI

/// The mark of Fleet: a ship that comes towards one, with servers on its deck. The
/// icon of the app shows the same ship with its fleet (docs/images/icon.svg).
struct FleetMark: Shape {
    enum Piece { case hull, others, all, small }
    var piece = Piece.all
    /// The part of a field of 100 by 100 that it fills.
    static let field = CGRect(x: 4.7, y: 5, width: 90.6, height: 92.3)

    func path(in rect: CGRect) -> Path {
        let scale = min(rect.width / Self.field.width, rect.height / Self.field.height)
        func at(_ x: CGFloat, _ y: CGFloat) -> CGPoint { CGPoint(x: rect.midX + (x - Self.field.midX) * scale, y: rect.midY + (y - Self.field.midY) * scale) }
        var p = Path()
        if piece == .others || piece == .all { // the servers, and the wave below
            p.move(to: at(31, 5)); p.addLine(to: at(69, 5)); p.addQuadCurve(to: at(72, 8), control: at(72, 5)); p.addLine(to: at(72, 14.4))
            p.addQuadCurve(to: at(69, 17.4), control: at(72, 17.4)); p.addLine(to: at(31, 17.4)); p.addQuadCurve(to: at(28, 14.4), control: at(28, 17.4))
            p.addLine(to: at(28, 8)); p.addQuadCurve(to: at(31, 5), control: at(28, 5)); p.closeSubpath(); p.move(to: at(31, 21)); p.addLine(to: at(69, 21))
            p.addQuadCurve(to: at(72, 24), control: at(72, 21)); p.addLine(to: at(72, 30.4)); p.addQuadCurve(to: at(69, 33.4), control: at(72, 33.4))
            p.addLine(to: at(31, 33.4)); p.addQuadCurve(to: at(28, 30.4), control: at(28, 33.4)); p.addLine(to: at(28, 24))
            p.addQuadCurve(to: at(31, 21), control: at(28, 21)); p.closeSubpath(); p.move(to: at(31, 37)); p.addLine(to: at(69, 37))
            p.addQuadCurve(to: at(72, 40), control: at(72, 37)); p.addLine(to: at(72, 44.5)); p.addLine(to: at(50, 38.7)); p.addLine(to: at(28, 44.5))
            p.addLine(to: at(28, 40)); p.addQuadCurve(to: at(31, 37), control: at(28, 37)); p.closeSubpath(); p.move(to: at(7, 92.7))
            p.addCurve(to: at(50, 85.2), control1: at(19.5, 92.7), control2: at(27.5, 85.2))
            p.addCurve(to: at(93, 92.7), control1: at(72.5, 85.2), control2: at(80.5, 92.7)); p.addQuadCurve(to: at(95.3, 95), control: at(95.3, 92.7))
            p.addQuadCurve(to: at(93, 97.3), control: at(95.3, 97.3)); p.addCurve(to: at(50, 89.8), control1: at(78, 97.3), control2: at(72, 89.8))
            p.addCurve(to: at(7, 97.3), control1: at(28, 89.8), control2: at(22, 97.3)); p.addQuadCurve(to: at(4.7, 95), control: at(4.7, 97.3))
            p.addQuadCurve(to: at(7, 92.7), control: at(4.7, 92.7)); p.closeSubpath()
        }
        if piece == .hull || piece == .all {
            p.move(to: at(50, 43.5)); p.addLine(to: at(86.8, 53.2)); p.addQuadCurve(to: at(90.2, 58.7), control: at(91, 54.5))
            p.addCurve(to: at(75, 84.2), control1: at(88, 69.5), control2: at(82.6, 77.8))
            p.addCurve(to: at(50, 79.5), control1: at(68.5, 81.3), control2: at(59.5, 79.5))
            p.addCurve(to: at(25, 84.2), control1: at(40.5, 79.5), control2: at(31.5, 81.3))
            p.addCurve(to: at(9.8, 58.7), control1: at(17.4, 77.8), control2: at(12, 69.5)); p.addQuadCurve(to: at(13.2, 53.2), control: at(9, 54.5))
            p.closeSubpath()
        }
        if piece == .small { // for the menu bar: less, and heavier
            p.move(to: at(28.5, 6)); p.addLine(to: at(71.5, 6)); p.addQuadCurve(to: at(75, 9.5), control: at(75, 6)); p.addLine(to: at(75, 17.5))
            p.addQuadCurve(to: at(71.5, 21), control: at(75, 21)); p.addLine(to: at(28.5, 21)); p.addQuadCurve(to: at(25, 17.5), control: at(25, 21))
            p.addLine(to: at(25, 9.5)); p.addQuadCurve(to: at(28.5, 6), control: at(25, 6)); p.closeSubpath(); p.move(to: at(28.5, 26))
            p.addLine(to: at(71.5, 26)); p.addQuadCurve(to: at(75, 29.5), control: at(75, 26)); p.addLine(to: at(75, 37.5))
            p.addQuadCurve(to: at(71.5, 41), control: at(75, 41)); p.addLine(to: at(28.5, 41)); p.addQuadCurve(to: at(25, 37.5), control: at(25, 41))
            p.addLine(to: at(25, 29.5)); p.addQuadCurve(to: at(28.5, 26), control: at(25, 26)); p.closeSubpath(); p.move(to: at(50, 46))
            p.addLine(to: at(90.5, 56.5)); p.addQuadCurve(to: at(94, 62.5), control: at(95, 58))
            p.addCurve(to: at(77.5, 90), control1: at(91.5, 74), control2: at(85.5, 83))
            p.addCurve(to: at(50, 85.5), control1: at(72, 87.4), control2: at(62, 85.5))
            p.addCurve(to: at(22.5, 90), control1: at(38, 85.5), control2: at(28, 87.4))
            p.addCurve(to: at(6, 62.5), control1: at(14.5, 83), control2: at(8.5, 74)); p.addQuadCurve(to: at(9.5, 56.5), control: at(5, 58)); p.closeSubpath()
        }
        return p
    }

    /// In one colour, which the menu bar chooses.
    static let menuBar: NSImage = {
        let image = NSImage(size: NSSize(width: 18, height: 18), flipped: true) { rect in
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

    /// The mark alone, in its two colours.
    struct Symbol: View {
        var height: CGFloat
        var body: some View {
            ZStack { FleetMark(piece: .others).fill(Ink.text); FleetMark(piece: .hull).fill(Ink.signal) }.frame(width: height, height: height).accessibilityHidden(true)
        }
    }

    var body: some View {
        HStack(spacing: height * 0.42) {
            Symbol(height: height * 1.5)
            Text("Cenvero \(Text("Fleet").fontWeight(.bold).foregroundStyle(Ink.text))").font(.sized(height, .medium)).tracking(-0.025 * height).foregroundStyle(Ink.text2)
        }
        .accessibilityElement(children: .ignore).accessibilityLabel("Cenvero Fleet")
    }
}
