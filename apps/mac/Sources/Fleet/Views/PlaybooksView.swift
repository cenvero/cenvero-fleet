// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Work that is written down once and done on many servers: Fleet's own
/// playbooks and those of Ansible, side by side.
struct PlaybooksView: View {
    @Environment(AppModel.self) private var model
    @State private var picking = false

    @State private var selected: String?

    var body: some View {
        let books = model.playbooks
        Group {
            if model.kind == .fleet, model.books.draft != nil { BookEditor() }
            else if model.kind == .fleet, let book = model.books.book { FleetBook(book: book) }
            else if model.kind == .ansible, let book = books.playbook { AnsibleBook(playbook: book) }
            else if model.kind == .fleet { FleetBooks() }
            else { ansible }
        }
        .task(id: model.servers.count) { try? await books.refresh(["ansible.status"]) }
        .fileImporter(isPresented: $picking, allowedContentTypes: [.folder]) { if case .success(let folder) = $0 { books.add(folder, in: model) } }
    }

    private var ansible: some View {
        let books = model.playbooks, items = books.library.playbooks
        return WorkSplit {
            VStack(spacing: 0) {
                LibraryBar { Button("Add a folder") { picking = true }.buttonStyle(.normal) }
                if !model.isDemo && !model.features.has("ansible") {
                    Beginning(title: "Ansible unavailable", text: "Update the Fleet controller on this Mac") { Button("Settings") { model.settings() }.buttonStyle(.normal) }
                } else if let status = books.status, !status.ready {
                    InstallAnsible(status: status)
                } else {
                    Rows(items: items, selection: $selected, width: 660, open: { books.choose($0.path, in: model) }) {
                        Columns { Text("Name").column(); Text("Hosts").column(170); Text("Last run").column(210, end: true) }
                        if items.isEmpty { Beginning(title: "No playbooks", text: "Choose the folder that contains your playbooks") {
                            Button("Choose a folder") { picking = true }.buttonStyle(.normal)
                        } }
                    } cells: { book in
                        let failed = ["failed", "error"].contains(book.lastRun?.state ?? "")
                        Sign(kind: failed ? .failed : .fine).padding(.trailing, 9)
                        Text(book.name).fontWeight(.medium).column().help(book.path)
                        Text(hosts(book)).foregroundStyle(Ink.text2).column(170)
                        Text(book.lastRun.map { (failed ? "Failed " : $0.check ? "Tried " : "Ran ") + model.ago($0.createdAt) } ?? "Not run yet")
                            .foregroundStyle(failed ? Ink.red : Ink.text3).column(210, end: true)
                    }
                }
            }
        } details: {
            if let item = items.first(where: { $0.id == selected }) {
                VStack(alignment: .leading, spacing: 8) {
                    Text(item.name).font(.title)
                    if !hosts(item).isEmpty { Text("Written for \(hosts(item))").foregroundStyle(Ink.text2) }
                    Button("Open to run it") { books.choose(item.path, in: model) }.buttonStyle(.normal).padding(.top, 4)
                }
                Part(title: "File") { Text(item.path).font(.code()).textSelection(.enabled) }
            }
            Part(title: "Folders") {
                ForEach(books.library.folders) { folder in
                    LibraryFolder(name: folder.name, path: folder.path, error: folder.error) {
                        model.attempt { try await model.client?.removeLibrary(folder.path); try await books.refresh(["ansible.library"]) }
                    }
                }
            }
        }.onAppear { selected = items.first?.id }
    }

    private func hosts(_ book: Ansible.Library.Entry) -> String {
        Set(book.plays.map(\.hosts)).subtracting([""]).sorted().joined(separator: ", ")
    }
}

struct LibraryBar<Actions: View>: View {
    @Environment(AppModel.self) private var model
    @ViewBuilder var actions: Actions
    var body: some View {
        @Bindable var model = model
        HStack(spacing: 8) {
            if model.bothKinds {
                Switcher(options: [(AppModel.Kind.fleet, "Fleet"), (.ansible, "Ansible")], chosen: $model.remembered)
            }
            Spacer()
            actions
        }.padding(.horizontal, Metrics.edge).frame(height: 48 * Metrics.zoom)
    }
}

struct LibraryFolder: View {
    var name, path: String
    var error: String?
    var remove: (() -> Void)?
    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack {
                Text(name).lineLimit(1)
                Spacer()
                if let remove { Button("Remove", action: remove).buttonStyle(.quiet).accessibilityLabel("Remove \(name) from the library") }
            }
            Text(path).font(.code()).foregroundStyle(Ink.text3).textSelection(.enabled)
            if let error { Text(error).foregroundStyle(Ink.red) }
        }.padding(.bottom, 8)
    }
}

private struct AnsibleBook: View {
    @Environment(AppModel.self) private var model
    var playbook: Ansible.Library.Entry

    var body: some View {
        @Bindable var books = model.playbooks
        VStack(spacing: 0) {
            Head(text: playbook.name) { Button("All playbooks") { books.close() }.buttonStyle(.quiet).keyboardShortcut(.cancelAction) }
            WorkSplit(tabs: false) {
                if let run = books.run { RunResults(run: run).id(run.id) }
                else {
                    ScrollView {
                        VStack(spacing: 0) {
                            Columns { Text("Play").column(); Text("Hosts").column(180) }
                            ForEach(Array(playbook.plays.enumerated()), id: \.offset) { _, play in
                                Line { Text(play.name).column(); Text(play.hosts).foregroundStyle(Ink.text2).column(180) }
                            }
                        }
                    }
                }
            } details: {
                VStack(alignment: .leading, spacing: 12) {
                    Field(title: "Where") { ServerPicker(chosen: $books.targets) }
                    Text(model.targets(books.targets.sorted())).foregroundStyle(Ink.text2)
                    Toggle("As root", isOn: $books.asRoot)
                    if books.run?.state == "running" {
                        Button("Stop") { books.stop(in: model) }.buttonStyle(.normal)
                    } else if books.run?.state != "waiting" {
                        Flow {
                            Button("Run") { books.start(trial: false, in: model) }.buttonStyle(model.primary)
                            Button("Try without changes") { books.start(trial: true, in: model) }.buttonStyle(.normal)
                        }.disabled(books.targets.isEmpty)
                    }
                    if !books.runs.isEmpty {
                        Part(title: "Runs") {
                            ForEach(books.runs) { run in
                                Button { books.open(run.id, in: model) } label: { Fact(name: run.state.capitalized, value: model.ago(run.createdAt)) }.buttonStyle(.plain)
                            }
                        }
                    }
                }
            }
        }
        .confirmationDialog(books.question?.text ?? "", isPresented: Binding(get: { books.question != nil }, set: { if !$0 { books.question = nil } })) {
            if let question = books.question { Button("Run it") { books.start(question.request, in: model) } }
        } message: { Text(model.targets(books.question?.request.servers ?? [])) }
    }
}

/// How a run went, in a sentence.
enum RunWords {
    static func story(_ run: Ansible.Run, _ when: String) -> String {
        let kind = run.check ? "Trial run" : "Run"
        let bad = run.recap.filter { ["failed", "unreachable"].contains($0.status) }.count
        return switch run.state {
        case "running": run.currentTask.map { "Running \($0)" } ?? "\(kind) in progress"
        case "waiting": "Waits for approval"
        case "interrupted": "\(kind) \(when), broken off when Fleet stopped"
        case "asking": "Waits for your answer"
        case "succeeded": run.recap.contains { $0.changed > 0 } ? "\(kind) \(when). Everything worked" : "\(kind) \(when). Nothing had to change"
        case "failed": "\(kind) \(when). " + (run.servers.count == 1 ? "It failed on \(run.servers[0])." : "\(run.servers.count - bad) of \(run.servers.count) servers finished.")
            + (run.tasks.contains { $0.results?.contains { $0.undo?.status == "undone" } == true } ? " What had been done was taken back." : "")
        case "canceled": run.error ?? "\(kind) \(when), stopped"
        default: run.error ?? "\(kind) \(when) did not work"
        }
    }
}


/// What became of a step on a server.
private enum Mark: CaseIterable {
    case failed, allowed, asking, running, back, changed, same, skipped, waiting, never

    init(_ task: Ansible.Task, _ result: Ansible.Result?, in run: Ansible.Run) {
        guard let result else {
            self = run.isOver ? .never : run.title == nil && task.id == run.tasks.last?.id ? .running : .waiting
            return
        }
        switch (result.undo?.status, result.status) {
        case ("failed", _): self = .failed
        case ("undone", _): self = .back
        case (_, "failed"), (_, "unreachable"): self = result.ignored == true ? .allowed : .failed
        case (_, "running"): self = task.action == "ask" ? .asking : .running
        case (_, "changed"): self = .changed
        case (_, "skipped"): self = .skipped
        case (_, "pending"): self = .waiting
        default: self = .same
        }
    }

    func words(_ trial: Bool) -> String {
        switch self {
        case .failed: "Failed"
        case .allowed: "Failed, which is allowed"
        case .asking: "Waits for your answer"
        case .running: "Going on"
        case .back: "Taken back"
        case .changed: trial ? "Would change" : "Changed"
        case .same: "Was right already"
        case .skipped: "Skipped"
        case .waiting: "Not yet"
        case .never: "Not reached"
        }
    }

    @ViewBuilder var sign: some View {
        switch self {
        case .failed: Sign(kind: .failed)
        case .allowed, .asking: Sign(kind: .warning)
        case .running: Sign(kind: .running)
        case .changed: Sign(kind: .done)
        case .same: Sign(kind: .fine)
        case .waiting: Sign(kind: .waiting)
        case .back: Image(systemName: "arrow.uturn.backward").font(.sized(10, .semibold)).foregroundStyle(Ink.text2).frame(width: 12, height: 12).accessibilityHidden(true)
        case .skipped, .never: Capsule().fill(Ink.text3.opacity(0.6)).frame(width: 8, height: 1.5).frame(width: 12, height: 12).accessibilityHidden(true)
        }
    }
}

/// The steps of a run from top to bottom and its servers from left to right, so
/// that one sees at once where it stopped.
struct RunResults: View {
    @Environment(AppModel.self) private var model
    var run: Ansible.Run
    @State private var step: Int?
    @State private var server: String?
    /// More servers than this are counted instead of having a column each.
    private static let most = 8

    private func results(_ task: Ansible.Task) -> [String: Ansible.Result] {
        Dictionary((task.results ?? []).map { ($0.server, $0) }, uniquingKeysWith: { $1 })
    }

    private func name(_ task: Ansible.Task) -> String { task.name.isEmpty ? task.action ?? "Step" : task.name }

    var body: some View {
        let wide = run.servers.count > 1 && run.servers.count <= Self.most
        VStack(spacing: 0) {
            if run.state == "waiting" { waiting }
            if run.state == "asking" { AskBanner(run: run) }
            Head(RunWords.story(run, model.ago(run.createdAt)))
            if let error = run.error { Text(error).foregroundStyle(Ink.red).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading).padding(.horizontal, Metrics.edge).padding(.bottom, 10) }
            if wide { legend }
            Rows(items: run.tasks, selection: $step, width: wide ? 220 + 96 * CGFloat(run.servers.count) : 540) {
                Columns {
                    Text("Step").column()
                    if wide { ForEach(run.servers, id: \.self) { Text($0).truncationMode(.middle).help(model.target($0)).padding(.horizontal, 4).frame(width: 96 * Metrics.zoom) } }
                    else if run.servers.count == 1 { Text("State").column(190); Text("Time").column(90, end: true) }
                    else { Text("Servers").column(300) }
                }
            } cells: { task in
                let found = results(task)
                Text(name(task)).column()
                if wide { ForEach(run.servers, id: \.self) { cell(task, $0, found[$0]) } }
                else if run.servers.count == 1 { single(task, found[run.servers[0]]) }
                else { counts(task, found) }
            }
            if let task = run.tasks.first(where: { $0.id == step }) { chosen(task) }
        }
        .onAppear(perform: begin)
    }

    /// Opens what went wrong first.
    private func begin() {
        for task in run.tasks {
            let found = results(task)
            if let bad = run.servers.first(where: { Mark(task, found[$0], in: run) == .failed }) { (step, server) = (task.id, bad); return }
        }
    }

    private var legend: some View {
        let seen = Set(run.tasks.flatMap { task in let found = results(task); return run.servers.map { Mark(task, found[$0], in: run) } })
        return Flow(spacing: 16) {
            ForEach(Mark.allCases.filter(seen.contains), id: \.self) { mark in
                HStack(spacing: 6) { mark.sign; Text(mark.words(run.check)) }
            }
        }
        .font(.quiet).foregroundStyle(Ink.text2).frame(maxWidth: .infinity, alignment: .leading).padding(.horizontal, Metrics.edge).padding(.bottom, 10)
    }

    private func cell(_ task: Ansible.Task, _ name: String, _ result: Ansible.Result?) -> some View {
        let mark = Mark(task, result, in: run)
        return Button { step = task.id; server = name; model.details = true } label: {
            mark.sign.frame(width: 96 * Metrics.zoom, height: Metrics.row - 10).background(step == task.id && server == name ? Ink.track : .clear, in: RoundedRectangle(cornerRadius: 6)).contentShape(Rectangle())
        }
        .buttonStyle(.plain).help("\(self.name(task)) on \(name): \(mark.words(run.check))").accessibilityLabel("\(name): \(mark.words(run.check))")
    }

    @ViewBuilder private func single(_ task: Ansible.Task, _ result: Ansible.Result?) -> some View {
        let mark = Mark(task, result, in: run)
        HStack(spacing: 8) { mark.sign; Text(mark.words(run.check)).foregroundStyle(mark == .failed ? Ink.red : Ink.text2) }.column(190)
        Text(result?.durationMs.map(Self.time) ?? "").foregroundStyle(Ink.text3).column(90, end: true)
    }

    private func counts(_ task: Ansible.Task, _ found: [String: Ansible.Result]) -> some View {
        let marks = run.servers.reduce(into: [Mark: Int]()) { $0[Mark(task, found[$1], in: run), default: 0] += 1 }
        return HStack(spacing: 14) {
            ForEach(Mark.allCases.filter { marks[$0] != nil }, id: \.self) { mark in
                HStack(spacing: 5) { mark.sign; Text("\(marks[mark] ?? 0)").foregroundStyle(mark == .failed ? Ink.red : Ink.text2) }.help("\(mark.words(run.check)): \(marks[mark] ?? 0)").accessibilityElement().accessibilityLabel("\(mark.words(run.check)): \(marks[mark] ?? 0)")
            }
        }
        .column(300)
    }

    private static func time(_ ms: Int) -> String { ms < 1000 ? "\(ms) ms" : ms < 60_000 ? "\((Double(ms) / 1000).formatted(.number.precision(.fractionLength(1)))) s" : "\(ms / 60_000) min \(ms / 1000 % 60) s" }

    /// The step that is picked, on one server.
    @ViewBuilder private func chosen(_ task: Ansible.Task) -> some View {
        let found = results(task)
        // Those that need a look come first.
        let there = run.servers.filter { found[$0] != nil }.map { ($0, Mark(task, found[$0], in: run)) }.sorted { Self.rank($0.1) < Self.rank($1.1) }.map(\.0)
        let one = server.flatMap { found[$0] == nil ? nil : $0 } ?? there.first
        if let one, let result = found[one] {
            Ink.line.frame(height: 1)
            ScrollView {
                VStack(alignment: .leading, spacing: 10) {
                    if there.count > 1 {
                        Picker("Server", selection: Binding(get: { one }, set: { server = $0 })) { ForEach(there, id: \.self) { Text(model.target($0)).tag($0) } }.labelsHidden().fixedSize()
                    }
                    details(task, result)
                }
                .padding(Metrics.edge)
            }
            .frame(maxHeight: 230 * Metrics.zoom)
        }
    }

    private static func rank(_ mark: Mark) -> Int { Mark.allCases.firstIndex(of: mark) ?? 0 }

    private func details(_ task: Ansible.Task, _ result: Ansible.Result) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("\(name(task)) · \(model.target(result.server))").font(.heading)
            if result.hidden == true { Text("The playbook keeps this result secret").foregroundStyle(Ink.text3) }
            else {
                if let message = result.message { Text(message).textSelection(.enabled) }
                if let undo = result.undo { Text(undo.message ?? undo.status.capitalized).foregroundStyle(undo.status == "failed" ? Ink.red : Ink.text2) }
                if let diff = result.diff { Text(verbatim: diff).font(.code()).textSelection(.enabled) }
                let said = [result.stdout, result.stderr].compactMap(\.self).joined(separator: "\n")
                if !said.isEmpty { DisclosureGroup("Details") { Text(verbatim: said).font(.code()).textSelection(.enabled) } }
            }
            HStack {
                Button("Activity") { model.show(.activity) }
                Button("Open \(result.server)") { model.open(result.server) }
                if result.status == "unreachable" { Button("Reconnect") { model.reconnect(result.server) } }
            }.buttonStyle(.normal)
        }.frame(maxWidth: .infinity, alignment: .leading)
    }

    private var waiting: some View {
        HStack(spacing: 8) {
            Sign(kind: .warning)
            Text("\(Wording.who(run.requestedBy)) asks to run on \(model.targets(run.servers))")
            Spacer()
            Button("Reject") { decide(false) }.buttonStyle(.normal)
            Button("Approve") { decide(true) }.buttonStyle(model.primary)
        }.padding(.horizontal, Metrics.edge).frame(minHeight: 40).background(Ink.amber.opacity(0.10))
    }

    private func decide(_ yes: Bool) {
        model.attempt {
            if model.kind == .fleet { try await model.client?.decideBook(run.id, approve: yes) }
            else { try await model.client?.decidePlaybook(run.id, approve: yes); model.playbooks.open(run.id, in: model) }
        }
    }
}

private struct InstallAnsible: View {
    @Environment(AppModel.self) private var model
    var status: Ansible.Status

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                if status.install.state == "running" {
                    Head(text: "Installing Ansible") { Sign(kind: .running) }
                    DisclosureGroup("Details") { Text(status.install.log.joined(separator: "\n")).font(.code()).textSelection(.enabled) }.padding(Metrics.edge)
                } else {
                    ForEach(status.checks) { check in
                        let words = check.words(installable: status.installable)
                        Line {
                            Sign(kind: check.ok ? .done : .waiting).padding(.trailing, 9)
                            Text(words.title)
                        }
                        if let more = words.more { Text(more).foregroundStyle(Ink.text2).textSelection(.enabled).padding(.horizontal, Metrics.edge) }
                    }
                    if let error = status.install.error { Text(error).foregroundStyle(Ink.red).textSelection(.enabled).padding(Metrics.edge) }
                    if status.supported && status.installable {
                        Button("Install Ansible") { model.playbooks.install(in: model) }.buttonStyle(model.primary).padding(Metrics.edge)
                    }
                }
                Text("Ansible is a trademark of Red Hat, Inc. Fleet is not affiliated with it.").font(.quiet).foregroundStyle(Ink.text3).padding(Metrics.edge)
            }
        }
    }
}
