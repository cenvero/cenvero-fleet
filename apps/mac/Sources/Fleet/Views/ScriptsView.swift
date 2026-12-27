// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct ScriptsView: View {
    @Environment(AppModel.self) private var model
    @Binding var creating: Bool
    @State private var selected: String?

    var body: some View {
        let items = model.features.scripts
        WorkSplit {
            Rows(items: items, selection: $selected, width: 640) {
                Columns {
                    Text("Name").column(200)
                    Text("Title").column()
                    Text("Lines").column(70, end: true)
                    Text("Changed").column(160, end: true)
                }
                if items.isEmpty { Beginning(title: "No scripts", text: "Save commands to run again on the servers you choose") {
                    Button("New script") { model.details = true; creating = true }.buttonStyle(.normal)
                } }
            } cells: { item in
                Text(item.name).font(.code()).column(200)
                Text(item.title ?? "").foregroundStyle(Ink.text2).column()
                Text(item.lines.map(String.init) ?? "–").column(70, end: true)
                Text(item.changed.map { model.ago($0) } ?? "–").foregroundStyle(Ink.text3).column(160, end: true)
            }
        } details: {
            let item = items.first { $0.id == selected }
            if creating || item != nil {
                ScriptEditor(item: creating ? nil : item) { creating = false; selected = nil }.id(creating ? nil : selected)
            }
        }
        .onAppear { if !creating { selected = items.first?.id } }
        .onChange(of: creating) { if creating { selected = nil } }
        .onChange(of: selected) { if selected != nil { creating = false } }
    }
}

private struct ScriptEditor: View {
    @Environment(AppModel.self) private var model
    var item: Feature.Script?
    var close: () -> Void
    @State private var name = ""
    @State private var text = ""
    /// As it was read, to notice what somebody else has changed.
    @State private var before: String?
    @State private var ready = false
    @State private var removing = false
    @State private var targets: Set<String> = []
    @State private var request = WorkRequest()

    var body: some View {
        VStack(alignment: .leading, spacing: 18) {
            HStack {
                Text(item?.title ?? item?.name ?? "New script").font(.title)
                Spacer()
                Button("Close", action: close).buttonStyle(.quiet).keyboardShortcut(.cancelAction)
            }
            if item == nil { TextField("Name", text: $name).typed() }
            else { Text(name).font(.code()).foregroundStyle(Ink.text2) }
            TextEditor(text: $text).codeField("Script text", height: 230).disabled(!ready)
            WorkStatus(request: request)
            HStack(spacing: 10) {
                if let item {
                    Button("Delete…", role: .destructive) { removing = true }.buttonStyle(.danger)
                        .alert("Delete \(item.name)?", isPresented: $removing) {
                            Button("Delete", role: .destructive) {
                                request.send(model) { client, _ in try await client.removeScript(item.name); try await model.features.refresh(["scripts"]); close() }
                            }
                            Button("Cancel", role: .cancel) {}
                        }
                }
                Spacer()
                Button("Save") {
                    let title = name, source = text
                    request.send(model) { client, _ in try await client.saveScript(title, source, before: before); try await model.features.refresh(["scripts"]); before = source }
                }.buttonStyle(model.primary).keyboardShortcut("s").disabled(!ready || name.isEmpty || text.isEmpty)
            }
            Ink.line.frame(height: 1)
            VStack(alignment: .leading) {
                ServerPicker(chosen: $targets)
                Text(model.targets(targets.sorted())).foregroundStyle(Ink.text2)
                Button("Run it there") {
                    let title = name, places = targets.sorted()
                    request.send(model, about: model.targets(places)) { client, confirmed in
                        let id = try await client.runScript(title, on: places, confirmed: confirmed)
                        model.runner.targets = targets
                        model.runner.follow(id, command: title, servers: places, in: model)
                        model.show(.run)
                    }
                }.buttonStyle(.normal).disabled(!ready || item == nil || text != before || targets.isEmpty || model.runner.phase == .running).help(text != before ? "Save it first" : "")
            }
        }.disabled(request.busy)
        .task {
            guard let item else { ready = true; return }
            name = item.name
            do {
                let loaded = try await model.client?.script(item.name)
                guard let value = loaded?.text ?? item.text else { request.errorText = "No script text available"; return }
                text = value
                before = value
                ready = true
            } catch { request.errorText = error.localizedDescription }
        }
    }
}
