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
    case tooOld
    case disabled
    case failed(String)
    case ready

    static let steps = ["Downloading Fleet", "Checking both signatures", "Installing", "Starting the controller"]

    var title: String {
        switch self {
        case .looking: "Looking for Fleet"
        case .missing: "Fleet isn’t on this Mac yet"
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
        case .missing: "This app shows and controls your servers. The work is done by the Fleet controller, which runs quietly in the background."
        case .installing: "This takes about a minute. Nothing on your servers changes."
        case .fresh: "Fleet is installed. One click creates its keys and settings on this Mac, and you can start."
        case .untrusted(let path): "Other users of this Mac can change \(path). Repair its permissions or install Fleet again."
        case .tooOld: "The version on this Mac is from before the app. Update it once, and everything you have set up stays."
        case .disabled: "Someone turned off app.enabled in Fleet’s settings on this Mac."
        case .failed(let message): message
        }
    }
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
    enum Page: Hashable { case home, servers, activity, updates, approvals, compare, run, automation, group(String) }
    /// The parts of a server's page.
    enum Part: String, CaseIterable { case overview = "Summary", files = "Files", services = "Services", logs = "Logs", network = "Network" }

    var setup: Setup = .looking
    /// False while a lost connection is being restored.
    var online = true
    var page: Page = .home
    /// The servers that are opened on top of the page.
    var path: [String] = []
    var part = Part.overview
    /// The servers one has taken: they lie in the shelf, with what can be done with them.
    var marked: Set<String> = []
    var columns = NavigationSplitViewVisibility.all
    /// The colors people chose for their servers, by name.
    private(set) var tones = (UserDefaults.standard.dictionary(forKey: "tones") as? [String: String] ?? [:]).compactMapValues { Tone(rawValue: $0) }
    var remembered = Kind(rawValue: UserDefaults.standard.string(forKey: "playbooks") ?? "") ?? .fleet { didSet { UserDefaults.standard.set(remembered.rawValue, forKey: "playbooks") } }
    /// The favorites on the first page.
    private(set) var starred = Set(UserDefaults.standard.stringArray(forKey: "starred") ?? [])
    var paletteOpen = false
    var query = ""
    var addingServer = false
    /// The server that is about to be removed, after a question.
    var removing: Removal?
    var notice: Notice?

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
    let jobs = JobCenter()
    let updater = Updater()
    @ObservationIgnored let herald = Herald()
    @ObservationIgnored private var connecting: Task<Void, Never>?

    /// The daemon; nil in the demo.
    private(set) var client: FleetClient?
    let isDemo: Bool

    init(demo: Bool = CommandLine.arguments.contains("--demo") || ProcessInfo.processInfo.environment["FLEET_SNAPSHOTS"] != nil) {
        isDemo = demo
        guard demo else { return }
        setup = .ready
        servers = Demo.servers; insights = Demo.insights; history = Demo.history; playbooks.show(library: Demo.library, run: Demo.run); approvals = Demo.approvals
        jobs.show(offers: Demo.offers, runs: Demo.jobs)
        books.show(library: Demo.books, book: nil, catalog: Demo.catalog, run: nil)
        features.show(DemoFeatures())
    }

    // MARK: What is shown

    var groups: [String] { servers.reduce(into: []) { if !$0.contains($1.group) { $0.append($1.group) } } }

    /// How many are well, need a look, or cannot be reached. Everyone counts once.
    var counts: [(count: Int, words: String, health: Health)] {
        let troubled = Set(insights.map(\.server))
        var well = 0, warned = 0, lost = 0, waiting = 0
        for server in servers {
            if server.health == .offline { lost += 1 } else if server.health == .pending { waiting += 1 } else if server.health == .attention || troubled.contains(server.name) { warned += 1 } else { well += 1 }
        }
        return [(well, "healthy", Health.ok), (warned, warned == 1 ? "warning" : "warnings", .attention), (lost, "offline", .offline), (waiting, "waiting", .pending)].filter { $0.0 > 0 }.map { (count: $0.0, words: $0.1, health: $0.2) }
    }

    /// The color of a group: the one most of its servers have.
    func groupTone(_ name: String) -> Tone {
        let tones = servers.filter { $0.group == name }.map { tone($0.name) }
        return Tone.allCases.max { a, b in tones.count { $0 == a } < tones.count { $0 == b } } ?? .silver
    }
    /// How many servers have updates, as far as is known.
    var behind: Int {
        servers.count { server in
            guard let found = jobs.last("check-updates", on: server.name), (found.result.value?.count ?? 0) > 0 else { return false }
            guard let installed = jobs.last("install-updates", on: server.name), installed.run.startedAt > found.run.startedAt else { return true }
            return installed.result.state != .done
        }
    }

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
    private struct Place: Equatable { var page: Page; var path: [String]; var part: Part }
    private var before: [Place] = [], ahead: [Place] = []
    private var here: Place {
        get { Place(page: page, path: path, part: part) }
        set { if newValue.page != page { marked = [] }; (page, path, part) = (newValue.page, newValue.path, newValue.part) }
    }
    private func go(to place: Place) {
        guard place != here else { return }
        before.append(here)
        if before.count > 60 { before.removeFirst() }
        ahead = []
        here = place
    }
    func show(_ page: Page) { go(to: Place(page: page, path: [], part: .overview)) }
    /// Whose playbooks are shown.
    enum Kind: String { case fleet, ansible }
    var bothKinds: Bool { isDemo || hello?.features.contains("playbooks") == true }
    var kind: Kind { bothKinds ? remembered : .ansible }

    /// Whether a playbook is open on its page: it is closed before one leaves.
    private var bookOpen: Bool { path.isEmpty && page == .automation && (kind == .ansible ? playbooks.chosen != nil : books.book != nil && books.draft == nil) }
    var canGoBack: Bool { bookOpen || !before.isEmpty }
    var canGoForward: Bool { !ahead.isEmpty }
    func goBack() {
        if bookOpen { return kind == .ansible ? playbooks.close() : books.close() }
        guard let last = before.popLast() else { return }
        ahead.append(here)
        here = last
    }
    func goForward() {
        guard let next = ahead.popLast() else { return }
        before.append(here)
        here = next
    }
    func open(_ name: String, _ part: Part = .overview) {
        var place = Place(page: .servers, path: [name], part: part)
        if case .group = page { place.page = page }
        go(to: place)
    }
    /// Takes a server; the one that is already taken opens.
    func pick(_ name: String) {
        if marked == [name] { open(name) } else { withAnimation(.snappy(duration: 0.24)) { marked = [name] } }
    }
    /// What lies in the shelf: the open server, or the ones that were taken.
    var inHand: [Server] { current.map { [$0] } ?? servers.filter { marked.contains($0.name) } }

    func tone(_ name: String) -> Tone { tones[name] ?? .usual(for: name) }
    func star(_ name: String) {
        withAnimation(.smooth) { if starred.remove(name) == nil { starred.insert(name) } }
        UserDefaults.standard.set(starred.sorted(), forKey: "starred")
    }
    func paint(_ name: String, _ tone: Tone?) {
        withAnimation(.smooth) { tones[name] = tone }
        UserDefaults.standard.set(tones.mapValues(\.rawValue), forKey: "tones")
    }
    func mark(_ name: String) { withAnimation(.snappy(duration: 0.24)) { if marked.remove(name) == nil { marked.insert(name) } } }
    /// What a menu on a server is about: all marked ones if it is one of them.
    func about(_ name: String) -> [String] { marked.contains(name) ? marked.sorted() : [name] }
    /// Opens a window; only a view can do that.
    @ObservationIgnored var openTerminal: (String) -> Void = { _ in }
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
                guard let controller = try Controller.find() else { setup = .missing; return }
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
            } catch Controller.Problem.tooOld { setup = .tooOld; return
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
                withAnimation(.smooth(duration: 0.5)) { setup = .ready; online = true }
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
            withAnimation(.smooth) { servers = rows }
        }
        if !topics.isDisjoint(with: [.insights, .overview, .alerts, .approvals, .updates]) {
            let items = try await client.insights().insights.map(Insight.init)
            withAnimation(.smooth) { insights = items }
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
        let old = setup == .tooOld
        setup = .installing(step: 0)
        Task {
            do {
                if old, let controller = try Controller.find() {
                    try await controller.update()
                } else {
                    guard let installer = Installer.bundled else { throw Controller.Problem.failed("This copy of the app has no installer. Download the app again.") }
                    _ = try await installer.install { stage in
                        await MainActor.run { self.setup = .installing(step: stage == .download ? 0 : stage == .verify ? 1 : 2) }
                    }
                }
                setup = .installing(step: 3)
                guard let controller = try Controller.find() else { throw Controller.Problem.failed("Fleet was installed, but this app cannot find it.") }
                let state = try await controller.connect()
                if state.status == "not-initialized", try await controller.setUp().status == "error" { throw Controller.Problem.failed("Fleet could not create its settings.") }
                await stayConnected()
            } catch Controller.Problem.failed(let message) { setup = .failed(message)
            } catch { setup = .failed(error.localizedDescription) }
        }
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
    func transfer(_ id: String) async throws {
        guard let client else { return }
        for try await event in try await client.stream("/api/progress", [("id", id)]) {
            guard let now = try? API.decoder().decode(API.Transfer.self, from: Data(event.data.utf8)) else { continue }
            if let error = now.error { throw FleetError(code: "failed", message: error) }
            notice = Notice(id: Self.progressNotice, text: "\(now.label), \(Int(now.percent)) %")
            if now.done { notice = nil; return }
        }
    }
    private static let progressNotice = UUID()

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
    var question: String?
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

    func run(in model: AppModel, confirmed: Bool = false) {
        guard let client, !command.trimmingCharacters(in: .whitespaces).isEmpty, !targets.isEmpty else { return }
        let (command, servers) = (command, targets.sorted())
        model.attempt {
            do {
                let id = try await client.run(command, on: servers, confirmed: confirmed)
                self.follow(id, command: command, servers: servers, in: model)
            } catch let error as FleetError where error.code == "confirm-required" {
                self.question = error.message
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
        withAnimation(.smooth) { (ran, asked, pending, groups, phase, problem) = (command, servers, servers, [], .running, nil) }
        following = Task {
            do {
                for try await event in try await client.stream("/api/app/exec/stream", [("id", id)]) where ["group", "result", "done"].contains(event.event) {
                    // The daemon has it all together; reading it again keeps the app simple.
                    let now = try await client.exec(id)
                    // Another command may have been started while this answer was on its way.
                    guard self.id == id else { return }
                    withAnimation(.smooth) {
                        groups = (now.groups ?? []).map(AnswerGroup.init)
                        pending = now.pending ?? []
                        if now.state != "running" {
                            phase = now.state == "done" ? .done : .cancelled
                            seconds = (now.endedAt ?? .now).timeIntervalSince(now.startedAt)
                        }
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
