// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// A command of one's own on many servers. It is in the menu and the search, not
/// in the sidebar: what people do every day has buttons.
struct RunView: View {
    @Environment(AppModel.self) private var model
    @FocusState private var typing: Bool

    var body: some View {
        @Bindable var runner = model.runner
        Page {
            PageHeader(title: runner.title, subtitle: runner.subtitle)
            VStack(alignment: .leading, spacing: 18) {
                HStack(spacing: 14) {
                    TextField("Command", text: $runner.command, prompt: Text("What should the servers run?")).typed().focused($typing).onSubmit { runner.run(in: model) }
                    if runner.phase == .running { Button("Stop") { runner.stop(in: model) }.buttonStyle(.pill(.soft, 50)) }
                    else { Button("Run") { runner.run(in: model) }.buttonStyle(.pill(.main, 50)).disabled(runner.command.isEmpty || runner.targets.isEmpty) }
                }
                ServerPicker(chosen: $runner.targets)
            }
            LazyVGrid(columns: [GridItem(.adaptive(minimum: 420), spacing: 24, alignment: .top)], alignment: .leading, spacing: 24) {
                ForEach(runner.groups) { group in AnswerPanel(group: group, odd: runner.common != nil && group != runner.common) }
                if !runner.pending.isEmpty { WaitingPanel(servers: runner.pending) }
            }
        }
        .onAppear { typing = true }
        .confirmationDialog(runner.question ?? "", isPresented: Binding(get: { runner.question != nil }, set: { if !$0 { runner.question = nil } })) {
            Button("Run it") { runner.run(in: model, confirmed: true) }
        }
    }
}

private struct WaitingPanel: View {
    var servers: [String]
    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            HStack(spacing: 10) { ProgressView().controlSize(.small); Text("No answer yet").font(.title) }
            ServerChips(names: servers)
        }
        .frame(maxWidth: .infinity, alignment: .leading).panel()
    }
}

private struct AnswerPanel: View {
    @Environment(AppModel.self) private var model
    var group: AnswerGroup
    var odd: Bool

    private var title: String {
        let n = group.servers.count
        return switch group.status {
        case "staged": n == 1 ? "Waits for approval" : "\(n) wait for approval"
        case "blocked": "Your rules don’t allow this"
        case "error": n == 1 ? "Could not be asked" : "\(n) could not be asked"
        case "timeout": n == 1 ? "Took too long" : "\(n) took too long"
        case "cancelled": "Stopped"
        default: odd ? (n == 1 ? "1 is different" : "\(n) are different") : (n == 1 ? group.servers[0] : "\(n) gave the same answer")
        }
    }

    var body: some View {
        let alarm = odd || !["ok", "staged", "cancelled"].contains(group.status)
        VStack(alignment: .leading, spacing: 14) {
            HStack {
                Text(title).font(.title).foregroundStyle(alarm ? Ink.red : Ink.text)
                Spacer()
                if group.status == "staged" { Button("Review") { model.show(.approvals) }.buttonStyle(.soft) }
            }
            ServerChips(names: group.servers)
            ScrollView {
                Text(group.output.isEmpty ? "Done, nothing to say" : group.output).font(.code(13)).foregroundStyle(group.output.isEmpty ? Ink.text3 : Ink.text).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading)
            }
            .frame(maxHeight: 320).fixedSize(horizontal: false, vertical: true)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .panel()
    }
}
