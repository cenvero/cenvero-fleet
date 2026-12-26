// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct PlaybooksView: View {
    @Environment(AppModel.self) private var model
    @State private var picking = false
    @State private var looking: Spot?

    /// One task on one server.
    struct Spot: Identifiable, Equatable { var id: String { "\(task) \(server)" }; var task: Int; var server: String }

    var body: some View {
        let books = model.playbooks
        Page {
            if !model.isDemo && model.hello?.features.contains("ansible") == false {
                PageHeader(title: "Playbooks need a newer Fleet", subtitle: "Update the Fleet controller on this Mac, and they show up here.")
            } else if let status = books.status, !status.ready {
                PageHeader(title: status.supported ? "Playbooks need Ansible" : "Playbooks don’t run on this computer", subtitle: "Fleet brings the servers, the connection and your rules. Ansible does the work.")
                InstallAnsible(status: status)
            } else if books.library.playbooks.isEmpty {
                PageHeader(title: "Bring your playbooks", subtitle: "Choose the folder they are in. They stay where they are, and as they are.")
                empty
            } else {
                PageHeader(title: books.playbook?.name ?? "", subtitle: story) { controls }
                HStack(alignment: .top, spacing: 16) {
                    VStack(spacing: 16) {
                        targets
                        if let run = books.run { result(run) } else { never }
                    }
                    LibraryPanel(picking: $picking)
                }
            }
        }
        // Installed or changed outside of the app, or servers were added.
        .task(id: model.servers.count) { try? await books.refresh(["ansible.status"]) }
        .fileImporter(isPresented: $picking, allowedContentTypes: [.folder]) { if case .success(let folder) = $0 { books.add(folder, in: model) } }
        .confirmationDialog(books.question?.text ?? "", isPresented: Binding(get: { books.question != nil }, set: { if !$0 { books.question = nil } })) {
            if let question = books.question { Button("Run it") { books.start(question.request, in: model) } }
        }
    }

    /// How the last run went, in a sentence.
    private var story: String {
        guard let run = model.playbooks.run else { return "Not run yet" }
        let kind = run.check ? "Trial run" : "Run", when = model.ago(run.createdAt)
        let bad = run.recap.filter { ["failed", "unreachable"].contains($0.status) }.count
        return switch run.state {
        case "running": run.currentTask.map { "Now: \($0)" } ?? "\(kind) in progress"
        case "waiting": "Waits for approval"
        case "succeeded": run.recap.contains { $0.changed > 0 } ? "\(kind) \(when). Everything worked." : "\(kind) \(when). Nothing had to change."
        case "failed": "\(kind) \(when). \(run.servers.count - bad) of \(run.servers.count) servers finished."
        case "canceled": "\(kind) \(when), stopped"
        default: run.error ?? "\(kind) \(when) did not work"
        }
    }

    @ViewBuilder private var controls: some View {
        let books = model.playbooks
        HStack(spacing: 10) {
            if books.run?.state == "running" {
                Button("Stop") { books.stop(in: model) }.buttonStyle(.glass)
            } else {
                Button("Try without changes") { books.start(trial: true, in: model) }.buttonStyle(.glass)
                Button { books.start(trial: false, in: model) } label: { Label("Run", systemImage: "play.fill") }.buttonStyle(.glassProminent)
            }
        }
        .controlSize(.large).disabled(books.targets.isEmpty)
    }

    private var targets: some View {
        @Bindable var books = model.playbooks
        return HStack(spacing: 14) {
            Text("On").foregroundStyle(Ink.text3)
            Menu(books.targets.count == 1 ? books.targets.first! : "\(books.targets.count) servers") {
                Button("All") { books.targets = Set(model.servers.map(\.name)) }
                Button("None") { books.targets = [] }
                Divider()
                ForEach(model.servers) { server in
                    Toggle(server.name, isOn: Binding(get: { books.targets.contains(server.name) }, set: { if $0 { books.targets.insert(server.name) } else { books.targets.remove(server.name) } }))
                }
            }
            .fixedSize()
            if let hosts = books.playbook?.plays.map(\.hosts).filter({ !$0.isEmpty }), !hosts.isEmpty {
                Text("It is written for \(Set(hosts).sorted().joined(separator: ", "))").font(.system(size: 13)).foregroundStyle(Ink.text3).lineLimit(1)
            }
            Spacer()
            Toggle("As root", isOn: $books.asRoot).toggleStyle(.switch).controlSize(.small)
        }
        .font(.system(size: 13, weight: .medium)).panel(padding: 14)
    }

    private var never: some View {
        Stage { ContentUnavailableView("Not run yet", systemImage: "play.circle", description: Text("Try it without changes first. You see what it would do on every server.")).padding(.vertical, 70) }
    }

    private var empty: some View {
        Stage {
            VStack(spacing: 18) {
                Image(systemName: "book.closed").font(.system(size: 42, weight: .light)).foregroundStyle(Glow.accent)
                Button { picking = true } label: { Text("Choose a folder").fontWeight(.semibold).foregroundStyle(Glow.onAccent).padding(.horizontal, 10) }.buttonStyle(.glassProminent).tint(Glow.accent).controlSize(.extraLarge)
            }
            .frame(maxWidth: .infinity).padding(.vertical, 100)
        }
    }

    @ViewBuilder private func result(_ run: Ansible.Run) -> some View {
        if run.state == "waiting" { Waiting(run: run) }
        if !run.tasks.isEmpty { Stage { Matrix(run: run, looking: $looking).padding(12) } }
        let spot = looking ?? firstProblem(run)
        if let spot, let task = run.tasks.first(where: { $0.id == spot.task }), let result = task.results?.first(where: { $0.server == spot.server }) {
            ResultPanel(task: task, result: result) { looking = nil }
        } else if let error = run.error { Text(error).font(.unit(13)).foregroundStyle(Ink.red).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading).panel() }
    }

    private func firstProblem(_ run: Ansible.Run) -> Spot? {
        for task in run.tasks { if let bad = task.results?.first(where: { ["failed", "unreachable"].contains($0.status) && $0.ignored != true }) { return Spot(task: task.id, server: bad.server) } }
        return nil
    }
}

private struct InstallAnsible: View {
    @Environment(AppModel.self) private var model
    var status: Ansible.Status

    var body: some View {
        Stage {
            VStack(alignment: .leading, spacing: 18) {
                if status.install.state == "running" {
                    HStack(spacing: 12) { ProgressView().controlSize(.small); Text("Installing Ansible").font(.system(size: 18, weight: .semibold)) }
                    ScrollView { Text(status.install.log.joined(separator: "\n")).font(.unit(12)).foregroundStyle(Glow.text2).frame(maxWidth: .infinity, alignment: .leading) }.defaultScrollAnchor(.bottom).frame(height: 180)
                } else {
                    ForEach(status.checks) { check in
                        let words = check.words(installable: status.installable)
                        HStack(alignment: .firstTextBaseline, spacing: 12) {
                            Image(systemName: check.ok ? "checkmark.circle.fill" : "circle").foregroundStyle(check.ok ? Glow.green : Glow.text3)
                            VStack(alignment: .leading, spacing: 3) {
                                Text(words.title).font(.system(size: 14, weight: .medium))
                                if let more = words.more { Text(more).font(.system(size: 13)).foregroundStyle(Glow.text2).textSelection(.enabled) }
                            }
                        }
                    }
                    if let error = status.install.error { Text(error).font(.system(size: 13)).foregroundStyle(Glow.red).textSelection(.enabled) }
                    if status.supported && status.installable {
                        HStack(spacing: 16) {
                            Button { model.playbooks.install(in: model) } label: { Text("Install Ansible").fontWeight(.semibold).foregroundStyle(Glow.onAccent).padding(.horizontal, 10) }.buttonStyle(.glassProminent).tint(Glow.accent).controlSize(.extraLarge)
                            Text("From its makers at pypi.org, into a folder of its own. Nothing else on this Mac changes.").font(.system(size: 13)).foregroundStyle(Glow.text3)
                        }
                        .padding(.top, 6)
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading).padding(30)
        }
        Text("Ansible is a trademark of Red Hat, Inc. Fleet is not affiliated with it.").font(.system(size: 12)).foregroundStyle(Ink.text3)
    }
}

private struct LibraryPanel: View {
    @Environment(AppModel.self) private var model
    @Binding var picking: Bool

    var body: some View {
        let books = model.playbooks
        VStack(alignment: .leading, spacing: 4) {
            ForEach(books.library.folders) { folder in
                Text(folder.name).font(.heading).padding(.horizontal, 12).padding(.bottom, 4).padding(.top, 6).help(folder.path)
                    .contextMenu { Button("Remove from the library") { model.attempt { try await model.client?.removeLibrary(folder.path); try await books.refresh(["ansible.library"]) } } }
                if let error = folder.error { Text(error).font(.system(size: 12)).foregroundStyle(Ink.red).padding(.horizontal, 12) }
                ForEach(folder.playbooks) { row($0, books) }
            }
            Button { picking = true } label: { Label("Add a folder", systemImage: "plus").font(.system(size: 13)) }.buttonStyle(.plain).foregroundStyle(Ink.accent).padding(12)
        }
        .frame(width: 232).panel(padding: 10)
    }

    private func row(_ playbook: Ansible.Library.Entry, _ books: PlaybookModel) -> some View {
        let on = books.chosen == playbook.path, bad = ["failed", "error"].contains(playbook.lastRun?.state)
        return Button { books.choose(playbook.path, in: model) } label: {
            VStack(alignment: .leading, spacing: 2) {
                Text(playbook.name).font(.unit(13, .medium)).lineLimit(1)
                Text(playbook.lastRun.map { (bad ? "Failed " : $0.check ? "Tried " : "Ran ") + model.ago($0.createdAt) } ?? "Not run yet").font(.system(size: 12)).foregroundStyle(bad ? Ink.red : Ink.text3)
            }
            .frame(maxWidth: .infinity, alignment: .leading).padding(.horizontal, 12).padding(.vertical, 9)
            .background(on ? Ink.accent.opacity(0.13) : .clear, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain).accessibilityAddTraits(on ? .isSelected : [])
    }
}

/// Every task on every server. With many servers the cells shrink to signs.
private struct Matrix: View {
    var run: Ansible.Run
    @Binding var looking: PlaybooksView.Spot?

    var body: some View {
        // Few servers share the width; many get narrow columns that scroll.
        ViewThatFits(in: .horizontal) { table(true); ScrollView(.horizontal) { table(false) } }
    }

    // Rows and not a Grid, which gives all columns equal shares and then lets the
    // wider first one run over the edge.
    private func table(_ wide: Bool) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(alignment: .bottom, spacing: 6) {
                Text("Task").foregroundStyle(Glow.text3).padding(.leading, 14).frame(width: wide ? 196 : 260, alignment: .leading)
                ForEach(run.servers, id: \.self) { server in
                    let bad = run.tasks.contains { $0.results?.contains { $0.server == server && ["failed", "unreachable"].contains($0.status) && $0.ignored != true } == true }
                    Text(server).foregroundStyle(bad ? Glow.red : Glow.text).lineLimit(1).truncationMode(.middle).padding(.leading, wide ? 12 : 0).fixedSize(horizontal: !wide, vertical: false)
                        .modifier(Column(wide: wide, alignment: .leading)).help(server)
                        .rotationEffect(wide ? .zero : .degrees(-50), anchor: .bottomLeading)
                }
            }
            .font(.unit(13, .medium)).frame(height: wide ? 32 : 84, alignment: .bottom)
            ForEach(run.tasks) { task in
                HStack(spacing: 6) {
                    Text(task.name.isEmpty ? task.action ?? "Task" : task.name).font(.system(size: 13.5, weight: .medium)).lineLimit(2).padding(.leading, 14)
                        .frame(width: wide ? 196 : 260, alignment: .leading)
                    ForEach(run.servers, id: \.self) { server in
                        let status = task.results?.first { $0.server == server }?.status ?? (run.isOver ? "none" : task.id == run.tasks.last?.id ? "running" : "none")
                        Button { looking = .init(task: task.id, server: server) } label: { Cell(status: status, wide: wide, chosen: looking == .init(task: task.id, server: server)) }
                            .buttonStyle(.plain).accessibilityLabel("\(task.name) on \(server): \(status)")
                    }
                }
            }
        }
    }

    /// The same width in every row.
    private struct Column: ViewModifier {
        var wide: Bool
        var alignment: Alignment
        func body(content: Content) -> some View {
            if wide { content.frame(minWidth: 108, idealWidth: 108, maxWidth: .infinity, alignment: alignment) } else { content.frame(width: 40, alignment: alignment) }
        }
    }

    private struct Cell: View {
        var status: String
        var wide, chosen: Bool

        private var look: (symbol: String, text: String, color: Color) {
            switch status {
            case "ok": ("checkmark", "As it was", Glow.text3)
            case "changed": ("checkmark", "Changed", Glow.accent)
            case "skipped": ("minus", "Skipped", Glow.text3)
            case "failed": ("xmark", "Failed", Glow.red)
            case "unreachable": ("bolt.slash.fill", "No answer", Glow.red)
            case "running": ("ellipsis", "Running", Glow.accent)
            default: ("circle.fill", "", Glow.text3.opacity(0.25))
            }
        }

        var body: some View {
            HStack(spacing: 8) {
                Image(systemName: look.symbol).font(.system(size: status == "none" ? 4 : 11, weight: .bold)).symbolEffect(.variableColor.iterative, isActive: status == "running")
                if wide && !look.text.isEmpty { Text(look.text).font(.system(size: 13)).lineLimit(1) }
            }
            .foregroundStyle(look.color).padding(.horizontal, wide ? 12 : 0)
            .frame(minHeight: 42).modifier(Column(wide: wide, alignment: wide ? .leading : .center))
            .modifier(Plate(alarm: ["failed", "unreachable"].contains(status), lifted: chosen))
            .contentShape(Rectangle())
        }
    }
}

/// What one task did on one server.
private struct ResultPanel: View {
    @Environment(AppModel.self) private var model
    var task: Ansible.Task
    var result: Ansible.Result
    var close: () -> Void

    var body: some View {
        let bad = ["failed", "unreachable"].contains(result.status)
        VStack(alignment: .leading, spacing: 14) {
            HStack(alignment: .top) {
                VStack(alignment: .leading, spacing: 5) {
                    Text(bad ? "\(result.server) failed at “\(task.name)”" : "“\(task.name)” on \(result.server)").font(.title).foregroundStyle(bad ? Ink.red : Ink.text)
                    if let message = result.message { Text(message).foregroundStyle(Ink.text2).textSelection(.enabled) }
                }
                Spacer()
                Button("See it in Activity") { model.show(.activity) }.buttonStyle(.glass)
                if result.status == "unreachable" { Button("Try to reconnect") { model.reconnect(result.server) }.buttonStyle(.glassProminent) } else { Button("Open \(result.server)") { model.open(result.server) }.buttonStyle(.glass) }
            }
            .controlSize(.large)
            if result.hidden == true { Label("The playbook keeps this result secret.", systemImage: "eye.slash").foregroundStyle(Ink.text3) }
            if let diff = result.diff { Difference(text: diff) }
            ForEach([result.stdout, result.stderr].compactMap(\.self).filter { !$0.isEmpty }, id: \.self) { text in
                ScrollView { Text(text).font(.unit(12.5)).lineSpacing(4).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading) }.frame(maxHeight: 220).fixedSize(horizontal: false, vertical: true)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading).panel(padding: 22)
    }
}

private struct Difference: View {
    var text: String
    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(Array(text.split(separator: "\n", omittingEmptySubsequences: false).prefix(200).enumerated()), id: \.offset) { _, line in
                let added = line.hasPrefix("+") && !line.hasPrefix("+++"), removed = line.hasPrefix("-") && !line.hasPrefix("---")
                Text(line.isEmpty ? " " : String(line)).font(.unit(12.5)).foregroundStyle(added ? Glow.green : removed ? Glow.red : Glow.text2)
                    .frame(maxWidth: .infinity, alignment: .leading).padding(.horizontal, 14).padding(.vertical, 2)
                    .background(added ? Glow.green.opacity(0.10) : removed ? Glow.red.opacity(0.10) : .clear)
            }
        }
        .padding(.vertical, 10).textSelection(.enabled)
        .background(Color(hex: 0x1A1B18), in: RoundedRectangle(cornerRadius: 11, style: .continuous)).environment(\.colorScheme, .dark)
    }
}

private struct Waiting: View {
    @Environment(AppModel.self) private var model
    var run: Ansible.Run

    var body: some View {
        HStack(alignment: .top, spacing: 14) {
            Image(systemName: "person.2").font(.system(size: 19, weight: .medium)).foregroundStyle(Ink.accent)
            VStack(alignment: .leading, spacing: 4) {
                Text("This run waits for a yes").font(.system(size: 15, weight: .semibold))
                Text("\(run.requestedBy ?? "Someone") wants to run it on \(run.servers.joined(separator: ", ")). If the playbook changes before that, the yes no longer counts.").foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true)
            }
            Spacer()
            Button("Reject") { model.attempt("Rejected") { try await model.client?.decidePlaybook(run.id, approve: false) } }.buttonStyle(.glass)
            Button("Approve and run") { model.attempt { try await model.client?.decidePlaybook(run.id, approve: true); model.playbooks.open(run.id, in: model) } }.buttonStyle(.glassProminent)
        }
        .controlSize(.large).panel()
    }
}
