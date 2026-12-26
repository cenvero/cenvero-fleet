// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import AppKit
import SwiftUI

/// Pictures of every screen, for reviews on the build machine:
/// FLEET_SNAPSHOTS=folder Fleet.app/Contents/MacOS/Fleet
enum Snapshots {
    private struct Scene {
        var name: String
        var dark = true
        var prepare: @MainActor (AppModel) -> Void
    }

    private static let scenes: [Scene] = [
        Scene(name: "1-fleet") { $0.show(.home) },
        Scene(name: "2-server") { $0.open("db-01") },
        Scene(name: "3-activity") { $0.show(.activity) },
        Scene(name: "4-run") { $0.show(.run) },
        Scene(name: "5-playbooks") { $0.show(.playbooks) },
        Scene(name: "6-search") { $0.show(.home); $0.openPalette(); $0.query = "db" },
        Scene(name: "7-fleet-light", dark: false) { $0.paletteOpen = false; $0.show(.home) },
        Scene(name: "8-run-light", dark: false) { $0.show(.run) },
        Scene(name: "9-server-light", dark: false) { $0.open("db-01") },
        Scene(name: "10-welcome") { $0.setup = .missing },
        Scene(name: "11-installing") { $0.setup = .installing(step: 1) },
    ]

    static func takeIfAsked(_ model: AppModel) async {
        guard let folder = ProcessInfo.processInfo.environment["FLEET_SNAPSHOTS"] else { return }
        try? await Task.sleep(for: .seconds(2))
        NSApp.activate()
        guard let window = NSApp.windows.first(where: { $0.canBecomeMain }) else { return print("no window") }
        window.setFrame(NSRect(x: 40, y: 40, width: 1440, height: 930), display: true)
        for scene in scenes {
            NSApp.appearance = NSAppearance(named: scene.dark ? .darkAqua : .aqua)
            scene.prepare(model)
            window.makeKeyAndOrderFront(nil)
            try? await Task.sleep(for: .seconds(1.6))
            let shot = Process()
            shot.executableURL = URL(filePath: "/usr/sbin/screencapture")
            shot.arguments = ["-x", "-o", "-l", "\(window.windowNumber)", "\(folder)/\(scene.name).png"]
            try? shot.run()
            while shot.isRunning { try? await Task.sleep(for: .milliseconds(50)) }
            print("\(scene.name): \(shot.terminationStatus)")
        }
        NSApp.terminate(nil)
    }
}
