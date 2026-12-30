// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import AppKit
import FleetKit
import SwiftUI
import UniformTypeIdentifiers

/// Things on their way into a folder.
struct Errand: Identifiable {
    enum Choice { case both, replace, skip }
    let id = UUID()
    var things: [Carried]
    var browser: Browser
    var folder: String
    var moving: Bool
    /// The names that are taken there.
    var taken: Set<String> = []
    var clashes: [String] = []
}

/// What is done to files: by the daemon, or in the demo to made-up ones.
extension AppModel {
    func work(in browser: Browser, _ done: String? = nil, demo: @escaping @MainActor (DemoFiles) -> Void, _ work: @escaping @MainActor (FleetClient) async throws -> Void) {
        attempt(done) { [self] in
            // The folder is read again also when something failed half way.
            if let client { do { try await work(client) } catch { await reread(browser); throw error } } else { demo(.shared) }
            await reread(browser)
        }
    }
    /// Both sides can show the same folder.
    private func reread(_ browser: Browser) async {
        var seen: Set<ObjectIdentifier> = []
        for one in [browser, files.left, files.right].compactMap(\.self) where seen.insert(ObjectIdentifier(one)).inserted && !one.path.isEmpty { await one.again(client) }
    }

    /// Puts things into a folder. When names are taken there it asks first.
    func bring(_ things: [Carried], to browser: Browser, into folder: String? = nil, moving: Bool = false) {
        let folder = folder ?? browser.path
        let things = things.filter { thing in
            let inside = thing.server == browser.server && (folder == thing.path || folder.hasPrefix(thing.path + (browser.windows ? "\\" : "/")))
            return !inside && !(moving && thing.server == browser.server && FileNames.parent(thing.path, windows: browser.windows) == folder)
        }
        guard !things.isEmpty else { return }
        attempt { [self] in
            // Before anything is asked or copied.
            for thing in things { _ = try FileNames.child(thing.name, in: folder, windows: browser.windows) }
            let there = folder == browser.path ? browser.entries : client == nil ? (try? DemoFiles.shared.list(browser.server, folder)) ?? [] : try await client!.folder(browser.server, folder, hidden: true).entries.map { FileEntry($0) }
            var errand = Errand(things: things, browser: browser, folder: folder, moving: moving, taken: Set(there.map(\.name)))
            // A copy beside the original always gets a name of its own.
            errand.clashes = things.filter { errand.taken.contains($0.name) && !($0.server == browser.server && FileNames.parent($0.path, windows: browser.windows) == folder) }.map(\.name)
            if errand.clashes.isEmpty { carry(errand, .both) } else { files.clash = errand }
        }
    }

    func carry(_ errand: Errand, _ choice: Errand.Choice) {
        let browser = errand.browser, place = browser.server.isEmpty ? "this Mac" : browser.server
        var taken = errand.taken, plan: [(thing: Carried, name: String, replaces: Bool)] = []
        for thing in errand.things {
            guard taken.contains(thing.name) else { plan.append((thing, thing.name, false)); taken.insert(thing.name); continue }
            switch choice {
            case .skip: continue
            case .replace: plan.append((thing, thing.name, true))
            case .both: let name = FileNames.free(thing.name, among: taken); taken.insert(name); plan.append((thing, name, false))
            }
        }
        guard !plan.isEmpty else { return }
        work(in: browser, "\(plan.count == 1 ? "“\(FileNames.shown(plan[0].name))”" : "\(plan.count) items") \(errand.moving ? "moved" : "copied") to \(place)", demo: { demo in
            for (thing, name, _) in plan {
                let entry = demo.find(thing.path, thing.server) ?? FileEntry(name: thing.name, isFolder: thing.folder, size: ((try? FileManager.default.attributesOfItem(atPath: thing.path))?[.size] as? Int64) ?? 0, modified: Demo.now)
                demo.copy(entry, from: thing.server, to: browser.server, folder: errand.folder, as: name)
                if errand.moving, let parent = FileNames.parent(thing.path, windows: false) { demo.remove(entry, in: parent, thing.server) }
            }
        }) { [self] client in
            for (thing, name, replaces) in plan {
                let target = try FileNames.child(name, in: errand.folder, windows: browser.windows)
                if errand.moving, thing.server == browser.server, !replaces { try await client.move(thing.path, to: target, server: browser.server); continue }
                let id = try await client.copy(from: (thing.server, thing.path), to: (browser.server, target), isFolder: thing.folder, moving: errand.moving)
                try await transfer(id, way: "\(thing.server.isEmpty ? "This Mac" : thing.server) to \(place)", to: browser.server)
            }
        }
    }

    /// Fetches a file for the system: to look at it, or for the folder it is dropped on.
    func fetch(_ path: String, _ name: String, from server: String, folder: Bool) async throws -> URL {
        guard let client else { throw FleetError(code: "demo", message: "The demo has no real files") }
        if server.isEmpty { return URL(filePath: path) }
        let place = FileManager.default.temporaryDirectory.appending(path: "Fleet/\(UUID().uuidString)")
        let target = try FileNames.child(name, in: place.path(percentEncoded: false), windows: false)
        try FileManager.default.createDirectory(at: place, withIntermediateDirectories: true)
        try await transfer(try await client.copy(from: (server, path), to: ("", target), isFolder: folder), way: "\(server) to this Mac")
        return URL(filePath: target)
    }

    /// What is dragged or copied. Other programs get the file itself, once they ask for it.
    func provider(_ entries: [FileEntry], from server: String) -> NSItemProvider {
        guard let first = entries.first else { return NSItemProvider() }
        let real = server.isEmpty && !isDemo, provider = real ? NSItemProvider(object: URL(filePath: first.path) as NSURL) : NSItemProvider()
        provider.suggestedName = first.name
        let text = Carried.text(entries.map { Carried(server: server, path: $0.path, name: $0.name, folder: $0.isFolder) })
        provider.registerDataRepresentation(forTypeIdentifier: UTType.utf8PlainText.identifier, visibility: .ownProcess) { done in done(Data(text.utf8), nil); return nil }
        if !real, !isDemo {
            provider.registerFileRepresentation(forTypeIdentifier: (first.isFolder ? UTType.folder : FileNames.type(of: first.name)).identifier, visibility: .all) { done in
                Task { @MainActor in do { done(try await self.fetch(first.path, first.name, from: server, folder: first.isFolder), false, nil) } catch { done(nil, false, error) } }
                return nil
            }
        }
        return provider
    }

    // MARK: Copy and paste

    func copyFiles(_ browser: Browser, cut: Bool = false) -> [NSItemProvider] {
        let entries = browser.chosen
        guard !entries.isEmpty else { return [] }
        files.clipboard = (entries.map { Carried(server: browser.server, path: $0.path, name: $0.name, folder: $0.isFolder) }, cut, 0)
        // Whatever is copied elsewhere afterwards counts more than this.
        DispatchQueue.main.async { self.files.clipboard?.stamp = NSPasteboard.general.changeCount }
        return entries.map { provider([$0], from: browser.server) }
    }
    var canPaste: Bool { files.clipboard != nil || NSPasteboard.general.canReadObject(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) }
    func pasteFiles(into browser: Browser) {
        if let held = files.clipboard, held.stamp == NSPasteboard.general.changeCount || held.stamp == 0 {
            bring(held.things, to: browser, moving: held.cut)
            if held.cut { files.clipboard = nil }
            return
        }
        let urls = NSPasteboard.general.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) as? [URL] ?? []
        bring(urls.map { Carried($0) }, to: browser)
    }
}
