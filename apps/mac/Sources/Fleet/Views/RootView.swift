// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The places in the side bar, in the order of the View menu.
struct Destination {
    var title, symbol: String
    var page: AppModel.Page

    static let watch = [Destination(title: "Overview", symbol: "square.grid.2x2", page: .home), Destination(title: "Servers", symbol: "server.rack", page: .servers),
                        Destination(title: "Activity", symbol: "waveform.path.ecg", page: .activity), Destination(title: "Updates", symbol: "arrow.down.circle", page: .updates),
                        Destination(title: "Approvals", symbol: "checkmark.circle", page: .approvals)]
    static let work = [Destination(title: "Automation", symbol: "bolt", page: .automation), Destination(title: "Compare", symbol: "square.split.2x1", page: .compare)]
    static let all = watch + work
}

struct RootView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        Group { if model.setup == .ready { main } else { WelcomeView() } }
            .containerBackground(for: .window) { Backdrop() }
            .toolbar(removing: .title).toolbarBackgroundVisibility(.hidden, for: .windowToolbar)
    }

    private var main: some View {
        @Bindable var model = model
        @Bindable var jobs = model.jobs
        return NavigationSplitView(columnVisibility: $model.columns) {
            Sidebar().navigationSplitViewColumnWidth(min: 210, ideal: Metrics.bar, max: 320)
        } detail: {
            ZStack {
                // A page keeps its place while a server is open on top of it.
                page.opacity(model.path.isEmpty ? 1 : 0).allowsHitTesting(model.path.isEmpty).accessibilityHidden(!model.path.isEmpty)
                // Every server has a page of its own: nothing of the last one may stay when one follows the other.
                if let name = model.path.last { ServerView(name: name).id(name).transition(.opacity.combined(with: .scale(scale: 0.985))) }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .animation(.spring(duration: 0.28, bounce: 0.1), value: model.path)
            .overlay(alignment: .bottom) { Shelf() }
            .overlay(alignment: .bottom) {
                if let notice = model.notice { NoticeView(notice: notice).padding(.bottom, model.inHand.isEmpty ? 24 : 122).transition(.move(edge: .bottom).combined(with: .opacity)) }
            }
            .animation(.smooth(duration: 0.3), value: model.notice)
            .toolbar { bar }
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
        .overlay {
            if model.paletteOpen {
                ZStack(alignment: .top) {
                    Color.black.opacity(0.30).ignoresSafeArea().onTapGesture { model.paletteOpen = false }
                    Palette().padding(.top, 76)
                }
                .transition(.opacity.combined(with: .scale(scale: 0.98, anchor: .top)))
            }
        }
        .animation(.smooth(duration: 0.2), value: model.paletteOpen)
    }

    @ToolbarContentBuilder private var bar: some ToolbarContent {
        ToolbarItemGroup(placement: .navigation) {
            Button("Back", systemImage: "chevron.left") { model.goBack() }.disabled(!model.canGoBack).help("Back (⌘[)")
            Button("Forward", systemImage: "chevron.right") { model.goForward() }.disabled(!model.canGoForward).help("Forward (⌘])")
        }
        ToolbarItem(placement: .principal) { LivePill() }.sharedBackgroundVisibility(.hidden)
        ToolbarItem(placement: .primaryAction) {
            Button { model.openPalette() } label: {
                HStack(spacing: 8) {
                    Image(systemName: "magnifyingglass")
                    Text("Search Fleet")
                    Spacer(minLength: 18)
                    Text("⌘K").font(.system(size: 11.5, weight: .medium)).foregroundStyle(Ink.text3)
                }
                .font(.system(size: 13)).foregroundStyle(Ink.text2).padding(.horizontal, 5).frame(width: 196)
            }
            .help("Find a server or something to do (⌘K)").accessibilityLabel("Search Fleet")
        }
        ToolbarSpacer(.fixed, placement: .primaryAction)
        ToolbarItemGroup(placement: .primaryAction) {
            JobsButton()
            Menu("Add", systemImage: "plus") {
                Button("Server…", systemImage: "server.rack") { model.addingServer = true }
                Button("Playbook", systemImage: "bolt") { model.remembered = .fleet; model.show(.automation) }
            }
            .menuIndicator(.hidden).help("Add a server or a playbook")
        }
    }

    @ViewBuilder private var page: some View {
        switch model.page {
        case .home: HomeView()
        case .servers, .group: ServersView()
        case .activity: ActivityView()
        case .updates: UpdatesView()
        case .compare: CompareView()
        case .run: RunView()
        case .automation: PlaybooksView()
        case .approvals: ApprovalsView()
        }
    }
}

private struct Sidebar: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        List(selection: Binding(get: { model.page }, set: { if let page = $0 { model.show(page) } })) {
            Section { ForEach(Destination.watch, id: \.title) { row($0) } }
            Section("Workspace") { ForEach(Destination.work, id: \.title) { row($0) } }
            if !model.groups.isEmpty {
                Section("Groups") {
                    ForEach(model.groups, id: \.self) { name in
                        row(Destination(title: name, symbol: "square.stack.3d.up", page: .group(name)), tint: model.groupTone(name).ink)
                    }
                }
            }
        }
        .listStyle(.sidebar).scrollContentBackground(.hidden).tint(Ink.accent)
        .safeAreaInset(edge: .top, spacing: 0) {
            HStack(spacing: 11) {
                Machine(tone: .orange, width: 34)
                Text("Fleet").font(.system(size: 20, weight: .bold)).tracking(-0.5)
            }
            .padding(.horizontal, 19).padding(.top, 6).padding(.bottom, 12).frame(maxWidth: .infinity, alignment: .leading).accessibilityElement(children: .combine)
        }
        .safeAreaInset(edge: .bottom, spacing: 0) {
            HStack(spacing: 10) {
                Light(health: model.online ? .ok : .pending, size: 8)
                Text(model.online ? "Connected" : "Connecting again").font(.system(size: 13)).foregroundStyle(Ink.text2)
                Spacer()
                SettingsLink { Image(systemName: "gearshape").font(.system(size: 14, weight: .medium)).foregroundStyle(Ink.text2).frame(width: 28, height: 28).contentShape(Rectangle()) }
                    .buttonStyle(.plain).help("Settings (⌘,)").accessibilityLabel("Settings")
            }
            .padding(.leading, 21).padding(.trailing, 14).frame(height: 52)
        }
    }

    private func row(_ place: Destination, tint: Color? = nil) -> some View {
        Label { Text(place.title).font(.system(size: 14, weight: .medium)) } icon: { Image(systemName: place.symbol).font(.system(size: 14, weight: .medium)).foregroundStyle(model.page == place.page ? Ink.accent : tint ?? Ink.text2) }
            .badge(count(place.page)).padding(.vertical, 5).tag(place.page)
            // The place that is chosen leads back from a server to its list.
            .contentShape(Rectangle()).simultaneousGesture(TapGesture().onEnded { if model.page == place.page, !model.path.isEmpty { model.show(place.page) } })
    }

    private func count(_ page: AppModel.Page) -> Int {
        switch page {
        case .servers: model.servers.count
        case .updates: model.behind
        case .approvals: model.approvals.count { $0.status == "pending" }
        case .group(let name): model.servers.count { $0.group == name }
        default: 0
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
                Text(notice.text).font(.system(size: 14, weight: .medium)).textSelection(.enabled)
                if let hint = notice.hint { Text(hint).font(.quiet).foregroundStyle(.secondary).textSelection(.enabled) }
            }
            Button { model.notice = nil } label: { Image(systemName: "xmark").font(.system(size: 10, weight: .bold)) }.buttonStyle(.plain).foregroundStyle(.secondary).accessibilityLabel("Close").padding(.leading, 8)
        }
        .padding(.horizontal, 20).padding(.vertical, 15).frame(maxWidth: 640).fixedSize(horizontal: notice.text.count + (notice.hint?.count ?? 0) < 70, vertical: true)
        .glassEffect(.regular, in: RoundedRectangle(cornerRadius: 22, style: .continuous))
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
                Button("Open Fleet") { openWindow(id: "main"); NSApp.activate() }.buttonStyle(.pill(.main, 34))
                Spacer()
                Button("Quit") { NSApp.terminate(nil) }.buttonStyle(.pill(.soft, 34))
            }
        }
        .padding(18).frame(width: 330)
    }
}
