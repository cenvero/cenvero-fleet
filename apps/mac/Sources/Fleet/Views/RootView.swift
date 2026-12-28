// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct RootView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openWindow) private var openWindow
    @Environment(\.openSettings) private var openSettings
    @Environment(\.accessibilityReduceMotion) private var still

    var body: some View {
        if model.setup == .ready { main } else { WelcomeView().background(Ink.ground) }
    }

    private var main: some View {
        @Bindable var model = model
        @Bindable var jobs = model.jobs
        return NavigationSplitView(columnVisibility: $model.columns) {
            Sidebar().navigationSplitViewColumnWidth(min: 274 * Metrics.zoom, ideal: 280 * Metrics.zoom, max: 340 * Metrics.zoom)
        } detail: {
            VStack(spacing: 0) {
                ForEach(model.features.guards.filter(\.isWaiting)) { GuardBanner(change: $0).transition(.move(edge: .top).combined(with: .opacity)) }
                ZStack {
                    // What was there goes at once and only the new page fades in: two
                    // pages of text through each other cannot be read. A page keeps its
                    // place while a server is open on top of it.
                    page.transition(.asymmetric(insertion: .opacity.combined(with: .offset(y: still ? 0 : 6)), removal: .identity)).id(model.spot)
                        .opacity(model.path.isEmpty ? 1 : 0).animation(model.path.isEmpty ? Motion.page.animation : nil, value: model.path.isEmpty).allowsHitTesting(model.path.isEmpty).accessibilityHidden(!model.path.isEmpty)
                    // Every server has a page of its own: nothing of the last one may stay when one follows the other.
                    if let name = model.path.last { ServerView(name: name).id(name).background(Ink.ground).transition(.asymmetric(insertion: .opacity.combined(with: .offset(x: still ? 0 : 12)), removal: .identity)) }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity).clipped()
                .moves(.page, model.spot).moves(.slide, model.path)
                .overlay(alignment: .bottom) { if let notice = model.notice { NoticeView(notice: notice).padding(.bottom, 14).transition(.opacity.combined(with: .offset(y: still ? 0 : 10))) } }
                .moves(.slide, model.notice)
                StatusBar()
            }
            .moves(.slide, model.features.guards.count(where: \.isWaiting))
            .background(Ink.ground)
            .navigationTitle(model.path.last ?? title).navigationSubtitle(subtitle)
            .toolbar { bar }
        }
        .foregroundStyle(Ink.text)
        .sheet(isPresented: $model.addingServer) { AddServer().environment(model) }
        .sheet(item: $model.grouping) { GroupEditor(draft: $0).id($0.id).environment(model) }
        .sheet(item: $model.tagging) { TagEditor(server: $0).environment(model) }
        .sheet(item: $jobs.question) { JobQuestion(question: $0).environment(model) }
        .alert(model.removing.map { $0.problem == nil ? "Remove \($0.server) from Fleet?" : "The agent on \($0.server) could not be removed" } ?? "",
               isPresented: Binding(get: { model.removing != nil }, set: { if !$0 { model.removing = nil } }), presenting: model.removing) { removal in
            Button(removal.problem == nil ? "Remove \(removal.server)" : "Take It off the List", role: .destructive) { model.remove(removal) }
            Button("Cancel", role: .cancel) {}
        } message: { removal in
            Text(removal.problem == nil ? "Fleet removes its agent there and forgets the server. The server itself and everything on it stays as it is." : "Probably the server does not answer. You can take it off the list anyway; the agent then stays on it.")
        }
        .onAppear {
            model.openTerminal = { openWindow(id: "terminal", value: $0) }
            model.settings = { openSettings() }
        }
        .overlay {
            if model.paletteOpen {
                ZStack(alignment: .top) {
                    Color.black.opacity(0.28).ignoresSafeArea().onTapGesture { model.paletteOpen = false }
                    Palette().padding(.top, 58)
                }
                .transition(.opacity.combined(with: .scale(scale: still ? 1 : 0.985, anchor: .top)))
            }
        }
        .moves(.pick, model.paletteOpen)
    }

    private var title: String {
        // A page that has its name in large does not say it twice.
        switch model.page { case .home, .everything, .room: ""; case .files: model.files.same ? "Kept the same" : model.files.active?.title ?? "Files"; default: model.place?.title ?? "Fleet" }
    }
    private var subtitle: String {
        guard let server = model.current else {
            guard model.page == .files, !model.files.same, let browser = model.files.active else { return "" }
            return browser.server.isEmpty ? "This Mac" : browser.server
        }
        return [server.doing, server.system].filter { !$0.isEmpty }.joined(separator: ", ")
    }

    @ToolbarContentBuilder private var bar: some ToolbarContent {
        ToolbarItemGroup(placement: .navigation) {
            Button("Back", systemImage: "chevron.left") { model.goBack() }.disabled(!model.canGoBack).help("Back (⌘[)")
            Button("Forward", systemImage: "chevron.right") { model.goForward() }.disabled(!model.canGoForward).help("Forward (⌘])")
        }
        if let server = model.current {
            ToolbarItemGroup(placement: .primaryAction) {
                if server.hasTerminal, server.health != .offline { Button("Shell", systemImage: "terminal") { model.terminal(on: server.name) }.help("Open a shell on \(server.name)") }
                if server.health != .offline { Button("Files", systemImage: "folder") { model.files.begin(server.name); model.show(.files) }.help("Files on \(server.name)") }
                Menu("More", systemImage: "ellipsis") { ServerActions(names: [server.name]) }.menuIndicator(.hidden)
            }
            ToolbarSpacer(.fixed, placement: .primaryAction)
        }
        if model.page == .files, model.path.isEmpty, !model.files.same, let browser = model.files.active {
            ToolbarItemGroup(placement: .primaryAction) { FileTools(model: model, browser: browser, beside: true) }
            ToolbarSpacer(.fixed, placement: .primaryAction)
        }
        ToolbarItemGroup(placement: .primaryAction) {
            Menu("Add", systemImage: "plus") {
                Button("Server…") { model.addingServer = true }
                Button("Group…") { model.newGroup(with: model.chosen) }
                Divider()
                Button("Playbook") { model.remembered = .fleet; model.show(automation: .playbooks) }
                if model.features.has("schedules") { Button("Schedule") { model.show(automation: .schedules) } }
                if model.features.has("tunnels") { Button("Tunnel") { model.show(.tunnels) } }
                if model.features.has("tokens") { Button("Access…") { model.show(security: .access); model.newAccess = true } }
            }
            .menuIndicator(.hidden).help("Add a server, a group and more")
        }
    }

    @ViewBuilder private var page: some View {
        switch model.page {
        case .home: OverviewView()
        case .servers, .group: ServersView()
        case .activity: ActivityView()
        case .updates: UpdatesView()
        case .approvals: ApprovalsView()
        case .terminal: TerminalPage()
        case .files: FilesPage()
        case .tunnels: TunnelsView()
        case .automation: AutomationView()
        case .security: SecurityView()
        case .compare: CompareView()
        case .run: RunView()
        case .room(let room): RoomPage(room: room)
        case .everything: EverythingPage()
        case .health: HealthPage()
        case .watched: WatchedPage()
        case .backups: SettingsPage(text: "What Fleet itself knows: your servers, keys, settings and playbooks. Not what is on the servers") { BackupSettings() }
        case .notices: SettingsPage(text: "Fleet tells a chat or another program when something happens, also while this app is closed") { NoticeSettings() }
        case .helpers: SettingsPage(text: "Teaches an AI helper on this Mac what Fleet can do, so that you can ask it in your own words") { HelperSettings() }
        }
    }
}

/// With a mouse the system shows wide scroll bars all the time. Here they show
/// while one scrolls, unless the person has asked for them always.
func quietScrollBars() {
    if UserDefaults.standard.string(forKey: "AppleShowScrollBars") != "Always" { UserDefaults.standard.set("WhenScrolling", forKey: "AppleShowScrollBars") }
}

/// Looks like a field, and opens the search over everything.
private struct SearchButton: View {
    @Environment(AppModel.self) private var model
    @State private var hovering = false
    var body: some View {
        Button { model.openPalette() } label: {
            let shape = RoundedRectangle(cornerRadius: Metrics.radius, style: .continuous)
            HStack(spacing: 7) {
                Image(systemName: "magnifyingglass").font(.sized(12, .medium))
                Text("What do you want to do?")
                Spacer(minLength: 8)
                Text("⌘K").font(.sized(11.5)).foregroundStyle(Ink.text3)
            }
            .font(.sized(13.5)).lineLimit(1).foregroundStyle(Ink.text2).padding(.horizontal, 11).frame(height: 36 * Metrics.zoom).background(hovering ? Ink.picked : Ink.hover, in: shape).overlay { shape.strokeBorder(Ink.edge) }.contentShape(shape)
        }
        .buttonStyle(.plain).onHover { hovering = $0 }.help("Find a server or something to do (⌘K)").accessibilityLabel("Search or run")
    }
}

/// A list, and beside it the details of what is picked in it. All pages are
/// built like this. While nothing is picked the page is the list alone.
struct Split<List: View, Details: View>: View {
    @Environment(AppModel.self) private var model
    /// False while there is nothing to tell beside the list.
    var beside = true
    /// Lets go of what is picked. Without it the details belong to the page.
    var close: (() -> Void)?
    @ViewBuilder var list: List
    @ViewBuilder var details: Details
    @State private var narrow = false

    var body: some View {
        HStack(spacing: 0) {
            list.frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            if model.details, beside, !narrow {
                Ink.line.frame(width: 1)
                ScrollView { Parts { details }.padding(20).frame(maxWidth: .infinity, alignment: .topLeading) }
                    .scrollIndicators(.never).scrollBounceBehavior(.basedOnSize)
                    .overlay(alignment: .topTrailing) {
                        if let close {
                            Button(action: close) { Image(systemName: "xmark").font(.sized(10, .bold)).foregroundStyle(Ink.text3).frame(width: 24, height: 24).background(Ink.ground.opacity(0.9), in: Circle()).contentShape(Circle()) }
                                .buttonStyle(.plain).help("Close (Esc)").accessibilityLabel("Close the details").padding(9)
                        }
                    }
                    .frame(width: Metrics.details).transition(.move(edge: .trailing).combined(with: .opacity))
            }
        }
        .moves(.slide, model.details).moves(.slide, beside)
        .onGeometryChange(for: Bool.self) { $0.size.width < 780 } action: { narrow = $0 }
    }
}

private struct Sidebar: View {
    @Environment(AppModel.self) private var model
    @FocusState private var focused: Bool

    private enum Stop: Hashable { case home, servers, room(Room), activity }
    private let stops: [Stop] = [.home, .servers] + Room.allCases.map(Stop.room) + [.activity]
    private var here: Stop? {
        switch model.page {
        case .home, .everything: .home
        case .servers, .group: .servers
        case .activity: .activity
        default: model.room.map(Stop.room)
        }
    }

    var body: some View {
        VStack(spacing: 0) {
            SearchButton().padding(.horizontal, 14).padding(.top, 6).padding(.bottom, 16)
            ScrollView {
                VStack(spacing: 4) {
                    ForEach(stops, id: \.self) { stop in
                        row(stop)
                        // Only the place one is in is open: that is all there is to know for getting around.
                        if here == stop { inside(stop).transition(.opacity.combined(with: .offset(y: -6))) }
                    }
                }
                .padding(.horizontal, 12).padding(.bottom, 8).moves(.slide, here)
            }
            .scrollIndicators(.never).scrollBounceBehavior(.basedOnSize)
            .focusable().focused($focused).focusEffectDisabled().onMoveCommand(perform: move)
            SettingsLink { HStack(spacing: 12) { Image(systemName: "gearshape").font(.sized(15)).frame(width: 34); Text("Settings"); Spacer() }.font(.sized(14)).foregroundStyle(Ink.text2).padding(.horizontal, 10).frame(height: 42 * Metrics.zoom).contentShape(Rectangle()) }
                .buttonStyle(.plain).padding(.horizontal, 12).padding(.vertical, 10)
        }
    }

    private func row(_ stop: Stop) -> some View {
        Button { focused = true; go(stop) } label: {
            switch stop {
            case .home: PlaceLine(symbol: "house", title: "Home", inside: "How everything is", picked: here == stop)
            case .servers: PlaceLine(symbol: "server.rack", title: "Servers", inside: servers, picked: model.page == .servers, open: here == stop)
            case .room(let room): PlaceLine(symbol: room.symbol, title: room.title, inside: room.inside, count: model.asking(in: room), picked: model.page == .room(room), open: here == stop)
            case .activity: PlaceLine(symbol: "waveform.path.ecg", title: "Activity", inside: "What happened, and when", picked: here == stop)
            }
        }
        .buttonStyle(.plain).accessibilityAddTraits(here == stop ? .isSelected : [])
    }

    /// The pages of a place, and the groups of the servers.
    @ViewBuilder private func inside(_ stop: Stop) -> some View {
        switch stop {
        case .room(let room):
            VStack(spacing: 1) {
                ForEach(model.pages(of: room), id: \.self) { place in
                    PageLine(title: place.title, state: model.standing(place).asks ? "•" : "", picked: model.place == place) { focused = true; model.visit(place) }
                }
            }
            .padding(.bottom, 8)
        case .servers:
            VStack(spacing: 1) {
                ForEach(model.grouped, id: \.name) { group in
                    PageLine(title: group.name, state: "\(group.servers.count)", picked: model.page == .group(group.name)) { focused = true; model.show(.group(group.name)) }.contextMenu { GroupActions(name: group.name) }
                }
                PageLine(title: "New group", symbol: "plus", picked: false) { model.newGroup() }
            }
            .padding(.bottom, 8)
        default: EmptyView()
        }
    }

    private var servers: String {
        let n = model.servers.count, g = model.grouped.count
        return n == 0 ? "Add your first one" : (n == 1 ? "1 server" : "\(n) servers") + (g == 0 ? "" : g == 1 ? ", 1 group" : ", \(g) groups")
    }
    private func go(_ stop: Stop) {
        switch stop { case .home: model.show(.home); case .servers: model.show(.servers); case .room(let room): model.show(.room(room)); case .activity: model.show(.activity) }
    }
    private func move(_ direction: MoveCommandDirection) {
        guard direction == .up || direction == .down else { return }
        let now = here.flatMap { stops.firstIndex(of: $0) } ?? 0
        go(stops[min(stops.count - 1, max(0, now + (direction == .down ? 1 : -1)))])
    }
}

/// A page inside a place of the side bar.
private struct PageLine: View {
    var title: String
    var symbol: String?
    var state = ""
    var picked: Bool
    var go: () -> Void
    @State private var over = false
    init(title: String, symbol: String? = nil, state: String = "", picked: Bool, go: @escaping () -> Void) { (self.title, self.symbol, self.state, self.picked, self.go) = (title, symbol, state, picked, go) }
    var body: some View {
        Button(action: go) {
            HStack(spacing: 7) {
                if let symbol { Image(systemName: symbol).font(.sized(11, .semibold)) }
                Text(title)
                Spacer(minLength: 4)
                Text(state).monospacedDigit().foregroundStyle(state == "•" ? Ink.amber : Ink.text3)
            }
            .font(.sized(14, picked ? .semibold : .regular)).foregroundStyle(picked ? Ink.text : Ink.text2).lineLimit(1).padding(.leading, 56).padding(.trailing, 14).frame(height: 32 * Metrics.zoom)
            .background(picked ? Ink.picked : over ? Ink.hover : .clear, in: RoundedRectangle(cornerRadius: 9, style: .continuous).inset(by: 0)).contentShape(Rectangle())
        }
        .buttonStyle(.plain).onHover { over = $0 }.accessibilityAddTraits(picked ? .isSelected : [])
    }
}

/// A place in the side bar: its name, and what one finds there.
private struct PlaceLine: View {
    var symbol, title, inside: String
    var count = 0
    var picked = false
    var open = false
    @State private var over = false
    var body: some View {
        HStack(spacing: 12) {
            Image(systemName: symbol).font(.sized(15)).foregroundStyle(picked || open ? Ink.text : Ink.text2).frame(width: 34 * Metrics.zoom, height: 34 * Metrics.zoom).background(picked ? Ink.picked : Ink.hover, in: RoundedRectangle(cornerRadius: 9, style: .continuous))
            VStack(alignment: .leading, spacing: 2) {
                Text(title).font(.sized(15, .medium)).foregroundStyle(Ink.text)
                Text(inside).font(.sized(12)).foregroundStyle(Ink.text3)
            }
            Spacer(minLength: 4)
            if count > 0 { Text("\(count)").font(.sized(12, .semibold)).monospacedDigit().foregroundStyle(Ink.ground).padding(.horizontal, 7).frame(minWidth: 20, minHeight: 20).background(Ink.amber, in: Capsule()) }
        }
        .lineLimit(1).padding(.horizontal, 10).frame(height: 56 * Metrics.zoom)
        .background(picked ? Ink.picked : over ? Ink.hover : .clear, in: RoundedRectangle(cornerRadius: 12, style: .continuous)).contentShape(Rectangle()).onHover { over = $0 }
    }
}

/// What can be done with a group.
struct GroupActions: View {
    @Environment(AppModel.self) private var model
    var name: String
    var body: some View {
        let servers = model.servers.filter { $0.group == name }, names = servers.map(\.name)
        Button("Change the Group…") { model.editGroup(name) }
        Divider()
        Button("Run a Command…") { model.show(.run); model.runner.targets = Set(names) }
        if model.jobs.can("check-updates", servers) { Button("Look for Updates") { model.jobs.ask("check-updates", on: names, in: model) } }
        if model.jobs.can("install-updates", servers) { Button("Install Updates…") { model.jobs.ask("install-updates", on: names, in: model) } }
        if model.jobs.can("restart", servers) { Button("Restart \(names.count == 1 ? names[0] : "\(names.count) Servers")…") { model.jobs.ask("restart", on: names, in: model) } }
    }
}

/// At the lower edge of the window: the connection, what goes on, and how old
/// the readings are. Each part leads to its page.
private struct StatusBar: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        let running = model.jobs.active.count + model.features.jobs.count { !$0.isOver }
        if !model.online || running > 0 || !model.moving.isEmpty, model.page != .files || !model.online {
            HStack(spacing: 0) {
                if !model.online { part { Sign(kind: .waiting); Text("Connecting again") } }
                if running > 0 { Button { model.jobs.listOpen.toggle() } label: { part { Text(running == 1 ? "1 running" : "\(running) running") } }.popover(isPresented: Binding(get: { model.jobs.listOpen }, set: { model.jobs.listOpen = $0 }), arrowEdge: .top) { JobList().environment(model) } }
                if let moving = model.moving.first { Button { model.show(.files) } label: { part { Text(moving.title); Text(moving.progress.percent).foregroundStyle(Ink.text3) } } }
                Spacer()
            }
            .buttonStyle(.plain).font(.sized(12.5)).monospacedDigit().foregroundStyle(Ink.text2).lineLimit(1).padding(.leading, 9).frame(height: 28)
            .overlay(alignment: .top) { Ink.line.frame(height: 1) }.help("Readings from \(model.read.formatted(date: .omitted, time: .standard))")
            .transition(.move(edge: .bottom).combined(with: .opacity))
        }
    }

    private func part(@ViewBuilder _ content: () -> some View) -> some View {
        HStack(spacing: 7) { content() }.padding(.horizontal, 11).frame(height: 27).contentShape(Rectangle())
    }
}

/// A change that takes itself back unless somebody keeps it.
struct GuardBanner: View {
    @Environment(AppModel.self) private var model
    var change: Feature.Guard

    var body: some View {
        TimelineView(.periodic(from: .now, by: 1)) { timeline in
            let now = model.isDemo ? Demo.now : timeline.date, left = max(0, Int((change.until ?? now).timeIntervalSince(now).rounded()))
            HStack(spacing: 10) {
                Sign(kind: .warning)
                Text("\(change.server): \(change.title ?? "a change")").fontWeight(.medium)
                Text(left > 0 ? "goes back by itself in \(left / 60):\(String(format: "%02d", left % 60)). Check that you can still sign in, then keep it" : "is being taken back").foregroundStyle(Ink.text2).monospacedDigit()
                Spacer(minLength: 12)
                Button("Open a second shell") { model.openTerminal(change.server) }.buttonStyle(.normal)
                Button("Take back now") { model.attempt { try await model.client?.undo(change) } }.buttonStyle(.quiet)
                Button("Keep it") { model.attempt { try await model.client?.keep(change) } }.buttonStyle(.strong).disabled(left == 0)
            }
            .font(.reading).lineLimit(1).padding(.horizontal, Metrics.edge).frame(height: 40).background(Ink.amber.opacity(0.10)).overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
        }
    }
}

private struct NoticeView: View {
    @Environment(AppModel.self) private var model
    var notice: Notice

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            Sign(kind: notice.isProblem ? .failed : .done)
            VStack(alignment: .leading, spacing: 2) {
                Text(notice.text).fontWeight(.medium).textSelection(.enabled)
                if let hint = notice.hint { Text(hint).foregroundStyle(Ink.text2).textSelection(.enabled) }
            }
            Button { model.notice = nil } label: { Image(systemName: "xmark").font(.sized(9, .bold)).foregroundStyle(Ink.text3) }.buttonStyle(.plain).accessibilityLabel("Close").padding(.leading, 6)
        }
        .font(.reading).padding(.horizontal, 14).padding(.vertical, 10).frame(maxWidth: 620).fixedSize(horizontal: notice.text.count + (notice.hint?.count ?? 0) < 70, vertical: true)
        .background(Ink.raised, in: RoundedRectangle(cornerRadius: 10, style: .continuous)).overlay { RoundedRectangle(cornerRadius: 10, style: .continuous).strokeBorder(Ink.edge) }
        .shadow(color: .black.opacity(0.22), radius: 16, y: 6)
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

    /// Of all servers, whatever the window shows.
    private var headline: String {
        let troubled = Set(model.insights.map(\.server))
        return Wording.fleet(model.servers.count, troubled: troubled.subtracting([""]).count, resting: model.servers.count { !troubled.contains($0.name) && ($0.health == .pending || $0.health == .offline) }).title
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 10) {
                Text(headline).font(.title)
                Spacer(minLength: 0)
                Logo.Symbol(height: 15)
            }
            .padding(.horizontal, 16).padding(.top, 15).padding(.bottom, 9)
            ForEach(model.insights.prefix(5)) { insight in
                Item(insight: insight) {
                    openWindow(id: "main")
                    NSApp.activate()
                    if insight.server.isEmpty { model.show(.home) } else { model.open(insight.server) }
                }
            }
            Ink.line.frame(height: 1).padding(.top, 9)
            HStack {
                Button("Open Fleet") { openWindow(id: "main"); NSApp.activate() }.buttonStyle(.strong)
                Spacer()
                Button("Quit") { NSApp.terminate(nil) }.buttonStyle(.quiet)
            }
            .padding(.horizontal, 16).padding(.vertical, 12)
        }
        // On a ground of its own: through glass, what is behind it makes grey text unreadable.
        .font(.reading).foregroundStyle(Ink.text).frame(width: 340).background(Ink.ground)
    }

    /// One thing that needs somebody, and the way to it.
    private struct Item: View {
        var insight: Insight
        var go: () -> Void
        @State private var over = false
        var body: some View {
            Button(action: go) {
                HStack(alignment: .firstTextBaseline, spacing: 9) {
                    Sign(kind: insight.kind == .offline ? .failed : .warning)
                    VStack(alignment: .leading, spacing: 1) { Text(insight.title); Text(insight.detail).font(.quiet).foregroundStyle(Ink.text2).lineLimit(2).fixedSize(horizontal: false, vertical: true) }
                    Spacer(minLength: 0)
                }
                .padding(.horizontal, 8).padding(.vertical, 6).background(over ? Ink.hover : .clear, in: RoundedRectangle(cornerRadius: Metrics.radius, style: .continuous)).contentShape(Rectangle())
            }
            .buttonStyle(.plain).padding(.horizontal, 8).onHover { over = $0 }
        }
    }
}
