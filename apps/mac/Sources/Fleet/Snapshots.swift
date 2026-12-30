// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import AppKit
import FleetKit
import SwiftUI

/// Pictures of every screen, for reviews on the build machine:
/// FLEET_SNAPSHOTS=folder Fleet.app/Contents/MacOS/Fleet
enum Snapshots {
    private struct Scene {
        var name: String
        var dark = true
        var settings: Int?
        /// Something shown by itself instead of the window.
        var sheet: (@MainActor () -> AnyView)?
        var prepare: @MainActor (AppModel) -> Void
    }

    private static let scenes: [Scene] = [
        Scene(name: "1-fleet") { $0.show(.home) },
        Scene(name: "1i-connect") { $0.show(.room(.connect)) },
        Scene(name: "1i-automate-light", dark: false) { $0.show(.room(.automate)) },
        Scene(name: "1i-maintain") { $0.show(.room(.maintain)) },
        Scene(name: "1i-protect") { $0.show(.room(.protect)) },
        Scene(name: "1j-everything") { $0.show(.everything) },
        Scene(name: "1b-taken") { $0.show(.home) },
        Scene(name: "1c-servers") { $0.show(.servers) },
        Scene(name: "1d-several", dark: false) { $0.marked = ["web-01", "web-02", "web-03"] },
        Scene(name: "1e-group") { $0.marked = []; $0.show(.group("Production")) },
        Scene(name: "1k-no-group") { $0.show(.group(Server.withoutGroup)) },
        Scene(name: "1f-new-group") { $0.newGroup(with: ["web-01", "web-02"]) },
        Scene(name: "1f-new-group-light", dark: false) { _ in },
        Scene(name: "1g-change-group") { $0.grouping = nil; $0.editGroup("Production") },
        Scene(name: "1h-tags") { $0.grouping = nil; $0.tagging = $0.server("web-01") },
        Scene(name: "1l-configuration") { $0.tagging = nil; $0.configuring = $0.server("web-01") },
        Scene(name: "1l-configuration-light", dark: false) { _ in },
        Scene(name: "2-server") { $0.configuring = nil; $0.tagging = nil; $0.open("db-01") },
        Scene(name: "2o-pair") { $0.open("web-01", beside: "web-02") },
        Scene(name: "2o-pair-logs") { $0.part = .logs },
        Scene(name: "2o-pair-files") { $0.part = .files },
        Scene(name: "2b-files") { $0.open("db-01"); $0.part = .files },
        Scene(name: "2c-network") { $0.part = .network },
        Scene(name: "2d-services") { $0.part = .services },
        Scene(name: "2e-health") { $0.open("db-01", .health) },
        Scene(name: "2f-changed-files") { $0.open("web-01", .changes) },
        Scene(name: "2f-changed-files-light", dark: false) { _ in },
        Scene(name: "2g-machines") { UserDefaults.standard.set("machines", forKey: "serversAs"); $0.marked = []; $0.show(.servers) },
        Scene(name: "2h-same") { UserDefaults.standard.set("load", forKey: "serversAs"); $0.files.same = true; $0.show(.files) },
        Scene(name: "2h-same-light", dark: false) { _ in },
        Scene(name: "2i-new-same") { $0.files.beginning = .init(a: Place(server: "", path: "/Users/you/site"), b: Place(server: "web-01", path: "/srv/site")) },
        Scene(name: "2j-folders") { $0.files.beginning = nil; $0.files.comparing = .init(a: Place(server: "", path: "/Users/you/site"), b: Place(server: "web-01", path: "/srv/site")) },
        Scene(name: "2k-files") { $0.files.comparing = nil; $0.files.same = false; $0.files.view = .list; $0.files.go("web-01"); $0.show(.files) },
        Scene(name: "2k-files-light", dark: false) { $0.files.left?.selection = ["app.js", "config.yaml"] },
        Scene(name: "2l-icons") { $0.files.view = .icons },
        Scene(name: "2l-icons-light", dark: false) { _ in },
        Scene(name: "2m-columns") { $0.files.view = .columns; $0.files.left?.selection = ["config.yaml"] },
        Scene(name: "2n-two") { $0.files.view = .list; $0.files.two(true, $0) },
        Scene(name: "2q-shells") { $0.show(.terminal) },
        Scene(name: "2p-terminals") { $0.terminals(on: "web-01", "web-02") },
        Scene(name: "3-activity") { $0.files.closeRight(); $0.show(.activity) },
        Scene(name: "3-activity-light", dark: false) { $0.show(.activity) },
        Scene(name: "4-updates") { $0.show(.updates) },
        Scene(name: "4e-health") { $0.show(.health) },
        Scene(name: "4f-watched") { $0.show(.watched) },
        Scene(name: "4g-backups") { $0.show(.backups) },
        Scene(name: "4h-notifications-light", dark: false) { $0.show(.notices) },
        Scene(name: "4i-helpers") { $0.show(.helpers) },
        Scene(name: "4b-compare") { $0.show(.compare) },
        Scene(name: "4c-run") { $0.show(.run) },
        Scene(name: "4d-answers") { model in
            let names = ["web-01", "web-02", "web-03"]
            model.runner.show(command: "uname -r", servers: names, groups: [
                AnswerGroup(servers: Array(names.prefix(2)), exitCode: 0, output: "6.14.0"),
                AnswerGroup(servers: [names[2]], exitCode: 0, output: "6.12.0")
            ])
        },
        Scene(name: "4d-answers-light", dark: false) { $0.show(.run) },
        Scene(name: "5-playbooks") { $0.remembered = .fleet; $0.show(.automation) },
        Scene(name: "5d-playbook") { $0.books.show(library: Demo.books, book: Demo.book, catalog: Demo.catalog, run: nil) },
        Scene(name: "5e-asking") { $0.books.show(library: Demo.books, book: Demo.book, catalog: Demo.catalog, run: Demo.asking) },
        Scene(name: "5f-editor") { $0.books.show(library: Demo.books, book: Demo.book, catalog: Demo.catalog, run: nil); $0.books.edit(); $0.books.openStep = $0.books.draft?.steps[1].id },
        Scene(name: "5f-editor-light", dark: false) { $0.show(.automation) },
        Scene(name: "5k-playbook-settings") { ($0.books.openStep, $0.books.settings) = (nil, true) },
        Scene(name: "5l-first-step-light", dark: false) { $0.books.draft?.steps = []; $0.books.settings = false },
        Scene(name: "5b-ansible") { $0.books.close(); $0.remembered = .ansible; $0.playbooks.close() },
        Scene(name: "5c-ansible-run") { $0.playbooks.show(library: Demo.library, run: Demo.run) },
        Scene(name: "5c-ansible-run-light", dark: false) { $0.show(.automation) },
        Scene(name: "5g-schedules") { $0.automation = .schedules },
        Scene(name: "5g-schedules-light", dark: false) { $0.automation = .schedules },
        Scene(name: "5h-background-jobs") { $0.automation = .jobs },
        Scene(name: "5i-scripts") { $0.automation = .scripts },
        Scene(name: "5j-templates") { $0.automation = .templates },
        Scene(name: "6-search") { $0.show(.home); $0.openPalette(); $0.query = "db" },
        Scene(name: "7-fleet-light", dark: false) { $0.jobs.listOpen = false; $0.paletteOpen = false; $0.show(.home) },
        Scene(name: "8-updates-light", dark: false) { $0.show(.updates) },
        Scene(name: "8b-marked", dark: false) { $0.show(.servers); $0.marked = ["web-01", "web-02", "web-03"] },
        Scene(name: "8c-question", dark: false) { $0.jobs.ask("service", on: ["web-01", "web-02", "web-03"], with: ["action": "restart"], in: $0) },
        Scene(name: "8d-jobs") { $0.jobs.question = nil; $0.marked = []; $0.jobs.listOpen = true },
        Scene(name: "9-server-light", dark: false) { $0.jobs.listOpen = false; $0.open("db-01") },
        Scene(name: "12-approvals") { $0.show(.approvals) },
        Scene(name: "12-approvals-light", dark: false) { $0.show(.approvals) },
        Scene(name: "12c-approval-of-a-playbook") { $0.approvals = $0.approvals.filter { $0.ansible != nil }; $0.show(.approvals) },
        Scene(name: "15-tunnels") { $0.show(.tunnels) },
        Scene(name: "15-tunnels-light", dark: false) { $0.show(.tunnels) },
        Scene(name: "15b-new-tunnel") { $0.tunnelTo = "db-01" },
        Scene(name: "15b-new-tunnel-light", dark: false) { _ in },
        Scene(name: "16-access") { $0.show(.security); $0.security = .access },
        Scene(name: "16-access-light", dark: false) { $0.security = .access },
        Scene(name: "16b-new-access") { $0.newAccess = true },
        Scene(name: "16b-new-access-light", dark: false) { $0.newAccess = true },
        Scene(name: "16c-secrets") { $0.newAccess = false; $0.security = .secrets },
        Scene(name: "16d-rules") { $0.security = .rules },
        Scene(name: "16e-keys") { $0.security = .keys },
        Scene(name: "16f-audit-log") { $0.security = .log },
        Scene(name: "16f-audit-log-light", dark: false) { $0.security = .log },
        Scene(name: "17-new-guard") { $0.show(.terminal); $0.guardedServer = "web-02" },
        Scene(name: "17-new-guard-light", dark: false) { $0.guardedServer = "web-02" },
        Scene(name: "17b-guard") { $0.guardedServer = nil; $0.features.show(DemoFeatures()); $0.open("web-02", .network) },
        Scene(name: "18-general", settings: 0) { $0.features.show(DemoFeatures(), withGuards: false) },
        Scene(name: "18b-notifications", settings: 1) { _ in },
        Scene(name: "18c-backup", settings: 2) { _ in },
        Scene(name: "18c-backup-light", dark: false, settings: 2) { _ in },
        Scene(name: "18f-warnings", settings: 5) { _ in },
        Scene(name: "18g-helpers", settings: 6) { _ in },
        Scene(name: "18h-fleet-light", dark: false, settings: 4) { _ in },
        Scene(name: "18d-updates", settings: 3) { _ in },
        Scene(name: "18e-fleet", settings: 4) { _ in },
        Scene(name: "10-welcome") { $0.setup = .missing },
        Scene(name: "10-welcome-light", dark: false) { $0.setup = .missing },
        Scene(name: "11-installing") { $0.setup = .installing(step: 1) },
        Scene(name: "13-after-welcome") { $0.setup = .ready; $0.show(.activity) },
        Scene(name: "14-add-server") { $0.show(.home); $0.addingServer = true },
        Scene(name: "14-add-server-light", dark: false) { $0.addingServer = true },
        Scene(name: "14b-new-group", sheet: { AnyView(AddServer(joining: Joining(pick: .new, name: "Shop"), more: true)) }) { $0.addingServer = false },
        Scene(name: "14b-new-group-light", dark: false, sheet: { AnyView(AddServer(joining: Joining(pick: .new, name: "Staging"), more: true)) }) { $0.addingServer = false }
    ]

    static func takeIfAsked(_ model: AppModel) async {
        guard let folder = ProcessInfo.processInfo.environment["FLEET_SNAPSHOTS"] else { return }
        // Started from a script: without this the window never becomes active, and
        // everything is drawn in its inactive look.
        NSApp.setActivationPolicy(quiet ? .accessory : .regular)
        allowTallWindows()
        #if PICTURES
        if quiet { Pretend.front() }
        #endif
        try? await Task.sleep(for: .seconds(2))
        if !quiet { NSApp.activate(ignoringOtherApps: true) }
        guard let window = NSApp.windows.first(where: { $0.canBecomeMain }) else { return print("no window") }
        place(window)
        #if arch(arm64) // the Intel build machines never answer when they are asked for the icon
        saveIcon("\(folder)/0-icon.png")
        #endif
        model.features.show(DemoFeatures(), withGuards: false)
        if !quiet || ProcessInfo.processInfo.environment["FLEET_TRY"] != nil { tryColours(); await trySelection(model, window); await tryNewServer(model); await tryWindow(model, window); await tryFloating(model, folder); await tryFiles(model, window) }
        let wanted = ProcessInfo.processInfo.environment["FLEET_SCENES"]?.split(separator: ",").map(String.init)
        for scene in scenes {
            if quiet, let wanted, !wanted.contains(scene.name) { scene.prepare(model); continue }
            let name: NSAppearance.Name = scene.dark ? .darkAqua : .aqua
            if NSApp.appearance?.name != name { NSApp.appearance = NSAppearance(named: name); try? await Task.sleep(for: .seconds(2)) }
            scene.prepare(model)
            if let tab = scene.settings {
                let settings = NSWindow(contentViewController: NSHostingController(rootView: SettingsView(tab: tab).environment(model)))
                settings.title = "Settings"
                settings.center()
                settings.makeKeyAndOrderFront(nil)
                await shoot(settings, "\(folder)/\(scene.name).png")
                settings.orderOut(nil)
                continue
            }
            if let sheet = scene.sheet {
                let alone = NSWindow(contentViewController: NSHostingController(rootView: sheet().environment(model)))
                alone.makeKeyAndOrderFront(nil)
                await shoot(alone, "\(folder)/\(scene.name).png")
                alone.orderOut(nil)
                continue
            }
            window.makeKeyAndOrderFront(nil)
            try? await Task.sleep(for: .milliseconds(700))
            if quiet { giveKeys(window) }
            await shoot(window, "\(folder)/\(scene.name).png")
        }
        for dark in [true, false] {
            let name = "20-menu-bar" + (dark ? "" : "-light")
            if quiet, let wanted, !wanted.contains(name) { continue }
            NSApp.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
            let small = NSWindow(contentViewController: NSHostingController(rootView: MenuBarView().environment(model)))
            small.styleMask = [.titled, .fullSizeContentView]
            (small.titlebarAppearsTransparent, small.titleVisibility) = (true, .hidden)
            if quiet { small.setFrameOrigin(NSPoint(x: -3000, y: 300)) } else { small.center() }
            small.orderFront(nil)
            await shoot(small, "\(folder)/\(name).png")
            small.orderOut(nil)
            guard let bar = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: 68, pixelsHigh: 60, bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0) else { continue }
            NSGraphicsContext.saveGraphicsState()
            NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: bar)
            FleetMark.menuBar.draw(in: NSRect(x: 4, y: 0, width: 60, height: 60))
            NSGraphicsContext.restoreGraphicsState()
            try? bar.representation(using: .png, properties: [:])?.write(to: URL(filePath: "\(folder)/20b-menu-bar-mark.png"))
        }
        if !quiet { await many(model, window, folder) }
        if !quiet || ProcessInfo.processInfo.environment["FLEET_TRY"] != nil {
            // Quitting with a shell open and a controller that does not answer.
            model.addingServer = false
            try? await Task.sleep(for: .milliseconds(700))
            OpenShells.shared.add("nobody", FleetClient(socket: "/nowhere/fleet.sock"))
            atexit { Snapshots.report("window: the app quits, also when nobody answers", true); if Snapshots.failures > 0 { _exit(1) } }
            NSApp.terminate(nil)
            try? await Task.sleep(for: .seconds(6))
            report("window: the app quits", false)
            _exit(1)
        }
        exit(0) // terminate would ask an open sheet first
    }

    /// The file manager with the made-up files: what one does with keys and clipboard.
    /// The list in which something is picked gets the keys, as after a click: that is how people see it.
    @discardableResult
    private static func giveKeys(_ window: NSWindow, sideBar: Bool = false) -> NSTableView? {
        func lists(_ view: NSView) -> [NSTableView] { [view as? NSTableView].compactMap(\.self) + view.subviews.flatMap(lists) }
        let all = (window.contentView.map(lists) ?? []).filter { !$0.selectedRowIndexes.isEmpty && !$0.isHiddenOrHasHiddenAncestor }
        let left = all.min { $0.convert($0.bounds, to: nil).minX < $1.convert($1.bounds, to: nil).minX }
        let list = sideBar ? left : all.last { $0 !== left } ?? left
        if let list { window.makeFirstResponder(list) }
        return list
    }

    /// How well one colour can be read on another; 4.5 is what a text needs.
    private static func contrast(_ a: NSColor, _ b: NSColor) -> Double {
        func light(_ colour: NSColor) -> Double {
            let c = colour.usingColorSpace(.sRGB) ?? colour
            func one(_ v: CGFloat) -> Double { v <= 0.03928 ? v / 12.92 : pow((v + 0.055) / 1.055, 2.4) }
            return 0.2126 * one(c.redComponent) + 0.7152 * one(c.greenComponent) + 0.0722 * one(c.blueComponent)
        }
        let (x, y) = (light(a), light(b))
        return (max(x, y) + 0.05) / (min(x, y) + 0.05)
    }

    /// Every colour of a text on every ground there is, light and dark.
    private static func tryColours() {
        func over(_ veil: NSColor, _ ground: NSColor) -> NSColor {
            let (v, g) = (veil.usingColorSpace(.sRGB)!, ground.usingColorSpace(.sRGB)!), a = v.alphaComponent
            return NSColor(srgbRed: v.redComponent * a + g.redComponent * (1 - a), green: v.greenComponent * a + g.greenComponent * (1 - a), blue: v.blueComponent * a + g.blueComponent * (1 - a), alpha: 1)
        }
        var weak: [String] = []
        for name in [NSAppearance.Name.aqua, .darkAqua] {
            NSAppearance(named: name)?.performAsCurrentDrawingAppearance {
                MainActor.assumeIsolated {
                func fixed(_ colour: Color) -> NSColor { NSColor(colour).usingColorSpace(.sRGB) ?? .magenta }
                let texts = [("text", Ink.text), ("text2", Ink.text2), ("text3", Ink.text3), ("red", Ink.red), ("amber", Ink.amber)].map { ($0.0, fixed($0.1)) }
                let plain = [("ground", Ink.ground), ("raised", Ink.raised), ("side", Ink.side)].map { ($0.0, fixed($0.1)) }, row = [("a picked row", NSColor.unemphasizedSelectedContentBackgroundColor.usingColorSpace(.sRGB) ?? .magenta)]
                let grounds = plain + row + plain.flatMap { [("picked on " + $0.0, over(fixed(Ink.picked), $0.1)), ("hover on " + $0.0, over(fixed(Ink.hover), $0.1))] }
                for (ground, under) in grounds { for (text, colour) in texts where contrast(colour, under) < 4.5 { weak.append("\(text) on \(ground), \(name == .aqua ? "light" : "dark"): \((contrast(colour, under) * 10).rounded() / 10)") } }
                for (mark, colour) in [("strong", Ink.strong), ("amber", Ink.amber), ("red", Ink.red)] where contrast(fixed(Ink.onStrong), fixed(colour)) < 4.5 { weak.append("on \(mark): \((contrast(fixed(Ink.onStrong), fixed(colour)) * 10).rounded() / 10)") }
                }
            }
        }
        report("colours: every text can be read on every ground", weak.isEmpty, weak.joined(separator: "; "))
    }

    /// What is picked, in the side bar and in lists, with the keys and without, light and dark: measured in a picture.
    private static func trySelection(_ model: AppModel, _ window: NSWindow) async {
        var weak: [String] = [], seen = 0
        func look(_ what: String, sideBar: Bool = false) async {
            try? await Task.sleep(for: .milliseconds(350))
            guard let list = giveKeys(window, sideBar: sideBar) else { return weak.append("\(what): nothing is picked") }
            try? await Task.sleep(for: .milliseconds(250))
            var rows = measure(list)
            // Rows fade in, and later on a busy machine. What counts is how they are once nothing changes any more.
            var steady = false
            for _ in 0..<20 where !steady {
                try? await Task.sleep(for: .milliseconds(200))
                let again = measure(list)
                steady = again.count == rows.count && zip(again, rows).allSatisfy { $0.row == $1.row && abs($0.best - $1.best) < 0.05 && $0.best > 1.1 }
                rows = again
            }
            if rows.isEmpty { weak.append("\(what): no picture") }
            seen += rows.count
            for (row, best) in rows where best < 4.5 { weak.append("\(what), row \(row): \((best * 10).rounded() / 10)") }
        }
        /// How well the text of each picked row can be read.
        func measure(_ list: NSTableView) -> [(row: Int, best: Double)] {
            guard let picture = picture(of: window) else { return [] }
            let scale = CGFloat(picture.pixelsWide) / window.frame.width
            return list.selectedRowIndexes.filter { list.visibleRect.intersects(list.rect(ofRow: $0)) }.compactMap { row in
                let place = list.convert(list.rect(ofRow: row).intersection(list.visibleRect), to: nil).insetBy(dx: 16, dy: 6)
                // What is most of it is the ground; what is farthest from that has to be a text.
                var counts: [Int: Int] = [:], colours: [Int: NSColor] = [:]
                for y in stride(from: (window.frame.height - place.maxY) * scale, to: (window.frame.height - place.minY) * scale, by: 1) {
                    for x in stride(from: place.minX * scale, to: min(place.maxX, place.minX + 260) * scale, by: 1) {
                        guard let c = picture.colorAt(x: Int(x), y: Int(y))?.usingColorSpace(.sRGB) else { continue }
                        let key = Int(c.redComponent * 31) << 10 | Int(c.greenComponent * 31) << 5 | Int(c.blueComponent * 31)
                        counts[key, default: 0] += 1; colours[key] = c
                    }
                }
                guard let ground = counts.max(by: { $0.value < $1.value }).flatMap({ colours[$0.key] }) else { return nil }
                return (row, counts.filter { $0.value > 6 }.compactMap { colours[$0.key] }.map { contrast($0, ground) }.max() ?? 0)
            }
        }
        for dark in [false, true] {
            NSApp.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
            try? await Task.sleep(for: .milliseconds(700))
            let light = dark ? "dark" : "light"
            model.show(.home); await look("side bar, \(light)", sideBar: true)
            model.show(.servers); model.marked = ["db-01", "web-01"]; await look("servers, \(light)"); await look("side bar at the servers, \(light)", sideBar: true); model.marked = []
            model.show(.updates); await look("side bar at the updates, \(light)", sideBar: true)
            model.show(.approvals); await look("approvals, \(light)")
            model.open("web-01", .changes); await look("changed files, \(light)")
            model.files.go("web-01"); model.show(.files); try? await Task.sleep(for: .milliseconds(400)); model.files.active?.selection = ["app.js", "img"]; await look("files, \(light)"); model.files.active?.selection = []
        }
        report("colours: what is picked can be read, also with the keys in the list (\(seen) rows)", weak.isEmpty && seen >= 10, weak.joined(separator: "; "))
    }

    /// What went wrong in the checks; the run fails with it.
    nonisolated(unsafe) private static var failures = 0
    nonisolated private static func report(_ what: String, _ good: Bool, _ more: String = "") {
        if !good { failures += 1 }
        print("\(good ? "ok  " : "BAD ") \(what)\(good ? "" : " " + more)"); fflush(stdout)
    }

    /// A new server with a group on the way, and how the groups are listed.
    private static func tryNewServer(_ model: AppModel) async {
        func check(_ what: String, _ good: Bool, _ more: String = "") { report("servers: " + what, good, more) }
        let before = model.servers
        check("those without a group come last, and are in the list of all", model.groups.last == Server.withoutGroup && model.ungrouped == 1 && !model.grouped.contains { $0.name == Server.withoutGroup }, "\(model.groups)")
        check("a new one goes into no group unless somebody chooses one", Joining().pick == .none && model.tag(for: Joining()) == nil)
        let storage = Joining(pick: .known("Storage"))
        check("it is said where it goes", model.tag(for: storage)?.expression == "group=Storage" && model.words(for: storage).contains("Storage, with 2 other") && model.words(for: Joining()).contains("no group"), model.words(for: storage))
        model.show(.servers)
        check("a name that is taken is refused", model.problem(with: Joining(pick: .new, name: "storage")) != nil && model.problem(with: Joining(pick: .new, name: "no group")) != nil && model.problem(with: Joining(pick: .new, name: "Shop")) == nil)
        let run = SetupRun(), order = FleetClient.NewServer(name: "shop-02", address: "shop-02.example.com", port: 22, user: "root", key: nil, password: nil, sudo: false, agentPort: 2300)
        run.start(model) { _ in "" } done: { model.addDemo(order, model.tag(for: Joining(pick: .new, name: "Shop"))) }
        for _ in 0..<80 where run.working { try? await Task.sleep(for: .milliseconds(50)) }
        check("a new one comes with a new group", model.server("shop-02")?.group == "Shop" && model.grouped.contains { $0.name == "Shop" } && run.steps.count == 4 && run.steps.allSatisfy { $0.state == .done }, "\(model.groups) \(run.steps)")
        if let server = model.server("shop-02") { check("and with its own port", model.demoPlace(server).port == 2300 && model.demoPlace(server).problem == nil) }
        (model.servers, model.demoPlaces) = (before, [:])
    }

    /// A floating terminal, in a window made like that of the app but out of sight.
    private static func tryFloating(_ model: AppModel, _ folder: String) async {
        let host = NSHostingController(rootView: TerminalWindow(server: "web-01").environment(model))
        host.sceneBridgingOptions = .all
        let window = NSWindow(contentViewController: host)
        window.isReleasedWhenClosed = false
        window.setContentSize(NSSize(width: 820, height: 480))
        if quiet { window.setFrameOrigin(NSPoint(x: -3000, y: 300)) } else { window.center() }
        window.orderFront(nil)
        func level(_ wanted: NSWindow.Level) async -> Bool { for _ in 0..<40 where window.level != wanted { try? await Task.sleep(for: .milliseconds(50)) }; return window.level == wanted }
        let was = model.terminals.inFront
        model.terminals.inFront = []
        let first = await level(.normal)
        model.terminals.inFront = ["db-01"]
        try? await Task.sleep(for: .milliseconds(200))
        let other = window.level == .normal
        model.terminals.inFront = ["web-01"]
        let front = await level(.floating)
        await shoot(window, "\(folder)/21-floating.png")
        model.terminals.inFront = []
        let last = await level(.normal)
        report("window: a floating terminal stays in front when it is told to, and only that one", first && other && front && last, "\(first) \(other) \(front) \(last)")
        model.terminals.inFront = was
        window.close()
    }

    /// Every page in windows of every size: none may want more than there is, and
    /// two servers have to be there at the same time.
    private static func tryWindow(_ model: AppModel, _ window: NSWindow) async {
        func check(_ what: String, _ good: Bool, _ more: String = "") { report("window: " + what, good, more) }
        func pause(_ time: Int = 120) async { try? await Task.sleep(for: .milliseconds(time)) }
        func tables(_ view: NSView?) -> [NSTableView] { view.map { view in [(view as? NSTableView).flatMap { $0.numberOfColumns > 1 ? $0 : nil }].compactMap(\.self) + view.subviews.flatMap(tables) } ?? [] }
        let before = window.frame
        func size(_ width: CGFloat, _ height: CGFloat) { window.setFrame(CGRect(x: before.minX, y: before.maxY - height, width: width, height: height), display: true) }
        let pages: [(String, () -> Void)] = [("Home", { model.show(.home) }), ("Servers", { model.show(.servers) }), ("Files", { model.show(.files) }), ("Run a command", { model.show(.run) }), ("Compare", { model.show(.compare) }),
            ("Updates", { model.show(.updates) }), ("Approvals", { model.show(.approvals) }), ("Activity", { model.show(.activity) }), ("Tunnels", { model.show(.tunnels) }), ("Playbooks", { model.show(automation: .playbooks) }),
            ("Schedules", { model.show(automation: .schedules) }), ("Access", { model.show(security: .access) }), ("Rules", { model.show(security: .rules) }), ("a server", { model.open("web-01") }), ("two servers", { model.open("web-01", beside: "web-02") })]
        var large: [String] = [], left: [String] = []
        for (width, height) in [(560.0, 500.0), (760, 560), (1000, 700), (1700, 1000)] {
            for (name, open) in pages {
                size(width, height); open(); await pause()
                if abs(window.frame.width - width) > 1 || abs(window.frame.height - height) > 1 { large.append("\(name) at \(Int(width)) is \(window.frame.size)") }
                // Lists that belong to no page that is open.
                if name == "Home" || name == "Rules" {
                    // It fades out, which takes a slow machine longer. What stays is what is wrong.
                    for _ in 0..<30 where !tables(window.contentView).isEmpty { await pause(50) }
                    if !tables(window.contentView).isEmpty { left.append("\(name) at \(Int(width))") }
                }
            }
        }
        check("every page fits into every size", large.isEmpty, large.joined(separator: ", "))
        check("nothing of a page stays when another one opens", left.isEmpty, left.joined(separator: ", "))
        model.show(.servers); size(620, 520); await pause(400)
        check("the side bar makes room in a small window", model.columns == .detailOnly, "\(model.columns)")
        size(1300, 800); await pause(400)
        check("and comes back in a large one", model.columns == .all, "\(model.columns)")
        let wide = tables(window.contentView).first?.tableColumns.count ?? 0
        // Small and large again and again, as somebody does who pulls at a corner.
        func pull(_ what: String, _ column: String) async {
            var late: [String] = []
            for width in [700.0, 1300, 620, 1500, 900, 1250, 700] {
                size(width, 600)
                func wrong() -> [NSTableView] { tables(window.contentView).filter { list in list.tableColumns.contains { $0.title == column } && abs(list.columnsEnd - list.shownWidth) > 2 } }
                for _ in 0..<20 where !wrong().isEmpty { await pause(50) }
                await pause(150)
                for list in wrong() { late.append("\(Int(list.columnsEnd)) of \(Int(list.shownWidth)) at \(Int(width)): \(list.tableColumns.map { "\($0.title) \(Int($0.width))" })") }
            }
            check("\(what) as wide as its place, also after changes", late.isEmpty, late.joined(separator: "; "))
        }
        await pull("the list of servers is", "How it is")
        // Made anew at once in a large window, as when one comes from another page.
        var cut: [String] = []
        for _ in 0..<6 {
            size(1440, 900); model.show(.home); await pause(60); model.show(.servers); await pause(500)
            if let list = tables(window.contentView).first, abs(list.columnsEnd - list.shownWidth) > 2 || list.tableColumns.count < 6 { cut.append("\(list.tableColumns.count) columns, \(Int(list.columnsEnd)) of \(Int(list.shownWidth))") }
        }
        check("and it is whole every time one comes to it", cut.isEmpty, cut.joined(separator: "; "))
        // The place becomes narrower and the window does not: details open, or a second folder.
        cut = []
        func whole(_ what: String) async {
            // A slow machine needs a moment longer until it is laid out.
            func wrong() -> [NSTableView] { tables(window.contentView).filter { abs($0.columnsEnd - $0.shownWidth) > 2 || $0.frame.width > $0.shownWidth + 2 } }
            await pause(500)
            for _ in 0..<30 where !wrong().isEmpty { await pause(50) }
            for list in wrong() { cut.append("\(what): \(Int(list.columnsEnd)) of \(Int(list.shownWidth)), \(Int(list.frame.width)) in all") }
        }
        for _ in 0..<3 {
            model.marked = ["web-01"]; await whole("details open"); model.marked = []; await whole("details closed")
        }
        model.files.go("web-01"); model.show(.files); await whole("one folder")
        for _ in 0..<3 { model.files.two(true, model); await whole("two folders"); model.files.closeRight(); await whole("one folder again") }
        check("lists stay whole when something opens beside them", cut.isEmpty, cut.joined(separator: "; "))
        model.show(.servers)
        size(700, 600); await pause(400)
        let list = tables(window.contentView).first
        check("the list of servers leaves out columns", (list?.tableColumns.count ?? 9) < wide, "\(wide) and \(list?.tableColumns.count ?? 0)")
        size(1300, 800)
        model.open("web-01", beside: "web-02"); model.part = .files; await pause(700)
        // The list of servers waits below them.
        func folders() -> Int { tables(window.contentView).count { $0.tableColumns.contains { $0.title == "Size" } } }
        check("two servers show their files at once", folders() == 2, "\(folders())")
        model.show(.files); model.files.two(true, model); await pause(700)
        await pull("each of two folders is", "Size")
        check("two folders stand beside each other", folders() == 2 && model.files.left?.server != model.files.right?.server, "\(folders())")
        model.folders(on: "db-01", "web-03"); await pause(500)
        check("and can be of two servers one works on", folders() == 2 && model.files.left?.server == "db-01" && model.files.right?.server == "web-03", "\(folders())")
        model.terminals(on: "web-01", "web-02"); await pause(300)
        check("so can two terminals", model.terminals.current?.server == "web-01" && model.terminals.second?.server == "web-02", "\(model.terminals.sessions.map(\.server))")
        model.terminals.choose(model.terminals.second?.id ?? UUID())
        check("which change places", model.terminals.current?.server == "web-02" && model.terminals.second?.server == "web-01")
        for tab in model.terminals.sessions { model.terminals.close(tab.id) }
        model.files.closeRight()
        window.setFrame(before, display: true); await pause(300)
    }

    private static func tryFiles(_ model: AppModel, _ window: NSWindow) async {
        func check(_ what: String, _ good: Bool, _ more: String = "") { report("files: " + what, good, more) }
        func wait(_ what: String, _ more: @autoclosure () -> String = "", _ done: () -> Bool) async { for _ in 0..<60 where !done() { try? await Task.sleep(for: .milliseconds(50)) }; check(what, done(), more()) }
        let files = model.files
        (files.view, files.same) = (.list, false)
        // Asked for twice at the same time, as the page and a click do: it is the wanted folder, not the first one.
        let twice = Browser(server: "web-01")
        twice.wanted = "/srv"
        async let one: Void = twice.start(nil)
        async let two: Void = twice.start(nil)
        _ = await (one, two)
        check("a folder that is asked for twice opens once", twice.path == "/srv" && !twice.canGoBack, twice.path)
        files.go("web-01"); model.show(.files)
        guard let web = files.active else { return check("a folder opens", false) }
        await wait("a server shows its folder", "\(web.path)") { web.path == "/srv/shop" && web.entries.count == 9 }
        #if arch(arm64) // the Intel build machines never answer when they are asked for an icon, and the app goes on
        await wait("the icons of the system arrive") { IconStore.shared.has(.folder) && IconStore.shared.has(FileNames.type(of: "app.js")) }
        #endif
        web.selection = ["app.js", "config.yaml"]
        _ = model.copyFiles(web)
        await web.load("/srv/shop/css", nil)
        check("back leads to the folder before", web.canGoBack && model.canGoBack)
        model.pasteFiles(into: web)
        await wait("two files are pasted into another folder", "\(web.entries.map(\.name))") { Set(web.entries.map(\.name)) == ["shop.css", "print.css", "app.js", "config.yaml"] }
        #if arch(arm64)
        model.pasteFiles(into: web)
        await wait("names that are taken lead to a question", "\(String(describing: files.clash?.clashes))") { files.clash?.clashes == ["app.js", "config.yaml"] }
        if let errand = files.clash { files.clash = nil; model.carry(errand, .both) }
        #else
        // For its question the system fetches an icon, which nobody hands out on the Intel build machines: it would wait
        // for ever, before the question is there (NSAlert init, seen in the log of 2026-12-28).
        if let held = files.clipboard { model.carry(Errand(things: held.things, browser: web, folder: web.path, moving: false, taken: Set(web.entries.map(\.name))), .both) }
        #endif
        await wait("both are kept under names of their own", "\(web.entries.map(\.name))") { web.entries.contains { $0.name == "app 2.js" } && web.entries.contains { $0.name == "config 2.yaml" } }
        web.selection = ["app 2.js"]
        _ = model.copyFiles(web, cut: true)
        files.go("db-01")
        guard let db = files.active else { return }
        await db.start(nil)
        model.pasteFiles(into: db)
        await wait("a file moves to another server", "\(db.entries.map(\.name))") { db.entries.contains { $0.name == "app 2.js" } && (try? DemoFiles.shared.list("web-01", "/srv/shop/css"))?.contains { $0.name == "app 2.js" } == false }
        files.go("web-01", "/srv")
        guard let web = files.active else { return }
        await web.start(nil)
        web.selection = ["shop"]
        _ = model.copyFiles(web)
        await web.load("/tmp", nil)
        model.pasteFiles(into: web)
        await wait("a folder arrives with everything in it") { (try? DemoFiles.shared.list("web-01", "/tmp/shop/img"))?.count == 3 }
        model.bring([Carried(server: "web-01", path: "/tmp/shop", name: "shop", folder: true)], to: web, into: "/tmp/shop/img", moving: true)
        try? await Task.sleep(for: .milliseconds(200))
        check("a folder never goes into itself", (try? DemoFiles.shared.list("web-01", "/tmp/shop")) != nil)
        await web.goUp(nil)
        check("up selects where one came from", web.path == "/" && web.selection == ["tmp"], "\(web.path) \(web.selection)")
        guard !quiet else { return }
        // With the keys of the keyboard, sent to this window only.
        func press(_ characters: String, _ code: UInt16, _ keys: NSEvent.ModifierFlags = []) async {
            for type in [NSEvent.EventType.keyDown, .keyUp] { if let event = NSEvent.keyEvent(with: type, location: .zero, modifierFlags: keys, timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber, context: nil, characters: characters, charactersIgnoringModifiers: characters, isARepeat: false, keyCode: code) { NSApp.sendEvent(event) } }
            try? await Task.sleep(for: .milliseconds(250))
        }
        func table(_ view: NSView?) -> NSTableView? { view.flatMap { view in (view as? NSTableView).flatMap { $0.numberOfColumns > 2 ? $0 : nil } ?? view.subviews.lazy.compactMap(table).first } }
        await web.load("/srv/shop", nil)
        try? await Task.sleep(for: .milliseconds(500))
        window.makeKeyAndOrderFront(nil)
        guard let list = table(window.contentView) else { return check("the list is one of the system", false) }
        window.makeFirstResponder(list)
        web.selection = ["start.sh"]
        try? await Task.sleep(for: .milliseconds(300))
        await press("\r", 36)
        check("Return lets one type another name", web.renaming == "start.sh", "\(String(describing: web.renaming))")
        if let field = window.firstResponder as? NSTextView { field.selectAll(nil); field.insertText("begin.sh", replacementRange: field.selectedRange()) }
        await press("\r", 36)
        await wait("and Return again keeps it", "\(web.entries.map(\.name)) \(String(describing: web.renaming))") { web.entries.contains { $0.name == "begin.sh" } && !web.entries.contains { $0.name == "start.sh" } }
        window.makeFirstResponder(list)
        web.selection = ["css"]
        try? await Task.sleep(for: .milliseconds(300))
        await press("\u{F701}", 125, .command)
        await wait("⌘↓ opens a folder", web.path) { web.path == "/srv/shop/css" }
        if let list = table(window.contentView) { window.makeFirstResponder(list) }
        await press("\u{F700}", 126, .command)
        await wait("⌘↑ leads up again", web.path) { web.path == "/srv/shop" }
        model.show(.home)
    }

    /// How it looks and how long things take with 300 servers. The build machine
    /// is slow; what counts is that nothing takes much longer than with twelve.
    private static func many(_ model: AppModel, _ window: NSWindow, _ folder: String) async {
        #if arch(arm64)
        let slow = 1.0
        #else
        let slow = 4.0 // the Intel build machines draw without a graphics card
        #endif
        func measure(_ what: String, atMost limit: Double = 250, _ work: () -> Void) async {
            var times: [Double] = []
            for _ in 0..<3 {
                let start = ContinuousClock.now
                work()
                window.contentView?.layoutSubtreeIfNeeded()
                window.displayIfNeeded()
                CATransaction.flush()
                times.append((ContinuousClock.now - start) / .milliseconds(1))
                try? await Task.sleep(for: .milliseconds(350))
            }
            let took = times.sorted()[1]
            report("\(what): \(Int(took.rounded())) ms (\(times.map { String(Int($0.rounded())) }.joined(separator: ", ")))", took <= limit * slow)
            fflush(stdout)
        }
        model.addingServer = false
        model.guardedServer = nil
        try? await Task.sleep(for: .seconds(1))
        var turn = 0
        await measure("12 servers, another page and back") { turn += 1; model.show(turn % 2 == 0 ? .servers : .home) } // to compare with
        model.servers = Demo.many(300)
        model.marked = []
        model.show(.home)
        try? await Task.sleep(for: .seconds(1))
        await shoot(window, "\(folder)/19-many-overview.png")
        model.show(.servers)
        await shoot(window, "\(folder)/19b-many-servers.png")
        turn = 0
        await measure("300 servers, another page and back") { turn += 1; model.show(turn % 2 == 0 ? .servers : .home) }
        model.show(.servers)
        await measure("300 servers, picking one", atMost: 120) { turn += 1; model.marked = ["srv-\(100 + turn)"] }
        await measure("300 servers, new readings for all") { turn += 1; model.servers = Demo.many(300, turn: turn) }
        let order = UserDefaults.standard.string(forKey: "serverOrder")
        await measure("300 servers, sorting") { turn += 1; UserDefaults.standard.set(turn % 2 == 0 ? "cpu" : "disk", forKey: "serverOrder") }
        await shoot(window, "\(folder)/19c-many-sorted.png")
        UserDefaults.standard.set(order ?? "name", forKey: "serverOrder")
        await measure("300 servers, opening the search") { turn += 1; if turn % 2 == 0 { model.paletteOpen = false } else { model.openPalette() } }
    }

    /// The icon as the Dock shows it.
    private static func saveIcon(_ file: String) {
        let icon = NSWorkspace.shared.icon(forFile: Bundle.main.bundlePath), side = 512
        guard let bitmap = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: side, pixelsHigh: side, bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0) else { return }
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: bitmap)
        icon.draw(in: NSRect(x: 0, y: 0, width: side, height: side))
        NSGraphicsContext.restoreGraphicsState()
        try? bitmap.representation(using: .png, properties: [:])?.write(to: URL(filePath: file))
    }

    /// A picture of the window, or of the sheet on it.
    /// On somebody's own Mac: beside the display, without coming to the front, and
    /// drawn by the app itself, which needs no permission.
    static let quiet = ProcessInfo.processInfo.environment["FLEET_QUIET"] != nil

    /// The window as the window system shows it.
    private static func picture(of window: NSWindow) -> NSBitmapImageRep? {
        typealias Take = @convention(c) (CGRect, UInt32, UInt32, UInt32) -> Unmanaged<CGImage>?
        guard let symbol = dlsym(UnsafeMutableRawPointer(bitPattern: -2), "CGWindowListCreateImage"),
              let image = unsafeBitCast(symbol, to: Take.self)(.null, 8, UInt32(window.windowNumber), 1 | 8)?.takeRetainedValue() else { return nil }
        return NSBitmapImageRep(cgImage: image)
    }

    static func shoot(_ window: NSWindow, _ file: String) async {
        try? await Task.sleep(for: .milliseconds(900)) // until what changed is drawn
        if quiet {
            let shown = window.attachedSheet ?? window
            // The window system gives an app pictures of its own windows without asking anybody.
            typealias Take = @convention(c) (CGRect, UInt32, UInt32, UInt32) -> Unmanaged<CGImage>?
            if let symbol = dlsym(UnsafeMutableRawPointer(bitPattern: -2), "CGWindowListCreateImage"),
               let image = unsafeBitCast(symbol, to: Take.self)(.null, 8, UInt32(shown.windowNumber), 1 | 8)?.takeRetainedValue(), image.width > 100 {
                try? NSBitmapImageRep(cgImage: image).representation(using: .png, properties: [:])?.write(to: URL(filePath: file))
                return
            }
            guard let view = shown.contentView?.superview, let bitmap = view.bitmapImageRepForCachingDisplay(in: view.bounds) else { return }
            view.cacheDisplay(in: view.bounds, to: bitmap)
            try? bitmap.representation(using: .png, properties: [:])?.write(to: URL(filePath: file))
            return
        }
        // A popover is a window of its own.
        let popover = NSApp.windows.first { $0.isVisible && String(describing: type(of: $0)).contains("Popover") }
        let shot = Process()
        shot.executableURL = URL(filePath: "/usr/sbin/screencapture")
        shot.arguments = ["-x", "-o", "-l", "\((popover ?? window.attachedSheet ?? window).windowNumber)", file]
        do { try shot.run() } catch { return print("screencapture: \(error)") }
        let end = Date.now.addingTimeInterval(10)
        while shot.isRunning && Date.now < end { try? await Task.sleep(for: .milliseconds(50)) }
        if shot.isRunning { shot.terminate() }
        print("\(URL(filePath: file).lastPathComponent): \(shot.isRunning ? "took too long" : "\(shot.terminationStatus)")")
        fflush(stdout)
    }

    /// The top has to be on the display, or the sidebar makes room for what is
    /// cut off there; the bottom may hang out.
    /// Higher than usual, to see all of a long page.
    private static let tall = CGFloat(ProcessInfo.processInfo.environment["FLEET_TALL"].flatMap(Double.init) ?? 940)

    private static let wide = CGFloat(ProcessInfo.processInfo.environment["FLEET_WIDE"].flatMap(Double.init) ?? 1440)

    static func place(_ window: NSWindow) {
        let top = (window.screen ?? NSScreen.main)?.visibleFrame.maxY ?? 940
        window.setFrame(NSRect(x: quiet ? -6000 : 0, y: top - tall, width: wide, height: tall), display: true)
    }

    /// The build machine has a small display, and AppKit shrinks windows to it.
    static func allowTallWindows() {
        let original = #selector(NSWindow.constrainFrameRect(_:to:)), free = #selector(NSWindow.fleetUnconstrainedFrame(_:to:))
        if let a = class_getInstanceMethod(NSWindow.self, original), let b = class_getInstanceMethod(NSWindow.self, free) { method_exchangeImplementations(a, b) }
    }
}

extension NSWindow {
    @objc fileprivate func fleetUnconstrainedFrame(_ frame: NSRect, to screen: NSScreen?) -> NSRect { frame }
}

#if PICTURES
import ObjectiveC

/// Only in a build for pictures, never in one for others: the window says that it is
/// in front although it is out of sight. Otherwise everything is drawn as in the background.
enum Pretend {
    static func front() {
        func yes(_ type: AnyClass, _ names: String...) {
            for name in names { if let method = class_getInstanceMethod(type, NSSelectorFromString(name)) { let block: @convention(block) (AnyObject) -> Bool = { _ in true }; method_setImplementation(method, imp_implementationWithBlock(block)) } }
        }
        yes(NSWindow.self, "isKeyWindow", "isMainWindow", "hasKeyAppearance", "_hasKeyAppearance", "hasMainAppearance", "_hasMainAppearance", "_hasActiveAppearance", "_hasActiveControls")
        yes(NSApplication.self, "isActive")
        NotificationCenter.default.post(name: NSApplication.didBecomeActiveNotification, object: NSApp)
        for window in NSApp.windows { for name in [NSWindow.didBecomeKeyNotification, NSWindow.didBecomeMainNotification] { NotificationCenter.default.post(name: name, object: window) } }
    }
}
#endif
