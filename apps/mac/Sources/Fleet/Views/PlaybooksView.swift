// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct PlaybooksView: View {
    @Environment(AppModel.self) private var model
    @State private var chosen = "patch-debian.yml"

    var body: some View {
        Page {
            if let playbook = model.playbooks.first(where: { $0.name == chosen }) {
                PageHeader(title: playbook.name, subtitle: "Ran today from 11:41 to 11:57. Three servers finished, one did not come back.") {
                    HStack(spacing: 10) {
                        Button("Edit") {}.buttonStyle(.glass)
                        Button("Try without changes") {}.buttonStyle(.glass)
                        Button { } label: { Label("Run", systemImage: "play.fill") }.buttonStyle(.glassProminent)
                    }
                    .controlSize(.large)
                }
                HStack(alignment: .top, spacing: 16) {
                    VStack(spacing: 16) {
                        Stage { Matrix(playbook: playbook).padding(12) }
                        if let failure = playbook.failure { failed(failure) }
                    }
                    library
                }
            } else {
                PageHeader(title: "Your playbooks, on your servers", subtitle: "Ansible playbooks run through Fleet, with its servers, rules and history.")
                Stage {
                    ContentUnavailableView("No playbooks yet", systemImage: "book.closed", description: Text("This part of Fleet is being built.")).padding(.vertical, 90)
                }
            }
        }
    }

    private func failed(_ failure: String) -> some View {
        VStack(alignment: .leading, spacing: 14) {
            HStack(alignment: .top) {
                VStack(alignment: .leading, spacing: 5) {
                    Text("backup-01 did not come back after its restart").font(.title).foregroundStyle(Ink.red)
                    Text("Its last lines say that the network card ens18 is missing.").foregroundStyle(Ink.text2)
                }
                Spacer()
                Button("See it in Activity") { model.page = .activity }.buttonStyle(.glass)
                Button("Try to reconnect") {}.buttonStyle(.glassProminent)
            }
            .controlSize(.large)
            Text(failure).font(.unit(13)).lineSpacing(5).textSelection(.enabled).foregroundStyle(Ink.text2)
        }
        .panel(padding: 22)
    }

    private var library: some View {
        VStack(alignment: .leading, spacing: 4) {
            Text("Library").font(.heading).padding(.horizontal, 12).padding(.bottom, 6).padding(.top, 4)
            ForEach(model.playbooks) { playbook in
                Button { chosen = playbook.name } label: {
                    VStack(alignment: .leading, spacing: 2) {
                        Text(playbook.name).font(.unit(13, .medium))
                        Text(playbook.status).font(.system(size: 12)).foregroundStyle(playbook.failed ? Ink.red : Ink.text3)
                    }
                    .frame(maxWidth: .infinity, alignment: .leading).padding(.horizontal, 12).padding(.vertical, 9)
                    .background(chosen == playbook.name ? Ink.accent.opacity(0.13) : .clear, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
            }
            Text("Your Ansible playbooks as they are. Fleet brings the servers, the connection and your rules.")
                .font(.system(size: 12)).foregroundStyle(Ink.text3).fixedSize(horizontal: false, vertical: true).padding(12)
        }
        .frame(width: 232)
        .panel(padding: 10)
    }
}

/// Every step on every server.
private struct Matrix: View {
    var playbook: Playbook

    var body: some View {
        Grid(alignment: .leading, horizontalSpacing: 6, verticalSpacing: 6) {
            GridRow {
                Text("Step").foregroundStyle(Glow.text3).padding(.leading, 14)
                ForEach(Array(playbook.servers.enumerated()), id: \.offset) { index, server in
                    Text(server).foregroundStyle(playbook.tasks.contains { $0.marks[index] == .failed } ? Glow.red : Glow.text).padding(.leading, 12)
                }
            }
            .font(.unit(13, .medium)).frame(height: 32)
            ForEach(playbook.tasks) { task in
                GridRow {
                    Text(task.name).font(.system(size: 13.5, weight: .medium)).padding(.leading, 14).frame(maxWidth: .infinity, alignment: .leading)
                    ForEach(Array(task.marks.enumerated()), id: \.offset) { _, mark in MarkCell(mark: mark) }
                }
            }
        }
    }
}

private struct MarkCell: View {
    var mark: Playbook.Mark

    private var look: (symbol: String, text: String, color: Color) {
        switch mark {
        case .ok: ("checkmark", "As it was", Glow.text3)
        case .changed: ("checkmark", "Changed", Glow.accent)
        case .skipped: ("minus", "Skipped", Glow.text3)
        case .failed, .unreachable: ("xmark", "Failed", Glow.red)
        case .running: ("circle.dotted", "Running", Glow.accent)
        case .waiting: ("circle", "Waiting", Glow.text3)
        }
    }

    var body: some View {
        HStack(spacing: 8) {
            Image(systemName: look.symbol).font(.system(size: 11, weight: .bold))
            Text(look.text).font(.system(size: 13))
        }
        .foregroundStyle(look.color).padding(.horizontal, 12)
        .frame(maxWidth: .infinity, minHeight: 42, alignment: .leading)
        .modifier(Plate(alarm: mark == .failed || mark == .unreachable))
    }
}
