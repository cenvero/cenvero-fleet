// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import QuickLook
import SwiftUI

/// One folder, as the file manager of the system shows it.
struct FilePane: View {
    @Environment(AppModel.self) private var model
    @Environment(\.pageWidth) private var width
    @Environment(\.colorScheme) private var scheme
    var browser: Browser
    /// Where the window has no tools for files above.
    var hasTools = false
    @State private var deleting: [FileEntry] = []
    @State private var reading: FileEntry?
    @State private var about: FileEntry?
    @State private var preview: URL?
    @State private var fetching = false
    @State private var dropping = false
    @FocusState private var focused: Bool

    var body: some View {
        @Bindable var files = model.files
        VStack(spacing: 0) {
            if hasTools { tools }
            content
                .focused($focused)
                .onKeyPress(.space) { look(); return .handled }
                .onKeyPress(.return) { guard browser.renaming == nil, let one = browser.chosen.first, browser.chosen.count == 1 else { return .ignored }; browser.renaming = one.name; return .handled }
                .onKeyPress(keys: [.upArrow, .downArrow, .delete, .leftArrow, .rightArrow], phases: .down) { press in
                    guard press.modifiers.contains(.command) else { return .ignored }
                    switch press.key {
                    case .upArrow: Task { await browser.goUp(model.client) }
                    case .downArrow: if let one = browser.chosen.first { open(one) }
                    case .delete: deleting = browser.chosen
                    default: return .ignored
                    }
                    return .handled
                }
                .onCopyCommand { model.copyFiles(browser) }
                .onCutCommand { model.copyFiles(browser, cut: true) }
                .onPasteCommand(of: [.item, .fileURL, .utf8PlainText]) { _ in model.pasteFiles(into: browser) }
                .onDeleteCommand { deleting = browser.chosen }
            PathBar(browser: browser, busy: fetching)
        }
        .overlay { if dropping { RoundedRectangle(cornerRadius: 6, style: .continuous).strokeBorder(Color.accentColor, lineWidth: 2).allowsHitTesting(false) } }
        .dropDestination(for: Dropped.self) { items, _ in take(items.flatMap(\.things)); return true } isTargeted: { dropping = $0 }
        .task(id: browser.wanted) { await browser.start(model.client) }
        .quickLookPreview($preview)
        .sheet(item: $reading) { Reader(server: browser.server, entry: $0).environment(model) }
        .sheet(item: $about) { FileInfo(browser: browser, entry: $0).environment(model) }
        .confirmationDialog(deleting.count == 1 ? "Delete “\(deleting[0].shown)”?" : "Delete \(deleting.count) items?", isPresented: Binding(get: { !deleting.isEmpty }, set: { if !$0 { deleting = [] } })) {
            Button("Delete", role: .destructive) { delete(deleting) }
        } message: { Text("There is no trash \(browser.server.isEmpty ? "here" : "on \(browser.server)"). This can’t be undone.") }
        .confirmationDialog(files.clash.map { $0.clashes.count == 1 ? "“\(FileNames.shown($0.clashes[0]))” is already there" : "\($0.clashes.count) of these names are already there" } ?? "", isPresented: Binding(get: { files.clash?.browser === browser }, set: { if !$0 { files.clash = nil } }), presenting: files.clash) { errand in
            Button("Keep Both") { model.carry(errand, .both) }
            Button("Replace", role: .destructive) { model.carry(errand, .replace) }
            if errand.things.count > errand.clashes.count { Button("Skip These") { model.carry(errand, .skip) } }
            Button("Cancel", role: .cancel) {}
        } message: { _ in Text("What is replaced is gone. Folders are put together, and files in them with the same name are replaced.") }
    }

    @ViewBuilder private var content: some View {
        Group {
            switch model.files.view {
            case .list: list
            case .icons: IconGrid(browser: browser, open: open, take: take, menu: { menu($0) })
            case .columns: ColumnView(browser: browser, open: open, menu: { menu($0) })
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .overlay {
            if let problem = browser.problem {
                ContentUnavailableView { Label("This folder can’t be shown", systemImage: "folder.badge.questionmark") } description: { Text(problem) } actions: { Button("Try again") { Task { await browser.again(model.client) } } }.background(Ink.ground)
            } else if browser.shown.isEmpty, !browser.loading, !browser.path.isEmpty {
                ContentUnavailableView(!browser.search.isEmpty ? "Nothing found" : browser.leftOut > 0 ? "Nothing here can be shown" : "Empty folder", systemImage: browser.search.isEmpty ? "folder" : "magnifyingglass", description: Text(browser.search.isEmpty ? "Drop files here, or paste them" : "Only this folder was searched")).allowsHitTesting(false)
            }
        }
    }

    // MARK: List

    private var list: some View {
        @Bindable var browser = browser
        return Table(of: FileEntry.self, selection: $browser.selection, sortOrder: $browser.order) {
            TableColumn("Name", value: \.name, comparator: .localizedStandard) { entry in
                HStack(spacing: 6) { Image(nsImage: FileIcons.icon(entry)).resizable().scaledToFit().frame(width: 18, height: 18); NameField(model: model, browser: browser, entry: entry) }
            }
            .width(min: 130, ideal: max(150, width - (width > 420 ? 190 : 0) - (width > 660 ? 160 : 0) - 130))
            // In little room first the kind is left out, then the date.
            if width > 420 { TableColumn("Date Modified", value: \.moment) { Text(FileIcons.words($0.modified)).foregroundStyle(Ink.text2) }.width(min: 90, ideal: width > 520 ? 170 : 130) }
            TableColumn("Size", value: \.size) { Text($0.isFolder ? "--" : $0.size.size).foregroundStyle(Ink.text2).monospacedDigit() }.width(min: 60, ideal: 84).alignment(.trailing)
            if width > 660 { TableColumn("Kind", value: \.kind) { Text($0.kind).foregroundStyle(Ink.text2) }.width(min: 70, ideal: 140) }
        } rows: {
            ForEach(browser.shown) { entry in
                if entry.isFolder { TableRow(entry).itemProvider { model.provider([entry], from: browser.server) }.dropDestination(for: Dropped.self) { items in take(items.flatMap(\.things), into: entry.path) } } else { TableRow(entry).itemProvider { model.provider([entry], from: browser.server) } }
            }
        }
        .font(.sized(13)).lineLimit(1).alternatingRowBackgrounds(.enabled).scrollContentBackground(.hidden)
        // Its head keeps the colours it was made with, also when the Mac turns dark.
        .id(scheme).filling("Name", least: 130, width: width)
        .contextMenu(forSelectionType: String.self) { menu($0) } primaryAction: { names in if let one = browser.entries.first(where: { names.contains($0.name) }) { open(one) } }
    }

    // MARK: What one can do

    @ViewBuilder private func menu(_ names: Set<String>) -> some View {
        let entries = browser.shown.filter { names.contains($0.name) }
        if let one = entries.first {
            if entries.count == 1 {
                Button("Open") { open(one) }
                if !one.isFolder { Button("Quick Look") { look(one) }; Button("Read or Change as Text…") { reading = one } }
                Divider()
                Button("Get Info") { about = one }
                Button("Rename") { browser.renaming = one.name }
            }
            Button(entries.count == 1 ? "Compress “\(one.shown)”" : "Compress \(entries.count) Items") { compress(entries) }
            if entries.count == 1, one.isArchive { Button("Unpack Here") { model.work(in: browser, demo: { $0.add(FileNames.split(one.name).stem, folder: true, in: browser.path, browser.server) }) { try await $0.unpack(one.path, server: browser.server) } } }
            Button("Duplicate") { duplicate(entries) }
            Divider()
            Button("Copy") { browser.selection = names; copy(false) }
            Button("Cut") { browser.selection = names; copy(true) }
            Button("Copy Path") { NSPasteboard.general.clearContents(); NSPasteboard.general.setString(entries.map(\.path).joined(separator: "\n"), forType: .string) }
            if !browser.server.isEmpty { Button("Download") { download(entries) } }
            if let other = model.files.left === browser ? model.files.right : model.files.right === browser ? model.files.left : nil {
                let things = entries.map { Carried(server: browser.server, path: $0.path, name: $0.name, folder: $0.isFolder) }, place = other.server.isEmpty ? "This Mac" : other.server
                Divider()
                Button("Copy to “\(other.title)” on \(place)") { model.bring(things, to: other) }
                Button("Move to “\(other.title)” on \(place)") { model.bring(things, to: other, moving: true) }
            }
            Divider()
            Button("Delete…", role: .destructive) { deleting = entries }
        } else {
            FolderCommands(model: model, browser: browser)
        }
    }

    private func open(_ entry: FileEntry) {
        if entry.isFolder { Task { await browser.load(entry.path, model.client) } } else if entry.isLink {
            // Only the server knows whether a link leads to a folder or to a file.
            Task { if let client = model.client, (try? await client.folder(browser.server, entry.path)) != nil { await browser.load(entry.path, client) } else { look(entry) } }
        } else { look(entry) }
    }

    /// Text is read as it is on the server, up to its size; other files are fetched
    /// and shown by the system.
    private func look(_ entry: FileEntry? = nil) {
        guard let entry = entry ?? browser.chosen.first, !entry.isFolder else { return }
        if FileNames.type(of: entry.name).conforms(to: .text) || model.client == nil { reading = entry; return }
        guard entry.size < 200_000_000 else { return model.report(FleetError(code: "large", message: "“\(entry.shown)” is too large to look at", hint: "Download it instead: \(entry.size.size)")) }
        fetching = true
        model.attempt { defer { fetching = false }; preview = try await model.fetch(entry.path, entry.name, from: browser.server, folder: false) }
    }

    private func take(_ things: [Carried]) { take(things, into: nil) }
    /// Within a server things move, as in the file manager of the system; with ⌥ they are copied.
    private func take(_ things: [Carried], into folder: String?) { model.bring(things, to: browser, into: folder, moving: things.first?.server == browser.server && !NSEvent.modifierFlags.contains(.option)) }

    private func copy(_ cut: Bool) {
        _ = model.copyFiles(browser, cut: cut)
        NSPasteboard.general.clearContents()
        if browser.server.isEmpty, !model.isDemo { NSPasteboard.general.writeObjects(browser.chosen.map { URL(filePath: $0.path) as NSURL }) } else { NSPasteboard.general.setString(browser.chosen.map(\.path).joined(separator: "\n"), forType: .string) }
    }
    private func delete(_ entries: [FileEntry]) {
        let path = browser.path, server = browser.server
        model.work(in: browser, demo: { demo in for entry in entries { demo.remove(entry, in: path, server) } }) { client in for entry in entries { try await client.delete(entry.path, isFolder: entry.isFolder, server: server) } }
    }
    private func duplicate(_ entries: [FileEntry]) {
        let path = browser.path, server = browser.server, taken = Set(browser.entries.map(\.name))
        model.work(in: browser, demo: { demo in for entry in entries { demo.copy(entry, from: server, to: server, folder: path, as: FileNames.free(entry.name, among: taken)) } }) { client in for entry in entries { try await client.duplicate(entry.path, server: server) } }
    }
    private func compress(_ entries: [FileEntry]) {
        let names = entries.map(\.name), path = browser.path, server = browser.server
        let archive = FileNames.free((names.count == 1 ? names[0] : "Archive") + ".tar.gz", among: Set(browser.entries.map(\.name)))
        model.work(in: browser, demo: { $0.add(archive, folder: false, in: path, server) }) { try await $0.compress(names, in: path, archive: archive, server: server) }
    }
    private func download(_ entries: [FileEntry]) {
        guard let client = model.client else { return model.say("The demo has no real files to download") }
        let target = URL.downloadsDirectory
        model.attempt("Saved to Downloads") {
            for entry in entries {
                // Never over a file that is there already.
                let taken = Set((try? FileManager.default.contentsOfDirectory(atPath: target.path(percentEncoded: false))) ?? []), name = FileNames.free(entry.name, among: taken)
                try await model.transfer(try await client.copy(from: (browser.server, entry.path), to: ("", try FileNames.child(name, in: target.path(percentEncoded: false), windows: false)), isFolder: entry.isFolder), way: "\(browser.server) to Downloads")
            }
        }
    }

    /// The tools of a window with files, for a page inside another one.
    private var tools: some View {
        @Bindable var browser = browser
        return HStack(spacing: 10) {
            ControlGroup {
                Button { Task { await browser.goBack(model.client) } } label: { Image(systemName: "chevron.left") }.disabled(!browser.canGoBack).help("Back").accessibilityLabel("Back")
                Button { Task { await browser.goForward(model.client) } } label: { Image(systemName: "chevron.right") }.disabled(!browser.canGoForward).help("Forward").accessibilityLabel("Forward")
            }
            .controlGroupStyle(.navigation).fixedSize()
            if width > 380 { Text(browser.title).font(.sized(14, .semibold)).lineLimit(1) }
            Spacer(minLength: 0)
            FileTools(model: model, browser: browser).labelStyle(.iconOnly)
            if width > 300 { FilterField(prompt: "Search", text: $browser.search).frame(minWidth: 70, maxWidth: 170 * Metrics.zoom) }
        }
        .padding(.horizontal, 14).frame(height: 50 * Metrics.zoom).overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
    }
}

/// How the folder is shown, and what can be done in it.
struct FileTools: View {
    // Handed over: the bar of the window, menus and cells of a table do not always pass it on.
    var model: AppModel
    var browser: Browser
    var beside = false
    var body: some View {
        @Bindable var files = model.files
        Picker("View", selection: $files.view) { ForEach(FolderView.allCases, id: \.self) { Image(systemName: $0.symbol).accessibilityLabel($0.words).help($0.words).tag($0) } }.pickerStyle(.segmented).labelsHidden().fixedSize().help("Show items as icons, in a list or in columns")
        Menu { FolderCommands(model: model, browser: browser, beside: beside) } label: { Label("Actions", systemImage: "ellipsis.circle") }.menuIndicator(.hidden).fixedSize().help("What can be done in this folder")
    }
}

/// What can be done in a folder when nothing is picked.
struct FolderCommands: View {
    // Handed over: the bar of the window, menus and cells of a table do not always pass it on.
    var model: AppModel
    var browser: Browser
    var beside = false
    var body: some View {
        Button("New Folder") { make(folder: true) }.keyboardShortcut("n", modifiers: [.command, .option])
        Button("New Text File") { make(folder: false) }
        Divider()
        Button("Paste") { model.pasteFiles(into: browser) }.disabled(!model.canPaste)
        Divider()
        Toggle("Show Hidden Files", isOn: Binding(get: { browser.hidden }, set: { now in Task { await browser.show(hidden: now, model.client) } })).keyboardShortcut(".", modifiers: [.command, .shift])
        Button("Read Again") { Task { await browser.again(model.client) } }.keyboardShortcut("r")
        if beside {
            let files = model.files
            Divider()
            if files.right == nil { Button("Two Folders Side by Side") { files.two(true, model) } } else {
                Button("One Folder") { files.closeRight() }
                if model.features.has("copies") { Button("Compare Both Folders…") { files.comparing = files.pair }.disabled(files.pair == nil) }
                if model.features.has("syncs"), let pair = files.pair, pair.a.server.isEmpty != pair.b.server.isEmpty { Button("Keep Them the Same…") { files.beginning = pair } }
            }
        }
    }
    private func make(folder: Bool) {
        let name = FileNames.free(folder ? "New folder" : "New file.txt", among: Set(browser.entries.map(\.name))), path = browser.path, server = browser.server
        model.attempt {
            if let client = model.client { if folder { try await client.makeFolder(name, in: path, server: server) } else { try await client.makeFile(name, in: path, server: server) } } else { DemoFiles.shared.add(name, folder: folder, in: path, server) }
            await browser.again(model.client)
            // Its name is what one types next.
            (browser.selection, browser.renaming) = ([name], name)
        }
    }
}

/// A name, and a field while it is changed.
struct NameField: View {
    // Handed over: the bar of the window, menus and cells of a table do not always pass it on.
    var model: AppModel
    var browser: Browser
    var entry: FileEntry
    @State private var text = ""
    @FocusState private var typing: Bool
    var body: some View {
        if browser.renaming == entry.name {
            TextField("Name", text: $text).textFieldStyle(.roundedBorder).focused($typing)
                .onAppear { text = entry.name; typing = true }.onSubmit(save).onExitCommand { browser.renaming = nil }
                .onChange(of: typing) { was, now in if was, !now { save() } }
        } else { Text(entry.shown).truncationMode(.middle) }
    }
    private func save() {
        guard browser.renaming == entry.name else { return }
        browser.renaming = nil
        let name = text.trimmingCharacters(in: .whitespaces), path = browser.path, server = browser.server
        guard !name.isEmpty, name != entry.name else { return }
        if browser.entries.contains(where: { $0.name == name }) { return model.report(FleetError(code: "exists", message: "“\(name)” is already in this folder", hint: "Choose another name")) }
        model.attempt {
            if let client = model.client { try await client.rename(entry.path, to: name, server: server) } else { DemoFiles.shared.copy(entry, from: server, to: server, folder: path, as: name); DemoFiles.shared.remove(entry, in: path, server) }
            await browser.again(model.client)
            browser.selection = [name]
        }
    }
}

/// At the lower edge: where one is, how much is there, and what is being copied.
private struct PathBar: View {
    @Environment(AppModel.self) private var model
    var browser: Browser
    var busy: Bool
    var body: some View {
        HStack(spacing: 5) {
            step(browser.server.isEmpty ? "This Mac" : browser.server, Image(systemName: browser.server.isEmpty ? "laptopcomputer" : "server.rack"), browser.top)
            ForEach(browser.parts, id: \.path) { part in
                Image(systemName: "chevron.right").font(.sized(8, .semibold)).foregroundStyle(Ink.text3)
                step(part.name, nil, part.path)
            }
            if let one = browser.chosen.first, browser.chosen.count == 1, !one.isFolder {
                Image(systemName: "chevron.right").font(.sized(8, .semibold)).foregroundStyle(Ink.text3)
                Image(nsImage: FileIcons.icon(one)).resizable().scaledToFit().frame(width: 14, height: 14); Text(one.shown)
            }
            Spacer(minLength: 16)
            if let moving = model.moving.first(where: { $0.to == browser.server || $0.way.hasPrefix(browser.server) }) {
                Text(moving.title); ProgressView(value: moving.progress).frame(width: 90).controlSize(.small)
                Button { model.stop(moving) } label: { Image(systemName: "xmark.circle.fill") }.buttonStyle(.plain).foregroundStyle(Ink.text2).help("Stop").accessibilityLabel("Stop copying")
            } else if busy || browser.loading { ProgressView().controlSize(.mini) }
            Text(summary).monospacedDigit()
        }
        .font(.sized(11.5)).foregroundStyle(Ink.text2).lineLimit(1).truncationMode(.middle).padding(.horizontal, 12).frame(height: 28 * Metrics.zoom).overlay(alignment: .top) { Ink.line.frame(height: 1) }
    }
    private func step(_ name: String, _ image: Image?, _ path: String) -> some View {
        Button { Task { await browser.load(path, model.client) } } label: { HStack(spacing: 4) { if let image { image.font(.sized(11)) } else { Image(nsImage: FileIcons.folder).resizable().scaledToFit().frame(width: 14, height: 14) }; Text(name) } }.buttonStyle(.plain).help(path)
    }
    private var summary: String {
        let chosen = browser.chosen, all = browser.shown.count
        let odd = browser.leftOut > 0 ? ", \(browser.leftOut) not shown: the server sends names that a file can’t have" : ""
        guard !chosen.isEmpty else { return (all == 1 ? "1 item" : "\(all) items") + odd }
        let size = chosen.contains(where: \.isFolder) ? "" : ", " + chosen.reduce(0) { $0 + $1.size }.size
        return "\(chosen.count) of \(all) selected" + size
    }
}

// MARK: Icons

private struct IconGrid<Commands: View>: View {
    @Environment(AppModel.self) private var model
    var browser: Browser
    var open: (FileEntry) -> Void
    var take: ([Carried], String?) -> Void
    @ViewBuilder var menu: (Set<String>) -> Commands
    @State private var frames: [String: CGRect] = [:]
    @State private var band: CGRect?
    @State private var before: Set<String> = []
    @State private var last: String?
    @FocusState private var focused: Bool

    init(browser: Browser, open: @escaping (FileEntry) -> Void, take: @escaping ([Carried]) -> Void, @ViewBuilder menu: @escaping (Set<String>) -> Commands) {
        (self.browser, self.open, self.menu) = (browser, open, menu)
        self.take = { things, _ in take(things) }
    }

    var body: some View {
        GeometryReader { box in
            ScrollView {
                LazyVGrid(columns: [GridItem(.adaptive(minimum: 116 * Metrics.zoom), spacing: 6)], spacing: 10) {
                    ForEach(browser.shown) { entry in cell(entry) }
                }
                .padding(18).frame(minHeight: box.size.height, alignment: .top)
                .background {
                    Color.clear.contentShape(Rectangle()).onTapGesture { browser.selection = []; focused = true }.contextMenu { menu([]) }
                        .gesture(DragGesture(minimumDistance: 4, coordinateSpace: .named("grid")).onChanged(frame).onEnded { _ in band = nil })
                }
                .overlay(alignment: .topLeading) { if let band { Rectangle().fill(Color.primary.opacity(0.08)).overlay { Rectangle().strokeBorder(Color.primary.opacity(0.3)) }.frame(width: band.width, height: band.height).offset(x: band.minX, y: band.minY).allowsHitTesting(false) } }
                .coordinateSpace(.named("grid"))
            }
        }
        .focusable().focused($focused).focusEffectDisabled()
        .onMoveCommand(perform: move)
        .onCommand(#selector(NSResponder.selectAll(_:))) { browser.selection = Set(browser.shown.map(\.name)) }
    }

    private func cell(_ entry: FileEntry) -> some View {
        let picked = browser.selection.contains(entry.name)
        return VStack(spacing: 5) {
            Image(nsImage: FileIcons.icon(entry)).resizable().scaledToFit().frame(width: 64 * Metrics.zoom, height: 64 * Metrics.zoom).padding(6).background(picked ? Color.primary.opacity(0.12) : .clear, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            Group {
                if browser.renaming == entry.name { NameField(model: model, browser: browser, entry: entry) } else {
                    Text(entry.shown).lineLimit(2).multilineTextAlignment(.center).truncationMode(.middle).padding(.horizontal, 5).padding(.vertical, 1)
                        .foregroundStyle(picked ? Ink.onStrong : Ink.text).background(picked ? Ink.strong : .clear, in: RoundedRectangle(cornerRadius: 5, style: .continuous))
                }
            }
            .font(.sized(12.5))
            Spacer(minLength: 0)
        }
        .frame(maxWidth: .infinity).frame(height: 122 * Metrics.zoom).contentShape(Rectangle())
        .onGeometryChange(for: CGRect.self) { $0.frame(in: .named("grid")) } action: { frames[entry.name] = $0 }
        .gesture(TapGesture(count: 2).onEnded { open(entry) }).simultaneousGesture(TapGesture().onEnded { pick(entry.name) })
        .onDrag { if !browser.selection.contains(entry.name) { browser.selection = [entry.name] }; return model.provider(browser.chosen, from: browser.server) } preview: { Image(nsImage: FileIcons.icon(entry)).resizable().scaledToFit().frame(width: 48, height: 48) }
        .contextMenu { menu(browser.selection.contains(entry.name) ? browser.selection : [entry.name]) }
        .accessibilityElement(children: .ignore).accessibilityLabel("\(entry.shown), \(entry.kind)").accessibilityAddTraits(picked ? .isSelected : []).accessibilityAction { open(entry) }
    }

    private func pick(_ name: String) {
        focused = true
        let keys = NSEvent.modifierFlags, names = browser.shown.map(\.name)
        if keys.contains(.command) { if browser.selection.remove(name) == nil { browser.selection.insert(name) } } else if keys.contains(.shift), let last, let a = names.firstIndex(of: last), let b = names.firstIndex(of: name) {
            browser.selection = Set(names[min(a, b)...max(a, b)])
            return
        } else { browser.selection = [name] }
        last = name
    }
    private func frame(_ drag: DragGesture.Value) {
        if band == nil { before = NSEvent.modifierFlags.contains(.command) || NSEvent.modifierFlags.contains(.shift) ? browser.selection : [] }
        let now = CGRect(x: min(drag.startLocation.x, drag.location.x), y: min(drag.startLocation.y, drag.location.y), width: abs(drag.translation.width), height: abs(drag.translation.height))
        band = now
        let names = Set(browser.shown.map(\.name))
        browser.selection = before.union(frames.filter { names.contains($0.key) && $0.value.insetBy(dx: 18, dy: 8).intersects(now) }.keys)
    }
    private func move(_ direction: MoveCommandDirection) {
        let names = browser.shown.map(\.name)
        guard !names.isEmpty else { return }
        guard let now = last.flatMap({ names.firstIndex(of: $0) }) else { return pick(names[0]) }
        // As many stand beside each other as have the height of the first.
        let across = max(1, names.prefix(while: { frames[$0]?.minY == frames[names[0]]?.minY }).count)
        let next = switch direction { case .left: now - 1; case .right: now + 1; case .up: now - across; case .down: now + across; @unknown default: now }
        if names.indices.contains(next) { browser.selection = [names[next]]; last = names[next] }
    }
}

// MARK: Columns

private struct ColumnView<Commands: View>: View {
    @Environment(AppModel.self) private var model
    var browser: Browser
    var open: (FileEntry) -> Void
    @ViewBuilder var menu: (Set<String>) -> Commands

    var body: some View {
        let folders = [browser.top] + browser.parts.map(\.path).filter { $0 != browser.top }
        ScrollViewReader { reader in
            ScrollView(.horizontal) {
                HStack(spacing: 0) {
                    ForEach(folders, id: \.self) { folder in
                        column(folder, next: folders.firstIndex(of: folder).flatMap { $0 + 1 < folders.count ? folders[$0 + 1] : nil }).frame(width: 226 * Metrics.zoom).id(folder)
                        Ink.line.frame(width: 1)
                    }
                    if let one = browser.chosen.first, browser.chosen.count == 1, !one.isFolder { about(one).frame(width: 260 * Metrics.zoom).id("about") }
                }
            }
            .onChange(of: browser.path, initial: true) { reader.scrollTo(browser.path, anchor: .trailing) }
            .onChange(of: browser.selection) { if browser.chosen.count == 1, browser.chosen[0].isFolder == false { reader.scrollTo("about", anchor: .trailing) } }
        }
        .task(id: browser.path) { for folder in folders { await browser.look(folder, model.client) } }
    }

    private func column(_ folder: String, next: String?) -> some View {
        let here = folder == browser.path, entries = here ? browser.shown : (browser.above[folder] ?? []).sorted { ($0.isFolder ? 0 : 1, $0.name.lowercased()) < ($1.isFolder ? 0 : 1, $1.name.lowercased()) }
        let picked = Binding<Set<String>>(get: { here ? browser.selection : Set(entries.filter { $0.path == next }.map(\.name)) }, set: { names in
            guard let one = entries.first(where: { names.contains($0.name) && $0.path != next }) ?? (here ? entries.first { names.contains($0.name) } : nil) else { if here { browser.selection = names }; return }
            if names.count == 1, one.isFolder { Task { await browser.load(one.path, model.client) } } else if here { browser.selection = names } else { Task { await browser.load(folder, model.client); browser.selection = [one.name] } }
        })
        return List(selection: picked) {
            ForEach(entries) { entry in
                HStack(spacing: 6) {
                    Image(nsImage: FileIcons.icon(entry)).resizable().scaledToFit().frame(width: 18, height: 18)
                    if here { NameField(model: model, browser: browser, entry: entry) } else { Text(entry.shown).truncationMode(.middle) }
                    Spacer(minLength: 0)
                    if entry.isFolder { Image(systemName: "chevron.right").font(.sized(9, .semibold)).foregroundStyle(Ink.text3) }
                }
                .tag(entry.name).listRowSeparator(.hidden).itemProvider { model.provider([entry], from: browser.server) }
            }
        }
        .listStyle(.plain).font(.sized(13)).lineLimit(1).scrollContentBackground(.hidden).environment(\.defaultMinListRowHeight, 24 * Metrics.zoom)
        .contextMenu(forSelectionType: String.self) { menu(here ? $0 : []) } primaryAction: { names in if here, let one = entries.first(where: { names.contains($0.name) }), !one.isFolder { open(one) } }
    }

    private func about(_ entry: FileEntry) -> some View {
        ScrollView {
            VStack(spacing: 14) {
                Image(nsImage: FileIcons.icon(entry)).resizable().scaledToFit().frame(width: 128, height: 128)
                VStack(spacing: 3) { Text(entry.shown).font(.sized(14, .semibold)).multilineTextAlignment(.center); Text("\(entry.kind) – \(entry.size.size)").foregroundStyle(Ink.text2) }
                Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 10, verticalSpacing: 6) { GridRow { Text("Modified").foregroundStyle(Ink.text2); Text(FileIcons.words(entry.modified)) } }
                Button("Open") { open(entry) }.controlSize(.large)
            }
            .font(.sized(12)).padding(20).frame(maxWidth: .infinity)
        }
    }
}

// MARK: Information

/// What there is to know about a file, and who may do what with it.
private struct FileInfo: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var browser: Browser
    var entry: FileEntry
    @State private var mode: Int

    init(browser: Browser, entry: FileEntry) { (self.browser, self.entry) = (browser, entry); _mode = State(initialValue: entry.mode ?? 0) }

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            HStack(spacing: 14) {
                Image(nsImage: FileIcons.icon(entry)).resizable().scaledToFit().frame(width: 56, height: 56)
                VStack(alignment: .leading, spacing: 2) { Text(entry.shown).font(.sized(15, .semibold)).fixedSize(horizontal: false, vertical: true).textSelection(.enabled); Text(entry.kind).foregroundStyle(Ink.text2) }
            }
            Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 14, verticalSpacing: 7) {
                if !entry.isFolder { row("Size", "\(entry.size.size) (\(entry.size.formatted()) bytes)") }
                row("Where", "\(browser.server.isEmpty ? "This Mac" : browser.server), \(browser.path)")
                row("Modified", FileIcons.words(entry.modified))
            }
            if entry.mode != nil, !browser.windows {
                Divider()
                Text("Who may do what").fontWeight(.semibold)
                Grid(alignment: .leading, horizontalSpacing: 26, verticalSpacing: 8) {
                    GridRow { Text(""); Text("Read"); Text("Write"); Text(entry.isFolder ? "Enter" : "Run") }.foregroundStyle(Ink.text2)
                    who("Its owner", 6); who("Its group", 3); who("Everybody", 0)
                }
                if mode & 0o002 != 0 { Text("Everybody on the server can change it").foregroundStyle(Ink.amber) }
            }
            HStack { Spacer(); Button("Cancel") { dismiss() }.keyboardShortcut(.cancelAction); Button("Done", action: save).keyboardShortcut(.defaultAction) }
        }
        .font(.sized(13)).padding(22).frame(width: 440 * Metrics.zoom)
    }
    private func row(_ name: String, _ value: String) -> some View { GridRow { Text(name).foregroundStyle(Ink.text2); Text(value).textSelection(.enabled).fixedSize(horizontal: false, vertical: true) } }
    private func who(_ name: String, _ shift: Int) -> some View {
        GridRow { Text(name); ForEach([4, 2, 1], id: \.self) { bit in Toggle("", isOn: Binding(get: { mode & (bit << shift) != 0 }, set: { mode = $0 ? mode | (bit << shift) : mode & ~(bit << shift) })).labelsHidden().toggleStyle(.checkbox).accessibilityLabel("\(name) may \(bit == 4 ? "read" : bit == 2 ? "write" : entry.isFolder ? "enter" : "run")") } }
    }
    private func save() {
        dismiss()
        guard let was = entry.mode, was != mode else { return }
        let mode = mode, path = browser.path, server = browser.server
        model.work(in: browser, demo: { $0.set(mode: mode, of: entry, in: path, server) }) { try await $0.setMode(mode, of: entry.path, server: server) }
    }
}
