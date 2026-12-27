// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// What never runs, what asks first and what is hidden.
struct RuleList: View {
    @Environment(AppModel.self) private var model
    @State private var trying = false
    /// The part that gets a new rule, and its text.
    @State private var adding: Section?
    @State private var text = ""
    @State private var busy = false
    @FocusState private var typing: Bool

    enum Section: CaseIterable {
        case never, ask, hide
        var title: String { switch self { case .never: "Never run"; case .ask: "Ask first"; case .hide: "Hide in output" } }
        var about: String {
            switch self {
            case .never: "A command that contains one of these is refused"
            case .ask: "A command that contains one of these waits for a yes"
            case .hide: "What fits one of these patterns is replaced by stars"
            }
        }
        var path: WritableKeyPath<Feature.Rules, [String]> { switch self { case .never: \.never; case .ask: \.ask; case .hide: \.hide } }
        var example: String { switch self { case .never: "rm -rf /"; case .ask: "reboot"; case .hide: "pin=\\d+" } }
    }

    var body: some View {
        let rules = model.features.rules
        WorkSplit(beside: trying, close: { trying = false }) {
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    HStack(alignment: .top, spacing: 16) {
                        Text("Fleet holds every command against these, whoever wants it to run: you, a playbook, a script or an AI agent. While there is one for what never runs or asks first, no shell can be opened").font(.reading).foregroundStyle(Ink.text2).lineSpacing(2).frame(maxWidth: 560, alignment: .leading).fixedSize(horizontal: false, vertical: true)
                        Spacer(minLength: 0)
                        if !trying { Button("Try a command") { model.details = true; trying = true }.buttonStyle(.normal) }
                    }
                    .padding(Metrics.edge)
                    Ink.line.frame(height: 1)
                    ForEach(Section.allCases, id: \.self) { part($0, rules[keyPath: $0.path]) }
                    Line(height: Metrics.tall) {
                        VStack(alignment: .leading, spacing: 1) { Text("Usual secrets"); Text("Passwords, tokens and keys, as Fleet knows them").foregroundStyle(Ink.text3) }
                        Spacer(minLength: 12)
                        Toggle("Hide usual secrets", isOn: Binding(get: { rules.hideUsual }, set: { on in change { $0.hideUsual = on } })).toggleStyle(.switch).labelsHidden()
                    }
                }
                .moves(.slide, rules).moves(.slide, adding)
            }
            .disabled(busy)
        } details: {
            Text("Try a command").font(.title).padding(.bottom, 10)
            TryRules()
        }
    }

    @ViewBuilder private func part(_ section: Section, _ items: [String]) -> some View {
        Head(text: section.title, more: section.about, height: 48) { Button("Add") { adding = section; text = ""; typing = true }.buttonStyle(.normal) }
        Ink.line.frame(height: 1)
        if adding == section {
            Line(height: 48) {
                TextField(section.title, text: $text, prompt: Text(verbatim: section.example)).font(.code()).typed().focused($typing).onSubmit { add(section) }
                Button("Add it") { add(section) }.buttonStyle(.strong).disabled(text.trimmingCharacters(in: .whitespaces).isEmpty).padding(.leading, 10)
                Button("Cancel") { adding = nil }.buttonStyle(.quiet).keyboardShortcut(.cancelAction)
            }
        }
        if items.isEmpty && adding != section { Line { Text("No rules").foregroundStyle(Ink.text3) } }
        ForEach(items, id: \.self) { item in
            Line {
                Text(verbatim: item).font(.code()).textSelection(.enabled).help(item)
                Spacer(minLength: 12)
                Button("Remove") { change { $0[keyPath: section.path].removeAll { $0 == item } } }.buttonStyle(.quiet).accessibilityLabel("Remove \(item)")
            }
        }
    }

    private func add(_ section: Section) {
        let rule = text.trimmingCharacters(in: .whitespaces)
        guard !rule.isEmpty else { return }
        change { if !$0[keyPath: section.path].contains(rule) { $0[keyPath: section.path].append(rule) } }
    }

    private func change(_ work: (inout Feature.Rules) -> Void) {
        guard let client = model.client else { model.say("Connect to Fleet to change rules"); return }
        let before = model.features.rules
        var rules = before
        work(&rules)
        busy = true
        model.attempt {
            defer { busy = false }
            try await client.saveRules(rules, before: before)
            try await model.features.refresh(["rules"])
            adding = nil
        }
    }
}

/// Says what would happen to a command, without running it.
private struct TryRules: View {
    @Environment(AppModel.self) private var model
    @State private var value = ""
    @State private var answer: (words: String, kind: Sign.Kind)?
    @State private var busy = false

    var body: some View {
        VStack(alignment: .leading, spacing: 9) {
            Text("It does not run").foregroundStyle(Ink.text2)
            HStack(spacing: 8) {
                TextField("Command", text: $value, prompt: Text("sudo reboot")).font(.code()).typed().onSubmit(check)
                Button("Try", action: check).buttonStyle(.normal).disabled(value.isEmpty || busy)
            }
            if let answer { HStack(alignment: .firstTextBaseline, spacing: 8) { Sign(kind: answer.kind); Text(answer.words).fixedSize(horizontal: false, vertical: true) } }
        }
        .onChange(of: value) { answer = nil }
    }

    private func check() {
        guard let client = model.client, !value.isEmpty else { return }
        busy = true
        Task {
            defer { busy = false }
            do {
                let result = try await client.testRules(value, output: false), rule = result.rule.map { ", because of “\($0)”" } ?? ""
                answer = switch result.result {
                case "never": ("It would be refused\(rule)", .failed)
                case "ask": ("It would wait for a yes\(rule)", .warning)
                default: ("It would run", .done)
                }
            } catch { answer = (error.localizedDescription, .failed) }
        }
    }
}

/// The key with which Fleet signs in, and which servers know it.
struct KeyList: View {
    @Environment(AppModel.self) private var model
    @State private var selected: String?
    @State private var changing: KeyChange.Kind?
    @State private var plan: Feature.KeyPlan?
    @State private var whole = false
    private struct Holder: Identifiable { var id, state: String }

    var body: some View {
        let report = model.features.keys, items = (report?.servers ?? []).map { Holder(id: $0.server, state: $0.state) }, key = report?.keys.first { $0.current && $0.role != "identity" } ?? report?.keys.first { $0.current }
        let odd = items.filter { $0.state != "current" }
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                VStack(alignment: .leading, spacing: 5) {
                    Text(key == nil ? "Fleet could not read its keys" : key?.postQuantum == true ? "Your key is safe" : "Your key could be safer").font(.sized(23, .semibold)).tracking(-0.2)
                    Text("With it Fleet signs in to your servers, and only this Mac has it. \(key?.postQuantum == true ? "Not even a quantum computer could break it" : "A quantum computer could break this kind one day")").foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
                    if let key {
                        HStack(spacing: 6) {
                            if plan?.canMove == true { Button("Change to a quantum-safe key") { changing = .move }.buttonStyle(model.primary) }
                            Button("Make a new key") { changing = .new }.buttonStyle(.normal).help("If somebody could have seen the present one, or once a year")
                            Button(whole ? "Less" : "Details") { whole.toggle() }.buttonStyle(.quiet)
                        }
                        .disabled(model.client == nil && !model.isDemo).padding(.top, 10)
                        if whole {
                            Facts(rows: [("Since", key.since?.formatted(date: .long, time: .omitted) ?? "", false), ("Kind", key.algorithm, true), ("Fingerprint", key.fingerprint, true)]).padding(.top, 14)
                            CopyValue(text: key.fingerprint, label: "Copy the fingerprint", title: "Copy the fingerprint").padding(.leading, -8)
                        }
                    }
                }
                .font(.reading).frame(maxWidth: 560, alignment: .leading).padding(.horizontal, Metrics.edge).padding(.top, 26).padding(.bottom, 24)
                if !odd.isEmpty {
                    Ink.line.frame(height: 1)
                    ForEach(odd) { row in
                        let old = row.state == "old"
                        Line {
                            Sign(kind: old ? .warning : row.state == "moving" ? .running : .fine).padding(.trailing, 9)
                            Text(row.id).fontWeight(.medium).column()
                            Text(Self.words(row.state)).foregroundStyle(old ? Ink.amber : Ink.text2).column(260, end: true)
                        }
                        .onTapGesture(count: 2) { model.open(row.id) }
                    }
                }
                if !items.isEmpty { Text(odd.isEmpty ? "Every server knows it" : items.count == odd.count ? "" : "The other \(items.count - odd.count) servers know it").font(.reading).foregroundStyle(Ink.text3).padding(Metrics.edge) }
            }
        }
        .task(id: report?.keys.first?.fingerprint) { plan = try? await model.client?.keyPlan() }
        .sheet(item: $changing) { KeyChange(kind: $0).environment(model) }
    }

    private static func words(_ state: String) -> String {
        switch state {
        case "current": "The present key"
        case "old": "Only the key from before"
        case "moving": "Is getting the new kind of key"
        case "own": "A key of its own"
        default: state.capitalized
        }
    }
}

/// Changes the key on all servers, after it has said what that means.
private struct KeyChange: View {
    enum Kind: String, Identifiable { case new, move; var id: String { rawValue } }
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var kind: Kind
    @State private var plan: Feature.KeyPlan?
    @State private var leaveOut = false
    @State private var steps: [Step] = []
    @State private var running = false
    @State private var over = false
    @State private var problem: String?

    private static let stages = [("check", "Asking every server"), ("spread", "Bringing the new key"), ("prove", "Signing in with it"), ("switch", "Changing over"), ("clean", "Taking the old key away")]

    var body: some View {
        let offline = plan?.offline ?? [], blockers = plan?.blockers ?? []
        VStack(alignment: .leading, spacing: 14) {
            Text(kind == .move ? "Change to a quantum-safe key" : "Make a new key").font(.title)
            if steps.isEmpty && !running {
                Text("Every server gets the new key first. Only when Fleet could sign in everywhere with it, the old one is taken away. If anything goes wrong before, the old key simply stays").foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
                if plan == nil && problem == nil { ProgressView().controlSize(.small) }
                if plan?.interrupted == true { Text("The last change did not end. It is finished first").foregroundStyle(Ink.amber) }
                ForEach(blockers, id: \.self) { Text($0).foregroundStyle(Ink.red).fixedSize(horizontal: false, vertical: true) }
                if !offline.isEmpty {
                    Text("\(offline.joined(separator: ", ")) \(offline.count == 1 ? "does" : "do") not answer right now").foregroundStyle(Ink.amber).fixedSize(horizontal: false, vertical: true)
                    if kind == .new { Toggle("Go on without \(offline.count == 1 ? "it" : "them"). The new key follows once \(offline.count == 1 ? "it is" : "they are") back", isOn: $leaveOut).toggleStyle(.checkbox) }
                }
                if let own = plan?.own, !own.isEmpty { Text("\(own.joined(separator: ", ")) \(own.count == 1 ? "has a key" : "have keys") of \(own.count == 1 ? "its" : "their") own, which stays").foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true) }
            } else {
                VStack(alignment: .leading, spacing: 12) {
                    ForEach(Self.stages + (steps.contains { $0.stage == "back" } ? [("back", "Going back to the old key")] : []), id: \.0) { stage, title in
                        let step = steps.first { $0.stage == stage }
                        HStack(alignment: .firstTextBaseline, spacing: 11) {
                            Sign(kind: step?.state == .failed ? .failed : step?.state == .done ? .done : step?.state == .running ? .running : .waiting)
                            Text("\(title) \(Text(step?.summary ?? "").foregroundStyle(Ink.text2))").foregroundStyle(step == nil ? Ink.text3 : Ink.text).fixedSize(horizontal: false, vertical: true)
                            Spacer(minLength: 6)
                            if let done = step?.done, let total = step?.total { Text("\(done) of \(total)").foregroundStyle(Ink.text3) }
                        }
                    }
                }
                .frame(minHeight: 150, alignment: .topLeading)
                if over, problem == nil { Text("Done. Fleet signs in with the new key").foregroundStyle(Ink.text) }
            }
            if let problem { Text(problem).foregroundStyle(Ink.red).textSelection(.enabled).fixedSize(horizontal: false, vertical: true) }
            HStack {
                Spacer()
                Button(over || running ? "Close" : "Cancel") { dismiss() }.buttonStyle(.normal).keyboardShortcut(.cancelAction).help(running ? "The change goes on" : "")
                if !over && !running { Button(kind == .move ? "Change the key" : "Make the new key", action: start).buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(plan == nil || !blockers.isEmpty || !offline.isEmpty && (kind == .move || !leaveOut)) }
            }
        }
        .font(.reading).tint(Ink.text2).padding(Metrics.edge).frame(width: 470 * Metrics.zoom).background(Ink.ground)
        .task { do { plan = try await model.client?.keyPlan() } catch { problem = error.localizedDescription } }
    }

    private func start() {
        guard let client = model.client else { return }
        (running, problem, steps) = (true, nil, [])
        Task {
            do {
                let id = try await client.changeKey(move: kind == .move, leaveOut: leaveOut)
                try await client.stages("/api/app/keys/stream", id) { step in
                    if let i = steps.firstIndex(where: { $0.stage == step.stage }) { steps[i] = step } else { steps.append(step) }
                }
            } catch { problem = error.localizedDescription }
            (running, over) = (false, true)
            try? await model.features.refresh(["keys"])
        }
    }
}

/// Who did what with Fleet, on the command line, too.
struct AuditLog: View {
    @Environment(AppModel.self) private var model
    @State private var query = ""
    @State private var kind = ""
    @State private var entries: [Feature.LogEntry] = []
    @State private var next: String?
    @State private var problem = ""
    @State private var busy = false
    @State private var page = 0
    @State private var proof: Feature.LogProof?
    @State private var proving = false
    @State private var selected: String?

    private static let kinds = [("", "Everything"), ("access", "Access"), ("exec", "Commands"), ("playbook", "Playbooks"), ("transfer", "Files"), ("service", "Services"), ("deploy", "Deploys"), ("config", "Settings")]

    var body: some View {
        WorkSplit(beside: selected != nil, close: { selected = nil }) {
            VStack(spacing: 0) {
                HStack(spacing: 10) {
                    FilterField(prompt: "Search who, what or where", text: $query).frame(maxWidth: 270)
                    Choice("Kind", Self.kinds, $kind)
                    if busy { Sign(kind: .running) }
                    Spacer(minLength: 8)
                    if model.features.has("log") || model.isDemo { Button(proving ? "Checking" : "Check the log") { prove() }.buttonStyle(.normal).disabled(proving).help("Whether somebody has changed or removed entries") }
                }
                .padding(.horizontal, Metrics.edge).frame(height: 48 * Metrics.zoom)
                if let proof { verdict(proof) }
                Rows(items: entries, selection: $selected, width: 630) {
                    Columns {
                        Text("Time").column(170)
                        Text("Who").column(160)
                        Text("What").column()
                        Text("Server").column(120, end: true)
                    }
                    if !problem.isEmpty { Text(problem).foregroundStyle(Ink.red).padding(Metrics.edge) }
                    else if entries.isEmpty && !busy { Beginning(title: query.isEmpty && kind.isEmpty ? "No entries yet" : "Nothing fits", text: query.isEmpty && kind.isEmpty ? "Everything somebody does with Fleet is written down here" : "Try fewer words or another kind") { EmptyView() } }
                } cells: { entry in
                    Text(entry.at.formatted(.dateTime.day().month().hour().minute().second())).foregroundStyle(Ink.text3).column(170)
                    Text(Wording.whoShort(entry.who)).truncationMode(.middle).padding(.trailing, 12).column(160)
                    Text(entry.action).fontWeight(.medium).column()
                    Text(entry.server ?? "–").foregroundStyle(Ink.text2).column(120, end: true)
                }
                if next != nil { Button("Earlier entries") { page += 1 }.buttonStyle(.quiet).disabled(busy).padding(.vertical, 8) }
            }
        } details: {
            if let entry = entries.first(where: { $0.id == selected }) {
                Text(entry.action).font(.title).padding(.bottom, 12)
                Facts(rows: [("Who", Wording.who(entry.who), false), ("Server", entry.server ?? "", false), ("What", entry.target ?? "", true), ("Time", entry.at.formatted(date: .long, time: .standard), false)])
                if let detail = entry.detail, !detail.isEmpty { Part(title: "As it was written down") { Text(verbatim: detail).font(.code()).textSelection(.enabled).fixedSize(horizontal: false, vertical: true) } }
            }
        }
        .task(id: query + "/" + kind) { await load(first: true) }
        .task(id: page) { if page > 0 { await load(first: false) } }
    }

    private func verdict(_ proof: Feature.LogProof) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 9) {
            Sign(kind: !proof.supported ? .waiting : proof.intact ? .done : .failed)
            Text(!proof.supported ? "This log is not sealed, so nobody can tell" : proof.intact ? "Nobody has changed the log. \(proof.entries ?? 0) entries checked" : (proof.problems?.first ?? "Entries have been changed or removed")).fixedSize(horizontal: false, vertical: true)
            if let old = proof.unchecked, old > 0 { Text("\(old) are from before Fleet sealed them").foregroundStyle(Ink.text3) }
            Spacer(minLength: 8)
            Button("Close") { self.proof = nil }.buttonStyle(.quiet)
        }
        .font(.reading).padding(.horizontal, Metrics.edge).frame(minHeight: 40).background(proof.intact ? Ink.hover : Ink.red.opacity(0.10))
    }

    private func prove() {
        if model.isDemo { proof = try? API.decoder().decode(Feature.LogProof.self, from: Data(#"{"supported":true,"intact":true,"entries":1204}"#.utf8)); return }
        guard let client = model.client else { return }
        proving = true
        model.attempt { defer { proving = false }; proof = try await client.proveLog() }
    }

    private func load(first: Bool) async {
        let asked = query + "/" + kind
        if first { (entries, next) = ([], nil) }
        problem = ""
        busy = true
        defer { if asked == query + "/" + kind { busy = false } }
        do {
            if first && !query.isEmpty { try await Task.sleep(for: .milliseconds(250)) }
            var answer: Feature.LogPage
            if let client = model.client {
                answer = try await client.logPage(query, kind: kind, before: first ? nil : next)
                // A page can be empty although older entries fit.
                for _ in 0..<5 where answer.entries.isEmpty && answer.more == true { answer = try await client.logPage(query, kind: kind, before: answer.next) }
            } else if model.isDemo {
                answer = Feature.LogPage(entries: DemoFeatures().log.filter { (kind.isEmpty || $0.kind == kind) && (query.isEmpty || "\($0.who) \($0.action) \($0.server ?? "")".localizedCaseInsensitiveContains(query)) })
            } else { return }
            try Task.checkCancellation()
            guard asked == query + "/" + kind else { return }
            var seen = Set(entries.map(\.id))
            entries += answer.entries.filter { seen.insert($0.id).inserted }
            if first { selected = nil }
            next = answer.more == true ? answer.next : nil
        } catch { if !Task.isCancelled && asked == query + "/" + kind { problem = error.localizedDescription } }
    }
}
