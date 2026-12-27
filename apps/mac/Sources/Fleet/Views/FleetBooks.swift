// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct FleetBooks: View {
    @Environment(AppModel.self) private var model
    @State private var making = false
    /// Where the playbooks are: looked at once in a while.
    @State private var folders = false
    @State private var picking = false
    @State private var selected: String?

    var body: some View {
        let books = model.books, items = books.library.playbooks
        WorkSplit(beside: making || folders || selected != nil, close: { making = false; folders = false; selected = nil }) {
            VStack(spacing: 0) {
                ForEach(books.asking) { AskBanner(run: $0) }
                LibraryBar {
                    Menu {
                        Button("Add a folder…") { picking = true }
                        Button("Folders") { model.details = true; making = false; selected = nil; folders = true }
                    } label: { Image(systemName: "ellipsis").frame(width: 26, height: 26).contentShape(Rectangle()) }.menuStyle(.button).buttonStyle(.plain).menuIndicator(.hidden).fixedSize().foregroundStyle(Ink.text2).accessibilityLabel("Folders with playbooks")
                    Button("New playbook") { model.details = true; selected = nil; making = true }.buttonStyle(.normal)
                }
                Rows(items: items, selection: $selected, width: 660, open: { books.open($0.path, in: model) }) {
                    Columns {
                        Text("Name").column(240)
                        Text("What it does").column()
                        Text("Last run").column(180, end: true)
                    }
                    if items.isEmpty { Beginning(title: "No playbooks", text: "Add a folder or write a new playbook") { EmptyView() } }
                } cells: { item in row(item) }
            }
        } details: {
            if making { NewBook { making = false } }
            else {
                if let item = items.first(where: { $0.id == selected }) {
                    VStack(alignment: .leading, spacing: 8) {
                        Text(item.title.isEmpty ? item.name : item.title).font(.title)
                        if let about = item.about, !about.isEmpty { Text(about).foregroundStyle(Ink.text2).lineSpacing(2) }
                        if let hosts = item.hosts, !hosts.isEmpty { Text("Usually on \(hosts)").foregroundStyle(Ink.text2) }
                        if let error = item.error { Text(error).foregroundStyle(Ink.red) }
                        Button("Open to run or change it") { books.open(item.path, in: model) }.buttonStyle(.normal).padding(.top, 4)
                    }
                    Part(title: "File") { Text(item.path).font(.code()).textSelection(.enabled) }
                }
                if folders { Part(title: "Folders") {
                    ForEach(books.library.folders) { folder in
                        LibraryFolder(name: folder.name, path: folder.path, error: folder.error, remove: folder.own == true ? nil : { remove(folder.path) })
                    }
                } }
            }
        }
        .onChange(of: selected) { if selected != nil { making = false; folders = false } }
        .fileImporter(isPresented: $picking, allowedContentTypes: [.folder]) { picked in
            if case .success(let folder) = picked { model.attempt { try await model.client?.addBooks(folder.path(percentEncoded: false)); try await books.refresh(["playbooks.library"]) } }
        }
    }

    private func remove(_ path: String) { model.attempt { try await model.client?.removeBooks(path); try await model.books.refresh(["playbooks.library"]) } }

    @ViewBuilder private func row(_ item: Playbook.Library.Entry) -> some View {
        let bad = item.error != nil || ["failed", "error"].contains(item.lastRun?.state ?? "")
        let last = item.lastRun.map { ($0.check ? "Trial" : $0.state.capitalized) + " " + model.ago($0.createdAt) }
        Sign(kind: bad ? .failed : item.lastRun?.state == "running" ? .running : .fine).padding(.trailing, 9)
        Text(item.title.isEmpty ? item.name : item.title).fontWeight(.medium).column(226).help(item.path)
        Text(item.about ?? "").foregroundStyle(Ink.text2).column()
        Text(item.error ?? last ?? "Not run yet").foregroundStyle(bad ? Ink.red : Ink.text3).column(180, end: true)
    }
}

struct AskBanner: View {
    @Environment(AppModel.self) private var model
    var run: Ansible.Run

    var body: some View {
        HStack(spacing: 10) {
            Sign(kind: .warning)
            VStack(alignment: .leading, spacing: 2) {
                Text(run.question?.text ?? "Go on?").fontWeight(.medium)
                Text("\(run.title ?? run.name) · \(model.targets(run.question?.servers ?? run.servers))").foregroundStyle(Ink.text2)
            }
            Spacer(minLength: 4)
            if model.books.run?.id != run.id { Button("Open") { model.books.open(run: run.id, in: model) }.buttonStyle(.quiet) }
            Button("Stop here") { model.books.answer(run, false, in: model) }.buttonStyle(.normal)
            Button("Go on") { model.books.answer(run, true, in: model) }.buttonStyle(model.books.run?.id == run.id ? model.primary : .normal)
        }.padding(.horizontal, Metrics.edge).frame(minHeight: 40).background(Ink.amber.opacity(0.10))
    }
}

private struct NewBook: View {
    @Environment(AppModel.self) private var model
    var close: () -> Void
    @State private var title = ""
    @State private var starter = ""

    var body: some View {
        let starters = model.books.starters, example = starters.first { $0.id == starter }
        VStack(alignment: .leading, spacing: 12) {
            Text("New playbook").font(.title)
            Field(title: "Name") { TextField("Name", text: $title, prompt: Text(example?.title ?? "Name")).typed() }
            Field(title: "Begin with") {
                Choice("Begin with", [("", "Empty playbook")] + starters.map { ($0.id, $0.title) }, $starter)
                Text(example?.about ?? "").foregroundStyle(Ink.text2)
            }
            HStack {
                Button("Create") {
                    let name = title.trimmingCharacters(in: .whitespaces)
                    model.books.create(name.isEmpty ? example?.title ?? "" : name, from: starter, in: model)
                    close()
                }.buttonStyle(model.primary).disabled(title.trimmingCharacters(in: .whitespaces).isEmpty && starter.isEmpty)
                Button("Cancel", action: close).buttonStyle(.quiet).keyboardShortcut(.cancelAction)
            }
        }
    }
}

struct FleetBook: View {
    @Environment(AppModel.self) private var model
    var book: Playbook.Book
    @State private var fileShown = false
    @State private var removing = false
    @State private var selected: UUID?

    var body: some View {
        let books = model.books, results = books.run != nil && !books.steps
        VStack(spacing: 0) {
            Head(text: book.title) {
                Button("All playbooks") { books.close() }.buttonStyle(.quiet).keyboardShortcut(.cancelAction)
                if results {
                    if books.run?.isOver == false, books.run?.state != "asking" { Button("Stop") { books.stop(in: model) }.buttonStyle(.normal) }
                    Button("Steps") { books.steps = true }.buttonStyle(.quiet)
                    if let run = books.run, run.isOver { Button(run.check ? "Run it for real" : "Run it again") { books.steps = true }.buttonStyle(.normal) }
                } else {
                    if books.run != nil { Button("Last run") { books.steps = false }.buttonStyle(.normal) }
                    if !broken { Button("Edit") { books.edit() }.buttonStyle(.normal) }
                    Menu {
                        Button(fileShown ? "Hide file" : "Show file") { fileShown.toggle() }
                        if book.own == true { Button("Delete…", role: .destructive) { removing = true } }
                    } label: { Image(systemName: "ellipsis").frame(width: 14) }
                    .menuStyle(.button).buttonStyle(.normal).menuIndicator(.hidden).fixedSize().accessibilityLabel("More")
                }
            }
            if let error = book.error, !results { Text(error).foregroundStyle(Ink.red).textSelection(.enabled) }
            WorkSplit(tabs: false, beside: !results && !broken) {
                if results, let run = books.run { RunResults(run: run).id(run.id) }
                else if broken { ScrollView { FileRepair(book: book).padding(Metrics.edge) } }
                else if fileShown { ScrollView { Text(book.text ?? "").font(.code()).textSelection(.enabled).padding(Metrics.edge) } }
                else { steps }
            } details: {
                if !broken {
                    Text(book.about ?? "").foregroundStyle(Ink.text2).padding(.bottom, 14)
                    RunForm(book: book)
                    if let step = book.steps.first(where: { $0.id == selected }) {
                        Part(title: step.name) { Text(step.summary ?? step.kind).textSelection(.enabled) }.padding(.top, 16)
                    }
                }
            }
        }
        .confirmationDialog("Delete “\(book.title)”?", isPresented: $removing) { Button("Delete", role: .destructive) { books.remove(in: model) } } message: { Text("The file is removed. What it did on your servers stays.") }
        .confirmationDialog(books.question?.text ?? "", isPresented: Binding(get: { books.question != nil }, set: { if !$0 { books.question = nil } })) {
            if let question = books.question { Button("Run it") { books.start(question.request, in: model) } }
        } message: { Text(model.targets(books.question?.request.servers ?? [])) }
    }

    /// The file cannot be read as a playbook; only its text can be shown.
    private var broken: Bool { book.error != nil && book.steps.isEmpty && book.text?.contains("steps:") == true && book.text?.contains("steps: []") == false }

    private var steps: some View {
        Rows(items: book.steps, selection: $selected, width: 620) {
            Columns { Text("Step").column(240); Text("What it does").column() }
        } cells: { step in
            Text(step.name).fontWeight(.medium).column(240)
            Text(step.summary ?? step.kind).foregroundStyle(Ink.text2).column().help(step.undo == true ? "Can be taken back" : "Cannot be taken back")
        }
    }
}

/// The text of a file that is not a playbook yet, to put it right.
private struct FileRepair: View {
    @Environment(AppModel.self) private var model
    var book: Playbook.Book
    @State private var text = ""

    var body: some View {
        VStack(alignment: .leading, spacing: 18) {
            TextEditor(text: $text).codeField("Playbook file", height: 360)
            HStack(spacing: 16) {
                Button("Save") { model.books.save(text: text, in: model) }.buttonStyle(model.primary).disabled(text == book.text || model.books.saving)
                if let mistake = model.books.mistake { Text(mistake.message).font(.reading).foregroundStyle(Ink.red) }
            }
        }
        .onAppear { text = book.text ?? "" }
    }
}

/// Where it runs and with what.
private struct RunForm: View {
    @Environment(AppModel.self) private var model
    var book: Playbook.Book

    var body: some View {
        @Bindable var books = model.books
        VStack(alignment: .leading, spacing: 12) {
            Field(title: "Where") {
                ServerPicker(chosen: $books.targets)
                Text(model.targets(books.targets.sorted())).foregroundStyle(Ink.text2)
                if books.targets.count > 1 { Text((book.rollout ?? Playbook.Rollout()).words).font(.reading).foregroundStyle(Ink.text3) }
            }
            ForEach(book.inputs ?? [], id: \.name) { input in
                Field(title: input.title) {
                    if let secret = input.secret, !secret.isEmpty { Text("From the secret “\(secret)”").font(.reading).foregroundStyle(Ink.text2) }
                    else if let choices = input.choices, !choices.isEmpty {
                        Choice(input.title, choices.map { ($0, $0) }, value(input))
                    } else { TextField(input.title, text: value(input), prompt: Text(input.default ?? "")).typed() }
                    if let about = input.about, !about.isEmpty { Text(about).font(.quiet).foregroundStyle(Ink.text3) }
                }
            }
            Flow {
                Button("Run") { books.start(trial: false, in: model) }.buttonStyle(model.primary)
                Button("Try without changes") { books.start(trial: true, in: model) }.buttonStyle(.normal)
            }
            .disabled(!books.ready || book.steps.isEmpty).padding(.top, 10)
        }
    }

    private func value(_ input: Playbook.Input) -> Binding<String> {
        let books = model.books
        return Binding(get: { books.inputs[input.name] ?? "" }, set: { books.inputs[input.name] = $0 })
    }
}
