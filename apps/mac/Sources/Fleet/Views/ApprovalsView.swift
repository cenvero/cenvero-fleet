// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Commands that wait for a yes.
struct ApprovalsView: View {
    @Environment(AppModel.self) private var model

    private var waiting: [API.Approval] { model.approvals.filter { $0.status == "pending" } }
    private var decided: [API.Approval] { model.approvals.filter { $0.status != "pending" } }

    @State private var selected: String?

    var body: some View {
        let items = waiting + decided
        WorkSplit(beside: selected != nil, close: { selected = nil }) {
            Rows(items: items, selection: $selected, width: 690, section: waiting.isEmpty ? nil : decided.first.map { ($0.id, "Decided", decided.count) }) {
                if !items.isEmpty { Head(waiting.isEmpty ? "Decided" : "Waits for you", more: String(waiting.isEmpty ? decided.count : waiting.count)) }
                Columns {
                    Text("Request").column()
                    Text("Asked by").column(150)
                    Color.clear.column(174, end: true)
                }
                if items.isEmpty { Beginning(title: "No requests", text: "Commands that need approval appear here") { EmptyView() } }
            } cells: { item in
                Sign(kind: item.status == "failed" ? .failed : item.status == "pending" ? .warning : item.status == "executed" ? .done : .fine).padding(.trailing, 9)
                Text(title(item)).fontWeight(.medium).column()
                Text(Wording.who(item.requestedBy)).foregroundStyle(Ink.text2).column(150)
                Text(item.status == "pending" ? model.ago(item.requested) : Self.outcome(item.status)).foregroundStyle(item.status == "failed" ? Ink.red : Ink.text3).column(174, end: true).help(model.ago(item.requested))
            }
        } details: {
            if let item = items.first(where: { $0.id == selected }) { request(item) }
        }
        .onChange(of: items.map(\.id), initial: true) { _, ids in
            // Whoever comes here because something waits sees at once what it is.
            if !ids.contains(where: { $0 == selected }) { selected = waiting.first?.id }
        }
    }

    @ViewBuilder private func request(_ item: API.Approval) -> some View {
        Text(title(item)).font(.title)
        // A run of a playbook has its servers among the conditions.
        Text(item.server.hasPrefix("(") ? "A playbook" : model.target(item.server)).foregroundStyle(Ink.text2).padding(.bottom, 14)
        Part(title: "What exactly runs") {
            if let task = item.task, let about = model.jobs.offer(task)?.about { Text(about).padding(.bottom, 6) }
            if let playbook = (item.ansible ?? item.playbook)?.playbook { Text(playbook).font(.code()).textSelection(.enabled) }
            if item.unusualCharacters == true { Text("Invisible characters are shown as codes").foregroundStyle(Ink.amber) }
            Text(verbatim: item.unusualCharacters == true ? item.command.debugDescription : item.command).font(.code()).textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        }
        Part(title: "Conditions") {
            if (item.conditions ?? []).isEmpty { Text("None").foregroundStyle(Ink.text2) }
            ForEach(item.conditions ?? [], id: \.self) { condition in
                Field(title: condition.label) {
                    Text(verbatim: condition.value).font(condition.code == true ? .code() : .reading).textSelection(.enabled)
                }.padding(.bottom, 8)
            }
            if let expiry = item.expires { Fact(name: "Expires", value: expiry.formatted()) }
        }
        if item.status == "pending" {
            HStack(spacing: 6) {
                Button("Approve") { model.decide(item, true) }.buttonStyle(model.primary)
                Button("Reject") { model.decide(item, false) }.buttonStyle(.normal)
            }
        } else { Text(Self.outcome(item.status)) }
    }

    private static func outcome(_ status: String) -> String {
        switch status {
        case "pending": "Waits for you"
        case "executed": "Approved and done"
        case "failed": "Approved, but it failed"
        default: status.capitalized
        }
    }

    private func title(_ approval: API.Approval) -> String {
        guard let run = approval.ansible ?? approval.playbook else {
            guard let task = approval.task, let offer = model.jobs.offer(task) else { return "Run a command on \(approval.server)" }
            return task == "restart" ? "Restart \(approval.server)" : "\(offer.title) on \(approval.server)"
        }
        if let title = run.title, !title.isEmpty { return "Run “\(title)”" }
        let name = run.playbook.flatMap { $0.split { $0 == "/" || $0 == "\\" }.last }
        return name.map { "Run the playbook \($0)" } ?? "Run a playbook"
    }

}
