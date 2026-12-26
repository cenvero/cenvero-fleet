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
                                request.send(model) { client, _ in try await client.removeScript(item.name); close() }
                            }
                            Button("Cancel", role: .cancel) {}
                        }
                }
                Spacer()
                Button("Save") {
                    let title = name, source = text
                    request.send(model) { client, _ in try await client.saveScript(title, source); close() }
                }.buttonStyle(model.primary).keyboardShortcut("s").disabled(!ready || name.isEmpty || text.isEmpty)
            }
            Ink.line.frame(height: 1)
            VStack(alignment: .leading) {
                ServerPicker(chosen: $targets)
                Text(model.targets(targets.sorted())).foregroundStyle(Ink.text2)
                Button("Review and run") {
                    model.runner.command = text
                    model.runner.targets = targets
                    model.show(.run)
                }.buttonStyle(.normal).disabled(!ready || text.isEmpty || targets.isEmpty || model.runner.phase == .running)
            }
        }.disabled(request.busy)
        .task {
            guard let item else { ready = true; return }
            name = item.name
            do {
                let loaded = try await model.client?.script(item.name)
                guard let value = loaded?.text ?? item.text else { request.errorText = "No script text available"; return }
                text = value
                ready = true
            } catch { request.errorText = error.localizedDescription }
        }
    }
}
