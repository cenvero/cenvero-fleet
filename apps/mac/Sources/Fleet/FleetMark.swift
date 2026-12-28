// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import AppKit
import SwiftUI

/// The mark of Fleet, an F: two servers that stand on one computer. The same
/// shapes as in docs/images/icon.svg.
struct FleetMark: Shape {
    enum Piece { case servers, computer, all }
    var piece = Piece.all
    static let size = CGSize(width: 73, height: 68)

    func path(in rect: CGRect) -> Path {
        // How far each block goes to the right; all lean by 13 degrees.
        let blocks: [CGFloat] = piece == .servers ? [59, 41.5] : piece == .computer ? [21] : [59, 41.5, 21], first = piece == .computer ? 2 : 0
        let scale = min(rect.width / Self.size.width, rect.height / Self.size.height), lean = tan(13 * CGFloat.pi / 180), high: CGFloat = 58 / 3
        var path = Path()
        for (i, wide) in blocks.enumerated() {
            let top = CGFloat(first + i) * (high + 5), bottom = top + high, a = (68 - top) * lean - 0.4, b = (68 - bottom) * lean - 0.4
            let corners = [CGPoint(x: a, y: top), CGPoint(x: a + wide, y: top), CGPoint(x: b + wide, y: bottom), CGPoint(x: b, y: bottom)]
            path.move(to: CGPoint(x: a + wide / 2, y: top))
            for k in 1...4 { path.addArc(tangent1End: corners[k % 4], tangent2End: corners[(k + 1) % 4], radius: 3) }
            path.closeSubpath()
        }
        return path.applying(CGAffineTransform(translationX: rect.midX - Self.size.width * scale / 2, y: rect.midY - Self.size.height * scale / 2).scaledBy(x: scale, y: scale))
    }

    /// In one colour, which the menu bar chooses.
    static let menuBar: NSImage = {
        let image = NSImage(size: NSSize(width: 17, height: 15), flipped: true) { rect in
            NSColor.black.setFill()
            NSBezierPath(cgPath: FleetMark().path(in: rect).cgPath).fill()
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
            ZStack { FleetMark(piece: .servers).fill(Ink.text); FleetMark(piece: .computer).fill(Color(red: 1, green: 0.533, blue: 0.243)) }
                .frame(width: height * FleetMark.size.width / FleetMark.size.height, height: height).accessibilityHidden(true)
        }
    }

    var body: some View {
        HStack(spacing: height * 0.5) {
            Symbol(height: height)
            Text("Cenvero \(Text("Fleet").fontWeight(.bold).foregroundStyle(Ink.text))").font(.sized(height, .medium)).tracking(-0.025 * height).foregroundStyle(Ink.text2)
        }
        .accessibilityElement(children: .ignore).accessibilityLabel("Cenvero Fleet")
    }
}
