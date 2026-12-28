// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// What a page is for, in a sentence above its list, and what can be made on it.
struct Intro<Actions: View>: View {
    var text: String
    @ViewBuilder var actions: Actions
    var body: some View {
        // In a small window the buttons go below the sentence.
        ViewThatFits(in: .horizontal) {
            HStack(spacing: 10) { Text(text).lineLimit(1).fixedSize(); Spacer(minLength: 16); actions }
            VStack(alignment: .leading, spacing: 10) { Text(text).fixedSize(horizontal: false, vertical: true); HStack(spacing: 10) { actions } }
        }
        .font(.reading).foregroundStyle(Ink.text2).frame(maxWidth: .infinity, minHeight: 32, alignment: .leading).padding(.horizontal, Metrics.edge).padding(.vertical, 12).fixedSize(horizontal: false, vertical: true)
    }
}

/// Every server with the result of its checks; those with something come first.
struct HealthPage: View {
    @Environment(AppModel.self) private var model
    @State private var asked = false

    var body: some View {
        let report = model.features.health, busy = asked || report?.refreshing == true
        let rows = (report?.servers ?? []).sorted { (Self.rank($0), $0.server) < (Self.rank($1), $1.server) }
        VStack(spacing: 0) {
            Intro(text: "Disk, load, memory, clock, whether a restart is due, and more, on every server") {
                if busy { ProgressView().controlSize(.small) }
                if model.features.has("alerts") { Button("When Fleet warns") { model.settingsTab = 5; model.settings() }.buttonStyle(.quiet) }
                Button("Check all now") { asked = true; model.attempt { defer { asked = false }; try await model.client?.checkHealth(); try await model.features.refresh(["health"]) } }.buttonStyle(.normal).disabled(asked)
            }
            if rows.isEmpty { Beginning(title: "Nothing checked yet", text: "Fleet looks at your servers as soon as there are some") { EmptyView() } }
            ScrollView {
                VStack(spacing: 0) {
                    ForEach(rows) { row in
                        let bad = row.checks.filter { $0.state == "problem" }
                        Line {
                            Sign(kind: row.error != nil && row.checks.isEmpty ? .waiting : bad.isEmpty ? .fine : .warning).padding(.trailing, 9)
                            Text(row.server).fontWeight(.medium).column(180)
                            Text(bad.isEmpty ? row.checks.isEmpty ? row.error ?? "Not checked yet" : "Everything is fine" : bad.map(\.title).joined(separator: ", ")).foregroundStyle(bad.isEmpty ? Ink.text2 : Ink.amber).column()
                            Text(row.asOf.map { model.ago($0) } ?? "").foregroundStyle(Ink.text3).column(150, end: true)
                        }
                        .onTapGesture { model.open(row.server, .health) }.accessibilityAddTraits(.isButton).help("What was checked on \(row.server)")
                    }
                }
            }
        }
        .font(.reading).monospacedDigit()
    }

    private static func rank(_ row: Feature.HealthReport.Row) -> Int { row.checks.contains { $0.state == "problem" } ? 0 : row.checks.isEmpty ? 1 : 2 }
}

/// Every server with files that are watched, and whether they are as they were.
struct WatchedPage: View {
    @Environment(AppModel.self) private var model
    @State private var asked = false

    var body: some View {
        let rows = (model.features.drift?.servers ?? []).sorted { (Self.changed($0).isEmpty ? 1 : 0, $0.server) < (Self.changed($1).isEmpty ? 1 : 0, $1.server) }
        VStack(spacing: 0) {
            Intro(text: "Files you choose, such as a configuration. Fleet says when one has changed, and can put the old one back") {
                if asked { ProgressView().controlSize(.small) }
                if !rows.isEmpty { Button("Look now") { asked = true; model.attempt { defer { asked = false }; try await model.client?.checkFiles(); try await model.features.refresh(["drift"]) } }.buttonStyle(.normal).disabled(asked) }
                Menu { ForEach(model.servers.filter { $0.os != "windows" }) { server in Button(server.name) { model.open(server.name, .changes) } } } label: { Text("Watch files") }.menuButton().help("On which server")
            }
            if rows.isEmpty { Beginning(title: "No files are watched", text: "Choose a server above, and then its files") { EmptyView() } }
            ScrollView {
                VStack(spacing: 0) {
                    ForEach(rows) { row in
                        let changed = Self.changed(row)
                        Line {
                            Sign(kind: !changed.isEmpty ? .warning : row.error != nil ? .waiting : .fine).padding(.trailing, 9)
                            Text(row.server).fontWeight(.medium).column(180)
                            Text(words(row, changed)).foregroundStyle(changed.isEmpty ? Ink.text2 : Ink.amber).column().help(changed.map(\.path).joined(separator: "\n"))
                            Text(row.checked.map { model.ago($0) } ?? "").foregroundStyle(Ink.text3).column(150, end: true)
                        }
                        .onTapGesture { model.open(row.server, .changes) }.accessibilityAddTraits(.isButton).help("The files on \(row.server)")
                    }
                }
            }
        }
        .font(.reading).monospacedDigit()
    }

    private static func changed(_ row: Feature.Drift.Row) -> [Feature.Drift.File] { row.files.filter { $0.state == "changed" || $0.state == "missing" } }
    private func words(_ row: Feature.Drift.Row, _ changed: [Feature.Drift.File]) -> String {
        if changed.count == 1 { return "\((changed[0].path as NSString).lastPathComponent) \(changed[0].state == "missing" ? "is gone" : "has changed")" }
        if changed.count > 1 { return "\(changed.count) of \(row.files.count) files have changed" }
        return row.error ?? (row.files.count == 1 ? "One file, as it was" : "\(row.files.count) files, all as they were")
    }
}

/// A page that is also a part of the settings.
struct SettingsPage<Content: View>: View {
    var text: String
    @ViewBuilder var content: Content
    var body: some View {
        VStack(spacing: 0) {
            Intro(text: text) { EmptyView() }
            content.formStyle(.grouped).scrollContentBackground(.hidden).toggleStyle(.switch).font(.reading).monospacedDigit().tint(Ink.text2)
                .frame(maxWidth: 760).frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        }
    }
}
