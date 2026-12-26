// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import AppKit
import SwiftUI

extension Color {
    init(hex: UInt32, opacity: Double = 1) {
        self.init(.sRGB, red: Double(hex >> 16 & 0xFF) / 255, green: Double(hex >> 8 & 0xFF) / 255, blue: Double(hex & 0xFF) / 255, opacity: opacity)
    }

    /// A color that follows the appearance of the window.
    static func adaptive(light: UInt32, dark: UInt32) -> Color {
        Color(nsColor: NSColor(name: nil) { appearance in
            NSColor(Color(hex: appearance.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua ? dark : light))
        })
    }
}

/// Colors of the window itself, light or dark.
enum Ink {
    static let canvas = Color.adaptive(light: 0xF7F6F2, dark: 0x111210)
    static let panel = Color.adaptive(light: 0xFFFFFF, dark: 0x1C1D1A)
    static let text = Color.adaptive(light: 0x151613, dark: 0xF6F4EC)
    static let text2 = Color.adaptive(light: 0x484A44, dark: 0xC4C3BB)
    static let text3 = Color.adaptive(light: 0x61635D, dark: 0xA4A59C)
    static let line = Color.adaptive(light: 0xDFDED8, dark: 0x30312D)
    static let accent = Color.adaptive(light: 0xAE3D09, dark: 0xFF8B48)
    static let red = Color.adaptive(light: 0xC62828, dark: 0xFF8A8A)
    static let green = Color.adaptive(light: 0x11692F, dark: 0x5BE49B)
}

/// Colors on the stage, the dark display that looks the same in both modes.
enum Glow {
    static let text = Color(hex: 0xF6F4EC), text2 = Color(hex: 0xC4C3BB), text3 = Color(hex: 0xA4A59C)
    static let accent = Color(hex: 0xFF8B48), bright = Color(hex: 0xFFC79E)
    /// Text on the accent colour.
    static let onAccent = Color(hex: 0x1C0F07)
    static let red = Color(hex: 0xFF7A72), green = Color(hex: 0x5BE49B)
    static let cable = Color(hex: 0x6E6F67)
    /// From idle to flat out.
    static let heat = [0x262723, 0x4A3222, 0x854B28, 0xD8713A, 0xFFB583].map { Color(hex: $0) }
}

enum Metrics {
    static let page: CGFloat = 28
    static let stage: CGFloat = 20
    static let panel: CGFloat = 16
    static let plate: CGFloat = 9
}

extension Font {
    /// The one big sentence on top of a page.
    static let statement = Font.system(size: 38, weight: .semibold)
    static let title = Font.system(size: 20, weight: .semibold)
    static let heading = Font.system(size: 15, weight: .semibold)
    static let reading = Font.system(size: 13.5)
    /// Names of servers and readings: digits of equal width, so that nothing jumps.
    static func unit(_ size: CGFloat, _ weight: Font.Weight = .regular) -> Font { .system(size: size, weight: weight).monospacedDigit() }
    /// Only for what is code: the text of files and logs.
    static func code(_ size: CGFloat, _ weight: Font.Weight = .regular) -> Font { .system(size: size, weight: weight, design: .monospaced) }
}

/// The dark display everything live is shown on.
struct Stage<Content: View>: View {
    @ViewBuilder var content: Content

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: Metrics.stage, style: .continuous)
        content
            .foregroundStyle(Glow.text)
            .background {
                shape.fill(LinearGradient(colors: [Color(hex: 0x20211E), Color(hex: 0x171815)], startPoint: .top, endPoint: .bottom))
                DotGrid().clipShape(shape)
            }
            .overlay {
                shape.strokeBorder(LinearGradient(colors: [.white.opacity(0.20), .white.opacity(0.04)], startPoint: .top, endPoint: .bottom))
            }
            .clipShape(shape)
            .shadow(color: .black.opacity(0.22), radius: 28, y: 14)
            .environment(\.colorScheme, .dark)
    }
}

private struct DotGrid: View {
    var body: some View {
        Canvas { context, size in
            var dots = Path()
            for x in stride(from: CGFloat(12), to: size.width, by: 16) {
                for y in stride(from: CGFloat(12), to: size.height, by: 16) {
                    dots.addEllipse(in: CGRect(x: x, y: y, width: 1.1, height: 1.1))
                }
            }
            context.fill(dots, with: .color(.white.opacity(0.10)))
        }
        .accessibilityHidden(true)
    }
}

/// A quiet surface for everything that is read rather than watched.
struct Panel: ViewModifier {
    var padding: CGFloat = 20
    func body(content: Content) -> some View {
        let shape = RoundedRectangle(cornerRadius: Metrics.panel, style: .continuous)
        content
            .padding(padding)
            .background(Ink.panel, in: shape)
            .overlay { shape.strokeBorder(Ink.line) }
    }
}

extension View {
    func panel(padding: CGFloat = 20) -> some View { modifier(Panel(padding: padding)) }
}

/// The top of every page: one sentence that says how things are.
struct PageHeader<Trailing: View>: View {
    var title, subtitle: String
    @ViewBuilder var trailing: Trailing

    var body: some View {
        HStack(alignment: .bottom, spacing: 24) {
            VStack(alignment: .leading, spacing: 6) {
                Text(title).font(.statement).tracking(-1.1).foregroundStyle(Ink.text)
                    .contentTransition(.opacity)
                    .accessibilityAddTraits(.isHeader)
                Text(subtitle).font(.system(size: 15)).foregroundStyle(Ink.text2)
            }
            Spacer(minLength: 0)
            trailing
        }
    }
}

extension PageHeader where Trailing == EmptyView {
    init(title: String, subtitle: String) { self.init(title: title, subtitle: subtitle) { EmptyView() } }
}

/// A scrolling page with the margins all pages share.
struct Page<Content: View>: View {
    @ViewBuilder var content: Content
    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 24) { content }
                .padding(.horizontal, Metrics.page)
                .padding(.top, 10)
                .padding(.bottom, Metrics.page)
                .frame(maxWidth: 1500, alignment: .leading)
                .frame(maxWidth: .infinity)
        }
        .scrollEdgeEffectStyle(.soft, for: .top)
        .background(Ink.canvas)
    }
}

/// Lays its views out like words: next to each other, then on the next line.
struct Flow: Layout {
    var spacing: CGFloat = 6

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        let rows = place(subviews, width: proposal.width ?? .infinity)
        return CGSize(width: rows.map(\.frame.maxX).max() ?? 0, height: rows.map(\.frame.maxY).max() ?? 0)
    }
    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        for item in place(subviews, width: bounds.width) {
            item.view.place(at: CGPoint(x: bounds.minX + item.frame.minX, y: bounds.minY + item.frame.minY), proposal: ProposedViewSize(item.frame.size))
        }
    }
    private func place(_ subviews: Subviews, width: CGFloat) -> [(view: LayoutSubview, frame: CGRect)] {
        var x: CGFloat = 0, y: CGFloat = 0, line: CGFloat = 0
        return subviews.map { view in
            let size = view.sizeThatFits(.unspecified)
            if x > 0 && x + size.width > width { (x, y, line) = (0, y + line + spacing, 0) }
            defer { x += size.width + spacing; line = max(line, size.height) }
            return (view, CGRect(origin: CGPoint(x: x, y: y), size: size))
        }
    }
}
