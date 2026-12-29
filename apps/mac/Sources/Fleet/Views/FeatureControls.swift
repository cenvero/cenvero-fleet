// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct ServerField: View {
    @Environment(AppModel.self) private var model
    var title: String
    @Binding var name: String

    var body: some View {
        Field(title: title) {
            Choice(title, [("", "Choose a server")] + model.servers.map { ($0.name, model.target($0.name)) }, $name)
        }
    }
}

struct CopyValue: View {
    var text: String
    var label: String
    var title = "Copy"
    var style = Press.quiet
    @State private var copied = false

    var body: some View {
        Button {
            NSPasteboard.general.clearContents()
            copied = NSPasteboard.general.setString(text, forType: .string)
        } label: {
            Text(copied ? "Copied" : title)
        }
        .buttonStyle(style).accessibilityLabel(copied ? "Copied" : label).help(label)
        .task(id: copied) {
            if copied { try? await Task.sleep(for: .seconds(2)); copied = false }
        }
    }
}

/// Keep the exact request while the controller waits for a yes.
@Observable
final class WorkRequest {
    var busy = false
    var errorText = ""
    var question = ""
    var retry: (() -> Void)?
    /// Whether there is anything to say about it.
    var speaks: Bool { busy || !errorText.isEmpty || retry != nil }

    func send(_ model: AppModel, about: String = "", confirmed: Bool = false, work: @escaping @MainActor (FleetClient, Bool) async throws -> Void) {
        guard !busy else { return }
        guard let client = model.client else { errorText = "Connect to Fleet to do this"; return }
        busy = true
        errorText = ""
        Task {
            defer { busy = false }
            do { try await work(client, confirmed) }
            catch let error as FleetError where error.code == "confirm-required" && !confirmed {
                question = ([error.message, error.hint] + error.conditions.map { "\($0.label): \($0.value)" } + [about]).compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: "\n")
                retry = { [weak self] in self?.send(model, confirmed: true, work: work) }
            } catch { errorText = error.localizedDescription }
        }
    }
}

struct WorkStatus: View {
    var request: WorkRequest
    var body: some View {
        VStack(alignment: .leading) {
            if request.busy { Text("Waiting for Fleet").font(.quiet).foregroundStyle(Ink.text2) }
            if !request.errorText.isEmpty { Text(request.errorText).font(.reading).foregroundStyle(Ink.red).textSelection(.enabled) }
        }
        .alert("Continue?", isPresented: Binding(get: { request.retry != nil }, set: { if !$0 { request.retry = nil } }), presenting: request.retry) { retry in
            Button("Continue") { retry() }
            Button("Cancel", role: .cancel) {}
        } message: { _ in Text(request.question) }
    }
}

extension AppModel {
    var primary: Press { features.guards.contains(where: \.isWaiting) ? .normal : .strong }
    func target(_ name: String) -> String {
        guard let group = server(name)?.group, !group.isEmpty, group != Server.withoutGroup else { return name }
        return "\(name) · \(group)"
    }
    private func named(_ server: String) -> String { self.server(server).map { $0.group == Server.withoutGroup ? "" : $0.group } ?? "" }
    func targets(_ names: [String]) -> String {
        // By group: "web-01, web-02 (Production), stage-01 (Staging)".
        let shown = names.prefix(12), groups = shown.reduce(into: [String]()) { let group = named($1); if !$0.contains(group) { $0.append(group) } }
        return groups.map { group in
            shown.filter { named($0) == group }.joined(separator: ", ") + (group.isEmpty ? "" : " (\(group))")
        }.joined(separator: ", ") + (names.count > 12 ? " and \(names.count - 12) more" : "")
    }
}

/// How wide the part of the window is that a page has for itself.
private struct PageWidth: EnvironmentKey { static let defaultValue: CGFloat = 1000 }
extension EnvironmentValues { var pageWidth: CGFloat { get { self[PageWidth.self] } set { self[PageWidth.self] = newValue } } }

/// Takes exactly the room there is. Without it a long sentence or a wide row makes
/// a page larger than a small window, and the window shows only its middle.
private struct Fitted: ViewModifier {
    func body(content: Content) -> some View {
        GeometryReader { box in
            content.environment(\.pageWidth, box.size.width).frame(width: box.size.width, height: box.size.height, alignment: .topLeading)
                // Lists of the system reach under the side bar, take that for room they have,
                // and lose their last columns. Here the page ends where the side bar begins.
                .padding(.leading, box.safeAreaInsets.leading).padding(.trailing, box.safeAreaInsets.trailing).ignoresSafeArea(.container, edges: .horizontal)
        }
        .clipped()
    }
}
extension View { func fitted() -> some View { modifier(Fitted()) } }

extension NSTableView {
    /// Where the last column ends, with the same margin after it as before the first one.
    var columnsEnd: CGFloat { numberOfColumns == 0 ? 0 : rect(ofColumn: numberOfColumns - 1).maxX + rect(ofColumn: 0).minX }
    /// How much of it one can see: a list can reach under something else.
    var shownWidth: CGFloat { enclosingScrollView.map { $0.contentView.bounds.width - $0.contentInsets.left - $0.contentInsets.right } ?? bounds.width }
}

/// Gives one column of a table what the others leave. By itself a table keeps the
/// widths it once had, and what no longer fits is cut off when the window shrinks.
private struct FillingColumn: NSViewRepresentable {
    var title: String
    var least: CGFloat
    /// What the others depend on: with it their number changes.
    var width: CGFloat

    func makeNSView(context: Context) -> Marker { Marker() }
    func updateNSView(_ view: Marker, context: Context) { (view.title, view.least) = (title, least); view.fitSoon() }

    /// Lies behind the table, as large as it.
    final class Marker: NSView {
        var title = "", least: CGFloat = 100
        private var waits = false
        private weak var watched: NSTableView?
        override func hitTest(_ point: NSPoint) -> NSView? { nil }
        override func setFrameSize(_ size: NSSize) { super.setFrameSize(size); fitSoon() }
        override func viewDidMoveToWindow() { super.viewDidMoveToWindow(); fitSoon() }

        func fitSoon() {
            guard !waits else { return }
            waits = true
            // The columns come and go in the same turn: after it.
            DispatchQueue.main.async { [weak self] in self?.waits = false; self?.fit() }
        }
        /// The table has another width: columns were added, or somebody pulls at one.
        @objc private func changed() { if NSApp.currentEvent?.type != .leftMouseDragged || window?.inLiveResize == true { fitSoon() } }

        private func fit() {
            guard window != nil else { return }
            guard let table, let clip = table.enclosingScrollView?.contentView, clip.bounds.width > 0, let column = table.tableColumns.first(where: { $0.title == title }) else { return again() }
            tries = 0
            if table !== watched {
                NotificationCenter.default.removeObserver(self)
                watched = table
                // Its own width, and that of the place it is in: either can change without the other.
                for view in [table, clip] {
                    view.postsFrameChangedNotifications = true
                    NotificationCenter.default.addObserver(self, selector: #selector(changed), name: NSView.frameDidChangeNotification, object: view)
                }
            }
            table.columnAutoresizingStyle = .noColumnAutoresizing
            let over = table.columnsEnd - table.shownWidth
            guard abs(over) >= 1 else { return }
            let now = max(least, column.width - over), rest = over - (column.width - now)
            column.width = now
            // Not enough: the others give what they can.
            let others = table.tableColumns.filter { $0 !== column }, room = others.reduce(0) { $0 + max(0, $1.width - $1.minWidth) }
            if rest > 0, room > 0 { for other in others { other.width -= max(0, other.width - other.minWidth) * min(1, rest / room) } }
            // The list itself becomes as narrow as its columns, or one could push it aside.
            table.tile()
        }
        /// The table is not there yet.
        private var tries = 0
        private func again() {
            guard tries < 20 else { return }
            tries += 1
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.05) { [weak self] in self?.fitSoon() }
        }
        /// The table in front of this view: not that of the page beside it, nor that of the page that waits below.
        private var table: NSTableView? {
            let here = convert(bounds, to: nil), middle = CGPoint(x: here.midX, y: here.midY)
            func all(_ view: NSView) -> [NSTableView] {
                if let table = view as? NSTableView { return table.tableColumns.contains { $0.title == title } && table.enclosingScrollView.map { $0.convert($0.bounds, to: nil).insetBy(dx: -4, dy: -4).contains(middle) } == true ? [table] : [] }
                return view.subviews.flatMap(all)
            }
            var around = superview
            while let view = around { if let table = all(view).last { return table }; around = view.superview }
            return nil
        }
    }
}
extension View { func filling(_ column: String, least: CGFloat, width: CGFloat) -> some View { background(FillingColumn(title: column, least: least, width: width)) } }

/// How much narrower the columns of a list are than they would like to be.
private struct ColumnScale: EnvironmentKey { static let defaultValue: CGFloat = 1 }
extension EnvironmentValues { var columnScale: CGFloat { get { self[ColumnScale.self] } set { self[ColumnScale.self] = newValue } } }
private struct Column: ViewModifier {
    @Environment(\.columnScale) private var scale
    var width: CGFloat
    var alignment: Alignment
    func body(content: Content) -> some View { content.frame(width: width > 0 ? max(min(width, 84), width * scale) * Metrics.zoom : nil, alignment: alignment).frame(maxWidth: width == 0 ? .infinity : nil, alignment: alignment) }
}

extension View {
    func column(_ width: CGFloat = 0, end: Bool = false) -> some View { modifier(Column(width: width, alignment: end ? .trailing : .leading)) }

    func codeField(_ label: String, height: CGFloat = 140) -> some View {
        font(.code()).scrollContentBackground(.hidden).autocorrectionDisabled()
            .padding(6).frame(height: height * Metrics.zoom).background(Ink.hover, in: RoundedRectangle(cornerRadius: Metrics.radius))
            .overlay { RoundedRectangle(cornerRadius: Metrics.radius).strokeBorder(Ink.edge) }.accessibilityLabel(label)
    }
}

/// A list with its details, in the type of a page.
struct WorkSplit<List: View, Details: View>: View {
    var tabs = true
    /// See Split.
    var beside = true
    var close: (() -> Void)?
    @ViewBuilder var list: List
    @ViewBuilder var details: Details
    var body: some View { Split(beside: beside, close: close) { list } details: { details }.font(.reading).monospacedDigit().tint(Ink.text2) }
}

struct Columns<Content: View>: View {
    @ViewBuilder var content: Content
    var body: some View {
        HStack(spacing: 0) { content }
            .font(.label).foregroundStyle(Ink.text3).lineLimit(1).padding(.horizontal, Metrics.edge)
            .frame(height: 28 * Metrics.zoom).overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
    }
}

/// What is picked keeps the soft form that the system has for it. As soon as a list has
/// the keys of the keyboard the system fills the row with a strong colour, and expects
/// every text in it to turn white; ours have colours of their own, and signs.
enum SoftSelection {
    static func everywhere() {
        let name = #selector(setter: NSTableRowView.isEmphasized)
        guard let method = class_getInstanceMethod(NSTableRowView.self, name) else { return }
        typealias Set = @convention(c) (AnyObject, Selector, Bool) -> Void
        let before = unsafeBitCast(method_getImplementation(method), to: Set.self)
        let after: @convention(block) (AnyObject, Bool) -> Void = { row, _ in before(row, name, false) }
        method_setImplementation(method, imp_implementationWithBlock(after))
    }
}

/// A list of the system: with its selection, its keys and its behaviour.
struct Rows<Item: Identifiable, Header: View, Cells: View>: View {
    @Environment(AppModel.self) private var model
    var items: [Item]
    @Binding var selection: Item.ID?
    /// How wide it would like to be; in less room its columns become narrower.
    var width: CGFloat = 560
    var open: ((Item) -> Void)? = nil
    var section: (first: Item.ID, title: String, count: Int)? = nil
    @ViewBuilder var header: Header
    @ViewBuilder var cells: (Item) -> Cells

    var body: some View {
        GeometryReader { box in
            VStack(alignment: .leading, spacing: 0) {
                header
                if !items.isEmpty {
                    List(selection: Binding(get: { selection }, set: { now in if now != nil, !model.details { model.details = true }; selection = now })) {
                        let cutAt = section.flatMap { section in items.firstIndex { $0.id == section.first } } ?? items.endIndex
                        ForEach(items[..<cutAt]) { row($0) }
                        if let section, cutAt < items.endIndex {
                            Section { ForEach(items[cutAt...]) { row($0) } } header: { Text("\(section.title)  \(Text("\(section.count)").foregroundStyle(Ink.text3))").font(.heading).foregroundStyle(Ink.text).padding(.leading, Metrics.edge - 20).padding(.vertical, 6) }
                        }
                    }
                    .listStyle(.inset).scrollContentBackground(.hidden).environment(\.defaultMinListRowHeight, Metrics.row)
                    .contextMenu(forSelectionType: Item.ID.self) { _ in } primaryAction: { ids in if let item = items.first(where: { ids.contains($0.id) }) { open?(item) } }
                    .onKeyPress(.escape) { guard selection != nil else { return .ignored }; selection = nil; return .handled }
                } else { Spacer(minLength: 0) }
            }
            .environment(\.columnScale, min(1, max(0.5, box.size.width / (width * Metrics.zoom))))
        }
    }

    private func row(_ item: Item) -> some View {
        HStack(spacing: 0) { cells(item) }.font(.reading).lineLimit(1).frame(maxWidth: .infinity, minHeight: Metrics.row - 8, alignment: .leading).contentShape(Rectangle())
            .listRowInsets(EdgeInsets(top: 0, leading: Metrics.edge - 10, bottom: 0, trailing: Metrics.edge - 10)).tag(item.id)
    }
}
