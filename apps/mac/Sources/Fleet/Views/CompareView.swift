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

    private var choices: [Job.Offer.Choice] { model.jobs.offer("compare")?.params?.first { $0.id == "what" }?.choices ?? [] }

    var body: some View {
        let run = model.jobs.last("compare"), results = run?.results ?? [], answers = Job.answers(results)
        let silent = results.filter { $0.state.isOver && $0.state != .done }
        Page {
            if choices.isEmpty {
                PageHeader(title: "Comparing needs a newer Fleet", subtitle: "Update the Fleet controller on this Mac, and it shows up here.")
            } else {
                PageHeader(title: title(run, answers), subtitle: subtitle(run))
                HStack(spacing: 14) {
                    Picker("Compare", selection: $what) { ForEach(choices) { Text($0.title).tag($0.id) } }.pickerStyle(.segmented).labelsHidden().fixedSize()
                    if what == "package" { TextField("Program", text: $program, prompt: Text("Name of the program, such as nginx")).textFieldStyle(.roundedBorder).frame(maxWidth: 280).onSubmit(go) }
                    Spacer()
                    ServerPicker(chosen: $chosen)
                    Button("Compare", action: go).buttonStyle(.glassProminent).disabled(chosen.isEmpty || (what == "package" && program.trimmingCharacters(in: .whitespaces).isEmpty) || run?.isOver == false)
                }
                .controlSize(.large).panel(padding: 14)
                LazyVGrid(columns: [GridItem(.adaptive(minimum: 340), spacing: 16, alignment: .top)], alignment: .leading, spacing: 16) {
                    ForEach(answers) { answer in
                        let odd = answers.count > 1 && answers[0].servers.count > 1 && answer != answers[0]
                        card(answer.text, note: odd ? "Different" : nil, answer.servers, alarm: odd)
                    }
                    if !silent.isEmpty { card("No answer", note: nil, silent.map(\.server), alarm: false) }
                    if run?.isOver == false { HStack(spacing: 12) { ProgressView().controlSize(.small); Text("Asking \(run?.total ?? 0) servers").foregroundStyle(Ink.text2) }.frame(maxWidth: .infinity, minHeight: 90).panel() }
                }
            }
        }
        .onAppear {
            if chosen.isEmpty { chosen = Set(model.servers.map(\.name)) }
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
        return answers[0].servers.count == 1 ? "Every one is different" : rest == 1 ? "\(answers[1].servers[0]) is different" : "\(AppModel.spelled(rest)) are different"
    }
    private func subtitle(_ run: Job.Run?) -> String {
        guard let run, let asked = run.params?["what"] else { return "Compare the system, the kernel or any program across your servers." }
        let name = asked == "package" ? run.params?["name"] ?? "" : choices.first { $0.id == asked }?.title ?? ""
        return "\(name) on \(run.total == 1 ? "one server" : "\(run.total) servers"), \(model.ago(run.startedAt))"
    }

    private func card(_ text: String, note: String?, _ servers: [String], alarm: Bool) -> some View {
        VStack(alignment: .leading, spacing: 16) {
            HStack(alignment: .firstTextBaseline) {
                Text(text).font(.system(size: 26, weight: .semibold)).tracking(-0.5).foregroundStyle(alarm ? Ink.red : Ink.text).lineLimit(2).textSelection(.enabled)
                Spacer()
                Text(note ?? (servers.count == 1 ? "1 server" : "\(servers.count) servers")).font(.system(size: 13, weight: .medium)).foregroundStyle(alarm ? Ink.red : Ink.text3)
            }
            ServerChips(names: servers)
        }
        .frame(maxWidth: .infinity, alignment: .leading).panel(padding: 22)
        .overlay { if alarm { RoundedRectangle(cornerRadius: Metrics.panel, style: .continuous).strokeBorder(Ink.red.opacity(0.7), lineWidth: 1.5) } }
    }
}
