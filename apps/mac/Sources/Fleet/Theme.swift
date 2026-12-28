// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import AppKit
import FleetKit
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

/// The colors, light or dark. Everything is grey. Color means that something is
/// wrong: red is lost or failed, amber needs a look soon.
enum Ink {
    static let ground = Color.adaptive(light: 0xFFFFFF, dark: 0x1C1C1D)
    static let raised = Color.adaptive(light: 0xFFFFFF, dark: 0x262628)
    static let text = Color.adaptive(light: 0x1B1B1D, dark: 0xEDEDEF)
    // Every one of these can be read (4.5 to 1 or better) on every ground below, also on
    // what is picked: the picture run measures it (Snapshots.tryColours).
    static let text2 = Color.adaptive(light: 0x505056, dark: 0xC4C4CA)
    static let text3 = Color.adaptive(light: 0x5F5F65, dark: 0xB4B4BA)
    /// The side bar has a ground of its own, so that no picture on the desktop shines through.
    static let side = Color.adaptive(light: 0xF2F2F4, dark: 0x161617)
    /// Hairlines, and the edge of what can be pressed or typed into.
    static let line = Color.adaptive(light: 0x000000, dark: 0xFFFFFF, veil: (0.085, 0.075))
    static let edge = Color.adaptive(light: 0x000000, dark: 0xFFFFFF, veil: (0.17, 0.14))
    /// Behind what is picked, what the pointer is on, and what one types into.
    static let picked = Color.adaptive(light: 0x000000, dark: 0xFFFFFF, veil: (0.075, 0.10))
    static let hover = Color.adaptive(light: 0x000000, dark: 0xFFFFFF, veil: (0.025, 0.04))
    /// The empty part of a gauge.
    static let track = Color.adaptive(light: 0x000000, dark: 0xFFFFFF, veil: (0.12, 0.13))
    static let red = Color.adaptive(light: 0xB02A22, dark: 0xFF9F97)
    static let amber = Color.adaptive(light: 0x7D4E00, dark: 0xE5AC4C)
    /// The one button that matters.
    static let strong = Color.adaptive(light: 0x1B1B1D, dark: 0xEDEDEF)
    /// What stands on it, and on a mark filled with amber or red.
    static let onStrong = Color.adaptive(light: 0xFFFFFF, dark: 0x1C1C1D)
    static let terminal = Color(hex: 0x121213)
    /// From idle to flat out.
    static let heat = [Color.adaptive(light: 0xF0F0F1, dark: 0x242426), .adaptive(light: 0xDDDDE0, dark: 0x343437), .adaptive(light: 0xBFBFC4, dark: 0x505055), .adaptive(light: 0x8E8E95, dark: 0x85858B), .adaptive(light: 0x4B4B50, dark: 0xD0D0D4)]
}

/// Sizes. Those that hold text grow with it.
enum Metrics {
    /// How large the person wants everything, from 0.85 to 1.4.
    static var zoom = CGFloat(UserDefaults.standard.object(forKey: "zoom") as? Double ?? 1)
    /// From the edge of a page or list to its content.
    static let edge: CGFloat = 26
    static let radius: CGFloat = 10
    static var row: CGFloat { 42 * zoom }
    static var compact: CGFloat { 36 * zoom }
    static var tall: CGFloat { 58 * zoom }
    static var details: CGFloat { 330 * zoom }
}

extension Font {
    static func sized(_ size: CGFloat, _ weight: Font.Weight = .regular) -> Font { .system(size: size * Metrics.zoom, weight: weight) }
    static var title: Font { sized(17, .semibold) }
    static var heading: Font { sized(15, .semibold) }
    static var reading: Font { sized(14) }
    static var quiet: Font { sized(13) }
    /// Heads of columns and groups.
    static var label: Font { sized(12, .medium) }
    /// Only for what is code or an address: paths, ports, versions, commands.
    static func code(_ size: CGFloat = 12.5, _ weight: Font.Weight = .regular) -> Font { .system(size: size * Metrics.zoom, weight: weight, design: .monospaced) }
}

/// How things move: at once, smoothly and without a bounce. With reduced motion
/// they only fade.
enum Motion {
    case pick, tab, page, slide, value
    var animation: Animation {
        switch self {
        case .pick: .easeOut(duration: 0.14)
        case .tab, .page: .easeOut(duration: 0.16)
        case .slide: .spring(duration: 0.22, bounce: 0)
        case .value: .smooth(duration: 0.3)
        }
    }
}

private struct Moved<Value: Equatable>: ViewModifier {
    @Environment(\.accessibilityReduceMotion) private var still
    var motion: Motion
    var value: Value
    func body(content: Content) -> some View { content.animation(still ? .easeOut(duration: 0.1) : motion.animation, value: value) }
}
extension View {
    func moves(_ motion: Motion, _ value: some Equatable) -> some View { modifier(Moved(motion: motion, value: value)) }
}

/// How something stands, by shape and color. Words always stand beside it.
struct Sign: View {
    enum Kind { case fine, warning, failed, waiting, running, done }
    var kind: Kind

    var body: some View {
        Group {
            switch kind {
            case .fine: Circle().fill(Ink.text3.opacity(0.75)).frame(width: 6, height: 6)
            case .warning: Image(systemName: "triangle.fill").font(.sized(9)).foregroundStyle(Ink.amber)
            case .failed: Image(systemName: "xmark.square.fill").font(.sized(11)).foregroundStyle(Ink.red)
            case .waiting: Circle().strokeBorder(Ink.text3, style: StrokeStyle(lineWidth: 1, dash: [2, 2])).frame(width: 9, height: 9)
            case .running: ProgressView().controlSize(.mini)
            case .done: Image(systemName: "checkmark").font(.sized(9, .bold)).foregroundStyle(Ink.text2)
            }
        }
        .frame(width: 12, height: 12).accessibilityHidden(true)
    }
}

extension Sign {
    init(_ health: Health) {
        switch health {
        case .ok: self.init(kind: .fine)
        case .attention: self.init(kind: .warning)
        case .offline: self.init(kind: .failed)
        case .pending: self.init(kind: .waiting)
        }
    }
}

/// A share as a short bar with a mark where it gets too much, and the figure.
struct Gauge: View {
    var value: Double?
    /// From where on Fleet warns.
    var limit: Feature.Limits.Limit
    /// Where it usually is, if enough is known.
    var usual: ClosedRange<Double>?
    var width: CGFloat = 52
    /// What it is a share of, for those who cannot see the column.
    var name = ""

    var body: some View {
        if let value {
            let tint = limit.tint(value), mark = limit.warning / 100
            HStack(spacing: 7) {
                ZStack(alignment: .leading) {
                    Capsule().fill(Ink.track).frame(height: 4)
                    if let usual { RoundedRectangle(cornerRadius: 1.5).fill(Ink.track).frame(width: max(3, width * (usual.upperBound - usual.lowerBound)), height: 9).offset(x: width * usual.lowerBound) }
                    Capsule().fill(tint ?? Ink.text2).frame(width: max(2, width * min(1, value)), height: 4)
                    if mark < 1 { Ink.text3.frame(width: 1, height: 8).offset(x: width * mark) }
                }
                .frame(width: width, height: 4)
                Text(value.percent).monospacedDigit().foregroundStyle(tint ?? Ink.text).lineLimit(1).fixedSize().frame(width: 40 * Metrics.zoom, alignment: .trailing)
            }
            .contentTransition(.numericText(value: value)).moves(.value, value)
            .font(.reading).accessibilityElement(children: .ignore).accessibilityLabel("\(name) \(value.percent)\(tint == nil ? "" : ", too much")")
        } else {
            Text("–").font(.reading).foregroundStyle(Ink.text3).accessibilityLabel("\(name) unknown")
        }
    }
}

extension Feature.Limits.Limit {
    /// The colour of a reading (a share from 0 to 1) that is worth a warning.
    func tint(_ value: Double?) -> Color? {
        guard let value else { return nil }
        return value * 100 >= critical ? Ink.red : value * 100 >= warning ? Ink.amber : nil
    }
}

extension [Double] {
    /// Between which values most of the readings lie; nil when there are too few.
    var usual: ClosedRange<Double>? {
        guard count >= 24 else { return nil }
        let sorted = sorted()
        return sorted[count / 10]...sorted[count - 1 - count / 10]
    }
}

/// How a reading went, from 0 to 1, always on the same scale so that lines can be
/// compared. It ends where the readings end.
struct Spark: View {
    var series: [Double?]
    var tint = Ink.text2
    var filled = false
    var limit: Double?
    /// Lines at every quarter, for the large ones.
    var ruled = false

    var body: some View {
        Canvas { context, size in
            func y(_ value: Double) -> CGFloat { size.height - 1 - CGFloat(min(1, max(0, value))) * (size.height - 2) }
            if ruled { for quarter in 0...4 { let at = y(Double(quarter) / 4); context.fill(Path(CGRect(x: 0, y: at, width: size.width, height: 1)), with: .color(Ink.line)) } }
            if let limit { context.stroke(Path { $0.move(to: CGPoint(x: 0, y: y(limit))); $0.addLine(to: CGPoint(x: size.width, y: y(limit))) }, with: .color(tint.opacity(0.7)), style: StrokeStyle(lineWidth: 1, dash: [3, 3])) }
            // One reading is no line.
            guard series.lazy.compactMap(\.self).prefix(2).count > 1 else { return }
            let step = size.width / CGFloat(series.count - 1)
            var line = Path(), last: CGPoint?, first: CGPoint?
            for (i, value) in series.enumerated() {
                guard let value else { last = nil; continue }
                let point = CGPoint(x: CGFloat(i) * step, y: y(value))
                if last == nil { line.move(to: point); if first == nil { first = point } } else { line.addLine(to: point) }
                last = point
            }
            if filled, let first, let end = line.currentPoint, !series.contains(where: { $0 == nil }) {
                var area = line
                area.addLine(to: CGPoint(x: end.x, y: size.height)); area.addLine(to: CGPoint(x: first.x, y: size.height)); area.closeSubpath()
                context.fill(area, with: .color(tint.opacity(0.08)))
            }
            context.stroke(line, with: .color(tint), style: StrokeStyle(lineWidth: ruled ? 1.3 : 1.2, lineJoin: .round))
            if last == nil, let end = line.currentPoint { context.fill(Path(ellipseIn: CGRect(x: end.x - 1.7, y: end.y - 1.7, width: 3.4, height: 3.4)), with: .color(tint)) }
        }
        .accessibilityHidden(true)
    }
}

/// The one button that matters: in the shape of the system's, but black on white or
/// white on black, so that it stands out and can be read in every state.
private struct Main: ButtonStyle {
    @Environment(\.isEnabled) private var enabled
    var large: Bool
    func makeBody(configuration: Configuration) -> some View {
        configuration.label.foregroundStyle(Ink.onStrong).padding(.horizontal, large ? 20 : 14).frame(minHeight: (large ? 36 : 28) * Metrics.zoom)
            .background(Ink.strong.opacity(configuration.isPressed ? 0.75 : 1), in: Capsule()).contentShape(Capsule()).opacity(enabled ? 1 : 0.35)
    }
}

/// The buttons: one that matters, ordinary ones, and quiet ones in rows.
struct Press: PrimitiveButtonStyle {
    enum Kind { case strong, normal, quiet }
    var kind = Kind.normal
    var danger = false

    func makeBody(configuration: Configuration) -> some View { Face(kind: kind, danger: danger, configuration: configuration) }

    /// The buttons of the system, in the sizes this app needs.
    private struct Face: View {
        @Environment(\.controlSize) private var size
        var kind: Kind
        var danger: Bool
        var configuration: Configuration
        var body: some View {
            // A large one is for the one thing to do on an otherwise empty page.
            let large = size == .large, button = Button(configuration).font(.sized(large ? 15 : 13.5, large ? .semibold : .regular)).lineLimit(1).fixedSize()
            switch kind {
            case .strong: Button(configuration).font(.sized(large ? 15 : 13.5, .semibold)).lineLimit(1).fixedSize().buttonStyle(Main(large: large))
            case .normal: button.buttonStyle(.bordered).tint(danger ? Ink.red : Ink.text).foregroundStyle(danger ? Ink.red : Ink.text).controlSize(large ? .extraLarge : .large)
            // It has no edge, so it keeps its distance from what stands beside it.
            case .quiet: button.buttonStyle(.borderless).foregroundStyle(danger ? Ink.red : Ink.text2).controlSize(large ? .extraLarge : .large).padding(.horizontal, 7)
            }
        }
    }
}

extension PrimitiveButtonStyle where Self == Press {
    static var strong: Press { Press(kind: .strong) }
    static var normal: Press { Press() }
    static var quiet: Press { Press(kind: .quiet) }
    static var danger: Press { Press(danger: true) }
}

/// A menu out of which one thing is chosen. It is drawn here because the system's
/// own goes blank when light and dark change while it is on the screen.
struct Choice<Value: Hashable>: View {
    /// What is chosen, for those who do not see where it stands.
    var title: String
    var options: [(value: Value, title: String)]
    @Binding var chosen: Value
    @Environment(\.isEnabled) private var enabled
    @State private var hovering = false

    init(_ title: String, _ options: [(Value, String)], _ chosen: Binding<Value>) {
        self.title = title; self.options = options.map { (value: $0.0, title: $0.1) }; _chosen = chosen
    }

    var body: some View {
        Picker(title, selection: $chosen) { ForEach(options, id: \.value) { Text($0.title).tag($0.value) } }.pickerStyle(.menu).labelsHidden().controlSize(.large).font(.sized(13.5)).fixedSize()
    }
}

/// A few choices in one field.
struct Switcher<Value: Hashable>: View {
    var options: [(value: Value, title: String)]
    @Binding var chosen: Value
    var body: some View {
        Picker("", selection: $chosen) { ForEach(options, id: \.value) { Text($0.title).tag($0.value) } }.pickerStyle(.segmented).labelsHidden().controlSize(.large).fixedSize()
    }
}

extension View {
    /// A menu that looks like the buttons beside it.
    func menuButton() -> some View { menuStyle(.button).buttonStyle(.bordered).tint(Ink.text).menuIndicator(.visible).controlSize(.large).font(.sized(13.5)).foregroundStyle(Ink.text).fixedSize() }
}

/// A field to narrow down a list.
struct FilterField: NSViewRepresentable {
    var prompt: String
    @Binding var text: String

    func makeNSView(context: Context) -> NSSearchField {
        let field = NSSearchField()
        (field.placeholderString, field.delegate, field.controlSize, field.sendsSearchStringImmediately) = (prompt, context.coordinator, .large, true)
        field.setContentHuggingPriority(.defaultLow, for: .horizontal)
        return field
    }
    func updateNSView(_ field: NSSearchField, context: Context) { context.coordinator.text = $text; if field.stringValue != text { field.stringValue = text } }
    func makeCoordinator() -> Coordinator { Coordinator(text: $text) }
    final class Coordinator: NSObject, NSSearchFieldDelegate {
        var text: Binding<String>
        init(text: Binding<String>) { self.text = text }
        func controlTextDidChange(_ note: Notification) { if let field = note.object as? NSSearchField { text.wrappedValue = field.stringValue } }
    }
}

extension View {
    /// The look of something one types into.
    func typed() -> some View { textFieldStyle(.roundedBorder).font(.reading).controlSize(.large) }
}

/// A field with its name above it.
struct Field<Content: View>: View {
    var title: String
    @ViewBuilder var content: Content
    var body: some View { VStack(alignment: .leading, spacing: 5) { Text(title).font(.quiet).foregroundStyle(Ink.text2); content } }
}

/// The line above a list: what it holds, how many, and what to do with it.
struct Head<Trailing: View>: View {
    var text: String
    var more = ""
    var height: CGFloat = 44
    @ViewBuilder var trailing: Trailing

    var body: some View {
        HStack(spacing: 7) {
            Text(text).font(.heading).accessibilityAddTraits(.isHeader)
            if !more.isEmpty { Text(more).font(.reading).foregroundStyle(Ink.text3).monospacedDigit() }
            Spacer(minLength: 12)
            trailing
        }
        .lineLimit(1).padding(.horizontal, Metrics.edge).frame(height: height)
    }
}
extension Head where Trailing == EmptyView {
    init(_ text: String, more: String = "", height: CGFloat = 44) { self.init(text: text, more: more, height: height) { EmptyView() } }
}

/// A line of a list. It can be picked, and tells the pointer that it can.
struct Line<Content: View>: View {
    var picked = false
    var height = Metrics.row
    /// Shared by the lines of a list, so that the highlight glides between them.
    var glide: Namespace.ID?
    @ViewBuilder var content: Content
    @State private var hovering = false

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: 8, style: .continuous)
        HStack(spacing: 0) { content }
            .font(.reading).lineLimit(1).padding(.horizontal, 12).frame(height: height).frame(maxWidth: .infinity, alignment: .leading)
            .background(hovering && !picked ? Ink.hover : .clear, in: shape)
            .background { if picked { if let glide { shape.fill(Ink.picked).matchedGeometryEffect(id: "picked", in: glide) } else { shape.fill(Ink.picked) } } }
            .overlay(alignment: .bottom) { if !picked { Ink.line.frame(height: 1).padding(.leading, 12) } }
            .padding(.horizontal, Metrics.edge - 12).contentShape(Rectangle()).onHover { hovering = $0 }
    }
}

/// A part of the details beside a list.
struct Part<Content: View>: View {
    var title: String
    @ViewBuilder var content: Content
    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text(title).font(.label).foregroundStyle(Ink.text3).padding(.bottom, 6).accessibilityAddTraits(.isHeader)
            content
        }
        .frame(maxWidth: .infinity, alignment: .leading).containerValue(\.isPart, true)
    }
}

// Written out, as @Entry needs all of Xcode: like this the command line tools can build the app.
private struct IsPart: ContainerValueKey { static var defaultValue: Bool { false } }
extension ContainerValues {
    var isPart: Bool {
        get { self[IsPart.self] }
        set { self[IsPart.self] = newValue }
    }
}

/// Parts under each other, with a line between two of them.
struct Parts<Content: View>: View {
    @ViewBuilder var content: Content
    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Group(subviews: content) { views in
                ForEach(Array(views.enumerated()), id: \.element.id) { index, view in
                    if index > 0, view.containerValues.isPart {
                        if views[index - 1].containerValues.isPart { Ink.line.frame(height: 1).padding(.vertical, 15) } else { Color.clear.frame(height: 18) }
                    } else if index > 0, views[index - 1].containerValues.isPart { Color.clear.frame(height: 16) }
                    view
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

/// Something, what it is about, and a value at the end of the line.
struct Fact: View {
    var name: String
    var about = ""
    var value = ""
    var code = false
    var body: some View {
        HStack(spacing: 8) {
            Text(name).font(code ? .code() : .reading)
            if !about.isEmpty { Text(about).foregroundStyle(Ink.text2).truncationMode(.middle) }
            Spacer(minLength: 6)
            Text(value).foregroundStyle(Ink.text3).monospacedDigit().layoutPriority(1)
        }
        .font(.reading).lineLimit(1).frame(height: 27 * Metrics.zoom).accessibilityElement(children: .combine)
    }
}

/// Something that happened, in as many lines as it needs, and when.
struct Noted: View {
    var title: String
    var detail = ""
    var time: String
    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            Text("\(title) \(Text(detail).foregroundStyle(Ink.text2))").lineLimit(3).fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 4)
            Text(time).foregroundStyle(Ink.text3).monospacedDigit().lineLimit(1).fixedSize()
        }
        .font(.reading).padding(.vertical, 4).accessibilityElement(children: .combine)
    }
}

/// Names and values under each other.
struct Facts: View {
    var rows: [(name: String, value: String, code: Bool)]
    var body: some View {
        Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 12, verticalSpacing: 8) {
            ForEach(rows.filter { !$0.value.isEmpty }, id: \.name) { row in
                GridRow {
                    Text(row.name).foregroundStyle(Ink.text3).frame(width: 88 * Metrics.zoom, alignment: .leading).help(Glossary.explain(row.name))
                    Text(row.value).font(row.code ? .code() : .reading).foregroundStyle(row.code ? Ink.text2 : Ink.text).textSelection(.enabled).lineLimit(3)
                }
            }
        }
        .font(.reading)
    }
}

/// How far something is.
struct Track: View {
    var value: Double?
    var width: CGFloat = 110
    var body: some View {
        ZStack(alignment: .leading) { Capsule().fill(Ink.track); Capsule().fill(Ink.text).frame(width: max(3, width * min(1, max(0, value ?? 0)))).opacity(value == nil ? 0 : 1) }
            .frame(width: width, height: 4).accessibilityElement().accessibilityLabel("Progress").accessibilityValue(value?.percent ?? "going on")
    }
}

/// When a list is empty: what it is for, and the one thing to begin with.
struct Beginning<Action: View>: View {
    var title, text: String
    @ViewBuilder var action: Action
    var body: some View {
        VStack(alignment: .leading, spacing: 5) {
            Text(title).font(.title)
            Text(text).font(.reading).foregroundStyle(Ink.text2).lineSpacing(2).frame(maxWidth: 440, alignment: .leading)
            HStack(spacing: 8) { action }.padding(.top, 11)
        }
        .padding(Metrics.edge).frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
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
