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

/// The colors, light or dark: a cool, quiet ground, so that the servers and what
/// they need are what has color.
enum Ink {
    static let canvas = Color.adaptive(light: 0xF2F5FB, dark: 0x10131B)
    static let panel = Color.adaptive(light: 0xFFFFFF, dark: 0x1C212D)
    static let lifted = Color.adaptive(light: 0xFFFFFF, dark: 0x262C3A)
    /// The hairline around a panel.
    static let edge = Color.adaptive(light: 0x293962, dark: 0xFFFFFF, veil: (0.09, 0.085))
    /// What one types into.
    static let field = Color.adaptive(light: 0x18284B, dark: 0xFFFFFF, veil: (0.055, 0.06))
    /// A quiet button.
    static let soft = Color.adaptive(light: 0x233256, dark: 0xFFFFFF, veil: (0.075, 0.09))
    static let text = Color.adaptive(light: 0x141B2B, dark: 0xF6F7FD)
    static let text2 = Color.adaptive(light: 0x475265, dark: 0xBEC5D5)
    static let text3 = Color.adaptive(light: 0x59647A, dark: 0x9EA9BF)
    static let line = Color.adaptive(light: 0x122444, dark: 0xFFFFFF, veil: (0.10, 0.10))
    static let accent = Color.adaptive(light: 0xB34400, dark: 0xFF9659)
    static let onAccent = Color(hex: 0x371604)
    static let bright = Color.adaptive(light: 0x8F3600, dark: 0xFFC79E)
    static let amber = Color.adaptive(light: 0x965000, dark: 0xFFBB57)
    static let red = Color.adaptive(light: 0xC02E40, dark: 0xFF797C)
    static let blue = Color.adaptive(light: 0x0968C2, dark: 0x70BAFF)
    static let green = Color.adaptive(light: 0x007953, dark: 0x50DFB1)
    static let purple = Color.adaptive(light: 0x7250CB, dark: 0xB5A0FF)
    /// The button that helps when something is wrong.
    static let hot = Color.adaptive(light: 0xC02E40, dark: 0xFF8C8F)
    static let onHot = Color.adaptive(light: 0xFFFFFF, dark: 0x2A0709)
    static let cable = Color.adaptive(light: 0x9AA6BC, dark: 0x55607A)
    /// The one that matters most, in both appearances the color of the sign of Fleet.
    static let main = LinearGradient(colors: [Color(hex: 0xFFA568), Color(hex: 0xFF8946)], startPoint: .top, endPoint: .bottom)
    /// From idle to flat out.
    static let heat = [Color.adaptive(light: 0xE4E9F3, dark: 0x1E2431), .adaptive(light: 0xF6DDCB, dark: 0x3A2B28), .adaptive(light: 0xF0B791, dark: 0x764731),
                       .adaptive(light: 0xE07B3E, dark: 0xD57740), .adaptive(light: 0xAD4308, dark: 0xFFB583)]
}

enum Metrics {
    static let page: CGFloat = 46, narrow: CGFloat = 30, top: CGFloat = 92
    static let section: CGFloat = 44
    static let hero: CGFloat = 24, tile: CGFloat = 22, field: CGFloat = 13
    /// The side bar, which floats.
    static let bar: CGFloat = 242, gap: CGFloat = 12
    /// Free at the lower end of a page, so that the shelf hides nothing.
    static let shelf: CGFloat = 134
}

extension Font {
    /// The name of a page.
    static let statement = Font.system(size: 40, weight: .bold)
    static let title = Font.system(size: 24, weight: .semibold)
    static let heading = Font.system(size: 18, weight: .semibold)
    static let reading = Font.system(size: 14.5)
    static let quiet = Font.system(size: 13)
    /// Names of servers and readings: digits of equal width, so that nothing jumps.
    static func unit(_ size: CGFloat, _ weight: Font.Weight = .regular) -> Font { .system(size: size, weight: weight).monospacedDigit() }
    /// Only for what is code: the text of files and logs.
    static func code(_ size: CGFloat, _ weight: Font.Weight = .regular) -> Font { .system(size: size, weight: weight, design: .monospaced) }
}

/// The ground of every window: deep and cool, with light falling in from above.
struct Backdrop: View {
    @Environment(\.colorScheme) private var scheme

    var body: some View {
        let dark = scheme == .dark
        Ink.canvas.overlay {
            ZStack {
                light(dark ? 0x352F5C : 0xDDD2FC, dark ? 0.62 : 0.95, .init(x: 0.84, y: -0.02), 0.62)
                light(dark ? 0x2B4570 : 0xC6DFFF, dark ? 0.72 : 0.95, .init(x: 0.42, y: -0.16), 0.74)
                light(dark ? 0x21406A : 0xB4D8FF, dark ? 0.80 : 0.95, .init(x: -0.05, y: 0.92), 0.46)
            }
        }
        .ignoresSafeArea().accessibilityHidden(true)
    }

    private func light(_ color: UInt32, _ strength: Double, _ center: UnitPoint, _ reach: CGFloat) -> some View {
        EllipticalGradient(colors: [Color(hex: color, opacity: strength), Color(hex: color, opacity: 0)], center: center, startRadiusFraction: 0, endRadiusFraction: reach)
    }
}

/// A surface for one thing that can be opened or decided about. With a tint,
/// some of that color falls on its upper corner.
struct Panel: ViewModifier {
    @Environment(\.colorScheme) private var scheme
    @Environment(\.colorSchemeContrast) private var contrast
    var padding: CGFloat = 24
    var radius = Metrics.tile
    var lifted = false
    var tint: Color?

    func body(content: Content) -> some View {
        let shape = RoundedRectangle(cornerRadius: radius, style: .continuous), dark = scheme == .dark
        content
            .padding(padding)
            .background {
                shape.fill((lifted ? Ink.lifted : Ink.panel).opacity(0.94))
                    .overlay { if let tint { shape.fill(EllipticalGradient(colors: [tint.opacity(dark ? 0.15 : 0.11), tint.opacity(0)], center: .topLeading, startRadiusFraction: 0, endRadiusFraction: 0.95)) } }
                    .shadow(color: dark ? .black.opacity(lifted ? 0.34 : 0.10) : Color(hex: 0x344466, opacity: lifted ? 0.20 : 0.10), radius: lifted ? 20 : 11, y: lifted ? 10 : 5)
            }
            .overlay { shape.strokeBorder(contrast == .increased ? Ink.text3 : Ink.edge, lineWidth: 1) }
    }
}

extension View {
    func panel(padding: CGFloat = 24, radius: CGFloat = Metrics.tile, lifted: Bool = false, tint: Color? = nil) -> some View { modifier(Panel(padding: padding, radius: radius, lifted: lifted, tint: tint)) }
}

/// The sign of a feature on a soft square of its color.
struct Medal: View {
    var symbol: String
    var tint: Color
    var size: CGFloat = 46
    var body: some View {
        Image(systemName: symbol).font(.system(size: size * 0.42, weight: .medium)).foregroundStyle(tint)
            .frame(width: size, height: size).background(tint.opacity(0.15), in: RoundedRectangle(cornerRadius: size * 0.32, style: .continuous))
            .accessibilityHidden(true)
    }
}

/// The buttons of the app: round, quiet, and one that matters.
struct Pill: ButtonStyle {
    enum Kind { case soft, main, hot, bare }
    var kind = Kind.soft
    var height: CGFloat = 34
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
            case .main: (.clear, Ink.onAccent)
            case .hot: (Ink.hot, Ink.onHot)
            case .bare: (hovering ? Ink.soft : .clear, Ink.text2)
            }
        }

        var body: some View {
            configuration.label
                .font(.system(size: height > 44 ? 15 : height < 34 ? 13 : 14, weight: .medium)).lineLimit(1).foregroundStyle(colors.ink)
                .fixedSize(horizontal: !stretched, vertical: true).frame(maxWidth: stretched ? .infinity : nil)
                .padding(.horizontal, height * 0.49).frame(minWidth: height, minHeight: height)
                .background { if kind == .main { Capsule().fill(Ink.main).shadow(color: Color(hex: 0xEA7128, opacity: 0.24), radius: 9, y: 3) } else { Capsule().fill(colors.fill) } }
                .overlay { if contrast == .increased { Capsule().strokeBorder(Ink.text3) } else if kind != .bare { Capsule().strokeBorder(LinearGradient(colors: [.white.opacity(kind == .main ? 0.42 : 0.12), .clear], startPoint: .top, endPoint: .center), lineWidth: 1) } }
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
    static var main: Pill { Pill(kind: .main, height: 38) }
    static var hot: Pill { Pill(kind: .hot, height: 36) }
    static var bare: Pill { Pill(kind: .bare) }
    static func pill(_ kind: Pill.Kind, _ height: CGFloat, stretched: Bool = false) -> Pill { Pill(kind: kind, height: height, stretched: stretched) }
}

/// A round button with a sign, on top of the window.
struct RoundSign: View {
    var symbol: String
    @State private var hovering = false
    var body: some View {
        Image(systemName: symbol).font(.system(size: 14, weight: .medium)).foregroundStyle(Ink.text)
            .frame(width: 36, height: 36).background(hovering ? Ink.lifted : Ink.soft, in: Circle()).overlay { Circle().strokeBorder(Ink.edge) }.contentShape(Circle())
            .onHover { hovering = $0 }.animation(.smooth(duration: 0.16), value: hovering)
    }
}

/// The words between which one chooses; the chosen one is underlined.
struct Tabs<Value: Hashable>: View {
    var options: [(value: Value, title: String)]
    @Binding var chosen: Value
    @Namespace private var space

    var body: some View {
        HStack(spacing: 31) {
            ForEach(options, id: \.value) { option in
                let on = option.value == chosen
                Button { withAnimation(.smooth(duration: 0.25)) { chosen = option.value } } label: {
                    Text(option.title).font(.system(size: 15, weight: on ? .semibold : .medium)).foregroundStyle(on ? Ink.text : Ink.text2).padding(.vertical, 17)
                        .overlay(alignment: .bottom) { if on { Capsule().fill(Ink.accent).frame(height: 3).matchedGeometryEffect(id: "line", in: space) } }
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain).accessibilityAddTraits(on ? .isSelected : [])
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(alignment: .bottom) { Ink.line.frame(height: 1) }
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
                    Text(option.title).font(.system(size: 13.5, weight: .medium)).foregroundStyle(on ? Ink.text : Ink.text2).lineLimit(1).padding(.horizontal, 17).frame(height: 30)
                        .background { if on { Capsule().fill(Ink.knob).shadow(color: .black.opacity(0.12), radius: 5, y: 2).matchedGeometryEffect(id: "knob", in: space) } }
                        .contentShape(Capsule())
                }
                .buttonStyle(.plain).accessibilityAddTraits(on ? .isSelected : [])
            }
        }
        .padding(3).background(Ink.field, in: Capsule()).fixedSize()
    }
}

extension Ink {
    static let knob = Color.adaptive(light: 0xFFFFFF, dark: 0x3B4356)
    /// Behind terminals and logs, in light windows, too.
    static let terminal = Color(hex: 0x080C14)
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
        .padding(.horizontal, 14).frame(height: 36).background(Ink.field, in: Capsule()).overlay { Capsule().strokeBorder(Ink.edge) }
    }
}

/// A field with its name above it.
struct Field<Content: View>: View {
    var title: String
    @ViewBuilder var content: Content
    var body: some View {
        VStack(alignment: .leading, spacing: 9) {
            Text(title).font(.system(size: 13.5, weight: .medium)).foregroundStyle(Ink.text2)
            content
        }
    }
}

extension View {
    /// The look of something one types into.
    func typed() -> some View { textFieldStyle(.plain).font(.system(size: 14.5)).padding(.horizontal, 14).frame(height: 40).background(Ink.field, in: RoundedRectangle(cornerRadius: Metrics.field, style: .continuous)).overlay { RoundedRectangle(cornerRadius: Metrics.field, style: .continuous).strokeBorder(Ink.edge) } }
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
        VStack(alignment: .leading, spacing: 7) {
            Text(title).font(.statement).tracking(-1.4).lineSpacing(-2).foregroundStyle(Ink.text)
                .lineLimit(2).minimumScaleFactor(0.55).fixedSize(horizontal: false, vertical: true)
                .contentTransition(.opacity).textSelection(.enabled).accessibilityAddTraits(.isHeader)
            if !subtitle.isEmpty { Text(subtitle).font(.system(size: 15)).foregroundStyle(Ink.text2).lineSpacing(3).fixedSize(horizontal: false, vertical: true) }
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
            Text(text).font(.title).tracking(-0.6).accessibilityAddTraits(.isHeader)
            if !more.isEmpty { Text(more).font(.quiet).foregroundStyle(Ink.text3) }
            Spacer(minLength: 0)
            trailing
        }
        .padding(.bottom, 16)
    }
}

extension SectionTitle where Trailing == EmptyView {
    init(_ text: String, more: String = "") { self.init(text: text, more: more) { EmptyView() } }
}

/// A word that leads somewhere.
struct Leads: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View {
        configuration.label.font(.system(size: 14, weight: .medium)).foregroundStyle(Ink.accent).opacity(configuration.isPressed ? 0.6 : 1).contentShape(Rectangle())
    }
}
extension ButtonStyle where Self == Leads { static var leads: Leads { Leads() } }

/// A scrolling page with the margins all pages share.
struct Page<Content: View>: View {
    /// Between the sentence on top and what follows.
    var spacing: CGFloat = 30
    @ViewBuilder var content: Content
    @State private var narrow = false

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: spacing) { content }
                .foregroundStyle(Ink.text)
                .padding(.horizontal, narrow ? Metrics.narrow : Metrics.page)
                .padding(.top, Metrics.top).padding(.bottom, Metrics.shelf)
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
            Image(systemName: symbol).font(.system(size: 26, weight: .regular)).foregroundStyle(Ink.accent)
                .frame(width: 68, height: 68).background(Ink.accent.opacity(0.14), in: RoundedRectangle(cornerRadius: 22, style: .continuous))
            Text(text).font(.system(size: 15)).foregroundStyle(Ink.text2).lineSpacing(4).frame(maxWidth: 480, alignment: .leading)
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
