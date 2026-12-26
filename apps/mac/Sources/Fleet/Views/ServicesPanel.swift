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
        let shown = shown, failed = services.filter(\.failed).count
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 20) {
                Text(problem ?? (loading ? "Asking \(server)" : failed == 0 ? "\(services.count) services, all as they should be" : failed == 1 ? "One of \(services.count) services has failed" : "\(failed) of \(services.count) services have failed"))
                    .font(.title).tracking(-0.45).foregroundStyle(problem == nil ? Ink.text : Ink.red).fixedSize(horizontal: false, vertical: true)
                Spacer()
                SearchField(prompt: "Find a service", text: $search).frame(width: 250)
            }
            .padding(.bottom, 20)
            LazyVStack(spacing: 0) { ForEach(shown) { ServiceLine(server: server, service: $0).help($0.name) } }
            if !loading && shown.isEmpty && problem == nil { Text(search.isEmpty ? "This server names no services." : "No service has this in its name.").font(.reading).foregroundStyle(Ink.text2) }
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
            HStack(spacing: 14) {
                Picker("Service", selection: $unit) { ForEach(units, id: \.self) { Text($0).tag($0) } }.labelsHidden().controlSize(.large).frame(maxWidth: 320)
                Spacer()
                if problem == nil && !unit.isEmpty { HStack(spacing: 9) { Light(health: .ok); Text("Live") }.font(.system(size: 15, weight: .medium)).foregroundStyle(Ink.text2) }
            }
            .padding(.bottom, 18)
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 8) {
                    ForEach(lines) { Text($0.text).font(.code(13)).foregroundStyle(Ink.text).frame(maxWidth: .infinity, alignment: .leading) }
                }
                .textSelection(.enabled).padding(28)
            }
            .defaultScrollAnchor(.bottom)
            .overlay { if let problem { ContentUnavailableView("No log to show", systemImage: "text.alignleft", description: Text(problem)) } }
            .background(Ink.terminal, in: RoundedRectangle(cornerRadius: Metrics.tile, style: .continuous))
            .clipShape(RoundedRectangle(cornerRadius: Metrics.tile, style: .continuous))
            .environment(\.colorScheme, .dark)
        }
        .task {
            let found = model.client == nil ? Demo.services : (try? await model.client?.services(server).services) ?? []
            units = found.sorted { ($0.tracked == true ? 0 : 1, $0.name) < ($1.tracked == true ? 0 : 1, $1.name) }.map(\.name)
            if unit.isEmpty { unit = units.first ?? "" }
            if units.isEmpty { problem = "\(server) did not name any services." }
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
