// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct HomeView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        Page {
            PageHeader(title: model.headline, subtitle: model.subline)
            ForEach(model.generalInsights) { GeneralInsight(insight: $0) }
            Stage {
                if model.visibleServers.isEmpty { empty } else {
                    Rack(servers: model.visibleServers, insights: model.visibleInsights, open: { model.open($0.name) }, act: model.act)
                }
            }
        }
        .overlay(alignment: .bottom) { if !model.marked.isEmpty { actions.transition(.move(edge: .bottom).combined(with: .opacity)) } }
    }

    /// What can be done with the marked servers.
    private var actions: some View {
        let names = model.marked.sorted(), servers = names.compactMap(model.server), jobs = model.jobs
        return HStack(spacing: 10) {
            Text(names.count == 1 ? names[0] : "\(names.count) servers").font(.system(size: 14, weight: .semibold)).contentTransition(.numericText()).padding(.horizontal, 8)
            if jobs.can("install-updates", servers) { Button { jobs.ask("install-updates", on: names, in: model) } label: { Label("Install updates", systemImage: "arrow.down.circle") } }
            if jobs.can("service", servers) { Button { jobs.ask("service", on: names, with: ["action": "restart"], in: model) } label: { Label("Restart a service", systemImage: "gearshape.2") } }
            if jobs.can("restart", servers) { Button { jobs.ask("restart", on: names, in: model) } label: { Label("Restart", systemImage: "arrow.clockwise") } }
            Menu { ServerActions(names: names) } label: { Image(systemName: "ellipsis") }.menuIndicator(.hidden).fixedSize().accessibilityLabel("More")
            Button { withAnimation(.smooth(duration: 0.2)) { model.marked = [] } } label: { Image(systemName: "xmark") }.accessibilityLabel("Mark none").keyboardShortcut(.cancelAction)
        }
        .buttonStyle(.glass).controlSize(.large).padding(10)
        .glassEffect(.regular, in: Capsule()).shadow(color: .black.opacity(0.3), radius: 24, y: 10).padding(.bottom, 22)
    }

    private var empty: some View {
        HStack(spacing: 44) {
            Computer().frame(width: 190)
            VStack(alignment: .leading, spacing: 14) {
                Text("Your Mac is ready").font(.system(size: 22, weight: .semibold))
                Text("Give Fleet the address of a server you can sign in to. It installs a small agent there, and from then on the server is wired to this Mac.")
                    .font(.system(size: 14.5)).foregroundStyle(Glow.text2).lineSpacing(3).frame(maxWidth: 420, alignment: .leading)
                Button { model.addingServer = true } label: { Text("Add a server").fontWeight(.semibold).foregroundStyle(Glow.onAccent).padding(.horizontal, 10) }
                    .buttonStyle(.glassProminent).tint(Glow.accent).controlSize(.extraLarge).padding(.top, 6)
            }
        }
        .frame(maxWidth: .infinity).padding(.vertical, 96)
    }
}

/// Something about the fleet itself, such as an update or a request.
private struct GeneralInsight: View {
    @Environment(AppModel.self) private var model
    var insight: Insight

    var body: some View {
        HStack(spacing: 14) {
            Image(systemName: insight.kind == .update ? "arrow.down.circle" : insight.kind == .approval ? "person.2" : "info.circle")
                .font(.system(size: 19, weight: .medium)).foregroundStyle(Ink.accent)
            VStack(alignment: .leading, spacing: 2) {
                Text(insight.title).font(.system(size: 14, weight: .semibold))
                if !insight.detail.isEmpty { Text(insight.detail).font(.system(size: 13)).foregroundStyle(Ink.text2) }
            }
            Spacer()
            ForEach(insight.actions, id: \.self) { action in Button(action.title) { model.act(insight, action) }.buttonStyle(.glass) }
        }
        .panel(padding: 16)
    }
}
