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
    @State private var asking: (unit: String, action: String)?

    private var shown: [API.Service] {
        services.filter { search.isEmpty || ($0.name + ($0.description ?? "")).localizedCaseInsensitiveContains(search) }
            .sorted { ($0.failed ? 0 : 1, $0.tracked == true ? 0 : 1, $0.name) < ($1.failed ? 0 : 1, $1.tracked == true ? 0 : 1, $1.name) }
    }

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 12) {
                Text(problem ?? (loading ? "Asking \(server)" : "\(services.count) services, \(services.filter(\.failed).count) failed")).font(.system(size: 13, weight: .medium)).foregroundStyle(problem == nil ? Ink.text : Ink.red)
                Spacer()
                TextField("Find a service", text: $search).textFieldStyle(.roundedBorder).frame(width: 220)
            }
            .padding(.horizontal, 16).frame(height: 52)
            Table(shown) {
                TableColumn("Service") { service in
                    HStack(spacing: 10) {
                        Circle().fill(service.failed ? Ink.red : service.activeState == "active" ? Ink.green : Ink.text3.opacity(0.5)).frame(width: 7, height: 7)
                        Text(service.title).font(.system(size: 13.5, weight: .medium)).help(service.name)
                    }
                }
                .width(min: 200, ideal: 280)
                TableColumn("State") { Text($0.failed ? "Failed" : $0.isRunning ? "Running" : "Not running").foregroundStyle($0.failed ? Ink.red : Ink.text2) }.width(90)
                TableColumn("What it is") { Text($0.description ?? "").foregroundStyle(.secondary).lineLimit(1) }
                TableColumn("") { service in
                    Menu {
                        let running = service.activeState == "active"
                        Button("Restart") { asking = (service.name, "restart") }
                        Button(running ? "Stop" : "Start") { asking = (service.name, running ? "stop" : "start") }
                    } label: { Image(systemName: "ellipsis") }
                        .menuStyle(.borderlessButton).menuIndicator(.hidden).fixedSize().accessibilityLabel("Actions for \(service.name)")
                }
                .width(30)
            }
            .scrollContentBackground(.hidden).alternatingRowBackgrounds(.disabled)
        }
        .modifier(Frame())
        .task { await load() }
        .confirmationDialog(asking.map { "\($0.action.capitalized) \($0.unit) on \(server)?" } ?? "", isPresented: Binding(get: { asking != nil }, set: { if !$0 { asking = nil } })) {
            if let asked = asking {
                Button(asked.action.capitalized) {
                    model.attempt("\(asked.unit): \(asked.action) done") {
                        try await model.client?.act(on: asked.unit, server: server, action: asked.action, confirmed: true)
                        await load()
                    }
                }
            }
        }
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
        VStack(spacing: 0) {
            HStack(spacing: 12) {
                Picker("Service", selection: $unit) { ForEach(units, id: \.self) { Text($0).tag($0) } }.labelsHidden().frame(maxWidth: 300)
                Spacer()
                if problem == nil && !unit.isEmpty { Label("Live", systemImage: "dot.radiowaves.left.and.right").font(.system(size: 12.5, weight: .medium)).foregroundStyle(Glow.green) }
            }
            .padding(.horizontal, 16).frame(height: 52)
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 5) {
                    ForEach(lines) { Text($0.text).font(.code(12.5)).foregroundStyle(Glow.text).frame(maxWidth: .infinity, alignment: .leading) }
                }
                .textSelection(.enabled).padding(.horizontal, 18).padding(.vertical, 12)
            }
            .defaultScrollAnchor(.bottom)
            .overlay { if let problem { ContentUnavailableView("No log to show", systemImage: "text.alignleft", description: Text(problem)) } }
        }
        .background(Color(hex: 0x161714))
        .clipShape(RoundedRectangle(cornerRadius: Metrics.panel, style: .continuous))
        .overlay { RoundedRectangle(cornerRadius: Metrics.panel, style: .continuous).strokeBorder(.white.opacity(0.10)) }
        .environment(\.colorScheme, .dark)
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
