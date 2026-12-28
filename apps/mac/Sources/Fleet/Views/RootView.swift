// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct RootView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openWindow) private var openWindow
    @Environment(\.openSettings) private var openSettings
    @Environment(\.accessibilityReduceMotion) private var still
    /// The side bar was put away because the window is small.
    @State private var tucked = false

    var body: some View {
        if model.setup == .ready { main } else { WelcomeView().background(Ink.ground) }
    }

    private var main: some View {
        @Bindable var model = model
        @Bindable var jobs = model.jobs
        return NavigationSplitView(columnVisibility: $model.columns) {
            Sidebar().navigationSplitViewColumnWidth(min: 246 * Metrics.zoom, ideal: 252 * Metrics.zoom, max: 320 * Metrics.zoom)
        } detail: {
            VStack(spacing: 0) {
                ForEach(model.features.guards.filter(\.isWaiting)) { GuardBanner(change: $0).transition(.move(edge: .top).combined(with: .opacity)) }
                ZStack {
                    // What was there goes at once and only the new page fades in: two
                    // pages of text through each other cannot be read. A page keeps its
                    // place while a server is open on top of it.
                    ZStack { page.arrives(y: 6).id(model.spot) }.transaction(value: model.spot) { $0.animation = nil }
                        .opacity(model.path.isEmpty ? 1 : 0).animation(model.path.isEmpty ? Motion.page.animation : nil, value: model.path.isEmpty).allowsHitTesting(model.path.isEmpty).accessibilityHidden(!model.path.isEmpty)
                    // Every server has a page of its own: nothing of the last one may stay when one follows the other.
                    ZStack { if let name = model.path.last { ServerView(name: name).background(Ink.ground).arrives(x: 12).id(name) } }.transaction(value: model.path) { $0.animation = nil }
                }
                .fitted()
                .overlay(alignment: .bottom) { if let notice = model.notice { NoticeView(notice: notice).padding(.bottom, 14).transition(.opacity.combined(with: .offset(y: still ? 0 : 10))) } }
                .moves(.slide, model.notice)
                StatusBar()
            }
            .moves(.slide, model.features.guards.count(where: \.isWaiting))
            .background(Ink.ground)
            .navigationTitle(model.path.last ?? title).navigationSubtitle(subtitle)
            .toolbar { bar }
        }
        // In a small window the side bar goes away by itself, and comes back when there is room.
        .onGeometryChange(for: Bool.self) { $0.size.width < 860 } action: { small in
            if small, model.columns == .all { (model.columns, tucked) = (.detailOnly, true) } else if !small, tucked { (model.columns, tucked) = (.all, false) }
        }
        .foregroundStyle(Ink.text)
        .sheet(isPresented: $model.addingServer) { AddServer().environment(model) }
        .sheet(item: $model.grouping) { GroupEditor(draft: $0).id($0.id).environment(model) }
        .sheet(item: $model.tagging) { TagEditor(server: $0).environment(model) }
        .sheet(item: $model.configuring) { ServerConfiguration(server: $0).id($0.name).environment(model) }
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
                    Palette().padding(.top, 58).padding(.horizontal, 20)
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
            if model.page == .pair, let both = model.both { return "\(both.first) and \(both.second)" }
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
                if server.hasTerminal, server.health != .offline { Button("Shell", systemImage: "terminal") { model.terminal(on: server.name) }.help("Open a shell on \(server.name) (⌘T)") }
                if server.hasTerminal, server.health != .offline { Button("Floating Terminal", systemImage: FloatingLabel.symbol) { model.openTerminal(server.name) }.help("Floating terminal: a shell in a window of its own (⇧⌘T)") }
                if server.health != .offline { Button("Files", systemImage: "folder") { model.files.begin(server.name); model.show(.files) }.help("Files on \(server.name)") }
                if model.servers.count > 1 {
                    Menu { ForEach(model.servers.filter { $0.name != server.name }) { other in Button(other.name) { model.open(server.name, beside: other.name, model.part) } } } label: { Label("Side by Side", systemImage: "rectangle.split.2x1") }.help("Another server beside this one: both show the same page")
                }
                Menu("More", systemImage: "ellipsis") { ServerActions(names: [server.name]) }.menuIndicator(.hidden)
            }
            ToolbarSpacer(.fixed, placement: .primaryAction)
        }
        if model.page == .pair, model.path.isEmpty, let both = model.both {
            ToolbarItemGroup(placement: .primaryAction) {
                Button("Both Terminals", systemImage: "terminal") { model.terminals(on: both.first, both.second) }.disabled(![both.first, both.second].allSatisfy { model.server($0).map { $0.hasTerminal && $0.health != .offline } ?? false }).help("A terminal on each, side by side")
                Button("Both Folders", systemImage: "folder") { model.folders(on: both.first, both.second) }.help("Files of both, side by side: drag from one to the other")
                Button("Change Places", systemImage: "arrow.left.arrow.right") { model.pair = [both.second, both.first] }.help("Left to right, and right to left")
            }
            ToolbarSpacer(.fixed, placement: .primaryAction)
        }
        if model.page == .files, model.path.isEmpty, !model.files.same, let browser = model.files.active {
            ToolbarItemGroup(placement: .primaryAction) {
                Toggle(isOn: Binding(get: { model.files.right != nil }, set: { model.files.two($0, model) })) { Label("Two Folders", systemImage: "rectangle.split.2x1") }.help("Two folders side by side, of two servers or of this Mac")
                FileTools(model: model, browser: browser, beside: true)
            }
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
        case .pair: PairPage()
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
                ViewThatFits(in: .horizontal) { Text("What do you want to do?").fixedSize(); Text("Search") }
                Spacer(minLength: 4)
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
    @State private var width: CGFloat = 1000
    @State private var height: CGFloat = 700
    @State private var form: CGFloat = 200

    /// In a small window there is no room beside the list: they lie over it then.
    private var over: Bool { width < 760 }

    var body: some View {
        let shows = model.details && beside, wide = min(Metrics.details, max(270, width - 60))
        // What cannot be closed is a form, and the list its answer: one above the other then.
        let stacked = over && shows && close == nil, layout = stacked ? AnyLayout(VStackLayout(spacing: 0)) : AnyLayout(HStackLayout(spacing: 0))
        layout {
            if stacked {
                // As high as it is, as long as something is left for the answer.
                ScrollView { Parts { details }.padding(.horizontal, Metrics.edge).padding(.vertical, 16).onGeometryChange(for: CGFloat.self) { $0.size.height } action: { form = $0 } }
                    .scrollBounceBehavior(.basedOnSize).frame(height: min(form, height * 0.64))
                Ink.line.frame(height: 1)
            }
            list.fitted()
            if shows, !over { panel.frame(width: wide).transition(.move(edge: .trailing).combined(with: .opacity)) }
        }
        .overlay(alignment: .trailing) {
            if shows, over, !stacked {
                panel.frame(width: wide).background(Ink.ground).compositingGroup().shadow(color: .black.opacity(0.3), radius: 22, x: -6).transition(.move(edge: .trailing))
            }
        }
        .clipped().moves(.slide, model.details).moves(.slide, beside)
        .onGeometryChange(for: CGSize.self) { $0.size } action: { (width, height) = ($0.width, $0.height) }
    }

    private var panel: some View {
        HStack(spacing: 0) {
            Ink.line.frame(width: 1)
            ScrollView { Parts { details }.padding(20).frame(maxWidth: .infinity, alignment: .topLeading) }
                .scrollIndicators(.never).scrollBounceBehavior(.basedOnSize)
                .overlay(alignment: .topTrailing) { if let close { Button(action: close) { Image(systemName: "xmark.circle.fill").font(.sized(17)).symbolRenderingMode(.hierarchical).foregroundStyle(Ink.text2) }.buttonStyle(.plain).help("Close (Esc)").accessibilityLabel("Close the details").padding(12) } }
        }
        .background(Ink.hover)
    }
}

private struct Sidebar: View {
    @Environment(AppModel.self) private var model

    private enum Stop: Hashable { case home, servers, all, group(String), room(Room), page(Destination), activity }
    /// Where one is; the pages of a place stand below it.
    private var here: Stop? {
        switch model.page {
        case .home, .everything: .home
        // All of them are the first of the groups.
        case .servers: model.servers.isEmpty ? .servers : .all
        // A server of another group can be opened from everywhere.
        case .group(let name): model.current.map { $0.group == name } ?? true ? .group(name) : .all
        case .activity: .activity
        case .room(let room): .room(room)
        default: model.place.map(Stop.page)
        }
    }
    private var inServers: Bool { if case .group = model.page { return true }; return model.page == .servers }

    var body: some View {
        VStack(spacing: 0) {
            SearchButton().padding(.horizontal, 12).padding(.top, 4).padding(.bottom, 8)
            // A list of the system, so that it looks and moves like every other side bar.
            List(selection: Binding(get: { here }, set: { if let stop = $0 { go(stop) } })) {
                place(.home, "house", "Home", "How everything is")
                place(.servers, "server.rack", "Servers", servers)
                if inServers {
                    if !model.servers.isEmpty { page(.all, "All", "\(model.servers.count)") }
                    ForEach(model.grouped, id: \.name) { group in page(.group(group.name), group.name, "\(group.servers.count)").contextMenu { GroupActions(name: group.name) } }
                    if model.ungrouped > 0, !model.grouped.isEmpty { page(.group(Server.withoutGroup), Server.withoutGroup, "\(model.ungrouped)") }
                    make("New Server") { model.addingServer = true }
if !model.servers.isEmpty { make("New Group") { model.newGroup() } }
                }
                ForEach(Room.allCases, id: \.self) { room in
                    place(.room(room), room.symbol, room.title, room.inside, model.asking(in: room))
                    if model.room == room { ForEach(model.pages(of: room), id: \.self) { page(.page($0), $0.title, model.standing($0).asks ? "•" : "") } }
                }
                place(.activity, "waveform.path.ecg", "Activity", "What happened, and when")
            }
            .listStyle(.sidebar).scrollContentBackground(.hidden).moves(.slide, model.room).moves(.slide, inServers)
            SettingsLink { Label("Settings", systemImage: "gearshape").font(.sized(13.5)).foregroundStyle(Ink.text2).frame(maxWidth: .infinity, alignment: .leading).contentShape(Rectangle()) }
                .buttonStyle(.plain).padding(.horizontal, 24).frame(height: 40 * Metrics.zoom)
        }
        .background { Ink.side.ignoresSafeArea() }
    }

    private func place(_ stop: Stop, _ symbol: String, _ title: String, _ inside: String, _ count: Int = 0) -> some View {
        HStack(spacing: 11) {
            Image(systemName: symbol).font(.sized(15)).frame(width: 21).foregroundStyle(Ink.text2)
            VStack(alignment: .leading, spacing: 1) { Text(title).font(.sized(14, .medium)); Text(inside).font(.sized(11.5)).foregroundStyle(Ink.text2) }
            Spacer(minLength: 2)
            if count > 0 { Text("\(count)").font(.sized(11, .semibold)).monospacedDigit().foregroundStyle(Ink.onStrong).padding(.horizontal, 6).frame(minWidth: 18, minHeight: 18).background(Ink.amber, in: Capsule()) }
        }
        .lineLimit(1).padding(.vertical, 5).tag(stop).accessibilityElement(children: .combine)
    }
    private func make(_ title: String, _ action: @escaping () -> Void) -> some View {
        Button(action: action) { HStack(spacing: 6) { Image(systemName: "plus").font(.sized(11, .medium)); Text(title) }.font(.sized(13)).foregroundStyle(Ink.text2).padding(.leading, 32).frame(maxWidth: .infinity, alignment: .leading).contentShape(Rectangle()) }.buttonStyle(.plain)
    }
    private func page(_ stop: Stop, _ title: String, _ state: String) -> some View {
        HStack { Text(title).font(.sized(13)); Spacer(minLength: 2); Text(state).font(.sized(12)).monospacedDigit().foregroundStyle(state == "•" ? AnyShapeStyle(Ink.amber) : AnyShapeStyle(Ink.text2)) }
            .lineLimit(1).padding(.leading, 32).padding(.vertical, 1).tag(stop)
    }

    private var servers: String {
        let n = model.servers.count, g = model.grouped.count
        return n == 0 ? "Add your first one" : (n == 1 ? "1 server" : "\(n) servers") + (g == 0 ? "" : g == 1 ? ", 1 group" : ", \(g) groups")
    }
    private func go(_ stop: Stop) {
        switch stop {
        case .home: model.show(.home)
        case .servers, .all: model.show(.servers)
        case .group(let name): model.show(.group(name))
        case .room(let room): model.show(.room(room))
        case .page(let place): model.visit(place)
        case .activity: model.show(.activity)
        }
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
            // In a small window what can be done goes below what it says.
            ViewThatFits(in: .horizontal) {
                HStack(spacing: 10) { words(left).fixedSize(); Spacer(minLength: 12); buttons(left) }
                VStack(alignment: .leading, spacing: 8) { words(left); HStack(spacing: 10) { buttons(left) } }
            }
            .font(.reading).lineLimit(1).frame(maxWidth: .infinity, alignment: .leading).padding(.horizontal, Metrics.edge).padding(.vertical, 7).background(Ink.amber.opacity(0.10)).overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
        }
    }

    private func words(_ left: Int) -> some View {
        HStack(spacing: 10) {
            Sign(kind: .warning)
            Text("\(change.server): \(change.title ?? "a change")").fontWeight(.medium)
            Text(left > 0 ? "goes back by itself in \(left / 60):\(String(format: "%02d", left % 60)). Check that you can still sign in, then keep it" : "is being taken back").foregroundStyle(Ink.text2).monospacedDigit()
        }
    }
    @ViewBuilder private func buttons(_ left: Int) -> some View {
        Button("Open a second shell") { model.openTerminal(change.server) }.buttonStyle(.normal)
        Button("Take back now") { model.attempt { try await model.client?.undo(change) } }.buttonStyle(.quiet)
        Button("Keep it") { model.attempt { try await model.client?.keep(change) } }.buttonStyle(.strong).disabled(left == 0)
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
                Logo.Symbol(height: 21)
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

/// Comes in softly. The page before it is gone by then: as a transition of the two,
/// the old one could stay below the new one.
private struct Arrives: ViewModifier {
    @Environment(\.accessibilityReduceMotion) private var still
    @State private var here = false
    var x: CGFloat
    var y: CGFloat
    func body(content: Content) -> some View {
        content.opacity(here ? 1 : 0).offset(x: here || still ? 0 : x, y: here || still ? 0 : y).onAppear { withAnimation(Motion.page.animation) { here = true } }
    }
}
extension View { func arrives(x: CGFloat = 0, y: CGFloat = 0) -> some View { modifier(Arrives(x: x, y: y)) } }

/// Two servers beside each other. Both show the same page of theirs, so that what
/// one looks at on the one stands beside it on the other, and both can be worked on.
struct PairPage: View {
    @Environment(AppModel.self) private var model
    var body: some View {
        if let both = model.both {
            VStack(spacing: 0) {
                ServerBar(parts: AppModel.Part.allCases.filter { ($0 != .health || model.features.has("health")) && ($0 != .changes || model.features.has("drift")) }.map { ($0, $0.rawValue, 0) }, whole: true)
                GeometryReader { box in
                    // Beside each other while there is room, otherwise one above the other.
                    let wide = box.size.width >= 600, layout = wide ? AnyLayout(HStackLayout(spacing: 0)) : AnyLayout(VStackLayout(spacing: 0))
                    layout {
                        half(both.first, both.second) { model.pair = [$0, both.second] }
                        Ink.line.frame(width: wide ? 1 : nil, height: wide ? nil : 1)
                        half(both.second, both.first) { model.pair = [both.first, $0] }
                    }
                }
            }
        } else {
            Beginning(title: "Two servers side by side", text: "Fleet needs a second server for this. Then you see the same page of both next to each other") { Button("Add a server") { model.addingServer = true }.buttonStyle(.strong) }
        }
    }

    private func half(_ name: String, _ other: String, change: @escaping (String) -> Void) -> some View {
        VStack(spacing: 0) {
            HStack(spacing: 8) {
                if let health = model.server(name)?.health { Sign(health) }
                Menu { ForEach(model.servers.filter { $0.name != name && $0.name != other }) { server in Button(server.name) { change(server.name) } } } label: { Text(name) }
                    .menuStyle(.button).buttonStyle(.borderless).font(.sized(15, .semibold)).foregroundStyle(Ink.text).fixedSize().help("Show another server here")
                Text(model.server(name)?.doing ?? "").font(.reading).foregroundStyle(Ink.text2)
                Spacer(minLength: 8)
                Button { model.open(name, model.part) } label: { Image(systemName: "arrow.up.left.and.arrow.down.right").font(.sized(12)).frame(width: 24, height: 24).contentShape(Rectangle()) }.buttonStyle(.plain).foregroundStyle(Ink.text2).help("Only \(name)").accessibilityLabel("Only \(name)")
            }
            .lineLimit(1).padding(.horizontal, 18).frame(height: 44 * Metrics.zoom).background(Ink.hover).overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
            ServerView(name: name, inPair: true).id(name).fitted()
        }
        .fitted()
    }
}

extension AppModel {
    /// A terminal on each of two servers; one that is open already is used again.
    func terminals(on first: String, _ second: String) {
        show(.terminal)
        func session(_ name: String) -> UUID? {
            if let open = terminals.sessions.last(where: { $0.server == name && $0.session.ended == nil }) { return open.id }
            terminals.open(on: name, client)
            return terminals.chosen
        }
        let one = session(first), two = session(second)
        (terminals.beside, terminals.chosen) = (two, one)
    }
    /// The files of two servers.
    func folders(on first: String, _ second: String) {
        files.same = false
        files.put(first, left: true); files.put(second, left: false)
        files.isRight = false
        show(.files)
    }
}
