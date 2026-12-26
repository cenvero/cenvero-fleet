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
        check("connected again after the restart", model.online && model.setup == .ready)
        await Snapshots.shoot(window, "\(folder)/live-3-fleet.png")
        guard let client = model.client, let name = model.servers.first?.name else { return }

        model.show(.run)
        model.runner.targets = Set(model.servers.map(\.name))
        model.runner.command = "echo same; test \"$PPID\" -gt 1"
        model.runner.run(in: model)
        await until("a command on all servers ends", "\(model.runner.phase) \(model.notice?.text ?? "")") { model.runner.phase == .done }
        check("equal answers are one group", model.runner.groups.count == 1 && model.runner.groups.first?.servers.count == 3 && model.runner.groups.first?.output == "same", "\(model.runner.groups)")
        model.runner.command = "echo \"$$\" | tr -d '0-9'; echo \"$RANDOM$RANDOM\""
        model.runner.run(in: model)
        await until("a second command starts afresh", "\(model.runner.ran)") { model.runner.ran == model.runner.command && model.runner.phase == .done }
        check("different answers are kept apart", model.runner.groups.count == 3 && Set(model.runner.groups.flatMap(\.servers)).count == 3, "\(model.runner.groups)")
        await Snapshots.shoot(window, "\(folder)/live-4-run.png")

        model.open(name)
        await until("the terminal shows a prompt", screen(window)) { screen(window).contains("$") || screen(window).contains("%") || screen(window).contains("#") }
        terminal(window)?.send(txt: "echo \"answer-$((40+2))-$(stty size | tr ' ' x)\"\n")
        await until("typing in the terminal works", screen(window)) { screen(window).contains("answer-42-") }
        if let size = terminal(window)?.getTerminal().getDims() { await until("the shell knows the size of the terminal", "\(size) in \(screen(window))") { screen(window).contains("answer-42-\(size.rows)x\(size.cols)") } }
        await Snapshots.shoot(window, "\(folder)/live-5-server.png")
        // As the search does it: from one server straight to another.
        if let other = model.servers.map(\.name).first(where: { $0 != name }) {
            model.open(other)
            await until("the next server has a page of its own", screen(window)) { !screen(window).contains("answer-42") && (screen(window).contains("$") || screen(window).contains("%") || screen(window).contains("#")) }
        }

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
        try FileManager.default.removeItem(at: place.appending(path: "a & b/note.txt"))
        try await client.rename(base + "/a & b/copy 1.bin", to: "copy 2.bin", server: name)
        check("the folder lists it", try await client.folder(name, base + "/a & b").entries.map(\.name) == ["copy 2.bin"])
        try await client.delete(base + "/a & b", isFolder: true, server: name)
        check("a deleted folder is gone", !FileManager.default.fileExists(atPath: base + "/a & b"))
        do { try await client.delete(base + "/nothing", isFolder: false, server: name); check("a mistake is reported", false) } catch let error as FleetError { check("a mistake is reported", !error.message.isEmpty && error.code != "internal", "\(error)") }

        model.show(.activity)
        await until("what happened is in the history", "\(model.history.events.map(\.title))") { model.history.events.contains { $0.kind == .exec } }
        await Snapshots.shoot(window, "\(folder)/live-6-activity.png")

        try await playbooks(model, window, client)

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

    /// Installs Ansible into fleet's own folder and runs a real playbook, first as
    /// a trial.
    private static func playbooks(_ model: AppModel, _ window: NSWindow, _ client: FleetClient) async throws {
        let books = model.playbooks
        model.show(.playbooks)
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
        await until("a trial run ends", seconds: 60, "\(String(describing: books.run?.state)) \(books.run?.error ?? "") \(model.notice?.text ?? "")") { books.run?.isOver == true && books.run?.check == true }
        check("a trial changes nothing", names.allSatisfy { !FileManager.default.fileExists(atPath: "\(file)-\($0)") })
        books.start(trial: false, in: model)
        await until("a run ends", seconds: 60, "\(String(describing: books.run?.state)) \(books.run?.error ?? "") \(model.notice?.text ?? "")") { books.run?.isOver == true && books.run?.check == false }
        check("it did its work on both servers", names.allSatisfy { (try? String(contentsOfFile: "\(file)-\($0)", encoding: .utf8)) == "hello from \($0)\n" }, "\(books.run?.output ?? [])")
        let marks = Dictionary(uniqueKeysWithValues: (books.run?.tasks ?? []).map { task in (task.name, (task.results ?? []).sorted { $0.server < $1.server }.map(\.status)) })
        check("the table shows what happened where", marks == ["Write a file": ["changed", "changed"], "Read it": ["ok", "ok"], "Only on the database": ["ok", "failed"]], "\(marks)")
        await Snapshots.shoot(window, "\(folder)/live-9-playbook.png")
        for name in names { try? FileManager.default.removeItem(atPath: "\(file)-\(name)") }
    }

    private static func terminal(_ window: NSWindow) -> TerminalView? {
        func find(_ view: NSView?) -> TerminalView? {
            guard let view else { return nil }
            return view as? TerminalView ?? view.subviews.lazy.compactMap(find).first
        }
        return find(window.contentView)
    }
    private static func screen(_ window: NSWindow) -> String {
        terminal(window).map { String(decoding: $0.getTerminal().getBufferAsData(), as: UTF8.self).split(separator: "\n").filter { !$0.allSatisfy(\.isWhitespace) }.joined(separator: "\n") } ?? "no terminal"
    }
}
