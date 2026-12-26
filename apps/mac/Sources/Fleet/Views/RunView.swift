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
            Stage {
                VStack(alignment: .leading, spacing: 16) {
                    targets
                    HStack(spacing: 14) {
                        TextField("Command", text: $runner.command, prompt: Text("What should the servers run?").foregroundStyle(Glow.text3.opacity(0.7)))
                            .textFieldStyle(.plain).font(.system(size: 19)).focused($typing).onSubmit { runner.run(in: model) }
                        if runner.phase == .running {
                            Button { runner.stop(in: model) } label: { Text("Stop").font(.system(size: 15, weight: .semibold)).padding(.horizontal, 14) }.buttonStyle(.glass).controlSize(.extraLarge)
                        } else {
                            Button { runner.run(in: model) } label: { Text("Run").font(.system(size: 15, weight: .semibold)).foregroundStyle(Glow.onAccent).padding(.horizontal, 14) }
                                .buttonStyle(.glassProminent).tint(Glow.accent).controlSize(.extraLarge)
                                .disabled(runner.command.isEmpty || runner.targets.isEmpty)
                        }
                    }
                    .padding(.leading, 20).padding(.trailing, 12).frame(height: 66)
                    .background(.black.opacity(0.32), in: RoundedRectangle(cornerRadius: 14, style: .continuous))
                    .overlay { RoundedRectangle(cornerRadius: 14, style: .continuous).strokeBorder(typing ? Glow.accent.opacity(0.6) : .white.opacity(0.12)) }
                }
                .padding(24)
            }
            LazyVGrid(columns: [GridItem(.adaptive(minimum: 420), spacing: 16, alignment: .top)], alignment: .leading, spacing: 16) {
                ForEach(runner.groups) { group in AnswerPanel(group: group, odd: runner.common != nil && group != runner.common) }
                if !runner.pending.isEmpty { WaitingPanel(servers: runner.pending) }
            }
        }
        .onAppear { typing = true }
        .confirmationDialog(runner.question ?? "", isPresented: Binding(get: { runner.question != nil }, set: { if !$0 { runner.question = nil } })) {
            Button("Run it") { runner.run(in: model, confirmed: true) }
        }
    }

    private var targets: some View {
        @Bindable var runner = model.runner
        return HStack(spacing: 12) {
            Text("On").foregroundStyle(Glow.text3)
            ServerPicker(chosen: $runner.targets)
            Spacer()
        }
        .font(.system(size: 13, weight: .medium))
    }
}

private struct WaitingPanel: View {
    var servers: [String]
    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            HStack(spacing: 10) { ProgressView().controlSize(.small); Text("No answer yet").font(.title) }
            ServerChips(names: servers)
        }
        .frame(maxWidth: .infinity, alignment: .leading).panel(padding: 22)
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
                if group.status == "staged" { Button("Review") { model.show(.approvals) }.buttonStyle(.glass) }
            }
            ServerChips(names: group.servers)
            ScrollView {
                Text(group.output.isEmpty ? "Done, nothing to say" : group.output).font(.code(12.5)).foregroundStyle(group.output.isEmpty ? Ink.text3 : Ink.text).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading)
            }
            .frame(maxHeight: 320).fixedSize(horizontal: false, vertical: true)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .panel(padding: 22)
        .overlay { if alarm { RoundedRectangle(cornerRadius: Metrics.panel, style: .continuous).strokeBorder(Ink.red.opacity(0.7), lineWidth: 1.5) } }
    }
}
