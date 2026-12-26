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
                    SectionTitle("Decided")
                    ForEach(decided.prefix(30)) { approval in
                        HStack(spacing: 20) {
                            Light(health: approval.status == "failed" ? .attention : .pending)
                            Text(title(approval)).font(.system(size: 17, weight: .semibold)).lineLimit(1)
                            Text("asked \(model.ago(approval.requested)) by \(Wording.who(approval.requestedBy))").font(.reading).foregroundStyle(Ink.text2).lineLimit(1).help(approval.command)
                            Spacer(minLength: 16)
                            Text(Self.outcome(approval.status)).font(.reading).foregroundStyle(approval.status == "failed" ? Ink.red : Ink.text3)
                        }
                        .frame(height: 58)
                    }
                }
                .padding(.top, 10)
            }
        }
    }

    private func request(_ approval: API.Approval) -> some View {
        VStack(alignment: .leading, spacing: 22) {
            HStack(alignment: .top, spacing: 12) {
                VStack(alignment: .leading, spacing: 6) {
                    Text(title(approval)).font(.title).tracking(-0.45)
                    Text("Asked \(model.ago(approval.requested))" + " by \(Wording.who(approval.requestedBy))").font(.system(size: 16)).foregroundStyle(Ink.text2)
                }
                Spacer()
                Button("Reject") { model.decide(approval, false) }.buttonStyle(.pill(.soft, 46))
                Button("Approve and run") { model.decide(approval, true) }.buttonStyle(.main)
            }
            if let task = approval.task, let offer = model.jobs.offer(task) {
                if let about = offer.about { Text(about).font(.system(size: 17)) }
                // Fleet's own job, unchanged; its conditions cannot make it another one.
                DisclosureGroup("What exactly runs") {
                    VStack(alignment: .leading, spacing: 18) { exactly(approval); conditions(approval) }.padding(.top, 14)
                }
                .font(.reading)
            } else {
                if approval.ansible == nil && approval.playbook == nil {
                    Text("Exactly this would run:").font(.reading).foregroundStyle(Ink.text2)
                    exactly(approval)
                }
                conditions(approval)
            }
            if approval.unusualCharacters == true { Label("This command has invisible characters. They are shown as codes.", systemImage: "exclamationmark.triangle.fill").foregroundStyle(Ink.red) }
        }
        .panel(padding: 34, radius: Metrics.hero)
    }

    private static func outcome(_ status: String) -> String {
        switch status {
        case "executed": "Approved and done"
        case "failed": "Approved, but it failed"
        default: status.capitalized
        }
    }

    private func title(_ approval: API.Approval) -> String {
        guard let run = approval.ansible ?? approval.playbook else {
            guard let task = approval.task, let offer = model.jobs.offer(task) else { return "On \(approval.server)" }
            return task == "restart" ? "Restart \(approval.server)" : "\(offer.title) on \(approval.server)"
        }
        if let title = run.title, !title.isEmpty { return title }
        let name = run.playbook.flatMap { $0.split { $0 == "/" || $0 == "\\" }.last }
        return name.map { "Playbook \($0)" } ?? "A playbook run"
    }

    @ViewBuilder private func conditions(_ approval: API.Approval) -> some View {
        if let conditions = approval.conditions, !conditions.isEmpty {
            Grid(alignment: .topLeading, horizontalSpacing: 28, verticalSpacing: 12) {
                ForEach(conditions, id: \.self) { condition in
                    GridRow {
                        Text(condition.label).foregroundStyle(Ink.text2).gridColumnAlignment(.leading)
                        Text(condition.value).font(condition.code == true ? .code(14) : .reading).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }
                }
            }
            .font(.reading)
        }
    }

    private func exactly(_ approval: API.Approval) -> some View {
        // Invisible characters could hide what a command does.
        Text(approval.unusualCharacters == true ? approval.command.debugDescription : approval.command).font(.code(14)).lineSpacing(6).foregroundStyle(Color(hex: 0xF6F4EC)).textSelection(.enabled)
            .frame(maxWidth: .infinity, alignment: .leading).padding(24)
            .background(Ink.terminal, in: RoundedRectangle(cornerRadius: 18, style: .continuous))
    }
}
