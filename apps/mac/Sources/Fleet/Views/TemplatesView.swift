// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct TemplatesView: View {
    @Environment(AppModel.self) private var model
    @State private var selected: String?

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
                if items.isEmpty { Beginning(title: "No templates", text: "Saved sets of services and settings appear here") { EmptyView() } }
            } cells: { item in
                Text(item.name).fontWeight(.medium).column(140)
                Text(item.description ?? "").foregroundStyle(Ink.text2).column()
                Text(item.services.map(String.init) ?? "–").column(90, end: true)
                Text((item.ports ?? []).map(String.init).joined(separator: ", ")).font(.code()).column(120, end: true)
            }
        } details: {
            if let item = items.first(where: { $0.id == selected }) {
                Text(item.name).font(.title)
                Text(item.description ?? "").foregroundStyle(Ink.text2).padding(.bottom, 16)
                Part(title: "Used by") {
                    ForEach(item.usedBy ?? [], id: \.self) { name in
                        Button { model.open(name) } label: { Fact(name: name, value: model.server(name)?.group ?? "") }.buttonStyle(.plain)
                    }
                }
            }
        }.onAppear { selected = items.first?.id }
    }
}
