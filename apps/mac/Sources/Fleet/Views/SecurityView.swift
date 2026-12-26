// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct SecurityTabs: View {
    @Environment(AppModel.self) private var model
    var body: some View {
        @Bindable var model = model
        let f = model.features, rules = f.rules
        let options: [(AppModel.Security, String, Int)] = [
            (.access, "Access", f.tokens.count), (.secrets, "Secrets", f.secrets.count),
            (.rules, "Rules", rules.never.count + rules.ask.count + rules.hide.count), (.keys, "Keys", 0), (.log, "Audit log", 0)
        ]
        ScrollView(.horizontal) {
            Tabs(options: options.filter { f.has($0.0.rawValue) || ($0.0 == .log && model.isDemo) }, chosen: $model.security).fixedSize()
        }.fixedSize(horizontal: false, vertical: true).overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
    }
}

struct SecurityView: View {
    @Environment(AppModel.self) private var model
    @State private var creating = false

    var body: some View {
        @Bindable var model = model
        let tabs = AppModel.Security.allCases.filter { model.features.has($0.rawValue) || ($0 == .log && model.isDemo) }
        Group {
            switch model.security {
            case .access: AccessList()
            case .secrets: SecretsList(creating: $creating)
            case .rules: RuleList()
            case .keys: KeyList()
            case .log: AuditLog()
            }
        }
        .onChange(of: tabs, initial: true) { _, offered in
            if !offered.contains(model.security), let first = offered.first { model.security = first }
        }
        .onChange(of: model.security) { creating = false }
        .toolbar {
            ToolbarItem(placement: .primaryAction) {
                if model.security == .access { Button("New access") { model.newAccess = true } }
                else if model.security == .secrets { Button("New secret") { model.details = true; creating = true } }
            }
        }
        .sheet(isPresented: $model.newAccess) { NewPass().environment(model) }
    }
}

private struct AccessList: View {
    @Environment(AppModel.self) private var model
    @State private var query = ""
    @State private var selected: String?
    @State private var filtering = false

    private var tokens: [Feature.Token] {
        model.features.tokens.filter { query.isEmpty || $0.name.localizedCaseInsensitiveContains(query) || $0.prefix.hasPrefix(query) }
    }

    var body: some View {
        WorkSplit {
            VStack(spacing: 0) {
                if filtering {
                    HStack {
                        FilterField(prompt: "Name or token prefix", text: $query)
                        Button("Done") { filtering = false; query = "" }.buttonStyle(.quiet)
                    }.padding(.horizontal, Metrics.edge).frame(height: 48)
                }
                Rows(items: tokens, selection: $selected, width: 790) {
                    Columns {
                        Text("Name").column(174)
                        Text("For").column(100)
                        Text("May").column(176)
                        Text("Servers").column()
                        Text("Expires").column(94, end: true)
                        Text("Last used").column(106, end: true)
                    }
                    if model.features.tokens.isEmpty {
                        Beginning(title: "No access granted", text: "Give access to selected servers and commands") {
                            Button("New access") { model.newAccess = true }.buttonStyle(.normal)
                        }
                    } else if tokens.isEmpty { Head("No matching access") }
                } cells: { token in row(token) }
            }
        } details: {
            if let token = tokens.first(where: { $0.id == selected }) { PassDetail(token: token).id(token.id) }
        }
        .onChange(of: tokens.map(\.id), initial: true) { _, ids in
            if !ids.contains(where: { $0 == selected }) { selected = ids.first }
        }
        .toolbar { ToolbarItem(placement: .secondaryAction) { Button("Find access") { filtering.toggle(); query = "" }.keyboardShortcut("f") } }
    }

    @ViewBuilder private func row(_ token: Feature.Token) -> some View {
        let now = model.isDemo ? Demo.now : Date.now
        Text(token.name).fontWeight(.medium).column(174)
        Text(token.who).foregroundStyle(Ink.text2).column(100)
        Text(token.scope(demo: model.isDemo)).column(176)
        Text(token.whereNames).foregroundStyle(Ink.text2).column()
        Text(token.expiry(now)).foregroundStyle((token.expires ?? .distantPast) <= now ? Ink.amber : Ink.text).column(94, end: true)
        Text(token.use?.last?.formatted(.dateTime.hour().minute()) ?? "–").foregroundStyle(Ink.text3).column(106, end: true)
    }
}

private extension Feature.Token {
    var who: String {
        switch kind { case "person": "Person"; case "agent": "AI agent"; case "script": "Script"; default: "Access token" }
    }
    var whereNames: String {
        let names = (groups ?? []) + (servers ?? [])
        return names.isEmpty ? "All servers" : names.joined(separator: ", ")
    }
    func scope(demo: Bool) -> String {
        if let commands = allowCommands, !commands.isEmpty {
            if demo && readOnlyDefault == true && Set(commands) == ["logs", "service"] { return "Read only" }
            return commands.joined(separator: ", ")
        }
        if readOnlyDefault == true && destructiveAllowed != true { return "Read only" }
        return destructiveAllowed == true ? "Read and change" : "Custom"
    }
    func expiry(_ now: Date) -> String {
        guard let expires else { return "never" }
        if expires <= now { return "Expired" }
        let days = Int(expires.timeIntervalSince(now) / 86400)
        if days == 0 { return "in " + span(expires.timeIntervalSince(now)) }
        return days <= 7 ? (days == 1 ? "in 1 day" : "in \(days) days") : expires.formatted(.dateTime.day().month())
    }
}

private struct PassDetail: View {
    @Environment(AppModel.self) private var model
    var token: Feature.Token
    @State private var revoking = false
    @State private var entries: [Feature.LogEntry] = []

    var body: some View {
        Text(token.name).font(.title)
        Text("\(token.who), made \(token.created.formatted(.dateTime.day().month(.wide)))").foregroundStyle(Ink.text2).padding(.top, 2).padding(.bottom, 16)
        Part(title: "May") {
            if (token.allowCommands ?? []).isEmpty { Fact(name: token.scope(demo: model.isDemo)) }
            ForEach((token.allowCommands ?? []).filter { !(token.denyCommands ?? []).contains($0) }, id: \.self) { name in
                Fact(name: name == "logs" ? "Read logs" : name == "service" && token.scope(demo: model.isDemo) == "Read only" ? "See the state of services" : name)
            }
            if token.destructiveAllowed == true { Fact(name: "Run destructive commands") }
            ForEach(token.allowSecrets ?? [], id: \.self) { Fact(name: "Use secret", about: $0) }
        }
        Part(title: "May not") {
            if token.scope(demo: model.isDemo) == "Read only" { Fact(name: "Change anything") }
            else if token.destructiveAllowed == false { Fact(name: "Run destructive commands") }
            if (token.allowSecrets ?? []).isEmpty { Fact(name: "Use stored secrets") }
            ForEach(token.denyCommands ?? [], id: \.self) { Fact(name: $0, code: true) }
        }.foregroundStyle(Ink.text2)
        Part(title: "Where") { Text(token.whereNames).textSelection(.enabled) }
        if let use = token.use {
            Part(title: use.count == 1 ? "Used once" : "Used \(use.count) times") {
                ForEach(entries.prefix(3)) { Fact(name: $0.action, about: $0.server ?? "", value: $0.at.formatted(.dateTime.hour().minute())) }
                if entries.isEmpty, let last = use.last { Fact(name: "Last used", value: model.ago(last)) }
            }
        }
        HStack {
            Button("Revoke") { revoking = true }.buttonStyle(.danger)
                .alert("Revoke access for \(token.name)?", isPresented: $revoking) {
                    Button("Revoke", role: .destructive) { model.attempt { try await model.client?.revokeToken(token.prefix) } }
                    Button("Cancel", role: .cancel) {}
                } message: { Text("This token will stop working immediately") }
            Spacer()
            Text(token.prefix).font(.code()).foregroundStyle(Ink.text3).textSelection(.enabled)
        }
        .task(id: token.use?.last) {
            if model.isDemo { entries = DemoFeatures().accessHistory.filter { $0.who == token.name } }
            else if let client = model.client { entries = (try? await client.tokenActivity(token.prefix)) ?? [] }
        }
    }
}
