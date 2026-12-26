// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Gives somebody or something a way in, with no more than it needs.
struct NewPass: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    private enum Extent: String, CaseIterable { case look = "Look at everything", chosen = "Only what I tick", all = "Everything" }
    private enum Place: String, CaseIterable { case servers = "Servers", groups = "Groups", all = "All servers" }
    private enum Life: Int, CaseIterable {
        case week = 7, month = 30, quarter = 90, year = 365, ever = 0
        var words: String { switch self { case .week: "After 7 days"; case .month: "After 30 days"; case .quarter: "After 90 days"; case .year: "After a year"; case .ever: "Never" } }
    }
    @State private var name = ""
    @State private var kind = "person"
    @State private var extent = Extent.look
    @State private var rights: Set<Right> = []
    @State private var secrets: Set<String> = []
    @State private var place = Place.servers
    @State private var servers: Set<String> = []
    @State private var groups: Set<String> = []
    @State private var known: [Feature.TagGroup] = []
    @State private var life = Life.month
    @State private var value = ""
    @State private var issue = ""
    @State private var busy = false

    private var missing: String? {
        if name.trimmingCharacters(in: .whitespaces).isEmpty { return "Give it a name" }
        if extent == .chosen && rights.isEmpty { return "Tick at least one thing" }
        if place == .servers && servers.isEmpty { return "Choose the servers" }
        if place == .groups && groups.isEmpty { return "Tick at least one group" }
        return nil
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(value.isEmpty ? "New access" : "Access for \(name)").font(.title)
            if value.isEmpty { form } else { result }
        }
        .font(.reading).monospacedDigit().tint(Ink.text2).padding(Metrics.edge).frame(width: 500 * Metrics.zoom).background(Ink.ground).interactiveDismissDisabled(busy || !value.isEmpty)
        .onDisappear { value = "" }
        .task { if model.isDemo { known = DemoFeatures().groups } else { known = (try? await model.client?.tagGroups()) ?? [] } }
    }

    private var form: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text("Somebody else, a script or an AI agent can use Fleet with it, but only as far as you say here").foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
            Field(title: "For whom") {
                HStack(spacing: 12) {
                    Switcher(options: [("person", "Person"), ("script", "Script"), ("agent", "AI agent")], chosen: $kind)
                    TextField("Name", text: $name, prompt: Text(kind == "person" ? "Mira" : kind == "script" ? "Nightly checks" : "Build assistant")).typed()
                }
            }
            Field(title: "May") {
                Switcher(options: Extent.allCases.map { ($0, $0.rawValue) }, chosen: $extent)
                if extent == .chosen { ticks }
                if extent == .all { Text("Also change and remove things. This is as much as you may").font(.quiet).foregroundStyle(Ink.amber) }
            }
            Field(title: "Where") {
                Switcher(options: Place.allCases.filter { $0 != .groups || !known.isEmpty }.map { ($0, $0.rawValue) }, chosen: $place)
                if place == .servers {
                    HStack(spacing: 10) { ServerPicker(chosen: $servers); Text(servers.isEmpty ? "" : model.targets(servers.sorted())).font(.quiet).foregroundStyle(Ink.text2).lineLimit(2) }.padding(.top, 3)
                }
                if place == .groups {
                    ForEach(known) { group in tick(group.name, about: "\((group.servers ?? []).count) servers, and those that join later", in: $groups, group.expr) }
                }
            }
            Field(title: "Ends") {
                Choice("Ends", Life.allCases.map { ($0, $0.words) }, $life)
                if life == .ever { Text("Whoever finds the token one day can still use it").font(.quiet).foregroundStyle(Ink.amber) }
            }
            if !issue.isEmpty { Text(issue).foregroundStyle(Ink.red).fixedSize(horizontal: false, vertical: true) }
            HStack {
                if let missing, !name.isEmpty { Text(missing).font(.quiet).foregroundStyle(Ink.text3) }
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction).buttonStyle(.quiet)
                Button("Create access") { create() }.buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(missing != nil)
            }
        }
        .disabled(busy).moves(.slide, extent).moves(.slide, place)
    }

    @ViewBuilder private var ticks: some View {
        VStack(alignment: .leading, spacing: 7) {
            ForEach(Right.allCases) { right in tick(right.title, in: $rights, right) }
            if rights.contains(where: \.isFullControl) {
                Text("With this one can do anything on these servers in the end").font(.quiet).foregroundStyle(Ink.amber)
                if !model.features.secrets.isEmpty {
                    Text("Secrets it may use").font(.quiet).foregroundStyle(Ink.text2).padding(.top, 5)
                    ForEach(model.features.secrets) { secret in tick(secret.name, in: $secrets, secret.name) }
                }
            }
        }
        .padding(.top, 5)
    }

    private func tick<Value: Hashable>(_ title: String, about: String = "", in chosen: Binding<Set<Value>>, _ value: Value) -> some View {
        Toggle(isOn: Binding(get: { chosen.wrappedValue.contains(value) }, set: { if $0 { chosen.wrappedValue.insert(value) } else { chosen.wrappedValue.remove(value) } })) {
            Text("\(title) \(Text(about).foregroundStyle(Ink.text3))")
        }
        .toggleStyle(.checkbox)
    }

    private func create() {
        guard missing == nil, !busy, let client = model.client else { issue = "Connect to Fleet to give access"; return }
        let chosen = Right.allCases.filter { extent == .chosen && rights.contains($0) }
        let token = FleetClient.NewToken(name: name.trimmingCharacters(in: .whitespaces), kind: kind, servers: place == .servers ? servers.sorted() : [], groups: place == .groups ? groups.sorted() : [],
                                         allowCommands: chosen.flatMap(\.commands), allowSecrets: chosen.contains(where: \.isFullControl) ? secrets.sorted() : [],
                                         readOnlyDefault: extent != .all, destructiveAllowed: extent == .all || chosen.contains(where: \.changes),
                                         expires: life == .ever ? nil : Date.now.addingTimeInterval(Double(life.rawValue) * 86400))
        busy = true
        Task {
            defer { busy = false }
            do { value = try await client.createToken(token); try? await model.features.refresh(["tokens"]) }
            catch { issue = error.localizedDescription }
        }
    }

    private var result: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Copy the token now. Fleet shows it only this once").foregroundStyle(Ink.text2)
            HStack {
                Text(verbatim: value).font(.code(14)).textSelection(.enabled).privacySensitive().fixedSize(horizontal: false, vertical: true)
                Spacer()
                CopyValue(text: value, label: "Copy token", style: .strong)
            }
            .padding(12).background(Ink.hover, in: RoundedRectangle(cornerRadius: Metrics.radius))
            Text("Where it is used, it belongs into the variable \(Text("FLEET_TOKEN").font(.code()))").foregroundStyle(Ink.text2)
            HStack { Spacer(); Button("Done") { dismiss() }.buttonStyle(.normal) }
        }
    }
}

struct SecretsList: View {
    @Environment(AppModel.self) private var model
    @Binding var creating: Bool
    @State private var selected: String?
    @State private var replacing = false
    @State private var removing: Feature.Secret?

    var body: some View {
        let items = model.features.secrets
        WorkSplit {
            Rows(items: items, selection: $selected) {
                Columns {
                    Text("Name").column(190)
                    Text("Used by").column()
                    Text("Created").column(150, end: true)
                }
                if items.isEmpty {
                    Beginning(title: "No secrets", text: "Store a value so playbooks can use it by name") {
                        Button("New secret") { model.details = true; creating = true }.buttonStyle(.normal)
                    }
                }
            } cells: { secret in
                Text(secret.name).font(.code()).column(190)
                Text(secret.usedBy?.map(\.name).joined(separator: ", ") ?? "–").foregroundStyle(Ink.text2).column()
                Text(model.ago(secret.created)).foregroundStyle(Ink.text3).column(150, end: true)
            }
        } details: {
            if creating { SecretEditor { creating = false } }
            else if let secret = items.first(where: { $0.name == selected }) {
                if replacing { SecretEditor(secret: secret) { replacing = false }.id(secret.id) }
                else {
                    Text(secret.name).font(.title)
                    Text("Fleet never shows the value").foregroundStyle(Ink.text2).padding(.bottom, 16)
                    Part(title: "Used by") {
                        ForEach(secret.usedBy ?? [], id: \.self) { Fact(name: $0.name, value: $0.kind) }
                    }
                    HStack {
                        Button("Replace") { replacing = true }.buttonStyle(.normal)
                        Button("Remove") { removing = secret }.buttonStyle(.danger)
                    }
                }
            }
        }
        .onAppear { selected = items.first?.id }
        .onChange(of: creating) { if creating { selected = nil; replacing = false } }
        .onChange(of: selected) { if selected != nil { creating = false }; replacing = false }
        .alert("Remove \(removing?.name ?? "")?", isPresented: Binding(get: { removing != nil }, set: { if !$0 { removing = nil } }), presenting: removing) { secret in
            Button("Remove", role: .destructive) { model.attempt { try await model.client?.removeSecret(secret.name) } }
            Button("Cancel", role: .cancel) {}
        } message: { _ in Text("Anything that uses this secret may stop working") }
    }
}

struct SecretEditor: View {
    @Environment(AppModel.self) private var model
    var secret: Feature.Secret? = nil
    var dismiss: () -> Void
    @State private var name = ""
    @State private var value = ""
    @State private var random = false
    @State private var length = 32
    @State private var errorText = ""
    @State private var busy = false

    private var duplicate: Bool { secret == nil && model.features.secrets.contains { $0.name == name } }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(secret.map { "Replace \($0.name)" } ?? "New secret").font(.title)
            if secret == nil { TextField("Name", text: $name).typed() }
            if duplicate { Text("That name is in use. Choose Replace to change the value.").foregroundStyle(Ink.amber) }
            Switcher(options: [(false, "Enter value"), (true, "Generate")], chosen: $random)
            if random { Stepper("\(length) characters", value: $length, in: 16...128) }
            else { SecureField("New value", text: $value).typed().privacySensitive() }
            Text("Fleet won’t show the value once saved").font(.reading).foregroundStyle(Ink.text2)
            if !errorText.isEmpty { Text(errorText).foregroundStyle(Ink.red) }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction).buttonStyle(.quiet)
                Button(secret == nil ? "Save secret" : "Replace secret") { save() }.buttonStyle(model.primary).keyboardShortcut(.defaultAction)
                    .disabled(duplicate || (secret == nil && name.isEmpty) || (!random && value.isEmpty))
            }
        }.disabled(busy).onDisappear { value = "" }
    }

    private func save() {
        guard let client = model.client else { errorText = "Connect to Fleet to save a secret"; return }
        let key = secret?.name ?? name
        busy = true
        Task {
            defer { busy = false }
            do {
                if !random { try await client.setSecret(key, to: value, isNew: secret == nil) }
                else if secret == nil { try await client.makeSecret(key, length: length) }
                else { try await client.rotateSecret(key, length: length) }
                try? await model.features.refresh(["secrets"])
                dismiss()
            } catch { errorText = error.localizedDescription }
        }
    }
}
