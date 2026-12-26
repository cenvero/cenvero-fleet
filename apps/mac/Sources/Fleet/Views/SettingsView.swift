// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct SettingsView: View {
    @Environment(AppModel.self) private var model
    @AppStorage("notify") private var notify = true
    @State private var updates: API.Updates?
    @State private var checking = false
    @State private var problem: String?

    var body: some View {
        Form {
            Section {
                LabeledContent("Version", value: model.hello?.version ?? "Not connected")
                if let updates {
                    LabeledContent("Newest", value: updates.latest ?? updates.current)
                    if updates.available, let manager = updates.managedBy, !manager.isEmpty, let command = updates.command {
                        LabeledContent("Installed by \(manager)") { Text(command).font(.code(12)).textSelection(.enabled) }
                    }
                    if let error = updates.error { Text(error).foregroundStyle(Ink.red) }
                }
                HStack {
                    if checking || model.updating != nil { ProgressView().controlSize(.small) }
                    Text(model.updating.map(Self.words) ?? problem ?? (updates.map { $0.available ? "" : "Fleet is up to date." } ?? "")).font(.system(size: 12.5)).foregroundStyle(problem == nil ? AnyShapeStyle(.secondary) : AnyShapeStyle(Ink.red)).lineLimit(2)
                    Spacer()
                    if updates?.available == true && updates?.canApply == true { Button("Update Fleet") { model.updateFleet() }.buttonStyle(.pill(.main, 32)).disabled(model.updating != nil) }
                    Button("Check now") { Task { await check(true) } }.disabled(checking || model.updating != nil || model.client == nil)
                }
            } header: { Text("Fleet controller") } footer: { Text("Does the work on this Mac and connects to your servers. It updates itself and the agents, separately from this app.") }
            Section {
                LabeledContent("Version", value: model.updater.current)
                HStack {
                    if model.updater.working { ProgressView().controlSize(.small) }
                    Text(model.updater.text).font(.system(size: 12.5)).foregroundStyle(model.updater.problem ? AnyShapeStyle(Ink.red) : AnyShapeStyle(.secondary)).lineLimit(3)
                    Spacer()
                    switch model.updater.phase {
                    case .available: Button("Update the app") { model.updater.update() }.buttonStyle(.pill(.main, 32))
                    case .installed: Button("Restart now") { model.updater.restart() }.buttonStyle(.pill(.main, 32))
                    default: Button("Check now") { model.updater.check() }.disabled(model.updater.working)
                    }
                }
                Toggle("Tell me when a server needs me", isOn: $notify)
            } header: { Text("This app") } footer: { Text("Only shows and controls. It has versions of its own and updates apart from the Fleet controller.") }
        }
        .formStyle(.grouped).frame(width: 580).fixedSize(horizontal: false, vertical: true)
        .task(id: model.updating == nil) { await check(false) }
    }

    private func check(_ ask: Bool) async {
        guard let client = model.client else { return }
        checking = true
        defer { checking = false }
        do { (updates, problem) = (try await client.updates(check: ask), nil) } catch { problem = error.localizedDescription }
    }

    private static func words(_ step: Step) -> String {
        switch step.stage {
        case "download": "Downloading the new version"
        case "verify": "Checking both signatures"
        case "install": "Installing"
        case "agents": step.total.map { "Updating the agents, \(step.done ?? 0) of \($0)" } ?? "Updating the agents"
        default: step.summary ?? "Updating"
        }
    }
}
