// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The signs for the kinds of steps.
enum StepKind {
    static func symbol(_ kind: String) -> String {
        ["package": "shippingbox", "service": "gearshape", "file": "doc", "updates": "arrow.down.circle", "restart": "arrow.clockwise", "wait": "clock", "ask": "bubble.left", "command": "bolt"][kind] ?? "circle"
    }
}

/// All of Fleet's own playbooks as cards.
struct FleetBooks: View {
    @Environment(AppModel.self) private var model
    @State private var making = false
    @State private var picking = false

    var body: some View {
        let books = model.books, folders = books.library.folders
        VStack(alignment: .leading, spacing: Metrics.section) {
            ForEach(books.asking) { AskCard(run: $0) }
            ForEach(folders) { folder in
                VStack(alignment: .leading, spacing: 0) {
                    if folders.count > 1 { SectionTitle(folder.name, more: folder.error ?? "").help(folder.path).contextMenu { if folder.own != true { Button("Remove from the library") { remove(folder.path) } } } }
                    Gallery {
                        ForEach(folder.playbooks) { card($0) }
                        if folder.own == true || folders.count == 1 { NewCard(title: "New playbook") { making = true } }
                    }
                }
            }
            Button("Add a folder with playbooks") { picking = true }.buttonStyle(.leads)
        }
        .sheet(isPresented: $making) { NewBook().environment(model) }
        .fileImporter(isPresented: $picking, allowedContentTypes: [.folder]) { picked in
            if case .success(let folder) = picked { model.attempt { try await model.client?.addBooks(folder.path(percentEncoded: false)); try await books.refresh(["playbooks.library"]) } }
        }
    }

    private func remove(_ path: String) { model.attempt { try await model.client?.removeBooks(path); try await model.books.refresh(["playbooks.library"]) } }

    private func card(_ entry: Playbook.Library.Entry) -> some View {
        let bad = entry.error != nil || ["failed", "error"].contains(entry.lastRun?.state)
        let last = entry.error ?? entry.lastRun.map { ($0.state == "asking" ? "Waits for your answer, begun " : $0.state == "running" ? "Running since " : bad ? "Failed " : $0.check ? "Tried " : "Ran ") + model.ago($0.createdAt) } ?? "Not run yet"
        return BookCard(symbols: (entry.kinds ?? []).isEmpty ? ["book.closed"] : (entry.kinds ?? []).map(StepKind.symbol), title: entry.title.isEmpty ? entry.name : entry.title, about: entry.about ?? "", last: last, trouble: bad) { model.books.open(entry.path, in: model) }
            .help(entry.error ?? entry.path)
    }
}

/// A question that a rollout waits for.
struct AskCard: View {
    @Environment(AppModel.self) private var model
    var run: Ansible.Run

    var body: some View {
        HStack(alignment: .center, spacing: 26) {
            StepSign(symbol: "bubble.left", size: 64)
            VStack(alignment: .leading, spacing: 6) {
                Text(run.question?.text ?? "Go on?").font(.title).tracking(-0.45).fixedSize(horizontal: false, vertical: true)
                Text("\(run.title ?? run.name) is done on \((run.question?.servers ?? []).joined(separator: ", ")) and waits for you.").font(.system(size: 16)).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true)
            }
            Spacer(minLength: 20)
            if model.books.run?.id != run.id { Button("Look at it") { model.books.open(run: run.id, in: model) }.buttonStyle(.pill(.bare, 46)) }
            Button("Stop here") { model.books.answer(run, false, in: model) }.buttonStyle(.pill(.soft, 46))
            Button("Go on") { model.books.answer(run, true, in: model) }.buttonStyle(.main)
        }
        .padding(32).background(Ink.accent.opacity(0.10), in: RoundedRectangle(cornerRadius: Metrics.hero, style: .continuous))
    }
}

/// A new playbook: from one that works already, or empty.
private struct NewBook: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var title = ""
    @State private var starter = ""

    var body: some View {
        let starters = model.books.starters
        VStack(alignment: .leading, spacing: 28) {
            Text("New playbook").font(.system(size: 36, weight: .semibold)).tracking(-1.1).accessibilityAddTraits(.isHeader)
            Field(title: "Name") { TextField("Name", text: $title, prompt: Text(starters.first { $0.id == starter }?.title ?? "What does it do?")).typed() }
            Field(title: "Begin with") {
                ScrollView {
                    VStack(spacing: 6) {
                        choice("", "Nothing", "Pick the steps yourself.")
                        ForEach(starters) { choice($0.id, $0.title, $0.about ?? "") }
                    }
                }
                .frame(maxHeight: 380).fixedSize(horizontal: false, vertical: true)
            }
            HStack(spacing: 12) {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction).buttonStyle(.pill(.bare, 46))
                Button("Make it") {
                    let name = title.trimmingCharacters(in: .whitespaces)
                    model.books.create(name.isEmpty ? starters.first { $0.id == starter }?.title ?? "" : name, from: starter, in: model)
                    dismiss()
                }
                .buttonStyle(.main).keyboardShortcut(.defaultAction).disabled(title.trimmingCharacters(in: .whitespaces).isEmpty && starter.isEmpty)
            }
        }
        .padding(44).frame(width: 640).background(Ink.canvas)
    }

    private func choice(_ id: String, _ title: String, _ about: String) -> some View {
        let on = starter == id
        return Button { starter = id } label: {
            HStack(spacing: 18) {
                Image(systemName: on ? "checkmark.circle.fill" : "circle").font(.system(size: 19)).foregroundStyle(on ? Ink.accent : Ink.text3)
                VStack(alignment: .leading, spacing: 3) {
                    Text(title).font(.system(size: 17, weight: .semibold))
                    Text(about).font(.reading).foregroundStyle(Ink.text2).multilineTextAlignment(.leading)
                }
                Spacer(minLength: 0)
            }
            .padding(.horizontal, 20).padding(.vertical, 15).background(on ? Ink.accent.opacity(0.10) : .clear, in: RoundedRectangle(cornerRadius: 18, style: .continuous)).contentShape(Rectangle())
        }
        .buttonStyle(.plain).accessibilityAddTraits(on ? .isSelected : [])
    }
}

/// One of Fleet's own playbooks: its steps as a path, and beside it what a run
/// needs. While it runs, the results take the place of the path.
struct FleetBook: View {
    @Environment(AppModel.self) private var model
    var book: Playbook.Book
    @State private var narrow = false
    @State private var fileShown = false
    @State private var removing = false

    var body: some View {
        let books = model.books, results = books.run != nil && !books.steps
        VStack(alignment: .leading, spacing: 54) {
            PageHeader(title: book.title, subtitle: results ? books.run.map { RunWords.story($0, model.ago($0.createdAt)) } ?? "" : book.about ?? "") {
                if results {
                    if books.run?.isOver == false { Button("Stop") { books.stop(in: model) }.buttonStyle(.pill(.soft, 46)) }
                    Button("Steps") { withAnimation(.smooth) { books.steps = true } }.buttonStyle(.pill(.soft, 46))
                } else {
                    if books.run != nil { Button("Last run") { withAnimation(.smooth) { books.steps = false } }.buttonStyle(.pill(.soft, 46)) }
                    if !broken { Button("Edit") { books.edit() }.buttonStyle(.pill(.soft, 46)) }
                    Menu {
                        Button(fileShown ? "Hide the File" : "Show the File") { fileShown.toggle() }
                        if book.own == true { Divider(); Button("Delete…", role: .destructive) { removing = true } }
                    } label: { Image(systemName: "ellipsis") }.menuStyle(.button).buttonStyle(.pill(.soft, 46)).menuIndicator(.hidden).fixedSize().accessibilityLabel("More")
                }
            }
            if let error = book.error, !results { Text(error).font(.system(size: 17, weight: .medium)).foregroundStyle(book.steps.isEmpty && !broken ? Ink.text2 : Ink.red).fixedSize(horizontal: false, vertical: true) }
            if broken, !results { FileRepair(book: book) } else if results, let run = books.run {
                if run.state == "asking" { AskCard(run: run) }
                RunResults(run: run)
            } else {
                let layout = narrow ? AnyLayout(VStackLayout(alignment: .leading, spacing: 54)) : AnyLayout(HStackLayout(alignment: .top, spacing: 88))
                layout {
                    path.frame(maxWidth: .infinity, alignment: .leading)
                    RunForm(book: book).frame(width: narrow ? nil : 340)
                }
                if fileShown, let text = book.text { Details(text: text) }
            }
        }
        .onGeometryChange(for: Bool.self) { $0.size.width < 820 } action: { narrow = $0 }
        .confirmationDialog("Delete “\(book.title)”?", isPresented: $removing) { Button("Delete", role: .destructive) { books.remove(in: model) } } message: { Text("The file is removed. What it did on your servers stays.") }
        .confirmationDialog(books.question?.text ?? "", isPresented: Binding(get: { books.question != nil }, set: { if !$0 { books.question = nil } })) {
            if let question = books.question { Button("Run it") { books.start(question.request, in: model) } }
        }
    }

    /// The file cannot be read as a playbook; only its text can be shown.
    private var broken: Bool { book.error != nil && book.steps.isEmpty && book.text?.contains("steps:") == true && book.text?.contains("steps: []") == false }

    private var path: some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(book.steps) { step in
                HStack(spacing: 24) {
                    StepSign(symbol: StepKind.symbol(step.kind))
                    VStack(alignment: .leading, spacing: 3) {
                        Text(step.name).font(.heading).tracking(-0.2).lineLimit(1)
                        Text(step.summary ?? "").font(.system(size: 15.5)).foregroundStyle(Ink.text2).lineLimit(2)
                    }
                    Spacer(minLength: 16)
                    if step.undo == true { Text("Can be undone").font(.quiet).foregroundStyle(Ink.text3).fixedSize() }
                }
                .frame(minHeight: 96)
                .background(alignment: .bottomLeading) { if step.id != book.steps.last?.id { Rectangle().fill(Ink.accent.opacity(0.24)).frame(width: 2, height: 40).offset(x: 27, y: 20) } }
            }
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
            TextEditor(text: $text).font(.code(14)).scrollContentBackground(.hidden).padding(20).frame(height: 420).background(Ink.field, in: RoundedRectangle(cornerRadius: Metrics.field, style: .continuous))
            HStack(spacing: 16) {
                Button("Save") { model.books.save(text: text, in: model) }.buttonStyle(.main).disabled(text == book.text || model.books.saving)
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
        VStack(alignment: .leading, spacing: 26) {
            Field(title: "Where") {
                ServerPicker(chosen: $books.targets)
                if books.targets.count > 1 { Text((book.rollout ?? Playbook.Rollout()).words).font(.reading).foregroundStyle(Ink.text3) }
            }
            ForEach(book.inputs ?? [], id: \.name) { input in
                Field(title: input.title) {
                    if let secret = input.secret, !secret.isEmpty { Label("From the secret “\(secret)”", systemImage: "key").font(.reading).foregroundStyle(Ink.text2) }
                    else if let choices = input.choices, !choices.isEmpty {
                        if choices.count < 4 { Switcher(options: choices.map { ($0, $0) }, chosen: value(input)) }
                        else { Picker(input.title, selection: value(input)) { ForEach(choices, id: \.self) { Text($0).tag($0) } }.labelsHidden().controlSize(.extraLarge) }
                    } else { TextField(input.title, text: value(input), prompt: Text(input.default ?? "")).typed() }
                    if let about = input.about, !about.isEmpty { Text(about).font(.quiet).foregroundStyle(Ink.text3) }
                }
            }
            VStack(spacing: 10) {
                Button { books.start(trial: false, in: model) } label: { Label("Run", systemImage: "play.fill").frame(maxWidth: .infinity) }.buttonStyle(.pill(.main, 56))
                Button { books.start(trial: true, in: model) } label: { Text("Try without changes").frame(maxWidth: .infinity) }.buttonStyle(.pill(.bare, 50))
            }
            .disabled(!books.ready || book.steps.isEmpty).padding(.top, 10)
        }
    }

    private func value(_ input: Playbook.Input) -> Binding<String> {
        let books = model.books
        return Binding(get: { books.inputs[input.name] ?? "" }, set: { books.inputs[input.name] = $0 })
    }
}
