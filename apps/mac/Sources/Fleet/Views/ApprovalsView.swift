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
            PageHeader(title: waiting.isEmpty ? "Nothing waits for you" : waiting.count == 1 ? "One request waits for you" : "\(Wording.spelled(waiting.count)) requests wait for you",
                       subtitle: "What your rules hold back until a person has looked at it.")
            ForEach(waiting) { request($0) }
            if !decided.isEmpty {
                VStack(alignment: .leading, spacing: 0) {
                    Text("Decided").font(.heading).padding(.bottom, 10)
                    ForEach(decided.prefix(30)) { approval in
                        HStack(spacing: 14) {
                            Text(approval.server).font(.unit(13, .medium)).frame(width: 130, alignment: .leading)
                            Text("Asked \(model.ago(approval.requested))" + " by \(Wording.who(approval.requestedBy))").font(.system(size: 13)).foregroundStyle(Ink.text2).lineLimit(1).help(approval.command)
                            Spacer()
                            Text(Self.outcome(approval.status)).font(.system(size: 13)).foregroundStyle(approval.status == "failed" ? Ink.red : Ink.text3)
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
                    Text(title(approval)).font(.title)
                    Text("Asked \(model.ago(approval.requested))" + " by \(Wording.who(approval.requestedBy))").foregroundStyle(Ink.text2)
                }
                Spacer()
                Button("Reject") { model.decide(approval, false) }.buttonStyle(.glass)
                Button("Approve and run") { model.decide(approval, true) }.buttonStyle(.glassProminent)
            }
            .controlSize(.large)
            if let task = approval.task, let offer = model.jobs.offer(task) {
                if let about = offer.about { Text(about).font(.reading) }
                // Fleet's own job, unchanged; its conditions cannot make it another one.
                DisclosureGroup("What exactly runs") {
                    VStack(alignment: .leading, spacing: 14) { exactly(approval); conditions(approval) }.padding(.top, 8)
                }
                .font(.system(size: 13))
            } else {
                if approval.ansible == nil {
                    Text("Exactly this would run:").font(.system(size: 13)).foregroundStyle(Ink.text2)
                    exactly(approval)
                }
                conditions(approval)
            }
            if approval.unusualCharacters == true { Label("This command has invisible characters. They are shown as codes.", systemImage: "exclamationmark.triangle.fill").foregroundStyle(Ink.red) }
        }
        .panel(padding: 22)
    }

    private static func outcome(_ status: String) -> String {
        switch status {
        case "executed": "Approved and done"
        case "failed": "Approved, but it failed"
        default: status.capitalized
        }
    }

    private func title(_ approval: API.Approval) -> String {
        guard let run = approval.ansible else {
            guard let task = approval.task, let offer = model.jobs.offer(task) else { return "On \(approval.server)" }
            return task == "restart" ? "Restart \(approval.server)" : "\(offer.title) on \(approval.server)"
        }
        let name = run.playbook.flatMap { $0.split { $0 == "/" || $0 == "\\" }.last }
        return name.map { "Playbook \($0)" } ?? "A playbook run"
    }

    @ViewBuilder private func conditions(_ approval: API.Approval) -> some View {
        if let conditions = approval.conditions, !conditions.isEmpty {
            Grid(alignment: .topLeading, horizontalSpacing: 18, verticalSpacing: 8) {
                ForEach(conditions, id: \.self) { condition in
                    GridRow {
                        Text(condition.label).foregroundStyle(Ink.text2).gridColumnAlignment(.leading)
                        Text(condition.value).font(condition.code == true ? .code(12.5) : .system(size: 13)).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }
                }
            }
            .font(.system(size: 13))
        }
    }

    private func exactly(_ approval: API.Approval) -> some View {
        // Invisible characters could hide what a command does.
        Text(approval.unusualCharacters == true ? approval.command.debugDescription : approval.command).font(.code(13)).lineSpacing(5).foregroundStyle(Glow.text).textSelection(.enabled)
            .frame(maxWidth: .infinity, alignment: .leading).padding(16)
            .background(Color(hex: 0x1A1B18), in: RoundedRectangle(cornerRadius: 11, style: .continuous))
    }
}
