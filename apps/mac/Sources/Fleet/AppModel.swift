// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Where the app stands with the fleet controller on this Mac.
enum Setup: Equatable {
    case missing
    case installing(step: Int)
    case ready

    static let steps = ["Downloading Fleet", "Checking both signatures", "Installing", "Starting the controller"]

    var installed: Bool { self == .ready }
    var title: String {
        switch self {
        case .missing: "Fleet isn’t on this Mac yet"
        case .installing: "Getting Fleet ready"
        case .ready: "Connected"
        }
    }
    var text: String {
        switch self {
        case .missing: "This app shows and controls your servers. The work is done by the Fleet controller, which runs quietly in the background."
        case .installing: "This takes about a minute. Nothing on your servers changes."
        case .ready: ""
        }
    }
}

@Observable
final class AppModel {
    enum Page: Hashable { case home, activity, run, playbooks, group(String) }

    var setup: Setup = .ready
    var page: Page = .home
    /// The servers that are opened on top of the page.
    var path: [String] = []
    var paletteOpen = false
    var query = ""

    var servers: [Server] = Demo.servers
    var insights: [Insight] = Demo.insights
    var history: History = Demo.history
    var answers: [AnswerGroup] = Demo.answers
    var playbooks: [Playbook] = Demo.playbooks

    var groups: [String] {
        servers.reduce(into: []) { if !$0.contains($1.group) { $0.append($1.group) } }
    }

    var visibleServers: [Server] {
        guard case .group(let name) = page else { return servers }
        return servers.filter { $0.group == name }
    }

    var visibleInsights: [Insight] {
        let names = Set(visibleServers.map(\.name))
        return insights.filter { names.contains($0.server) }
    }

    /// How things are, in one sentence.
    var headline: String {
        switch visibleInsights.count {
        case 0: "All is well"
        case 1: "One server needs you"
        case let n: "\(Self.spelled(n)) servers need you"
        }
    }

    var subline: String {
        let calm = visibleServers.count - visibleInsights.count
        return visibleInsights.isEmpty ? "All \(calm) servers are running normally." : "The other \(Self.spelled(calm).lowercased()) are running normally."
    }

    private static func spelled(_ n: Int) -> String {
        let words = ["No", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine", "Ten", "Eleven", "Twelve"]
        return words.indices.contains(n) ? words[n] : "\(n)"
    }

    func server(_ name: String) -> Server? { servers.first { $0.name == name } }
    func insight(for name: String) -> Insight? { insights.first { $0.server == name } }

    func show(_ page: Page) {
        self.page = page
        path = []
    }

    func open(_ name: String) {
        if case .group = page {} else { page = .home }
        path = [name]
    }

    func openPalette() {
        query = ""
        paletteOpen = true
    }

    func act(_ insight: Insight, _ action: Insight.Action) {
        switch action.id {
        case "open": open(insight.server)
        case "history": show(.activity)
        default: break
        }
    }

    func install() { setup = .installing(step: 0) }
}
