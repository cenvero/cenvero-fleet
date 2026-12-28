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
        Scene(name: "1f-new-group") { $0.newGroup(with: ["web-01", "web-02"]) },
        Scene(name: "1f-new-group-light", dark: false) { _ in },
        Scene(name: "1g-change-group") { $0.grouping = nil; $0.editGroup("Production") },
        Scene(name: "1h-tags") { $0.grouping = nil; $0.tagging = $0.server("web-01") },
        Scene(name: "2-server") { $0.tagging = nil;  $0.open("db-01") },
        Scene(name: "2b-files") { $0.part = .files },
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
        Scene(name: "3-activity") { $0.files.comparing = nil; $0.files.same = false; $0.show(.activity) },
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
        Scene(name: "14-add-server-light", dark: false) { $0.addingServer = true }
    ]

    static func takeIfAsked(_ model: AppModel) async {
        guard let folder = ProcessInfo.processInfo.environment["FLEET_SNAPSHOTS"] else { return }
        // Started from a script: without this the window never becomes active, and
        // everything is drawn in its inactive look.
        NSApp.setActivationPolicy(quiet ? .accessory : .regular)
        allowTallWindows()
        try? await Task.sleep(for: .seconds(2))
        if !quiet { NSApp.activate(ignoringOtherApps: true) }
        guard let window = NSApp.windows.first(where: { $0.canBecomeMain }) else { return print("no window") }
        place(window)
        #if arch(arm64) // the Intel build machines never answer when they are asked for the icon
        saveIcon("\(folder)/0-icon.png")
        #endif
        model.features.show(DemoFeatures(), withGuards: false)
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
            window.makeKeyAndOrderFront(nil)
            try? await Task.sleep(for: .milliseconds(700))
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
            FleetMark.menuBar.draw(in: NSRect(x: 0, y: 0, width: 68, height: 60))
            NSGraphicsContext.restoreGraphicsState()
            try? bar.representation(using: .png, properties: [:])?.write(to: URL(filePath: "\(folder)/20b-menu-bar-mark.png"))
        }
        if !quiet { await many(model, window, folder) }
        exit(0) // terminate would ask an open sheet first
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
            print("\(took <= limit * slow ? "ok  " : "BAD ") \(what): \(Int(took.rounded())) ms (\(times.map { String(Int($0.rounded())) }.joined(separator: ", ")))")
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

    static func place(_ window: NSWindow) {
        let top = (window.screen ?? NSScreen.main)?.visibleFrame.maxY ?? 940
        window.setFrame(NSRect(x: quiet ? -6000 : 0, y: top - tall, width: 1440, height: tall), display: true)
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
