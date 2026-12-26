// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import AppKit
import FleetKit
import SwiftUI

/// Keeps this app current. Fleet itself updates apart from it.
@Observable
final class Updater {
    enum Phase: Equatable { case idle, checking, current, available(String), updating(Installer.Stage), installed, failed(String) }
    private(set) var phase = Phase.idle
    let current = Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "0"
    @ObservationIgnored private let state = URL.applicationSupportDirectory.appending(path: (Bundle.main.bundleIdentifier ?? "com.cenvero.fleet.app") + "/updates")

    var working: Bool { switch phase { case .checking, .updating: true; default: false } }
    var problem: Bool { if case .failed = phase { true } else { false } }
    var text: String {
        switch phase {
        case .idle: ""
        case .checking: "Looking for a new version"
        case .current: "The app is up to date."
        case .available(let version): "Version \(version.trimmingPrefix("v")) is ready to install."
        case .updating(.download): "Downloading"
        case .updating(.verify): "Checking both signatures"
        case .updating(.install): "Putting it in place"
        case .installed: "The new version starts the next time you open the app."
        case .failed(let message): message
        }
    }

    /// Looks once a day, without a word when there is nothing or no network.
    func checkDaily() async {
        while !Task.isCancelled {
            let last = UserDefaults.standard.double(forKey: "lastAppCheck")
            if Date.now.timeIntervalSince1970 - last > 86_400, let helper = Installer.bundled, !working, let release = try? await helper.checkApp(current: current, state: state) {
                UserDefaults.standard.set(Date.now.timeIntervalSince1970, forKey: "lastAppCheck")
                if release.available { phase = .available(release.version) }
            }
            try? await Task.sleep(for: .seconds(3600))
        }
    }

    func check() {
        guard let helper = Installer.bundled else { return phase = .failed("This copy of the app has no updater. Download the app again.") }
        phase = .checking
        Task {
            do {
                let release = try await helper.checkApp(current: current, state: state)
                phase = release.available ? .available(release.version) : .current
            } catch { phase = .failed(Self.words(error)) }
        }
    }

    func update() {
        guard let helper = Installer.bundled else { return }
        phase = .updating(.download)
        Task {
            do {
                _ = try await helper.updateApp(current: current, state: state, bundle: Bundle.main.bundleURL) { stage in await MainActor.run { self.phase = .updating(stage) } }
                phase = .installed
            } catch { phase = .failed(Self.words(error)) }
        }
    }

    /// Starts the new version and ends this one.
    func restart() {
        let configuration = NSWorkspace.OpenConfiguration()
        configuration.createsNewApplicationInstance = true
        NSWorkspace.shared.openApplication(at: Bundle.main.bundleURL, configuration: configuration) { _, error in
            Task { @MainActor in
                if let error { self.phase = .failed(error.localizedDescription) } else { NSApp.terminate(nil) }
            }
        }
    }

    private static func words(_ error: any Error) -> String {
        if case Controller.Problem.failed(let message) = error { message } else { error.localizedDescription }
    }
}
