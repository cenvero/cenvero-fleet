// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

extension Sign {
    /// How something stands that was asked for.
    init(_ state: Job.Result.State) {
        switch state {
        case .pending, .cancelled: self.init(kind: .waiting)
        case .running: self.init(kind: .running)
        case .done: self.init(kind: .done)
        case .failed, .refused: self.init(kind: .failed)
        case .approval: self.init(kind: .warning)
        }
    }
}

/// The names of servers, each a way to its page.
struct ServerChips: View {
    @Environment(AppModel.self) private var model
    var names: [String]
    var limit = 12

    var body: some View {
        Flow(spacing: 6) {
            ForEach(names.prefix(limit), id: \.self) { name in
                Button { model.open(name) } label: {
                    Text(name).font(.reading).lineLimit(1).padding(.horizontal, 9).frame(height: 25 * Metrics.zoom).background(Ink.hover, in: RoundedRectangle(cornerRadius: 6, style: .continuous)).overlay { RoundedRectangle(cornerRadius: 6, style: .continuous).strokeBorder(Ink.line) }.contentShape(Rectangle())
                }
                .buttonStyle(.plain)
            }
            if names.count > limit { Text("and \(names.count - limit) more").font(.reading).foregroundStyle(Ink.text3).frame(height: 28) }
        }
    }
}

/// Chooses servers, whole groups at once or one by one.
struct ServerPicker: View {
    @Environment(AppModel.self) private var model
    @Binding var chosen: Set<String>

    var body: some View {
        Menu {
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
        } label: { Text(title) }.menuButton()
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
        if names.count == 2 { Button("Open Side by Side") { model.open(names[0], beside: names[1]) }; Divider() }
        if let name = names.first, names.count == 1 {
            Button("Open") { model.open(name) }
            Menu("Open Beside") { ForEach(model.servers.filter { $0.name != name }) { other in Button(other.name) { model.open(name, beside: other.name) } } }
            if model.server(name)?.hasTerminal != false { Button("Open a Shell") { model.terminal(on: name) }; Button("Floating Terminal") { model.openTerminal(name) } }
            Divider()
        }
        if jobs.can("check-updates", servers) { Button("Look for Updates") { jobs.ask("check-updates", on: names, in: model) } }
        if jobs.can("install-updates", servers) { Button("Install Updates…") { jobs.ask("install-updates", on: names, in: model) } }
        if jobs.can("service", servers) { Button("Restart a Service…") { jobs.ask("service", on: names, with: ["action": "restart"], in: model) } }
        if jobs.can("open-port", servers) { Button("Open a Port…") { jobs.ask("open-port", on: names, in: model) } }
        Divider()
        if let name = names.first, names.count == 1, model.server(name)?.health == .offline { Button("Try to Reconnect") { model.reconnect(name) } }
        if jobs.can("restart", servers) { Button(names.count == 1 ? "Restart…" : "Restart \(names.count) Servers…") { jobs.ask("restart", on: names, in: model) } }
        Divider()
        Menu("Group") {
            ForEach(model.grouped, id: \.name) { group in
                Toggle(group.name, isOn: Binding(get: { servers.allSatisfy { $0.group == group.name } }, set: { _ in model.move(names, to: group.name) }))
            }
            Divider()
            Button("New Group…") { model.newGroup(with: names) }
            if servers.contains(where: { GroupTag($0.tags) != nil }) { Button("No Group") { model.move(names, to: nil) } }
        }
        if let server = servers.first, names.count == 1 {
            Button("Tags…") { model.tagging = server }
            if model.features.has("connection") { Button("Configuration…") { model.configuring = server } }
        }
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
    @State private var commands: [Job.Command] = []
    @State private var shown = false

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
    /// What is asked for; the kind of action was chosen before.
    private var asked: [Job.Offer.Param] { (offer.params ?? []).filter { !($0.id == "action" && question.params["action"] != nil) && !($0.id == "port" && offer.id == "close-port") } }
    private var ready: Bool { (offer.params ?? []).allSatisfy { $0.optional == true || question.params[$0.id]?.isEmpty == false } }

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            VStack(alignment: .leading, spacing: 6) {
                Text(title).font(.title).fixedSize(horizontal: false, vertical: true).accessibilityAddTraits(.isHeader)
                if let text = question.rule ?? offer.confirm ?? offer.about { Text(text).font(.reading).foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true) }
            }
            // By name and group, so that nobody means another server.
            VStack(alignment: .leading, spacing: 0) {
                ForEach(question.servers.prefix(12), id: \.self) { name in
                    HStack(spacing: 9) { Sign(model.server(name)?.health ?? .pending); Text(name).fontWeight(.medium); Text([model.server(name)?.group ?? "", model.server(name)?.doing ?? ""].filter { !$0.isEmpty }.joined(separator: ", ")).foregroundStyle(Ink.text2).lineLimit(1) }.frame(height: 25 * Metrics.zoom)
                }
                if question.servers.count > 12 { Text("and \(question.servers.count - 12) more").foregroundStyle(Ink.text3).frame(height: 25 * Metrics.zoom) }
            }
            .font(.reading)
            if !asked.isEmpty {
                VStack(alignment: .leading, spacing: 12) { ForEach(asked) { field($0) } }
            }
            if question.canBeCareful {
                Toggle(isOn: $question.careful) { VStack(alignment: .leading, spacing: 1) { Text("One server after the other"); Text("Fleet looks whether each one is well before it goes on. If not, the rest is left alone").foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true) } }.toggleStyle(.checkbox).font(.reading)
            }
            if !commands.isEmpty {
                DisclosureGroup("Show what runs", isExpanded: $shown) {
                    ScrollView {
                        VStack(alignment: .leading, spacing: 10) {
                            ForEach(commands, id: \.self) { item in
                                if commands.count > 1 { Text("\(item.system): \(item.servers.joined(separator: ", "))").foregroundStyle(Ink.text2).lineLimit(2) }
                                Text(verbatim: item.command).font(.code()).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                            }
                        }
                        .padding(10).frame(maxWidth: .infinity, alignment: .leading)
                    }
                    .frame(height: 150 * Metrics.zoom).background(Ink.hover, in: RoundedRectangle(cornerRadius: Metrics.radius)).padding(.top, 8)
                }
                .font(.reading).foregroundStyle(Ink.text2).moves(.slide, shown)
            }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { model.jobs.question = nil }.keyboardShortcut(.cancelAction).buttonStyle(.normal)
                Button(verb) { model.jobs.start(question, confirmed: question.rule != nil || offer.confirm != nil, in: model) }.buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(!ready)
            }
        }
        .tint(Ink.text2).padding(22).frame(width: 440).background(Ink.raised).foregroundStyle(Ink.text)
        .task(id: question.params) {
            if !ready { commands = [] } else if model.isDemo { commands = Demo.commands(question) } else if let client = model.client { commands = (try? await client.preview(offer.id, on: question.servers, with: question.params)) ?? [] }
        }
        .task {
            if model.isDemo { services = Demo.services(on: question.servers.first ?? "") }
            guard asked.contains(where: { $0.kind == "service" }), let server = question.servers.first, let found = try? await model.client?.services(server).services else { return }
            services = found.sorted { ($0.tracked == true ? 0 : 1, $0.title.lowercased()) < ($1.tracked == true ? 0 : 1, $1.title.lowercased()) }
        }
    }

    private func value(_ id: String) -> Binding<String> { Binding(get: { question.params[id] ?? "" }, set: { question.params[id] = $0 }) }

    @ViewBuilder private func field(_ param: Job.Offer.Param) -> some View {
        Field(title: param.title) {
            switch param.kind {
            case "service" where !services.isEmpty:
                Choice(param.title, [("", "Choose")] + services.map { ($0.name, $0.title) }, value(param.id))
            case "choice":
                Choice(param.title, (param.choices ?? []).map { ($0.id, $0.title) }, value(param.id))
            default:
                TextField(param.title, text: value(param.id), prompt: Text(param.kind == "port" ? "443" : param.kind == "path" ? "/var" : "")).labelsHidden().typed()
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

/// What the servers were asked to do, and how far it is.
struct JobList: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        let runs = Array(model.jobs.runs.prefix(12))
        Group {
            if runs.isEmpty {
                ContentUnavailableView("Nothing yet", systemImage: "checklist", description: Text("Restarts, updates and everything else you ask your servers to do")).padding(24)
            } else {
                ScrollView {
                    VStack(alignment: .leading, spacing: 0) {
                        ForEach(runs) { run in
                            JobCard(run: run, open: run.id == runs[0].id)
                            if run.id != runs.last?.id { Ink.line.frame(height: 1).padding(.horizontal, 15) }
                        }
                    }
                }
                .frame(maxHeight: 560).fixedSize(horizontal: false, vertical: true)
            }
        }
        .frame(width: 430)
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
        VStack(alignment: .leading, spacing: 11) {
            HStack(spacing: 10) {
                Sign(!run.isOver ? .running : run.state == "cancelled" ? .cancelled : run.problems > 0 ? .failed : .done as Job.Result.State)
                VStack(alignment: .leading, spacing: 2) {
                    Text(run.words).font(.heading)
                    Text(summary).font(.quiet).foregroundStyle(Ink.text2)
                }
                Spacer()
                if run.canStop { Button("Stop") { model.jobs.stop(run, in: model) }.buttonStyle(.normal) }
                Button { withAnimation(.smooth(duration: 0.2)) { open.toggle() } } label: { Image(systemName: "chevron.right").font(.sized(10, .bold)).rotationEffect(.degrees(open ? 90 : 0)).frame(width: 26, height: 26).contentShape(Rectangle()) }
                    .buttonStyle(.plain).foregroundStyle(Ink.text2).accessibilityLabel(open ? "Hide the servers" : "Show the servers")
            }
            if !run.isOver && run.total > 1 { Track(value: run.progress, width: 340) }
            if open { VStack(alignment: .leading, spacing: 7) { ForEach(run.results ?? []) { ResultRow(result: $0) } }.padding(.leading, 22) }
        }
        .padding(15)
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
                Text(result.server).font(.reading.weight(.medium)).lineLimit(1).frame(width: 96, alignment: .leading)
                Text(words).font(.reading).foregroundStyle(result.state == .failed || result.state == .refused ? Ink.red : Ink.text2).fixedSize(horizontal: false, vertical: true).contentTransition(.opacity)
                Spacer(minLength: 4)
                if result.state == .approval { Button("Review") { model.jobs.listOpen = false; model.show(.approvals) }.buttonStyle(.normal) }
                if let details = result.details, !details.isEmpty {
                    Button(open ? "Less" : "Details") { withAnimation(.smooth(duration: 0.2)) { open.toggle() } }.buttonStyle(.quiet)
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
        ScrollView { Text(text).font(.code()).foregroundStyle(Ink.text2).lineSpacing(2).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading).padding(11) }
            .defaultScrollAnchor(.bottom).frame(maxHeight: 160).fixedSize(horizontal: false, vertical: true)
            .background(Ink.hover, in: RoundedRectangle(cornerRadius: Metrics.radius, style: .continuous))
    }
}
