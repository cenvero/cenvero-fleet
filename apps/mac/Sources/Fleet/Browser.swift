// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import AppKit
import FleetKit
import SwiftUI
import UniformTypeIdentifiers

/// How a folder is shown.
enum FolderView: String, CaseIterable {
    case icons, list, columns
    var symbol: String { switch self { case .icons: "square.grid.2x2"; case .list: "list.bullet"; case .columns: "rectangle.split.3x1" } }
    var words: String { switch self { case .icons: "as Icons"; case .list: "as List"; case .columns: "as Columns" } }
}

/// One folder of a server, or of this Mac.
@Observable
final class Browser {
    let server: String
    private(set) var path = ""
    private(set) var entries: [FileEntry] = []
    private(set) var loading = false
    private(set) var problem: String?
    var selection: Set<String> = []
    /// The folder to begin with, when something else has led here.
    var wanted: String?
    /// The name that is being typed over.
    var renaming: String?
    var search = ""
    var order = [KeyPathComparator(\FileEntry.name, comparator: .localizedStandard)]
    private(set) var hidden = false
    private(set) var windows = false
    /// The folders above this one, for the view in columns.
    private(set) var above: [String: [FileEntry]] = [:]
    private var back: [String] = []
    private var ahead: [String] = []
    /// Counts what was asked for, so that a late answer to an earlier question is not shown.
    private var asked = 0

    init(server: String) { self.server = server }

    /// What it is called: the folder, or the place at its top.
    var title: String { parts.last?.name ?? (server.isEmpty ? "This Mac" : server) }
    var parts: [(name: String, path: String)] {
        let separator: Character = windows ? "\\" : "/"
        var sofar = ""
        return path.split(separator: separator).map { part in
            sofar += (windows && sofar.isEmpty ? "" : String(separator)) + part
            return (String(part), windows && !sofar.contains(separator) ? sofar + "\\" : sofar)
        }
    }
    var top: String { windows ? parts.first?.path ?? "C:\\" : "/" }
    var chosen: [FileEntry] { shown.filter { selection.contains($0.name) } }
    /// In the order somebody wants; folders come first, as in most file managers.
    var shown: [FileEntry] {
        let fitting = search.isEmpty ? entries : entries.filter { $0.name.localizedCaseInsensitiveContains(search) }
        let sorted = fitting.sorted(using: order)
        return sorted.filter(\.isFolder) + sorted.filter { !$0.isFolder }
    }

    /// Opens the folder to begin with. The page and whoever leads to it both ask for
    /// it: the second one waits for the first, or it would open another folder.
    func start(_ client: FleetClient?) async {
        while let beginning { await beginning.value }
        guard path.isEmpty || wanted != nil else { return }
        // It takes its mark away itself: who waits for it would otherwise see it for ever.
        let work = Task { await begin(client); beginning = nil }
        beginning = work
        await work.value
    }
    private var beginning: Task<Void, Never>?
    private func begin(_ client: FleetClient?) async {
        let target = wanted
        wanted = nil
        guard path.isEmpty || target != nil else { return }
        if path.isEmpty {
            guard let client else { await load(target ?? DemoFiles.shared.start(server), nil); return }
            let places = try? await client.places(), place = server.isEmpty ? places?.local : places?.servers.first { $0.name == server }
            windows = place?.pathStyle == "windows"
            await load(target ?? place?.initialRoot ?? "/", client)
        } else if let target { await load(target, client) }
    }

    /// Reports whether the folder is shown now.
    @discardableResult
    func load(_ target: String, _ client: FleetClient?, remember: Bool = true) async -> Bool {
        asked += 1
        let mine = asked
        loading = true
        defer { if mine == asked { loading = false } }
        do {
            let now: (path: String, entries: [FileEntry])
            if let client { let folder = try await client.folder(server, target, hidden: hidden); now = (folder.path, folder.entries.map { FileEntry($0) }) } else { now = (target, try DemoFiles.shared.list(server, target)) }
            guard mine == asked else { return false }
            if now.path != path {
                if remember, !path.isEmpty { back.append(path); ahead = [] }
                (selection, search, renaming) = ([], "", nil)
            } else { selection.formIntersection(now.entries.map(\.name)) }
            (path, entries, problem) = (now.path, now.entries, nil)
            above[now.path] = now.entries
            return true
        } catch is CancellationError {
        } catch { if mine == asked { problem = error.localizedDescription } }
        return false
    }
    func again(_ client: FleetClient?) async { await load(path, client) }
    func show(hidden now: Bool, _ client: FleetClient?) async { hidden = now; above = [:]; await again(client) }

    /// What is in a folder above, for its column.
    func look(_ folder: String, _ client: FleetClient?) async {
        guard above[folder] == nil else { return }
        if let client { above[folder] = (try? await client.folder(server, folder, hidden: hidden))?.entries.map { FileEntry($0) } ?? [] } else { above[folder] = (try? DemoFiles.shared.list(server, folder)) ?? [] }
    }

    var canGoBack: Bool { !back.isEmpty }
    var canGoForward: Bool { !ahead.isEmpty }
    func goBack(_ client: FleetClient?) async {
        guard let last = back.last else { return }
        let here = path
        if await load(last, client, remember: false), back.last == last { back.removeLast(); ahead.append(here) }
    }
    func goForward(_ client: FleetClient?) async {
        guard let next = ahead.last else { return }
        let here = path
        if await load(next, client, remember: false), ahead.last == next { ahead.removeLast(); back.append(here) }
    }
    func goUp(_ client: FleetClient?) async {
        guard let parent = FileNames.parent(path, windows: windows) else { return }
        let from = title
        if await load(parent, client) { selection = [from] }
    }

    /// The full path of a new name in this folder.
    func child(_ name: String) -> String { Self.child(name, in: path, windows: windows) }
    static func child(_ name: String, in folder: String, windows: Bool) -> String {
        let separator = windows ? "\\" : "/"
        return folder.hasSuffix(separator) ? folder + name : folder + separator + name
    }
}

/// The icons of the system, each asked for once. The program of the system that has
/// them can be slow or stuck, so nobody waits for it: until an icon is there, a
/// plain symbol stands for it.
@Observable
final class IconStore {
    static let shared = IconStore()
    private var known: [UTType: NSImage] = [:]
    @ObservationIgnored private var asked: Set<UTType> = []
    /// One after the other: if there is never an answer, one thread is lost and not all.
    @ObservationIgnored private let queue = DispatchQueue(label: "icons", qos: .userInitiated)
    private static let folder = plain("folder.fill"), file = plain("doc")
    private static func plain(_ name: String) -> NSImage { NSImage(systemSymbolName: name, accessibilityDescription: nil) ?? NSImage() }

    private struct Drawn: @unchecked Sendable { let image: NSImage }
    /// What the system hands out is only the promise of a picture: it is drawn when it
    /// is shown, and whoever shows it waits. So it is drawn here, in the sizes of the app.
    nonisolated private static func draw(_ icon: NSImage) -> Drawn {
        let side = 128.0, image = NSImage(size: NSSize(width: side, height: side))
        for points in [16.0, 18, 32, 64, 128] {
            let pixels = Int(points * 2)
            guard let bitmap = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: pixels, pixelsHigh: pixels, bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0) else { continue }
            bitmap.size = NSSize(width: points, height: points)
            NSGraphicsContext.saveGraphicsState()
            NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: bitmap)
            icon.draw(in: NSRect(x: 0, y: 0, width: points, height: points))
            NSGraphicsContext.restoreGraphicsState()
            image.addRepresentation(bitmap)
        }
        return Drawn(image: image)
    }

    func has(_ type: UTType) -> Bool { known[type] != nil }
    func icon(_ type: UTType) -> NSImage {
        if let icon = known[type] { return icon }
        if asked.insert(type).inserted {
            queue.async {
                let icon = Self.draw(NSWorkspace.shared.icon(for: type))
                DispatchQueue.main.async { IconStore.shared.known[type] = icon.image }
            }
        }
        return type == .folder ? Self.folder : Self.file
    }
}

enum FileIcons {
    static var folder: NSImage { IconStore.shared.icon(.folder) }
    static func icon(_ entry: FileEntry) -> NSImage { entry.isFolder ? folder : IconStore.shared.icon(FileNames.type(of: entry.name)) }
    /// The usual ones, before somebody opens a folder.
    static func prepare() { for type in [UTType.folder, .data, .plainText] { _ = IconStore.shared.icon(type) } }
    /// As the system says it in its own lists: "Today at 14:41".
    static func words(_ date: Date?) -> String { date.map { formatter.string(from: $0) } ?? "--" }
    private static let formatter: DateFormatter = {
        let formatter = DateFormatter()
        (formatter.dateStyle, formatter.timeStyle, formatter.doesRelativeDateFormatting) = (.medium, .short, true)
        return formatter
    }()
}

/// Made-up files for the demo, in which everything really works.
final class DemoFiles {
    static let shared = DemoFiles()
    private var folders: [String: [String: [FileEntry]]] = [:]

    func start(_ server: String) -> String { server.isEmpty ? "/Users/you" : server.hasPrefix("db") ? "/var/log/postgresql" : server.hasPrefix("web") ? "/srv/shop" : "/home/deploy" }

    private func tree(_ server: String) -> [String: [FileEntry]] {
        if let known = folders[server] { return known }
        var all: [String: [FileEntry]] = [:]
        func put(_ folder: String, _ files: [(String, Int64, Double)], _ subs: [String] = []) {
            all[folder] = subs.map { FileEntry(name: $0, isFolder: true, size: 0, modified: Demo.now.addingTimeInterval(-Double(abs($0.hashValue % 40)) * 86_000), mode: 0o755, path: (folder == "/" ? "" : folder) + "/" + $0) }
                + files.map { FileEntry(name: $0.0, size: $0.1, modified: Demo.now.addingTimeInterval(-$0.2 * 3600), mode: 0o644, path: (folder == "/" ? "" : folder) + "/" + $0.0) }
            for sub in subs where all[(folder == "/" ? "" : folder) + "/" + sub] == nil { all[(folder == "/" ? "" : folder) + "/" + sub] = [] }
        }
        if server.isEmpty {
            put("/", [], ["Applications", "Library", "Users"]); put("/Users", [], ["you"])
            put("/Users/you", [], ["Desktop", "Documents", "Downloads", "Pictures", "site"])
            put("/Users/you/Desktop", [("Notes.txt", 2_140, 3), ("Screenshot.png", 1_840_000, 26)]); put("/Users/you/Documents", [("Contract.pdf", 412_000, 300), ("Costs.xlsx", 88_000, 90), ("Plan.docx", 61_000, 48)], ["Invoices"])
            put("/Users/you/Documents/Invoices", [("2026-11.pdf", 120_000, 700), ("2026-12.pdf", 118_000, 20)]); put("/Users/you/Downloads", [("debian-13.iso", 660_000_000, 400), ("photos.zip", 48_200_000, 70)])
            put("/Users/you/Pictures", [("Harbour.jpg", 3_400_000, 1200), ("Team.jpg", 2_900_000, 800)])
            put("/Users/you/site", [("index.html", 8_400, 2), ("site.css", 9_100, 2), ("site.js", 4_200, 5)], ["img"]); put("/Users/you/site/img", [("logo.svg", 1_800, 100), ("shop.png", 220_000, 100)])
        } else {
            put("/", [], ["etc", "home", "opt", "srv", "tmp", "usr", "var"]); put("/home", [], ["deploy"]); put("/home/deploy", [("notes.md", 1_200, 30), ("deploy.sh", 2_400, 200)], ["backups"])
            put("/home/deploy/backups", [("shop-2026-12-25.tar.gz", 184_000_000, 60), ("shop-2026-12-26.tar.gz", 185_000_000, 36)])
            put("/etc", [("fstab", 640, 4000), ("hostname", 7, 4000), ("hosts", 220, 4000)], ["nginx", "ssh", "systemd"]); put("/etc/nginx", [("mime.types", 5_300, 4000), ("nginx.conf", 1_500, 340)], ["conf.d"])
            put("/etc/nginx/conf.d", [("shop.conf", 1_180, 5)]); put("/etc/ssh", [("ssh_config", 1_600, 4000), ("sshd_config", 3_200, 2000)])
            put("/srv", [], ["shop"]); put("/srv/shop", [("README.md", 3_100, 500), ("app.js", 48_000, 9), ("config.yaml", 1_900, 9), ("index.html", 12_400, 9), ("package.json", 1_300, 9), ("start.sh", 420, 500)], ["css", "img", "uploads"])
            put("/srv/shop/css", [("shop.css", 21_000, 9), ("print.css", 1_800, 900)]); put("/srv/shop/img", [("banner.jpg", 640_000, 300), ("icon.svg", 1_400, 900), ("logo.png", 38_000, 900)]); put("/srv/shop/uploads", [("catalog.pdf", 4_200_000, 40), ("prices.csv", 96_000, 16)])
            put("/var", [], ["lib", "log", "www"]); put("/var/log", [("auth.log", 420_000, 1), ("syslog", 2_900_000, 0.2)], ["nginx", "postgresql"]); put("/var/log/nginx", [("access.log", 88_000_000, 0.1), ("error.log", 64_000, 2)])
            all["/var/log/postgresql"] = Demo.logFiles.map { FileEntry(name: $0.name, size: $0.size, modified: $0.modified, mode: 0o640, path: "/var/log/postgresql/" + $0.name) }
        }
        folders[server] = all
        return all
    }

    func list(_ server: String, _ path: String) throws -> [FileEntry] {
        guard let found = tree(server)[path] else { throw FleetError(code: "not-found", message: "There is no folder \(path)") }
        return found
    }
    private func change(_ server: String, _ folder: String, _ work: (inout [FileEntry]) -> Void) { var all = tree(server); work(&all[folder, default: []]); folders[server] = all }
    private func under(_ server: String, _ path: String) -> [String: [FileEntry]] { tree(server).filter { $0.key == path || $0.key.hasPrefix(path + "/") } }

    func add(_ name: String, folder: Bool, in path: String, _ server: String) {
        change(server, path) { $0.append(FileEntry(name: name, isFolder: folder, size: 0, modified: Demo.now, mode: folder ? 0o755 : 0o644, path: Browser.child(name, in: path, windows: false))) }
        if folder { folders[server]?[Browser.child(name, in: path, windows: false)] = [] }
    }
    func remove(_ entry: FileEntry, in path: String, _ server: String) {
        change(server, path) { $0.removeAll { $0.name == entry.name } }
        for key in under(server, entry.path).keys { folders[server]?[key] = nil }
    }
    func copy(_ entry: FileEntry, from server: String, to other: String, folder: String, as name: String) {
        let path = Browser.child(name, in: folder, windows: false), below = under(server, entry.path)
        change(other, folder) { $0.removeAll { $0.name == name }; $0.append(FileEntry(name: name, isFolder: entry.isFolder, isLink: entry.isLink, size: entry.size, modified: entry.modified, mode: entry.mode, path: path)) }
        for (key, files) in below {
            let new = path + key.dropFirst(entry.path.count)
            folders[other]?[new] = files.map { FileEntry(name: $0.name, isFolder: $0.isFolder, isLink: $0.isLink, size: $0.size, modified: $0.modified, mode: $0.mode, path: new + "/" + $0.name) }
        }
    }
    func set(mode: Int, of entry: FileEntry, in path: String, _ server: String) { change(server, path) { files in if let i = files.firstIndex(where: { $0.name == entry.name }) { files[i].mode = mode } } }
    func find(_ path: String, _ server: String) -> FileEntry? { tree(server).values.lazy.flatMap(\.self).first { $0.path == path } }
}
