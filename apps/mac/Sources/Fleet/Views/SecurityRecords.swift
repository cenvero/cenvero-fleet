// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct RuleList: View {
    @Environment(AppModel.self) private var model
    @State private var editing = false
    @State private var before = Feature.Rules()
    @State private var never = ""
    @State private var ask = ""
    @State private var hide = ""
    @State private var usual = true
    @State private var busy = false

    var body: some View {
        let rules = model.features.rules
        WorkSplit {
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    patterns("Never run", rules.never)
                    patterns("Ask first", rules.ask)
                    patterns("Hide in output", rules.hide)
                    Head(rules.hideUsual ? "Common secrets are hidden too" : "Only your patterns are hidden")
                }
            }
        } details: {
            VStack(alignment: .leading, spacing: 12) {
                if editing {
                    Text("One pattern per line").foregroundStyle(Ink.text2)
                    Field(title: "Never run") { TextEditor(text: $never).codeField("Never run", height: 100) }
                    Field(title: "Ask first") { TextEditor(text: $ask).codeField("Ask first", height: 100) }
                    Field(title: "Hide in output") { TextEditor(text: $hide).codeField("Hide in output", height: 100) }
                    Toggle("Hide common secrets too", isOn: $usual)
                    HStack {
                        Button("Save rules") { save() }.buttonStyle(model.primary)
                        Button("Cancel") { editing = false }.buttonStyle(.quiet).keyboardShortcut(.cancelAction)
                    }
                } else {
                    Button("Edit rules") { edit(rules) }.buttonStyle(.normal)
                    if !model.isDemo { TryRules() }
                }
            }.disabled(busy)
        }
    }

    private func patterns(_ title: String, _ patterns: [String]) -> some View {
        VStack(spacing: 0) {
            Head(title, more: "\(patterns.count)")
            Ink.line.frame(height: 1)
            ForEach(Array(patterns.enumerated()), id: \.offset) { _, pattern in
                Line { Text(verbatim: pattern).font(.code()).textSelection(.enabled).help(pattern) }
            }
        }
    }

    private func edit(_ rules: Feature.Rules) {
        before = rules
        never = rules.never.joined(separator: "\n")
        ask = rules.ask.joined(separator: "\n")
        hide = rules.hide.joined(separator: "\n")
        usual = rules.hideUsual
        editing = true
    }

    private func save() {
        guard let client = model.client else { model.say("Connect to Fleet to save rules"); return }
        let rules = Feature.Rules(never: never.split(separator: "\n").map(String.init), ask: ask.split(separator: "\n").map(String.init),
                                  hide: hide.split(separator: "\n").map(String.init), hideUsual: usual)
        busy = true
        model.attempt {
            defer { busy = false }
            try await client.saveRules(rules, before: before)
            editing = false
        }
    }
}

private struct TryRules: View {
    @Environment(AppModel.self) private var model
    @State private var output = false
    @State private var value = ""
    @State private var answer = ""
    @State private var busy = false
    @State private var unavailable = false

    var body: some View {
        if !unavailable {
            VStack(alignment: .leading, spacing: 14) {
                HStack {
                    Text("Try it").font(.heading)
                    Spacer()
                    Switcher(options: [(false, "Command"), (true, "Output")], chosen: $output)
                }
                HStack {
                    TextField(output ? "Sample output" : "Command to check", text: $value).typed()
                    Button("Check") { check() }.buttonStyle(model.primary).disabled(value.isEmpty)
                }
                if !answer.isEmpty { Text(verbatim: answer).font(.reading).textSelection(.enabled) }
            }
            .onChange(of: output) { answer = ""; value = "" }
            .onChange(of: value) { answer = "" }
            .disabled(busy)
        }
    }

    private func check() {
        guard let client = model.client else { return }
        busy = true
        Task {
            defer { busy = false }
            do {
                let result = try await client.testRules(value, output: output)
                let words = ["never": "Blocked", "ask": "Needs approval", "allow": "Allowed"]
                let decision = result.result.map { words[$0] ?? $0 }
                answer = [result.text ?? decision, result.rule].compactMap { $0 }.joined(separator: " · ")
            } catch let error as FleetError where [404, 405, 501].contains(error.status) { unavailable = true }
            catch { answer = error.localizedDescription }
        }
    }
}

struct KeyList: View {
    @Environment(AppModel.self) private var model

    @State private var selected: String?
    private struct Holder: Identifiable { var id, state: String }

    var body: some View {
        let report = model.features.keys
        let items = (report?.servers ?? []).map { Holder(id: $0.server, state: $0.state) }
        WorkSplit {
            Rows(items: items, selection: $selected, open: { model.open($0.id) }) {
                Columns { Text("Server").column(); Text("Signing key").column(160, end: true) }
            } cells: { row in
                Sign(kind: row.state == "old" ? .warning : .fine).padding(.trailing, 9)
                Text(row.id).column()
                Text(row.state == "old" ? "Previous key" : row.state.capitalized).foregroundStyle(row.state == "old" ? Ink.amber : Ink.text2).column(160, end: true)
            }
        } details: {
            if report == nil { Text("No key details available").foregroundStyle(Ink.text2) }
            ForEach(report?.keys ?? [], id: \.fingerprint) { key in
                Part(title: key.current ? "Current signing key" : "Previous signing key") {
                    Text(algorithm(key.algorithm))
                    Fact(name: key.algorithm, code: true)
                    Text(key.postQuantum ? "Post-quantum" : "Not post-quantum")
                    if let date = key.since { Text("Since " + date.formatted(date: .long, time: .omitted)).foregroundStyle(Ink.text2) }
                    Text(key.fingerprint).font(.code()).textSelection(.enabled)
                    CopyValue(text: key.fingerprint, label: "Copy fingerprint")
                }
            }
        }
    }

    private func algorithm(_ name: String) -> String {
        if name.lowercased().hasPrefix("ml-dsa") { return "Module-lattice digital signature" }
        if name.lowercased() == "ed25519" { return "Edwards-curve digital signature" }
        return "Digital signature"
    }
}

struct AuditLog: View {
    @Environment(AppModel.self) private var model
    @State private var query = ""
    @State private var entries: [Feature.LogEntry] = []
    @State private var problem = ""
    @State private var busy = false
    @State private var more = false
    @State private var page = 0

    @State private var selected: String?

    var body: some View {
        WorkSplit {
            VStack(spacing: 0) {
                Head(text: "Audit log", height: 48) {
                    FilterField(prompt: "Search the log", text: $query).frame(maxWidth: 270)
                    if busy { Sign(kind: .running) }
                    else if more { Button("Earlier entries") { page += 1 }.buttonStyle(.normal) }
                }
                Rows(items: entries, selection: $selected, width: 630) {
                    Columns {
                        Text("Time").column(170)
                        Text("Who").column(160)
                        Text("Action").column()
                        Text("Server").column(120, end: true)
                    }
                    if !problem.isEmpty { Text(problem).foregroundStyle(Ink.red).padding(Metrics.edge) }
                    else if entries.isEmpty && !busy { Head(query.isEmpty ? "No entries yet" : "No matching entries") }
                } cells: { entry in
                    Text(entry.at.formatted(.dateTime.day().month().hour().minute().second())).foregroundStyle(Ink.text3).column(170)
                    Text(entry.who).column(160)
                    Text(entry.action).column()
                    Text(entry.server ?? "–").foregroundStyle(Ink.text2).column(120, end: true)
                }
            }
        } details: {
            if let entry = entries.first(where: { $0.id == selected }) {
                Text(entry.action).font(.title).padding(.bottom, 12)
                Facts(rows: [("Who", entry.who, false), ("Server", entry.server ?? "", false), ("Time", entry.at.formatted(), false)])
                if let detail = entry.detail { Text(detail).textSelection(.enabled).padding(.top, 12) }
            }
        }
        .task(id: query) { await load(first: true) }
        .task(id: page) { if page > 0 { await load(first: false) } }
    }

    private func load(first: Bool) async {
        let words = query
        if first { entries = []; more = false }
        problem = ""
        busy = true
        defer { if query == words { busy = false } }
        do {
            if first && !words.isEmpty { try await Task.sleep(for: .milliseconds(250)) }
            let rows: [Feature.LogEntry]
            if let client = model.client {
                rows = try await client.searchLog(words, before: first ? nil : entries.last?.at.formatted(.iso8601))
            } else if model.isDemo {
                rows = try sample().filter { words.isEmpty || "\($0.who) \($0.action) \($0.server ?? "")".localizedCaseInsensitiveContains(words) }
            } else { return }
            try Task.checkCancellation()
            guard query == words else { return }
            var seen = Set(entries.map(\.id))
            entries += rows.filter { seen.insert($0.id).inserted }
            if first { selected = entries.first?.id }
            more = rows.count == 100 && rows.last?.id == entries.last?.id
        } catch { if !Task.isCancelled && query == words { problem = error.localizedDescription } }
    }

    private func sample() throws -> [Feature.LogEntry] {
        try model.features.tokens.compactMap { token in
            guard let last = token.use?.last else { return nil }
            let json = ["id": token.prefix, "at": last.formatted(.iso8601), "who": token.name, "action": "Used an access token"]
            return try API.decoder().decode(Feature.LogEntry.self, from: JSONEncoder().encode(json))
        }.sorted { $0.at > $1.at }
    }
}
