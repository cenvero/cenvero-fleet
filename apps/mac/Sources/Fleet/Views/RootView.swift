// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The places in the side bar: every feature is one of them, in plain sight.
struct Destination: Hashable {
    var title, symbol: String
    var page: AppModel.Page
    var automation: AppModel.Automation?
    var security: AppModel.Security?
    /// The feature the daemon has to offer for it.
    var needs: String?
    /// With ⌘.
    var key: Character?
    /// Other words for it, for the search.
    var also = ""

    struct Group: Hashable { var title: String; var places: [Destination] }

    static let main = [Destination(title: "Overview", symbol: "square.grid.2x2", page: .home, key: "1"), Destination(title: "Servers", symbol: "server.rack", page: .servers, key: "2"),
                       Destination(title: "Activity", symbol: "waveform.path.ecg", page: .activity, key: "3", also: "history events"),
                       Destination(title: "Approvals", symbol: "checkmark.circle", page: .approvals, key: "4", also: "requests allow reject")]
    static let sections = [
        Group(title: "Tools", places: [
            Destination(title: "Terminal", symbol: "terminal", page: .terminal, key: "5", also: "shell ssh"), Destination(title: "Files", symbol: "folder", page: .files, key: "6", also: "sftp upload download edit"),
            Destination(title: "Tunnels", symbol: "point.topleft.down.to.point.bottomright.curvepath", page: .tunnels, needs: "tunnels", key: "7", also: "port forward"),
            Destination(title: "Run a command", symbol: "chevron.right.square", page: .run, also: "exec several all"), Destination(title: "Compare", symbol: "square.split.2x1", page: .compare, also: "diff version package")]),
        Group(title: "Maintenance", places: [
            Destination(title: "Health", symbol: "stethoscope", page: .health, needs: "health", also: "checks doctor"), Destination(title: "Updates", symbol: "arrow.down.to.line", page: .updates, key: "8", also: "apt patch upgrade"),
            Destination(title: "Watched files", symbol: "doc.badge.clock", page: .watched, needs: "drift", also: "drift changed configuration"), Destination(title: "Backups", symbol: "externaldrive", page: .backups, needs: "backups", also: "export restore"),
            Destination(title: "Notifications", symbol: "bell", page: .notices, needs: "notify", also: "slack webhook chat")]),
        Group(title: "Automation", places: [
            Destination(title: "Playbooks", symbol: "list.bullet.rectangle", page: .automation, automation: .playbooks, key: "9", also: "ansible"),
            Destination(title: "Schedules", symbol: "clock", page: .automation, automation: .schedules, needs: "schedules", also: "cron timer nightly"),
            Destination(title: "Scripts", symbol: "text.alignleft", page: .automation, automation: .scripts, needs: "scripts", also: "shell"),
            Destination(title: "Background jobs", symbol: "hourglass", page: .automation, automation: .jobs, needs: "jobs", also: "nohup long running"),
            Destination(title: "Templates", symbol: "square.on.square", page: .automation, automation: .templates, needs: "templates"),
            Destination(title: "AI helpers", symbol: "sparkles", page: .helpers, needs: "helpers", also: "skill agent assistant")]),
        Group(title: "Security", places: [
            Destination(title: "Access", symbol: "person.badge.key", page: .security, security: .access, needs: "tokens", also: "token permission agent"),
            Destination(title: "Secrets", symbol: "lock", page: .security, security: .secrets, needs: "secrets", also: "password credentials"),
            Destination(title: "Rules", symbol: "shield", page: .security, security: .rules, needs: "rules", also: "policy forbid deny"),
            Destination(title: "Keys", symbol: "key", page: .security, security: .keys, needs: "keys", also: "ssh rotate post-quantum"),
            Destination(title: "Audit log", symbol: "text.book.closed", page: .security, security: .log, needs: "log", also: "who did what")])
    ]
    static let all = main + sections.flatMap(\.places)
}

extension AppModel {
    func visit(_ place: Destination) {
        if let part = place.automation { show(automation: part) } else if let part = place.security { show(security: part) } else { show(place.page) }
    }
    func offers(_ place: Destination) -> Bool { isDemo || place.needs.map(features.has) ?? true }
    /// The place in the side bar one is at.
    var place: Destination? {
        if case .group(let name) = page { return Destination(title: name, symbol: "folder", page: page) }
        return Destination.all.first { $0.page == page && ($0.automation == nil || $0.automation == automation) && ($0.security == nil || $0.security == security) }
    }
}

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
            Sidebar().navigationSplitViewColumnWidth(min: 180, ideal: 212, max: 300)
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
        model.place?.title ?? "Fleet"
    }
    private var subtitle: String {
        guard let server = model.current else { return "" }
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
                Text("Search or run")
                Spacer(minLength: 8)
                Text("⌘K").font(.sized(11.5)).foregroundStyle(Ink.text3)
            }
            .font(.reading).lineLimit(1).foregroundStyle(Ink.text2).padding(.horizontal, 9).frame(height: 29 * Metrics.zoom).background(hovering ? Ink.picked : Ink.hover, in: shape).overlay { shape.strokeBorder(Ink.edge) }.contentShape(shape)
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
    /// The sections somebody has folded; all are open at first.
    @AppStorage("folded") private var folded = ""
    @FocusState private var focused: Bool

    private func isOpen(_ title: String) -> Bool { !folded.split(separator: ",").contains { $0 == title } }
    private func fold(_ title: String) {
        let names = folded.split(separator: ",").map(String.init)
        folded = (names.contains(title) ? names.filter { $0 != title } : names + [title]).joined(separator: ",")
    }
    private var groups: [Destination] { model.grouped.map { Destination(title: $0.name, symbol: "folder", page: .group($0.name)) } }

    var body: some View {
        VStack(spacing: 0) {
            SearchButton().padding(.horizontal, 10).padding(.top, 4).padding(.bottom, 8)
            ScrollViewReader { reader in
                ScrollView {
                    VStack(alignment: .leading, spacing: 0) {
                        ForEach(Destination.main, id: \.self) { row($0) }
                        header("Groups")
                        if isOpen("Groups") {
                            ForEach(groups, id: \.self) { group in row(group).contextMenu { GroupActions(name: group.title) } }
                            Button { model.newGroup() } label: { PlaceLine(symbol: "plus", title: "New group", quiet: true) }.buttonStyle(.plain).help("Put servers together that belong together (⇧⌘N)")
                        }
                        ForEach(Destination.sections, id: \.title) { section in
                            let places = section.places.filter(model.offers)
                            if !places.isEmpty { header(section.title); if isOpen(section.title) { ForEach(places, id: \.self) { row($0) } } }
                        }
                    }
                    .padding(.horizontal, 10).padding(.bottom, 8)
                }
                .scrollIndicators(.never).scrollBounceBehavior(.basedOnSize)
                .focusable().focused($focused).focusEffectDisabled().onMoveCommand(perform: move)
                .onChange(of: model.place) { _, now in if let now { reader.scrollTo(now) } }
            }
            .moves(.slide, folded).moves(.slide, model.grouped.map(\.name))
            Ink.line.frame(height: 1)
            SettingsLink { PlaceLine(symbol: "gearshape", title: "Settings", quiet: true) }.buttonStyle(.plain).padding(.horizontal, 10).padding(.vertical, 5)
        }
    }

    private func header(_ title: String) -> some View {
        Button { fold(title) } label: {
            HStack(spacing: 5) {
                Text(title)
                Image(systemName: "chevron.right").font(.sized(8, .bold)).rotationEffect(.degrees(isOpen(title) ? 90 : 0)).opacity(isOpen(title) ? 0.45 : 1)
                Spacer(minLength: 0)
            }
            .font(.sized(11, .semibold)).foregroundStyle(Ink.text3).padding(.horizontal, 8).padding(.bottom, 3).frame(height: 27 * Metrics.zoom, alignment: .bottomLeading).contentShape(Rectangle())
        }
        .buttonStyle(.plain).accessibilityAddTraits(.isHeader).accessibilityValue(isOpen(title) ? "Open" : "Folded")
    }

    private func row(_ place: Destination) -> some View {
        let here = model.place == place
        return Button { focused = true; model.visit(place) } label: { PlaceLine(symbol: place.symbol, title: place.title, count: count(place), picked: here) }
            .buttonStyle(.plain).id(place).accessibilityAddTraits(here ? .isSelected : [])
    }

    /// The arrow keys go through what is shown.
    private func move(_ direction: MoveCommandDirection) {
        guard direction == .up || direction == .down else { return }
        let all = Destination.main + (isOpen("Groups") ? groups : []) + Destination.sections.filter { isOpen($0.title) }.flatMap(\.places).filter(model.offers)
        let now = model.place.flatMap { all.firstIndex(of: $0) } ?? 0
        model.visit(all[min(all.count - 1, max(0, now + (direction == .down ? 1 : -1)))])
    }

    /// A number only where it asks for something, and how large a group is.
    private func count(_ place: Destination) -> Int {
        switch place.page {
        case .approvals: model.approvals.count { $0.status == "pending" }
        case .terminal: model.terminals.sessions.count
        case .group(let name): model.servers.count { $0.group == name }
        default: 0
        }
    }
}

/// One line of the side bar.
private struct PlaceLine: View {
    var symbol, title: String
    var count = 0
    var picked = false
    var quiet = false
    @State private var over = false
    var body: some View {
        HStack(spacing: 8) {
            Image(systemName: symbol).font(.sized(12)).foregroundStyle(picked ? Ink.text : Ink.text2).frame(width: 18)
            Text(title).fontWeight(picked ? .medium : .regular).foregroundStyle(quiet ? Ink.text2 : Ink.text)
            Spacer(minLength: 6)
            if count > 0 { Text("\(count)").font(.sized(11.5)).foregroundStyle(Ink.text3).monospacedDigit() }
        }
        .font(.sized(13)).lineLimit(1).padding(.horizontal, 8).frame(height: 23 * Metrics.zoom)
        .background(picked ? Ink.picked : over ? Ink.hover : .clear, in: RoundedRectangle(cornerRadius: 6, style: .continuous)).contentShape(Rectangle()).onHover { over = $0 }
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
        // The overview says so itself.
        let waiting = model.page == .home && model.path.isEmpty ? 0 : model.books.asking.count + model.approvals.count { $0.status == "pending" }
        if !model.online || running > 0 || waiting > 0 || !model.moving.isEmpty {
            HStack(spacing: 0) {
                if !model.online { part { Sign(kind: .waiting); Text("Connecting again") } }
                if waiting > 0 { Button { if let run = model.books.asking.first { model.remembered = .fleet; model.show(.automation); model.books.open(run: run.id, in: model) } else { model.show(.approvals) } } label: { part { Text(waiting == 1 ? "1 waits for you" : "\(waiting) wait for you").foregroundStyle(Ink.amber) } } }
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
