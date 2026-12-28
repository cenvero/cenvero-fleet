// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import SwiftUI

@main
struct FleetApp: App {
    @State private var model = AppModel()
    @AppStorage("menuBar") private var menuBar = true
    init() { quietScrollBars() }

    var body: some Scene {
        Window("Fleet", id: "main") {
            RootView()
                .sheet(isPresented: Binding(get: { model.guardedServer != nil }, set: { if !$0 { model.guardedServer = nil } })) {
                    if let server = model.guardedServer { NewGuardedChange(server: server).environment(model) }
                }
                .environment(model).id(model.zoom)
                .frame(minWidth: 900, minHeight: 600)
                .onReceive(NotificationCenter.default.publisher(for: NSApplication.didResignActiveNotification)) { _ in model.look(false) }
                .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in model.look(true) }
                .onAppear { Look.chosen.apply() }
                .task { await Snapshots.takeIfAsked(model) }
                .task { await LiveTest.runIfAsked(model) }
                .task { await model.stayConnected() }
                .task { if !model.isDemo { await model.updater.checkDaily() } }
        }
        .defaultSize(width: 1440, height: 940)
        .windowToolbarStyle(.unified).windowBackgroundDragBehavior(.enabled)
        .commands {
            CommandGroup(replacing: .newItem) {
                Button("Add Server…") { model.addingServer = true }.keyboardShortcut("n")
                Button("New Group…") { model.newGroup(with: model.chosen) }.keyboardShortcut("n", modifiers: [.command, .shift])
            }
            SidebarCommands()
            CommandGroup(after: .toolbar) {
                Button("Search…") { model.openPalette() }.keyboardShortcut("k")
                Button("Larger") { model.zoom(by: 0.1) }.keyboardShortcut("+")
                Button("Smaller") { model.zoom(by: -0.1) }.keyboardShortcut("-")
                Button("Actual Size") { model.zoom(by: 0) }.keyboardShortcut("0")
                Toggle("Details of What Is Picked", isOn: Binding(get: { model.details }, set: { model.details = $0 })).keyboardShortcut("i", modifiers: [.command, .option])
                Divider()
                Button("Back") { model.goBack() }.keyboardShortcut("[").disabled(!model.canGoBack)
                Button("Forward") { model.goForward() }.keyboardShortcut("]").disabled(!model.canGoForward)
                Divider()
                ForEach(Destination.main, id: \.self) { MenuPlace(place: $0).environment(model) }
                ForEach(Destination.sections, id: \.title) { section in Section(section.title) { ForEach(section.places, id: \.self) { MenuPlace(place: $0).environment(model) } } }
            }
            CommandMenu("Server") {
                // The open server, or the marked ones.
                let names = model.chosen
                Group {
                    Button("Open a Shell") { if let name = names.first { model.terminal(on: name) } }.keyboardShortcut("t").disabled(names.count != 1 || model.server(names.first ?? "")?.hasTerminal == false)
                    Button("Browse Files") { if let name = names.first { model.files.begin(name); model.show(.files) } }.keyboardShortcut("f", modifiers: [.command, .shift]).disabled(names.count != 1)
                    Divider()
                    Button("Look for Updates") { model.jobs.ask("check-updates", on: names, in: model) }.keyboardShortcut("u")
                    Button("Install Updates…") { model.jobs.ask("install-updates", on: names, in: model) }
                    Button("Restart a Service…") { model.jobs.ask("service", on: names, with: ["action": "restart"], in: model) }.disabled(!model.jobs.can("service", names.compactMap(model.server)))
                    Button("Restart…") { model.jobs.ask("restart", on: names, in: model) }.keyboardShortcut("r", modifiers: [.command, .shift])
                }
                .disabled(names.isEmpty)
                Divider()
                if model.page == .terminal, model.features.has("guards"), let tab = model.terminals.current {
                    Button("Try Something Risky…") { model.guardedServer = tab.server }
                }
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

        MenuBarExtra(isInserted: $menuBar) { MenuBarView().environment(model) } label: {
            // Always the F, so that one knows whose it is; a number says how much needs somebody.
            let needs = model.needing
            HStack(spacing: 3) { Image(nsImage: FleetMark.menuBar); if needs > 0 { Text("\(needs)") } }.accessibilityLabel(needs == 0 ? "Fleet" : "Fleet, \(needs) to look at")
        }
        .menuBarExtraStyle(.window)
    }
}

/// A place in the View menu, with its key.
private struct MenuPlace: View {
    @Environment(AppModel.self) private var model
    var place: Destination
    var body: some View {
        Button(place.title) { model.visit(place) }.keyboardShortcut(place.key.map { KeyboardShortcut(KeyEquivalent($0)) }).disabled(!model.offers(place))
    }
}
