// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct RunView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.pageWidth) private var width
    @FocusState private var typing: Bool
    @State private var selected: String?

    var body: some View {
        @Bindable var runner = model.runner
        VStack(spacing: 0) {
            controls
            if runner.phase != .idle || runner.problem != nil {
                Ink.line.frame(height: 1)
                WorkSplit(beside: picked != nil, close: { selected = nil }) { answers } details: { if let picked { about(picked) } }
            } else { Spacer(minLength: 0) }
        }
        .font(.reading)
        // What the first ones said is what one wants to read next.
        .onChange(of: runner.groups.first?.id) { selected = width < 760 ? nil : runner.groups.first?.id }
        .onAppear { typing = true }
        .confirmationDialog(runner.question?.message ?? "", isPresented: Binding(get: { runner.question != nil }, set: { if !$0 { runner.question = nil } }), presenting: runner.question) { request in
            Button("Run it") { runner.run(in: model, confirming: request) }
        } message: { request in Text(verbatim: "\(request.command)\n\(model.targets(request.servers))") }
    }

    private var picked: AnswerGroup? { model.runner.groups.first { $0.id == selected } }

    private var answers: some View {
        let runner = model.runner
        return Rows(items: runner.groups, selection: $selected, width: 640) {
            Head(runner.title, more: runner.subtitle)
            if let problem = runner.problem { Text(problem.localizedDescription).foregroundStyle(Ink.red).padding(Metrics.edge) }
            if !runner.pending.isEmpty {
                Line { Sign(kind: .running).padding(.trailing, 9); Text("Waiting for " + runner.pending.joined(separator: ", ")) }
            }
            Columns { Text("Answer").column(); Text("Servers").column(220); Text("State").column(130, end: true) }
        } cells: { group in
            let failed = failed(group)
            Sign(kind: failed ? .failed : group.status == "staged" ? .waiting : .done).padding(.trailing, 9)
            Text(verbatim: group.output.isEmpty ? "No output" : group.output).font(.code()).column()
            Text(group.servers.joined(separator: ", ")).foregroundStyle(Ink.text2).column(220)
            Text(group.status == "staged" ? "Needs approval" : group.status == "ok" ? "OK" : group.status.capitalized)
                .foregroundStyle(failed ? Ink.red : Ink.text2).column(130, end: true)
        }
    }

    @ViewBuilder private func about(_ group: AnswerGroup) -> some View {
        Part(title: "Servers") {
            ForEach(group.servers, id: \.self) { server in
                Button { model.open(server) } label: { Fact(name: server, value: model.server(server)?.group ?? "") }.buttonStyle(.plain)
            }
            // Two that do not say the same are best looked at next to each other.
            if let other = model.runner.groups.first(where: { $0.id != group.id })?.servers.first, let one = group.servers.first {
                Button("\(one) beside \(other)") { model.open(one, beside: other) }.buttonStyle(.normal).padding(.top, 8)
            }
        }
        Part(title: "Answer") {
            if group.status == "staged" { Button("Review") { model.show(.approvals) }.buttonStyle(.normal) } else { Fact(name: "Exit code", value: "\(group.exitCode)") }
            Text(verbatim: group.output).font(.code()).textSelection(.enabled).padding(.top, 4)
        }
    }

    private func failed(_ group: AnswerGroup) -> Bool { !["ok", "staged", "cancelled"].contains(group.status) }

    /// What to run and where: first on the page, as it is what one came for.
    private var controls: some View {
        @Bindable var runner = model.runner
        return VStack(alignment: .leading, spacing: 12) {
            Text("The same command on as many servers as you like. Those with the same answer appear together").foregroundStyle(Ink.text2).lineLimit(2)
            TextEditor(text: $runner.command).codeField("Command", height: 76).focused($typing)
            HStack(spacing: 12) {
                ServerPicker(chosen: $runner.targets)
                Text(model.targets(runner.targets.sorted())).foregroundStyle(Ink.text2).lineLimit(1)
                Spacer(minLength: 0)
                if runner.phase == .running { Button("Stop") { runner.stop(in: model) }.buttonStyle(.normal) }
                else {
                    Button("Run") { runner.run(in: model) }.buttonStyle(model.primary).keyboardShortcut(.return, modifiers: .command)
                        .disabled(runner.command.isEmpty || runner.targets.isEmpty).help("Run it (⌘⏎)")
                }
            }
        }
        .padding(.horizontal, Metrics.edge).padding(.top, 16).padding(.bottom, 18)
    }
}
