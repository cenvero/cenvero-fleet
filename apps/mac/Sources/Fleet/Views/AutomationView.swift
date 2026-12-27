// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct AutomationView: View {
    @Environment(AppModel.self) private var model
    @State private var creating = false

    /// What the page is for, and what can be made on it. The playbooks have a line of their own.
    private var intro: (text: String, new: String)? {
        switch model.automation {
        case .schedules: ("Commands that a server runs at set times, also while this Mac is off", "New schedule")
        case .jobs: ("Long commands that go on when you disconnect. Come back later for what they said", "New job")
        case .scripts: ("Commands you keep, to run them on servers you choose", "New script")
        case .templates: ("What a kind of server needs, its services and open ports, to set up the next one like it", "New template")
        case .playbooks: nil
        }
    }

    var body: some View {
        let offered = AppModel.Automation.allCases.filter { model.features.has($0.rawValue) || ($0 == .playbooks && (model.features.has("ansible") || model.isDemo)) }
        VStack(spacing: 0) {
            if let intro { Intro(text: intro.text) { if !creating { Button(intro.new) { model.details = true; creating = true }.buttonStyle(.normal) } } }
            if offered.contains(model.automation) {
                switch model.automation {
                case .playbooks: PlaybooksView()
                case .schedules: SchedulesView(creating: $creating)
                case .jobs: JobsView(creating: $creating)
                case .scripts: ScriptsView(creating: $creating)
                case .templates: TemplatesView(creating: $creating)
                }
            } else {
                Beginning(title: "Automation unavailable", text: "Update the Fleet controller on this Mac") { Button("Settings") { model.settings() }.buttonStyle(.normal) }
            }
        }
        .onChange(of: offered, initial: true) { _, tabs in
            if !tabs.contains(model.automation), let first = tabs.first { model.automation = first }
        }
        .onChange(of: model.automation) { creating = false }
    }
}
