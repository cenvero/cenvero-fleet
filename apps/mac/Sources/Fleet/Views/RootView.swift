// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct RootView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        if model.setup == .ready { main } else { WelcomeView() }
    }

    private var main: some View {
        @Bindable var model = model
        @Bindable var jobs = model.jobs
        return NavigationSplitView {
            Sidebar().navigationSplitViewColumnWidth(min: 200, ideal: 224, max: 300)
        } detail: {
            NavigationStack(path: $model.path) {
                page.modifier(Tools())
                    // Every server has a page of its own: nothing of the last one may stay when one follows the other.
                    .navigationDestination(for: String.self) { ServerView(name: $0).id($0).modifier(Tools()) }
            }
        }
        .sheet(isPresented: $model.addingServer) { AddServer().environment(model) }
        .sheet(item: $jobs.question) { JobQuestion(question: $0).environment(model) }
        .alert(model.removing.map { $0.problem == nil ? "Remove \($0.server) from Fleet?" : "The agent on \($0.server) could not be removed" } ?? "",
               isPresented: Binding(get: { model.removing != nil }, set: { if !$0 { model.removing = nil } }), presenting: model.removing) { removal in
            Button(removal.problem == nil ? "Remove" : "Take It off the List", role: .destructive) { model.remove(removal) }
            Button("Cancel", role: .cancel) {}
        } message: { removal in
            Text(removal.problem == nil ? "Fleet removes its agent there and forgets the server. The server itself and everything on it stays as it is." : "Probably the server does not answer. You can take it off the list anyway; the agent then stays on it.")
        }
        .onAppear { model.openTerminal = { openWindow(id: "terminal", value: $0) } }
        .overlay(alignment: .bottom) {
            if let notice = model.notice { NoticeView(notice: notice).padding(.bottom, 24).transition(.move(edge: .bottom).combined(with: .opacity)) }
        }
        .animation(.smooth(duration: 0.3), value: model.notice)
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
        case .updates: UpdatesView()
        case .compare: CompareView()
        case .run: RunView()
        case .playbooks: PlaybooksView()
        case .approvals: ApprovalsView()
        }
    }
}

/// The buttons in the toolbar, on every page.
private struct Tools: ViewModifier {
    @Environment(AppModel.self) private var model
    func body(content: Content) -> some View {
        content.toolbarBackgroundVisibility(.hidden, for: .windowToolbar).toolbar {
            ToolbarSpacer(.flexible)
            ToolbarItem { JobsButton() }
            ToolbarSpacer(.fixed)
            ToolbarItem {
                Button { model.openPalette() } label: { Label("Search", systemImage: "magnifyingglass") }.help("Search (⌘K)")
            }
            ToolbarSpacer(.fixed)
            ToolbarItem {
                Button { model.addingServer = true } label: { Label("Add server", systemImage: "plus") }.help("Add a server (⌘N)")
            }
        }
    }
}

private struct Sidebar: View {
    @Environment(AppModel.self) private var model

    /// How many servers have updates, as far as is known.
    private var behind: Int {
        model.servers.filter { server in
            guard let found = model.jobs.last("check-updates", on: server.name), (found.result.value?.count ?? 0) > 0 else { return false }
            guard let installed = model.jobs.last("install-updates", on: server.name), installed.run.startedAt > found.run.startedAt else { return true }
            return installed.result.state != .done
        }.count
    }

    var body: some View {
        @Bindable var model = model
        List(selection: Binding(get: { model.page }, set: { model.show($0) })) {
            Label("Overview", systemImage: "server.rack").badge(Set(model.insights.map(\.server)).subtracting([""]).count).tag(AppModel.Page.home)
            Label("Activity", systemImage: "waveform.path.ecg").tag(AppModel.Page.activity)
            Label("Updates", systemImage: "arrow.down.circle").badge(behind).tag(AppModel.Page.updates)
            Label("Compare", systemImage: "square.on.square").tag(AppModel.Page.compare)
            Label("Playbooks", systemImage: "book.closed").tag(AppModel.Page.playbooks)
            Label("Approvals", systemImage: "person.2").badge(model.approvals.filter { $0.status == "pending" }.count).tag(AppModel.Page.approvals)
            Section("Groups") {
                ForEach(model.groups, id: \.self) { group in
                    Label(group, systemImage: "square.stack.3d.up").badge(Text("\(model.servers.filter { $0.group == group }.count)").foregroundStyle(.secondary)).tag(AppModel.Page.group(group))
                }
            }
        }
        .listStyle(.sidebar)
        .listItemTint(.monochrome)
        .safeAreaInset(edge: .bottom) {
            HStack(spacing: 9) {
                Light(health: model.online ? .ok : .pending, size: 7)
                Text(model.online ? "Connected" : "Connecting again").font(.system(size: 11.5)).foregroundStyle(.secondary)
                Spacer()
            }
            .padding(.horizontal, 18).padding(.vertical, 14)
        }
    }
}

private struct NoticeView: View {
    @Environment(AppModel.self) private var model
    var notice: Notice

    var body: some View {
        HStack(spacing: 13) {
            Image(systemName: notice.isProblem ? "exclamationmark.triangle.fill" : "checkmark.circle.fill").font(.system(size: 16)).foregroundStyle(notice.isProblem ? Ink.red : Ink.green)
            VStack(alignment: .leading, spacing: 2) {
                Text(notice.text).font(.system(size: 13.5, weight: .medium)).textSelection(.enabled)
                if let hint = notice.hint { Text(hint).font(.system(size: 12.5)).foregroundStyle(.secondary).textSelection(.enabled) }
            }
            Button { model.notice = nil } label: { Image(systemName: "xmark").font(.system(size: 10, weight: .bold)) }.buttonStyle(.plain).foregroundStyle(.secondary).accessibilityLabel("Close").padding(.leading, 8)
        }
        .padding(.horizontal, 18).padding(.vertical, 13).frame(maxWidth: 620).fixedSize(horizontal: false, vertical: true)
        .glassEffect(.regular, in: RoundedRectangle(cornerRadius: 18, style: .continuous))
        .shadow(color: .black.opacity(0.25), radius: 20, y: 8)
        .task(id: notice.id) {
            try? await Task.sleep(for: .seconds(notice.isProblem ? 12 : 4))
            if !Task.isCancelled, model.notice?.id == notice.id { model.notice = nil }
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
            ForEach(model.insights.prefix(5)) { insight in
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
