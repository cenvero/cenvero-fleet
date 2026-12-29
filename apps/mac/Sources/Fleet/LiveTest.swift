// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import AppKit
import FleetKit
import SwiftTerm
import SwiftUI

/// Uses the app like a person would, against a real daemon with real agents, on
/// the build machine: scripts/live-test.sh. Off unless FLEET_LIVE names a folder.
enum LiveTest {
    private static var failures = 0
    private static let folder = ProcessInfo.processInfo.environment["FLEET_LIVE"] ?? ""

    static func runIfAsked(_ model: AppModel) async {
        guard !folder.isEmpty else { return }
        NSApp.setActivationPolicy(.regular)
        Snapshots.allowTallWindows()
        try? await Task.sleep(for: .seconds(1))
        NSApp.activate(ignoringOtherApps: true)
        guard let window = NSApp.windows.first(where: { $0.canBecomeMain }) else { print("BAD  no window"); exit(1) }
        Snapshots.place(window)
        NSApp.appearance = NSAppearance(named: .darkAqua)
        do { try await use(model, window) } catch { check("no error", false, "\(error)") }
        print(failures == 0 ? "live test passed" : "live test: \(failures) problems")
        exit(failures == 0 ? 0 : 1)
    }

    private static func check(_ what: String, _ good: Bool, _ detail: @autoclosure () -> String = "") {
        if !good { failures += 1 }
        print(good ? "ok   \(what)" : "BAD  \(what): \(detail())")
        fflush(stdout)
    }

    /// Waits until something is true.
    private static func until(_ what: String, seconds: Double = 25, _ detail: @autoclosure () -> String = "", _ good: () -> Bool) async {
        let end = Date.now.addingTimeInterval(seconds)
        while !good() && Date.now < end { try? await Task.sleep(for: .milliseconds(100)) }
        check(what, good(), detail())
    }

    /// A job that serves a page, and a tunnel through which it is read.
    private static func tunnelsAndJobs(_ model: AppModel, _ window: NSWindow, _ client: FleetClient, _ name: String) async throws {
        let features = model.features
        for one in ["glance", "now", "tunnels", "jobs", "guards", "schedules", "ports"] { check("the daemon offers \(one)", features.has(one)) }
        guard features.has("tunnels"), features.has("jobs") else { return }
        let port = 18423, place = FileManager.default.temporaryDirectory.appending(path: "fleet-page-\(UUID().uuidString.prefix(6))")
        try FileManager.default.createDirectory(at: place, withIntermediateDirectories: true)
        try Data("through the tunnel".utf8).write(to: place.appending(path: "page.txt"))
        try await client.startBackgroundJob("Small website", "cd '\(place.path(percentEncoded: false))' && exec python3 -m http.server \(port) --bind 127.0.0.1", on: name)
        await until("a background job runs", "\(features.jobs)") { features.jobs.first?.status == "running" && features.jobs.first?.name == "Small website" }
        await until("and is among what goes on", "\(features.now)") { features.now.contains { $0.kind == "job" } }
        // The server is this machine: a tunnel that came first would take the port.
        var answers = false
        for _ in 0..<60 where !answers { answers = await curl("http://127.0.0.1:\(port)/page.txt") == "through the tunnel"; if !answers { try await Task.sleep(for: .milliseconds(500)) } }
        check("the job does its work", answers, "\(features.jobs)")

        let tunnel = try await client.openTunnel("Small website", to: "localhost", port, on: name, localPort: 0, keep: false)
        await until("a tunnel is open", "\(features.tunnels)") { features.tunnels.first?.isOpen == true }
        var page = ""
        for _ in 0..<20 where page.isEmpty { page = await curl("http://127.0.0.1:\(tunnel.localPort)/page.txt"); if page.isEmpty { try await Task.sleep(for: .milliseconds(500)) } }
        check("a page can be read through it", page == "through the tunnel" && tunnel.localPort != port, "\(page), \(tunnel)")
        await until("the overview counts it", "\(features.glance)") { features.glance.tunnels?.open == 1 }
        model.show(.tunnels)
        await Snapshots.shoot(window, "\(folder)/live-11-tunnels.png")

        var ports = try await client.ports(of: name, refresh: true)
        for _ in 0..<20 where ports.ports?.contains(where: { $0.port == port }) != true { try await Task.sleep(for: .milliseconds(500)); ports = try await client.ports(of: name) }
        check("the port is seen on the server", ports.ports?.contains { $0.port == port && $0.listening } == true, "\(ports)")
        model.open(name, .network)
        await Snapshots.shoot(window, "\(folder)/live-12-network.png")

        if let job = features.jobs.first {
            try await client.stopBackgroundJob(job.id)
            await until("a job can be stopped", "\(features.jobs)") { features.jobs.first?.status == "stopped" }
            model.show(automation: .jobs)
            await Snapshots.shoot(window, "\(folder)/live-13-jobs.png")
            try await client.forgetBackgroundJob(job.id)
            await until("and forgotten", "\(features.jobs)") { features.jobs.isEmpty }
        }
        try await client.closeTunnel(tunnel.id)
        await until("a tunnel can be closed", "\(features.tunnels)") { features.tunnels.first?.state == "closed" }
        check("nothing listens there any more", await curl("http://127.0.0.1:\(tunnel.localPort)/page.txt").isEmpty)
        try await client.forgetTunnel(tunnel.id)
        await until("and taken off the list", "\(features.tunnels)") { features.tunnels.isEmpty }
        let words = try await client.scheduleWords("0 2 * * *")
        check("a schedule is said in words", words == "Every day at 02:00", words)
        check("an odd one has words too", !(try await client.scheduleWords("7,11 3-5 * * 2").isEmpty))
        do { _ = try await client.scheduleWords("61 * * * *"); check("a wrong one is refused", false) } catch let error as FleetError { check("a wrong one is refused", error.code == "bad-request", "\(error)") }
        try? FileManager.default.removeItem(at: place)
    }

    /// Who may do what: an access can do what its ticks say, and nothing else.
    private static func safety(_ model: AppModel, _ window: NSWindow, _ client: FleetClient, _ name: String) async throws {
        let features = model.features
        for one in ["secrets", "tokens", "rules", "keys", "log", "tags"] { check("the daemon offers \(one)", features.has(one)) }
        guard features.has("tokens"), let other = model.servers.map(\.name).first(where: { $0 != name }) else { return }

        try await client.setSecret("live-password", to: "correct horse", isNew: true)
        await until("a secret is stored", "\(features.secrets)") { features.secrets.map(\.name) == ["live-password"] }
        do { try await client.setSecret("live-password", to: "another", isNew: true); check("a new secret never replaces one", false) } catch let error as FleetError { check("a new secret never replaces one", error.code == "exists", "\(error)") }

        func access(_ title: String, _ rights: [Right], servers: [String]) async throws -> String {
            try await client.createToken(.init(name: title, kind: "script", servers: servers, allowCommands: rights.flatMap(\.commands), readOnlyDefault: true, destructiveAllowed: rights.contains(where: \.changes), expires: .now.addingTimeInterval(3600)))
        }
        let looker = try await access("Only looks", [.see, .logs], servers: []), worker = try await access("Runs commands", [.commands], servers: [name])
        await until("two accesses are on the list", "\(features.tokens)") { features.tokens.count == 2 }
        check("the list says what they may", features.tokens.first { $0.name == "Runs commands" }?.rights.may.first == "Run commands", "\(features.tokens.map(\.rights))")
        var ran = await fleet(["status"], as: looker)
        check("who may look can look", ran.code == 0, ran.text)
        ran = await fleet(["exec", name, "echo no"], as: looker)
        check("who may look runs nothing", ran.code != 0 && ran.text.contains("denied"), ran.text)
        ran = await fleet(["exec", name, "echo answer-$((40+2))"], as: worker)
        check("who may run commands does", ran.code == 0 && ran.text.contains("answer-42"), ran.text)
        ran = await fleet(["exec", other, "echo no"], as: worker)
        check("but on no other server", ran.code != 0 && ran.text.contains("denied"), ran.text)
        ran = await fleet(["logs", name], as: worker)
        check("and nothing else", ran.code != 0 && ran.text.contains("denied"), ran.text)
        await until("its use is counted", "\(features.tokens)") { features.tokens.first { $0.name == "Runs commands" }?.use?.count ?? 0 > 0 }
        model.show(security: .access)
        await Snapshots.shoot(window, "\(folder)/live-14-access.png")
        if let token = features.tokens.first(where: { $0.name == "Runs commands" }) { try await client.revokeToken(token.prefix) }
        ran = await fleet(["exec", name, "echo no"], as: worker)
        check("a revoked access is worth nothing", ran.code != 0 && ran.text.contains("denied"), ran.text)

        let before = features.rules
        var rules = before
        rules.ask.append("live-test-asks"); rules.never.append("live-test-never")
        try await client.saveRules(rules, before: before)
        await until("rules are saved", "\(features.rules)") { features.rules.never.contains("live-test-never") }
        var verdicts: [String?] = []
        for command in ["echo live-test-asks", "x live-test-never", "uptime"] { verdicts.append(try await client.testRules(command, output: false).result) }
        check("a command is held against them", verdicts == ["ask", "never", "allow"], "\(verdicts)")
        do { try await client.saveRules(before, before: before); check("nobody's change is overwritten", false) } catch let error as FleetError { check("nobody's change is overwritten", error.code == "conflict", "\(error)") }
        model.security = .rules
        await Snapshots.shoot(window, "\(folder)/live-15-rules.png")
        do {
            let opened = try await client.openTerminal("db-01", columns: 80, rows: 24)
            try? await client.closeTerminal(opened.id)
            check("a rule keeps shells closed", false)
        } catch { check("a rule keeps shells closed", (error as? FleetError)?.code == "blocked", "\(error)") }
        model.show(.terminal)
        try? await Task.sleep(for: .seconds(1))
        await Snapshots.shoot(window, "\(folder)/live-15b-no-shells.png")
        model.show(.security)
        try await client.saveRules(before, before: features.rules)

        check("the key is known", features.keys?.keys.contains { $0.current && $0.postQuantum } == true, "\(String(describing: features.keys))")
        let plan = try await client.keyPlan()
        check("a new key could be made", (plan.blockers ?? []).isEmpty && (plan.direct ?? []).count == 3, "\(plan)")
        model.security = .keys
        await Snapshots.shoot(window, "\(folder)/live-16-keys.png")

        let page = try await client.logPage("live-password")
        check("the log knows of the secret, not of its value", page.entries.contains { $0.target?.contains("live-password") == true } && !"\(page)".contains("correct horse"), "\(page)")
        let proof = try await client.proveLog()
        check("nobody has changed the log", !proof.supported || proof.intact, "\(proof)")
        model.security = .log
        await Snapshots.shoot(window, "\(folder)/live-17-log.png")
        try await client.removeSecret("live-password")
        await until("a secret can be removed", "\(features.secrets)") { features.secrets.isEmpty }
    }

    /// Checks, watched files, two folders held against each other and kept the same.
    private static func upkeep(_ model: AppModel, _ window: NSWindow, _ client: FleetClient, _ name: String) async throws {
        let features = model.features
        for one in ["health", "inventory", "drift", "copies", "syncs"] { check("the daemon offers \(one)", features.has(one)) }
        guard features.has("drift"), features.has("syncs") else { return }

        let row = try await client.doctor(name, again: true)
        check("a server is looked at thoroughly", (row?.checks.count ?? 0) >= 3 && row?.checks.allSatisfy { !$0.title.isEmpty } == true, "\(String(describing: row))")
        model.open(name, .health)
        await Snapshots.shoot(window, "\(folder)/live-18-health.png")

        var machines = try await client.machines(refresh: true)
        for _ in 0..<40 where !machines.contains(where: { ($0.cpuCount ?? 0) > 0 }) { try await Task.sleep(for: .milliseconds(500)); machines = try await client.machines() }
        check("the inventory knows the machines", machines.count == 3 && machines.contains { ($0.cpuCount ?? 0) > 0 && ($0.memoryBytes ?? 0) > 1 << 30 }, "\(machines)")
        let table = String(decoding: try await client.machinesFile("csv"), as: UTF8.self)
        check("it can be taken along as a table", table.split(whereSeparator: \.isNewline).count == 4 && table.contains(name), table)

        let place = FileManager.default.temporaryDirectory.appending(path: "fleet-care-\(UUID().uuidString.prefix(6))"), files = FileManager.default
        for folder in ["mac", "server"] { try files.createDirectory(at: place.appending(path: folder), withIntermediateDirectories: true) }
        let base = place.resolvingSymlinksInPath().path(percentEncoded: false).replacing(/\/$/, with: "")
        func write(_ text: String, _ path: String) throws { try Data(text.utf8).write(to: place.appending(path: path)) }

        try write("one\ntwo\nthree\n", "watched.conf")
        try await client.watchFiles([base + "/watched.conf"], on: name)
        await until("a file is watched", "\(String(describing: features.drift))") { features.drift?.servers.first?.files.first?.isAsItWas == true }
        try write("one\n2\nthree\n", "watched.conf")
        try await client.checkFiles(on: name)
        await until("its change is noticed", "\(String(describing: features.drift))") { features.drift?.servers.first?.files.first?.state == "changed" }
        let lines = DiffLine.read(try await client.difference(of: base + "/watched.conf", on: name).diff ?? "")
        check("one sees what has changed", lines.contains { $0.kind == .removed && $0.text == "two" } && lines.contains { $0.kind == .added && $0.text == "2" }, "\(lines)")
        model.open(name, .changes)
        await Snapshots.shoot(window, "\(folder)/live-19-changed.png")
        try await client.acceptFile(base + "/watched.conf", on: name)
        await until("a change can be accepted", "\(String(describing: features.drift))") { features.drift?.servers.first?.files.first?.isAsItWas == true }
        try FileManager.default.setAttributes([.posixPermissions: 0o666], ofItemAtPath: base + "/watched.conf")
        try await client.checkFiles(on: name)
        await until("everybody may write to it: that is noticed", "\(String(describing: features.drift))") { features.drift?.servers.first?.files.first?.changes?.contains { $0.contains("everybody may write") } == true }
        await Snapshots.shoot(window, "\(folder)/live-19b-permissions.png")
        try await client.watchFiles([], on: name)

        try write("the same", "mac/same.txt"); try write("the same", "server/same.txt")
        try write("new", "mac/index.html"); try write("old", "server/index.html"); try write("only here", "mac/more.txt")
        let result = try await client.compareFolders(("", base + "/mac"), (name, base + "/server"))
        check("two folders are held against each other", result.different.map(\.path) == ["index.html"] && result.onlyA.map(\.path) == ["more.txt"] && result.onlyB.isEmpty && result.same.map(\.path) == ["same.txt"], "\(result)")

        let sync = Feature.NewSync(server: name, local: base + "/mac", remote: base + "/server", from: "local", name: "Live", noDelete: true, keep: false)
        let plan = try await client.planSync(sync)
        check("one sees before what is copied", plan.copy == 2 && plan.delete == 0, "\(plan)")
        try await client.startSync(sync, confirmed: false)
        func there(_ path: String) -> String { (try? String(contentsOf: place.appending(path: "server/" + path), encoding: .utf8)) ?? "" }
        await until("both folders are the same", "\(features.syncs)") { there("index.html") == "new" && there("more.txt") == "only here" }
        try write("newer", "mac/index.html")
        await until("a change is copied by itself", "\(features.syncs)") { there("index.html") == "newer" }
        await until("and it says so", "\(features.syncs)") { features.syncs.first?.state == "watching" && features.syncs.first?.files == 3 }
        model.files.same = true; model.show(.files)
        await Snapshots.shoot(window, "\(folder)/live-20-same.png")
        if let id = features.syncs.first?.id {
            try await client.changeSync(id, "pause")
            await until("it can be paused", "\(features.syncs)") { features.syncs.first?.state == "paused" }
            try await client.changeSync(id, "stop")
            await until("and stopped", "\(features.syncs)") { features.syncs.isEmpty }
        }
        check("the files stay", there("more.txt") == "only here")
        model.files.same = false
        try? files.removeItem(at: place)
    }

    /// Settings, limits, backups, scripts, templates and what else one arranges once.
    private static func managing(_ model: AppModel, _ window: NSWindow, _ client: FleetClient, _ name: String) async throws {
        let features = model.features
        for one in ["settings", "notify", "backups", "scripts", "templates", "agents", "enroll", "helpers"] { check("the daemon offers \(one)", features.has(one)) }
        guard features.has("settings") else { return }

        check("every setting explains itself", features.settings.count > 5 && features.settings.allSatisfy { !$0.title.isEmpty && !$0.help.isEmpty && !$0.section.isEmpty }, "\(features.settings)")
        if let setting = features.settings.first(where: { $0.key == "edit-backups" }) {
            try await client.save(setting, to: .number(7), confirmed: false)
            await until("a setting is saved", "\(features.settings)") { features.settings.first { $0.key == "edit-backups" }?.value == .number(7) }
            do { try await client.save(setting, to: .number(8), confirmed: false); check("a setting changed meanwhile is not overwritten", false) } catch let error as FleetError { check("a setting changed meanwhile is not overwritten", error.code == "conflict", "\(error)") }
        }
        let limits = try await client.limits()
        var other = limits
        other.disk.warning = 71
        try await client.saveLimits(other, before: limits)
        let read = try await client.limits()
        check("limits are saved", read.disk.warning == 71 && read.cpu == limits.cpu, "\(read)")
        try await client.saveLimits(limits, before: other)

        try await client.saveNotice(nil, kind: "slack", address: "https://hooks.example.com/services/live-secret", events: ["offline"], inside: true)
        await until("somebody else is told", "\(String(describing: features.notices))") { features.notices?.targets.count == 1 }
        check("the address is not given back", !"\(String(describing: features.notices))".contains("live-secret"), "\(String(describing: features.notices))")
        if let target = features.notices?.targets.first {
            try await client.saveNotice(target.id, kind: target.kind, address: "", events: ["offline", "online"], inside: target.internal == true)
            await until("a place can be changed without its address", "\(String(describing: features.notices))") { features.notices?.targets.first?.events.count == 2 }
            check("one in the user's own network stays that", features.notices?.targets.first?.internal == true, "\(String(describing: features.notices))")
            try await client.removeNotice(target.id)
        }
        await until("and no more", "\(String(describing: features.notices))") { features.notices?.targets.isEmpty == true }

        try await client.makeBackup()
        await until("a backup is made", "\(String(describing: features.backups))") { features.backups?.backups.isEmpty == false }
        if let file = features.backups?.backups.first {
            let contents = try await client.checkBackup(file.file)
            check("one sees what is in it", contents.servers == 3 && contents.keys && contents.problem == nil, "\(contents)")
            try await client.removeBackup(file.file)
            await until("a backup can be deleted", "\(String(describing: features.backups))") { features.backups?.backups.isEmpty == true }
        }

        try await client.saveScript("live-hello", "echo \"hello from $((40+2))\"\n", before: nil)
        await until("a script is kept", "\(features.scripts)") { features.scripts.first?.name == "live-hello" }
        do { try await client.saveScript("live-hello", "echo no\n", before: nil); check("a new script never replaces one", false) } catch let error as FleetError { check("a new script never replaces one", error.code == "exists", "\(error)") }
        model.runner.targets = [name]
        model.runner.follow(try await client.runScript("live-hello", on: [name], confirmed: false), command: "live-hello", servers: [name], in: model)
        await until("it runs, and its answer is there", "\(model.runner.groups) \(model.runner.problem.map { "\($0)" } ?? "")") { model.runner.phase == .done && model.runner.groups.first?.output.contains("hello from 42") == true }
        try await client.removeScript("live-hello")

        let template = Feature.TemplateText(name: "live", description: "For the test", services: [.init(name: "cron")], ports: [8443])
        try await client.saveTemplate(template, before: nil)
        await until("a template is kept", "\(features.templates)") { features.templates.contains { $0.name == "live" && $0.ports == [8443] } }
        let plan = try await client.planTemplate("live", on: name)
        check("one sees what it would change", plan.changes > 0 && plan.steps.allSatisfy { !$0.title.isEmpty }, "\(plan)")
        try await client.removeTemplate("live")

        check("every server has its agent on the list", features.agents?.agents.count == 3, "\(String(describing: features.agents))")
        check("programs that can learn Fleet are known", !features.helpers.isEmpty && features.helpers.allSatisfy { !$0.name.isEmpty }, "\(features.helpers)")
        do {
            let enrollment = try await client.enroll("far-away", address: "192.0.2.7", confirmed: false)
            check("a server behind a firewall gets its code", !enrollment.code.isEmpty && !(enrollment.line ?? "").contains(enrollment.code) && !enrollment.byHand.contains(enrollment.code), enrollment.byHand)
            try await client.cancelEnroll("far-away")
        } catch let error as FleetError { check("or it is said why not", error.code == "conflict" && error.hint != nil, "\(error)") }
    }

    /// The command line with an access of its own.
    private static func fleet(_ arguments: [String], as token: String) async -> (code: Int32, text: String) {
        let run = Process(), out = Pipe(), environment = ProcessInfo.processInfo.environment
        guard let program = environment["FLEET_PROGRAM"] else { return (-1, "no FLEET_PROGRAM") }
        run.executableURL = URL(filePath: program)
        run.arguments = arguments
        run.environment = environment.merging(["FLEET_TOKEN": token]) { $1 }
        (run.standardOutput, run.standardError, run.standardInput) = (out, out, FileHandle.nullDevice)
        do { try run.run() } catch { return (-1, "\(error)") }
        let end = Date.now.addingTimeInterval(40)
        while run.isRunning && Date.now < end { try? await Task.sleep(for: .milliseconds(50)) }
        if run.isRunning { run.terminate(); return (-1, "it did not end") }
        return (run.terminationStatus, String(decoding: out.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self))
    }

    private static func curl(_ address: String) async -> String {
        let curl = Process(), out = Pipe()
        curl.executableURL = URL(filePath: "/usr/bin/curl")
        curl.arguments = ["-s", "-f", "-m", "5", address]
        curl.standardOutput = out
        do { try curl.run() } catch { return "" }
        while curl.isRunning { try? await Task.sleep(for: .milliseconds(50)) }
        return String(decoding: out.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self)
    }

    private static func use(_ model: AppModel, _ window: NSWindow) async throws {
        await until("a fresh computer asks to be set up", "\(model.setup)") { model.setup == .fresh }
        await Snapshots.shoot(window, "\(folder)/live-1-fresh.png")
        model.setUp()
        await until("set up and connected", "\(model.setup)") { model.setup == .ready && model.client != nil }
        check("no servers yet", model.servers.isEmpty, "\(model.servers.map(\.name))")
        await Snapshots.shoot(window, "\(folder)/live-2-empty.png")

        // The script adds these from outside and restarts the daemon in between.
        await until("servers added elsewhere appear", seconds: 60, "\(model.servers.map(\.name)), online \(model.online), \(model.notice?.text ?? "")") { model.servers.count == 3 }
        await until("their readings arrive", seconds: 60, "\(model.servers.map { "\($0.name) \($0.cpu ?? -1) \($0.health)" })") { model.servers.allSatisfy { $0.cpu != nil && $0.memory != nil && $0.disk != nil } }
        await until("tags make groups", "\(model.groups)") { Set(model.groups) == ["Production", "Staging"] }
        await until("connected again after the restart", "\(model.online) \(model.setup)") { model.online && model.setup == .ready }
        await Snapshots.shoot(window, "\(folder)/live-3-fleet.png")
        guard let client = model.client, let name = model.servers.first?.name else { return }

        model.show(.run)
        model.runner.targets = Set(model.servers.map(\.name))
        model.runner.command = "echo same; test \"$PPID\" -gt 1"
        model.runner.run(in: model)
        await until("a command on all servers ends", "\(model.runner.phase) \(model.runner.problem.map { "\($0)" } ?? "")") { model.runner.phase == .done }
        check("equal answers are one group", model.runner.groups.count == 1 && model.runner.groups.first?.servers.count == 3 && model.runner.groups.first?.output == "same", "\(model.runner.groups)")
        model.runner.command = "echo \"$$\" | tr -d '0-9'; echo \"$RANDOM$RANDOM\""
        model.runner.run(in: model)
        await until("a second command starts afresh", "\(model.runner.ran)") { model.runner.ran == model.runner.command && model.runner.phase == .done }
        check("different answers are kept apart", model.runner.groups.count == 3 && Set(model.runner.groups.flatMap(\.servers)).count == 3, "\(model.runner.groups)")
        await Snapshots.shoot(window, "\(folder)/live-4-run.png")

        try await jobs(model, window, name)
        try await tunnelsAndJobs(model, window, client, name)
        try await safety(model, window, client, name)
        try await upkeep(model, window, client, name)
        try await managing(model, window, client, name)

        model.open(name)
        await Snapshots.shoot(window, "\(folder)/live-5-server.png")
        model.openTerminal(name)
        await until("the terminal shows a prompt", screen(name)) { atPrompt(name) }
        terminal(name)?.send(txt: "echo \"answer-$((40+2))-$(stty size | tr ' ' x)\"\n")
        await until("typing in the terminal works", screen(name)) { screen(name).contains("answer-42-") }
        if let size = terminal(name)?.getTerminal().getDims() { await until("the shell knows the size of the terminal", "\(size) in \(screen(name))") { screen(name).contains("answer-42-\(size.rows)x\(size.cols)") } }
        if let own = its(name) { await Snapshots.shoot(own, "\(folder)/live-5b-terminal.png") }
        if let other = model.servers.map(\.name).first(where: { $0 != name }) {
            model.openTerminal(other)
            await until("another server gets a terminal of its own", screen(other)) { atPrompt(other) && !screen(other).contains("answer-42") && screen(name).contains("answer-42") }
            its(other)?.close()
        }
        its(name)?.close()
        await until("a closed window ends its terminal") { terminal(name) == nil }
        window.makeKeyAndOrderFront(nil)

        // The same in a tab of the main window, which goes on while another page is shown.
        model.terminal(on: name)
        await until("a session opens in a tab", "\(model.terminals.sessions.count)") { model.terminals.current?.lastLines(3).contains("$") == true || model.terminals.current?.lastLines(3).contains("%") == true || model.terminals.current?.lastLines(3).contains("#") == true }
        await Snapshots.shoot(window, "\(folder)/live-5c-tab.png")
        model.show(.home)
        model.terminals.current?.session.view.send(txt: "echo \"still-$((40+2))\"\n")
        await until("it goes on in the background", model.terminals.current?.lastLines(6) ?? "") { model.terminals.current?.lastLines(6).contains("still-42") == true }
        // The servers of this test are this machine, so its processes can be seen.
        model.terminals.current?.session.view.send(txt: "echo \"shell-$$-\"\n")
        func shell() -> pid_t? { (model.terminals.current?.lastLines(6)).flatMap { $0.firstMatch(of: /shell-(\d+)-/) }.flatMap { pid_t($0.1) } }
        await until("the shell says who it is", model.terminals.current?.lastLines(6) ?? "") { shell() != nil }
        if let pid = shell() {
            check("it runs", kill(pid, 0) == 0)
            check("the app may quit", Quitting().applicationShouldTerminate(NSApp) == .terminateNow)
            await until("no shell stays on a server when the app quits", seconds: 5, "\(pid)") { kill(pid, 0) != 0 && errno == ESRCH }
        }
        if let tab = model.terminals.current { model.terminals.close(tab.id) }
        check("a closed tab is gone", model.terminals.sessions.isEmpty)

        let place = FileManager.default.temporaryDirectory.appending(path: "fleet live ü \(UUID().uuidString.prefix(6))")
        try FileManager.default.createDirectory(at: place, withIntermediateDirectories: true)
        let base = place.resolvingSymlinksInPath().path(percentEncoded: false).replacing(/\/$/, with: "")
        try await client.makeFolder("a & b", in: base, server: name)
        let source = place.appending(path: "from.bin"), bytes = Data((0..<3_000_000).map { UInt8(truncatingIfNeeded: $0 &* 31) })
        try bytes.write(to: source)
        try await model.transfer(try await client.copy(from: ("", base + "/from.bin"), to: (name, base + "/a & b/copy 1.bin"), isFolder: false))
        check("a file arrives whole", (try? Data(contentsOf: URL(filePath: base + "/a & b/copy 1.bin"))) == bytes)
        try Data("grüße\n".utf8).write(to: place.appending(path: "a & b/note.txt"))
        let note = try await client.preview(base + "/a & b/note.txt", server: name)
        check("a text file can be read", note.content == "grüße\n" && !note.binary, "\(note)")
        let read = try await client.text(of: base + "/a & b/note.txt", server: name)
        try await client.write(read.content + "zwei\n", to: base + "/a & b/note.txt", server: name, read: read.sha256)
        check("a text file can be changed", (try? String(contentsOf: place.appending(path: "a & b/note.txt"), encoding: .utf8)) == "grüße\nzwei\n")
        do { try await client.write("lost", to: base + "/a & b/note.txt", server: name, read: read.sha256); check("what somebody else changed is not overwritten", false) } catch let error as FleetError { check("what somebody else changed is not overwritten", error.code == "conflict", "\(error)") }
        try await client.compress(["note.txt"], in: base + "/a & b", archive: "note.tar.gz", server: name)
        try FileManager.default.removeItem(at: place.appending(path: "a & b/note.txt"))
        try await client.unpack(base + "/a & b/note.tar.gz", server: name)
        check("an archive is unpacked where it is", (try? String(contentsOf: place.appending(path: "a & b/note.txt"), encoding: .utf8)) == "grüße\nzwei\n")
        try await model.transfer(try await client.copy(from: (name, base + "/a & b/note.txt"), to: ("", base + "/moved.txt"), isFolder: false, moving: true))
        check("a file moves", FileManager.default.fileExists(atPath: base + "/moved.txt") && !FileManager.default.fileExists(atPath: base + "/a & b/note.txt"))
        try FileManager.default.removeItem(at: place.appending(path: "a & b/note.tar.gz"))
        try await client.makeFile("new.txt", in: base + "/a & b", server: name)
        try await client.duplicate(base + "/a & b/new.txt", server: name)
        try await client.makeFolder("sub", in: base + "/a & b", server: name)
        try await client.move(base + "/a & b/new.txt", to: base + "/a & b/sub/new.txt", server: name)
        try await client.setMode(0o600, of: base + "/a & b/sub/new.txt", server: name)
        let inside = try await client.folder(name, base + "/a & b/sub").entries.map { FileEntry($0) }
        check("a file is made, moved, and only its owner may read it", inside.map(\.name) == ["new.txt"] && inside.first?.mode == 0o600, "\(inside)")
        check("a copy beside it has a name of its own", try await client.folder(name, base + "/a & b").entries.count { $0.name.hasPrefix("new") } == 1)
        // The way one does it in the window: copied here, pasted there, and again.
        model.files.go(name, base + "/a & b/sub"); model.show(.files)
        if let there = model.files.active {
            await there.start(client)
            await until("a folder of a server is open", "\(there.path) \(there.problem ?? "")") { there.path.hasSuffix(base + "/a & b/sub") } // /var is a link to /private/var
            there.selection = ["new.txt"]
            _ = model.copyFiles(there)
            model.files.go("", base)
            if let here = model.files.active {
                await here.start(client)
                model.pasteFiles(into: here)
                await until("a file is pasted on this Mac", "\(here.entries.map(\.name)) \(model.notice?.text ?? "")") { here.entries.contains { $0.name == "new.txt" } }
                #if arch(arm64)
                model.pasteFiles(into: here)
                await until("a taken name leads to a question", "\(String(describing: model.files.clash))") { model.files.clash != nil }
                if let errand = model.files.clash { model.files.clash = nil; model.carry(errand, .both) }
                #else // see Snapshots: no question of the system on the Intel build machines
                if let held = model.files.clipboard { model.carry(Errand(things: held.things, browser: here, folder: here.path, moving: false, taken: Set(here.entries.map(\.name))), .both) }
                #endif
                await until("both are kept", "\(here.entries.map(\.name))") { here.entries.contains { $0.name == "new 2.txt" } }
                await Snapshots.shoot(window, "\(folder)/live-23-files.png")
            }
        }
        for left in ["new.txt", "new 2.txt"] { try? FileManager.default.removeItem(at: place.appending(path: left)) }
        try await client.delete(base + "/a & b/sub", isFolder: true, server: name)
        for left in try await client.folder(name, base + "/a & b").entries where left.name.hasPrefix("new") { try await client.delete(left.path, isFolder: false, server: name) }
        try await client.rename(base + "/a & b/copy 1.bin", to: "copy 2.bin", server: name)
        check("the folder lists it", try await client.folder(name, base + "/a & b").entries.map(\.name) == ["copy 2.bin"])
        try await client.delete(base + "/a & b", isFolder: true, server: name)
        check("a deleted folder is gone", !FileManager.default.fileExists(atPath: base + "/a & b"))
        do { try await client.delete(base + "/nothing", isFolder: false, server: name); check("a mistake is reported", false) } catch let error as FleetError { check("a mistake is reported", !error.message.isEmpty && error.code != "internal", "\(error)") }

        try await groups(model, window)
        try await configuration(model, client, name)

        model.show(.activity)
        await until("what happened is in the history", "\(model.history.events.map(\.title))") { model.history.events.contains { $0.kind == .exec } }
        await Snapshots.shoot(window, "\(folder)/live-6-activity.png")

        try await playbooks(model, window, client)
        if model.hello?.features.contains("playbooks") == true { try await books(model, window, client) }

        // One agent dies.
        model.show(.home)
        if let text = ProcessInfo.processInfo.environment["FLEET_LIVE_PIDS"].flatMap({ try? String(contentsOfFile: $0, encoding: .utf8) }), let last = text.split(separator: "\n").last, let pid = Int32(last) {
            kill(pid, SIGKILL)
            await until("a dead server is noticed", seconds: 60, "\(model.servers.map { "\($0.name) \($0.health)" })") { model.servers.contains { $0.health == .offline } }
            // The build machine is busy, so there can be alerts about that, too.
            await until("and it comes first", "\(model.headline) \(model.insights)") { model.visibleInsights.first?.kind == .offline }
            await Snapshots.shoot(window, "\(folder)/live-7-offline.png")
        } else { check("the agents' process ids are known", false) }
    }

    /// What can be set about one server. Afterwards it is as it was.
    private static func configuration(_ model: AppModel, _ client: FleetClient, _ name: String) async throws {
        guard model.features.has("connection") else { return check("a server can be configured", false, "\(model.hello?.features ?? [])") }
        let before = try await client.connection(name)
        check("one sees how a server is reached", !before.address.isEmpty && before.problem == nil && !before.identity.isEmpty, "\(before)")
        var now = before
        now.transfer = .init(folder: "/tmp", streams: 3)
        guard let change = now.change(from: before) else { return check("a change is sent", false) }
        let saved = try await client.save(change, confirmed: false)
        check("only what was changed is saved", saved == now, "\(saved)")
        if let back = before.change(from: saved) { check("and can be changed back", try await client.save(back, confirmed: false) == before) }
        now = before
        now.port = 9 // where nobody answers
        if let away = now.change(from: before) {
            do { _ = try await client.save(away, confirmed: false); check("where nobody answers it asks first", false) } catch let error as FleetError { check("where nobody answers it asks first", error.code == "confirm-required", "\(error)") }
        }
        // The other servers are at the same address, each with an agent of its own.
        for other in model.servers where other.name != name {
            let place = try await client.connection(other.name)
            guard !place.callsHome, (place.address, place.port) != (before.address, before.port), place.identity != before.identity else { continue }
            now = before
            (now.address, now.port) = (place.address, place.port)
            guard let wrong = now.change(from: before) else { continue }
            do { _ = try await client.save(wrong, confirmed: true); check("another server is never taken for it", false) } catch let error as FleetError { check("another server is never taken for it", error.code == "another-server", "\(error)") }
            break
        }
        check("the server is where it was", try await client.connection(name) == before)
    }

    /// Puts two servers into a group of their own, renames it, and lets it go again.
    private static func groups(_ model: AppModel, _ window: NSWindow) async throws {
        let names = model.servers.map(\.name).sorted().prefix(2).map(\.self), before = model.servers.map { ($0.name, $0.group, $0.tags) }
        guard names.count == 2 else { return }
        model.retag(GroupTag(value: "Live group").changes(in: model.servers, was: nil, members: Set(names)), "Made") { model.show(.group("Live group")) }
        await until("two servers make a group", "\(model.grouped.map(\.name))") { model.grouped.first { $0.name == "Live group" }?.servers.map(\.name).sorted() == names }
        await Snapshots.shoot(window, "\(folder)/live-21-group.png")
        check("their other tags stay", before.allSatisfy { was in was.2.allSatisfy { model.server(was.0)?.tags[$0.key] == $0.value } })
        model.retag(GroupTag(value: "Other group").changes(in: model.servers, was: "Live group", members: [names[0]]), "Renamed")
        await until("it gets another name, and one server leaves it", "\(model.servers.map { "\($0.name) \($0.tags)" })") {
            model.grouped.first { $0.name == "Other group" }?.servers.map(\.name) == [names[0]] && !model.groups.contains("Live group") && model.server(names[1])?.group == before.first { $0.0 == names[1] }?.1
        }
        model.retag(GroupTag(value: "Other group").changes(in: model.servers, was: "Other group", members: []), "Gone")
        await until("without the group all is as it was", "\(model.servers.map { "\($0.name) \($0.tags)" })") { before.allSatisfy { was in model.server(was.0)?.tags == was.2 && model.server(was.0)?.group == was.1 } }
        for place in Destination.all where model.offers(place) { model.visit(place); check("the side bar leads to \(place.title)", model.place == place, "\(model.spot)") }
        model.show(.health)
        await until("the health of all servers is on one page", "\(String(describing: model.features.health))") { (model.features.health?.servers.count ?? 0) >= before.count }
        await Snapshots.shoot(window, "\(folder)/live-22-health.png")
    }

    /// Installs Ansible into fleet's own folder and runs a real playbook, first as
    /// a trial.
    private static func playbooks(_ model: AppModel, _ window: NSWindow, _ client: FleetClient) async throws {
        let books = model.playbooks
        model.remembered = .ansible
        model.show(.automation)
        check("this fleet can run playbooks", model.hello?.features.contains("ansible") == true, "\(model.hello?.features ?? [])")
        await until("the app knows whether Ansible is there", "\(String(describing: books.status))") { books.status != nil }
        await Snapshots.shoot(window, "\(folder)/live-8-ansible.png")
        // The machine may have one of its own; the app installs only when there is none.
        if books.status?.ready != true { books.install(in: model) }
        await until("Ansible is ready", seconds: 150, "\(books.status?.install.log.suffix(6) ?? []) \(books.status?.install.error ?? "") \(books.status?.checks ?? [])") { books.status?.ready == true }

        let place = URL(filePath: NSString(string: folder).deletingLastPathComponent).appending(path: "live-playbooks")
        try FileManager.default.createDirectory(at: place, withIntermediateDirectories: true)
        let file = FileManager.default.temporaryDirectory.appending(path: "fleet-live-\(UUID().uuidString.prefix(8))").path(percentEncoded: false)
        try Data("""
        - name: Try it out
          hosts: env_prod
          gather_facts: false
          tasks:
            - name: Write a file
              ansible.builtin.copy: { content: "hello from {{ inventory_hostname }}\\n", dest: "\(file)-{{ inventory_hostname }}" }
            - name: Read it
              ansible.builtin.command: cat "\(file)-{{ inventory_hostname }}"
              changed_when: false
              check_mode: false
              ignore_errors: "{{ ansible_check_mode }}"
            - name: Only on the database
              ansible.builtin.command: test db = "{{ fleet_tags.role }}"
              changed_when: false
        """.utf8).write(to: place.appending(path: "site.yml"))
        books.add(place, in: model)
        await until("the folder's playbook is in the library", "\(books.library.folders) \(model.notice?.text ?? "")") { books.playbook?.name == "site.yml" }
        books.targets = Set(model.servers.filter { $0.group == "Production" }.map(\.name))
        let names = books.targets.sorted()
        books.start(trial: true, in: model)
        await until("a trial run ends", seconds: 180, "\(String(describing: books.run?.state)) \(books.run?.error ?? "") \(model.notice?.text ?? "")") { books.run?.isOver == true && books.run?.check == true }
        check("a trial changes nothing", names.allSatisfy { !FileManager.default.fileExists(atPath: "\(file)-\($0)") })
        books.start(trial: false, in: model)
        await until("a run ends", seconds: 180, "\(String(describing: books.run?.state)) \(books.run?.error ?? "") \(model.notice?.text ?? "")") { books.run?.isOver == true && books.run?.check == false }
        check("it did its work on both servers", names.allSatisfy { (try? String(contentsOfFile: "\(file)-\($0)", encoding: .utf8)) == "hello from \($0)\n" }, "\(books.run?.output ?? [])")
        let marks = Dictionary(uniqueKeysWithValues: (books.run?.tasks ?? []).map { task in (task.name, (task.results ?? []).sorted { $0.server < $1.server }.map(\.status)) })
        check("the table shows what happened where", marks == ["Write a file": ["changed", "changed"], "Read it": ["ok", "ok"], "Only on the database": ["ok", "failed"]], "\(marks)")
        await Snapshots.shoot(window, "\(folder)/live-9-playbook.png")
        try await approvals(model, window, client, names, books.chosen ?? "")
        for name in names { try? FileManager.default.removeItem(atPath: "\(file)-\(name)") }
    }

    /// Makes one of Fleet's own playbooks in the editor, runs it on one server
    /// first, answers its question, and takes it back when a step fails.
    private static func books(_ model: AppModel, _ window: NSWindow, _ client: FleetClient) async throws {
        let books = model.books, names = model.servers.filter { $0.group == "Production" }.map(\.name).sorted()
        model.remembered = .fleet
        model.playbooks.close()
        model.show(.automation)
        check("steps can be picked", ["package", "file", "service", "ask", "command"].allSatisfy { books.kind($0) != nil } && !books.starters.isEmpty, "\(books.catalog.steps.map(\.kind))")
        books.create("Greet everybody", from: "", in: model)
        await until("a new playbook opens in the editor", "\(String(describing: books.book)) \(model.notice?.text ?? "")") { books.draft != nil }
        await Snapshots.shoot(window, "\(folder)/live-10-editor.png")

        let file = FileManager.default.temporaryDirectory.resolvingSymlinksInPath().appending(path: "fleet-book-\(UUID().uuidString.prefix(8))").path(percentEncoded: false)
        if let kind = books.kind("file"), let ask = books.kind("ask") {
            books.add(kind)
            books.draft?.steps[0].name = "Leave a note"
            books.draft?.steps[0].fields = ["to": .text("\(file)-{{server}}"), "text": .text("hello {{who}}\n"), "values": .flag(true)]
            books.add(ask)
            books.draft?.steps[1].name = "Look at it"
            books.draft?.steps[1].fields = ["question": .text("Is it fine?")]
        }
        books.draft?.inputs = [Playbook.Input(name: "PATH", label: "Who")]
        books.save(in: model)
        await until("a mistake is shown at its field", "\(String(describing: books.mistake)) \(model.notice?.text ?? "")") { books.mistake?.field?.hasPrefix("inputs.0") == true }
        books.draft?.inputs = [Playbook.Input(name: "who", label: "Who")]
        books.draft?.rollout = { var rollout = Playbook.Rollout(); rollout.first = 1; rollout.atOnce = .text("100%"); return rollout }()
        books.save(in: model)
        await until("it is saved", "\(String(describing: books.mistake)) \(model.notice?.text ?? "")") { books.draft == nil && books.book?.steps.count == 2 }

        books.targets = Set(names)
        check("it does not run before it knows who", !books.ready)
        books.inputs["who"] = "world"
        check("then it can", books.ready, "\(books.book?.error ?? "")")
        books.start(trial: true, in: model)
        await until("a trial ends without a question", seconds: 60, "\(String(describing: books.run?.state)) \(books.run?.error ?? "") \(model.notice?.text ?? "")") { books.run?.isOver == true && books.run?.check == true }
        check("and changes nothing", names.allSatisfy { !FileManager.default.fileExists(atPath: "\(file)-\($0)") })
        books.start(trial: false, in: model)
        await until("after the first server it asks", seconds: 60, "\(String(describing: books.run?.state)) \(books.run?.error ?? "") \(model.notice?.text ?? "")") { books.run?.state == "asking" }
        let done = names.filter { FileManager.default.fileExists(atPath: "\(file)-\($0)") }
        check("and only that one is done", done.count == 1 && books.run?.question?.servers == done, "\(done) \(String(describing: books.run?.question))")
        await until("the overview knows of it", "\(books.asking.map(\.id))") { books.asking.first?.id == books.run?.id }
        await Snapshots.shoot(window, "\(folder)/live-10b-asking.png")
        if let run = books.run { books.answer(run, true, in: model) }
        // The second group asks as well.
        for _ in 0..<60 where books.run?.isOver == false {
            if let run = books.run, run.state == "asking", run.question?.servers != done { books.answer(run, true, in: model) }
            try await Task.sleep(for: .milliseconds(500))
        }
        check("after the yes all are done", books.run?.state == "succeeded" && names.allSatisfy { (try? String(contentsOfFile: "\(file)-\($0)", encoding: .utf8)) == "hello world\n" }, "\(books.run?.state ?? "") \(books.run?.error ?? "")")
        await Snapshots.shoot(window, "\(folder)/live-10c-done.png")

        // Now with a step that fails: what the run did is taken back.
        books.edit()
        if let command = books.kind("command") {
            books.draft?.steps[0].fields["text"] = .text("bye {{who}}\n")
            books.draft?.steps.remove(at: 1)
            books.add(command)
            books.draft?.steps[1].name = "Fail"
            books.draft?.steps[1].fields = ["apply": .text("exit 3")]
            books.draft?.onFail = "rollback"
        }
        books.save(in: model)
        await until("the change is saved", "\(String(describing: books.mistake)) \(model.notice?.text ?? "")") { books.draft == nil && books.book?.steps.last?.name == "Fail" }
        books.targets = [names[0]]
        books.start(trial: false, in: model)
        let before = books.run?.id
        await until("it fails", seconds: 60, "\(String(describing: books.run?.state)) \(model.notice?.text ?? "")") { books.run?.id != before && books.run?.state == "failed" }
        check("and the note is as it was", (try? String(contentsOfFile: "\(file)-\(names[0])", encoding: .utf8)) == "hello world\n", "\(books.run?.tasks.first?.results ?? [])")
        await Snapshots.shoot(window, "\(folder)/live-10d-undone.png")
        for name in names { try? FileManager.default.removeItem(atPath: "\(file)-\(name)") }
        books.remove(in: model)
        await until("a playbook can be deleted", "\(books.library.playbooks.map(\.title))") { books.book == nil && !books.library.playbooks.contains { $0.title == "Greet everybody" } }
    }

    /// Requests that wait for a yes, decided about on their page.
    private static func approvals(_ model: AppModel, _ window: NSWindow, _ client: FleetClient, _ names: [String], _ playbook: String) async throws {
        var request = Ansible.Request(playbook: playbook, servers: names)
        request.check = true
        request.requireApproval = true
        let run = try await client.start(request).id
        func mine() -> API.Approval? { model.approvals.first { $0.ansible?.runId == run } }
        model.show(.approvals)
        await until("a playbook that needs a yes is on the page", "\(model.approvals.map(\.command))") { mine()?.status == "pending" }
        let conditions = mine()?.conditions ?? []
        check("it says where it runs, and that it is a trial", conditions.contains(.init("Servers", names.joined(separator: ", "))) && conditions.contains { $0.label == "Trial run" }, "\(conditions)")
        await Snapshots.shoot(window, "\(folder)/live-9b-approval.png")
        guard let approval = mine() else { return }
        model.decide(approval, true)
        await until("after the yes it is no longer waiting", "\(mine()?.status ?? "") \(model.notice?.text ?? "")") { mine()?.status != "pending" }
        var after = try await client.playbookRun(run)
        for _ in 0..<180 where !after.isOver {
            try await Task.sleep(for: .seconds(1))
            after = try await client.playbookRun(run)
        }
        check("and it runs", after.isOver && !after.tasks.isEmpty, "\(after.state) \(after.error ?? "")")
    }

    /// Asks the servers for things as the buttons do. Nothing here changes them.
    private static func jobs(_ model: AppModel, _ window: NSWindow, _ name: String) async throws {
        let jobs = model.jobs, all = model.servers.map(\.name)
        check("this fleet can do jobs", model.hello?.features.contains("tasks") == true && jobs.offers.count >= 8, "\(jobs.offers.map(\.id))")
        guard !jobs.offers.isEmpty else { return }
        model.show(.compare)
        jobs.ask("compare", on: all, with: ["what": "system"], in: model)
        await until("servers can be compared", "\(String(describing: jobs.last("compare")))") { jobs.last("compare")?.isOver == true }
        let answers = Job.answers(jobs.last("compare")?.results ?? [])
        check("the same system is one answer", answers.count == 1 && answers.first?.servers.count == all.count, "\(answers)")
        jobs.listOpen = false
        await Snapshots.shoot(window, "\(folder)/live-4-compare.png")

        let place = FileManager.default.temporaryDirectory.appending(path: "fleet size \(UUID().uuidString.prefix(6))")
        try FileManager.default.createDirectory(at: place.appending(path: "big"), withIntermediateDirectories: true)
        try Data(count: 3 << 20).write(to: place.appending(path: "big/file.bin"))
        try Data(count: 1 << 20).write(to: place.appending(path: "small.bin"))
        jobs.ask("disk-space", on: [name], with: ["path": place.resolvingSymlinksInPath().path(percentEncoded: false)], in: model)
        await until("folders are measured", "\(String(describing: jobs.last("disk-space")))") { jobs.last("disk-space")?.isOver == true }
        let items = jobs.last("disk-space")?.results?.first?.value?.items ?? []
        check("the largest comes first", items.first?.path.hasSuffix("/big") == true && items.first?.folder == true && (items.first?.bytes ?? 0) >= 3 << 20, "\(items)")

        jobs.ask("restart", on: [name], in: model)
        check("a restart asks first", jobs.question?.offer.id == "restart" && jobs.last("restart") == nil)
        await Snapshots.shoot(window, "\(folder)/live-4b-question.png")
        jobs.question = nil
        jobs.listOpen = false
    }

    /// The window with the terminal on a server.
    private static func its(_ server: String) -> NSWindow? { NSApp.windows.first { $0.isVisible && $0.title == server && terminal(in: $0.contentView) != nil } }
    private static func terminal(in view: NSView?) -> TerminalView? {
        guard let view else { return nil }
        return view as? TerminalView ?? view.subviews.lazy.compactMap { terminal(in: $0) }.first
    }
    private static func terminal(_ server: String) -> TerminalView? { its(server).flatMap { terminal(in: $0.contentView) } }
    private static func screen(_ server: String) -> String {
        terminal(server).map { String(decoding: $0.getTerminal().getBufferAsData(), as: UTF8.self).split(separator: "\n").filter { !$0.allSatisfy(\.isWhitespace) }.joined(separator: "\n") } ?? "no terminal"
    }
    private static func atPrompt(_ server: String) -> Bool { ["$", "%", "#"].contains { screen(server).contains($0) } }
}
