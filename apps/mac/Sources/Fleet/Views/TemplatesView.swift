// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// How a kind of server is set up: its services, and what its firewall lets in.
struct TemplatesView: View {
    @Environment(AppModel.self) private var model
    @Binding var creating: Bool
    @State private var selected: String?
    @State private var editing = false

    var body: some View {
        let items = model.features.templates
        WorkSplit {
            Rows(items: items, selection: $selected) {
                Columns {
                    Text("Name").column(140)
                    Text("Description").column()
                    Text("Services").column(90, end: true)
                    Text("Ports").column(120, end: true)
                }
                if items.isEmpty {
                    Beginning(title: "No templates", text: "A template says which services and ports a kind of server has, such as a web server. Then a new one is set up like the others") { Button("New template") { model.details = true; creating = true }.buttonStyle(.normal) }
                }
            } cells: { item in
                Text(item.name).fontWeight(.medium).column(140)
                Text(item.description ?? "").foregroundStyle(Ink.text2).column()
                Text(item.services.map(String.init) ?? "–").column(90, end: true)
                Text((item.ports ?? []).map(String.init).joined(separator: ", ")).font(.code()).column(120, end: true)
            }
        } details: {
            if creating { TemplateEditor(name: nil) { creating = false } }
            else if let item = items.first(where: { $0.id == selected }) {
                if editing { TemplateEditor(name: item.name) { editing = false }.id(item.id) } else { TemplateDetails(item: item) { editing = true }.id(item.id) }
            }
        }
        .onAppear { if !creating { selected = items.first?.id } }
        .onChange(of: creating) { if creating { selected = nil; editing = false } }
        .onChange(of: selected) { if selected != nil { creating = false }; editing = false }
    }
}

/// What a template has, and what it would change on a server.
private struct TemplateDetails: View {
    @Environment(AppModel.self) private var model
    var item: Feature.Template
    var edit: () -> Void
    @State private var text: Feature.TemplateText?
    @State private var server = ""
    @State private var plan: Feature.TemplatePlan?
    @State private var problem: String?
    @State private var removing = false
    @State private var request = WorkRequest()

    var body: some View {
        VStack(alignment: .leading, spacing: 5) {
            Text(item.name).font(.title)
            if let about = item.description, !about.isEmpty { Text(about).foregroundStyle(Ink.text2).lineSpacing(2) }
            HStack {
                Button("Change", action: edit).buttonStyle(.normal)
                Button("Delete…") { removing = true }.buttonStyle(.quiet)
                    .alert("Delete \(item.name)?", isPresented: $removing) {
                        Button("Delete", role: .destructive) { model.attempt { try await model.client?.removeTemplate(item.name); try await model.features.refresh(["templates"]) } }
                        Button("Cancel", role: .cancel) {}
                    } message: { Text("Servers that were set up with it stay as they are") }
            }
            .padding(.top, 8)
        }
        if let text {
            Part(title: "What it sets up") {
                ForEach(text.services, id: \.self) { Fact(name: $0.name, about: $0.critical ? "important" : "", value: "service") }
                ForEach(text.ports, id: \.self) { Fact(name: "\($0)", about: KnownPort.name($0), value: "port") }
                ForEach(text.rules, id: \.self) { Fact(name: $0, value: "rule", code: true) }
                if let wall = text.firewall { Fact(name: "Firewall", value: wall ? "on" : "off") }
            }
        }
        Part(title: "Set up a server like this") {
            VStack(alignment: .leading, spacing: 9) {
                Choice("Server", [("", "Choose a server")] + model.servers.map { ($0.name, model.target($0.name)) }, $server)
                if let problem { Text(problem).foregroundStyle(Ink.red).fixedSize(horizontal: false, vertical: true) }
                if let plan {
                    ForEach(plan.steps, id: \.self) { step in HStack(spacing: 9) { Sign(kind: step.state == "same" ? .done : .waiting); Text(step.title).foregroundStyle(step.state == "same" ? Ink.text3 : Ink.text) } }
                    Text(plan.changes == 0 ? "It is like this already" : plan.changes == 1 ? "One thing changes" : "\(plan.changes) things change").foregroundStyle(Ink.text2)
                    Button("Set it up") {
                        let name = item.name, place = server
                        request.send(model) { client, confirmed in try await client.applyTemplate(name, on: place, confirmed: confirmed); model.say("\(place) is set up as \(name)"); await look() }
                    }.buttonStyle(model.primary).disabled(request.busy)
                }
                WorkStatus(request: request)
            }
        }
        if let used = item.usedBy, !used.isEmpty {
            Part(title: "Used by") { ForEach(used, id: \.self) { name in Button { model.open(name) } label: { Fact(name: name, value: model.server(name)?.group ?? "").contentShape(Rectangle()) }.buttonStyle(.plain) } }
        }
        Color.clear.frame(height: 0).task { if model.isDemo { text = DemoFeatures().template } else { text = try? await model.client?.template(item.name) } }.task(id: server) { await look() }
    }

    private func look() async {
        (plan, problem) = (nil, nil)
        guard !server.isEmpty, let client = model.client else { return }
        do { plan = try await client.planTemplate(item.name, on: server) } catch is CancellationError {} catch { if !Task.isCancelled { problem = error.localizedDescription } }
    }
}

private struct TemplateEditor: View {
    @Environment(AppModel.self) private var model
    /// Nil for a new one.
    var name: String?
    var close: () -> Void
    @State private var before: Feature.TemplateText?
    @State private var title = ""
    @State private var about = ""
    @State private var services = ""
    @State private var ports = ""
    @State private var rules = ""
    @State private var wall = 0
    @State private var ready = false
    @State private var request = WorkRequest()

    private var numbers: [Int]? {
        let parts = ports.split { $0 == "," || $0.isWhitespace }.map(String.init), read = parts.compactMap(Int.init).filter { (1...65535).contains($0) }
        return read.count == parts.count ? read : nil
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 13) {
            Text(name.map { "Change \($0)" } ?? "New template").font(.title)
            if name == nil { Field(title: "Name") { TextField("Name", text: $title, prompt: Text("web-server")).typed() } }
            Field(title: "What it is for") { TextField("What it is for", text: $about, prompt: Text("Web servers of the shop")).typed() }
            Field(title: "Services, with commas") { TextField("Services", text: $services, prompt: Text(verbatim: "nginx, php-fpm")).font(.code()).typed() }
            Field(title: "Ports the firewall lets in") { TextField("Ports", text: $ports, prompt: Text(verbatim: "80, 443")).font(.code()).typed() }
            if numbers == nil { Text("Ports are numbers from 1 to 65535").foregroundStyle(Ink.amber) }
            Field(title: "Firewall") { Choice("Firewall", [(0, "Leave it as it is"), (1, "Switch it on"), (2, "Switch it off")], $wall) }
            Field(title: "More rules, one per line") { TextEditor(text: $rules).codeField("More rules", height: 70) }
            WorkStatus(request: request)
            HStack {
                Button("Save") { save() }.buttonStyle(model.primary).keyboardShortcut("s").disabled(!ready || numbers == nil || name == nil && title.trimmingCharacters(in: .whitespaces).isEmpty || request.busy)
                Button("Cancel", action: close).buttonStyle(.quiet).keyboardShortcut(.cancelAction)
            }
        }
        .task {
            guard let name else { ready = true; return }
            do {
                before = model.isDemo ? DemoFeatures().template : try await model.client?.template(name)
                guard let before else { return }
                about = before.description ?? ""; services = before.services.map(\.name).joined(separator: ", "); ports = before.ports.map(String.init).joined(separator: ", ")
                rules = before.rules.joined(separator: "\n"); wall = before.firewall.map { $0 ? 1 : 2 } ?? 0
                ready = true
            } catch { request.errorText = error.localizedDescription }
        }
    }

    private func save() {
        // What cannot be said here, such as where a service writes its log, stays.
        let known = Dictionary((before?.services ?? []).map { ($0.name, $0) }, uniquingKeysWith: { a, _ in a })
        let names = services.split(separator: ",").map { $0.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty }
        let text = Feature.TemplateText(name: name ?? title.trimmingCharacters(in: .whitespaces), description: about.isEmpty ? nil : about, services: names.map { known[$0] ?? .init(name: $0) }, ports: numbers ?? [],
                                        rules: rules.split(separator: "\n").map { $0.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty }, firewall: wall == 0 ? nil : wall == 1)
        request.send(model) { client, _ in
            try await client.saveTemplate(text, before: before)
            try await model.features.refresh(["templates"])
            close()
        }
    }
}
