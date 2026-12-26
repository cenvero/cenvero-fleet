// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct RunView: View {
    @Environment(AppModel.self) private var model
    @FocusState private var typing: Bool
    @State private var selected: String?

    var body: some View {
        @Bindable var runner = model.runner
        WorkSplit {
            Rows(items: runner.groups, selection: $selected, width: 640) {
                Head(runner.phase == .idle ? "Answers" : runner.title, more: runner.phase == .idle ? "" : runner.subtitle)
                if let problem = runner.problem { Text(problem.localizedDescription).foregroundStyle(Ink.red).padding(Metrics.edge) }
                if !runner.pending.isEmpty {
                    Line { Sign(kind: .running).padding(.trailing, 9); Text("Waiting for " + runner.pending.joined(separator: ", ")) }
                }
                Columns { Text("Answer").column(); Text("Servers").column(220); Text("State").column(130, end: true) }
                if runner.phase == .idle {
                    Beginning(title: "Run a command", text: "Servers with the same answer appear together") {
                        Button("Enter command") { model.details = true; typing = true }.buttonStyle(.normal)
                    }
                }
            } cells: { group in
                let failed = !["ok", "staged", "cancelled"].contains(group.status)
                Sign(kind: failed ? .failed : group.status == "staged" ? .waiting : .done).padding(.trailing, 9)
                Text(verbatim: group.output.isEmpty ? "No output" : group.output).font(.code()).column()
                Text(group.servers.joined(separator: ", ")).foregroundStyle(Ink.text2).column(220)
                Text(group.status == "staged" ? "Needs approval" : group.status == "ok" ? "OK" : group.status.capitalized)
                    .foregroundStyle(failed ? Ink.red : Ink.text2).column(130, end: true)
            }
        } details: {
            controls
            if let group = runner.groups.first(where: { $0.id == selected }) ?? runner.groups.first {
                Part(title: "Servers") {
                    ForEach(group.servers, id: \.self) { server in
                        Button { model.open(server) } label: { Fact(name: server, value: model.server(server)?.group ?? "") }.buttonStyle(.plain)
                    }
                }
                if group.status == "staged" { Button("Review") { model.show(.approvals) }.buttonStyle(.normal) }
                else { Fact(name: "Exit code", value: "\(group.exitCode)") }
                Text(verbatim: group.output).font(.code()).textSelection(.enabled)
            }
        }
        .onAppear { typing = true }
        .confirmationDialog(runner.question?.message ?? "", isPresented: Binding(get: { runner.question != nil }, set: { if !$0 { runner.question = nil } }), presenting: runner.question) { request in
            Button("Run it") { runner.run(in: model, confirming: request) }
        } message: { request in Text(verbatim: "\(request.command)\n\(model.targets(request.servers))") }
    }

    private var controls: some View {
        @Bindable var runner = model.runner
        return Part(title: "Command") {
            VStack(alignment: .leading, spacing: 12) {
                TextEditor(text: $runner.command).codeField("Command", height: 84).focused($typing)
                ServerPicker(chosen: $runner.targets)
                Text(model.targets(runner.targets.sorted())).foregroundStyle(Ink.text2)
                if runner.phase == .running { Button("Stop") { runner.stop(in: model) }.buttonStyle(.normal) }
                else {
                    Button("Run") { runner.run(in: model) }.buttonStyle(model.primary).keyboardShortcut(.return, modifiers: .command)
                        .disabled(runner.command.isEmpty || runner.targets.isEmpty)
                }
            }
        }
    }
}
