// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import CoreTransferable
import FleetKit
import SwiftUI

/// The two places that are open in Files. The second one is optional.
@Observable
final class FilesModel {
    private(set) var left: Browser?
    private(set) var right: Browser?

    /// Opens a server on the left, beside whatever is on the right.
    func begin(_ server: String, _ path: String? = nil) {
        if left?.server != server { left = Browser(server: server) }
        if let path { left?.wanted = path }
    }
    func put(_ server: String, left isLeft: Bool) {
        withAnimation(.smooth(duration: 0.22)) { if isLeft { left = Browser(server: server) } else { right = Browser(server: server) } }
    }
    func closeRight() { withAnimation(.smooth(duration: 0.22)) { right = nil } }
    func swap() { withAnimation(.smooth(duration: 0.22)) { (left, right) = (right ?? left, right == nil ? nil : left) } }
}

/// Something that is dragged from one server to another.
nonisolated struct Carried: Codable, Sendable, Hashable {
    var server, path, name: String
    var folder: Bool
    private static let mark = "fleet-file "

    var text: String { Self.mark + (String(data: (try? JSONEncoder().encode(self)) ?? Data(), encoding: .utf8) ?? "") }
    init(server: String, path: String, name: String, folder: Bool) { (self.server, self.path, self.name, self.folder) = (server, path, name, folder) }
    init(text: String) throws {
        guard text.hasPrefix(Self.mark) else { throw CocoaError(.coderInvalidValue) }
        self = try JSONDecoder().decode(Self.self, from: Data(text.dropFirst(Self.mark.count).utf8))
    }
}

/// What can be dropped on a folder: files of this Mac, or of another server.
nonisolated enum Dropped: Transferable {
    case file(URL), carried(Carried)
    static var transferRepresentation: some TransferRepresentation {
        ProxyRepresentation(importing: { (url: URL) in Dropped.file(url) })
        ProxyRepresentation(importing: { (text: String) in Dropped.carried(try Carried(text: text)) })
    }
}

/// Files of one or two servers side by side. What is dragged across goes
/// straight from one to the other.
struct FilesPage: View {
    @Environment(AppModel.self) private var model
    @State private var width: CGFloat = 1000

    var body: some View {
        let files = model.files
        VStack(alignment: .leading, spacing: 22) {
            PageHeader(title: "Files", subtitle: files.right == nil ? "Of any server, or of this Mac" : "Drag something across, and it goes straight there") {
                if files.right == nil { place("Second place", "rectangle.split.2x1") { files.put($0, left: false) } }
                else {
                    Button { files.swap() } label: { Label("Swap", systemImage: "arrow.left.arrow.right") }.buttonStyle(.pill(.soft, 36))
                    Button { files.closeRight() } label: { Label("Only one", systemImage: "rectangle") }.buttonStyle(.pill(.soft, 36))
                }
            }
            if let left = files.left {
                HStack(spacing: 18) {
                    pane(left, beside: files.right, isLeft: true)
                    if let right = files.right { pane(right, beside: left, isLeft: false).transition(.opacity.combined(with: .move(edge: .trailing))) }
                }
                if let moving = model.moving.first { TransferShelf(moving: moving).transition(.move(edge: .bottom).combined(with: .opacity)) }
            }
        }
        .foregroundStyle(Ink.text).padding(.horizontal, width < 900 ? Metrics.narrow : Metrics.page).padding(.top, Metrics.top).padding(.bottom, 24)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .onGeometryChange(for: CGFloat.self) { $0.size.width } action: { width = $0 }
        .animation(.snappy(duration: 0.25), value: model.moving.map(\.id))
        .onAppear { if files.left == nil { files.begin(model.servers.first { $0.health != .offline }?.name ?? "") } }
    }

    private func place(_ title: String, _ symbol: String, _ choose: @escaping (String) -> Void) -> some View {
        Menu { Places(choose: choose) } label: { Label(title, systemImage: symbol) }.menuStyle(.button).buttonStyle(.pill(.soft, 36)).menuIndicator(.hidden).fixedSize()
    }

    private func pane(_ browser: Browser, beside other: Browser?, isLeft: Bool) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Menu { Places { model.files.put($0, left: isLeft) } } label: {
                HStack(spacing: 13) {
                    if browser.server.isEmpty { Laptop().frame(width: 52, height: 36) } else { Machine(tone: model.tone(browser.server), width: 52) }
                    VStack(alignment: .leading, spacing: 2) {
                        HStack(spacing: 8) { Text(browser.server.isEmpty ? "This Mac" : browser.server).font(.heading).tracking(-0.4); Image(systemName: "chevron.down").font(.system(size: 10, weight: .bold)).foregroundStyle(Ink.text3) }
                        Text(browser.server.isEmpty ? "Your own files" : model.server(browser.server)?.group ?? "").font(.quiet).foregroundStyle(Ink.text2)
                    }
                    Spacer(minLength: 0)
                }
                .contentShape(Rectangle())
            }
            .menuStyle(.button).buttonStyle(.plain).menuIndicator(.hidden).padding(.bottom, 14).accessibilityLabel("Choose another place")
            FilesPanel(browser: browser, other: other).id(ObjectIdentifier(browser))
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity).panel(padding: 18, tint: browser.server.isEmpty ? Ink.blue : model.tone(browser.server).ink)
    }
}

/// The places one can look into, for menus.
private struct Places: View {
    @Environment(AppModel.self) private var model
    var choose: (String) -> Void
    var body: some View {
        Button("This Mac") { choose("") }
        Divider()
        ForEach(model.servers.filter { $0.health != .offline }) { server in Button(server.name) { choose(server.name) } }
    }
}

/// A copy that goes on: what, from where to where, and how far.
struct TransferShelf: View {
    @Environment(AppModel.self) private var model
    var moving: Moving

    var body: some View {
        HStack(spacing: 20) {
            FolderSign(size: 52)
            VStack(alignment: .leading, spacing: 9) {
                HStack { Text(moving.title).font(.system(size: 16, weight: .semibold)).lineLimit(1); Spacer(); if let size = moving.size { Text(size).font(.quiet).foregroundStyle(Ink.text2).monospacedDigit() } }
                Track(value: moving.progress)
                if !moving.way.isEmpty { Text(moving.way).font(.quiet).foregroundStyle(Ink.text2).lineLimit(1) }
            }
            Text(moving.progress.percent).font(.unit(21, .semibold)).frame(width: 62, alignment: .trailing).contentTransition(.numericText())
            Button { model.stop(moving) } label: { Image(systemName: "xmark").font(.system(size: 11, weight: .bold)) }.buttonStyle(.pill(.soft, 30)).accessibilityLabel("Stop copying")
        }
        .padding(.horizontal, 24).frame(maxWidth: 780).frame(height: 104).frame(maxWidth: .infinity)
        .background { RoundedRectangle(cornerRadius: 28, style: .continuous).fill(.clear).glassEffect(.regular, in: RoundedRectangle(cornerRadius: 28, style: .continuous)).frame(maxWidth: 780) }
    }
}
