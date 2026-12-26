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
        if isLeft { left = Browser(server: server) } else { right = Browser(server: server) }
    }
    func closeRight() { right = nil }
    func swap() { if right != nil { (left, right) = (right, left) } }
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

    var body: some View {
        let files = model.files
        HStack(spacing: 0) {
            if let left = files.left { pane(left, beside: files.right, isLeft: true) }
            Ink.line.frame(width: 1)
            if let right = files.right { pane(right, beside: files.left, isLeft: false) } else { second }
        }
        .onAppear { if files.left == nil { files.begin(model.servers.first { $0.health != .offline }?.name ?? "") } }
    }

    /// The other half, until something is opened there.
    private var second: some View {
        VStack(alignment: .leading, spacing: 0) {
            Head("Open beside it", height: 48)
            Ink.line.frame(height: 1)
            ScrollView {
                LazyVStack(spacing: 0) {
                    place("", "This Mac", "Your own files")
                    ForEach(model.servers.filter { $0.health != .offline && $0.name != model.files.left?.server }) { place($0.name, $0.name, $0.group) }
                }
            }
        }
        .frame(maxWidth: .infinity)
    }

    private func place(_ server: String, _ name: String, _ about: String) -> some View {
        Button { model.files.put(server, left: false) } label: { Line { Text(name).fontWeight(.medium).frame(width: 150 * Metrics.zoom, alignment: .leading); Text(about).foregroundStyle(Ink.text2); Spacer() } }.buttonStyle(.plain)
    }

    private func pane(_ browser: Browser, beside other: Browser?, isLeft: Bool) -> some View {
        VStack(spacing: 0) {
            HStack(spacing: 8) {
                Menu {
                    Button("This Mac") { model.files.put("", left: isLeft) }
                    Divider()
                    ForEach(model.servers.filter { $0.health != .offline }) { server in Button(server.name) { model.files.put(server.name, left: isLeft) } }
                } label: {
                    HStack(spacing: 7) {
                        Text(browser.server.isEmpty ? "This Mac" : browser.server).font(.heading)
                        Text(model.server(browser.server)?.group ?? "").font(.reading).foregroundStyle(Ink.text3)
                        Image(systemName: "chevron.down").font(.sized(9, .bold)).foregroundStyle(Ink.text3)
                    }
                    .contentShape(Rectangle())
                }
                .menuStyle(.button).buttonStyle(.plain).menuIndicator(.hidden).fixedSize().accessibilityLabel("Choose another place")
                Spacer()
                if !isLeft { Button { model.files.closeRight() } label: { Image(systemName: "xmark").font(.sized(10, .bold)).foregroundStyle(Ink.text3).frame(width: 26, height: 26).contentShape(Rectangle()) }.buttonStyle(.plain).help("Close this side").accessibilityLabel("Close this side") }
            }
            .padding(.leading, 16).padding(.trailing, 10).frame(height: 42 * Metrics.zoom)
            FilesPanel(browser: browser, other: other).id(ObjectIdentifier(browser))
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}
