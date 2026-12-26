// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import SwiftUI

@main
struct FleetApp: App {
    @State private var model = AppModel()

    var body: some Scene {
        Window("Fleet", id: "main") {
            RootView()
                .environment(model)
                .frame(minWidth: 960, minHeight: 640)
                .task { await Snapshots.takeIfAsked(model) }
                .task { await LiveTest.runIfAsked(model) }
                .task { await model.stayConnected() }
                .task { if !model.isDemo { await model.updater.checkDaily() } }
        }
        .defaultSize(width: 1380, height: 900)
        .windowStyle(.hiddenTitleBar).windowBackgroundDragBehavior(.enabled)
        .commands {
            CommandGroup(replacing: .newItem) {
                Button("Add Server…") { model.addingServer = true }.keyboardShortcut("n")
            }
            CommandGroup(after: .toolbar) {
                Button("Search…") { model.openPalette() }.keyboardShortcut("k")
                Button(model.sidebarHidden ? "Show Sidebar" : "Hide Sidebar") { model.sidebarHidden.toggle() }.keyboardShortcut("s", modifiers: [.command, .control])
                Divider()
                Button("Overview") { model.show(.home) }.keyboardShortcut("1")
                Button("Activity") { model.show(.activity) }.keyboardShortcut("2")
                Button("Updates") { model.show(.updates) }.keyboardShortcut("3")
                Button("Compare") { model.show(.compare) }.keyboardShortcut("4")
                Button("Playbooks") { model.show(.playbooks) }.keyboardShortcut("5")
                Button("Approvals") { model.show(.approvals) }.keyboardShortcut("6")
            }
            CommandMenu("Server") {
                // The open server, or the marked ones.
                let names = model.chosen
                Group {
                    Button("Open Terminal") { if let name = names.first { model.openTerminal(name) } }.keyboardShortcut("t").disabled(names.count != 1 || model.server(names.first ?? "")?.hasTerminal == false)
                    Divider()
                    Button("Look for Updates") { model.jobs.ask("check-updates", on: names, in: model) }.keyboardShortcut("u")
                    Button("Install Updates…") { model.jobs.ask("install-updates", on: names, in: model) }
                    Button("Restart a Service…") { model.jobs.ask("service", on: names, with: ["action": "restart"], in: model) }.disabled(!model.jobs.can("service", names.compactMap(model.server)))
                    Button("Restart…") { model.jobs.ask("restart", on: names, in: model) }.keyboardShortcut("r", modifiers: [.command, .shift])
                }
                .disabled(names.isEmpty)
                Divider()
                Button("Run a Command…") { model.show(.run) }
            }
        }

        WindowGroup("Terminal", id: "terminal", for: String.self) { $server in
            if let server { TerminalWindow(server: server).environment(model) }
        }
        .defaultSize(width: 820, height: 520)
        .restorationBehavior(.disabled)
        .commandsRemoved()

        Settings { SettingsView().environment(model) }

        MenuBarExtra("Fleet", systemImage: model.insights.isEmpty ? "server.rack" : "exclamationmark.triangle.fill") {
            MenuBarView().environment(model)
        }
        .menuBarExtraStyle(.window)
    }
}
