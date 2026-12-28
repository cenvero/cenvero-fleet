// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// What belongs together for a person who wants to get something done. There are
/// few of them, and each says in the side bar what is inside.
enum Room: String, CaseIterable, Hashable {
    case connect, automate, maintain, protect

    var title: String { rawValue.capitalized }
    var symbol: String {
        switch self { case .connect: "link"; case .automate: "wand.and.stars"; case .maintain: "wrench.and.screwdriver"; case .protect: "shield" }
    }
    /// What is inside, in the words one looks for.
    var inside: String {
        switch self {
        case .connect: "Terminal, files, tunnels"
        case .automate: "Playbooks, schedules, scripts"
        case .maintain: "Updates, health, backups"
        case .protect: "Access, secrets, rules"
        }
    }
    var about: String {
        switch self {
        case .connect: "Work on your servers as if you sat in front of them"
        case .automate: "Do it once, and let Fleet repeat it"
        case .maintain: "Keep your servers up to date and healthy"
        case .protect: "Decide who may do what, and see who did"
        }
    }
    var pages: [Destination] {
        switch self {
        case .connect: [
            Destination(title: "Terminal", symbol: "terminal", page: .terminal, about: "Type commands on a server yourself", also: "shell ssh"),
            Destination(title: "Files", symbol: "folder", page: .files, about: "Copy files to and from a server, and change them", also: "sftp upload download edit"),
            Destination(title: "Tunnels", symbol: "point.topleft.down.to.point.bottomright.curvepath", page: .tunnels, needs: "tunnels", about: "Reach a database or a page that only the server can reach", also: "port forward"),
            Destination(title: "Run a command", symbol: "chevron.right.square", page: .run, about: "One command on many servers, and equal answers together", also: "exec several all"),
            Destination(title: "Compare", symbol: "square.split.2x1", page: .compare, about: "See in what two servers differ", also: "diff version package")]
        case .automate: [
            Destination(title: "Playbooks", symbol: "list.bullet.rectangle", page: .automation, automation: .playbooks, about: "Several steps in a row, on as many servers as you like", also: "ansible"),
            Destination(title: "Schedules", symbol: "clock", page: .automation, automation: .schedules, needs: "schedules", about: "Something a server does every night, or every Monday", also: "cron timer nightly"),
            Destination(title: "Scripts", symbol: "text.alignleft", page: .automation, automation: .scripts, needs: "scripts", about: "Commands you keep, ready to run again", also: "shell"),
            Destination(title: "Background jobs", symbol: "hourglass", page: .automation, automation: .jobs, needs: "jobs", about: "Long work that goes on when you close the app", also: "nohup long running"),
            Destination(title: "Templates", symbol: "square.on.square", page: .automation, automation: .templates, needs: "templates", about: "Set up the next server like the last one"),
            Destination(title: "AI helpers", symbol: "sparkles", page: .helpers, needs: "helpers", about: "Let an AI helper on this Mac use Fleet for you", also: "skill agent assistant")]
        case .maintain: [
            Destination(title: "Updates", symbol: "arrow.down.to.line", page: .updates, about: "Find new versions and install them, one server after the other", also: "apt patch upgrade"),
            Destination(title: "Health", symbol: "stethoscope", page: .health, needs: "health", about: "Check disk, memory, clock and more on every server", also: "checks doctor"),
            Destination(title: "Watched files", symbol: "doc.badge.clock", page: .watched, needs: "drift", about: "Know when a configuration has changed, and put it back", also: "drift changed"),
            Destination(title: "Backups", symbol: "externaldrive", page: .backups, needs: "backups", about: "Keep a copy of what Fleet knows", also: "export restore"),
            Destination(title: "Notifications", symbol: "bell", page: .notices, needs: "notify", about: "Get a message when something happens", also: "slack webhook chat")]
        case .protect: [
            Destination(title: "Approvals", symbol: "checkmark.circle", page: .approvals, about: "Say yes or no to what others want to do", also: "requests allow reject"),
            Destination(title: "Access", symbol: "person.badge.key", page: .security, security: .access, needs: "tokens", about: "Let a person, a script or an AI agent in, with limits", also: "token permission agent"),
            Destination(title: "Secrets", symbol: "lock", page: .security, security: .secrets, needs: "secrets", about: "Passwords that playbooks use and nobody can read", also: "password credentials"),
            Destination(title: "Rules", symbol: "hand.raised", page: .security, security: .rules, needs: "rules", about: "Commands that never run, or ask first", also: "policy forbid deny"),
            Destination(title: "Keys", symbol: "key", page: .security, security: .keys, needs: "keys", about: "How Fleet signs in to your servers", also: "ssh rotate post-quantum"),
            Destination(title: "Audit log", symbol: "text.book.closed", page: .security, security: .log, needs: "log", about: "Who did what, and when", also: "history")]
        }
    }
}

/// A place in the app.
struct Destination: Hashable {
    var title, symbol: String
    var page: AppModel.Page
    var automation: AppModel.Automation?
    var security: AppModel.Security?
    /// The feature the daemon has to offer for it.
    var needs: String?
    /// What one does there, in a sentence.
    var about = ""
    /// Other words for it, for the search.
    var also = ""

    static let home = Destination(title: "Home", symbol: "house", page: .home, also: "overview start")
    static let servers = Destination(title: "Servers", symbol: "server.rack", page: .servers)
    static let activity = Destination(title: "Activity", symbol: "waveform.path.ecg", page: .activity, also: "history events")
    static let main = [home, servers, activity]
    static let all = main + Room.allCases.flatMap(\.pages)
}

extension AppModel {
    func visit(_ place: Destination) {
        if let part = place.automation { show(automation: part) } else if let part = place.security { show(security: part) } else { show(place.page) }
    }
    func offers(_ place: Destination) -> Bool { isDemo || place.needs.map(features.has) ?? true }
    func pages(of room: Room) -> [Destination] { room.pages.filter(offers) }
    /// Where one is.
    var place: Destination? {
        if case .group(let name) = page { return Destination(title: name, symbol: "folder", page: page) }
        return Destination.all.first { $0.page == page && ($0.automation == nil || $0.automation == automation) && ($0.security == nil || $0.security == security) }
    }
    /// The room one is in.
    var room: Room? {
        if case .room(let room) = page { return room }
        return place.flatMap { place in Room.allCases.first { $0.pages.contains(place) } }
    }
    /// How much in a room waits for somebody.
    func asking(in room: Room) -> Int {
        switch room {
        case .protect: approvals.count { $0.status == "pending" }
        case .automate: books.asking.count
        default: 0
        }
    }

    /// How it stands at a place, in a word or two; nothing where there is nothing to say.
    func standing(_ place: Destination) -> (words: String, asks: Bool) {
        let f = features, glance = f.glance
        func count(_ n: Int?, _ one: String, _ many: String) -> (String, Bool) { ((n ?? 0) == 0 ? "" : n == 1 ? "1 \(one)" : "\(n!) \(many)", false) }
        switch place.page {
        case .servers: return count(servers.count, "server", "servers")
        case .approvals: let n = approvals.count { $0.status == "pending" }; return (n == 0 ? "" : "\(n) waiting for you", n > 0)
        case .terminal: return count(terminals.sessions.count, "open", "open")
        case .files: return count(moving.count, "being copied", "being copied")
        case .tunnels: return count(f.tunnels.count(where: \.isOpen), "open", "open")
        case .health: guard let health = glance.health else { return ("", false) }; return health.problems > 0 ? ("\(health.problems) to look at", true) : (health.ok > 0 ? "All fine" : "", false)
        case .updates: return waitingUpdates == 0 ? ("", false) : ("\(waitingUpdates) ready", false)
        case .watched: guard let drift = glance.drift else { return ("", false) }; return drift.changed > 0 ? ("\(drift.changed) changed", true) : (drift.servers > 0 ? "As they were" : "", false)
        case .backups: return (glance.backup?.last.map { "Last one \(ago($0))" } ?? "None yet", false)
        case .notices: return count(f.notices?.targets.count, "place", "places")
        case .automation:
            switch place.automation {
            case .playbooks: return books.asking.isEmpty ? count(books.library.playbooks.count + playbooks.library.playbooks.count, "playbook", "playbooks") : ("One asks you something", true)
            case .schedules: return count(f.schedules.schedules.count, "set up", "set up")
            case .scripts: return count(f.scripts.count, "script", "scripts")
            case .jobs: return count(f.jobs.count { !$0.isOver }, "running", "running")
            case .templates: return count(f.templates.count, "template", "templates")
            case nil: return ("", false)
            }
        case .security:
            switch place.security {
            case .access: return count(f.tokens.count, "has access", "have access")
            case .secrets: return count(f.secrets.count, "stored", "stored")
            case .rules: return count(f.rules.never.count + f.rules.ask.count + f.rules.hide.count, "rule", "rules")
            case .keys: return (glance.keys?.postQuantum == true ? "Safe" : "", false)
            default: return ("", false)
            }
        default: return ("", false)
        }
    }
}

// MARK: The page of a room

/// A room as one enters it: a sentence, and a large tile for each thing inside.
struct RoomPage: View {
    @Environment(AppModel.self) private var model
    var room: Room
    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 30) {
                VStack(alignment: .leading, spacing: 6) {
                    Text(room.title).font(.sized(32, .semibold)).tracking(-0.4).accessibilityAddTraits(.isHeader)
                    Text(room.about).font(.sized(17)).foregroundStyle(Ink.text2)
                }
                Tiles(places: model.pages(of: room))
            }
            .frame(maxWidth: 1080, alignment: .leading).padding(.horizontal, 44).padding(.vertical, 40).frame(maxWidth: .infinity)
        }
        .scrollBounceBehavior(.basedOnSize)
    }
}

/// Everything there is, room by room.
struct EverythingPage: View {
    @Environment(AppModel.self) private var model
    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 44) {
                Text("Everything Fleet can do").font(.sized(32, .semibold)).tracking(-0.4).accessibilityAddTraits(.isHeader)
                ForEach(Room.allCases, id: \.self) { room in
                    VStack(alignment: .leading, spacing: 16) {
                        VStack(alignment: .leading, spacing: 3) { Text(room.title).font(.sized(21, .semibold)); Text(room.about).font(.reading).foregroundStyle(Ink.text2) }
                        Tiles(places: model.pages(of: room))
                    }
                }
            }
            .frame(maxWidth: 1080, alignment: .leading).padding(.horizontal, 44).padding(.vertical, 40).frame(maxWidth: .infinity)
        }
    }
}

struct Tiles: View {
    @Environment(AppModel.self) private var model
    var places: [Destination]
    var body: some View {
        LazyVGrid(columns: [GridItem(.adaptive(minimum: 280 * Metrics.zoom), spacing: 16, alignment: .top)], spacing: 16) {
            ForEach(places, id: \.self) { place in
                let standing = model.standing(place)
                Tile(symbol: place.symbol, title: place.title, about: place.about, state: standing.words, asks: standing.asks) { model.visit(place) }
            }
        }
    }
}

/// Something to do, large enough to be read at a glance.
struct Tile: View {
    var symbol, title, about: String
    var state = ""
    var asks = false
    var go: () -> Void
    @State private var over = false

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: 16, style: .continuous)
        Button(action: go) {
            VStack(alignment: .leading, spacing: 0) {
                HStack(alignment: .top) {
                    Image(systemName: symbol).font(.sized(17)).foregroundStyle(Ink.text).frame(width: 40 * Metrics.zoom, height: 40 * Metrics.zoom).background(Ink.picked, in: RoundedRectangle(cornerRadius: 11, style: .continuous))
                    Spacer()
                    if !state.isEmpty { Text(state).font(.quiet).foregroundStyle(asks ? Ink.amber : Ink.text3).padding(.top, 3) }
                }
                Spacer(minLength: 16)
                Text(title).font(.sized(17, .semibold))
                Text(about).font(.sized(14)).foregroundStyle(Ink.text2).lineSpacing(2).lineLimit(2, reservesSpace: true).multilineTextAlignment(.leading).padding(.top, 4)
            }
            .padding(20).frame(maxWidth: .infinity, minHeight: 158 * Metrics.zoom, alignment: .leading)
            .background(over ? Ink.picked : Ink.hover, in: shape).contentShape(shape)
        }
        .buttonStyle(.plain).onHover { over = $0 }.moves(.pick, over).accessibilityLabel([title, about, state].filter { !$0.isEmpty }.joined(separator: ", "))
    }
}

/// Inside a room: what else is in it, above the page one is on.
struct RoomBar: View {
    @Environment(AppModel.self) private var model
    var room: Room
    var body: some View {
        ScrollView(.horizontal) {
            HStack(spacing: 6) {
                pill("All", "square.grid.2x2", false) { model.show(.room(room)) }.help("All of \(room.title)")
                ForEach(model.pages(of: room), id: \.self) { place in pill(place.title, nil, model.place == place) { model.visit(place) } }
            }
            .padding(.horizontal, Metrics.edge - 6).padding(.vertical, 12)
        }
        .scrollIndicators(.never).overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
    }

    private func pill(_ title: String, _ symbol: String?, _ here: Bool, _ go: @escaping () -> Void) -> some View {
        Pill(title: title, symbol: symbol, here: here, go: go)
    }
    private struct Pill: View {
        var title: String
        var symbol: String?
        var here: Bool
        var go: () -> Void
        @State private var over = false
        var body: some View {
            Button(action: go) {
                HStack(spacing: 7) { if let symbol { Image(systemName: symbol).font(.sized(12)) }; Text(title) }
                    .font(.sized(14, here ? .semibold : .regular)).foregroundStyle(here ? Ink.text : Ink.text2).padding(.horizontal, 14).frame(height: 34 * Metrics.zoom)
                    .background(here ? Ink.picked : over ? Ink.hover : .clear, in: Capsule()).contentShape(Capsule())
            }
            .buttonStyle(.plain).onHover { over = $0 }.accessibilityAddTraits(here ? .isSelected : [])
        }
    }
}
