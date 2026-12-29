// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Where the app stands with the fleet controller on this Mac.
enum Setup: Equatable {
    case looking
    case missing
    case installing(step: Int)
    /// Installed, but never set up.
    case fresh
    case untrusted(String)
    /// The command that updates it, when a package manager looks after it.
    case tooOld(command: String?)
    case disabled
    case failed(String)
    case ready

    static let steps = ["Downloading the Fleet CLI", "Checking both signatures", "Installing", "Starting the controller"]

    var title: String {
        switch self {
        case .looking: "Looking for Fleet"
        case .missing: "Install the Fleet CLI"
        case .installing: "Getting Fleet ready"
        case .fresh: "Ready for your first server"
        case .untrusted: "This copy of Fleet can’t be trusted"
        case .tooOld: "Fleet needs an update"
        case .disabled: "The app is switched off"
        case .failed: "Fleet doesn’t answer"
        case .ready: "Connected"
        }
    }
    var text: String {
        switch self {
        case .looking, .ready: " "
        case .missing: "This app shows your servers. The Fleet CLI does the work, and it isn’t on this Mac yet. One click installs it."
        case .installing: "This takes about a minute. Nothing on your servers changes."
        case .fresh: "Fleet is installed. One click creates its keys and settings on this Mac, and you can start."
        case .untrusted(let path): "Other users of this Mac can change \(path). Repair its permissions or install Fleet again."
        case .tooOld(command: _?): "The version on this Mac is from before the app. Homebrew installed it, so Homebrew updates it: run this in a terminal, then look again."
        case .tooOld: "The version on this Mac is from before the app. Update it once, and everything you have set up stays."
        case .disabled: "Someone turned off app.enabled in Fleet’s settings on this Mac."
        case .failed(let message): message
        }
    }
}

/// Something that is being copied.
struct Moving: Identifiable, Equatable {
    var id, title, way: String
    /// The server it goes to; empty for this Mac.
    var to = ""
    var progress: Double
    /// How much of how much, if it is known.
    var size: String?
}

/// A short message at the bottom of the window.
struct Notice: Identifiable, Equatable {
    var id = UUID()
    var text: String
    var hint: String?
    var isProblem = false
}

@Observable
final class AppModel {
    enum Page: Hashable { case home, servers, activity, updates, approvals, terminal, files, pair, tunnels, automation, security, compare, run, health, watched, backups, notices, helpers, group(String), room(Room), everything }
    /// The parts of a server's page.
    enum Part: String, CaseIterable { case overview = "Summary", services = "Services", files = "Files", logs = "Logs", network = "Network", health = "Health", changes = "Changed files" }

    enum Automation: String, CaseIterable { case playbooks, schedules, jobs, scripts, templates }
    enum Security: String, CaseIterable { case access = "tokens", secrets, rules, keys, log }
    var automation = Automation.playbooks
    var security = Security.access
    var comparison: Set<String> = []
    var newAccess = false
    var guardedServer: String?
    /// The group that is being made or changed.
    var grouping: GroupDraft?
    /// The server whose tags are being changed.
    var tagging: Server?
    var setup: Setup = .looking
    /// False while a lost connection is being restored.
    var online = true
    var page: Page = .home
    /// The servers that are opened on top of the page.
    var path: [String] = []
    var part = Part.overview
    /// The two servers of the page that shows two at once.
    var pair = UserDefaults.standard.stringArray(forKey: "pair") ?? [] { didSet { UserDefaults.standard.set(pair, forKey: "pair") } }
    /// Those two, or two that belong together as long as nobody has chosen.
    var both: (first: String, second: String)? {
        if pair.count == 2, pair[0] != pair[1], pair.allSatisfy({ server($0) != nil }) { return (pair[0], pair[1]) }
        let up = servers.filter { $0.health != .offline }
        return (up.isEmpty ? servers : up).lazy.compactMap { one in self.partner(of: one.name).map { (one.name, $0) } }.first
    }
    /// The server one most likely wants to see beside this one: from its group if there is one.
    func partner(of name: String) -> String? {
        let others = servers.filter { $0.name != name }, up = others.filter { $0.health != .offline }, group = server(name)?.group ?? ""
        return (up.first { !group.isEmpty && $0.group == group } ?? up.first ?? others.first)?.name
    }
    /// Two servers next to each other, each with the same page.
    func open(_ name: String, beside other: String, _ part: Part = .overview) { pair = [name, other]; go(to: Place(page: .pair, path: [], part: part)) }
    /// The servers that are picked in a list.
    var marked: Set<String> = []
    var columns = NavigationSplitViewVisibility.all
    /// Whether the details stand beside the lists.
    var details = UserDefaults.standard.object(forKey: "details") as? Bool ?? true { didSet { UserDefaults.standard.set(details, forKey: "details") } }
    /// When the app was last in front, to tell what is new since then.
    private(set) var looked = UserDefaults.standard.object(forKey: "looked") as? Date ?? .now
    @ObservationIgnored private var left: Date?
    /// The app went to the back, or came to the front again.
    func look(_ here: Bool) {
        guard !isDemo else { return }
        if here { if let left, Date.now.timeIntervalSince(left) > 60 { looked = left }; left = nil } else { left = .now; UserDefaults.standard.set(Date.now, forKey: "looked") }
    }
    /// How large everything is.
    private(set) var zoom = Metrics.zoom
    func zoom(by step: Double) {
        Metrics.zoom = step == 0 ? 1 : min(1.4, max(0.85, Metrics.zoom + step))
        zoom = Metrics.zoom
        UserDefaults.standard.set(Double(zoom), forKey: "zoom")
    }
    /// When the readings came in.
    private(set) var read = Date.now
    var remembered = Kind(rawValue: UserDefaults.standard.string(forKey: "playbooks") ?? "") ?? .fleet { didSet { automation = .playbooks; UserDefaults.standard.set(remembered.rawValue, forKey: "playbooks") } }
    var paletteOpen = false
    /// The page of the settings something wants to show.
    var settingsTab: Int?
    var query = ""
    var addingServer = false
    /// The server whose configuration is open.
    var configuring: Server?
    /// How the made-up servers are reached, as far as somebody has changed it.
    @ObservationIgnored var demoPlaces: [String: Feature.Connection] = [:]
    /// The server that is about to be removed, after a question.
    var removing: Removal?
    var notice: Notice?
    /// What is being copied right now, by this app.
    var moving: [Moving] = []

    var servers: [Server] = []
    var insights: [Insight] = []
    var history = History(from: .now.addingTimeInterval(-86400), to: .now, rows: [], events: [])
    var hours = 24
    var approvals: [API.Approval] = []
    var hello: API.Hello?
    /// The step an update of Fleet is at.
    private(set) var updating: Step?
    let runner = Runner()
    let playbooks = PlaybookModel()
    let books = BookModel()
    let features = FeatureModel()
    let terminals = TerminalCenter()
    let files = FilesModel()
    /// The server a new tunnel is for, when the page was opened from it.
    var tunnelTo: String?
    let jobs = JobCenter()
    let updater = Updater()
    @ObservationIgnored let herald = Herald()
    @ObservationIgnored private var connecting: Task<Void, Never>?

    /// The daemon; nil in the demo.
    private(set) var client: FleetClient?
    let isDemo: Bool

    /// Fleet Demo.app says of itself that it is one (scripts/demo-app.sh).
    init(demo: Bool = CommandLine.arguments.contains("--demo") || ProcessInfo.processInfo.environment["FLEET_SNAPSHOTS"] != nil || Bundle.main.object(forInfoDictionaryKey: "FleetDemo") as? Bool == true) {
        isDemo = demo
        guard demo else { return }
        setup = .ready
        servers = Demo.servers; insights = Demo.insights; history = Demo.history; playbooks.show(library: Demo.library, run: Demo.run); approvals = Demo.approvals
        jobs.show(offers: Demo.offers, runs: Demo.jobs)
        books.show(library: Demo.books, book: nil, catalog: Demo.catalog, run: nil)
        features.show(DemoFeatures())
        read = Demo.now
        looked = Demo.now.addingTimeInterval(-3.2 * 3600)
    }

    // MARK: What is shown

    /// Those somebody has made in the order of the servers, and last the servers without one.
    var groups: [String] { Self.groups(of: servers) }
    static func groups(of servers: [Server]) -> [String] {
        let all = servers.reduce(into: [String]()) { if !$0.contains($1.group) { $0.append($1.group) } }
        return all.filter { $0 != Server.withoutGroup } + all.filter { $0 == Server.withoutGroup }
    }

    /// The updates a server waits for, as far as is known.
    private func found(_ name: String) -> Job.Value? {
        guard let found = jobs.last("check-updates", on: name) else { return nil }
        if let installed = jobs.last("install-updates", on: name), installed.run.startedAt > found.run.startedAt, installed.result.state == .done { return nil }
        return found.result.value
    }
    func updates(_ name: String) -> Int { found(name)?.count ?? 0 }
    var waitingUpdates: Int { servers.reduce(0) { $0 + updates($1.name) } }
    var securityUpdates: Int { servers.reduce(0) { $0 + (found($1.name)?.security ?? 0) } }

    var visibleServers: [Server] {
        guard case .group(let name) = page else { return servers }
        return servers.filter { $0.group == name }
    }
    /// What is about one of the servers shown, the most urgent one per server.
    var visibleInsights: [Insight] {
        let names = Set(visibleServers.map(\.name))
        var seen: Set<String> = []
        return insights.filter { names.contains($0.server) && seen.insert($0.server).inserted }
    }
    /// What is about the fleet itself.
    var generalInsights: [Insight] { insights.filter { $0.server.isEmpty } }

    /// The servers that need somebody, wherever one is in the app, and what is about the fleet itself.
    var needing: Int { Set(insights.map(\.server)).subtracting([""]).count + generalInsights.count }

    /// How things are, in one sentence.
    var headline: String { overview.title }
    var subline: String { overview.more }
    private var overview: (title: String, more: String) {
        let troubled = Set(visibleInsights.map(\.server))
        let resting = visibleServers.count { !troubled.contains($0.name) && ($0.health == .pending || $0.health == .offline) }
        return Wording.fleet(visibleServers.count, troubled: troubled.count, resting: resting)
    }
    func server(_ name: String) -> Server? { servers.first { $0.name == name } }
    func insight(for name: String) -> Insight? { insights.first { $0.server == name } }

    /// A time in the past in words, such as "3 hours ago".
    func ago(_ date: Date) -> String {
        let formatter = RelativeDateTimeFormatter()
        formatter.dateTimeStyle = .named
        // A clock that runs a little ahead must not make it the future.
        let now = isDemo ? Demo.now : .now
        if now.timeIntervalSince(date) < 45 { return "just now" }
        return formatter.localizedString(for: min(date, now), relativeTo: now)
    }

    // MARK: Going places

    /// Where one is, to come back to it.
    private struct Place: Equatable { var page: Page; var path: [String]; var part: Part; var automation: Automation?; var security: Security? }
    private var before: [Place] = []
    private var ahead: [Place] = []
    private var here: Place {
        get { Place(page: page, path: path, part: part, automation: page == .automation ? automation : nil, security: page == .security ? security : nil) }
        set {
            if newValue.page != page {
                if newValue.page == .run && !marked.isEmpty && runner.phase != .running { runner.targets = marked }
                if newValue.page == .compare { comparison = marked }
                marked = []
            }
            (page, path, part) = (newValue.page, newValue.path, newValue.part)
            if let part = newValue.automation { automation = part }
            if let part = newValue.security { security = part }
        }
    }
    private func go(to place: Place) {
        guard place != here else { return }
        before.append(here)
        if before.count > 60 { before.removeFirst() }
        ahead = []
        here = place
    }
    func show(_ page: Page) {
        if page != self.page { marked = [] } // what was picked belongs to the list it was picked in
        go(to: Place(page: page, path: [], part: .overview, automation: page == .automation ? automation : nil, security: page == .security ? security : nil))
    }
    func show(automation part: Automation) { go(to: Place(page: .automation, path: [], part: .overview, automation: part)) }
    func show(security part: Security) { go(to: Place(page: .security, path: [], part: .overview, security: part)) }
    /// What is shown, with the part of automation or security: each is a page of its own.
    struct Spot: Hashable { var page: Page; var automation: Automation?; var security: Security? }
    var spot: Spot { Spot(page: page, automation: here.automation, security: here.security) }
    /// Whose playbooks are shown.
    enum Kind: String { case fleet, ansible }
    var bothKinds: Bool { isDemo || hello?.features.contains("playbooks") == true }
    var kind: Kind { bothKinds ? remembered : .ansible }

    /// Whether a playbook is open on its page: it is closed before one leaves.
    private var bookOpen: Bool { path.isEmpty && page == .automation && automation == .playbooks && (kind == .ansible ? playbooks.chosen != nil : books.book != nil && books.draft == nil) }
    /// The folder one is in, which has a way back of its own.
    private var folder: Browser? { page == .files && path.isEmpty && !files.same ? files.active : nil }
    var canGoBack: Bool { bookOpen || folder?.canGoBack == true || !before.isEmpty }
    var canGoForward: Bool { folder?.canGoForward == true || !ahead.isEmpty }
    func goBack() {
        if bookOpen { return kind == .ansible ? playbooks.close() : books.close() }
        if let folder, folder.canGoBack { Task { await folder.goBack(client) }; return }
        guard let last = before.popLast() else { return }
        ahead.append(here)
        here = last
    }
    func goForward() {
        if let folder, folder.canGoForward { Task { await folder.goForward(client) }; return }
        guard let next = ahead.popLast() else { return }
        before.append(here)
        here = next
    }
    func open(_ name: String, _ part: Part = .overview) {
        var place = Place(page: .servers, path: [name], part: part)
        if case .group = page { place.page = page }
        go(to: place)
    }
    /// Picks one server: its details stand beside the list then.
    func pick(_ name: String) { marked = [name] }
    /// The one server that is picked.
    var taken: Server? { marked.count == 1 ? marked.first.flatMap(server) : nil }
    func mark(_ name: String) { if marked.remove(name) == nil { marked.insert(name) } }
    /// What a menu on a server is about: all marked ones if it is one of them.
    func about(_ name: String) -> [String] { marked.contains(name) ? marked.sorted() : [name] }
    /// Opens a window; only a view can do that.
    @ObservationIgnored var openTerminal: (String) -> Void = { _ in }
    @ObservationIgnored var settings: () -> Void = {}
    /// A new session on a server, on the page with the terminals.
    func terminal(on server: String) {
        show(.terminal)
        terminals.open(on: server, client)
    }
    /// The server whose page is open.
    var current: Server? { path.last.flatMap(server) }
    /// What a command from the menu is about: the open server, else the marked ones.
    var chosen: [String] { current.map { [$0.name] } ?? marked.sorted() }
    func openPalette() {
        query = ""
        paletteOpen = true
    }

    // MARK: Connection

    /// Finds the controller, connects and stays connected. Only one of these runs.
    func stayConnected() async {
        connecting?.cancel()
        let now = Task { await connect() }
        connecting = now
        await now.value
    }

    private func connect() async {
        guard !isDemo else { return }
        herald.open = { [weak self] server in
            NSApp.activate()
            self?.open(server)
        }
        herald.openRun = { [weak self] id in
            guard let self else { return }
            NSApp.activate()
            self.remembered = .fleet
            self.show(.automation)
            self.books.open(run: id, in: self)
        }
        while !Task.isCancelled {
            do {
                guard let controller = try Controller.find() else {
                    // Whoever installs it in a terminal does not have to come back and click.
                    setup = .missing
                    try await Task.sleep(for: .seconds(2))
                    continue
                }
                let state = try await controller.connect()
                switch state.status {
                case "ready":
                    guard let socket = state.socket else { throw Controller.Problem.failed("Fleet did not say where it listens.") }
                    try await follow(FleetClient(socket: socket))
                case "not-initialized": setup = .fresh; return
                case "disabled": setup = .disabled; return
                default: throw Controller.Problem.failed(state.message ?? "")
                }
            } catch Controller.Problem.untrusted(let path) { setup = .untrusted(path); return
            } catch Controller.Problem.tooOld(let path) { setup = .tooOld(command: Controller.updateCommand(for: path)); return
            } catch Controller.Problem.failed(let message) { lost(message)
            } catch is CancellationError { return
            } catch { lost(error.localizedDescription) }
            try? await Task.sleep(for: .seconds(online ? 0.3 : 3))
        }
    }

    private func lost(_ message: String) {
        // What was shown stays; only without anything to show does it fill the window.
        if setup == .ready { online = false } else { setup = .failed(message) }
    }

    /// Shows what the daemon has and what it says has changed, until the
    /// connection ends.
    private func follow(_ client: FleetClient) async throws {
        self.client = client
        runner.client = client
        playbooks.client = client
        books.client = client
        jobs.client = client
        features.client = client
        let events = try await client.stream("/api/app/events")
        for try await event in events {
            switch event.event {
            case "ready":
                hello = try await client.hello()
                try await refresh(Set(Topic.allCases))
                if hello?.features.contains("ansible") == true { try await playbooks.refresh(["ansible.status", "ansible.library", "ansible.runs"]) }
                if hello?.features.contains("playbooks") == true { try await books.refresh(["playbooks.library", "playbooks.runs"]) }
                if hello?.features.contains("tasks") == true { try await jobs.refresh() }
                try await features.start(offering: hello?.features ?? [])
                (setup, online) = (.ready, true)
            case "changed":
                struct Change: Decodable { var topics: [String] }
                let change = try API.decoder().decode(Change.self, from: Data(event.data.utf8))
                try await refresh(Set(change.topics.compactMap(Topic.init)))
                if change.topics.contains("tasks") { try await jobs.refresh() }
                try await features.refresh(Set(change.topics))
                if change.topics.contains(where: { $0.hasPrefix("ansible.") }) { try await playbooks.refresh(Set(change.topics)) }
                if change.topics.contains(where: { $0.hasPrefix("playbooks.") }) {
                    let before = Set(books.asking.map(\.id))
                    try await books.refresh(Set(change.topics))
                    for run in books.asking where !before.contains(run.id) { herald.ask(run, appIsActive: NSApp.isActive) }
                }
            default: break
            }
        }
    }

    /// Reads the servers again at once, after a change whose result is shown next.
    func reread() async throws { try await refresh([.overview]) }

    enum Topic: String, CaseIterable { case overview, insights, history, alerts, approvals, updates, config }

    private func refresh(_ topics: Set<Topic>) async throws {
        guard let client else { return }
        if topics.contains(.history) {
            let asked = hours, answer = try await client.history(hours: asked, buckets: Self.buckets(asked))
            if asked == hours { history = History(answer) } // else another time was chosen meanwhile
        }
        if !topics.isDisjoint(with: [.overview, .alerts, .history]) {
            let loads = Dictionary(history.rows.map { ($0.server, $0.load) }, uniquingKeysWith: { a, _ in a })
            let rows = try await client.overview().servers.map { Server($0, history: (loads[$0.name] ?? []).map { $0.map { $0 * 100 } }) }
            (servers, read) = (rows, .now)
        }
        if !topics.isDisjoint(with: [.insights, .overview, .alerts, .approvals, .updates]) {
            let items = try await client.insights().insights.map(Insight.init)
            insights = items
            herald.look(at: items, appIsActive: NSApp.isActive)
        }
        if topics.contains(.approvals) { approvals = try await client.approvals() }
        if topics.contains(.config) { hello = try await client.hello() }
    }

    static func buckets(_ hours: Int) -> Int { switch hours { case ...1: 30; case ...24: 48; case ...168: 56; default: 60 } }

    func showHours(_ value: Int) {
        hours = value
        guard !isDemo else { return }
        attempt { try await self.refresh([.history]) }
    }

    /// First-time setup after a fresh installation.
    func setUp() {
        Task {
            do {
                let state = try await Controller.find()?.setUp()
                if state?.status == "error" { setup = .failed(state?.message ?? "") } else { setup = .looking; await stayConnected() }
            } catch { setup = .failed(error.localizedDescription) }
        }
    }
    func tryAgain() {
        if setup != .ready { setup = .looking }
        Task { await stayConnected() }
    }
    /// Installs fleet, or updates one from before the app, sets it up and connects.
    func install() {
        let old = if case .tooOld = setup { true } else { false }
        connecting?.cancel() // it looks for fleet, too
        setup = .installing(step: 0)
        Task {
            var installed: Installer.Installed?
            do {
                if old, let controller = try Controller.find() {
                    try await controller.update()
                } else {
                    guard let installer = Installer.bundled else { throw Controller.Problem.failed("This copy of the app has no installer. Download the app again.") }
                    installed = try await installer.install(for: self.updater.current) { stage in
                        await MainActor.run { self.setup = .installing(step: stage == .download ? 0 : stage == .verify ? 1 : 2) }
                    }
                }
                setup = .installing(step: 3)
                guard let controller = try Controller.find() else { throw Controller.Problem.failed("Fleet was installed, but this app cannot find it.") }
                let state = try await controller.connect()
                if state.status == "not-initialized", try await controller.setUp().status == "error" { throw Controller.Problem.failed("Fleet could not create its settings.") }
                if let installed { tell(installed) }
                await stayConnected()
            } catch Controller.Problem.failed(let message) { setup = .failed(message)
            } catch Controller.Problem.tooOld(let path) { setup = .failed("\(path) is still a version from before the app. Update it the way you installed it, then try again.")
            } catch Controller.Problem.untrusted(let path) { setup = .untrusted(path)
            } catch { setup = .failed(error.localizedDescription) }
        }
    }

    private func tell(_ installed: Installer.Installed) {
        guard installed.terminalError == nil else { say("The Fleet CLI is installed. It is at \(installed.path)"); return }
        say("The Fleet CLI is installed. New terminal windows know the command fleet")
    }

    // MARK: Doing things

    /// Lets a request run, or not. A playbook run is decided about as a run.
    func decide(_ approval: API.Approval, _ yes: Bool) {
        attempt(yes ? "Approved, it runs now" : "Rejected") {
            if let run = approval.ansible { try await self.client?.decidePlaybook(run.runId, approve: yes) } else if let run = approval.playbook { try await self.client?.decideBook(run.runId, approve: yes) } else { try await self.client?.decide(approval.id, approve: yes) }
        }
    }

    /// Does work and says so when it fails.
    func attempt(_ done: String? = nil, _ work: @escaping @MainActor () async throws -> Void) {
        Task {
            do {
                try await work()
                if let done { say(done) }
            } catch is CancellationError {
            } catch { report(error) }
        }
    }
    func report(_ error: any Error) {
        let problem = error as? FleetError
        notice = Notice(text: problem?.message ?? error.localizedDescription, hint: problem?.hint, isProblem: true)
    }
    func say(_ text: String) { notice = Notice(text: text) }

    func act(_ insight: Insight, _ action: Insight.Action) {
        switch action.id {
        case "open-files": open(insight.server, .files)
        case "open-terminal": openTerminal(insight.server)
        case "view-logs": open(insight.server, .logs)
        case "history": show(.activity)
        case "review-approval": show(.approvals)
        case "reconnect": reconnect(insight.server)
        case "ack-alerts": attempt { try await self.client?.acknowledge(action.alerts) }
        case "later": attempt("You are reminded tomorrow") { try await self.client?.snooze(action.alerts, minutes: 24 * 60) }
        case "restart-service":
            guard let unit = action.unit else { return }
            attempt("\(unit) was restarted on \(insight.server)") { try await self.client?.act(on: unit, server: insight.server, action: "restart", confirmed: true) }
        case "apply-update": updateFleet()
        default: break
        }
    }

    /// Updates the controller and the agents. updating says how far it is.
    func updateFleet() {
        guard let client, updating == nil else { return }
        updating = Step(stage: "download", state: .running)
        attempt("Fleet is up to date") {
            defer { self.updating = nil }
            let id = try await client.applyUpdate()
            try await client.stages("/api/app/updates/apply/stream", id) { self.updating = $0 }
            // The daemon still runs the old release; connecting again restarts it.
            self.tryAgain()
        }
    }

    /// The question before a server leaves the fleet.
    struct Removal: Equatable {
        var server: String
        /// Set when its agent could not be removed: only the entry is left to remove.
        var problem: String?
    }

    /// Removes the agent from a server and the server from the list.
    func remove(_ removal: Removal) {
        guard let client else { return }
        let name = removal.server
        attempt("\(name) is no longer part of the fleet") {
            let run = try await client.command(["server", "remove"], (removal.problem == nil ? [] : ["--force"]) + ["--", name])
            do { try await self.finish(run) } catch let error as FleetError where removal.problem == nil {
                self.removing = Removal(server: name, problem: error.message)
                throw CancellationError() // the next question says it
            }
            self.marked.remove(name)
            if self.path.last == name { self.path = [] }
        }
    }

    func reconnect(_ name: String) {
        guard let client else { return }
        attempt("\(name) answers again") {
            let run = try await client.command(["server", "reconnect"], ["--", name])
            try await self.finish(run)
        }
    }

    /// Waits for a file transfer.
    func transfer(_ id: String, way: String = "", to: String = "") async throws {
        guard let client else { return }
        defer { moving.removeAll { $0.id == id } }
        for try await event in try await client.stream("/api/progress", [("id", id)]) {
            guard let now = try? API.decoder().decode(API.Transfer.self, from: Data(event.data.utf8)) else { continue }
            if let error = now.error { throw FleetError(code: "failed", message: error) }
            if now.done { return }
            let step = Moving(id: id, title: now.label, way: way, to: to, progress: now.percent / 100, size: now.words)
            if let i = moving.firstIndex(where: { $0.id == id }) { moving[i] = step } else { moving.append(step) }
        }
    }
    func stop(_ item: Moving) { attempt { try await self.client?.stopTransfer(item.id) } }

    /// Waits for a fleet command and throws what it printed when it fails.
    func finish(_ run: API.Run, output: ((String) -> Void)? = nil) async throws {
        guard let client else { return }
        struct Chunk: Decodable { var stream, text: String }
        var said = ""
        for try await event in try await client.stream("/api/runs/stream", [("id", run.id)]) {
            if event.event == "chunk", let chunk = try? API.decoder().decode(Chunk.self, from: Data(event.data.utf8)) {
                said += chunk.text
                output?(chunk.text)
            } else if event.event == "status", let now = try? API.decoder().decode(API.Run.self, from: Data(event.data.utf8)), now.state != "running" {
                guard now.state == "ok" else {
                    let last = said.split(separator: "\n").last { !$0.trimmingCharacters(in: .whitespaces).isEmpty }.map(String.init)
                    throw FleetError(code: "failed", message: last ?? now.error ?? "The command failed.")
                }
                return
            }
        }
    }
}

/// A command on several servers, and what they answered.
@Observable
final class Runner {
    enum Phase: Equatable { case idle, running, done, cancelled }
    var command = ""
    var targets: Set<String> = []
    private(set) var asked: [String] = []
    private(set) var groups: [AnswerGroup] = []
    private(set) var pending: [String] = []
    private(set) var phase = Phase.idle
    private(set) var ran = ""
    private(set) var seconds = 0.0
    /// Why it broke off, when it did.
    private(set) var problem: (any Error)?
    /// The daemon wants a yes before this one.
    struct Question {
        var message, command: String
        var servers: [String]
    }
    var question: Question?
    var client: FleetClient?
    private var id: String?
    private var following: Task<Void, Never>?

    func show(command: String, servers: [String], groups: [AnswerGroup]) {
        (self.command, ran, targets, asked, self.groups, phase, seconds) = (command, command, Set(servers), servers, groups, .done, 0.4)
    }

    var title: String {
        switch phase {
        case .idle: return "Ask all your servers at once"
        case .running: return pending.isEmpty ? "Asking" : "Waiting for \(pending.count) of \(asked.count)"
        case .cancelled: return "Stopped"
        case .done:
            if groups.count <= 1 { return groups.first.map { $0.status == "ok" ? (asked.count == 1 ? "Done" : "All agree") : "It did not work" } ?? "No answer" }
            guard let common = common?.servers.count else { return asked.count == 2 ? "The two differ" : "Every server says something else" }
            let rest = asked.count - common
            return "\(Wording.spelled(common)) \(common == 1 ? "says one thing" : "agree"), \(Wording.spelled(rest).lowercased()) \(rest == 1 ? "is" : "are") different"
        }
    }
    /// What most servers answered; nil when no answer came twice.
    var common: AnswerGroup? { groups.max { $0.servers.count < $1.servers.count }.flatMap { $0.servers.count > 1 || groups.count == 1 ? $0 : nil } }
    var subtitle: String {
        phase == .idle ? "Equal answers are put together, so you only read what differs."
            : "\(ran) on \(asked.count == 1 ? asked[0] : "\(asked.count) servers")" + (phase == .done ? ", \(seconds.formatted(.number.precision(.fractionLength(1)))) seconds" : "")
    }

    func run(in model: AppModel, confirming request: Question? = nil) {
        let command = request?.command ?? self.command
        let servers = request?.servers ?? targets.sorted()
        guard let client, !command.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, !servers.isEmpty else { return }
        model.attempt {
            do {
                let id = try await client.run(command, on: servers, confirmed: request != nil)
                self.follow(id, command: command, servers: servers, in: model)
            } catch let error as FleetError where error.code == "confirm-required" {
                self.question = Question(message: error.message, command: command, servers: servers)
            }
        }
    }

    func stop(in model: AppModel) {
        guard let id else { return }
        model.attempt { try await self.client?.cancelExec(id) }
    }

    func follow(_ id: String, command: String, servers: [String], in model: AppModel) {
        guard let client else { return }
        following?.cancel()
        self.id = id
        (ran, asked, pending, groups, phase, problem) = (command, servers, servers, [], .running, nil)
        following = Task {
            do {
                for try await event in try await client.stream("/api/app/exec/stream", [("id", id)]) where ["group", "result", "done"].contains(event.event) {
                    // The daemon has it all together; reading it again keeps the app simple.
                    let now = try await client.exec(id)
                    // Another command may have been started while this answer was on its way.
                    guard self.id == id else { return }
                    groups = (now.groups ?? []).map(AnswerGroup.init)
                    pending = now.pending ?? []
                    if now.state != "running" {
                        phase = now.state == "done" ? .done : .cancelled
                        seconds = (now.endedAt ?? .now).timeIntervalSince(now.startedAt)
                    }
                    if now.state != "running" { return }
                }
            } catch is CancellationError {
            } catch {
                guard self.id == id else { return }
                model.report(error); problem = error; phase = .cancelled
            }
        }
    }
}
