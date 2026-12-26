// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct RootView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        if model.setup == .ready { main } else { WelcomeView() }
    }

    private var main: some View {
        @Bindable var model = model
        return NavigationSplitView {
            Sidebar().navigationSplitViewColumnWidth(min: 200, ideal: 224, max: 300)
        } detail: {
            NavigationStack(path: $model.path) {
                page.navigationDestination(for: String.self) { ServerView(name: $0) }
            }
            .toolbarBackgroundVisibility(.hidden, for: .windowToolbar)
            .toolbar {
                ToolbarSpacer(.flexible)
                ToolbarItem {
                    Button { model.openPalette() } label: { Label("Search", systemImage: "magnifyingglass") }.help("Search (⌘K)")
                }
                ToolbarSpacer(.fixed)
                ToolbarItem {
                    Button { } label: { Label("Add server", systemImage: "plus") }.help("Add a server (⌘N)")
                }
            }
        }
        .tint(Ink.accent)
        .overlay {
            if model.paletteOpen {
                ZStack(alignment: .top) {
                    Color.black.opacity(0.28).ignoresSafeArea().onTapGesture { model.paletteOpen = false }
                    Palette().padding(.top, 120)
                }
                .transition(.opacity.combined(with: .scale(scale: 0.98, anchor: .top)))
            }
        }
        .animation(.smooth(duration: 0.2), value: model.paletteOpen)
    }

    @ViewBuilder private var page: some View {
        switch model.page {
        case .home, .group: HomeView()
        case .activity: ActivityView()
        case .run: RunView()
        case .playbooks: PlaybooksView()
        }
    }
}

private struct Sidebar: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        @Bindable var model = model
        List(selection: Binding(get: { model.page }, set: { model.show($0) })) {
            Label("Fleet", systemImage: "server.rack").badge(model.insights.count).tag(AppModel.Page.home)
            Label("Activity", systemImage: "waveform.path.ecg").tag(AppModel.Page.activity)
            Label("Run", systemImage: "apple.terminal").tag(AppModel.Page.run)
            Label("Playbooks", systemImage: "book.closed").tag(AppModel.Page.playbooks)
            Section("Groups") {
                ForEach(model.groups, id: \.self) { group in
                    Label(group, systemImage: "square.stack.3d.up").badge(Text("\(model.servers.filter { $0.group == group }.count)").foregroundStyle(.secondary)).tag(AppModel.Page.group(group))
                }
            }
        }
        .listStyle(.sidebar)
        .safeAreaInset(edge: .bottom) {
            HStack(spacing: 9) {
                Light(health: .ok, size: 7)
                Text("Connected").font(.system(size: 11.5)).foregroundStyle(.secondary)
                Spacer()
            }
            .padding(.horizontal, 18).padding(.vertical, 14)
        }
    }
}

/// The fleet in the menu bar.
struct MenuBarView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(model.headline).font(.system(size: 17, weight: .semibold)).tracking(-0.3)
            ForEach(model.insights) { insight in
                HStack(alignment: .firstTextBaseline, spacing: 10) {
                    Light(health: .attention)
                    VStack(alignment: .leading, spacing: 2) {
                        Text(insight.title).font(.system(size: 13, weight: .medium))
                        Text(insight.detail).font(.system(size: 12)).foregroundStyle(.secondary)
                    }
                }
            }
            Divider()
            HStack {
                Button("Open Fleet") { openWindow(id: "main"); NSApp.activate() }.buttonStyle(.glassProminent)
                Spacer()
                Button("Quit") { NSApp.terminate(nil) }.buttonStyle(.glass)
            }
        }
        .padding(18).frame(width: 330)
    }
}
