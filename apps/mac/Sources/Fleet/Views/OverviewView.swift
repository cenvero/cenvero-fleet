// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// How the fleet is, in one look: a sentence, the tree, what needs somebody, and
/// everything there is to do.
struct OverviewView: View {
    @Environment(AppModel.self) private var model
    @State private var width: CGFloat = 900
    /// Beside it what runs, what comes next and what happened.
    @AppStorage("overviewMore") private var more = false

    var body: some View {
        Split(beside: !model.servers.isEmpty && (model.taken != nil || more), close: { if model.taken != nil { model.marked = [] } else { more = false } }) {
            if model.servers.isEmpty {
                VStack(spacing: 0) {
                    Sprout().padding(.bottom, 26)
                    Text("Connect your first server").font(.sized(24, .semibold))
                    Text("Give Fleet an address and a way to sign in once. It puts a small agent there, and from then on the server hangs on a line here.").font(.sized(15)).foregroundStyle(Ink.text2).multilineTextAlignment(.center).lineSpacing(3).frame(maxWidth: 430).padding(.top, 8)
                    Button("Add a server") { model.addingServer = true }.buttonStyle(.strong).controlSize(.large).padding(.top, 20)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                ScrollView {
                    VStack(spacing: 0) {
                        greeting
                        if width >= 560 { FleetTree(servers: model.servers).moves(.value, model.servers.map(\.name)).padding(.top, 14) }
                        VStack(spacing: 52) {
                            Next()
                            Wishes()
                        }
                        .frame(maxWidth: 900).padding(.horizontal, width < 760 ? Metrics.edge : 44).padding(.top, width < 760 ? 14 : 34)
                    }
                    .frame(maxWidth: .infinity).padding(.bottom, 52)
                }
                .scrollBounceBehavior(.basedOnSize)
                .onGeometryChange(for: CGFloat.self) { $0.size.width } action: { width = $0 }
            }
        } details: {
            if let server = model.taken { ServerDetails(server: server) } else { FleetDetails() }
        }
    }

    /// How things are, for everyone: one sentence, and one about what is not fine.
    private var greeting: some View {
        let troubled = Set(model.insights.map(\.server)).union(model.servers.filter { $0.health != .ok }.map(\.name)).subtracting([""])
        let lost = model.servers.count { $0.health == .offline && model.insight(for: $0.name) == nil }
        return VStack(spacing: 5) {
            Text(Wording.fine(model.servers.count { !troubled.contains($0.name) }, of: model.servers.count)).font(.sized(width < 760 ? 26 : 34, .semibold)).tracking(-0.5).foregroundStyle(Ink.text).contentTransition(.opacity).accessibilityAddTraits(.isHeader)
            if troubled.isEmpty { Text("Nothing needs you right now") } else if lost > 0 { Text(Wording.lost(lost)) } else if model.insights.isEmpty { Text("The others wait for their first reading") }
        }
        .font(.sized(17)).foregroundStyle(Ink.text2).multilineTextAlignment(.center).padding(.horizontal, Metrics.edge).padding(.top, width < 760 ? 24 : 44)
    }
}

/// The one thing that matters most now, large. The others wait behind it: who
/// sees five problems at once begins with none.
private struct Next: View {
    @Environment(AppModel.self) private var model
    @State private var all = false

    private struct Thing: Identifiable {
        var id: String
        var kind: Sign.Kind
        var title, detail: String
        var helps = ""
        var button: String
        var go: () -> Void
        var others: [(title: String, go: () -> Void)] = []
        var pick: (() -> Void)?
    }

    private var things: [Thing] {
        var all = model.insights.sorted { ($0.kind == .offline ? 0 : 1, $0.server) < ($1.kind == .offline ? 0 : 1, $1.server) }.map { insight in
            Thing(id: insight.id, kind: insight.kind == .offline || insight.kind == .serviceFailed ? .failed : insight.server.isEmpty ? .fine : .warning, title: insight.title, detail: insight.detail, helps: Advice(insight.kind)?.helps ?? "",
                  button: insight.actions.first?.title ?? "Look at it", go: { if let first = insight.actions.first { model.act(insight, first) } else { model.open(insight.server) } },
                  others: insight.actions.dropFirst().map { action in (action.title, { model.act(insight, action) }) }, pick: insight.server.isEmpty ? nil : { model.open(insight.server) })
        }
        for run in model.books.asking { all.append(Thing(id: run.id, kind: .warning, title: "A playbook has a question", detail: run.title ?? "", helps: "It waits until you answer. Nothing goes on by itself.", button: "Answer") { model.remembered = .fleet; model.show(automation: .playbooks); model.books.open(run: run.id, in: model) }) }
        let waiting = model.approvals.count { $0.status == "pending" }, updates = model.waitingUpdates
        if waiting > 0 { all.append(Thing(id: "approvals", kind: .warning, title: waiting == 1 ? "One request waits for your yes" : "\(Wording.spelled(waiting)) requests wait for your yes", detail: "Somebody, a script or an AI agent wants to do something.", helps: "Look at what exactly would run, then say yes or no.", button: "Look at them") { model.show(.approvals) }) }
        if updates > 0 { all.append(Thing(id: "updates", kind: .fine, title: updates == 1 ? "One update is ready" : "\(updates) updates are ready", detail: model.securityUpdates > 0 ? "\(model.securityUpdates) of them close security holes." : "", helps: "Fleet installs them on one server after the other, and stops if something goes wrong.", button: "Show them") { model.show(.updates) }) }
        return all
    }

    var body: some View {
        let things = things
        VStack(spacing: 10) {
            if let first = things.first { large(first) }
            if things.count > 1 {
                Button { all.toggle() } label: { HStack(spacing: 7) { Text(all ? "Show less" : things.count == 2 ? "One more thing" : "\(things.count - 1) more things"); Image(systemName: "chevron.down").font(.sized(10, .bold)).rotationEffect(.degrees(all ? 180 : 0)) } }.buttonStyle(.quiet)
                if all { VStack(spacing: 8) { ForEach(things.dropFirst()) { small($0) } }.transition(.opacity) }
            }
        }
        .moves(.slide, all).moves(.slide, things.map(\.id))
    }

    private func large(_ thing: Thing) -> some View {
        HStack(alignment: .top, spacing: 18) {
            Sign(kind: thing.kind).scaleEffect(1.5).padding(.top, 9)
            VStack(alignment: .leading, spacing: 6) {
                Text(thing.title).font(.sized(20, .semibold)).tracking(-0.2)
                if !thing.detail.isEmpty { Text(thing.detail).font(.sized(15)).foregroundStyle(Ink.text2) }
                if !thing.helps.isEmpty { Text(thing.helps).font(.sized(15)).foregroundStyle(Ink.text2) }
                HStack(spacing: 8) {
                    Button(thing.button, action: thing.go).buttonStyle(.strong).controlSize(.large)
                    ForEach(Array(thing.others.prefix(1).enumerated()), id: \.offset) { _, other in Button(other.title, action: other.go).buttonStyle(.quiet) }
                }
                .padding(.top, 14)
            }
            .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
        }
        .padding(28).background(Ink.hover, in: RoundedRectangle(cornerRadius: 18, style: .continuous)).accessibilityElement(children: .contain)
    }

    private func small(_ thing: Thing) -> some View {
        HStack(spacing: 15) {
            Sign(kind: thing.kind)
            VStack(alignment: .leading, spacing: 3) { Text(thing.title).font(.sized(15.5, .medium)); if !thing.detail.isEmpty { Text(thing.detail).font(.sized(14)).foregroundStyle(Ink.text2) } }
            Spacer(minLength: 12)
            Button(thing.button, action: thing.go).buttonStyle(.normal)
        }
        .padding(.horizontal, 28).padding(.vertical, 15).background(Ink.hover, in: RoundedRectangle(cornerRadius: 14, style: .continuous)).accessibilityElement(children: .contain)
    }
}

/// What people come for, in their words.
private struct Wishes: View {
    @Environment(AppModel.self) private var model
    var body: some View {
        VStack(alignment: .leading, spacing: 18) {
            Text("What do you want to do?").font(.sized(21, .semibold)).tracking(-0.2).accessibilityAddTraits(.isHeader)
            LazyVGrid(columns: [GridItem(.adaptive(minimum: 226 * Metrics.zoom), spacing: 16, alignment: .top)], spacing: 16) {
                Tile(symbol: "arrow.down.to.line", title: "Update my servers", about: "One after the other. Fleet stops if something goes wrong", state: model.waitingUpdates > 0 ? "\(model.waitingUpdates) ready" : "") { model.show(.updates) }
                Tile(symbol: "terminal", title: "Work on a server", about: "Open a terminal, look at its logs, restart a service") { model.show(.terminal) }
                Tile(symbol: "folder", title: "Copy files", about: "From this Mac to a server and back, or between two servers") { model.show(.files) }
                Tile(symbol: "wand.and.stars", title: "Let it happen by itself", about: "Every night, or the same steps on many servers") { model.show(.room(.automate)) }
                if model.features.has("tokens") || model.isDemo { Tile(symbol: "person.badge.key", title: "Let someone in", about: "A colleague, a script or an AI agent, with limits you set") { model.show(security: .access) } }
                Tile(symbol: "plus", title: "Add a server", about: "Fleet needs its address and a way to sign in once") { model.addingServer = true }
            }
            Hint()
            Button { model.show(.everything) } label: { HStack(spacing: 7) { Text("Everything Fleet can do"); Image(systemName: "arrow.right").font(.sized(11, .semibold)) } }.buttonStyle(.quiet).padding(.leading, -10)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

/// One thing at a time that this fleet does not use yet and would gain from.
/// Nobody reads a tour; a word at the right place is read.
private struct Hint: View {
    @Environment(AppModel.self) private var model
    @AppStorage("hintsSeen") private var seen = ""

    private var hint: (id: String, title: String, text: String, button: String, go: () -> Void)? {
        let f = model.features, gone = Set(seen.split(separator: ",").map(String.init))
        var all: [(id: String, title: String, text: String, button: String, go: () -> Void)] = []
        if f.has("backups"), f.backups?.backups.isEmpty != false { all.append(("backup", "Fleet itself has no backup yet", "If this Mac breaks, you would have to add every server again.", "Set it up", { model.show(.backups) })) }
        if let server = model.servers.first(where: { $0.hasTerminal && $0.health == .ok }) { all.append(("floating", "Keep a terminal in sight", "A floating terminal has a window of its own. It stays while you do something else in Fleet.", "Open one", { model.openTerminal(server.name) })) }
        if f.has("notify"), f.notices?.targets.isEmpty != false { all.append(("notices", "Hear about it when this Mac is asleep", "Fleet can write to a chat when a server stops answering.", "Choose a chat", { model.show(.notices) })) }
        if model.servers.count > 3, model.grouped.isEmpty { all.append(("groups", "Put servers into groups", "Then you can update them, or run something on them, all at once.", "Make a group", { model.newGroup() })) }
        if f.has("schedules"), f.schedules.schedules.isEmpty { all.append(("schedules", "Let a server do something every night", "Such as a backup of its database. It also works while this Mac is off.", "Make a schedule", { model.show(automation: .schedules) })) }
        if f.has("drift"), f.drift?.servers.isEmpty != false { all.append(("watched", "Know when a configuration changes", "Fleet watches the files you choose, and can put the old one back.", "Choose files", { model.show(.watched) })) }
        if f.has("guards") { all.append(("guards", "Try something risky without fear", "Say how to undo it. The server does that by itself unless you keep the change.", "Show me", { if let server = model.servers.first(where: { $0.health == .ok && $0.hasTerminal }) { model.guardedServer = server.name } })) }
        if f.has("rules"), f.rules.never.isEmpty, f.rules.ask.isEmpty { all.append(("rules", "Keep a dangerous command from ever running", "Whoever wants it to run: you, a script or an AI agent.", "Make a rule", { model.show(security: .rules) })) }
        return all.first { !gone.contains($0.id) }
    }

    var body: some View {
        if let hint {
            HStack(spacing: 16) {
                Image(systemName: "lightbulb").font(.sized(16)).foregroundStyle(Ink.text2).frame(width: 40 * Metrics.zoom, height: 40 * Metrics.zoom).background(Ink.hover, in: Circle())
                VStack(alignment: .leading, spacing: 3) { Text(hint.title).font(.sized(15.5, .medium)); Text(hint.text).font(.sized(14)).foregroundStyle(Ink.text2) }
                Spacer(minLength: 12)
                Button(hint.button, action: hint.go).buttonStyle(.normal)
                Button { seen = seen.isEmpty ? hint.id : seen + "," + hint.id } label: { Image(systemName: "xmark").font(.sized(11, .bold)).frame(width: 30, height: 30).contentShape(Rectangle()) }.buttonStyle(.plain).foregroundStyle(Ink.text3).help("Not interested").accessibilityLabel("Do not suggest this again")
            }
            .padding(.vertical, 18).overlay(alignment: .top) { Ink.line.frame(height: 1) }.overlay(alignment: .bottom) { Ink.line.frame(height: 1) }.padding(.top, 8).id(hint.id).transition(.opacity)
        }
    }
}

extension Insight {
    /// Its title without the name of the server, which stands beside it.
    var words: String {
        guard !server.isEmpty else { return title }
        guard title.hasPrefix(server + " ") else { return title.replacing(" of \(server) ", with: " ") }
        let rest = title.dropFirst(server.count + 1)
        return rest.prefix(1).uppercased() + rest.dropFirst()
    }
}

/// Beside the overview while no server is picked: what runs, what is next, what
/// is open and what happened.
private struct FleetDetails: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        let features = model.features, now = model.isDemo ? Demo.now : .now
        let events = Occasion.all(model.history.events), new = events.filter { $0.at > model.looked }.suffix(9), old = events.filter { $0.at <= model.looked }.suffix(new.isEmpty ? 6 : 3).reversed()
        // First what one has missed: on a live display most changes go unseen.
        if !new.isEmpty { Part(title: "Since you last looked, \(model.looked.formatted(.dateTime.hour().minute()))") { ForEach(Array(new)) { Happened(what: $0) } } }
        let running = features.jobs.filter { !$0.isOver }, next = features.schedules.schedules.compactMap { item in item.next?.first.map { (item, $0) } }.sorted { $0.1 < $1.1 }.prefix(4)
        if !model.jobs.active.isEmpty || !running.isEmpty || !model.moving.isEmpty {
            Part(title: "Running") {
                ForEach(model.jobs.active) { Fact(name: $0.words, about: $0.total == 1 ? $0.results?.first?.server ?? "" : "\($0.total) servers", value: $0.total > 1 ? $0.progress.percent : "") }
                ForEach(running) { Fact(name: $0.title, about: $0.server, value: span(now.timeIntervalSince($0.started))) }
                ForEach(model.moving) { Fact(name: $0.title, about: $0.way, value: $0.progress.percent) }
            }
        }
        if !next.isEmpty { Part(title: "Next") { ForEach(Array(next), id: \.0.id) { Fact(name: $0.0.name, about: $0.0.server, value: $0.1.formatted(.dateTime.hour().minute())) } } }
        let open = features.tunnels.filter(\.isOpen)
        if !open.isEmpty { Part(title: "Tunnels") { ForEach(open.prefix(4)) { Fact(name: ":\($0.localPort)", about: "\($0.server):\($0.port)", value: $0.since.map { span(now.timeIntervalSince($0)) } ?? "", code: true) } } }
        if new.isEmpty || !old.isEmpty {
            Part(title: new.isEmpty ? "Recent" : "Before") {
                if events.isEmpty { Text("Nothing in the last day").font(.reading).foregroundStyle(Ink.text2) }
                ForEach(Array(old)) { Happened(what: $0) }
            }
        }
    }
}

/// Something that happened, on one server or the same on several at once.
struct Occasion: Identifiable {
    var event: ActivityEvent
    var servers: [String]
    var id: String { event.id }
    var at: Date { event.at }

    static func all(_ events: [ActivityEvent]) -> [Occasion] {
        events.sorted { $0.at < $1.at }.reduce(into: []) { all, event in
            let server = event.server.map { [$0] } ?? []
            if let i = all.lastIndex(where: { $0.event.kind == event.kind && $0.event.title == event.title && $0.event.detail == event.detail && event.at.timeIntervalSince($0.at) < 600 }) {
                all[i].servers += server.filter { !all[i].servers.contains($0) }
            } else { all.append(Occasion(event: event, servers: server)) }
        }
    }
}

/// An occasion in one line, and a way to the server it was about.
private struct Happened: View {
    @Environment(AppModel.self) private var model
    var what: Occasion
    var body: some View {
        let event = what.event
        // Where comes first: in a narrow column the end is cut off.
        let place = what.servers.count > 1 ? "\(what.servers.count) servers" : what.servers.first.map { event.title.contains($0) ? "" : $0 } ?? ""
        let more = [place, event.brief].filter { !$0.isEmpty }.joined(separator: ", ")
        Button { if what.servers.count == 1, model.server(what.servers[0]) != nil { model.pick(what.servers[0]) } else { model.show(.activity) } } label: {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                if event.kind == .offline || event.kind == .alert { Sign(kind: event.kind == .offline ? .failed : .warning) }
                Text("\(event.title) \(Text(more).foregroundStyle(Ink.text2))").lineLimit(2).fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 6)
                Text(event.at, format: .dateTime.hour().minute()).foregroundStyle(Ink.text3).monospacedDigit().lineLimit(1).fixedSize()
            }
            .font(.reading).padding(.vertical, 4).contentShape(Rectangle()).help(event.detail)
        }
        .buttonStyle(.plain)
    }
}

/// A length of time, short: "41 s", "18 min", "2 h", "3 d".
func span(_ seconds: TimeInterval) -> String {
    switch seconds {
    case ..<60: "\(max(0, Int(seconds))) s"
    case ..<3600: "\(Int(seconds / 60)) min"
    case ..<172_800: "\(Int(seconds / 3600)) h"
    default: "\(Int(seconds / 86_400)) d"
    }
}
