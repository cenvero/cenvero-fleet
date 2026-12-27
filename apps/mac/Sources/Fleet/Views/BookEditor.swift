// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI
import UniformTypeIdentifiers

/// Changes a playbook by picking steps and filling in forms. The file behind it
/// is the daemon's business.
struct BookEditor: View {
    @Environment(AppModel.self) private var model
    @State private var leaving = false
    @State private var warned = false

    var body: some View {
        @Bindable var books = model.books
        if let draft = books.draft {
            VStack(spacing: 0) {
                Head(text: "Edit playbook") {
                    Button("Cancel") { if books.changed { leaving = true } else { books.discard() } }.buttonStyle(.quiet).keyboardShortcut(.cancelAction)
                    Button(books.saving ? "Saving" : "Save") {
                        if draft.comments == true && !warned { warned = true } else { books.save(in: model) }
                    }.buttonStyle(model.primary).keyboardShortcut("s").disabled(books.saving || draft.title.trimmingCharacters(in: .whitespaces).isEmpty)
                }
                if let mistake = books.mistake { Text(mistake.message).foregroundStyle(Ink.red).textSelection(.enabled) }
                WorkSplit(tabs: false, beside: books.settings || books.openStep != nil, close: { (books.openStep, books.settings) = (nil, false) }) {
                    Rows(items: draft.steps, selection: $books.openStep) {
                        Head(text: draft.title, more: draft.steps.count == 1 ? "1 step" : "\(draft.steps.count) steps") {
                            Button("Playbook settings") { (books.openStep, books.settings, model.details) = (nil, true, true) }.buttonStyle(.quiet)
                            AddStep()
                        }
                        if draft.steps.isEmpty { FirstStep() } else { Columns { Text("Step").column(); Text("Kind").column(170) } }
                    } cells: { step in
                        let index = draft.steps.firstIndex { $0.id == step.id } ?? 0
                        StepLine(index: index, step: step)
                    }
                } details: {
                    if let i = draft.steps.firstIndex(where: { $0.id == books.openStep }) {
                        StepForm(index: i, step: draft.steps[i]).id(draft.steps[i].id)
                    } else {
                        Text("Playbook settings").font(.title).padding(.bottom, 12)
                        VStack(alignment: .leading, spacing: 12) {
                            Field(title: "Name") { TextField("Name", text: text(\.title)).typed(); problem(nil, "title") }
                            Field(title: "What it does") { TextField("What it does", text: optional(\.about), prompt: Text("In a sentence, for whoever runs it later"), axis: .vertical).lineLimit(1...5).typed() }
                            RunRules()
                            InputRules()
                        }
                    }
                }
            }
            .confirmationDialog("Leave without saving?", isPresented: $leaving) { Button("Leave", role: .destructive) { books.discard() } } message: { Text("Unsaved changes will be lost") }
            .confirmationDialog("Save it as shown here?", isPresented: $warned) { Button("Save") { books.save(in: model) } } message: { Text("Saving removes the comments from this file") }
        }
    }

    @ViewBuilder private func problem(_ step: Int?, _ field: String) -> some View { Problem(step: step, field: field) }
    private func text(_ key: WritableKeyPath<Playbook.Book, String>) -> Binding<String> { Binding(get: { model.books.draft?[keyPath: key] ?? "" }, set: { model.books.draft?[keyPath: key] = $0 }) }
    private func optional(_ key: WritableKeyPath<Playbook.Book, String?>) -> Binding<String> { Binding(get: { model.books.draft?[keyPath: key] ?? "" }, set: { model.books.draft?[keyPath: key] = $0 }) }
}

/// What the daemon found wrong, right where it is.
private struct Problem: View {
    @Environment(AppModel.self) private var model
    var step: Int?
    var field: String
    var body: some View {
        if let mistake = model.books.mistake, mistake.step == step, mistake.field == field { Text(mistake.message).font(.reading).foregroundStyle(Ink.red).fixedSize(horizontal: false, vertical: true) }
    }
}

/// While there are no steps: everything one can begin with, and what it is for.
private struct FirstStep: View {
    @Environment(AppModel.self) private var model
    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            VStack(alignment: .leading, spacing: 4) {
                Text("What should happen first?").font(.title)
                Text("A playbook does its steps one after the other, on every server you choose. Fleet looks first what is right already and leaves that alone").foregroundStyle(Ink.text2).lineSpacing(2).frame(maxWidth: 560, alignment: .leading).fixedSize(horizontal: false, vertical: true)
            }
            .font(.reading).padding(Metrics.edge).padding(.bottom, 2)
            Ink.line.frame(height: 1)
            ForEach(model.books.catalog.steps) { kind in
                Button { model.details = true; model.books.add(kind) } label: {
                    Line(height: Metrics.tall) {
                        Image(systemName: "plus").font(.sized(11, .semibold)).foregroundStyle(Ink.text3).frame(width: 21, alignment: .leading)
                        VStack(alignment: .leading, spacing: 1) { Text(kind.title).fontWeight(.medium); if let about = kind.about { Text(about).foregroundStyle(Ink.text3) } }
                        Spacer(minLength: 0)
                    }
                }
                .buttonStyle(.plain).accessibilityLabel("Begin with: \(kind.title)")
            }
        }
    }
}

/// The menu with everything a step can be.
private struct AddStep: View {
    @Environment(AppModel.self) private var model
    var body: some View {
        Menu {
            ForEach(model.books.catalog.steps) { kind in
                Button { model.details = true; model.books.add(kind) } label: { Text(kind.title); if let about = kind.about { Text(about) } }
            }
        } label: { Text("Add a step") }
            .menuStyle(.button).buttonStyle(.normal).menuIndicator(.hidden).fixedSize()
    }
}

/// One step: a line that opens into its form.
private struct StepLine: View {
    @Environment(AppModel.self) private var model
    var index: Int
    var step: Playbook.Step
    @State private var over = false

    var body: some View {
        let books = model.books
        HStack(spacing: 0) {
            Sign(kind: books.mistake?.step == index ? .failed : .fine).padding(.trailing, 9)
            Text(step.name.isEmpty ? "Without a name" : step.name).fontWeight(.medium).column()
            Text(books.kind(step.kind)?.title ?? step.kind).foregroundStyle(Ink.text2).column(170)
        }.contentShape(Rectangle()).background(over ? Ink.picked : .clear)
        .draggable(step.id.uuidString)
        .dropDestination(for: String.self) { ids, _ in
            guard let id = ids.first.flatMap(UUID.init) else { return false }
            books.move(id, to: step.id)
            return true
        } isTargeted: { over = $0 }
        .contextMenu {
            Button("Move Up") { books.move(step.id, by: -1) }.disabled(index == 0)
            Button("Move Down") { books.move(step.id, by: 1) }.disabled(index == (books.draft?.steps.count ?? 0) - 1)
            Divider()
            Button("Delete", role: .destructive) { books.delete(step.id) }
        }
        .accessibilityAction(named: "Move up") { books.move(step.id, by: -1) }.accessibilityAction(named: "Move down") { books.move(step.id, by: 1) }
    }
}

/// The fields of a step as the catalog describes them.
private struct StepForm: View {
    @Environment(AppModel.self) private var model
    var index: Int
    var step: Playbook.Step
    @State private var more = false

    var body: some View {
        let kind = model.books.kind(step.kind), options = model.books.catalog.options ?? []
        VStack(alignment: .leading, spacing: 12) {
            if let about = kind?.about { Text(about).font(.reading).foregroundStyle(Ink.text2) }
            Field(title: "Name of the step") { TextField("Name", text: Binding(get: { step.name }, set: { rename($0) })).typed(); Problem(step: index, field: "name") }
            ForEach(shown(kind?.fields ?? [])) { field in control(field, options: false) }
            if !options.isEmpty {
                Button(more ? "Fewer options" : "More options") { more.toggle() }.buttonStyle(.quiet).padding(.leading, -8)
                if more { ForEach(options) { control($0, options: true) } }
            }
            VStack(alignment: .leading, spacing: 8) {
                if let undo = kind?.undo, !undo.isEmpty { Text(undo).font(.reading).foregroundStyle(Ink.text3).fixedSize(horizontal: false, vertical: true) }
                Spacer()
                Button("Delete the step") { model.books.delete(step.id) }.buttonStyle(.danger)
            }
        }
        .frame(maxWidth: 640, alignment: .leading)
        .onAppear { more = !step.options.isEmpty || options.contains { $0.id == model.books.mistake?.field } }
    }

    /// Of fields that exclude each other only the chosen one; of those that need another only when that is filled in.
    private func shown(_ fields: [Playbook.Catalog.Field]) -> [Playbook.Catalog.Field] {
        fields.filter { field in
            if let needs = field.needs, step.fields[needs]?.isEmpty != false, chosen(in: fields, of: needs) != needs { return false }
            guard let group = field.oneOf else { return true }
            return field.id == current(fields, group)
        }
    }
    private func current(_ fields: [Playbook.Catalog.Field], _ group: String) -> String? {
        let members = fields.filter { $0.oneOf == group }
        return (members.first { step.fields[$0.id] != nil } ?? members.first)?.id
    }
    private func chosen(in fields: [Playbook.Catalog.Field], of id: String) -> String? { fields.first { $0.id == id }?.oneOf.flatMap { current(fields, $0) } }

    private func rename(_ name: String) {
        guard let i = model.books.draft?.steps.firstIndex(where: { $0.id == step.id }) else { return }
        // Later steps speak of this one by its name.
        let old = step.name
        model.books.draft?.steps[i].name = name
        for j in (model.books.draft?.steps ?? []).indices {
            if case .list(let names) = model.books.draft?.steps[j].options["if_changed"], names.contains(old) { model.books.draft?.steps[j].options["if_changed"] = .list(names.map { $0 == old ? name : $0 }) }
        }
    }
    private func value(_ id: String, _ options: Bool) -> Playbook.Value? { options ? step.options[id] : step.fields[id] }
    private func set(_ id: String, _ value: Playbook.Value?, _ options: Bool) {
        guard let i = model.books.draft?.steps.firstIndex(where: { $0.id == step.id }) else { return }
        if options { model.books.draft?.steps[i].options[id] = value } else { model.books.draft?.steps[i].fields[id] = value }
    }
    private func text(_ field: Playbook.Catalog.Field, _ options: Bool) -> Binding<String> {
        Binding(get: { value(field.id, options)?.words ?? "" }, set: { typed in
            switch field.kind {
            case "list", "steps": set(field.id, .list(typed.split(separator: ",").map { $0.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty }), options)
            case "number": set(field.id, typed.isEmpty ? nil : Double(typed).map(Playbook.Value.number) ?? .text(typed), options)
            default: set(field.id, typed.isEmpty && field.oneOf == nil ? nil : .text(typed), options)
            }
        })
    }

    @ViewBuilder private func control(_ field: Playbook.Catalog.Field, options: Bool) -> some View {
        VStack(alignment: .leading, spacing: 9) {
            if let group = field.oneOf, !options {
                let members = (model.books.kind(step.kind)?.fields ?? []).filter { $0.oneOf == group }
                Choice("Source", members.map { ($0.id, $0.title) }, Binding(get: { field.id }, set: { next in
                    for member in members { set(member.id, member.id == next ? .text("") : nil, false) }
                }))
            } else if field.kind != "toggle" { Text(field.title).font(.reading).foregroundStyle(Ink.text2) }
            input(field, options)
            if let about = field.about, !about.isEmpty { Text(about).font(.quiet).foregroundStyle(Ink.text3).fixedSize(horizontal: false, vertical: true) }
            Problem(step: index, field: field.id)
        }
    }

    @ViewBuilder private func input(_ field: Playbook.Catalog.Field, _ options: Bool) -> some View {
        switch field.kind {
        case "toggle":
            Toggle(field.title, isOn: Binding(get: { value(field.id, options) == .flag(true) }, set: { set(field.id, $0 ? .flag(true) : nil, options) })).toggleStyle(.switch).font(.reading)
        case "choice":
            let choices = field.choices ?? [], now = Binding(get: { value(field.id, options)?.words ?? field.default?.words ?? choices.first?.id ?? "" }, set: { set(field.id, .text($0), options) })
            Choice(field.title, choices.map { ($0.id, $0.title) }, now)
        case "long", "command":
            TextField(field.title, text: text(field, options), axis: .vertical).textFieldStyle(.plain).font(.code()).lineLimit(field.kind == "long" ? 5...16 : 1...8)
                .padding(8).background(Ink.hover, in: RoundedRectangle(cornerRadius: Metrics.radius))
        case "file": FileField(name: text(field, options))
        case "steps":
            let before = (model.books.draft?.steps.prefix(index) ?? []).map(\.name).filter { !$0.isEmpty }
            let on: [String] = { if case .list(let names) = value(field.id, options) { names } else { [] } }()
            if before.isEmpty { Text("No earlier steps").font(.reading).foregroundStyle(Ink.text3) }
            ForEach(before, id: \.self) { name in
                Toggle(name, isOn: Binding(get: { on.contains(name) }, set: { set(field.id, .list($0 ? on + [name] : on.filter { $0 != name }), options) })).font(.reading)
            }
        case "retry":
            let (times, wait): (Int, String) = { if case .retry(let times, let wait) = value(field.id, options) { (times, wait) } else { (0, "") } }()
            VStack(alignment: .leading, spacing: 8) {
                Stepper(times == 0 ? "Not again" : times == 1 ? "Once more" : "\(times) more times", value: Binding(get: { times }, set: { set(field.id, $0 == 0 ? nil : .retry(times: $0, wait: wait), options) }), in: 0...20).font(.reading)
                if times > 0 { TextField("Wait", text: Binding(get: { wait }, set: { set(field.id, .retry(times: times, wait: $0), options) }), prompt: Text("Wait, such as 5s")).typed().frame(width: 190) }
            }
        default:
            TextField(field.title, text: text(field, options), prompt: Text(Self.hint(field.kind))).typed()
        }
    }

    private static func hint(_ kind: String) -> String {
        switch kind {
        case "duration": "Such as 30s or 5m"
        case "path": "/etc/…"
        case "tags": "Such as role=web"
        case "list": "One, or several with commas"
        default: ""
        }
    }
}

/// A file that belongs to the playbook, brought from this Mac.
private struct FileField: View {
    @Environment(AppModel.self) private var model
    @Binding var name: String
    @State private var picking = false

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(name.isEmpty ? "No file yet" : name).font(.reading).foregroundStyle(name.isEmpty ? Ink.text3 : Ink.text).lineLimit(1).truncationMode(.middle)
            Button(name.isEmpty ? "Choose a file" : "Choose another") { picking = true }.buttonStyle(.normal)
        }
        .fileImporter(isPresented: $picking, allowedContentTypes: [.item]) { picked in
            guard case .success(let file) = picked, let client = model.client, let path = model.books.draft?.path else { return }
            model.attempt { name = try await client.bring(file.path(percentEncoded: false), to: path) }
        }
    }
}

/// In which order the servers get their turn, in words.
private struct RunRules: View {
    @Environment(AppModel.self) private var model

    /// The ways that make sense for most; anything else is said by numbers.
    private enum Way: Hashable, CaseIterable {
        case each, firstThenAll, firstThenQuarter, all, own
        var words: String {
            switch self {
            case .each: "One after the other"
            case .firstThenAll: "One first, then all others"
            case .firstThenQuarter: "One first, then a quarter at a time"
            case .all: "All at once"
            case .own: "Another way"
            }
        }
        var about: String {
            switch self {
            case .each: "The slowest and safest way. The others go on working meanwhile"
            case .firstThenAll: "If something is wrong, it shows on one server and not on all"
            case .firstThenQuarter: "For many servers: three quarters go on working all the time"
            case .all: "Fast, but a mistake is everywhere at once"
            case .own: "As many as you say"
            }
        }
        var numbers: (first: Int?, atOnce: String)? {
            switch self { case .each: (nil, "1"); case .firstThenAll: (1, "100%"); case .firstThenQuarter: (1, "25%"); case .all: (nil, "100%"); case .own: nil }
        }
        init(_ rollout: Playbook.Rollout) {
            let once = rollout.atOnce.map(\.words).flatMap { $0.isEmpty ? nil : $0 } ?? "1", first = rollout.first.flatMap { $0 > 0 ? $0 : nil }
            self = Way.allCases.first { $0.numbers.map { $0.first == first && $0.atOnce == once } ?? false } ?? .own
        }
    }
    @State private var own = false

    var body: some View {
        let books = model.books, rollout = books.draft?.rollout ?? Playbook.Rollout(), way = own ? Way.own : Way(rollout)
        VStack(alignment: .leading, spacing: 12) {
            Text("Where and how it runs").font(.heading).padding(.top, 6)
            Field(title: "On which servers") {
                TextField("Servers", text: Binding(get: { books.draft?.hosts ?? "" }, set: { books.draft?.hosts = $0 }), prompt: Text("Tags, such as role=web")).typed()
                Text("Left empty, you choose them each time").font(.quiet).foregroundStyle(Ink.text3)
                Problem(step: nil, field: "hosts")
            }
            Field(title: "With several servers") {
                Choice("With several servers", Way.allCases.map { ($0, $0.words) }, Binding(get: { way }, set: { new in
                    own = new == .own
                    if let numbers = new.numbers { change { $0.first = numbers.first; $0.atOnce = .text(numbers.atOnce) } }
                }))
                Text(way.about).font(.quiet).foregroundStyle(Ink.text3).fixedSize(horizontal: false, vertical: true)
                if way == .own {
                    Stepper((rollout.first ?? 0) == 0 ? "None goes first" : rollout.first == 1 ? "One goes first" : "\(rollout.first ?? 0) go first", value: Binding(get: { rollout.first ?? 0 }, set: { n in change { $0.first = n == 0 ? nil : n } }), in: 0...50).padding(.top, 4)
                    Switcher(options: [("1", "Then one"), ("25%", "A quarter"), ("50%", "Half"), ("100%", "All")], chosen: Binding(get: { rollout.atOnce.map(\.words).flatMap { $0.isEmpty ? nil : $0 } ?? "1" }, set: { n in change { $0.atOnce = .text(n) } }))
                }
                Problem(step: nil, field: "rollout.at_once")
            }
            Field(title: "If something goes wrong") {
                VStack(alignment: .leading, spacing: 6) {
                    Toggle("Leave the other servers alone", isOn: Binding(get: { rollout.stopAfter == 1 }, set: { on in change { $0.stopAfter = on ? 1 : nil } }))
                    Toggle("Take back what was done on that server", isOn: Binding(get: { books.draft?.onFail == "rollback" }, set: { books.draft?.onFail = $0 ? "rollback" : "stop" }))
                }
                .toggleStyle(.checkbox)
            }
        }
        .font(.reading)
    }

    private func change(_ work: (inout Playbook.Rollout) -> Void) {
        var rollout = model.books.draft?.rollout ?? Playbook.Rollout()
        work(&rollout)
        model.books.draft?.rollout = rollout
    }
}

/// What is asked for before each run.
private struct InputRules: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        let books = model.books, inputs = books.draft?.inputs ?? []
        VStack(alignment: .leading, spacing: 0) {
            Text("What it asks before each run").font(.heading).padding(.top, 6)
            Text("Such as the version to install. In a step, its name in double braces stands for the answer").foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true).padding(.top, 2).padding(.bottom, 12)
            VStack(alignment: .leading, spacing: 16) {
                ForEach(inputs.indices, id: \.self) { i in
                    VStack(alignment: .leading, spacing: 8) {
                        Field(title: "Question") { TextField("Question", text: bind(i, { $0.label ?? $0.name }, { $0.label = $1 }), prompt: Text("Which version?")).typed() }
                        Field(title: "Name in the steps") {
                            TextField("Name", text: bind(i, { $0.name }, { $0.name = $1 }), prompt: Text("version")).typed()
                            if !inputs[i].name.isEmpty { HStack(spacing: 4) { Text(verbatim: "{{\(inputs[i].name)}}").font(.code(12)).foregroundStyle(Ink.text2); CopyValue(text: "{{\(inputs[i].name)}}", label: "Copy what stands for the answer") } }
                        }
                        if books.secrets.isEmpty || inputs[i].secret?.isEmpty != false { Field(title: "Usual answer") { TextField("Usual answer", text: bind(i, { $0.default ?? "" }, { $0.default = $1.isEmpty ? nil : $1; $0.required = $1.isEmpty })).typed() } }
                        if !books.secrets.isEmpty {
                            Field(title: "Or take a stored secret") {
                                Choice("Stored secret", [("", "No, ask me")] + books.secrets.map { ($0, $0) }, bind(i, { $0.secret ?? "" }, { $0.secret = $1.isEmpty ? nil : $1; $0.required = $1.isEmpty && $0.default?.isEmpty != false }))
                            }
                        }
                        Button { books.draft?.inputs?.remove(at: i) } label: { Text("Remove this question") }.buttonStyle(.quiet).padding(.leading, -8)
                    }
                    Problem(step: nil, field: "inputs.\(i).label"); Problem(step: nil, field: "inputs.\(i).name")
                }
                Button { books.draft?.inputs = inputs + [Playbook.Input(name: "value\(inputs.count + 1)", label: "")] } label: { Text("Add a question") }.buttonStyle(.normal)
            }
        }
    }

    private func bind(_ i: Int, _ get: @escaping (Playbook.Input) -> String, _ set: @escaping (inout Playbook.Input, String) -> Void) -> Binding<String> {
        let books = model.books
        return Binding(get: { books.draft?.inputs.flatMap { $0.indices.contains(i) ? get($0[i]) : nil } ?? "" }, set: { typed in
            guard var inputs = books.draft?.inputs, inputs.indices.contains(i) else { return }
            set(&inputs[i], typed)
            books.draft?.inputs = inputs
        })
    }
}
