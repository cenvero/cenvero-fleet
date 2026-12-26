// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// What the servers have in common, and which one is different.
struct CompareView: View {
    @Environment(AppModel.self) private var model
    @State private var what = "system"
    @State private var program = ""
    @State private var chosen: Set<String> = []
    @State private var selected: [String]?
    private struct Match: Identifiable {
        var id: [String] { servers }
        var answer: String
        var servers: [String]
        var failed = false
    }

    private var choices: [Job.Offer.Choice] { model.jobs.offer("compare")?.params?.first { $0.id == "what" }?.choices ?? [] }

    var body: some View {
        let run = model.jobs.last("compare"), results = run?.results ?? [], answers = Job.answers(results)
        let silent = results.filter { $0.state.isOver && $0.state != .done }
        WorkSplit {
            if choices.isEmpty {
                Beginning(title: "Compare unavailable", text: "Update the Fleet controller on this Mac") { Button("Settings") { model.settings() }.buttonStyle(.normal) }
            } else {
                let matches = answers.map { Match(answer: $0.text, servers: $0.servers) }
                let missing = silent.isEmpty ? [] : [Match(answer: "No answer", servers: silent.map(\.server), failed: true)]
                Rows(items: matches + missing, selection: $selected, open: { match in
                    if let name = match.servers.first, match.servers.count == 1 { model.open(name) }
                }) {
                    Head(title(run, answers), more: subtitle(run))
                    if let run, !run.isOver { Head(text: "Asking \(run.total) servers") { Track(value: run.progress) } }
                    Columns { Text("Answer").column(); Text("Servers").column(); Text("Count").column(66, end: true) }
                } cells: { match in
                    HStack(spacing: 9) {
                        Sign(kind: match.failed ? .failed : .fine)
                        Text(match.answer).font(.code()).textSelection(.enabled)
                    }.column()
                    Text(match.servers.joined(separator: ", ")).column().foregroundStyle(Ink.text2)
                    Text("\(match.servers.count)").column(66, end: true)
                }
            }
        } details: {
            if !choices.isEmpty {
                VStack(alignment: .leading, spacing: 12) {
                    if let selected {
                        Part(title: "Servers") {
                            ForEach(selected, id: \.self) { name in
                                Button { model.open(name) } label: { Fact(name: name, value: model.server(name)?.group ?? "") }.buttonStyle(.plain)
                            }
                        }
                    }
                    Text("Compare").font(.title)
                    Picker("What", selection: $what) { ForEach(choices) { Text($0.title).tag($0.id) } }
                    if what == "package" { TextField("Program", text: $program).typed().onSubmit { if !program.isEmpty && run?.isOver != false { go() } } }
                    ServerPicker(chosen: $chosen)
                    Text(model.targets(chosen.sorted())).foregroundStyle(Ink.text2)
                    Button("Compare", action: go).buttonStyle(model.primary).disabled(chosen.isEmpty || (what == "package" && program.trimmingCharacters(in: .whitespaces).isEmpty) || run?.isOver == false)
                }
            }
        }
        .onAppear {
            if chosen.isEmpty { chosen = model.comparison.isEmpty ? Set(model.servers.map(\.name)) : model.comparison }
            if let params = run?.params { what = params["what"] ?? what; program = params["name"] ?? program }
        }
    }

    private func go() {
        let name = program.trimmingCharacters(in: .whitespaces)
        model.jobs.ask("compare", on: chosen.sorted(), with: what == "package" ? ["what": what, "name": name] : ["what": what], in: model)
    }

    private func title(_ run: Job.Run?, _ answers: [Job.Answer]) -> String {
        guard let run, run.isOver, !answers.isEmpty else { return run?.isOver == false ? "Comparing" : "What runs where?" }
        if answers.count == 1 { return answers[0].servers.count == 1 ? answers[0].text : "All the same" }
        let rest = answers.dropFirst().reduce(0) { $0 + $1.servers.count }
        return answers[0].servers.count == 1 ? "Every one is different" : rest == 1 ? "\(answers[1].servers[0]) is different" : "\(Wording.spelled(rest)) are different"
    }
    private func subtitle(_ run: Job.Run?) -> String {
        guard let run, let asked = run.params?["what"] else { return "Compare the system, the kernel or any program across your servers" }
        let name = asked == "package" ? run.params?["name"] ?? "" : choices.first { $0.id == asked }?.title ?? ""
        return "\(name) on \(run.total == 1 ? "one server" : "\(run.total) servers"), \(model.ago(run.startedAt))"
    }
}
