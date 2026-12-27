// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

/// What the daemon says about the features besides servers, files and
/// playbooks. Fields the app does not use are left out.
public enum Feature {
    // MARK: The frame of the app

    /// What the first page shows about each feature. A part that is missing is
    /// not known, which is not the same as nothing.
    public struct Glance: Decodable, Sendable {
        public struct Tunnels: Decodable, Sendable { public struct First: Decodable, Sendable { public var name, server: String; public var port, localPort: Int }; public var open: Int; public var first: First? }
        public struct Schedules: Decodable, Sendable { public struct Next: Decodable, Sendable { public var name, server: String; public var at: Date }; public var total: Int; public var next: Next? }
        public struct Jobs: Decodable, Sendable { public var running: Int; public var failedToday: Int? }
        public struct Files: Decodable, Sendable { public var moving, syncs: Int }
        public struct Secrets: Decodable, Sendable { public var total: Int; public var oldest: Date? }
        public struct Total: Decodable, Sendable { public var total: Int }
        public struct Rules: Decodable, Sendable { public var never, ask, hide: Int }
        public struct Keys: Decodable, Sendable { public var algorithm: String; public var postQuantum: Bool; public var since: Date? }
        public struct Backup: Decodable, Sendable { public var last: Date?; public var bytes: Int64? }
        public struct Notify: Decodable, Sendable { public var targets: Int }
        public struct Health: Decodable, Sendable { public var ok, problems: Int; public var asOf: Date? }
        public struct Drift: Decodable, Sendable { public var servers, changed: Int; public var asOf: Date? }
        public var tunnels: Tunnels?
        public var schedules: Schedules?
        public var jobs: Jobs?
        public var files: Files?
        public var secrets: Secrets?
        public var tokens, templates, scripts: Total?
        public var rules: Rules?
        public var keys: Keys?
        public var backup: Backup?
        public var notify: Notify?
        public var health: Health?
        public var drift: Drift?
        public init() {}
    }

    /// Something that goes on or waits.
    public struct Now: Decodable, Sendable, Identifiable, Hashable {
        public var id, kind, title, state: String
        public var server, detail: String?
        public var servers: [String]?
        public var progress: Double?
        public var started, until: Date?
    }

    // MARK: Work

    public struct Tunnel: Decodable, Sendable, Identifiable, Hashable {
        public var id, name, server, host, state: String
        public var port, localPort: Int
        public var error: String?
        public var since: Date?
        public var keep: Bool?
        public var connections: Int?
        public var sent, received: Int64?
        public var isOpen: Bool { state == "open" }
    }
    /// Something that listens on a server.
    public struct Listener: Decodable, Sendable, Identifiable, Hashable {
        public var id: Int { port }
        public var port: Int
        public var name, program: String?
        public var web: Bool?
    }

    public struct Schedule: Decodable, Sendable, Identifiable, Hashable {
        public var id: String { server + "/" + name }
        public var server, name, schedule, command: String
        public var words, zone, error: String?
        public var next: [Date]?
        public var managed: Bool?
    }
    /// How a server answered, and when.
    public struct Asked: Decodable, Sendable, Hashable { public var server: String; public var asOf: Date?; public var error: String? }
    public struct Schedules: Decodable, Sendable { public var schedules: [Schedule]; public var servers: [Asked]?; public var refreshing: Bool?; public init() { schedules = [] } }

    public struct BackgroundJob: Decodable, Sendable, Identifiable, Hashable {
        public var id: Int
        public var name: String?
        public var server, command, status: String
        public var exitCode: Int?
        public var started: Date
        public var finished: Date?
        public var lostReason, stoppedBy: String?
        public var isOver: Bool { status != "running" }
        public var title: String { name.flatMap { $0.isEmpty ? nil : $0 } ?? command }
        /// "done" only says that it is over; how it ended is in its exit code.
        public var failed: Bool { status == "failed" || status == "lost" || status == "done" && exitCode ?? 0 != 0 }
        public var words: String {
            switch status {
            case "running": "Running"
            case "stopped": "Stopped"
            case "lost": "Lost"
            default: failed ? "Failed, exit \(exitCode ?? 1)" : "Done"
            }
        }
    }

    /// A change that goes back by itself.
    public struct Guard: Decodable, Sendable, Identifiable, Hashable {
        public var id, server, state: String
        public var title, command, undo: String?
        public var until, created: Date?
        public var isWaiting: Bool { state == "waiting" }
    }

    public struct Script: Decodable, Sendable, Identifiable, Hashable { public var id: String { name }; public var name: String; public var title, text: String?; public var lines: Int?; public var changed: Date? }
    public struct Template: Decodable, Sendable, Identifiable, Hashable { public var id: String { name }; public var name: String; public var description: String?; public var services: Int?; public var ports: [Int]?; public var usedBy: [String]? }

    // MARK: Security

    public struct Secret: Decodable, Sendable, Identifiable, Hashable {
        public struct Use: Decodable, Sendable, Hashable { public var kind, name: String }
        public var id: String { name }
        public var name: String
        public var created: Date
        public var usedBy: [Use]?
    }

    public struct Token: Decodable, Sendable, Identifiable, Hashable {
        public struct Use: Decodable, Sendable, Hashable { public var count: Int; public var last: Date? }
        public var id: String { prefix }
        public var prefix, name: String
        public var kind: String?
        public var servers, groups, allowCommands, denyCommands, allowSecrets: [String]?
        public var readOnlyDefault, destructiveAllowed: Bool?
        /// False for one without any limit.
        public var scoped, expired: Bool?
        public var created: Date
        public var expires: Date?
        public var use: Use?
    }
    public struct Rules: Codable, Sendable, Hashable {
        public var never, ask, hide: [String]
        public var hideUsual: Bool
        public init(never: [String] = [], ask: [String] = [], hide: [String] = [], hideUsual: Bool = true) { (self.never, self.ask, self.hide, self.hideUsual) = (never, ask, hide, hideUsual) }
    }
    public struct Keys: Decodable, Sendable {
        public struct Key: Decodable, Sendable, Hashable { public var algorithm, fingerprint: String; public var role: String?; public var postQuantum, current: Bool; public var since: Date? }
        public struct Holder: Decodable, Sendable, Hashable { public var server, state: String }
        public var keys: [Key]
        public var servers: [Holder]?
    }
    /// What a new key would mean. The lists name servers.
    public struct KeyPlan: Decodable, Sendable {
        public var algorithm: String?
        public var postQuantum: Bool?
        public var direct, reverse, own, offline, onOldKey, blockers: [String]?
        /// The last change did not end; the next one finishes it first.
        public var interrupted: Bool?
        /// Some servers are getting the new kind of key right now.
        public var moving: Bool?
        public var canMove: Bool?
    }
    public struct LogEntry: Decodable, Sendable, Identifiable, Hashable { public var id: String; public var at: Date; public var who, action: String; public var server, target, kind, detail: String? }
    public struct LogPage: Decodable, Sendable { public var entries: [LogEntry]; public var more: Bool?; public var next: String?; public init(entries: [LogEntry]) { self.entries = entries } }
    public struct LogProof: Decodable, Sendable { public var supported, intact: Bool; public var entries, unchecked: Int?; public var problems: [String]? }
    /// Servers that belong together by their tags; also those that join later.
    public struct TagGroup: Decodable, Sendable, Identifiable, Hashable { public var id: String { expr }; public var name, expr: String; public var servers: [String]? }

    // MARK: Looking after things

    public struct HealthReport: Decodable, Sendable {
        public struct Check: Decodable, Sendable, Identifiable, Hashable { public struct Fix: Decodable, Sendable, Hashable { public var task: String }; public var id, state, title: String; public var detail: String?; public var fix: Fix? }
        public struct Row: Decodable, Sendable, Identifiable, Hashable { public var id: String { server }; public var server, state: String; public var checks: [Check]; public var asOf: Date?; public var error: String?; public init(server: String, state: String, checks: [Check], asOf: Date?, error: String?) { (self.server, self.state, self.checks, self.asOf, self.error) = (server, state, checks, asOf, error) } }
        public var servers: [Row]
        public var refreshing: Bool?
    }
    public struct Drift: Decodable, Sendable {
        public struct File: Decodable, Sendable, Identifiable, Hashable {
            public var id: String { path }
            public var path, state: String
            public var seen: Date?
            /// Why it could not be looked at, or why it is not followed where it leads.
            public var why: String?
            /// What is different besides the content, in sentences without the file's name.
            public var changes: [String]?
            /// Where it leads, when it is a link.
            public var link: String?
            /// Captured by an older Fleet, without owner and permissions.
            public var contentOnly: Bool?
            public var isAsItWas: Bool { state == "unchanged" }
            /// Only a person can put a link right that somebody else has made.
            public var canBeDecided: Bool { state == "missing" || state == "changed" && why == nil }
        }
        public struct Row: Decodable, Sendable, Identifiable, Hashable { public var id: String { server }; public var server: String; public var captured, checked: Date?; public var files: [File]; public var error: String? }
        public var servers: [Row]
    }
    public struct Sync: Decodable, Sendable, Identifiable, Hashable {
        public var id, server, local, remote, state: String
        public var name, from, error, heldWhy: String?
        public var files, held, skipped: Int?
        public var noDelete, keep: Bool?
        public var progress: Double?
        public var last, since: Date?
    }
    public struct Backups: Decodable, Sendable {
        public struct Backup: Decodable, Sendable, Identifiable, Hashable { public var id: String { file }; public var file: String; public var created: Date; public var bytes: Int64 }
        public struct Plan: Decodable, Sendable, Hashable { public var every: String?; public var keep: Int?; public var folder, error: String?; public var next: Date? }
        public var backups: [Backup]
        public var schedule: Plan?
        public var making: Bool?
    }
    public struct Notices: Decodable, Sendable {
        public struct Target: Decodable, Sendable, Identifiable, Hashable { public var id, kind, shown: String; public var events: [String]; public var signed, `internal`: Bool? }
        public struct Kind: Decodable, Sendable, Identifiable, Hashable { public var id, title: String }
        public var targets: [Target]
        public var events: [Kind]
    }
}

public extension FleetClient {
    // MARK: The frame of the app

    func glance() async throws -> Feature.Glance { try await get("/api/app/glance") }
    func now() async throws -> [Feature.Now] { struct Answer: Decodable { var items: [Feature.Now] }; let answer: Answer = try await get("/api/app/now"); return answer.items }

    // MARK: Tunnels

    func tunnels() async throws -> [Feature.Tunnel] { struct Answer: Decodable { var tunnels: [Feature.Tunnel] }; let answer: Answer = try await get("/api/app/tunnels/list"); return answer.tunnels }
    /// What a tunnel could lead to on a server.
    func listeners(on server: String) async throws -> [Feature.Listener] { struct Answer: Decodable { var services: [Feature.Listener] }; let answer: Answer = try await get("/api/app/tunnels/suggest", [("server", server)]); return answer.services }
    func openTunnel(_ name: String, to host: String, _ port: Int, on server: String, localPort: Int, keep: Bool) async throws -> Feature.Tunnel {
        struct Order: Encodable { var name, server, host: String; var port, localPort: Int; var keep: Bool }
        struct Answer: Decodable { var tunnel: Feature.Tunnel }
        let answer: Answer = try await post("/api/app/tunnels/open", encoded: Order(name: name, server: server, host: host, port: port, localPort: localPort, keep: keep))
        return answer.tunnel
    }
    func closeTunnel(_ id: String) async throws { try await post("/api/app/tunnels/close", [("id", id)]) }
    func forgetTunnel(_ id: String) async throws { try await post("/api/app/tunnels/forget", [("id", id)]) }

    // MARK: Schedules, jobs and changes that go back

    func schedules(refresh: Bool = false) async throws -> Feature.Schedules { try await get("/api/app/schedules/list", refresh ? [("refresh", "1")] : []) }
    func saveSchedule(_ name: String, _ schedule: String, _ command: String, on servers: [String], confirmed: Bool = false) async throws {
        try await post("/api/app/schedules/save", json: ["servers": .list(servers), "name": .text(name), "schedule": .text(schedule), "command": .text(command), "previous": .none, "confirmed": .flag(confirmed)])
    }
    func removeSchedule(_ item: Feature.Schedule) async throws { try await post("/api/app/schedules/remove", json: ["server": .text(item.server), "name": .text(item.name)]) }
    func runSchedule(_ item: Feature.Schedule, confirmed: Bool = false) async throws { try await post("/api/app/schedules/run", json: ["server": .text(item.server), "name": .text(item.name), "confirmed": .flag(confirmed)]) }

    func backgroundJobs() async throws -> [Feature.BackgroundJob] { struct Answer: Decodable { var jobs: [Feature.BackgroundJob] }; let answer: Answer = try await get("/api/app/jobs/list"); return answer.jobs }
    func startBackgroundJob(_ name: String, _ command: String, on server: String, confirmed: Bool = false) async throws {
        try await post("/api/app/jobs/start", json: ["server": .text(server), "name": .text(name), "command": .text(command), "confirmed": .flag(confirmed)])
    }
    func stopBackgroundJob(_ id: Int) async throws { try await post("/api/app/jobs/stop", [("id", "\(id)")]) }
    func forgetBackgroundJob(_ id: Int) async throws { try await post("/api/app/jobs/forget", [("id", "\(id)")]) }

    func guards() async throws -> [Feature.Guard] { struct Answer: Decodable { var guards: [Feature.Guard] }; let answer: Answer = try await get("/api/app/guards/list"); return answer.guards }
    func keep(_ change: Feature.Guard) async throws { try await post("/api/app/guards/keep", [("id", change.id)]) }
    func undo(_ change: Feature.Guard) async throws { try await post("/api/app/guards/undo", [("id", change.id)]) }

    func scripts() async throws -> [Feature.Script] { struct Answer: Decodable { var scripts: [Feature.Script] }; let answer: Answer = try await get("/api/app/scripts/list"); return answer.scripts }
    func script(_ name: String) async throws -> Feature.Script { struct Answer: Decodable { var script: Feature.Script }; let answer: Answer = try await get("/api/app/scripts/script", [("name", name)]); return answer.script }
    /// Before is its text as it was read; nil for a new one, which never replaces another.
    func saveScript(_ name: String, _ text: String, before: String?) async throws { try await post("/api/app/scripts/save", json: ["name": .text(name), "text": .text(text), "new": .flag(before == nil), "previous": before.map { JSON.text($0) } ?? JSON.none]) }
    func removeScript(_ name: String) async throws { try await post("/api/app/scripts/remove", json: ["name": .text(name)]) }
    func templates() async throws -> [Feature.Template] { struct Answer: Decodable { var templates: [Feature.Template] }; let answer: Answer = try await get("/api/app/templates/list"); return answer.templates }

    // MARK: Security

    func secrets() async throws -> [Feature.Secret] { struct Answer: Decodable { var secrets: [Feature.Secret] }; let answer: Answer = try await get("/api/app/secrets/list"); return answer.secrets }
    /// The value travels in the body of the request and never comes back.
    /// A new one never replaces another of that name.
    func setSecret(_ name: String, to value: String, isNew: Bool) async throws { try await post("/api/app/secrets/set", json: ["name": .text(name), "value": .text(value), "new": .flag(isNew)]) }
    func makeSecret(_ name: String, length: Int) async throws { try await post("/api/app/secrets/make", json: ["name": .text(name), "length": .number(length)]) }
    /// Another value for one that is there, thought of by the daemon.
    func rotateSecret(_ name: String, length: Int) async throws { try await post("/api/app/secrets/rotate", json: ["name": .text(name), "length": .number(length)]) }
    func removeSecret(_ name: String) async throws { try await post("/api/app/secrets/remove", json: ["name": .text(name)]) }

    func tokens() async throws -> [Feature.Token] { struct Answer: Decodable { var tokens: [Feature.Token] }; let answer: Answer = try await get("/api/app/tokens/list"); return answer.tokens }
    struct NewToken: Encodable, Sendable {
        public var name, kind: String
        public var servers, groups, allowCommands, denyCommands, allowSecrets: [String]
        public var readOnlyDefault, destructiveAllowed: Bool
        public var expires: Date?
        public init(name: String, kind: String, servers: [String], groups: [String] = [], allowCommands: [String], denyCommands: [String] = [], allowSecrets: [String] = [], readOnlyDefault: Bool, destructiveAllowed: Bool, expires: Date?) {
            (self.name, self.kind, self.servers, self.groups, self.allowCommands, self.denyCommands, self.allowSecrets) = (name, kind, servers, groups, allowCommands, denyCommands, allowSecrets)
            (self.readOnlyDefault, self.destructiveAllowed, self.expires) = (readOnlyDefault, destructiveAllowed, expires)
        }
    }
    /// Returns the value, which the daemon never tells again.
    func createToken(_ token: NewToken) async throws -> String { struct Answer: Decodable { var value: String }; let answer: Answer = try await post("/api/app/tokens/create", encoded: token); return answer.value }
    func tagGroups() async throws -> [Feature.TagGroup] { struct Answer: Decodable { var groups: [Feature.TagGroup]? }; let answer: Answer = try await get("/api/app/tags/list"); return answer.groups ?? [] }

    func keyPlan() async throws -> Feature.KeyPlan { try await get("/api/app/keys/plan") }
    /// Gives all servers a new key, or moves them to one that is safe against quantum computers.
    func changeKey(move: Bool, leaveOut: Bool) async throws -> String {
        struct Answer: Decodable { var id: String }
        let answer: Answer = try await post(move ? "/api/app/keys/move" : "/api/app/keys/rotate", json: move ? ["confirmed": .flag(true)] : ["skip_unreachable": .flag(leaveOut), "confirmed": .flag(true)])
        return answer.id
    }
    func logPage(_ words: String = "", kind: String = "", before: String? = nil) async throws -> Feature.LogPage {
        try await get("/api/app/log/list", [("limit", "100")] + [("q", words), ("kind", kind), ("before", before ?? "")].filter { !$0.1.isEmpty })
    }
    func proveLog() async throws -> Feature.LogProof { try await get("/api/app/log/verify") }
    func revokeToken(_ prefix: String) async throws { try await post("/api/app/tokens/revoke", [("prefix", prefix)]) }

    func rules() async throws -> Feature.Rules { try await get("/api/app/rules/list") }
    func saveRules(_ rules: Feature.Rules, before: Feature.Rules) async throws {
        struct Order: Encodable { var never, ask, hide: [String]; var hideUsual: Bool; var previous: Feature.Rules }
        struct Nothing: Decodable {}
        let _: Nothing = try await post("/api/app/rules/save", encoded: Order(never: rules.never, ask: rules.ask, hide: rules.hide, hideUsual: rules.hideUsual, previous: before))
    }
    func keys() async throws -> Feature.Keys { try await get("/api/app/keys/list") }
    // MARK: Looking after things

    func health(refresh: Bool = false) async throws -> Feature.HealthReport { try await get("/api/app/health/list", refresh ? [("refresh", "1")] : []) }
    func drift() async throws -> Feature.Drift { try await get("/api/app/drift/list") }
    func syncs() async throws -> [Feature.Sync] { struct Answer: Decodable { var syncs: [Feature.Sync] }; let answer: Answer = try await get("/api/app/syncs/list"); return answer.syncs }
    func backups() async throws -> Feature.Backups { try await get("/api/app/backups/list") }
    func makeBackup() async throws { try await post("/api/app/backups/make", json: [:]) }
    func notices() async throws -> Feature.Notices { try await get("/api/app/notify/list") }
}
