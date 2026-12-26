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
                .frame(minWidth: 1040, minHeight: 640)
                .task { await Snapshots.takeIfAsked(model) }
                .task { await LiveTest.runIfAsked(model) }
                .task { await model.stayConnected() }
                .task { if !model.isDemo { await model.updater.checkDaily() } }
        }
        .defaultSize(width: 1380, height: 900)
        .windowToolbarStyle(.unified(showsTitle: false))
        .commands {
            CommandGroup(replacing: .newItem) {
                Button("Add Server…") { model.addingServer = true }.keyboardShortcut("n")
            }
            CommandGroup(after: .toolbar) {
                Button("Search…") { model.openPalette() }.keyboardShortcut("k")
                Divider()
                Button("Fleet") { model.show(.home) }.keyboardShortcut("1")
                Button("Activity") { model.show(.activity) }.keyboardShortcut("2")
                Button("Run") { model.show(.run) }.keyboardShortcut("3")
                Button("Playbooks") { model.show(.playbooks) }.keyboardShortcut("4")
                Button("Approvals") { model.show(.approvals) }.keyboardShortcut("5")
            }
        }

        Settings { SettingsView().environment(model) }

        MenuBarExtra("Fleet", systemImage: model.insights.isEmpty ? "server.rack" : "exclamationmark.triangle.fill") {
            MenuBarView().environment(model)
        }
        .menuBarExtraStyle(.window)
    }
}
