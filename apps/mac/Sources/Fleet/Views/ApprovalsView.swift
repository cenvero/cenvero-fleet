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
    /// The run whose content is on the screen, or can't be had. Nobody approves one before.
    @State private var seen: String?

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
        Text(title(item)).font(.title).padding(.trailing, 26)
        // A run of a playbook has its servers among the conditions.
        Text(item.server.hasPrefix("(") ? "A playbook" : model.target(item.server)).foregroundStyle(Ink.text2).padding(.bottom, 14)
        Part(title: "What exactly runs") {
            if let task = item.task, let about = model.jobs.offer(task)?.about { Text(about).padding(.bottom, 6) }
            if let playbook = (item.ansible ?? item.playbook)?.playbook { Text(playbook).font(.code()).textSelection(.enabled) }
            if item.status == "pending", let run = item.ansible ?? item.playbook { RequestedContent(run: run.runId, isAnsible: item.ansible != nil, seen: $seen).id(run.runId).padding(.top, 8) }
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
                Button("Approve") { model.decide(item, true) }.buttonStyle(model.primary).disabled((item.ansible ?? item.playbook).map { $0.runId != seen } ?? false)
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

/// What a playbook run that waits will do: the text of the playbook and the names of the
/// other files, from the copy that was made when it was requested.
private struct RequestedContent: View {
    @Environment(AppModel.self) private var model
    var run: String
    var isAnsible: Bool
    @Binding var seen: String?
    @State private var content: Ansible.Requested?
    @State private var problem: String?

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            if let content {
                if content.changed {
                    Text(content.changedNote.map { "The playbook’s own folder can’t be compared any more: \($0)" } ?? "There is something else in the playbook’s own folder now. This copy runs, not that").foregroundStyle(Ink.amber).fixedSize(horizontal: false, vertical: true)
                }
                if content.unusualCharacters == true { Text("Invisible characters are shown as codes").foregroundStyle(Ink.amber) }
                Text(verbatim: content.shownPlaybook).font(.code()).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                    .padding(12).frame(maxWidth: .infinity, alignment: .leading).background(Ink.picked, in: .rect(cornerRadius: 7))
                if let files = content.files, !files.isEmpty {
                    let count = files.count + (content.more ?? 0)
                    DisclosureGroup(count == 1 ? "One other file" : "\(count) other files") {
                        VStack(alignment: .leading, spacing: 4) {
                            ForEach(files.prefix(200), id: \.self) { file in
                                HStack(alignment: .firstTextBaseline) {
                                    Text(verbatim: FileNames.shown(file.path)).font(.code()).textSelection(.enabled)
                                    Spacer(minLength: 12)
                                    Text(file.link.map { "Link to \(FileNames.shown($0))" } ?? file.bytes.formatted(.byteCount(style: .file))).foregroundStyle(Ink.text3)
                                }
                            }
                            if count > 200 { Text("\(count - 200) more are in the copy").foregroundStyle(Ink.text3) }
                        }
                        .padding(.top, 6)
                    }
                }
                Button("Show the copy in Finder") { NSWorkspace.shared.activateFileViewerSelecting([URL(filePath: content.folder)]) }.buttonStyle(.quiet).padding(.leading, -10)
            } else if let problem {
                Text(problem).foregroundStyle(Ink.amber).fixedSize(horizontal: false, vertical: true)
            } else { ProgressView().controlSize(.small) }
        }
        .task {
            do {
                if model.isDemo { content = Demo.requested } else if let client = model.client { content = try await (isAnsible ? client.playbookRun(run) : client.bookRun(run)).requested }
                if content == nil { problem = "Nothing was kept of what this request would run, because it was made with an older Fleet. Reject it and have it requested again" }
            } catch { problem = "What this would run can’t be shown: \(error.localizedDescription)" }
            seen = content == nil ? nil : run // only what can be seen can be approved
        }
    }
}
