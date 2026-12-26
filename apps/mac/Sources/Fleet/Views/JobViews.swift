// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// How something stands: waiting, going on, done or in trouble.
struct StateSign: View {
    var state: Job.Result.State
    var body: some View {
        Group {
            switch state {
            case .pending: Image(systemName: "circle.dotted").foregroundStyle(Ink.text3)
            case .running: ProgressView().controlSize(.small)
            case .done: Image(systemName: "checkmark.circle.fill").foregroundStyle(Ink.green)
            case .failed, .refused: Image(systemName: "exclamationmark.circle.fill").foregroundStyle(Ink.red)
            case .approval: Image(systemName: "person.crop.circle.badge.clock").foregroundStyle(Ink.accent)
            case .cancelled: Image(systemName: "minus.circle").foregroundStyle(Ink.text3)
            }
        }
        .font(.system(size: 15, weight: .medium)).frame(width: 20, height: 20).transition(.scale.combined(with: .opacity))
    }
}

/// The names of servers, each a way to its page.
struct ServerChips: View {
    @Environment(AppModel.self) private var model
    var names: [String]
    var limit = 12

    var body: some View {
        Flow {
            ForEach(names.prefix(limit), id: \.self) { name in
                Button { model.open(name) } label: {
                    Text(name).font(.system(size: 12.5, weight: .medium)).lineLimit(1).padding(.horizontal, 10).frame(height: 24).background(Ink.text.opacity(0.07), in: Capsule())
                }
                .buttonStyle(.plain)
            }
            if names.count > limit { Text("and \(names.count - limit) more").font(.system(size: 12.5)).foregroundStyle(Ink.text3).frame(height: 24) }
        }
    }
}

/// Chooses servers, whole groups at once or one by one.
struct ServerPicker: View {
    @Environment(AppModel.self) private var model
    @Binding var chosen: Set<String>

    var body: some View {
        Menu(title) {
            Button("All servers") { chosen = Set(model.servers.map(\.name)) }
            Button("None") { chosen = [] }
            Divider()
            ForEach(model.groups, id: \.self) { group in
                let names = Set(model.servers.filter { $0.group == group }.map(\.name))
                Toggle(group, isOn: Binding(get: { names.isSubset(of: chosen) }, set: { if $0 { chosen.formUnion(names) } else { chosen.subtract(names) } }))
            }
            Divider()
            ForEach(model.servers) { server in
                Toggle(server.name, isOn: Binding(get: { chosen.contains(server.name) }, set: { if $0 { chosen.insert(server.name) } else { chosen.remove(server.name) } }))
            }
        }
        .fixedSize()
    }

    private var title: String {
        if chosen.count == model.servers.count, chosen.count > 1 { return "All servers" }
        if let group = model.groups.first(where: { group in chosen == Set(model.servers.filter { $0.group == group }.map(\.name)) }) { return group }
        return chosen.count == 1 ? chosen.first! : chosen.isEmpty ? "No server" : "\(chosen.count) servers"
    }
}

/// What can be done with servers, for menus.
struct ServerActions: View {
    @Environment(AppModel.self) private var model
    var names: [String]

    var body: some View {
        let servers = names.compactMap(model.server), jobs = model.jobs
        if let name = names.first, names.count == 1 {
            Button("Open") { model.open(name) }
            if model.server(name)?.hasTerminal != false { Button("Open Terminal") { model.openTerminal(name) } }
            Divider()
        }
        if jobs.can("check-updates", servers) { Button("Look for Updates") { jobs.ask("check-updates", on: names, in: model) } }
        if jobs.can("install-updates", servers) { Button("Install Updates…") { jobs.ask("install-updates", on: names, in: model) } }
        if jobs.can("service", servers) { Button("Restart a Service…") { jobs.ask("service", on: names, with: ["action": "restart"], in: model) } }
        if jobs.can("open-port", servers) { Button("Open a Port…") { jobs.ask("open-port", on: names, in: model) } }
        Divider()
        if let name = names.first, names.count == 1, model.server(name)?.health == .offline { Button("Try to Reconnect") { model.reconnect(name) } }
        if jobs.can("restart", servers) { Button(names.count == 1 ? "Restart…" : "Restart \(names.count) Servers…") { jobs.ask("restart", on: names, in: model) } }
        if let name = names.first, names.count == 1 {
            Divider()
            Button("Remove from Fleet…", role: .destructive) { model.removing = .init(server: name) }
        }
    }
}

/// Asks for what a job needs, and for a yes when it has consequences.
struct JobQuestion: View {
    @Environment(AppModel.self) private var model
    @State var question: JobCenter.Question
    @State private var services: [API.Service] = []

    private var offer: Job.Offer { question.offer }
    private var place: String { question.servers.count == 1 ? question.servers[0] : "\(question.servers.count) servers" }
    private var title: String {
        switch offer.id {
        case "restart": "Restart \(place)?"
        case "install-updates": "Install updates on \(place)?"
        case "service": "\((question.params["action"] ?? "restart").capitalized) a service on \(place)"
        case "open-port": "Open a port on \(place)"
        case "close-port": "Close port \(question.params["port"] ?? "") on \(place)?"
        default: "\(offer.title) on \(place)"
        }
    }
    private var verb: String {
        switch offer.id {
        case "restart": "Restart"
        case "install-updates": "Install"
        case "service": (question.params["action"] ?? "restart").capitalized
        case "open-port": "Open"
        case "close-port": "Close"
        default: "Go"
        }
    }
    private var symbol: String {
        switch offer.id {
        case "restart": "arrow.clockwise"
        case "install-updates": "arrow.down.circle"
        case "service": "gearshape.2"
        case "open-port", "close-port": "network"
        default: "bolt"
        }
    }
    /// What is asked for; the kind of action was chosen before.
    private var asked: [Job.Offer.Param] { (offer.params ?? []).filter { !($0.id == "action" && question.params["action"] != nil) && !($0.id == "port" && offer.id == "close-port") } }
    private var ready: Bool { (offer.params ?? []).allSatisfy { $0.optional == true || question.params[$0.id]?.isEmpty == false } }

    var body: some View {
        VStack(alignment: .leading, spacing: 20) {
            HStack(alignment: .top, spacing: 16) {
                Image(systemName: symbol).font(.system(size: 21, weight: .medium)).foregroundStyle(Ink.accent)
                    .frame(width: 46, height: 46).background(Ink.accent.opacity(0.14), in: RoundedRectangle(cornerRadius: 12, style: .continuous))
                VStack(alignment: .leading, spacing: 6) {
                    Text(title).font(.title).fixedSize(horizontal: false, vertical: true).accessibilityAddTraits(.isHeader)
                    if let text = question.rule ?? offer.confirm ?? offer.about { Text(text).font(.reading).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true) }
                }
            }
            if question.servers.count > 1 { ServerChips(names: question.servers).allowsHitTesting(false) }
            if !asked.isEmpty {
                VStack(spacing: 12) { ForEach(asked) { field($0) } }
            }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { model.jobs.question = nil }.keyboardShortcut(.cancelAction)
                Button(verb) { model.jobs.start(question, confirmed: question.rule != nil || offer.confirm != nil, in: model) }.buttonStyle(.glassProminent).keyboardShortcut(.defaultAction).disabled(!ready)
            }
            .controlSize(.large)
        }
        .padding(24).frame(width: 480)
        .task {
            if model.isDemo { services = Demo.services }
            guard asked.contains(where: { $0.kind == "service" }), let server = question.servers.first, let found = try? await model.client?.services(server).services else { return }
            services = found.sorted { ($0.tracked == true ? 0 : 1, $0.title.lowercased()) < ($1.tracked == true ? 0 : 1, $1.title.lowercased()) }
        }
    }

    private func value(_ id: String) -> Binding<String> { Binding(get: { question.params[id] ?? "" }, set: { question.params[id] = $0 }) }

    @ViewBuilder private func field(_ param: Job.Offer.Param) -> some View {
        LabeledContent {
            switch param.kind {
            case "service" where !services.isEmpty:
                Picker(param.title, selection: value(param.id)) {
                    Text("Choose").tag("")
                    ForEach(services) { Text($0.title).tag($0.name) }
                }
                .labelsHidden()
            case "choice":
                Picker(param.title, selection: value(param.id)) { ForEach(param.choices ?? []) { Text($0.title).tag($0.id) } }.labelsHidden()
            default:
                TextField(param.title, text: value(param.id), prompt: Text(param.kind == "port" ? "443" : param.kind == "path" ? "/var" : "")).labelsHidden().textFieldStyle(.roundedBorder)
            }
        } label: { Text(param.title).font(.system(size: 13.5, weight: .medium)).frame(width: 96, alignment: .leading) }
            .frame(maxWidth: .infinity, alignment: .leading)
    }
}

/// The button in the toolbar: how far things are, and the list of them.
struct JobsButton: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        @Bindable var jobs = model.jobs
        Button { jobs.listOpen.toggle() } label: {
            if jobs.active.isEmpty {
                Label("What was done", systemImage: "checklist")
            } else {
                ZStack {
                    Circle().stroke(Ink.text.opacity(0.15), lineWidth: 2.5)
                    Circle().trim(from: 0, to: max(0.06, jobs.progress)).stroke(Ink.accent, style: StrokeStyle(lineWidth: 2.5, lineCap: .round)).rotationEffect(.degrees(-90))
                }
                .frame(width: 16, height: 16).animation(.smooth, value: jobs.progress).accessibilityLabel("Going on, \(jobs.progress.percent) done")
            }
        }
        .help("What the servers were asked to do")
        .popover(isPresented: $jobs.listOpen, arrowEdge: .bottom) { JobList().environment(model) }
    }
}

struct JobList: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        let runs = Array(model.jobs.runs.prefix(12))
        Group {
            if runs.isEmpty {
                ContentUnavailableView("Nothing yet", systemImage: "checklist", description: Text("Restarts, updates and everything else you ask your servers to do shows up here.")).padding(24)
            } else {
                ScrollView {
                    VStack(alignment: .leading, spacing: 0) {
                        ForEach(runs) { run in
                            JobCard(run: run, open: run.id == runs[0].id)
                            if run.id != runs.last?.id { Divider().padding(.horizontal, 18) }
                        }
                    }
                }
                .frame(maxHeight: 560).fixedSize(horizontal: false, vertical: true)
            }
        }
        .frame(width: 420)
    }
}

private struct JobCard: View {
    @Environment(AppModel.self) private var model
    var run: Job.Run
    @State var open: Bool

    private var summary: String {
        let place = run.total == 1 ? run.results?.first?.server ?? "one server" : "\(run.total) servers"
        return run.isOver ? "\(place), \(model.ago(run.startedAt))" + (run.problems > 0 && run.total > 1 ? ", \(run.problems) with a problem" : "") : place
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack(spacing: 12) {
                StateSign(state: !run.isOver ? .running : run.state == "cancelled" ? .cancelled : run.problems > 0 ? .failed : .done)
                VStack(alignment: .leading, spacing: 2) {
                    Text(run.words).font(.system(size: 14, weight: .semibold))
                    Text(summary).font(.system(size: 12.5)).foregroundStyle(.secondary)
                }
                Spacer()
                if run.canStop { Button("Stop") { model.jobs.stop(run, in: model) }.controlSize(.small) }
                Button { withAnimation(.smooth(duration: 0.2)) { open.toggle() } } label: { Image(systemName: "chevron.right").font(.system(size: 11, weight: .semibold)).rotationEffect(.degrees(open ? 90 : 0)).frame(width: 20, height: 20).contentShape(Rectangle()) }
                    .buttonStyle(.plain).foregroundStyle(.secondary).accessibilityLabel(open ? "Hide the servers" : "Show the servers")
            }
            if !run.isOver && run.total > 1 { ProgressView(value: run.progress).tint(Ink.accent) }
            if open { VStack(alignment: .leading, spacing: 9) { ForEach(run.results ?? []) { ResultRow(result: $0) } }.padding(.leading, 32) }
        }
        .padding(18)
    }
}

/// How it went on one server. What only an engineer wants to read is a click away.
struct ResultRow: View {
    @Environment(AppModel.self) private var model
    var result: Job.Result
    @State private var open = false

    private var words: String {
        if let summary = result.summary, !summary.isEmpty { return summary }
        return result.state == .pending ? "Waiting for its turn" : result.state == .running ? "Working" : ""
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .firstTextBaseline, spacing: 10) {
                Text(result.server).font(.system(size: 13, weight: .medium)).lineLimit(1).frame(width: 96, alignment: .leading)
                Text(words).font(.system(size: 13)).foregroundStyle(result.state == .failed || result.state == .refused ? Ink.red : Ink.text2).fixedSize(horizontal: false, vertical: true).contentTransition(.opacity)
                Spacer(minLength: 4)
                if result.state == .approval { Button("Review") { model.jobs.listOpen = false; model.show(.approvals) }.controlSize(.small) }
                if let details = result.details, !details.isEmpty {
                    Button(open ? "Less" : "Details") { withAnimation(.smooth(duration: 0.2)) { open.toggle() } }.buttonStyle(.plain).font(.system(size: 12)).foregroundStyle(Ink.accent)
                }
            }
            if open, let details = result.details { Details(text: details) }
        }
    }
}

/// Technical text, small and only when asked for.
struct Details: View {
    var text: String
    var body: some View {
        ScrollView { Text(text).font(.code(11.5)).foregroundStyle(Ink.text2).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading).padding(10) }
            .defaultScrollAnchor(.bottom).frame(maxHeight: 160).fixedSize(horizontal: false, vertical: true)
            .background(Ink.text.opacity(0.05), in: RoundedRectangle(cornerRadius: 9, style: .continuous))
    }
}
