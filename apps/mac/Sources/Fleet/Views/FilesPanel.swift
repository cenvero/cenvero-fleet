// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// One folder of a server.
@Observable
final class Browser {
    let server: String
    private(set) var path = "/"
    private(set) var entries: [FileEntry] = []
    private(set) var loading = false
    private(set) var problem: String?
    var selection: Set<String> = []
    /// The folder to begin with, when something else has led here.
    var wanted: String?
    private var back: [String] = []
    private var windows = false
    /// Counts what was asked for, so that a late answer to an earlier question is not shown.
    private var asked = 0

    init(server: String) { self.server = server }

    var parts: [(name: String, path: String)] {
        let separator: Character = windows ? "\\" : "/"
        var sofar = ""
        return path.split(separator: separator).map { part in
            sofar += (windows && sofar.isEmpty ? "" : String(separator)) + part
            return (String(part), windows && !sofar.contains(separator) ? sofar + "\\" : sofar)
        }
    }
    var chosen: [FileEntry] { entries.filter { selection.contains($0.name) } }

    func start(_ client: FleetClient?) async {
        guard let client else {
            (path, entries) = ("/var/log/postgresql", Demo.logFiles)
            selection = Set(Demo.logFiles.prefix(5).map(\.name))
            return
        }
        let target = wanted
        wanted = nil
        guard entries.isEmpty || target != nil else { return }
        if entries.isEmpty {
            let place = try? await client.places().servers.first { $0.name == server }
            windows = place?.pathStyle == "windows"
            await load(target ?? place?.initialRoot ?? "/", client)
        } else if let target { await load(target, client) }
    }

    /// Reports whether the folder is shown now.
    @discardableResult
    func load(_ target: String, _ client: FleetClient?, remember: Bool = true) async -> Bool {
        guard let client else { return false }
        asked += 1
        let mine = asked
        loading = true
        defer { if mine == asked { loading = false } }
        do {
            let folder = try await client.folder(server, target)
            guard mine == asked else { return false }
            entries = folder.entries.map { FileEntry($0) }.sorted { ($0.isFolder ? 0 : 1, $0.name.lowercased()) < ($1.isFolder ? 0 : 1, $1.name.lowercased()) }
            if folder.path != path { if remember { back.append(path) }; selection = [] } else { selection.formIntersection(entries.map(\.name)) }
            (path, problem) = (folder.path, nil)
            return true
        } catch is CancellationError {
        } catch { if mine == asked { problem = error.localizedDescription } }
        return false
    }

    var canGoBack: Bool { !back.isEmpty }
    func goBack(_ client: FleetClient?) async {
        guard let last = back.last else { return }
        if await load(last, client, remember: false), back.last == last { back.removeLast() }
    }

    /// The full path of a new name in this folder.
    func child(_ name: String) -> String {
        let separator = windows ? "\\" : "/"
        return path.hasSuffix(separator) ? path + name : path + separator + name
    }
}

struct FilesPanel: View {
    @Environment(AppModel.self) private var model
    var browser: Browser
    /// The folder beside this one, to copy to.
    var other: Browser?
    @State private var asking: Asking?
    @State private var answer = ""
    @State private var dropping = false
    @State private var reading: FileEntry?

    private enum Asking: Identifiable {
        case delete([FileEntry]), rename(FileEntry), folder
        var id: String { switch self { case .delete: "delete"; case .rename: "rename"; case .folder: "folder" } }
    }

    /// Where the files that are shown are, so that nothing can happen to those of another server.
    private var server: String { browser.server }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            crumbs
            list
            footer
        }
        .overlay { if dropping { RoundedRectangle(cornerRadius: 4, style: .continuous).strokeBorder(Ink.text2, lineWidth: 1.5).background(Ink.hover).allowsHitTesting(false) } }
        .dropDestination(for: Dropped.self) { items, _ in take(items) } isTargeted: { dropping = $0 }
        .task { await browser.start(model.client) }
        .sheet(item: $reading) { Reader(server: server, entry: $0).environment(model) }
        .alert(title, isPresented: Binding(get: { asking != nil }, set: { if !$0 { asking = nil } }), presenting: asking) { buttons($0) } message: { message($0) }
    }

    private var crumbs: some View {
        HStack(spacing: 6) {
            Button { Task { await browser.goBack(model.client) } } label: { Image(systemName: "chevron.left").font(.sized(11, .semibold)).frame(width: 20, height: 24).contentShape(Rectangle()) }
                .buttonStyle(.plain).disabled(!browser.canGoBack).foregroundStyle(browser.canGoBack ? Ink.text2 : Ink.text3.opacity(0.4)).help("Back").accessibilityLabel("Back")
            Button { open("/") } label: { Text("/").frame(width: 12).contentShape(Rectangle()) }.buttonStyle(.plain).foregroundStyle(Ink.text3).help("Top folder").accessibilityLabel("Top folder")
            ForEach(Array(browser.parts.enumerated()), id: \.offset) { index, part in
                if index > 0 { Text("/").foregroundStyle(Ink.text3) }
                Button(part.name) { open(part.path) }.buttonStyle(.plain).fontWeight(index == browser.parts.count - 1 ? .medium : .regular).foregroundStyle(index == browser.parts.count - 1 ? Ink.text : Ink.text2)
            }
            Spacer(minLength: 8)
            if browser.loading { ProgressView().controlSize(.small) }
            Button { ask(.folder, "New folder") } label: { Image(systemName: "folder.badge.plus").font(.sized(12.5)).foregroundStyle(Ink.text2).frame(width: 26, height: 24).contentShape(Rectangle()) }.buttonStyle(.plain).help("New folder").accessibilityLabel("New folder")
        }
        .font(.code()).lineLimit(1).padding(.leading, 10).padding(.trailing, 10).frame(height: 34 * Metrics.zoom).overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
    }

    private var list: some View {
        Table(of: FileEntry.self, selection: Binding(get: { browser.selection }, set: { browser.selection = $0 })) {
            TableColumn("Name") { entry in
                HStack(spacing: 8) {
                    Image(systemName: entry.isFolder ? "folder" : entry.isLink ? "arrow.turn.up.right" : "doc").font(.sized(12.5)).foregroundStyle(.secondary).frame(width: 18)
                    Text(entry.name).lineLimit(1).truncationMode(.middle)
                }
                .font(.reading).padding(.vertical, 3)
            }
            TableColumn("Size") { entry in Text(entry.isFolder ? "" : entry.size.size).font(.reading).monospacedDigit().foregroundStyle(.secondary) }.width(82).alignment(.trailing)
            TableColumn("Changed") { Text($0.changed).font(.reading).monospacedDigit().foregroundStyle(.secondary).lineLimit(1) }.width(118).alignment(.trailing)
        } rows: {
            ForEach(browser.entries) { entry in TableRow(entry).draggable(Carried(server: server, path: entry.path, name: entry.name, folder: entry.isFolder).text) }
        }
        .scrollContentBackground(.hidden).alternatingRowBackgrounds(.disabled)
        .contextMenu(forSelectionType: String.self) { names in
            let entries = browser.entries.filter { names.contains($0.name) }
            if let entry = entries.first, entries.count == 1 {
                if entry.isFolder { Button("Open") { open(entry.path) } } else { Button("Read or Change…") { reading = entry } }
                Button("Rename…") { ask(.rename(entry), entry.name) }
                if entry.isArchive { Button("Unpack Here") { change { try await $0.unpack(entry.path, server: server) } } }
            }
            if !entries.isEmpty {
                if let other { Button("Copy to \(other.server.isEmpty ? "this Mac" : other.server)") { bring(entries.map { Carried(server: server, path: $0.path, name: $0.name, folder: $0.isFolder) }, to: other) } }
                if let other { Button("Move to \(other.server.isEmpty ? "this Mac" : other.server)") { bring(entries.map { Carried(server: server, path: $0.path, name: $0.name, folder: $0.isFolder) }, to: other, moving: true) } }
                Button("Pack into an Archive") { browser.selection = names; compress() }
                if !server.isEmpty { Button("Download") { download(entries) } }
                Button("Copy path") { NSPasteboard.general.clearContents(); NSPasteboard.general.setString(entries.map(\.path).joined(separator: "\n"), forType: .string) }
                Divider()
                Button("Delete…", role: .destructive) { asking = .delete(entries) }
            }
        } primaryAction: { names in
            guard let entry = browser.entries.first(where: { names.contains($0.name) }) else { return }
            if entry.isFolder { open(entry.path) } else if entry.isLink { follow(entry) } else { reading = entry }
        }
        .overlay {
            if let problem = browser.problem {
                ContentUnavailableView { Label("This folder can’t be shown", systemImage: "folder.badge.questionmark") } description: { Text(problem) } actions: {
                    Button("Try again") { open(browser.path) }
                }
                .background(Ink.ground)
            } else if browser.entries.isEmpty && !browser.loading {
                ContentUnavailableView("Empty folder", systemImage: "folder", description: Text("Drop files here"))
            }
        }
    }

    private var footer: some View {
        HStack(spacing: 12) {
            Text(summary).font(.reading).monospacedDigit().foregroundStyle(Ink.text2).lineLimit(1)
            Spacer(minLength: 8)
            if let moving = model.moving.first(where: { $0.to == server }) {
                Text("\(moving.title)\(moving.size.map { ", " + $0 } ?? "")").font(.reading).foregroundStyle(Ink.text3).lineLimit(1)
                Track(value: moving.progress, width: 90)
                Text(moving.progress.percent).font(.reading).monospacedDigit()
                Button { model.stop(moving) } label: { Image(systemName: "xmark").font(.sized(9, .bold)) }.buttonStyle(.plain).foregroundStyle(Ink.text3).help("Stop copying").accessibilityLabel("Stop copying")
            }
            if !browser.chosen.isEmpty {
                if let other { Button { bring(browser.chosen.map { Carried(server: server, path: $0.path, name: $0.name, folder: $0.isFolder) }, to: other) } label: { Text("Copy to \(other.server.isEmpty ? "this Mac" : other.server)") } }
                Menu {
                    Button("Pack into an archive") { compress() }
                    if !server.isEmpty { Button("Download") { download(browser.chosen) } }
                    Divider()
                    Button("Delete…", role: .destructive) { asking = .delete(browser.chosen) }
                } label: { Image(systemName: "ellipsis") }.menuStyle(.button).menuIndicator(.hidden).fixedSize().accessibilityLabel("More for what is selected")
            }
        }
        .buttonStyle(.normal).padding(.horizontal, 16).frame(height: 42 * Metrics.zoom).overlay(alignment: .top) { Ink.line.frame(height: 1) }
    }

    private var summary: String {
        let chosen = browser.chosen
        guard !chosen.isEmpty else { return browser.entries.count == 1 ? "1 item" : "\(browser.entries.count) items" }
        let size = chosen.contains(where: \.isFolder) ? "" : ", " + chosen.reduce(0) { $0 + $1.size }.size
        return "\(chosen.count) selected" + size
    }

    // MARK: Questions

    private func ask(_ question: Asking, _ text: String) { answer = text; asking = question }
    private var title: String {
        switch asking {
        case .delete(let entries): entries.count == 1 ? "Delete “\(entries[0].name)”?" : "Delete \(entries.count) items?"
        case .rename(let entry): "Rename “\(entry.name)”"
        case .folder: "New folder"
        case nil: ""
        }
    }
    @ViewBuilder private func buttons(_ question: Asking) -> some View {
        switch question {
        case .delete(let entries):
            Button("Delete", role: .destructive) { change { client in for entry in entries { try await client.delete(entry.path, isFolder: entry.isFolder, server: server) } } }
        case .rename(let entry):
            TextField("Name", text: $answer)
            Button("Rename") { change { [answer] in try await $0.rename(entry.path, to: answer, server: server) } }
        case .folder:
            TextField("Name", text: $answer)
            Button("Create") { change { [answer, path = browser.path] in try await $0.makeFolder(answer, in: path, server: server) } }
        }
        Button("Cancel", role: .cancel) {}
    }
    @ViewBuilder private func message(_ question: Asking) -> some View {
        if case .delete = question { Text("There is no trash \(server.isEmpty ? "here" : "on \(server)"). This can’t be undone.") }
    }

    // MARK: Work

    /// A link leads to a folder or to a file; only the server knows.
    private func follow(_ entry: FileEntry) {
        guard let client = model.client else { return }
        Task {
            if (try? await client.folder(server, entry.path)) != nil { await browser.load(entry.path, client) } else { reading = entry }
        }
    }

    private func open(_ path: String) { Task { await browser.load(path, model.client) } }

    private func change(_ work: @escaping @MainActor (FleetClient) async throws -> Void) {
        guard let client = model.client else { return }
        model.attempt {
            // The folder is read again also when something failed half way.
            do { try await work(client) } catch { await browser.load(browser.path, client); throw error }
            await browser.load(browser.path, client)
        }
    }

    private func compress() {
        let names = browser.chosen.map(\.name), path = browser.path
        let archive = (names.count == 1 ? names[0] : "Archive") + ".tar.gz"
        change { try await $0.compress(names, in: path, archive: archive, server: server) }
    }

    /// What was dropped here: from this Mac, or from another server.
    private func take(_ items: [Dropped]) -> Bool {
        let carried = items.compactMap { item -> Carried? in
            switch item {
            case .carried(let thing): return thing.server == server && (thing.path as NSString).deletingLastPathComponent == browser.path ? nil : thing
            case .file(let url): return Carried(server: "", path: url.path(percentEncoded: false), name: url.lastPathComponent, folder: (try? url.resourceValues(forKeys: [.isDirectoryKey]).isDirectory) ?? false)
            }
        }
        guard !carried.isEmpty else { return false }
        return bring(carried, to: browser)
    }

    /// Copies things into the folder another browser shows, one after the other.
    @discardableResult
    private func bring(_ things: [Carried], to target: Browser, moving: Bool = false) -> Bool {
        guard let client = model.client else { return false }
        let taken = Set(target.entries.map(\.name)), where_ = target.server.isEmpty ? "this Mac" : target.server
        if let clash = things.first(where: { taken.contains($0.name) }) {
            model.report(FleetError(code: "exists", message: "“\(clash.name)” is already in that folder on \(where_)", hint: "Rename or delete one of them first"))
            return false
        }
        model.attempt("\(moving ? "Moved" : "Copied") to \(where_)") {
            for thing in things {
                let id = try await client.copy(from: (thing.server, thing.path), to: (target.server, target.child(thing.name)), isFolder: thing.folder, moving: moving)
                try await model.transfer(id, way: "\(thing.server.isEmpty ? "This Mac" : thing.server) to \(target.server.isEmpty ? "this Mac" : target.server)", to: target.server)
            }
            await target.load(target.path, client)
            if moving { await browser.load(browser.path, client) }
        }
        return true
    }

    private func download(_ entries: [FileEntry]) {
        guard let client = model.client else { return }
        let target = URL.downloadsDirectory
        model.attempt("Saved to Downloads") {
            for entry in entries {
                // Never over a file that is there already.
                var name = entry.name, n = 2
                while FileManager.default.fileExists(atPath: target.appending(path: name).path) { name = "\(n) " + entry.name; n += 1 }
                try await model.transfer(try await client.copy(from: (server, entry.path), to: ("", target.appending(path: name).path(percentEncoded: false)), isFolder: entry.isFolder), way: "\(server) to Downloads", to: "")
            }
        }
    }
}

private extension FileEntry {
    var isArchive: Bool { !isFolder && [".zip", ".tar", ".tar.gz", ".tgz", ".tar.bz2", ".tbz2", ".tar.xz", ".txz"].contains { name.lowercased().hasSuffix($0) } }
}

/// A text file: its beginning to read, and all of it to change.
private struct Reader: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var server: String
    var entry: FileEntry
    @State private var file: API.Preview?
    @State private var problem: String?
    /// The file as it was read to change it, and what became of it.
    @State private var original: API.TextFile?
    @State private var text = ""
    @State private var busy = false
    @State private var trouble: String?
    @State private var leaving = false
    @State private var replacing = false

    private var changed: Bool { original.map { $0.lines != text } ?? false }

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 8) {
                VStack(alignment: .leading, spacing: 3) {
                    Text(entry.name).font(.heading).lineLimit(1)
                    Text(original != nil ? "On \(server.isEmpty ? "this Mac" : server)\(changed ? ", not saved yet" : "")" : "\(server.isEmpty ? "This Mac" : server), \(entry.size.size)" + (file?.truncated == true ? ", the first 256 KB" : "")).font(.quiet).foregroundStyle(Ink.text3)
                }
                Spacer()
                if busy { ProgressView().controlSize(.small) }
                if original != nil {
                    Button("Cancel") { if changed { leaving = true } else { original = nil } }.buttonStyle(.quiet).keyboardShortcut(.cancelAction)
                    Button("Save") { save() }.buttonStyle(.strong).keyboardShortcut("s").disabled(!changed || busy)
                } else {
                    if let file, !file.binary { Button("Change") { edit() }.buttonStyle(.normal).disabled(busy || model.client == nil).help(entry.size > 2 << 20 ? "Files up to 2 MB can be changed here" : "Change this file") }
                    Button("Done") { dismiss() }.keyboardShortcut(.defaultAction).buttonStyle(.normal)
                }
            }
            .padding(16)
            if let trouble { Text(trouble).font(.reading).foregroundStyle(Ink.red).padding(.horizontal, 16).padding(.bottom, 12).frame(maxWidth: .infinity, alignment: .leading).textSelection(.enabled) }
            Group {
                if let problem { ContentUnavailableView("This file can’t be shown", systemImage: "doc.questionmark", description: Text(problem)) }
                else if file?.binary == true { ContentUnavailableView("Not a text file", systemImage: "doc", description: Text("Download it to open it on this Mac.")) }
                else if original != nil {
                    TextEditor(text: $text).font(.code(13)).lineSpacing(3).scrollContentBackground(.hidden).autocorrectionDisabled().padding(12)
                }
                else if let file {
                    ScrollView([.vertical, .horizontal]) { Text(file.content).font(.code(13)).lineSpacing(3).textSelection(.enabled).padding(18).frame(maxWidth: .infinity, alignment: .topLeading) }
                } else { ProgressView() }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity).foregroundStyle(Ink.text).background(Ink.terminal).environment(\.colorScheme, .dark)
        }
        .frame(width: 900, height: 660).background(Ink.raised).interactiveDismissDisabled(changed || busy)
        .task { await read() }
        .confirmationDialog("Leave without saving?", isPresented: $leaving) { Button("Leave", role: .destructive) { original = nil } } message: { Text("What you changed will be lost") }
        .confirmationDialog("Write over the file itself?", isPresented: $replacing) { Button("Write over it") { save(inPlace: true) } } message: { Text("The server cannot swap this file in one go. If the connection breaks meanwhile, the file can be incomplete") }
    }

    private func read() async {
        guard let client = model.client else { if model.isDemo { file = Demo.logText }; return }
        do { file = try await client.preview(entry.path, server: server) } catch { problem = error.localizedDescription }
    }

    private func edit() {
        guard let client = model.client else { return }
        Task {
            (busy, trouble) = (true, nil)
            defer { busy = false }
            do { let now = try await client.text(of: entry.path, server: server); (text, original) = (now.lines, now) } catch { trouble = error.localizedDescription }
        }
    }

    private func save(inPlace: Bool = false) {
        guard let client = model.client, let original else { return }
        Task {
            (busy, trouble) = (true, nil)
            defer { busy = false }
            do {
                try await client.write(original.written(text), to: entry.path, server: server, read: original.sha256, inPlace: inPlace)
                self.original = nil
                await read()
                model.say("Saved on \(server.isEmpty ? "this Mac" : server)")
            } catch let error as FleetError where error.code == "cannot_replace" { replacing = true
            } catch let error as FleetError where error.code == "conflict" { trouble = "Somebody else has changed this file since you opened it, so nothing was saved. Copy what you need, and open it again"
            } catch { trouble = error.localizedDescription }
        }
    }
}
