// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// A status light. Its color is always repeated in words next to it.
struct Light: View {
    var health: Health
    var size: CGFloat = 9
    @Environment(\.colorScheme) private var scheme

    private var color: Color {
        switch health {
        case .ok: Ink.green
        case .attention: Ink.amber
        case .offline: Ink.red
        case .pending: Ink.text3
        }
    }

    var body: some View {
        Circle().fill(color).frame(width: size, height: size)
            .shadow(color: scheme == .dark ? color.opacity(0.6) : .clear, radius: size * 0.7)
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
                context.fill(slat, with: .color(Ink.text.opacity(dimmed ? 0.06 : 0.11)))
                let share = min(1, max(0, lit - Double(i)))
                if share > 0 {
                    let heat = Double(i) / Double(count)
                    context.fill(slat, with: .color((heat < 0.55 ? Ink.accent : Ink.bright).opacity(0.25 + 0.75 * share)))
                }
            }
        }
        .accessibilityHidden(true)
    }
}
