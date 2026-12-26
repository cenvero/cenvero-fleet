// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Commands that wait for a yes.
struct ApprovalsView: View {
    @Environment(AppModel.self) private var model

    private var waiting: [API.Approval] { model.approvals.filter { $0.status == "pending" } }
    private var decided: [API.Approval] { model.approvals.filter { $0.status != "pending" } }

    var body: some View {
        Page {
            PageHeader(title: waiting.isEmpty ? "Nothing waits for you" : waiting.count == 1 ? "One request waits for you" : "\(AppModel.spelled(waiting.count)) requests wait for you",
                       subtitle: "What your rules hold back until a person has looked at it.")
            ForEach(waiting) { request($0) }
            if !decided.isEmpty {
                VStack(alignment: .leading, spacing: 0) {
                    Text("Decided").font(.heading).padding(.bottom, 10)
                    ForEach(decided.prefix(30)) { approval in
                        HStack(spacing: 14) {
                            Text(approval.server).font(.unit(13, .medium)).frame(width: 130, alignment: .leading)
                            Text("Asked \(model.ago(approval.requested))" + (approval.requestedBy.map { " by \($0)" } ?? "")).font(.system(size: 13)).foregroundStyle(Ink.text2).lineLimit(1).help(approval.command)
                            Spacer()
                            Text(approval.status.capitalized).font(.system(size: 13)).foregroundStyle(approval.status == "failed" ? Ink.red : Ink.text3)
                        }
                        .padding(.vertical, 10)
                        .overlay(alignment: .top) { Ink.line.frame(height: 1) }
                    }
                }
                .panel()
            }
        }
    }

    private func request(_ approval: API.Approval) -> some View {
        VStack(alignment: .leading, spacing: 16) {
            HStack(alignment: .top) {
                VStack(alignment: .leading, spacing: 5) {
                    Text("On \(approval.server)").font(.title)
                    Text("Asked \(model.ago(approval.requested))" + (approval.requestedBy.map { " by \($0)" } ?? "")).foregroundStyle(Ink.text2)
                }
                Spacer()
                Button("Reject") { decide(approval, false) }.buttonStyle(.glass)
                Button("Approve and run") { decide(approval, true) }.buttonStyle(.glassProminent)
            }
            .controlSize(.large)
            if let task = approval.task, let offer = model.jobs.offer(task) {
                VStack(alignment: .leading, spacing: 4) {
                    Text(offer.title).font(.system(size: 16, weight: .semibold))
                    if let about = offer.about { Text(about).font(.reading).foregroundStyle(Ink.text2) }
                }
                DisclosureGroup("What exactly runs") { exactly(approval).padding(.top, 8) }.font(.system(size: 13))
            } else {
                Text("Exactly this would run:").font(.system(size: 13)).foregroundStyle(Ink.text2)
                exactly(approval)
            }
            if approval.unusualCharacters == true { Label("This command has invisible characters. They are shown as codes.", systemImage: "exclamationmark.triangle.fill").foregroundStyle(Ink.red) }
        }
        .panel(padding: 22)
    }

    private func exactly(_ approval: API.Approval) -> some View {
        // Invisible characters could hide what a command does.
        Text(approval.unusualCharacters == true ? approval.command.debugDescription : approval.command).font(.code(13)).lineSpacing(5).foregroundStyle(Glow.text).textSelection(.enabled)
            .frame(maxWidth: .infinity, alignment: .leading).padding(16)
            .background(Color(hex: 0x1A1B18), in: RoundedRectangle(cornerRadius: 11, style: .continuous))
    }

    private func decide(_ approval: API.Approval, _ yes: Bool) {
        model.attempt(yes ? "Approved, it runs now" : "Rejected") { try await model.client?.decide(approval.id, approve: yes) }
    }
}
