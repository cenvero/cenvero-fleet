// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The checks of a server, what is wrong first.
struct HealthPanel: View {
    @Environment(AppModel.self) private var model
    var server: String
    @State private var thorough: Feature.HealthReport.Row?
    @State private var busy = false
    @State private var problem: String?

    var body: some View {
        let row = thorough ?? model.features.health?.servers.first { $0.server == server }
        let checks = (row?.checks ?? []).sorted { (Self.rank($0.state), $0.title) < (Self.rank($1.state), $1.title) }, bad = checks.count { $0.state == "problem" }
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                Head(text: checks.isEmpty ? "Checks" : bad == 0 ? "Everything is fine" : bad == 1 ? "One thing to look at" : "\(bad) things to look at", more: row?.asOf.map { "checked \(model.ago($0))" } ?? "", height: 48) {
                    if busy { ProgressView().controlSize(.small) }
                    Button("Check now") { Task { await look(again: true) } }.buttonStyle(.normal).disabled(busy)
                }
                Ink.line.frame(height: 1)
                if let problem = problem ?? row?.error { Text(problem).font(.reading).foregroundStyle(Ink.red).padding(Metrics.edge) }
                ForEach(checks) { check in
                    Line(height: check.detail == nil ? Metrics.row : Metrics.tall) {
                        Sign(kind: check.state == "ok" ? .done : check.state == "problem" ? .warning : .waiting).padding(.trailing, 9)
                        VStack(alignment: .leading, spacing: 1) { Text(check.title); if let detail = check.detail { Text(detail).foregroundStyle(Ink.text3) } }
                        Spacer(minLength: 12)
                        if let task = check.fix?.task, let offer = model.jobs.offer(task) { Button(offer.title) { model.jobs.ask(task, on: [server], in: model) }.buttonStyle(.normal) }
                    }
                }
            }
        }
        // Again when the list has news about it.
        .task(id: model.features.health?.servers.first { $0.server == server }?.asOf) { await look(again: false) }
    }

    private static func rank(_ state: String) -> Int { state == "problem" ? 0 : state == "unknown" ? 2 : 1 }

    private func look(again: Bool) async {
        guard let client = model.client else { return }
        busy = again
        defer { busy = false }
        do { thorough = try await client.doctor(server, again: again) ?? thorough; problem = nil } catch let error as FleetError where error.code == "unsupported" {
            if again { _ = try? await client.checkHealth(server) }
        } catch is CancellationError {} catch { if again { problem = error.localizedDescription } }
    }
}

/// Files of a server that should stay as they are, and what has changed in them.
struct ChangesPanel: View {
    @Environment(AppModel.self) private var model
    var server: String
    @State private var selected: String?
    @State private var diff: Feature.FileDiff?
    @State private var problem: String?
    @State private var choosing = false
    @State private var request = WorkRequest()

    var body: some View {
        let row = model.features.drift?.servers.first { $0.server == server }, files = (row?.files ?? []).sorted { ($0.isAsItWas ? 1 : 0, $0.path) < ($1.isAsItWas ? 1 : 0, $1.path) }
        VStack(spacing: 0) {
            if files.isEmpty {
                Beginning(title: "No files are watched here", text: "Choose files that should stay as they are, such as those of the web server. Fleet tells you when one changes, shows what changed and can put it back") { Button("Choose files") { choosing = true }.buttonStyle(.strong).disabled(model.client == nil && !model.isDemo) }
            } else {
                Head(text: "Watched files", more: row?.captured.map { "kept as they were \(model.ago($0))" } ?? "", height: 48) {
                    Button("Look now") { model.attempt { try await model.client?.checkFiles(on: server) } }.buttonStyle(.quiet)
                    Button("Choose files") { choosing = true }.buttonStyle(.normal)
                }
                Ink.line.frame(height: 1)
                if let error = row?.error { Text(error).font(.reading).foregroundStyle(Ink.red).padding(Metrics.edge).frame(maxWidth: .infinity, alignment: .leading) }
                Rows(items: files, selection: $selected, width: 420) { EmptyView() } cells: { file in
                    Sign(kind: file.isAsItWas ? .fine : file.state == "unknown" ? .waiting : .warning).padding(.trailing, 9)
                    Text(file.path).font(.code()).truncationMode(.middle)
                    if let link = file.link { Text(verbatim: " → " + link).font(.code()).foregroundStyle(Ink.text3).truncationMode(.middle).help("A link. The file it leads to is watched with it") }
                    Spacer(minLength: 12)
                    Text(Self.words(file, model)).foregroundStyle(file.isAsItWas || file.state == "unknown" ? Ink.text3 : Ink.amber)
                }
                if let file = files.first(where: { $0.path == selected }) {
                    if file.canBeDecided { change(file) } else if file.why != nil || file.contentOnly == true { note(file) }
                }
            }
        }
        .onAppear { selected = files.first { !$0.isAsItWas }?.path }
        .task(id: "\(selected ?? "")\(files.first { $0.path == selected }?.seen?.timeIntervalSince1970 ?? 0)") { await read(files.first { $0.path == selected }) }
        .sheet(isPresented: $choosing) { WatchedFiles(server: server, known: files.map(\.path)).environment(model) }
    }

    private static func words(_ file: Feature.Drift.File, _ model: AppModel) -> String {
        switch file.state {
        case "unchanged": "As it was"
        case "changed": file.why != nil ? "Another user’s link has its place" : file.changes?.count == 1 ? file.changes![0].prefix(1).uppercased() + file.changes![0].dropFirst() : "Changed\(file.seen.map { " " + model.ago($0) } ?? "")"
        case "missing": file.why ?? "Gone"
        default: file.why == nil ? "Not looked at yet" : "Could not be looked at"
        }
    }

    /// For a file about which there is something to know and little to do.
    private func note(_ file: Feature.Drift.File) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Ink.line.frame(height: 1)
            Head(text: file.isAsItWas ? "Only its content is watched" : "Why", height: 48) {
                if file.isAsItWas { Button("Watch all of it") { model.attempt("Its owner and permissions are watched too now") { try await model.client?.acceptFile(file.path, on: server) } }.buttonStyle(.normal) }
            }
            Text(file.why ?? "It was captured by an earlier version of Fleet, without its owner and who may read or change it. So a change of these would not be noticed").font(.reading).foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true).frame(maxWidth: 560, alignment: .leading).padding(.horizontal, Metrics.edge).padding(.bottom, 16)
        }
    }

    private func change(_ file: Feature.Drift.File) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Ink.line.frame(height: 1)
            Head(text: "What has changed", height: 48) {
                Button("It is right like this") { model.attempt("Fleet compares with this version from now on") { try await model.client?.acceptFile(file.path, on: server) } }.buttonStyle(.quiet)
                Button("Put the old one back") {
                    request.send(model) { client, confirmed in
                        let note = try await client.restoreFile(file.path, on: server, confirmed: confirmed)
                        try await model.features.refresh(["guards", "drift"])
                        if let note { if !note.isEmpty { model.say(note) } } else { model.say("It was like that already") }
                    }
                }.buttonStyle(.normal).disabled(request.busy)
            }
            if request.speaks { WorkStatus(request: request).padding(.horizontal, Metrics.edge).padding(.bottom, 8) }
            ForEach(file.changes ?? [], id: \.self) { said in
                HStack(spacing: 9) { Sign(kind: .warning); Text(said.prefix(1).uppercased() + said.dropFirst()).textSelection(.enabled) }.font(.reading).padding(.horizontal, Metrics.edge).padding(.bottom, 8)
            }
            if let problem { Text(problem).font(.reading).foregroundStyle(Ink.red).padding(.horizontal, Metrics.edge).padding(.bottom, 10) }
            else if let text = diff?.diff, diff?.path == file.path { DiffText(diff: text, more: diff?.truncated == true) }
            else if let note = diff?.note ?? file.why, diff?.path == file.path || diff == nil { Text(note).font(.reading).foregroundStyle(Ink.text2).padding(.horizontal, Metrics.edge).padding(.bottom, 14) }
        }
        .frame(maxHeight: 330 * Metrics.zoom, alignment: .top)
    }

    private func read(_ file: Feature.Drift.File?) async {
        guard let file, file.canBeDecided else { diff = nil; return }
        if model.isDemo { diff = DemoFeatures().difference; diff?.path = file.path; return }
        do { diff = try await model.client?.difference(of: file.path, on: server); problem = nil } catch is CancellationError {} catch { problem = error.localizedDescription }
    }
}

/// What was taken away and what was added, line by line. Said by signs, not only
/// by colour.
struct DiffText: View {
    var diff: String
    var more = false

    var body: some View {
        ScrollView([.vertical, .horizontal]) {
            VStack(alignment: .leading, spacing: 0) {
                ForEach(DiffLine.read(diff)) { line in
                    HStack(spacing: 0) {
                        Text(verbatim: line.kind == .added ? "+" : line.kind == .removed ? "–" : " ").foregroundStyle(line.kind == .removed ? Ink.text3 : Ink.text).frame(width: 20)
                        Text(verbatim: line.text.isEmpty ? " " : line.text).strikethrough(line.kind == .removed, color: Ink.text3).foregroundStyle(line.kind == .added ? Ink.text : line.kind == .removed ? Ink.text3 : Ink.text2)
                    }
                    .font(line.kind == .place ? .label : .code()).padding(.vertical, line.kind == .place ? 6 : 1.5).padding(.horizontal, Metrics.edge - 8).frame(maxWidth: .infinity, alignment: .leading)
                    .background(line.kind == .added ? Ink.picked : .clear)
                    .accessibilityLabel("\(line.kind == .added ? "Added: " : line.kind == .removed ? "Removed: " : "")\(line.text)")
                }
                if more { Text("There is more").font(.quiet).foregroundStyle(Ink.text3).padding(Metrics.edge) }
            }
            .textSelection(.enabled).fixedSize(horizontal: true, vertical: true).padding(.bottom, 12)
        }
        .defaultScrollAnchor(.topLeading)
    }
}

/// Chooses the files that are watched on a server.
private struct WatchedFiles: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var server: String
    @State private var paths: [String]
    @State private var path = ""
    @State private var request = WorkRequest()

    private static let usual = ["/etc/ssh/sshd_config", "/etc/fstab", "/etc/hosts", "/etc/crontab", "/etc/sudoers", "/etc/nginx/nginx.conf"]

    init(server: String, known: [String]) { self.server = server; _paths = State(initialValue: known) }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Watched files on \(server)").font(.title)
            Text("Fleet remembers how they look now. If one of them changes later, you see what and can put it back").foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
            HStack(spacing: 8) {
                TextField("File", text: $path, prompt: Text(verbatim: "/etc/nginx/conf.d/shop.conf")).font(.code()).typed().onSubmit(add)
                Button("Add", action: add).buttonStyle(.normal).disabled(!path.hasPrefix("/") && !path.contains(":"))
            }
            let ideas = Self.usual.filter { !paths.contains($0) }
            if !ideas.isEmpty { Flow(spacing: 6) { ForEach(ideas, id: \.self) { idea in Button { paths.append(idea) } label: { Text(verbatim: "+ " + idea) }.buttonStyle(.quiet) } } }
            ScrollView {
                VStack(spacing: 0) {
                    ForEach(paths, id: \.self) { item in
                        HStack { Text(verbatim: item).font(.code()).lineLimit(1).truncationMode(.middle); Spacer(); Button("Remove") { paths.removeAll { $0 == item } }.buttonStyle(.quiet).accessibilityLabel("Remove \(item)") }.frame(height: Metrics.compact)
                    }
                }
            }
            .frame(height: min(220, CGFloat(max(paths.count, 1)) * Metrics.compact))
            WorkStatus(request: request)
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }.buttonStyle(.normal).keyboardShortcut(.cancelAction)
                Button(paths.isEmpty ? "Watch nothing" : "Remember them") {
                    let chosen = paths
                    request.send(model) { client, _ in
                        try await client.watchFiles(chosen, on: server)
                        try await model.features.refresh(["drift"])
                        dismiss()
                    }
                }.buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(request.busy)
            }
        }
        .font(.reading).tint(Ink.text2).padding(Metrics.edge).frame(width: 540 * Metrics.zoom).background(Ink.ground)
    }

    private func add() {
        let new = path.trimmingCharacters(in: .whitespaces)
        if !new.isEmpty, !paths.contains(new) { paths.append(new) }
        path = ""
    }
}
