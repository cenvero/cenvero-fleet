// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct SettingsView: View {
    @Environment(AppModel.self) private var model
    @AppStorage("notify") private var notify = true
    @State private var updates: API.Updates?
    @State private var checking = false
    @State private var updating = false
    @State private var progress = ""
    @State private var problem: String?

    var body: some View {
        Form {
            Section {
                LabeledContent("Version", value: model.hello?.version ?? "Not connected")
                if let updates {
                    LabeledContent("Newest", value: updates.latest ?? updates.current)
                    if updates.available, let manager = updates.managedBy, !manager.isEmpty, let command = updates.command {
                        LabeledContent("Installed by \(manager)") { Text(command).font(.unit(12)).textSelection(.enabled) }
                    }
                    if let error = updates.error { Text(error).foregroundStyle(Ink.red) }
                }
                HStack {
                    if checking || updating { ProgressView().controlSize(.small) }
                    Text(updating ? (progress.isEmpty ? "Updating Fleet and the agents" : progress) : problem ?? (updates.map { $0.available ? "" : "Fleet is up to date." } ?? "")).font(.system(size: 12.5)).foregroundStyle(problem == nil ? AnyShapeStyle(.secondary) : AnyShapeStyle(Ink.red)).lineLimit(2)
                    Spacer()
                    if updates?.available == true && updates?.canApply == true { Button("Update Fleet") { update() }.buttonStyle(.glassProminent).disabled(updating) }
                    Button("Check now") { Task { await check(true) } }.disabled(checking || updating || model.client == nil)
                }
            } header: { Text("Fleet controller") } footer: { Text("Does the work on this Mac and connects to your servers. It updates itself and the agents, separately from this app.") }
            Section {
                LabeledContent("Version", value: model.updater.current)
                HStack {
                    if model.updater.working { ProgressView().controlSize(.small) }
                    Text(model.updater.text).font(.system(size: 12.5)).foregroundStyle(model.updater.problem ? AnyShapeStyle(Ink.red) : AnyShapeStyle(.secondary)).lineLimit(3)
                    Spacer()
                    switch model.updater.phase {
                    case .available: Button("Update the app") { model.updater.update() }.buttonStyle(.glassProminent)
                    case .installed: Button("Restart now") { model.updater.restart() }.buttonStyle(.glassProminent)
                    default: Button("Check now") { model.updater.check() }.disabled(model.updater.working)
                    }
                }
                Toggle("Tell me when a server needs me", isOn: $notify)
            } header: { Text("This app") } footer: { Text("Only shows and controls. It has versions of its own and updates apart from the Fleet controller.") }
        }
        .formStyle(.grouped).frame(width: 520).fixedSize(horizontal: false, vertical: true)
        .task { await check(false) }
    }

    private func check(_ ask: Bool) async {
        guard let client = model.client else { return }
        checking = true
        defer { checking = false }
        do { (updates, problem) = (try await client.updates(check: ask), nil) } catch { problem = error.localizedDescription }
    }

    private func update() {
        guard let client = model.client else { return }
        (updating, problem, progress) = (true, nil, "")
        Task {
            defer { updating = false }
            do {
                try await model.finish(try await client.applyUpdate()) { progress = $0.split(separator: "\n").last.map(String.init) ?? progress }
                // The daemon still runs the old release; connecting again restarts it.
                model.tryAgain()
                await check(false)
            } catch { problem = error.localizedDescription }
        }
    }
}
