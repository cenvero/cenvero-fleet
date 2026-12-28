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
    /// The side one works in, which the tools above belong to.
    var isRight = false
    var active: Browser? { isRight ? right ?? left : left }
    /// How folders are shown.
    var view = FolderView(rawValue: UserDefaults.standard.string(forKey: "folderView") ?? "") ?? .list { didSet { UserDefaults.standard.set(view.rawValue, forKey: "folderView") } }
    /// What was copied or cut, and the state of the clipboard then.
    var clipboard: (things: [Carried], cut: Bool, stamp: Int)?
    /// Things that wait for an answer, because their names are taken.
    var clash: Errand?
    /// The folders that are kept the same are shown instead.
    var same = false
    var comparing: Pair?
    var beginning: Pair?

    /// Two folders that something is done with together.
    struct Pair: Identifiable {
        var a, b: Place
        var id: String { a.id + b.id }
        /// For a form in which nothing is filled in yet.
        static var empty: Pair { Pair(a: Place(server: "", path: ""), b: Place(server: "", path: "")) }
    }

    /// What is open on both sides.
    var pair: Pair? {
        guard let left, let right, left.path != right.path || left.server != right.server else { return nil }
        return Pair(a: Place(server: left.server, path: left.path), b: Place(server: right.server, path: right.path))
    }

    /// Opens a server on the left, beside whatever is on the right.
    func begin(_ server: String, _ path: String? = nil) {
        if left?.server != server { left = Browser(server: server) }
        if let path { left?.wanted = path }
    }
    func put(_ server: String, left isLeft: Bool) {
        if isLeft { left = Browser(server: server) } else { right = Browser(server: server) }
    }
    func closeRight() { right = nil; isRight = false }
    /// Two folders side by side: another server, or this Mac, beside what is open.
    func two(_ on: Bool, _ model: AppModel) {
        guard on else { return closeRight() }
        let here = left?.server ?? ""
        if !here.isEmpty, let other = model.partner(of: here) { return put(other, left: false) }
put(here.isEmpty ? model.servers.first { $0.health != .offline }?.name ?? "" : "", left: false)
    }
    /// Shows another place in the side one works in.
    func go(_ server: String, _ path: String? = nil) {
        same = false
        if active?.server != server { put(server, left: !isRight || right == nil) }
        active?.wanted = path
    }
    func swap() { if right != nil { (left, right) = (right, left) } }
}

/// Something that is dragged from one server to another.
nonisolated struct Carried: Codable, Sendable, Hashable {
    var server, path, name: String
    var folder: Bool
    private static let mark = "fleet-file "

    static func text(_ things: [Carried]) -> String { mark + (String(data: (try? JSONEncoder().encode(things)) ?? Data(), encoding: .utf8) ?? "") }
    static func read(_ text: String) throws -> [Carried] {
        guard text.hasPrefix(mark) else { throw CocoaError(.coderInvalidValue) }
        return try JSONDecoder().decode([Carried].self, from: Data(text.dropFirst(mark.count).utf8))
    }
    /// A file of this Mac.
    init(_ url: URL) { self.init(server: "", path: url.path(percentEncoded: false).replacing(/(.)\/$/) { String($0.1) }, name: url.lastPathComponent, folder: (try? url.resourceValues(forKeys: [.isDirectoryKey]).isDirectory) ?? false) }
    init(server: String, path: String, name: String, folder: Bool) { (self.server, self.path, self.name, self.folder) = (server, path, name, folder) }
}

/// What can be dropped on a folder: files of this Mac, or of another server.
nonisolated enum Dropped: Transferable {
    case file(URL), carried([Carried])
    static var transferRepresentation: some TransferRepresentation {
        // What comes from here is known by its place; from elsewhere it is a file.
        ProxyRepresentation(importing: { (text: String) in Dropped.carried(try Carried.read(text)) })
        ProxyRepresentation(importing: { (url: URL) in Dropped.file(url) })
    }
    var things: [Carried] { switch self { case .file(let url): [Carried(url)]; case .carried(let things): things } }
}

/// Files as in the file manager of the system: places at the side, a folder, and
/// a second one beside it when somebody wants it.
struct FilesPage: View {
    @Environment(AppModel.self) private var model
    @Environment(\.pageWidth) private var width
    private var small: Bool { width < 700 }
    private var narrow: Bool { width < 560 }

    var body: some View {
        @Bindable var files = model.files
        HStack(spacing: 0) {
            // Two folders need the room, and each has the places in its head.
            if files.right == nil || files.same, !small { Places().frame(width: 200 * Metrics.zoom); Ink.line.frame(width: 1) }
            if files.same, model.features.has("syncs") {
                VStack(spacing: 0) {
                    Intro(text: "Folders that Fleet keeps the same here and there, as long as the controller runs") { Button("Keep a folder the same") { files.beginning = FilesModel.Pair.empty }.buttonStyle(.normal) }
                    SyncList { files.beginning = FilesModel.Pair.empty }
                }
            } else {
                let layout = narrow ? AnyLayout(VStackLayout(spacing: 0)) : AnyLayout(HStackLayout(spacing: 0))
                layout {
                    if let left = files.left { side(left, false) }
                    if let right = files.right { if narrow { Ink.line.frame(height: 1) } else { Ink.line.frame(width: 1) }; side(right, true) }
                }
            }
        }
        .sheet(item: $files.comparing) { FolderCompare(a: $0.a, b: $0.b).environment(model) }
        .sheet(item: $files.beginning) { pair in
            let mac = pair.a.server.isEmpty ? pair.a : pair.b, other = pair.a.server.isEmpty ? pair.b : pair.a
            NewSync(local: mac.path, server: other.server, remote: other.path, fromMac: pair.a.server.isEmpty).environment(model)
        }
        .searchable(text: Binding(get: { files.active?.search ?? "" }, set: { files.active?.search = $0 }), placement: .toolbar, prompt: "Search")
        .onAppear { if files.left == nil { files.begin(model.servers.first { $0.health != .offline }?.name ?? "") } }
    }

    private func change(_ right: Bool, _ server: String) { model.files.put(server, left: !right); model.files.isRight = right }
    private func side(_ browser: Browser, _ right: Bool) -> some View {
        VStack(spacing: 0) {
            if model.files.right != nil || small {
                HStack(spacing: 7) {
                    Menu {
                        Button("This Mac") { change(right, "") }
                        Divider()
                        ForEach(model.servers.filter { $0.health != .offline }) { server in Button(server.name) { change(right, server.name) } }
                    } label: { Label(browser.server.isEmpty ? "This Mac" : browser.server, systemImage: browser.server.isEmpty ? "laptopcomputer" : "server.rack").font(.sized(14, .semibold)) }.menuStyle(.button).buttonStyle(.plain).fixedSize().help("Show another place on this side")
                    Image(systemName: "chevron.right").font(.sized(9, .semibold)).foregroundStyle(.tertiary)
                    Text(browser.title).foregroundStyle(.secondary)
                    Spacer()
                    if right { Button { model.files.closeRight() } label: { Image(systemName: "xmark").font(.sized(10, .bold)).frame(width: 24, height: 24).contentShape(Rectangle()) }.buttonStyle(.plain).foregroundStyle(.secondary).help("Close this side") }
                }
                .font(.sized(13)).lineLimit(1).padding(.horizontal, 14).frame(height: 40 * Metrics.zoom).background(model.files.right != nil && model.files.isRight == right ? Ink.picked : Ink.hover)
            }
            FilePane(browser: browser).id(ObjectIdentifier(browser))
        }
        .fitted()
        .simultaneousGesture(TapGesture().onEnded { model.files.isRight = right })
    }
}

/// Where one can look: folders of this Mac, and the servers.
private struct Places: View {
    @Environment(AppModel.self) private var model
    @State private var home: String?

    var body: some View {
        let files = model.files, here = files.active
        ScrollView {
            VStack(alignment: .leading, spacing: 1) {
                title("This Mac")
                ForEach([("Home", "house", ""), ("Desktop", "menubar.dock.rectangle", "/Desktop"), ("Documents", "doc", "/Documents"), ("Downloads", "arrow.down.circle", "/Downloads")], id: \.0) { place in
                    let path = home.map { $0 + place.2 }
                    PlaceRow(symbol: place.1, title: place.0, picked: !files.same && here?.server == "" && here?.path == path) { go("", path) } drop: { things in if let path { open("", path) { model.bring(things, to: $0) } } }
                }
                title("Servers")
                ForEach(model.servers) { server in
                    PlaceRow(symbol: "server.rack", title: server.name, picked: !files.same && here?.server == server.name) { go(server.name) }.disabled(server.health == .offline).opacity(server.health == .offline ? 0.45 : 1).help(server.health == .offline ? "It does not answer" : server.system)
                }
                if model.features.has("syncs") {
                    title("Together")
                    PlaceRow(symbol: "arrow.triangle.2.circlepath", title: "Kept the same", count: model.features.syncs.count, picked: files.same) { files.same = true }
                }
            }
            .padding(.horizontal, 10).padding(.bottom, 12)
        }
        .background(Ink.hover)
        .task { home = model.client == nil ? "/Users/you" : try? await model.client?.places().local.initialRoot }
    }

    private func title(_ text: String) -> some View { Text(text).font(.sized(11, .semibold)).foregroundStyle(.secondary).padding(.horizontal, 8).padding(.top, 14).padding(.bottom, 4).accessibilityAddTraits(.isHeader) }
    private func go(_ server: String, _ path: String? = nil) {
        model.files.go(server, path)
        if let browser = model.files.active { Task { await browser.start(model.client) } }
    }
    private func open(_ server: String, _ path: String, _ then: @escaping (Browser) -> Void) {
        go(server, path)
        if let browser = model.files.active { Task { await browser.load(path, model.client); then(browser) } }
    }

    private struct PlaceRow: View {
        var symbol, title: String
        var count = 0
        var picked: Bool
        var go: () -> Void
        var drop: (([Carried]) -> Void)?
        @State private var over = false
        @State private var dropping = false
        var body: some View {
            Button(action: go) {
                HStack(spacing: 8) {
                    Image(systemName: symbol).font(.sized(13)).foregroundStyle(picked ? Ink.text : Ink.text2).frame(width: 20)
                    Text(title)
                    Spacer(minLength: 0)
                    if count > 0 { Text("\(count)").foregroundStyle(.secondary).monospacedDigit() }
                }
                .font(.sized(13)).lineLimit(1).padding(.horizontal, 8).frame(height: 28 * Metrics.zoom)
                .background(dropping ? Color.accentColor.opacity(0.35) : picked ? Ink.picked : over ? Ink.hover : .clear, in: RoundedRectangle(cornerRadius: 7, style: .continuous)).contentShape(Rectangle())
            }
            .buttonStyle(.plain).onHover { over = $0 }
            .dropDestination(for: Dropped.self) { items, _ in guard let drop else { return false }; drop(items.flatMap(\.things)); return true } isTargeted: { dropping = $0 && drop != nil }
        }
    }
}
