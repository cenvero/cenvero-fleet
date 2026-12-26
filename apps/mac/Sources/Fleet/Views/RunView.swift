// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// One command on many servers. Equal answers are shown once.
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
                        Text("$").font(.unit(22, .medium)).foregroundStyle(Glow.accent)
                        TextField("Command", text: $runner.command, prompt: Text("uptime").foregroundStyle(Glow.text3.opacity(0.6)))
                            .textFieldStyle(.plain).font(.unit(22, .medium)).focused($typing).onSubmit { runner.run(in: model) }
                        if runner.phase == .running {
                            Button { runner.stop(in: model) } label: { Text("Stop").font(.system(size: 15, weight: .semibold)).padding(.horizontal, 14) }.buttonStyle(.glass).controlSize(.extraLarge)
                        } else {
                            Button { runner.run(in: model) } label: { Text("Run").font(.system(size: 15, weight: .semibold)).padding(.horizontal, 14) }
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
            let common = runner.groups.max { $0.servers.count < $1.servers.count }
            LazyVGrid(columns: [GridItem(.adaptive(minimum: 420), spacing: 16, alignment: .top)], alignment: .leading, spacing: 16) {
                ForEach(runner.groups) { group in AnswerPanel(group: group, odd: runner.groups.count > 1 && group != common) }
                if !runner.pending.isEmpty { WaitingPanel(servers: runner.pending) }
            }
        }
        .onAppear { typing = true }
        .confirmationDialog(runner.question ?? "", isPresented: Binding(get: { runner.question != nil }, set: { if !$0 { runner.question = nil } })) {
            Button("Run it") { runner.run(in: model, confirmed: true) }
        }
    }

    /// Groups as switches, and a menu for single servers.
    private var targets: some View {
        let runner = model.runner
        return HStack(spacing: 8) {
            Text("On").foregroundStyle(Glow.text3)
            ForEach(model.groups, id: \.self) { group in
                let names = Set(model.servers.filter { $0.group == group }.map(\.name)), on = names.isSubset(of: runner.targets)
                TargetChip(text: group, on: on) { if on { runner.targets.subtract(names) } else { runner.targets.formUnion(names) } }
            }
            Menu("Choose") {
                Button("All") { runner.targets = Set(model.servers.map(\.name)) }
                Button("None") { runner.targets = [] }
                Divider()
                ForEach(model.servers) { server in
                    Toggle(server.name, isOn: Binding(get: { runner.targets.contains(server.name) }, set: { if $0 { runner.targets.insert(server.name) } else { runner.targets.remove(server.name) } }))
                }
            }
            .menuStyle(.borderlessButton).fixedSize().foregroundStyle(Glow.accent).padding(.leading, 6)
            Spacer()
            Text(runner.targets.count == 1 ? "1 server" : "\(runner.targets.count) servers").font(.unit(13, .medium)).contentTransition(.numericText())
        }
        .font(.system(size: 13, weight: .medium))
    }
}

private struct TargetChip: View {
    var text: String
    var on: Bool
    var toggle: () -> Void
    var body: some View {
        Button(action: toggle) {
            Text(text).padding(.horizontal, 12).frame(height: 28).foregroundStyle(on ? Color(hex: 0x1D1006) : Glow.text)
                .background(on ? AnyShapeStyle(Glow.accent) : AnyShapeStyle(.white.opacity(0.10)), in: Capsule())
                .overlay { Capsule().strokeBorder(.white.opacity(0.14)) }
        }
        .buttonStyle(.plain).accessibilityAddTraits(on ? .isSelected : [])
    }
}

private struct WaitingPanel: View {
    var servers: [String]
    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            HStack(spacing: 10) { ProgressView().controlSize(.small); Text("No answer yet").font(.title) }
            Text(servers.joined(separator: "  ")).font(.unit(12.5)).foregroundStyle(Ink.text2)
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
                if group.exitCode != 0 && group.status == "failed" { Text("exit \(group.exitCode)").font(.unit(12)).foregroundStyle(Ink.text3) }
            }
            LazyVGrid(columns: [GridItem(.adaptive(minimum: 84, maximum: 150), spacing: 6, alignment: .leading)], alignment: .leading, spacing: 6) {
                ForEach(group.servers, id: \.self) { name in
                    Button { model.open(name) } label: {
                        Text(name).font(.unit(12.5, .medium)).lineLimit(1).padding(.horizontal, 10).frame(height: 24).background(Ink.text.opacity(0.07), in: Capsule())
                    }
                    .buttonStyle(.plain)
                }
            }
            ScrollView {
                Text(group.output.isEmpty ? "No output" : group.output).font(.unit(13)).foregroundStyle(group.output.isEmpty ? Ink.text3 : Ink.text).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading)
            }
            .frame(maxHeight: 320).fixedSize(horizontal: false, vertical: true)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .panel(padding: 22)
        .overlay { if alarm { RoundedRectangle(cornerRadius: Metrics.panel, style: .continuous).strokeBorder(Ink.red.opacity(0.7), lineWidth: 1.5) } }
    }
}
