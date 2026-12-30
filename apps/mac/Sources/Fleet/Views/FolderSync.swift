// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// A folder of this Mac or of a server; this Mac has no name.
struct Place: Identifiable, Hashable {
    var server, path: String
    var id: String { server + ":" + path }
    var title: String { server.isEmpty ? "This Mac" : server }
    /// Inside a sentence.
    var spoken: String { server.isEmpty ? "this Mac" : server }

    /// The full path of something in it, step by step, so that it stays in it.
    func child(_ relative: String) throws -> String {
        let windows = path.contains("\\")
        return try relative.split(separator: "/", omittingEmptySubsequences: false).reduce(path) { try FileNames.child(String($1), in: $0, windows: windows) }
    }
}

/// Folders that Fleet keeps the same, and how each one is doing.
struct SyncList: View {
    @Environment(AppModel.self) private var model
    var new: () -> Void
    @State private var selected: String?
    @State private var stopping: Feature.Sync?

    var body: some View {
        let items = model.features.syncs
        WorkSplit(beside: selected != nil, close: { selected = nil }) {
            Rows(items: items, selection: $selected, width: 720) {
                Columns {
                    Text("Name").column(150)
                    Text("From").column(210)
                    Text("To").column(210)
                    Text("State").column()
                    Text("Files").column(70, end: true)
                }
                if items.isEmpty {
                    Beginning(title: "No folders yet", text: "Fleet can keep a folder on this Mac and one on a server the same. Whatever changes on one side is copied to the other at once") { Button("Keep a folder the same", action: new).buttonStyle(.strong) }
                }
            } cells: { item in
                Sign(kind: item.sign).padding(.trailing, 9)
                Text(item.shown).fontWeight(.medium).column(135)
                Text(item.source.path).font(.code()).foregroundStyle(Ink.text2).truncationMode(.middle).padding(.trailing, 10).column(210).help("\(item.source.title): \(item.source.path)")
                Text(item.target.path).font(.code()).foregroundStyle(Ink.text2).truncationMode(.middle).padding(.trailing, 10).column(210).help("\(item.target.title): \(item.target.path)")
                Text(item.words).foregroundStyle(item.state == "failed" ? Ink.red : item.state == "held" ? Ink.amber : Ink.text2).column()
                Text(item.files.map(String.init) ?? "–").column(70, end: true)
            }
        } details: { if let item = items.first(where: { $0.id == selected }) { about(item) } }
        .onChange(of: items.map(\.id), initial: true) { _, ids in if !ids.contains(where: { $0 == selected }) { selected = nil } }
        .alert("Stop keeping them the same?", isPresented: Binding(get: { stopping != nil }, set: { if !$0 { stopping = nil } }), presenting: stopping) { item in
            Button("Stop") { change(item, "stop") }
            Button("Cancel", role: .cancel) {}
        } message: { _ in Text("All files stay where they are") }
    }

    @ViewBuilder private func about(_ item: Feature.Sync) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(item.shown).font(.title)
            Text(item.error ?? item.words).foregroundStyle(item.state == "failed" ? Ink.red : Ink.text2).fixedSize(horizontal: false, vertical: true)
            if item.state == "copying" { Track(value: item.progress, width: 150).padding(.top, 5) }
            Flow {
                if item.state == "paused" { Button("Go on") { change(item, "resume") } } else { Button("Pause") { change(item, "pause") } }
                Button("Stop") { stopping = item }
            }
            .buttonStyle(.normal).padding(.top, 9)
        }
        if item.state == "held" {
            Part(title: "Waits for you") {
                Text("\(item.held ?? 0) files and folders would be deleted on \(item.target.spoken). \(item.heldWhy ?? "That is a lot at once")").foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
                Button("Delete them there, too") { change(item, "allow") }.buttonStyle(.danger).padding(.top, 9)
            }
        }
        Part(title: "The way") {
            Facts(rows: [("From", item.source.title, false), ("Folder", item.source.path, true), ("To", item.target.title, false), ("Its folder", item.target.path, true)])
        }
        Part(title: "How") {
            Facts(rows: [("Deletes", item.noDelete == true ? "Never" : "What is gone on \(item.source.spoken)", false), ("Restart", item.keep == true ? "Goes on after it" : "Ends with it", false), ("Last change", item.last.map(model.ago) ?? "", false),
                         ("Left alone", item.skipped.map { $0 > 0 ? "\($0) links and the like" : "" } ?? "", false)])
        }
    }

    private func change(_ item: Feature.Sync, _ action: String) {
        model.attempt { try await model.client?.changeSync(item.id, action); try await model.features.refresh(["syncs"]) }
    }
}

private extension Feature.Sync {
    var source: Place { from == "remote" ? Place(server: server, path: remote) : Place(server: "", path: local) }
    var target: Place { from == "remote" ? Place(server: "", path: local) : Place(server: server, path: remote) }
    var shown: String { name.flatMap { $0.isEmpty ? nil : $0 } ?? local.split(separator: "/").last.map(String.init) ?? local }
    var sign: Sign.Kind {
        switch state { case "watching": .fine; case "copying": .running; case "held": .warning; case "failed": .failed; default: .waiting }
    }
    var words: String {
        switch state {
        case "watching": "The same"
        case "copying": progress.map { "Copying, \($0.percent)" } ?? "Copying"
        case "held": "Waits for your yes"
        case "paused": "Paused"
        case "failed": "Did not work, tries again"
        default: state.capitalized
        }
    }
}

/// Begins to keep two folders the same, after showing what that does.
struct NewSync: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var local: String
    @State private var server: String
    @State private var remote: String
    @State private var fromMac: Bool
    @State private var deletes = false
    @State private var keep = true
    @State private var name = ""
    @State private var picking = false
    @State private var plan: Feature.SyncPlan?
    @State private var planned = false
    @State private var problem: String?
    @State private var request = WorkRequest()

    init(local: String = "", server: String = "", remote: String = "", fromMac: Bool = true) {
        _local = State(initialValue: local); _server = State(initialValue: server); _remote = State(initialValue: remote); _fromMac = State(initialValue: fromMac)
    }

    private var order: Feature.NewSync {
        .init(server: server, local: local.trimmingCharacters(in: .whitespaces), remote: remote.trimmingCharacters(in: .whitespaces), from: fromMac ? "local" : "remote", name: name.trimmingCharacters(in: .whitespaces), noDelete: !deletes, keep: keep)
    }
    private var ready: Bool { !local.isEmpty && !remote.isEmpty && !server.isEmpty }

    var body: some View {
        let there = server.isEmpty ? "the server" : server
        VStack(alignment: .leading, spacing: 15) {
            Text("Keep a folder the same").font(.title)
            Text("One side leads. Whatever changes there is copied to the other side at once, as long as Fleet runs").foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
            Field(title: "Folder on this Mac") {
                HStack(spacing: 8) { TextField("Folder on this Mac", text: $local, prompt: Text(verbatim: "/Users/you/site")).font(.code()).typed(); Button("Choose") { picking = true }.buttonStyle(.normal) }
            }
            HStack(alignment: .top, spacing: 14) {
                ServerField(title: "Server", name: $server).frame(width: 190 * Metrics.zoom, alignment: .leading)
                Field(title: "Folder there") { TextField("Folder there", text: $remote, prompt: Text(verbatim: "/srv/site")).font(.code()).typed() }
            }
            Field(title: "Who leads") { Switcher(options: [(true, "This Mac"), (false, there == "the server" ? "The server" : there)], chosen: $fromMac) }
            VStack(alignment: .leading, spacing: 7) {
                Toggle("Also delete on \(fromMac ? there : "this Mac") what is not on \(fromMac ? "this Mac" : there)", isOn: $deletes)
                Toggle("Go on after a restart", isOn: $keep)
            }
            .toggleStyle(.checkbox)
            outlook
            WorkStatus(request: request)
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }.buttonStyle(.normal).keyboardShortcut(.cancelAction)
                Button("Begin") {
                    let order = order
                    request.send(model) { client, confirmed in
                        try await client.startSync(order, confirmed: confirmed)
                        try await model.features.refresh(["syncs"])
                        dismiss()
                    }
                }.buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(!ready || request.busy)
            }
        }
        .font(.reading).tint(Ink.text2).padding(Metrics.edge).frame(width: 560 * Metrics.zoom).background(Ink.ground)
        .fileImporter(isPresented: $picking, allowedContentTypes: [.folder]) { if case .success(let folder) = $0 { local = folder.path(percentEncoded: false).replacing(/\/$/, with: "") } }
        .task(id: order) { await look() }
    }

    /// What would happen at first.
    @ViewBuilder private var outlook: some View {
        if let problem { Text(problem).foregroundStyle(Ink.red).fixedSize(horizontal: false, vertical: true) }
        else if let plan {
            let goes = plan.files?.filter { $0.action == "delete" } ?? []
            VStack(alignment: .leading, spacing: 5) {
                Text(plan.copy == 0 && plan.delete == 0 ? "Both are the same already" : "At first \(plan.copy) \(plan.copy == 1 ? "file is" : "files are") copied\(plan.bytes.map { ", " + $0.size } ?? "")\(plan.delete > 0 ? ", and \(plan.delete) deleted" : "")").foregroundStyle(plan.delete > 0 ? Ink.amber : Ink.text)
                ForEach(goes.prefix(5)) { Text(verbatim: "– " + $0.path).font(.code()).foregroundStyle(Ink.text2).lineLimit(1).truncationMode(.middle) }
                if goes.count > 5 { Text("and \(plan.delete - 5) more").font(.quiet).foregroundStyle(Ink.text3) }
                if let held = plan.held { Text(held).font(.quiet).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true) }
            }
        } else if ready && !planned { Text("Looking what would be copied").foregroundStyle(Ink.text3) }
    }

    private func look() async {
        (plan, problem, planned) = (nil, nil, false)
        guard ready, let client = model.client else { return }
        do {
            try await Task.sleep(for: .milliseconds(600))
            plan = try await client.planSync(order)
        } catch is CancellationError {} catch { if !Task.isCancelled { problem = error.localizedDescription } }
        planned = true
    }
}

/// Two folders held against each other, with a way to bring over what is missing.
struct FolderCompare: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var a: Place
    var b: Place
    @State private var result: Feature.FolderDiff?
    @State private var problem: String?
    @State private var shown = Group.different
    @State private var done: Set<String> = []
    @State private var selected: String?

    private enum Group: Hashable { case different, onlyA, onlyB, same }

    private var entries: [Feature.FolderDiff.Entry] {
        guard let result else { return [] }
        return switch shown { case .different: result.different + (result.unsure ?? []); case .onlyA: result.onlyA; case .onlyB: result.onlyB; case .same: result.same }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(alignment: .firstTextBaseline) {
                VStack(alignment: .leading, spacing: 3) {
                    Text(headline).font(.title)
                    Text(verbatim: "\(a.title): \(a.path)   \(b.title): \(b.path)").font(.code(12)).foregroundStyle(Ink.text2).lineLimit(1).truncationMode(.middle)
                }
                Spacer()
                Button("Close") { dismiss() }.buttonStyle(.normal).keyboardShortcut(.cancelAction)
            }
            .padding(Metrics.edge)
            if let result {
                Switcher(options: [(.different, "Different \(result.counts.different + (result.counts.unsure ?? 0))"), (.onlyA, "Only on \(a.spoken) \(result.counts.onlyA)"), (.onlyB, "Only on \(b.spoken) \(result.counts.onlyB)"), (.same, "The same \(result.counts.same)")], chosen: $shown).padding(.horizontal, Metrics.edge).padding(.bottom, 12)
                Ink.line.frame(height: 1)
                Rows(items: entries, selection: $selected, width: 560) {
                    if entries.isEmpty { Beginning(title: "Nothing here", text: shown == .same ? "No file is the same on both sides" : "Look at the other parts above") { EmptyView() } }
                } cells: { entry in row(entry) }
                if result.more == true { Text("Only the first 5000 are listed").font(.quiet).foregroundStyle(Ink.text3).padding(Metrics.edge) }
            } else if let problem { Text(problem).font(.reading).foregroundStyle(Ink.red).padding(Metrics.edge); Spacer() }
            else { HStack(spacing: 10) { ProgressView().controlSize(.small); Text("Holding them against each other") }.font(.reading).foregroundStyle(Ink.text2).padding(Metrics.edge); Spacer() }
        }
        .frame(width: 760 * Metrics.zoom, height: 540 * Metrics.zoom).background(Ink.ground)
        .task {
            if model.isDemo { result = DemoFeatures().folders; return }
            do { result = try await model.client?.compareFolders((a.server, a.path), (b.server, b.path)) } catch is CancellationError {} catch { problem = error.localizedDescription }
            if let counts = result?.counts, counts.different == 0 { shown = counts.onlyA > 0 ? .onlyA : counts.onlyB > 0 ? .onlyB : .same }
        }
    }

    private var headline: String {
        guard let counts = result?.counts else { return "Comparing two folders" }
        let apart = counts.different + counts.onlyA + counts.onlyB + (counts.unsure ?? 0)
        return apart == 0 ? "Both folders are the same" : apart == 1 ? "One thing is different" : "\(apart) things are different"
    }

    @ViewBuilder private func row(_ entry: Feature.FolderDiff.Entry) -> some View {
        Image(systemName: entry.folder == true ? "folder" : "doc").font(.sized(12)).foregroundStyle(Ink.text3).frame(width: 22)
        Text(verbatim: entry.path).font(.code()).truncationMode(.middle)
        Spacer(minLength: 12)
        Text(size(entry)).foregroundStyle(Ink.text3).monospacedDigit().padding(.trailing, 10)
        if done.contains(entry.path) { Sign(kind: .done).padding(.horizontal, 8) } else {
            if shown != .onlyB && shown != .same { Button("To \(b.spoken)") { bring(entry, from: a, to: b, folder: entry.folder == true || entry.folderA == true) }.buttonStyle(.quiet) }
            if shown != .onlyA && shown != .same { Button("To \(a.spoken)") { bring(entry, from: b, to: a, folder: entry.folder == true || entry.folderB == true) }.buttonStyle(.quiet) }
        }
    }

    private func size(_ entry: Feature.FolderDiff.Entry) -> String {
        if let one = entry.bytesA, let other = entry.bytesB { return one == other ? one.size : "\(one.size) and \(other.size)" }
        return [entry.files.map { $0 == 1 ? "1 file" : "\($0) files" }, entry.bytes?.size].compactMap(\.self).joined(separator: ", ")
    }

    private func bring(_ entry: Feature.FolderDiff.Entry, from: Place, to: Place, folder: Bool) {
        guard let client = model.client else { return }
        model.attempt {
            let id = try await client.copy(from: (from.server, try from.child(entry.path)), to: (to.server, try to.child(entry.path)), isFolder: folder)
            try await model.transfer(id, way: "\(from.title) to \(to.title)", to: to.server)
            done.insert(entry.path)
        }
    }
}
