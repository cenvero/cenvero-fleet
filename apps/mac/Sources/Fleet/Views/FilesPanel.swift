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
        .overlay { if dropping { RoundedRectangle(cornerRadius: Metrics.tile, style: .continuous).strokeBorder(Ink.accent, lineWidth: 2.5).padding(-14) } }
        .dropDestination(for: URL.self) { urls, _ in upload(urls) } isTargeted: { dropping = $0 }
        .task { await browser.start(model.client) }
        .sheet(item: $reading) { Reader(server: server, entry: $0).environment(model) }
        .alert(title, isPresented: Binding(get: { asking != nil }, set: { if !$0 { asking = nil } }), presenting: asking) { buttons($0) } message: { message($0) }
    }

    private var crumbs: some View {
        HStack(spacing: 9) {
            Button { Task { await browser.goBack(model.client) } } label: { Image(systemName: "chevron.left").font(.system(size: 15, weight: .semibold)).frame(width: 24, height: 30).contentShape(Rectangle()) }
                .buttonStyle(.plain).disabled(!browser.canGoBack).foregroundStyle(browser.canGoBack ? Ink.text : Ink.text3.opacity(0.5)).help("Back").padding(.trailing, 8)
            Button { open("/") } label: { Image(systemName: "internaldrive").font(.system(size: 16)) }.buttonStyle(.plain).foregroundStyle(Ink.text2).help("Top folder")
            ForEach(Array(browser.parts.enumerated()), id: \.offset) { index, part in
                Image(systemName: "chevron.right").font(.system(size: 11, weight: .semibold)).foregroundStyle(Ink.text3)
                Button(part.name) { open(part.path) }.buttonStyle(.plain)
                    .font(.system(size: 17, weight: index == browser.parts.count - 1 ? .semibold : .regular)).foregroundStyle(index == browser.parts.count - 1 ? Ink.text : Ink.text2).lineLimit(1)
            }
            Spacer()
            if browser.loading { ProgressView().controlSize(.small) }
            Button("New folder") { ask(.folder, "New folder") }.buttonStyle(.soft)
        }
        .frame(height: 40).padding(.bottom, 18)
    }

    private var list: some View {
        Table(browser.entries, selection: Binding(get: { browser.selection }, set: { browser.selection = $0 })) {
            TableColumn("Name") { entry in
                Label { Text(entry.name).lineLimit(1) } icon: { Image(systemName: entry.isFolder ? "folder.fill" : entry.isLink ? "arrow.turn.up.right" : "doc.text").foregroundStyle(browser.selection.contains(entry.name) ? AnyShapeStyle(.primary) : AnyShapeStyle(entry.isFolder ? Ink.accent : Ink.text3)) }
                    .font(.unit(15)).padding(.vertical, 7)
            }
            TableColumn("Size") { entry in Text(entry.isFolder ? "" : entry.size.size).font(.unit(15)) }.width(96).alignment(.trailing)
            TableColumn("Changed") { Text($0.changed).font(.unit(15)).foregroundStyle(.secondary) }.width(150).alignment(.trailing)
        }
        .scrollContentBackground(.hidden).alternatingRowBackgrounds(.disabled).padding(.horizontal, -8)
        .contextMenu(forSelectionType: String.self) { names in
            let entries = browser.entries.filter { names.contains($0.name) }
            if let entry = entries.first, entries.count == 1 {
                if entry.isFolder { Button("Open") { open(entry.path) } } else { Button("Read") { reading = entry } }
                Button("Rename…") { ask(.rename(entry), entry.name) }
            }
            if !entries.isEmpty {
                Button("Download") { download(entries) }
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
                .background(Ink.canvas)
            } else if browser.entries.isEmpty && !browser.loading {
                ContentUnavailableView("Empty folder", systemImage: "folder", description: Text("Drop files here to upload them."))
            }
        }
    }

    private var footer: some View {
        HStack(spacing: 12) {
            Text(summary).font(.system(size: 16, weight: .medium)).foregroundStyle(browser.chosen.isEmpty ? Ink.text3 : Ink.text).lineLimit(1)
            Spacer()
            if !browser.chosen.isEmpty {
                Button("Compress") { compress() }
                Button("Download") { download(browser.chosen) }
                Button("Delete", role: .destructive) { asking = .delete(browser.chosen) }
            }
        }
        .buttonStyle(.pill(.soft, 42)).frame(height: 42).padding(.top, 18)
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
        if case .delete = question { Text("There is no trash on \(server). This can’t be undone.") }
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

    private func upload(_ urls: [URL]) -> Bool {
        guard let client = model.client, !urls.isEmpty else { return false }
        let taken = Set(browser.entries.map(\.name))
        if let clash = urls.first(where: { taken.contains($0.lastPathComponent) }) {
            model.report(FleetError(code: "exists", message: "“\(clash.lastPathComponent)” is already in this folder.", hint: "Rename one of them first."))
            return false
        }
        model.attempt {
            for url in urls {
                let folder = (try? url.resourceValues(forKeys: [.isDirectoryKey]).isDirectory) ?? false
                try await model.transfer(try await client.copy(from: ("", url.path(percentEncoded: false)), to: (server, browser.child(url.lastPathComponent)), isFolder: folder))
            }
            await browser.load(browser.path, client)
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
                try await model.transfer(try await client.copy(from: (server, entry.path), to: ("", target.appending(path: name).path(percentEncoded: false)), isFolder: entry.isFolder))
            }
        }
    }
}

/// The beginning of a text file.
private struct Reader: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var server: String
    var entry: FileEntry
    @State private var file: API.Preview?
    @State private var problem: String?

    var body: some View {
        VStack(spacing: 0) {
            HStack {
                VStack(alignment: .leading, spacing: 3) {
                    Text(entry.name).font(.heading).lineLimit(1)
                    Text("\(server), \(entry.size.size)" + (file?.truncated == true ? ", the first 256 KB" : "")).font(.reading).foregroundStyle(Ink.text3)
                }
                Spacer()
                Button("Done") { dismiss() }.keyboardShortcut(.defaultAction).buttonStyle(.soft)
            }
            .padding(28)
            Group {
                if let problem { ContentUnavailableView("This file can’t be shown", systemImage: "doc.questionmark", description: Text(problem)) }
                else if file?.binary == true { ContentUnavailableView("Not a text file", systemImage: "doc", description: Text("Download it to open it on this Mac.")) }
                else if let file {
                    ScrollView([.vertical, .horizontal]) { Text(file.content).font(.code(13)).lineSpacing(5).textSelection(.enabled).padding(28).frame(maxWidth: .infinity, alignment: .topLeading) }
                } else { ProgressView() }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity).foregroundStyle(Ink.text).background(Ink.terminal).environment(\.colorScheme, .dark)
        }
        .frame(width: 900, height: 660).background(Ink.canvas)
        .task {
            guard let client = model.client else { return }
            do { file = try await client.preview(entry.path, server: server) } catch { problem = error.localizedDescription }
        }
    }
}
