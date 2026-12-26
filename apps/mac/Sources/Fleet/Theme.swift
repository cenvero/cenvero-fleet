// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import AppKit
import SwiftUI

extension Color {
    init(hex: UInt32, opacity: Double = 1) {
        self.init(.sRGB, red: Double(hex >> 16 & 0xFF) / 255, green: Double(hex >> 8 & 0xFF) / 255, blue: Double(hex & 0xFF) / 255, opacity: opacity)
    }

    /// A color that follows the appearance of the window. A veil lies over what
    /// is below it, so that it stands out on every surface.
    static func adaptive(light: UInt32, dark: UInt32, veil: (light: Double, dark: Double) = (1, 1)) -> Color {
        Color(nsColor: NSColor(name: nil) { appearance in
            let night = appearance.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua
            return NSColor(Color(hex: night ? dark : light, opacity: night ? veil.dark : veil.light))
        })
    }
}

/// The colors, light or dark. There is one ground that everything lies on; only
/// what can be opened or decided about has a surface of its own.
enum Ink {
    static let canvas = Color.adaptive(light: 0xF6F5F0, dark: 0x0F100E)
    static let panel = Color.adaptive(light: 0xFFFFFF, dark: 0x1A1B19)
    static let lifted = Color.adaptive(light: 0xFFFFFF, dark: 0x232421)
    /// What one types into.
    static let field = Color.adaptive(light: 0x2A2A1C, dark: 0xFFFFFF, veil: (0.07, 0.075))
    /// A quiet button.
    static let soft = Color.adaptive(light: 0x2A2A1C, dark: 0xFFFFFF, veil: (0.095, 0.115))
    static let text = Color.adaptive(light: 0x171814, dark: 0xF6F4EC)
    static let text2 = Color.adaptive(light: 0x5C5E57, dark: 0xA9AAA1)
    static let text3 = Color.adaptive(light: 0x6B6D65, dark: 0x8F9087)
    static let line = Color.adaptive(light: 0xE6E4DD, dark: 0x1D1E1C)
    static let accent = Color.adaptive(light: 0xC24A10, dark: 0xFF8B48)
    static let onAccent = Color.adaptive(light: 0xFFFFFF, dark: 0x1C0F07)
    static let bright = Color.adaptive(light: 0x9E3808, dark: 0xFFC79E)
    static let red = Color.adaptive(light: 0xC62F27, dark: 0xFF7A72)
    /// The button that helps when something is wrong.
    static let hot = Color.adaptive(light: 0xC62F27, dark: 0xFF9A8E)
    static let onHot = Color.adaptive(light: 0xFFFFFF, dark: 0x1C0B08)
    static let green = Color.adaptive(light: 0x178A4B, dark: 0x5BE49B)
    static let cable = Color.adaptive(light: 0xA3A399, dark: 0x5D5E57)
    /// From idle to flat out.
    static let heat = [Color.adaptive(light: 0xE9E7E0, dark: 0x1D1E1B), .adaptive(light: 0xF3D9C8, dark: 0x33251B), .adaptive(light: 0xEBB08C, dark: 0x6B3F24),
                       .adaptive(light: 0xDD7238, dark: 0xCF6D38), .adaptive(light: 0xA83C08, dark: 0xFFB583)]
}

enum Metrics {
    static let page: CGFloat = 72, narrow: CGFloat = 40, top: CGFloat = 86
    static let section: CGFloat = 58
    static let hero: CGFloat = 30, tile: CGFloat = 26, field: CGFloat = 18
}

extension Font {
    /// The one big sentence on top of a page.
    static let statement = Font.system(size: 56, weight: .semibold)
    static let title = Font.system(size: 25, weight: .semibold)
    static let heading = Font.system(size: 19, weight: .semibold)
    static let reading = Font.system(size: 15)
    static let quiet = Font.system(size: 14)
    /// Names of servers and readings: digits of equal width, so that nothing jumps.
    static func unit(_ size: CGFloat, _ weight: Font.Weight = .regular) -> Font { .system(size: size, weight: weight).monospacedDigit() }
    /// Only for what is code: the text of files and logs.
    static func code(_ size: CGFloat, _ weight: Font.Weight = .regular) -> Font { .system(size: size, weight: weight, design: .monospaced) }
}

/// The ground of every window: calm, with a warm light from the upper right.
struct Backdrop: View {
    @Environment(\.colorScheme) private var scheme

    var body: some View {
        let dark = scheme == .dark
        Ink.canvas.overlay {
            GeometryReader { proxy in
                RadialGradient(colors: [Color(hex: 0xFF8B48, opacity: dark ? 0.13 : 0.20), .clear], center: .init(x: 0.88, y: -0.08), startRadius: 0, endRadius: max(620, proxy.size.width * 0.62))
                if dark { RadialGradient(colors: [Color(hex: 0x788268, opacity: 0.08), .clear], center: .init(x: 0.1, y: 1.1), startRadius: 0, endRadius: max(500, proxy.size.width * 0.5)) }
            }
        }
        .ignoresSafeArea().accessibilityHidden(true)
    }
}

/// A surface for one thing that can be opened or decided about.
struct Panel: ViewModifier {
    @Environment(\.colorScheme) private var scheme
    @Environment(\.colorSchemeContrast) private var contrast
    var padding: CGFloat = 28
    var radius = Metrics.tile
    var lifted = false

    func body(content: Content) -> some View {
        let shape = RoundedRectangle(cornerRadius: radius, style: .continuous)
        content
            .padding(padding)
            .background { shape.fill(lifted ? Ink.lifted : Ink.panel).shadow(color: scheme == .dark ? .clear : Color(hex: 0x3C321E, opacity: lifted ? 0.20 : 0.11), radius: lifted ? 24 : 17, y: lifted ? 14 : 9) }
            .overlay { if contrast == .increased { shape.strokeBorder(Ink.text3) } }
    }
}

extension View {
    func panel(padding: CGFloat = 28, radius: CGFloat = Metrics.tile, lifted: Bool = false) -> some View { modifier(Panel(padding: padding, radius: radius, lifted: lifted)) }
}

/// The buttons of the app: round, quiet, and one that matters.
struct Pill: ButtonStyle {
    enum Kind { case soft, main, hot, bare }
    var kind = Kind.soft
    var height: CGFloat = 38
    /// As wide as there is room, instead of as wide as its words.
    var stretched = false

    func makeBody(configuration: Configuration) -> some View { Face(kind: kind, height: height, stretched: stretched, configuration: configuration) }

    private struct Face: View {
        @Environment(\.isEnabled) private var enabled
        @Environment(\.colorSchemeContrast) private var contrast
        @State private var hovering = false
        var kind: Kind
        var height: CGFloat
        var stretched: Bool
        var configuration: Configuration

        private var colors: (fill: Color, ink: Color) {
            switch kind {
            case .soft: (Ink.soft, Ink.text)
            case .main: (Ink.accent, Ink.onAccent)
            case .hot: (Ink.hot, Ink.onHot)
            case .bare: (hovering ? Ink.soft : .clear, Ink.text2)
            }
        }

        var body: some View {
            configuration.label
                .font(.system(size: height > 50 ? 16 : height < 34 ? 13.5 : 15, weight: .semibold)).lineLimit(1).foregroundStyle(colors.ink)
                .fixedSize(horizontal: !stretched, vertical: true).frame(maxWidth: stretched ? .infinity : nil)
                .padding(.horizontal, height * 0.49).frame(minWidth: height, minHeight: height)
                .background(colors.fill, in: Capsule())
                .overlay { if contrast == .increased { Capsule().strokeBorder(Ink.text3) } }
                .brightness(hovering && kind != .bare ? 0.05 : 0)
                .scaleEffect(configuration.isPressed ? 0.97 : 1)
                .opacity(enabled ? 1 : 0.4)
                .contentShape(Capsule())
                .onHover { hovering = $0 }
                .animation(.smooth(duration: 0.16), value: hovering).animation(.smooth(duration: 0.12), value: configuration.isPressed)
        }
    }
}

extension ButtonStyle where Self == Pill {
    static var soft: Pill { Pill() }
    static var main: Pill { Pill(kind: .main, height: 46) }
    static var hot: Pill { Pill(kind: .hot, height: 42) }
    static var bare: Pill { Pill(kind: .bare) }
    static func pill(_ kind: Pill.Kind, _ height: CGFloat, stretched: Bool = false) -> Pill { Pill(kind: kind, height: height, stretched: stretched) }
}

/// A round button with a sign, on top of the window.
struct RoundSign: View {
    var symbol: String
    @State private var hovering = false
    var body: some View {
        Image(systemName: symbol).font(.system(size: 16, weight: .medium)).foregroundStyle(Ink.text)
            .frame(width: 42, height: 42).background(hovering ? Ink.lifted : Ink.soft, in: Circle()).contentShape(Circle())
            .onHover { hovering = $0 }.animation(.smooth(duration: 0.16), value: hovering)
    }
}

/// The words between which one chooses; the chosen one is underlined.
struct Tabs<Value: Hashable>: View {
    var options: [(value: Value, title: String)]
    @Binding var chosen: Value
    @Namespace private var space

    var body: some View {
        HStack(spacing: 38) {
            ForEach(options, id: \.value) { option in
                let on = option.value == chosen
                Button { withAnimation(.smooth(duration: 0.25)) { chosen = option.value } } label: {
                    Text(option.title).font(.system(size: 17, weight: .medium)).foregroundStyle(on ? Ink.text : Ink.text3).padding(.bottom, 12)
                        .overlay(alignment: .bottom) { if on { Capsule().fill(Ink.accent).frame(height: 3).matchedGeometryEffect(id: "line", in: space) } }
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain).accessibilityAddTraits(on ? .isSelected : [])
            }
        }
    }
}

/// A few choices in one round field.
struct Switcher<Value: Hashable>: View {
    var options: [(value: Value, title: String)]
    @Binding var chosen: Value
    @Namespace private var space

    var body: some View {
        HStack(spacing: 0) {
            ForEach(options, id: \.value) { option in
                let on = option.value == chosen
                Button { withAnimation(.smooth(duration: 0.25)) { chosen = option.value } } label: {
                    Text(option.title).font(.system(size: 15, weight: .semibold)).foregroundStyle(on ? Ink.text : Ink.text2).lineLimit(1).padding(.horizontal, 22).frame(height: 40)
                        .background { if on { Capsule().fill(Ink.knob).shadow(color: .black.opacity(0.12), radius: 5, y: 2).matchedGeometryEffect(id: "knob", in: space) } }
                        .contentShape(Capsule())
                }
                .buttonStyle(.plain).accessibilityAddTraits(on ? .isSelected : [])
            }
        }
        .padding(5).background(Ink.field, in: Capsule()).fixedSize()
    }
}

extension Ink {
    static let knob = Color.adaptive(light: 0xFFFFFF, dark: 0x3A3B37)
    /// Behind terminals and logs, in light windows, too.
    static let terminal = Color(hex: 0x161714)
}

/// A round field to look for something.
struct SearchField: View {
    var prompt: String
    @Binding var text: String
    var body: some View {
        HStack(spacing: 10) {
            Image(systemName: "magnifyingglass").font(.system(size: 14, weight: .medium)).foregroundStyle(Ink.text3)
            TextField(prompt, text: $text).textFieldStyle(.plain).font(.reading)
            if !text.isEmpty { Button { text = "" } label: { Image(systemName: "xmark.circle.fill").foregroundStyle(Ink.text3) }.buttonStyle(.plain).accessibilityLabel("Clear") }
        }
        .padding(.horizontal, 17).frame(height: 42).background(Ink.field, in: Capsule())
    }
}

/// A field with its name above it.
struct Field<Content: View>: View {
    var title: String
    @ViewBuilder var content: Content
    var body: some View {
        VStack(alignment: .leading, spacing: 9) {
            Text(title).font(.system(size: 15, weight: .medium)).foregroundStyle(Ink.text2)
            content
        }
    }
}

extension View {
    /// The look of something one types into.
    func typed() -> some View { textFieldStyle(.plain).font(.system(size: 16, weight: .medium)).padding(.horizontal, 18).frame(height: 50).background(Ink.field, in: RoundedRectangle(cornerRadius: 16, style: .continuous)) }
}

/// The top of every page: one sentence that says how things are.
struct PageHeader<Trailing: View>: View {
    var title, subtitle: String
    @ViewBuilder var trailing: Trailing

    var body: some View {
        HStack(alignment: .bottom, spacing: 32) {
            Statement(title: title, subtitle: subtitle)
            Spacer(minLength: 0)
            HStack(spacing: 12) { trailing }.fixedSize()
        }
    }
}

extension PageHeader where Trailing == EmptyView {
    init(title: String, subtitle: String) { self.init(title: title, subtitle: subtitle) { EmptyView() } }
}

struct Statement: View {
    var title, subtitle: String
    var width: CGFloat = 660

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(title).font(.statement).tracking(-1.9).lineSpacing(-4).foregroundStyle(Ink.text)
                .lineLimit(2).minimumScaleFactor(0.55).fixedSize(horizontal: false, vertical: true)
                .contentTransition(.opacity).textSelection(.enabled).accessibilityAddTraits(.isHeader)
            if !subtitle.isEmpty { Text(subtitle).font(.system(size: 19)).foregroundStyle(Ink.text2).lineSpacing(3).fixedSize(horizontal: false, vertical: true) }
        }
        .frame(maxWidth: width, alignment: .leading)
    }
}

/// What a part of a page is about, with something to do at its end.
struct SectionTitle<Trailing: View>: View {
    var text: String
    var more = ""
    @ViewBuilder var trailing: Trailing

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 14) {
            Text(text).font(.title).tracking(-0.45).accessibilityAddTraits(.isHeader)
            if !more.isEmpty { Text(more).font(.system(size: 16)).foregroundStyle(Ink.text3) }
            Spacer(minLength: 0)
            trailing
        }
        .padding(.bottom, 20)
    }
}

extension SectionTitle where Trailing == EmptyView {
    init(_ text: String, more: String = "") { self.init(text: text, more: more) { EmptyView() } }
}

/// A word that leads somewhere.
struct Leads: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View {
        configuration.label.font(.system(size: 15, weight: .medium)).foregroundStyle(Ink.accent).opacity(configuration.isPressed ? 0.6 : 1).contentShape(Rectangle())
    }
}
extension ButtonStyle where Self == Leads { static var leads: Leads { Leads() } }

/// A scrolling page with the margins all pages share.
struct Page<Content: View>: View {
    /// Between the sentence on top and what follows.
    var spacing: CGFloat = 48
    @ViewBuilder var content: Content
    @State private var narrow = false

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: spacing) { content }
                .foregroundStyle(Ink.text)
                .padding(.horizontal, narrow ? Metrics.narrow : Metrics.page)
                .padding(.top, Metrics.top).padding(.bottom, Metrics.page)
                .frame(maxWidth: 1240 + 2 * Metrics.page, alignment: .leading)
                .frame(maxWidth: .infinity)
        }
        .scrollEdgeEffectStyle(.soft, for: .top)
        .onGeometryChange(for: Bool.self) { $0.size.width < 900 } action: { narrow = $0 }
    }
}

/// When there is nothing to show yet: a sign, a sentence and what to do.
struct Beginning<Action: View>: View {
    var symbol, text: String
    @ViewBuilder var action: Action

    var body: some View {
        VStack(alignment: .leading, spacing: 26) {
            Image(systemName: symbol).font(.system(size: 30, weight: .regular)).foregroundStyle(Ink.accent)
                .frame(width: 84, height: 84).background(Ink.accent.opacity(0.13), in: RoundedRectangle(cornerRadius: 28, style: .continuous))
            Text(text).font(.system(size: 17)).foregroundStyle(Ink.text2).lineSpacing(4).frame(maxWidth: 480, alignment: .leading)
            action
        }
        .padding(.top, 20)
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
