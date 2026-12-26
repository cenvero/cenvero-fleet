// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct NewPass: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    private enum Permission: String, CaseIterable {
        case look = "Read only", ask = "Look and ask before changing", all = "Everything", chosen = "Chosen commands"
    }
    private enum Scope: String, CaseIterable { case servers = "Servers", groups = "Groups", all = "All servers" }
    @State private var name = ""
    @State private var kind = "person"
    @State private var permission = Permission.look
    @State private var scope = Scope.servers
    @State private var servers: Set<String> = []
    @State private var groups = ""
    @State private var commands = ""
    @State private var expires = true
    @State private var until = Date.now.addingTimeInterval(30 * 86400)
    @State private var value = ""
    @State private var issue = ""
    @State private var busy = false

    private var allowed: [String] { commands.split { $0.isWhitespace || $0 == "," }.map(String.init) }
    private var expressions: [String] { groups.split(separator: ";").map { String($0).trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty } }
    private var valid: Bool {
        !name.trimmingCharacters(in: .whitespaces).isEmpty && (!expires || until > .now) &&
        permission != .ask && (permission != .chosen || !allowed.isEmpty) &&
        (scope != .servers || !servers.isEmpty) && (scope != .groups || !expressions.isEmpty)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(value.isEmpty ? "New access" : "Token for \(name)").font(.title)
            if value.isEmpty { form } else { result }
        }
        .font(.reading).monospacedDigit().tint(Ink.text2).padding(Metrics.edge).frame(width: 490 * Metrics.zoom).background(Ink.ground).interactiveDismissDisabled(busy || !value.isEmpty)
        .onDisappear { value = "" }
    }

    private var form: some View {
        VStack(alignment: .leading, spacing: 16) {
            Field(title: "For whom") {
                Switcher(options: [("person", "Person"), ("script", "Script"), ("agent", "AI agent")], chosen: $kind)
                TextField("Name", text: $name).typed()
            }
            permissions
            location
            HStack(spacing: 18) {
                Toggle("Expires", isOn: $expires).toggleStyle(.switch)
                if expires { DatePicker("Until", selection: $until, displayedComponents: [.date, .hourAndMinute]).labelsHidden() }
                else { Text("No expiry").foregroundStyle(Ink.amber) }
            }
            if !issue.isEmpty { Text(issue).foregroundStyle(Ink.red) }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction).buttonStyle(.quiet)
                Button("Create access") { create() }.buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(!valid)
            }
        }.disabled(busy)
    }

    private var permissions: some View {
        Field(title: "What can they do?") {
            Picker("Access", selection: $permission) {
                ForEach(Permission.allCases, id: \.self) { Text($0.rawValue).tag($0) }
            }.labelsHidden()
            switch permission {
            case .chosen:
                TextField("Command names, separated by commas", text: $commands).typed()
                Text("Destructive actions stay blocked").font(.quiet).foregroundStyle(Ink.text2)
            case .all: Text("Includes destructive actions").font(.quiet).foregroundStyle(Ink.amber)
            case .ask: Text("This controller can’t require approval for each change. Choose another level of access.").foregroundStyle(Ink.amber)
            case .look: EmptyView()
            }
        }
    }

    private var location: some View {
        Field(title: "Where") {
            Switcher(options: Scope.allCases.map { ($0, $0.rawValue) }, chosen: $scope)
            if scope == .servers {
                ServerPicker(chosen: $servers)
                if !servers.isEmpty { Text(model.targets(servers.sorted())).font(.quiet).foregroundStyle(Ink.text2) }
            }
            if scope == .groups {
                TextField("Group expressions, separated by semicolons", text: $groups).typed()
                Text("Use the group’s tag expression, such as role=web").font(.quiet).foregroundStyle(Ink.text2)
            }
        }
    }

    private func create() {
        guard valid, !busy, let client = model.client else { issue = "Connect to Fleet to create a token"; return }
        let token = FleetClient.NewToken(name: name, kind: kind, servers: scope == .servers ? servers.sorted() : [],
                                         groups: scope == .groups ? expressions : [], allowCommands: permission == .chosen ? allowed : [],
                                         readOnlyDefault: permission != .all, destructiveAllowed: permission == .all,
                                         expires: expires ? until : nil)
        busy = true
        Task {
            defer { busy = false }
            do { value = try await client.createToken(token) }
            catch { issue = error.localizedDescription }
        }
    }

    private var result: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Copy this token now. Fleet will only show it once.").font(.reading)
            HStack {
                Text(verbatim: value).font(.code(14)).textSelection(.enabled).privacySensitive()
                Spacer()
                CopyValue(text: value, label: "Copy token")
            }
            HStack { Spacer(); Button("Done") { dismiss() }.buttonStyle(.strong) }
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
                if random { try await client.makeSecret(key, length: length) }
                else { try await client.setSecret(key, to: value) }
                dismiss()
            } catch { errorText = "Fleet couldn’t save this secret. Check the name and try again." }
        }
    }
}
