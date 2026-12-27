// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Fleet's own playbooks: the one that is open, its run, and what is being
/// changed in it.
@Observable
final class BookModel {
    private(set) var library = Playbook.Library()
    private(set) var book: Playbook.Book?
    private(set) var catalog = Playbook.Catalog()
    private(set) var starters: [Playbook.Starter] = []
    private(set) var secrets: [String] = []
    private let watch = RunWatch(stream: "/api/app/playbooks/run/stream")
    var run: Ansible.Run? { watch.run }
    /// The steps are shown again although there is a run.
    var steps = false
    var targets: Set<String> = []
    var inputs: [String: String] = [:]
    /// The run waits for a yes to this.
    var question: (text: String, request: Playbook.Request)?
    /// Runs in which somebody is asked something, whichever playbook is open.
    private(set) var asking: [Ansible.Run] = []

    /// What is being edited; nil while the playbook is only looked at.
    var draft: Playbook.Book?
    var openStep: UUID? { didSet { if openStep != nil { settings = false } } }
    /// Whether what goes for the whole playbook stands beside its steps.
    var settings = false
    private(set) var mistake: FleetError?
    private(set) var saving = false
    var changed: Bool { draft.map { $0 != book } ?? false }

    @ObservationIgnored var client: FleetClient?

    func show(library: Playbook.Library, book: Playbook.Book?, catalog: Playbook.Catalog, run: Ansible.Run?) {
        (self.library, self.catalog) = (library, catalog)
        if let book { take(book) } else { close() }
        watch.show(run)
    }

    /// Reads what changed; topics as in the daemon's events.
    func refresh(_ topics: Set<String>) async throws {
        guard let client else { return }
        if topics.contains("playbooks.library") || topics.contains("playbooks.runs") { library = try await client.books() }
        if topics.contains("playbooks.library"), catalog.steps.isEmpty {
            catalog = try await client.bookCatalog()
            starters = try await client.bookStarters()
            secrets = (try? await client.secretNames()) ?? []
        }
        if topics.contains("playbooks.runs") {
            asking = try await client.bookRuns(of: nil).filter { $0.state == "asking" }
            if let book, run == nil { try await last(of: book) }
        }
        // Another program may have changed the file.
        if topics.contains("playbooks.library"), let path = book?.path, draft == nil, let now = try? await client.book(path), now.digest != book?.digest { take(now, keeping: true) }
    }

    func open(_ path: String, in model: AppModel) {
        guard let client else { return }
        model.attempt {
            let book = try await client.book(path)
            self.take(book)
            self.watch.show(nil)
            try await self.last(of: book)
        }
    }

    func open(run id: String, in model: AppModel) {
        guard let client else { return }
        model.attempt {
            let run = try await client.bookRun(id)
            if self.book?.path != run.playbook, let book = try? await client.book(run.playbook) { self.take(book) }
            self.steps = false
            self.watch.show(run, client)
        }
    }

    func close() { (book, draft, mistake, openStep, steps, settings) = (nil, nil, nil, nil, false, false); watch.show(nil) }

    private func take(_ book: Playbook.Book, keeping: Bool = false) {
        self.book = book
        (draft, mistake, openStep, settings) = (nil, nil, nil, false)
        if !keeping { targets = Set(book.servers ?? []); steps = false }
        var values: [String: String] = [:]
        for input in book.inputs ?? [] where input.secret?.isEmpty != false { values[input.name] = keeping ? inputs[input.name] ?? input.default ?? "" : input.default ?? "" }
        inputs = values
    }

    private func last(of book: Playbook.Book) async throws {
        guard let client, let path = book.path, let last = try await client.bookRuns(of: path).first else { return }
        let run = try await client.bookRun(last.id)
        guard self.book?.path == path, self.run == nil else { return } // another one was opened meanwhile
        // A run that is long over is history; the steps come first then.
        steps = run.isOver
        watch.show(run, client)
    }

    // MARK: Running

    /// Everything that has to be filled in is.
    var ready: Bool {
        book?.error == nil && !targets.isEmpty && (book?.inputs ?? []).allSatisfy { input in input.secret?.isEmpty == false || input.required == false || (input.default?.isEmpty == false) || inputs[input.name]?.isEmpty == false }
    }

    func start(trial: Bool, in model: AppModel) {
        guard let path = book?.path else { return }
        var request = Playbook.Request(playbook: path, servers: targets.sorted(), inputs: inputs)
        request.check = trial
        start(request, in: model)
    }

    func start(_ request: Playbook.Request, in model: AppModel) {
        guard let client else { return }
        model.attempt {
            do {
                self.watch.show(try await client.start(request), client)
                self.steps = false
            } catch let error as FleetError where error.code == "confirm-required" {
                var confirmed = request
                confirmed.confirm = true
                self.question = (error.message, confirmed)
            }
        }
    }

    func stop(in model: AppModel) {
        guard let client, let run else { return }
        model.attempt { try await client.cancelBook(run.id) }
    }

    func answer(_ run: Ansible.Run, _ yes: Bool, in model: AppModel) {
        guard let client else { return }
        model.attempt {
            try await client.answerBook(run.id, yes)
            self.asking.removeAll { $0.id == run.id }
        }
    }

    // MARK: Editing

    func edit() { (draft, mistake, openStep, settings) = (book, nil, nil, false) }
    func discard() { (draft, mistake, openStep, settings) = (nil, nil, nil, false) }

    func create(_ title: String, from starter: String, in model: AppModel) {
        guard let client else { return }
        model.attempt {
            let made = try await client.newBook(title, from: starter)
            self.library = try await client.books()
            self.watch.show(nil)
            self.take(made)
            if made.steps.isEmpty || starter.isEmpty { self.edit() }
        }
    }

    func save(in model: AppModel) {
        guard let client, let draft, !saving else { return }
        (saving, mistake) = (true, nil)
        Task {
            defer { saving = false }
            do {
                let kept = targets
                take(try await client.save(draft), keeping: true)
                targets = kept
                library = try await client.books()
                model.say("Saved")
            } catch let error as FleetError where error.code == "bad-playbook" {
                mistake = error
                if let step = error.step, draft.steps.indices.contains(step) { openStep = draft.steps[step].id } else { (openStep, settings) = (nil, true) }
            } catch { model.report(error) }
        }
    }

    /// Saves the file itself, when it is one that the editor cannot read.
    func save(text: String, in model: AppModel) {
        guard let client, let book, !saving else { return }
        (saving, mistake) = (true, nil)
        Task {
            defer { saving = false }
            do {
                take(try await client.save(text, of: book), keeping: true)
                library = try await client.books()
                model.say("Saved")
            } catch let error as FleetError where error.code == "bad-playbook" { mistake = error
            } catch { model.report(error) }
        }
    }

    func remove(in model: AppModel) {
        guard let client, let path = book?.path else { return }
        model.attempt("The playbook is gone") {
            try await client.removeBook(path)
            self.close()
            self.library = try await client.books()
        }
    }

    func kind(_ id: String) -> Playbook.Catalog.Kind? { catalog.steps.first { $0.kind == id } }

    func add(_ kind: Playbook.Catalog.Kind) {
        var fields: [String: Playbook.Value] = [:]
        for field in kind.fields { if let value = field.default { fields[field.id] = value } }
        let step = Playbook.Step(name: kind.title, kind: kind.kind, fields: fields)
        draft?.steps.append(step); openStep = step.id
    }

    /// Moves a step to the place of another one.
    func move(_ id: UUID, to target: UUID) {
        guard var steps = draft?.steps, let from = steps.firstIndex(where: { $0.id == id }), let to = steps.firstIndex(where: { $0.id == target }), from != to else { return }
        steps.insert(steps.remove(at: from), at: to)
        draft?.steps = steps
    }
    func move(_ id: UUID, by places: Int) {
        guard let steps = draft?.steps, let from = steps.firstIndex(where: { $0.id == id }), steps.indices.contains(from + places) else { return }
        move(id, to: steps[from + places].id)
    }
    func delete(_ id: UUID) { draft?.steps.removeAll { $0.id == id } }
}
