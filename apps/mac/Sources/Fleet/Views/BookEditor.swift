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
        let books = model.books
        if let draft = books.draft {
            VStack(alignment: .leading, spacing: 54) {
                HStack(alignment: .top, spacing: 32) {
                    VStack(alignment: .leading, spacing: 8) {
                        TextField("Name", text: text(\.title), prompt: Text("What does it do?")).textFieldStyle(.plain).font(.system(size: 48, weight: .semibold))
                        problem(nil, "title")
                        TextField("About", text: optional(\.about), prompt: Text("One sentence about it"), axis: .vertical).textFieldStyle(.plain).font(.system(size: 19)).foregroundStyle(Ink.text2)
                    }
                    HStack(spacing: 12) {
                        Button("Cancel") { if books.changed { leaving = true } else { books.discard() } }.buttonStyle(.pill(.bare, 46)).keyboardShortcut(.cancelAction)
                        Button(books.saving ? "Saving" : "Save") { if draft.comments == true && !warned { warned = true } else { books.save(in: model) } }
                            .buttonStyle(.main).keyboardShortcut("s").disabled(books.saving || draft.title.trimmingCharacters(in: .whitespaces).isEmpty)
                    }
                    .fixedSize()
                }
                if let mistake = books.mistake, mistake.field == nil { Text(mistake.message).font(.system(size: 17, weight: .medium)).foregroundStyle(Ink.red) }
                VStack(alignment: .leading, spacing: 12) {
                    ForEach(Array(draft.steps.enumerated()), id: \.element.id) { index, step in StepCard(index: index, step: step) }
                    AddStep().padding(.top, 14)
                }
                RunRules()
                InputRules()
            }
            .confirmationDialog("Leave without saving?", isPresented: $leaving) { Button("Leave", role: .destructive) { books.discard() } } message: { Text("What you changed is lost.") }
            .confirmationDialog("Save it as shown here?", isPresented: $warned) { Button("Save") { books.save(in: model) } } message: { Text("The file has comments. They are lost, the steps stay.") }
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
        if let mistake = model.books.mistake, mistake.step == step, mistake.field == field { Text(mistake.message).font(.system(size: 15, weight: .medium)).foregroundStyle(Ink.red).fixedSize(horizontal: false, vertical: true) }
    }
}

/// The menu with everything a step can be.
private struct AddStep: View {
    @Environment(AppModel.self) private var model
    var body: some View {
        Menu {
            ForEach(model.books.catalog.steps) { kind in
                Button { model.books.add(kind) } label: { Label(kind.title, systemImage: StepKind.symbol(kind.kind)); if let about = kind.about { Text(about) } }
            }
        } label: { Label("Add a step", systemImage: "plus") }
            .menuStyle(.button).buttonStyle(.pill(.soft, 50)).menuIndicator(.hidden).fixedSize()
    }
}

/// One step: a line that opens into its form.
private struct StepCard: View {
    @Environment(AppModel.self) private var model
    var index: Int
    var step: Playbook.Step
    @State private var over = false

    var body: some View {
        let books = model.books, open = books.openStep == step.id, wrong = books.mistake?.step == index
        VStack(alignment: .leading, spacing: 0) {
            Button { withAnimation(.smooth(duration: 0.28)) { books.openStep = open ? nil : step.id } } label: {
                HStack(spacing: 22) {
                    StepSign(symbol: StepKind.symbol(step.kind), size: 52, tint: wrong ? Ink.red : Ink.accent)
                    VStack(alignment: .leading, spacing: 3) {
                        Text(step.name.isEmpty ? "Without a name" : step.name).font(.heading).tracking(-0.2).lineLimit(1)
                        Text(books.kind(step.kind)?.title ?? step.kind).font(.reading).foregroundStyle(Ink.text2)
                    }
                    Spacer()
                    Image(systemName: "chevron.right").font(.system(size: 14, weight: .semibold)).foregroundStyle(Ink.text3).rotationEffect(.degrees(open ? 90 : 0))
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            if open { StepForm(index: index, step: step).padding(.top, 28).padding(.leading, 74).transition(.opacity) }
        }
        .panel(padding: 22, lifted: open)
        .overlay { if over { RoundedRectangle(cornerRadius: Metrics.tile, style: .continuous).strokeBorder(Ink.accent, lineWidth: 2) } }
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
        VStack(alignment: .leading, spacing: 24) {
            if let about = kind?.about { Text(about).font(.system(size: 16)).foregroundStyle(Ink.text2) }
            Field(title: "Name of the step") { TextField("Name", text: Binding(get: { step.name }, set: { rename($0) })).typed(); Problem(step: index, field: "name") }
            ForEach(shown(kind?.fields ?? [])) { field in control(field, options: false) }
            if !options.isEmpty {
                Button { withAnimation(.smooth(duration: 0.25)) { more.toggle() } } label: { Label(more ? "Fewer options" : "More options", systemImage: more ? "chevron.up" : "chevron.down") }.buttonStyle(.leads)
                if more { ForEach(options) { control($0, options: true) } }
            }
            HStack(spacing: 14) {
                if let undo = kind?.undo, !undo.isEmpty { Label(undo, systemImage: "arrow.uturn.backward").font(.reading).foregroundStyle(Ink.text3).fixedSize(horizontal: false, vertical: true) }
                Spacer()
                Button("Delete the step") { model.books.delete(step.id) }.buttonStyle(.bare)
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
                Switcher(options: members.map { ($0.id, $0.title) }, chosen: Binding(get: { field.id }, set: { next in
                    for member in members { set(member.id, member.id == next ? .text("") : nil, false) }
                }))
            } else if field.kind != "toggle" { Text(field.title).font(.system(size: 15, weight: .medium)).foregroundStyle(Ink.text2) }
            input(field, options)
            if let about = field.about, !about.isEmpty { Text(about).font(.quiet).foregroundStyle(Ink.text3).fixedSize(horizontal: false, vertical: true) }
            Problem(step: index, field: field.id)
        }
    }

    @ViewBuilder private func input(_ field: Playbook.Catalog.Field, _ options: Bool) -> some View {
        switch field.kind {
        case "toggle":
            Toggle(field.title, isOn: Binding(get: { value(field.id, options) == .flag(true) }, set: { set(field.id, $0 ? .flag(true) : nil, options) })).toggleStyle(.switch).font(.system(size: 16))
        case "choice":
            let choices = field.choices ?? [], now = Binding(get: { value(field.id, options)?.words ?? field.default?.words ?? choices.first?.id ?? "" }, set: { set(field.id, .text($0), options) })
            if choices.count < 5 { Switcher(options: choices.map { ($0.id, $0.title) }, chosen: now) }
            else { Picker(field.title, selection: now) { ForEach(choices) { Text($0.title).tag($0.id) } }.labelsHidden().controlSize(.extraLarge) }
        case "long", "command":
            TextField(field.title, text: text(field, options), axis: .vertical).textFieldStyle(.plain).font(.code(14)).lineLimit(field.kind == "long" ? 5...16 : 1...8)
                .padding(18).background(Ink.field, in: RoundedRectangle(cornerRadius: 18, style: .continuous))
        case "file": FileField(name: text(field, options))
        case "steps":
            let before = (model.books.draft?.steps.prefix(index) ?? []).map(\.name).filter { !$0.isEmpty }
            let on: [String] = { if case .list(let names) = value(field.id, options) { names } else { [] } }()
            if before.isEmpty { Text("There is no step before this one.").font(.reading).foregroundStyle(Ink.text3) }
            ForEach(before, id: \.self) { name in
                Toggle(name, isOn: Binding(get: { on.contains(name) }, set: { set(field.id, .list($0 ? on + [name] : on.filter { $0 != name }), options) })).font(.system(size: 16))
            }
        case "retry":
            let (times, wait): (Int, String) = { if case .retry(let times, let wait) = value(field.id, options) { (times, wait) } else { (0, "") } }()
            HStack(spacing: 14) {
                Stepper(times == 0 ? "Not again" : times == 1 ? "Once more" : "\(times) more times", value: Binding(get: { times }, set: { set(field.id, $0 == 0 ? nil : .retry(times: $0, wait: wait), options) }), in: 0...20).font(.system(size: 16))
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
        HStack(spacing: 14) {
            Label(name.isEmpty ? "No file yet" : name, systemImage: "doc").font(.system(size: 16, weight: .medium)).foregroundStyle(name.isEmpty ? Ink.text3 : Ink.text).lineLimit(1).truncationMode(.middle)
            Button(name.isEmpty ? "Choose a file" : "Choose another") { picking = true }.buttonStyle(.soft)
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

    var body: some View {
        let books = model.books, rollout = books.draft?.rollout ?? Playbook.Rollout()
        VStack(alignment: .leading, spacing: 0) {
            SectionTitle("When it runs", more: rollout.words)
            VStack(alignment: .leading, spacing: 24) {
                Field(title: "On which servers") {
                    TextField("Servers", text: Binding(get: { books.draft?.hosts ?? "" }, set: { books.draft?.hosts = $0 }), prompt: Text("By their tags, such as role=web. Empty: choose each time")).typed()
                    Problem(step: nil, field: "hosts")
                }
                Stepper((rollout.first ?? 0) == 0 ? "No server goes ahead" : rollout.first == 1 ? "One server goes ahead" : "\(rollout.first ?? 0) servers go ahead", value: Binding(get: { rollout.first ?? 0 }, set: { n in change { $0.first = n == 0 ? nil : n } }), in: 0...50).font(.system(size: 16))
                Field(title: "Then how many at once") {
                    Switcher(options: [("1", "One"), ("25%", "A quarter"), ("50%", "Half"), ("100%", "All")], chosen: Binding(get: { rollout.atOnce.map(\.words).flatMap { $0.isEmpty ? nil : $0 } ?? "1" }, set: { n in change { $0.atOnce = .text(n) } }))
                    Problem(step: nil, field: "rollout.at_once")
                }
                Toggle("Stop as soon as one server fails", isOn: Binding(get: { rollout.stopAfter == 1 }, set: { on in change { $0.stopAfter = on ? 1 : nil } })).toggleStyle(.switch).font(.system(size: 16))
                Toggle("Take back what was done when a step fails", isOn: Binding(get: { books.draft?.onFail == "rollback" }, set: { books.draft?.onFail = $0 ? "rollback" : "stop" })).toggleStyle(.switch).font(.system(size: 16))
            }
            .frame(maxWidth: 640, alignment: .leading)
        }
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
            SectionTitle("What it asks for", more: inputs.isEmpty ? "Nothing" : "")
            VStack(alignment: .leading, spacing: 16) {
                ForEach(inputs.indices, id: \.self) { i in
                    HStack(alignment: .bottom, spacing: 14) {
                        Field(title: "Question") { TextField("Question", text: bind(i, { $0.label ?? $0.name }, { $0.label = $1 }), prompt: Text("Version")).typed() }
                        Field(title: "Name in the steps") { TextField("Name", text: bind(i, { $0.name }, { $0.name = $1 }), prompt: Text("version")).typed() }
                        if books.secrets.isEmpty || inputs[i].secret?.isEmpty != false { Field(title: "Usually") { TextField("Usually", text: bind(i, { $0.default ?? "" }, { $0.default = $1.isEmpty ? nil : $1; $0.required = $1.isEmpty })).typed() } }
                        if !books.secrets.isEmpty {
                            Field(title: "Secret") {
                                Picker("Secret", selection: bind(i, { $0.secret ?? "" }, { $0.secret = $1.isEmpty ? nil : $1; $0.required = $1.isEmpty && $0.default?.isEmpty != false })) { Text("No").tag(""); ForEach(books.secrets, id: \.self) { Text($0).tag($0) } }.labelsHidden().controlSize(.extraLarge).frame(height: 50)
                            }
                        }
                        Button { books.draft?.inputs?.remove(at: i) } label: { Image(systemName: "xmark") }.buttonStyle(.pill(.bare, 50)).accessibilityLabel("Remove")
                    }
                    Problem(step: nil, field: "inputs.\(i).label"); Problem(step: nil, field: "inputs.\(i).name")
                }
                Button { books.draft?.inputs = inputs + [Playbook.Input(name: "value\(inputs.count + 1)", label: "")] } label: { Label("Ask for something", systemImage: "plus") }.buttonStyle(.pill(.soft, 42))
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
