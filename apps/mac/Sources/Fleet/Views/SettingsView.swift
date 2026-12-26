// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import ServiceManagement
import SwiftUI

struct SettingsView: View {
    @Environment(AppModel.self) private var model
    @AppStorage("notify") private var notify = true
    @AppStorage("look") private var look = Look.system
    @AppStorage("menuBar") private var menuBar = true
    @State private var atLogin = SMAppService.mainApp.status == .enabled
    @State private var tab: Int
    @State private var updates: API.Updates?
    @State private var checking = false
    @State private var problem: String?

    init(tab: Int = 0) { _tab = State(initialValue: tab) }

    var body: some View {
        @Bindable var model = model
        TabView(selection: $tab) {
            Tab(value: 0) {
                Form {
                    Section("Appearance") {
                        Explained("Colors", "Light, dark, or as the system has them") {
                            Picker("Colors", selection: $look) { ForEach(Look.allCases, id: \.self) { Text($0.words).tag($0) } }.labelsHidden().fixedSize()
                        }
                        Explained("Text size", "Everything in the window grows with it. ⌘+ and ⌘– do the same") {
                            HStack {
                                Button("Smaller") { model.zoom(by: -0.1) }.disabled(model.zoom <= 0.85)
                                Text("\(Int((model.zoom * 100).rounded()))%").frame(width: 42)
                                Button("Larger") { model.zoom(by: 0.1) }.disabled(model.zoom >= 1.4)
                            }
                        }
                        Explained("Details beside lists", "What is picked in a list is explained beside it") { Toggle("Details beside lists", isOn: $model.details).labelsHidden() }
                    }
                    Section("While you do something else") {
                        Explained("Tell me when a server needs me", "With a notification, while this window is not in front") { Toggle("Tell me when a server needs me", isOn: $notify).labelsHidden() }
                        Explained("Show in the menu bar", "How your servers are, at a glance and without this window") { Toggle("Show in the menu bar", isOn: $menuBar).labelsHidden() }
                        Explained("Open when I log in", "So that nothing is missed after a restart of this Mac") { Toggle("Open when I log in", isOn: Binding(get: { atLogin }, set: { openAtLogin($0) })).labelsHidden() }
                    }
                }
                .onChange(of: look) { look.apply() }
            } label: { Label("General", systemImage: "gearshape") }
            Tab(value: 1) {
                Form {
                    if let notices = model.features.notices {
                        ForEach(notices.targets, id: \.id) { target in
                            Section(target.shown) {
                                ForEach(notices.events.filter { target.events.contains($0.id) }, id: \.id) { Text($0.title) }
                            }
                        }
                    }
                }
            } label: { Label("Notifications", systemImage: "bell") }
            Tab(value: 2) { backup } label: { Label("Backup", systemImage: "externaldrive") }
            Tab(value: 3) { appUpdates } label: { Label("Updates", systemImage: "arrow.down.circle") }
            Tab(value: 4) { controller } label: { Label("Fleet", systemImage: "point.3.connected.trianglepath.dotted") }
        }
        .formStyle(.grouped).toggleStyle(.switch).font(.reading).monospacedDigit().tint(Ink.text2)
        .frame(width: 580 * Metrics.zoom, height: 410 * Metrics.zoom)
    }

    private func openAtLogin(_ on: Bool) {
        do { if on { try SMAppService.mainApp.register() } else { try SMAppService.mainApp.unregister() } } catch { model.report(error) }
        // The system may want a yes in its own settings first.
        if SMAppService.mainApp.status == .requiresApproval { SMAppService.openSystemSettingsLoginItems() }
        atLogin = SMAppService.mainApp.status == .enabled
    }

    private var backup: some View {
        Form {
            if let backups = model.features.backups {
                if let plan = backups.schedule {
                    LabeledContent("Schedule", value: plan.every.flatMap { $0.isEmpty ? nil : "Every " + $0 } ?? "Off")
                    if let keep = plan.keep { LabeledContent("Keep", value: "\(keep)") }
                }
                ForEach(backups.backups) { file in
                    LabeledContent(file.created.formatted(), value: file.bytes.size)
                    Text(file.file).font(.code()).textSelection(.enabled)
                }
                Button("Back up now") { model.attempt { try await model.client?.makeBackup() } }.disabled(model.client == nil)
            } else { Text("No backup information available") }
        }
    }

    private var controller: some View {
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
                    Text(model.updating.map(Self.words) ?? problem ?? (updates.map { $0.available ? "" : "Fleet is up to date" } ?? "")).font(.quiet).foregroundStyle(problem == nil ? AnyShapeStyle(.secondary) : AnyShapeStyle(Ink.red)).lineLimit(2)
                    Spacer()
                    if updates?.available == true && updates?.canApply == true { Button("Update Fleet") { model.updateFleet() }.buttonStyle(.strong).disabled(model.updating != nil) }
                    Button("Check now") { Task { await check(true) } }.disabled(checking || model.updating != nil || model.client == nil)
                }
            } header: { Text("Fleet controller") }
        }
        .task(id: model.updating == nil) { await check(false) }
    }

    private var appUpdates: some View {
        Form {
            Section {
                LabeledContent("Version", value: model.updater.current)
                HStack {
                    if model.updater.working { ProgressView().controlSize(.small) }
                    Text(model.updater.text).font(.quiet).foregroundStyle(model.updater.problem ? AnyShapeStyle(Ink.red) : AnyShapeStyle(.secondary)).lineLimit(3)
                    Spacer()
                    switch model.updater.phase {
                    case .available: Button("Update the app") { model.updater.update() }.buttonStyle(.strong)
                    case .installed: Button("Restart now") { model.updater.restart() }.buttonStyle(.strong)
                    default: Button("Check now") { model.updater.check() }.disabled(model.updater.working)
                    }
                }
            } header: { Text("This app") }
        }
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

/// Light, dark, or whatever the system has.
enum Look: String, CaseIterable {
    case system, light, dark
    var words: String { switch self { case .system: "As the system"; case .light: "Light"; case .dark: "Dark" } }
    func apply() { NSApp.appearance = switch self { case .system: nil; case .light: NSAppearance(named: .aqua); case .dark: NSAppearance(named: .darkAqua) } }
    static var chosen: Look { UserDefaults.standard.string(forKey: "look").flatMap(Look.init(rawValue:)) ?? .system }
}

/// A setting, what it does in a sentence, and its control.
struct Explained<Control: View>: View {
    var title, about: String
    @ViewBuilder var control: Control
    init(_ title: String, _ about: String, @ViewBuilder control: () -> Control) { self.title = title; self.about = about; self.control = control() }
    var body: some View { LabeledContent { control } label: { Text(title); Text(about) } }
}
