// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Work that is written down once and done on many servers: Fleet's own
/// playbooks and those of Ansible, side by side.
struct PlaybooksView: View {
    @Environment(AppModel.self) private var model
    @State private var picking = false

    var body: some View {
        @Bindable var model = model
        let books = model.playbooks, both = model.bothKinds, kind = model.kind
        Page {
            if kind == .fleet, model.books.draft != nil { BookEditor() }
            else if kind == .fleet, let book = model.books.book { FleetBook(book: book) }
            else if kind == .ansible, let playbook = books.playbook { AnsibleBook(playbook: playbook) } else {
                PageHeader(title: "Playbooks", subtitle: "Work that you write down once and do on as many servers as you like.") {
                    if both { Switcher(options: [(AppModel.Kind.fleet, "Fleet"), (AppModel.Kind.ansible, "Ansible")], chosen: $model.remembered) }
                }
                if kind == .ansible { ansible } else { FleetBooks() }
            }
        }
        // Installed or changed outside of the app, or servers were added.
        .task(id: model.servers.count) { try? await books.refresh(["ansible.status"]) }
        .fileImporter(isPresented: $picking, allowedContentTypes: [.folder]) { if case .success(let folder) = $0 { books.add(folder, in: model) } }
    }

    @ViewBuilder private var ansible: some View {
        let books = model.playbooks
        if !model.isDemo && model.hello?.features.contains("ansible") == false {
            Text("Ansible’s playbooks need a newer Fleet. Update the Fleet controller on this Mac, and they show up here.").font(.system(size: 17)).foregroundStyle(Ink.text2)
        } else if let status = books.status, !status.ready {
            InstallAnsible(status: status)
        } else if books.library.playbooks.isEmpty {
            Beginning(symbol: "folder", text: "Choose the folder your playbooks are in. They stay where they are, and as they are.") { Button("Choose a folder") { picking = true }.buttonStyle(.pill(.main, 52)) }
        } else {
            ForEach(books.library.folders) { folder in
                VStack(alignment: .leading, spacing: 0) {
                    SectionTitle(folder.name, more: folder.error ?? "").help(folder.path)
                        .contextMenu { Button("Remove from the library") { model.attempt { try await model.client?.removeLibrary(folder.path); try await books.refresh(["ansible.library"]) } } }
                    Gallery {
                        ForEach(folder.playbooks) { playbook in
                            let bad = ["failed", "error"].contains(playbook.lastRun?.state)
                            BookCard(symbols: ["book.closed"], title: playbook.name, about: Self.about(playbook), last: playbook.lastRun.map { (bad ? "Failed " : $0.check ? "Tried " : "Ran ") + model.ago($0.createdAt) } ?? "Not run yet", trouble: bad) { books.choose(playbook.path, in: model) }
                        }
                        if folder.id == books.library.folders.last?.id { NewCard(title: "Add a folder") { picking = true } }
                    }
                }
            }
        }
    }

    private static func about(_ playbook: Ansible.Library.Entry) -> String {
        let hosts = Set(playbook.plays.map(\.hosts)).subtracting([""]).sorted()
        return hosts.isEmpty ? "" : hosts == ["all"] ? "Written for all servers" : "Written for \(hosts.joined(separator: ", "))"
    }
}

/// Cards next to each other, as many as fit.
struct Gallery<Content: View>: View {
    @ViewBuilder var content: Content
    var body: some View { LazyVGrid(columns: [GridItem(.adaptive(minimum: 290), spacing: 24, alignment: .top)], alignment: .leading, spacing: 24) { content } }
}

/// A playbook to open: what it does, and how it went last.
struct BookCard: View {
    var symbols: [String]
    var title, about, last: String
    var trouble = false
    var open: () -> Void
    @State private var hovering = false

    var body: some View {
        Button(action: open) {
            VStack(alignment: .leading, spacing: 0) {
                HStack(spacing: 8) { ForEach(Array(symbols.prefix(5).enumerated()), id: \.offset) { StepSign(symbol: $0.element, size: 40) } }
                Text(title).font(.system(size: 22, weight: .semibold)).tracking(-0.4).lineLimit(1).truncationMode(.middle).padding(.top, 24)
                Text(about).font(.system(size: 15.5)).foregroundStyle(Ink.text2).lineSpacing(3).lineLimit(2).multilineTextAlignment(.leading).padding(.top, 8)
                Spacer(minLength: 16)
                Text(last).font(.quiet).foregroundStyle(trouble ? Ink.red : Ink.text3).lineLimit(1)
            }
            .frame(maxWidth: .infinity, alignment: .leading).frame(height: 204).panel(padding: 30, radius: 28, lifted: hovering)
            .offset(y: hovering ? -2 : 0).contentShape(RoundedRectangle(cornerRadius: 28, style: .continuous))
        }
        .buttonStyle(.plain).onHover { hovering = $0 }.animation(.smooth(duration: 0.2), value: hovering)
    }
}

struct NewCard: View {
    var title: String
    var action: () -> Void
    @State private var hovering = false

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: 28, style: .continuous)
        Button(action: action) {
            VStack(spacing: 16) {
                Image(systemName: "plus").font(.system(size: 26, weight: .light))
                Text(title).font(.system(size: 18, weight: .semibold))
            }
            .foregroundStyle(hovering ? Ink.text : Ink.text2).frame(maxWidth: .infinity).frame(height: 264)
            .overlay { shape.strokeBorder(Ink.text.opacity(hovering ? 0.35 : 0.18), style: StrokeStyle(lineWidth: 1.5, dash: [5, 6])) }.contentShape(shape)
        }
        .buttonStyle(.plain).onHover { hovering = $0 }.animation(.smooth(duration: 0.2), value: hovering)
    }
}

/// The sign for a kind of step.
struct StepSign: View {
    var symbol: String
    var size: CGFloat = 56
    var tint = Ink.accent
    var body: some View {
        Image(systemName: symbol).font(.system(size: size * 0.4, weight: .regular)).foregroundStyle(tint)
            .frame(width: size, height: size).background(tint.opacity(0.13), in: RoundedRectangle(cornerRadius: size * 0.34, style: .continuous)).accessibilityHidden(true)
    }
}

/// One of Ansible's playbooks: where it runs, and how it went.
private struct AnsibleBook: View {
    @Environment(AppModel.self) private var model
    var playbook: Ansible.Library.Entry

    var body: some View {
        @Bindable var books = model.playbooks
        PageHeader(title: playbook.name, subtitle: books.run.map { RunWords.story($0, model.ago($0.createdAt)) } ?? "Not run yet") {
            if books.run?.state == "running" {
                Button("Stop") { books.stop(in: model) }.buttonStyle(.pill(.soft, 46))
            } else {
                Button("Try without changes") { books.start(trial: true, in: model) }.buttonStyle(.pill(.soft, 46)).disabled(books.targets.isEmpty)
                Button { books.start(trial: false, in: model) } label: { Label("Run", systemImage: "play.fill") }.buttonStyle(.main).disabled(books.targets.isEmpty)
            }
        }
        .confirmationDialog(books.question?.text ?? "", isPresented: Binding(get: { books.question != nil }, set: { if !$0 { books.question = nil } })) {
            if let question = books.question { Button("Run it") { books.start(question.request, in: model) } }
        }
        HStack(spacing: 18) {
            ServerPicker(chosen: $books.targets)
            Text(PlaybooksWords.hosts(playbook)).font(.reading).foregroundStyle(Ink.text3).lineLimit(1)
            Spacer()
            Toggle("As root", isOn: $books.asRoot).toggleStyle(.switch).font(.system(size: 16, weight: .medium))
        }
        if let run = books.run { RunResults(run: run) } else {
            Text("Try it without changes first. You see what it would do on every server.").font(.system(size: 17)).foregroundStyle(Ink.text2)
        }
    }
}

private enum PlaybooksWords {
    static func hosts(_ playbook: Ansible.Library.Entry) -> String {
        let hosts = Set(playbook.plays.map(\.hosts)).subtracting([""]).sorted()
        return hosts.isEmpty ? "" : "It is written for \(hosts.joined(separator: ", "))"
    }
}

/// How a run went, in a sentence.
enum RunWords {
    static func story(_ run: Ansible.Run, _ when: String) -> String {
        let kind = run.check ? "Trial run" : "Run"
        let bad = run.recap.filter { ["failed", "unreachable"].contains($0.status) }.count
        return switch run.state {
        case "running": run.currentTask.map { "Now: \($0)" } ?? "\(kind) in progress"
        case "waiting": "Waits for approval"
        case "interrupted": "\(kind) \(when), broken off when Fleet stopped"
        case "asking": "Waits for your answer"
        case "succeeded": run.recap.contains { $0.changed > 0 } ? "\(kind) \(when). Everything worked." : "\(kind) \(when). Nothing had to change."
        case "failed": "\(kind) \(when). " + (run.servers.count == 1 ? "It failed on \(run.servers[0])." : "\(run.servers.count - bad) of \(run.servers.count) servers finished.")
            + (run.tasks.contains { $0.results?.contains { $0.undo?.status == "undone" } == true } ? " What had been done was taken back." : "")
        case "canceled": run.error ?? "\(kind) \(when), stopped"
        default: run.error ?? "\(kind) \(when) did not work"
        }
    }
}

/// Every step on every server, and what one of them did.
struct RunResults: View {
    var run: Ansible.Run
    @State private var looking: Spot?

    /// One step on one server.
    struct Spot: Equatable { var task: Int; var server: String }

    var body: some View {
        VStack(alignment: .leading, spacing: 44) {
            if run.state == "waiting" { Waiting(run: run) }
            if !run.tasks.isEmpty { Matrix(run: run, looking: $looking) }
            let spot = looking ?? firstProblem
            if let spot, let task = run.tasks.first(where: { $0.id == spot.task }), let result = task.results?.first(where: { $0.server == spot.server }) {
                ResultPanel(task: task, result: result)
            } else if let error = run.error { Text(error).font(.system(size: 17)).foregroundStyle(Ink.red).textSelection(.enabled) }
        }
    }

    private var firstProblem: Spot? {
        for task in run.tasks { if let bad = task.results?.first(where: { ["failed", "unreachable"].contains($0.status) && $0.ignored != true }) { return Spot(task: task.id, server: bad.server) } }
        return nil
    }
}

/// The table itself: signs and words on the ground, no boxes. With many servers
/// only the signs are left.
private struct Matrix: View {
    var run: Ansible.Run
    @Binding var looking: RunResults.Spot?

    var body: some View {
        // Few servers share the width; many get narrow columns that scroll.
        ViewThatFits(in: .horizontal) { table(true); ScrollView(.horizontal) { table(false) } }
    }

    // Rows and not a Grid, which gives all columns equal shares and then lets the
    // wider first one run over the edge.
    private func table(_ wide: Bool) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(alignment: .bottom, spacing: 8) {
                Color.clear.frame(width: 280, height: 1)
                ForEach(run.servers, id: \.self) { server in
                    let bad = run.tasks.contains { $0.results?.contains { $0.server == server && ["failed", "unreachable"].contains($0.status) && $0.ignored != true } == true }
                    Text(server).foregroundStyle(bad ? Ink.red : Ink.text).lineLimit(1).truncationMode(.middle).padding(.leading, wide ? 14 : 0).fixedSize(horizontal: !wide, vertical: false)
                        .modifier(Column(wide: wide, alignment: .leading)).help(server)
                        .rotationEffect(wide ? .zero : .degrees(-50), anchor: .bottomLeading)
                }
            }
            .font(.unit(16, .semibold)).frame(height: wide ? 34 : 100, alignment: .bottom).padding(.bottom, 10)
            ForEach(run.tasks) { task in
                HStack(spacing: 8) {
                    Text(task.name.isEmpty ? task.action ?? "Step" : task.name).font(.system(size: 17, weight: .medium)).lineLimit(2).frame(width: 280, alignment: .leading)
                    ForEach(run.servers, id: \.self) { server in
                        let status = Self.status(task, server, run)
                        Button { looking = .init(task: task.id, server: server) } label: { Cell(status: status, wide: wide, chosen: looking == .init(task: task.id, server: server)) }
                            .buttonStyle(.plain).disabled(status == "none").accessibilityLabel("\(task.name) on \(server): \(status)")
                    }
                }
                .frame(minHeight: 60)
                if task.id != run.tasks.last?.id { Ink.line.frame(height: 1) }
            }
        }
    }

    /// Fleet's own playbooks say when a step begins somewhere. Ansible does not:
    /// there its newest task is the one that is worked on.
    private static func status(_ task: Ansible.Task, _ server: String, _ run: Ansible.Run) -> String {
        if let result = task.results?.last(where: { $0.server == server }) {
            if result.undo?.status == "undone" { return "undone" }
            return result.status == "running" && task.action == "ask" ? "asking" : result.status
        }
        return run.title == nil && !run.isOver && task.id == run.tasks.last?.id ? "running" : "none"
    }

    /// The same width in every row.
    private struct Column: ViewModifier {
        var wide: Bool
        var alignment: Alignment
        func body(content: Content) -> some View {
            if wide { content.frame(minWidth: 124, idealWidth: 124, maxWidth: .infinity, alignment: alignment) } else { content.frame(width: 46, alignment: alignment) }
        }
    }

    private struct Cell: View {
        var status: String
        var wide, chosen: Bool
        @State private var hovering = false

        private var look: (symbol: String, text: String, color: Color) {
            switch status {
            case "ok": ("checkmark", "As it was", Ink.text3)
            case "changed": ("checkmark", "Changed", Ink.accent)
            case "skipped": ("minus", "Skipped", Ink.text3)
            case "failed": ("xmark", "Failed", Ink.red)
            case "unreachable": ("bolt.slash.fill", "No answer", Ink.red)
            case "running": ("ellipsis", "Working", Ink.accent)
            case "asking": ("bubble.left", "Asks you", Ink.accent)
            case "undone": ("arrow.uturn.backward", "Taken back", Ink.text2)
            default: ("circle.fill", "", Ink.text3.opacity(0.3))
            }
        }

        var body: some View {
            HStack(spacing: 11) {
                Image(systemName: look.symbol).font(.system(size: status == "none" ? 5 : 13, weight: .bold)).symbolEffect(.variableColor.iterative, isActive: status == "running").frame(width: 16)
                if wide && !look.text.isEmpty { Text(look.text).font(.reading).lineLimit(1) }
            }
            .foregroundStyle(look.color).padding(.horizontal, wide ? 14 : 0)
            .frame(minHeight: 42).modifier(Column(wide: wide, alignment: wide ? .leading : .center))
            .background(["failed", "unreachable"].contains(status) ? Ink.red.opacity(chosen ? 0.22 : 0.13) : chosen ? Ink.text.opacity(0.11) : hovering ? Ink.text.opacity(0.05) : .clear, in: RoundedRectangle(cornerRadius: 14, style: .continuous))
            .contentShape(Rectangle()).onHover { hovering = $0 }
        }
    }
}

/// What one step did on one server.
private struct ResultPanel: View {
    @Environment(AppModel.self) private var model
    var task: Ansible.Task
    var result: Ansible.Result

    var body: some View {
        let bad = ["failed", "unreachable"].contains(result.status)
        VStack(alignment: .leading, spacing: 20) {
            HStack(alignment: .top, spacing: 12) {
                VStack(alignment: .leading, spacing: 8) {
                    Text(bad ? "\(result.server) failed at “\(task.name)”" : "“\(task.name)” on \(result.server)").font(.title).tracking(-0.45).foregroundStyle(bad ? Ink.red : Ink.text).fixedSize(horizontal: false, vertical: true)
                    if let message = result.message { Text(message).font(.system(size: 16)).foregroundStyle(Ink.text2).textSelection(.enabled).fixedSize(horizontal: false, vertical: true) }
                    if let undo = result.undo { Label(undo.message ?? (undo.status == "undone" ? "Taken back" : undo.status == "failed" ? "Could not be taken back" : "Nothing to take back"), systemImage: "arrow.uturn.backward").font(.system(size: 16)).foregroundStyle(undo.status == "failed" ? Ink.red : Ink.text2) }
                }
                Spacer(minLength: 20)
                Button("See it in Activity") { model.show(.activity) }.buttonStyle(.pill(.soft, 42))
                if result.status == "unreachable" { Button("Try to reconnect") { model.reconnect(result.server) }.buttonStyle(.hot) } else { Button("Open \(result.server)") { model.open(result.server) }.buttonStyle(.pill(.soft, 42)) }
            }
            if result.hidden == true { Label("The playbook keeps this result secret.", systemImage: "eye.slash").font(.reading).foregroundStyle(Ink.text3) }
            if let diff = result.diff { Difference(text: diff) }
            let said = [result.stdout, result.stderr].compactMap(\.self).filter { !$0.isEmpty }.joined(separator: "\n")
            if !said.isEmpty { DisclosureGroup("Details") { Details(text: said).padding(.top, 10) }.font(.reading).foregroundStyle(Ink.text2) }
        }
        .padding(.horizontal, 32).padding(.vertical, 30).frame(maxWidth: .infinity, alignment: .leading)
        .background(bad ? Ink.red.opacity(0.11) : Ink.panel, in: RoundedRectangle(cornerRadius: Metrics.hero, style: .continuous))
    }
}

private struct InstallAnsible: View {
    @Environment(AppModel.self) private var model
    var status: Ansible.Status

    var body: some View {
        VStack(alignment: .leading, spacing: 26) {
            VStack(alignment: .leading, spacing: 24) {
                if status.install.state == "running" {
                    HStack(spacing: 12) { ProgressView().controlSize(.small); Text("Installing Ansible").font(.title) }
                    // About as many lines as the installation prints.
                    ProgressView(value: min(0.96, Double(status.install.log.count) / 34)).tint(Ink.accent).animation(.smooth, value: status.install.log.count)
                    Text("This takes about a minute. You can go on with something else.").font(.reading).foregroundStyle(Ink.text2)
                    if !status.install.log.isEmpty { DisclosureGroup("Details") { Details(text: status.install.log.joined(separator: "\n")).padding(.top, 8) }.font(.reading) }
                } else {
                    ForEach(status.checks) { check in
                        let words = check.words(installable: status.installable)
                        HStack(alignment: .firstTextBaseline, spacing: 18) {
                            Image(systemName: check.ok ? "checkmark.circle.fill" : "circle").foregroundStyle(check.ok ? Ink.green : Ink.text3)
                            VStack(alignment: .leading, spacing: 3) {
                                Text(words.title).font(.system(size: 17, weight: .semibold))
                                if let more = words.more { Text(more).font(.reading).foregroundStyle(Ink.text2).textSelection(.enabled) }
                            }
                        }
                    }
                    if let error = status.install.error { Text(error).font(.reading).foregroundStyle(Ink.red).textSelection(.enabled) }
                    if status.supported && status.installable {
                        HStack(spacing: 24) {
                            Button("Install Ansible") { model.playbooks.install(in: model) }.buttonStyle(.pill(.main, 52))
                            Text("From its makers at pypi.org, into a folder of its own. Nothing else on this Mac changes.").font(.reading).foregroundStyle(Ink.text3)
                        }
                        .padding(.top, 6)
                    }
                }
            }
            .frame(maxWidth: 760, alignment: .leading)
            Text("Ansible is a trademark of Red Hat, Inc. Fleet is not affiliated with it.").font(.quiet).foregroundStyle(Ink.text3)
        }
    }
}

private struct Difference: View {
    var text: String
    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(Array(text.split(separator: "\n", omittingEmptySubsequences: false).prefix(200).enumerated()), id: \.offset) { _, line in
                let added = line.hasPrefix("+") && !line.hasPrefix("+++"), removed = line.hasPrefix("-") && !line.hasPrefix("---")
                Text(line.isEmpty ? " " : String(line)).font(.code(13.5)).foregroundStyle(added ? Ink.green : removed ? Ink.red : Ink.text2)
                    .frame(maxWidth: .infinity, alignment: .leading).padding(.horizontal, 24).padding(.vertical, 3)
                    .background(added ? Ink.green.opacity(0.10) : removed ? Ink.red.opacity(0.10) : .clear)
            }
        }
        .padding(.vertical, 18).textSelection(.enabled)
        .background(Ink.terminal, in: RoundedRectangle(cornerRadius: 18, style: .continuous)).environment(\.colorScheme, .dark)
    }
}

private struct Waiting: View {
    @Environment(AppModel.self) private var model
    var run: Ansible.Run

    var body: some View {
        HStack(alignment: .center, spacing: 24) {
            StepSign(symbol: "checkmark.circle", size: 56)
            VStack(alignment: .leading, spacing: 5) {
                Text("This run waits for a yes").font(.title).tracking(-0.45)
                Text("Asked by \(Wording.who(run.requestedBy)), to run on \(run.servers.joined(separator: ", ")). If the playbook changes before that, the yes no longer counts.").font(.system(size: 16)).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true)
            }
            Spacer(minLength: 20)
            Button("Reject") { model.attempt("Rejected") { try await model.client?.decidePlaybook(run.id, approve: false) } }.buttonStyle(.pill(.soft, 46))
            Button("Approve and run") { model.attempt { try await model.client?.decidePlaybook(run.id, approve: true); model.playbooks.open(run.id, in: model) } }.buttonStyle(.main)
        }
        .panel(padding: 30, radius: Metrics.hero)
    }
}
