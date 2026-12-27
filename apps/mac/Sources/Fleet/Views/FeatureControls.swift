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
        guard let group = server(name)?.group, !group.isEmpty else { return name }
        return "\(name) · \(group)"
    }
    func targets(_ names: [String]) -> String {
        // By group: "web-01, web-02 (Production), stage-01 (Staging)".
        let shown = names.prefix(12), groups = shown.reduce(into: [String]()) { let group = server($1)?.group ?? ""; if !$0.contains(group) { $0.append(group) } }
        return groups.map { group in
            shown.filter { (server($0)?.group ?? "") == group }.joined(separator: ", ") + (group.isEmpty ? "" : " (\(group))")
        }.joined(separator: ", ") + (names.count > 12 ? " and \(names.count - 12) more" : "")
    }
}

extension View {
    func column(_ width: CGFloat = 0, end: Bool = false) -> some View {
        let alignment: Alignment = end ? .trailing : .leading
        return frame(width: width > 0 ? width * Metrics.zoom : nil, alignment: alignment)
            .frame(maxWidth: width == 0 ? .infinity : nil, alignment: alignment)
    }

    func codeField(_ label: String, height: CGFloat = 140) -> some View {
        font(.code()).scrollContentBackground(.hidden).autocorrectionDisabled()
            .padding(6).frame(height: height * Metrics.zoom).background(Ink.hover, in: RoundedRectangle(cornerRadius: Metrics.radius))
            .overlay { RoundedRectangle(cornerRadius: Metrics.radius).strokeBorder(Ink.edge) }.accessibilityLabel(label)
    }
}

/// Split hides its inspector at the minimum window width. Keep actions below the list then.
struct WorkSplit<List: View, Details: View>: View {
    @Environment(AppModel.self) private var model
    var tabs = true
    /// See Split.
    var beside = true
    var close: (() -> Void)?
    @ViewBuilder var list: List
    @ViewBuilder var details: Details

    var body: some View {
        GeometryReader { box in
            Split(beside: beside, close: close) {
                VStack(spacing: 0) {
                    list.frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                    if box.size.width < 780 && model.details && beside {
                        Ink.line.frame(height: 1)
                        ScrollView {
                            VStack(alignment: .leading, spacing: 0) { details }.padding(18).frame(maxWidth: .infinity, alignment: .leading)
                        }.frame(height: box.size.height * 0.43)
                    }
                }
            } details: { details }
        }
        .font(.reading).monospacedDigit().tint(Ink.text2)
    }
}

struct Columns<Content: View>: View {
    @ViewBuilder var content: Content
    var body: some View {
        HStack(spacing: 0) { content }
            .font(.label).foregroundStyle(Ink.text3).lineLimit(1).padding(.horizontal, Metrics.edge)
            .frame(height: 28 * Metrics.zoom).overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
    }
}

struct Rows<Item: Identifiable, Header: View, Cells: View>: View {
    @Environment(AppModel.self) private var model
    var items: [Item]
    @Binding var selection: Item.ID?
    var width: CGFloat = 560
    var open: ((Item) -> Void)? = nil
    var section: (first: Item.ID, title: String, count: Int)? = nil
    @ViewBuilder var header: Header
    @ViewBuilder var cells: (Item) -> Cells
    @FocusState private var focused: Bool
    @Namespace private var glide

    var body: some View {
        GeometryReader { box in
            ScrollViewReader { reader in
                ScrollView(box.size.width < width * Metrics.zoom ? [.vertical, .horizontal] : .vertical) {
                    LazyVStack(alignment: .leading, spacing: 0) {
                        header
                        ForEach(items) { item in row(item) }
                    }
                    .frame(width: max(box.size.width, width * Metrics.zoom), alignment: .topLeading).frame(minHeight: box.size.height, alignment: .topLeading)
                }
                .moves(.pick, selection).focusable().focused($focused).focusEffectDisabled()
                .onMoveCommand { direction in
                    guard !items.isEmpty, direction == .up || direction == .down else { return }
                    let index = items.firstIndex { $0.id == selection }
                    let next = index.map { $0 + (direction == .up ? -1 : 1) } ?? 0
                    let item = items[min(items.count - 1, max(0, next))]
                    pick(item)
                    reader.scrollTo(item.id)
                }
                .onKeyPress(.return) {
                    guard let item = items.first(where: { $0.id == selection }) ?? items.first else { return .ignored }
                    pick(item); open?(item)
                    return .handled
                }
                .onKeyPress(.escape) {
                    guard selection != nil else { return .ignored }
                    selection = nil
                    return .handled
                }
            }
        }
    }

    @ViewBuilder private func row(_ item: Item) -> some View {
        if let section, section.first == item.id {
            Head(section.title, more: String(section.count), height: Metrics.tall)
            Ink.line.frame(height: 1)
        }
        Line(picked: selection == item.id, glide: glide) { cells(item) }
            .onTapGesture(count: 2) { pick(item); open?(item) }
            .simultaneousGesture(TapGesture().onEnded { pick(item) })
            .accessibilityElement(children: .combine)
            .accessibilityAddTraits(selection == item.id ? .isSelected : [])
            .accessibilityAction { pick(item); open?(item) }
            .id(item.id)
    }

    private func pick(_ item: Item) {
        if !model.details { model.details = true }
        selection = item.id
        focused = true
    }
}
