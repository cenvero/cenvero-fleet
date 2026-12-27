// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// A group while it is made or changed.
struct GroupDraft: Identifiable {
    let id = UUID()
    /// Its name so far; nil for a new one.
    var was: String?
    var servers: Set<String> = []
}

extension AppModel {
    /// The groups somebody has made, with the tag behind each.
    var grouped: [(name: String, tag: GroupTag, servers: [Server])] {
        groups.compactMap { name in
            let members = servers.filter { $0.group == name }
            return members.lazy.compactMap { GroupTag($0.tags) }.first.map { (name, $0, members) }
        }
    }

    func newGroup(with servers: [String] = []) { grouping = GroupDraft(servers: Set(servers)) }
    func editGroup(_ name: String) { grouping = GroupDraft(was: name, servers: Set(servers.filter { $0.group == name }.map(\.name))) }

    /// Puts servers into a group that is there, or into none.
    func move(_ names: [String], to group: String?) {
        let known = grouped
        if let group, let tag = known.first(where: { $0.name == group })?.tag {
            let members = Set(servers.filter { $0.group == group }.map(\.name)).union(names)
            retag(tag.changes(in: servers, was: nil, members: members), "\(names.count == 1 ? names[0] : "\(names.count) servers") in \(group)")
        } else {
            retag(servers.filter { names.contains($0.name) }.reduce(into: [:]) { all, server in
                let tags = GroupTag.keys.filter { server.tags[$0]?.isEmpty == false }
                if !tags.isEmpty { all[server.name] = Dictionary(uniqueKeysWithValues: tags.map { ($0, "") }) }
            }, names.count == 1 ? "\(names[0]) is in no group" : "\(names.count) servers are in no group")
        }
    }

    /// Changes tags, those of each server at once, and then does what comes next.
    func retag(_ changes: [String: [String: String]], _ done: String, then next: @escaping @MainActor () -> Void = {}) {
        guard !changes.isEmpty else { return next() }
        if isDemo {
            for i in servers.indices { if let change = changes[servers[i].name] { servers[i].retag(change) } }
            say(done)
            return next()
        }
        guard let client else { return }
        attempt(done) { [self] in
            for (tags, names) in Dictionary(grouping: changes, by: \.value).mapValues({ $0.map(\.key).sorted() }) { try await client.setTags(tags, on: names) }
            try await reread()
            next()
        }
    }
}

/// Makes a group, or changes its name and who belongs to it.
struct GroupEditor: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var draft: GroupDraft
    @State private var name: String
    @State private var chosen: Set<String>
    @State private var words = ""
    @State private var deleting = false
    @FocusState private var naming: Bool

    init(draft: GroupDraft) {
        self.draft = draft
        _name = State(initialValue: draft.was ?? "")
        _chosen = State(initialValue: draft.servers)
    }

    private var tag: GroupTag? { draft.was.flatMap { was in model.grouped.first { $0.name == was }?.tag } }
    private var typed: String { name.trimmingCharacters(in: .whitespaces) }
    private var problem: String? {
        if typed.contains(where: { $0 == "," || $0.isNewline }) { return "A name cannot have a comma" }
        let other = GroupTag(value: typed).name
        return !typed.isEmpty && other != draft.was && model.groups.contains(other) ? "There is a group with this name already" : nil
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            VStack(alignment: .leading, spacing: 4) {
                Text(draft.was.map { "Group \($0)" } ?? "New group").font(.title)
                Text("Servers that belong together. You see them together, and can update them or run something on all of them at once").foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
            }
            Field(title: "Name") {
                TextField("Name", text: $name, prompt: Text("Shop")).typed().focused($naming).disabled(tag?.canBeRenamed == false).onSubmit(save)
                if let tag, !tag.canBeRenamed { Text("It is named after the tag \(tag.expression). Playbooks and access that go by this tag follow the group").font(.quiet).foregroundStyle(Ink.text3).fixedSize(horizontal: false, vertical: true) }
                if let problem { Text(problem).font(.quiet).foregroundStyle(Ink.amber) }
            }
            Field(title: chosen.isEmpty ? "Servers" : chosen.count == 1 ? "1 server" : "\(chosen.count) servers") {
                if model.servers.count > 12 { FilterField(prompt: "Find a server", text: $words).padding(.bottom, 4) }
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 0) {
                        ForEach(model.servers.filter { words.isEmpty || $0.name.localizedCaseInsensitiveContains(words) }) { server in
                            Toggle(isOn: Binding(get: { chosen.contains(server.name) }, set: { if $0 { chosen.insert(server.name) } else { chosen.remove(server.name) } })) {
                                HStack(spacing: 8) {
                                    Text(server.name)
                                    Spacer(minLength: 8)
                                    if server.group != draft.was, !server.tags.isEmpty, GroupTag(server.tags) != nil { Text("now in \(server.group)").foregroundStyle(Ink.text3) }
                                }
                                .contentShape(Rectangle())
                            }
                            .toggleStyle(.checkbox).padding(.horizontal, 12).frame(height: 31 * Metrics.zoom)
                        }
                    }
                    .padding(.vertical, 5)
                }
                .frame(height: min(CGFloat(model.servers.count) * 31 * Metrics.zoom + 10, 290))
                .background(Ink.hover, in: RoundedRectangle(cornerRadius: Metrics.radius, style: .continuous)).overlay { RoundedRectangle(cornerRadius: Metrics.radius, style: .continuous).strokeBorder(Ink.edge) }
            }
            HStack(spacing: 8) {
                if draft.was != nil { Button("Delete the group") { deleting = true }.buttonStyle(.quiet).foregroundStyle(Ink.red) }
                Spacer()
                Button("Cancel") { dismiss() }.buttonStyle(.quiet).keyboardShortcut(.cancelAction)
                Button(draft.was == nil ? "Create group" : "Save", action: save).buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(!ready)
            }
        }
        .font(.reading).monospacedDigit().tint(Ink.text2).padding(Metrics.edge).frame(width: 480 * Metrics.zoom).background(Ink.ground).foregroundStyle(Ink.text)
        .onAppear { naming = draft.was == nil }
        .confirmationDialog("Delete the group \(draft.was ?? "")?", isPresented: $deleting) {
            Button("Delete the group", role: .destructive) { if let tag, let was = draft.was { finish(tag.changes(in: model.servers, was: was, members: []), "The group \(was) is gone", nil) } }
        } message: { Text("Its servers stay in Fleet, and nothing changes on them") }
    }

    private var ready: Bool { !typed.isEmpty && !chosen.isEmpty && problem == nil }

    private func save() {
        guard ready else { return }
        // Under its old name the group keeps the tag it goes by.
        let new = typed == draft.was ? tag ?? GroupTag(value: typed) : GroupTag(value: typed)
        finish(new.changes(in: model.servers, was: draft.was, members: chosen), draft.was == nil ? "The group \(new.name) is there" : "Saved", new.name)
    }

    private func finish(_ changes: [String: [String: String]], _ done: String, _ name: String?) {
        dismiss()
        model.retag(changes, done) { [model] in model.show(name.map { .group($0) } ?? .servers) }
    }
}

/// Labels of one's own on a server, to find it and to choose it for playbooks,
/// commands and access.
struct TagEditor: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var server: Server
    private struct Row: Identifiable { let id = UUID(); var key, value: String }
    @State private var rows: [Row]

    init(server: Server) {
        self.server = server
        _rows = State(initialValue: server.tags.sorted { $0.key < $1.key }.map { Row(key: $0.key, value: $0.value) } + (server.tags.isEmpty ? [Row(key: "", value: "")] : []))
    }

    private var tags: [String: String] {
        rows.reduce(into: [:]) { all, row in
            let key = row.key.trimmingCharacters(in: .whitespaces), value = row.value.trimmingCharacters(in: .whitespaces)
            if !key.isEmpty, !value.isEmpty { all[key] = value }
        }
    }
    private var problem: String? {
        let keys = rows.map { $0.key.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty }
        if Set(keys).count < keys.count { return "Two tags have the same name" }
        if keys.contains(where: { $0.contains { $0.isWhitespace || $0 == "," || $0 == "=" } }) { return "The name of a tag is one word" }
        return rows.contains { $0.value.contains { $0 == "," || $0.isNewline } } ? "A value cannot have a comma" : nil
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            VStack(alignment: .leading, spacing: 4) {
                Text("Tags of \(server.name)").font(.title)
                Text("Labels of your own, such as role=web. Playbooks, commands and access can go by them").foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
            }
            VStack(spacing: 7) {
                ForEach($rows) { $row in
                    HStack(spacing: 7) {
                        TextField("Name", text: $row.key, prompt: Text("role")).typed().frame(width: 150 * Metrics.zoom)
                        Text("=").foregroundStyle(Ink.text3)
                        TextField("Value", text: $row.value, prompt: Text("web")).typed()
                        Button { rows.removeAll { $0.id == row.id } } label: { Image(systemName: "xmark").font(.sized(10, .bold)).frame(width: 24, height: 24).contentShape(Rectangle()) }
                            .buttonStyle(.plain).foregroundStyle(Ink.text3).accessibilityLabel("Remove the tag \(row.key)")
                    }
                }
            }
            if let problem { Text(problem).font(.quiet).foregroundStyle(Ink.amber) }
            HStack(spacing: 8) {
                Button("Add a tag") { rows.append(Row(key: "", value: "")) }.buttonStyle(.normal)
                Spacer()
                Button("Cancel") { dismiss() }.buttonStyle(.quiet).keyboardShortcut(.cancelAction)
                Button("Save") {
                    var change = tags.filter { server.tags[$0.key] != $0.value }
                    for key in server.tags.keys where tags[key] == nil { change[key] = "" }
                    dismiss()
                    model.retag(change.isEmpty ? [:] : [server.name: change], "Saved")
                }
                .buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(problem != nil)
            }
        }
        .font(.reading).tint(Ink.text2).padding(Metrics.edge).frame(width: 460 * Metrics.zoom).background(Ink.ground).foregroundStyle(Ink.text)
    }
}
