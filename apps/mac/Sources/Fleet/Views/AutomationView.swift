// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct AutomationTabs: View {
    @Environment(AppModel.self) private var model
    /// What can be made on the chosen page.
    var new: (title: String, make: () -> Void)?

    private static let usual: [AppModel.Automation] = [.playbooks, .schedules, .scripts]

    private func option(_ tab: AppModel.Automation) -> (AppModel.Automation, String, Int)? {
        let features = model.features
        switch tab {
        case .playbooks:
            guard features.has("playbooks") || features.has("ansible") || model.isDemo else { return nil }
            return (tab, "Playbooks", 0)
        case .jobs: return features.has("jobs") ? (tab, "Background jobs", features.jobs.count { !$0.isOver }) : nil
        case .schedules: return features.has("schedules") ? (tab, "Schedules", 0) : nil
        case .scripts: return features.has("scripts") ? (tab, "Scripts", 0) : nil
        case .templates: return features.has("templates") ? (tab, "Templates", 0) : nil
        }
    }

    var body: some View {
        @Bindable var model = model
        let tabs = AppModel.Automation.allCases.compactMap { option($0) }
        HStack(spacing: 0) {
            Tabs(options: tabs.filter { Self.usual.contains($0.0) }, rest: tabs.filter { !Self.usual.contains($0.0) }, chosen: $model.automation)
            if let new { Button(new.title, action: new.make).buttonStyle(.normal).padding(.trailing, Metrics.edge) }
        }
        .overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
    }
}

struct AutomationView: View {
    @Environment(AppModel.self) private var model
    @State private var creating = false

    private var newTitle: String? {
        switch model.automation {
        case .schedules: "New schedule"
        case .jobs: "New job"
        case .scripts: "New script"
        case .templates: "New template"
        case .playbooks: nil
        }
    }

    var body: some View {
        let offered = AppModel.Automation.allCases.filter { model.features.has($0.rawValue) || ($0 == .playbooks && (model.features.has("ansible") || model.isDemo)) }
        VStack(spacing: 0) {
            AutomationTabs(new: creating ? nil : newTitle.map { title in (title, { model.details = true; creating = true }) })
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
