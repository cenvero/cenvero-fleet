// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct ServicesPanel: View {
    @Environment(AppModel.self) private var model
    var server: String
    @State private var services: [API.Service] = []
    @State private var problem: String?
    @State private var loading = true
    @State private var search = ""

    private var shown: [API.Service] {
        services.filter { search.isEmpty || ($0.name + ($0.description ?? "")).localizedCaseInsensitiveContains(search) }
            .sorted { ($0.failed ? 0 : 1, $0.tracked == true ? 0 : 1, $0.name) < ($1.failed ? 0 : 1, $1.tracked == true ? 0 : 1, $1.name) }
    }

    var body: some View {
        let shown = shown, failed = services.count(where: \.failed)
        VStack(alignment: .leading, spacing: 0) {
            Head(text: problem ?? (loading ? "Asking \(server)" : "Services"), more: loading || problem != nil ? "" : failed > 0 ? "\(failed) of \(services.count) failed" : "\(services.count)", height: 48) { FilterField(prompt: "Filter", text: $search).frame(width: 220) }
            Ink.line.frame(height: 1)
            ScrollView { LazyVStack(spacing: 0) { ForEach(shown) { ServiceLine(server: server, service: $0) } } }
            if !loading && shown.isEmpty && problem == nil { Text(search.isEmpty ? "This server names no services" : "No service has this in its name").font(.reading).foregroundStyle(Ink.text2).padding(Metrics.edge) }
        }
        .task(id: model.jobs.active.count) { await load() } // again when something was done to them
    }

    private func load() async {
        guard let client = model.client else {
            services = Demo.services; loading = false
            return
        }
        do {
            let answer = try await client.services(server)
            (services, problem, loading) = (answer.services, answer.live ? nil : answer.error, false)
        } catch is CancellationError {
        } catch { (problem, loading) = (error.localizedDescription, false) }
    }
}

struct LogsPanel: View {
    @Environment(AppModel.self) private var model
    var server: String
    @State private var units: [String] = []
    @State private var unit = ""
    @State private var lines: [Line] = []
    @State private var problem: String?

    struct Line: Identifiable { var id: Int; var text: String }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 12) {
                Picker("Service", selection: $unit) { ForEach(units, id: \.self) { Text($0).tag($0) } }.labelsHidden().frame(maxWidth: 300)
                Spacer()
                if problem == nil && !unit.isEmpty { HStack(spacing: 7) { Sign(kind: .fine); Text("Live") }.font(.quiet).foregroundStyle(Ink.text2) }
            }
            .padding(.horizontal, Metrics.edge).frame(height: 48)
            Ink.line.frame(height: 1)
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 4) { ForEach(lines) { Text($0.text).font(.code()).foregroundStyle(Ink.text2).frame(maxWidth: .infinity, alignment: .leading) } }.textSelection(.enabled).padding(Metrics.edge)
            }
            .defaultScrollAnchor(.bottom)
            .overlay { if let problem { ContentUnavailableView("No log to show", systemImage: "text.alignleft", description: Text(problem)) } }
            .background(Ink.terminal).environment(\.colorScheme, .dark)
        }
        .task {
            let found = model.client == nil ? Demo.services : (try? await model.client?.services(server).services) ?? []
            units = found.sorted { ($0.tracked == true ? 0 : 1, $0.name) < ($1.tracked == true ? 0 : 1, $1.name) }.map(\.name)
            if unit.isEmpty { unit = units.first ?? "" }
            if units.isEmpty { problem = "\(server) did not name any services" }
        }
        .task(id: unit) { await follow() }
    }

    private func follow() async {
        lines = []; problem = nil
        guard let client = model.client else {
            lines = Demo.lastLines.split(separator: "\n").enumerated().map { Line(id: $0.offset, text: String($0.element)) }
            return
        }
        guard !unit.isEmpty else { return }
        struct Chunk: Decodable { var lines: [String] }
        struct End: Decodable { struct Detail: Decodable { var message: String }; var error: Detail? }
        var count = 0
        do {
            for try await event in try await client.stream("/api/app/logs/stream", [("server", server), ("unit", unit), ("lines", "300")]) {
                if Task.isCancelled { return } // another service was chosen
                if event.event == "lines", let chunk = try? API.decoder().decode(Chunk.self, from: Data(event.data.utf8)) {
                    lines += chunk.lines.enumerated().map { Line(id: count + $0.offset, text: $0.element) }
                    count += chunk.lines.count
                    if lines.count > 5000 { lines.removeFirst(lines.count - 4000) }
                } else if event.event == "end", let end = try? API.decoder().decode(End.self, from: Data(event.data.utf8)) { problem = end.error?.message }
            }
        } catch { if !Task.isCancelled { problem = error.localizedDescription } }
    }
}
