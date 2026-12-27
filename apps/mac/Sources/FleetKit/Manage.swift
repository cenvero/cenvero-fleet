// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

public extension Feature {
    /// A setting of Fleet with all one has to know to change it.
    struct Setting: Decodable, Sendable, Identifiable, Hashable {
        public struct Option: Decodable, Sendable, Hashable { public var value, title: String }
        public var key, section, title, help, kind: String
        public var value: SettingValue
        public var `default`: SettingValue?
        public var choices: [Option]?
        public var min, max: Int?
        public var restart: Bool?
        public var warning: String?
        public var id: String { key }
    }

    /// When a reading is worth a warning, in percent.
    struct Limits: Codable, Sendable, Hashable {
        public struct Limit: Codable, Sendable, Hashable {
            public var warning, critical: Double
            public init(warning: Double, critical: Double) { self.warning = warning; self.critical = critical }
        }
        public var cpu, memory, disk: Limit
        /// How often a message about the same comes again; 0 is only once.
        public var repeatHours: Double
        public init(cpu: Limit, memory: Limit, disk: Limit, repeatHours: Double) { (self.cpu, self.memory, self.disk, self.repeatHours) = (cpu, memory, disk, repeatHours) }
        /// What counts while nobody has said anything else.
        public static let usual = Limits(cpu: .init(warning: 80, critical: 90), memory: .init(warning: 85, critical: 95), disk: .init(warning: 85, critical: 95), repeatHours: 6)
    }

    struct BackupContents: Decodable, Sendable {
        public var created: Date
        public var bytes: Int64
        public var version, alias, problem: String?
        public var servers: Int
        public var keys, secrets: Bool
    }

    /// Fleet's own small program on a server.
    struct Agent: Decodable, Sendable, Identifiable, Hashable {
        public var server, state: String
        public var version: String?
        public var offline: Bool?
        public var seen: Date?
        public var id: String { server }
    }
    struct Agents: Decodable, Sendable { public var version: String; public var agents: [Agent] }
    struct AgentRounds: Decodable, Sendable {
        public struct Last: Decodable, Sendable, Hashable { public var at: Date; public var updated, current, failed, left: Int?; public var failedOn: [String]?; public var error: String? }
        public var enabled: Bool
        public var updates, running: Bool?
        public var why: String?
        public var next: Date?
        public var last: Last?
    }

    /// Servers that connect to Fleet by themselves.
    struct Enrolling: Decodable, Sendable {
        public struct Server: Decodable, Sendable, Identifiable, Hashable { public var server, state: String; public var until, arrived: Date?; public var id: String { server } }
        public var servers: [Server]
        public var listening: Bool?
        public var port: Int?
        public var addresses: [String]?
    }
    /// The code comes only once.
    struct Enrollment: Decodable, Sendable {
        public var server, code, controller, fingerprint, byHand: String
        public var until: Date
        public var line, script, note: String?
    }

    /// A program on this computer that can learn how to use Fleet.
    struct Helper: Decodable, Sendable, Identifiable, Hashable {
        public var id, name, state: String
        public var found: Bool
        public var files: [String]?
        public var error: String?
    }

    /// A template as a whole.
    struct TemplateText: Codable, Sendable, Hashable {
        public struct Service: Codable, Sendable, Hashable {
            public var name: String
            public var logPath: String?
            public var critical: Bool
            public var action: String?
            public init(name: String, critical: Bool = false, logPath: String? = nil, action: String? = nil) { self.name = name; self.critical = critical; self.logPath = logPath; self.action = action }
        }
        public var name: String
        public var description: String?
        public var services: [Service]
        public var ports: [Int]
        public var rules: [String]
        public var firewall: Bool?
        public init(name: String, description: String? = nil, services: [Service] = [], ports: [Int] = [], rules: [String] = [], firewall: Bool? = nil) {
            (self.name, self.description, self.services, self.ports, self.rules, self.firewall) = (name, description, services, ports, rules, firewall)
        }
    }
    struct TemplatePlan: Decodable, Sendable {
        public struct Step: Decodable, Sendable, Hashable { public var title, state: String }
        public var steps: [Step]
        public var changes: Int
    }
}

/// On or off, a number, or a text.
public enum SettingValue: Codable, Sendable, Hashable {
    case flag(Bool), number(Double), text(String)
    public init(from decoder: any Decoder) throws {
        let container = try decoder.singleValueContainer()
        if let flag = try? container.decode(Bool.self) { self = .flag(flag) } else if let number = try? container.decode(Double.self) { self = .number(number) } else { self = .text(try container.decode(String.self)) }
    }
    public func encode(to encoder: any Encoder) throws {
        var container = encoder.singleValueContainer()
        switch self {
        case .flag(let value): try container.encode(value)
        case .number(let value): if value == value.rounded() { try container.encode(Int(value)) } else { try container.encode(value) }
        case .text(let value): try container.encode(value)
        }
    }
    public var words: String { switch self { case .flag(let on): on ? "On" : "Off"; case .number(let n): n.formatted(); case .text(let text): text } }
}

public extension FleetClient {
    func settings() async throws -> [Feature.Setting] { struct Answer: Decodable { var settings: [Feature.Setting] }; let answer: Answer = try await get("/api/app/settings/list"); return answer.settings }
    func save(_ setting: Feature.Setting, to value: SettingValue, confirmed: Bool) async throws {
        struct Order: Encodable { var key: String; var value, previous: SettingValue; var confirmed: Bool }
        struct Answer: Decodable {}
        let _: Answer = try await post("/api/app/settings/save", encoded: Order(key: setting.key, value: value, previous: setting.value, confirmed: confirmed))
    }

    func limits() async throws -> Feature.Limits { try await get("/api/app/alerts/limits") }
    func saveLimits(_ limits: Feature.Limits, before: Feature.Limits) async throws {
        struct Order: Encodable { var cpu, memory, disk: Feature.Limits.Limit; var repeatHours: Double; var previous: Feature.Limits }
        struct Answer: Decodable {}
        let _: Answer = try await post("/api/app/alerts/limits", encoded: Order(cpu: limits.cpu, memory: limits.memory, disk: limits.disk, repeatHours: limits.repeatHours, previous: before))
    }

    /// Without an address the one there is stays. No answer ever has it.
    /// inside: the address may be in the user's own network. Without it Fleet sends nothing to one that is.
    func saveNotice(_ id: String?, kind: String, address: String, events: [String], inside: Bool) async throws {
        try await post("/api/app/notify/save", json: ["id": .text(id ?? ""), "kind": .text(kind), "url": .text(address), "events": .list(events), "internal": .flag(inside)])
    }
    func removeNotice(_ id: String) async throws { try await post("/api/app/notify/remove", [("id", id)]) }
    /// Sends one message now. Nil when it arrived, otherwise why not.
    func tryNotice(_ id: String) async throws -> String? {
        struct Answer: Decodable { var arrived: Bool; var error: String? }
        let answer: Answer = try await post("/api/app/notify/test", [("id", id)])
        return answer.arrived ? nil : answer.error ?? "It did not arrive"
    }

    func removeBackup(_ file: String) async throws { try await post("/api/app/backups/remove", [("file", file)]) }
    func checkBackup(_ file: String) async throws -> Feature.BackupContents { try await get("/api/app/backups/check", [("file", file)]) }
    func scheduleBackups(every: String, keep: Int, folder: String) async throws { try await post("/api/app/backups/schedule", json: ["every": .text(every), "keep": .number(keep), "folder": .text(folder)]) }

    func agents() async throws -> Feature.Agents { try await get("/api/app/agents/list") }
    func agentRounds() async throws -> Feature.AgentRounds { try await get("/api/app/agents/auto") }
    func setAgentRounds(_ on: Bool) async throws -> Feature.AgentRounds { try await post("/api/app/agents/auto", json: ["enabled": .flag(on)]) }
    func updateAgents(_ servers: [String], confirmed: Bool) async throws -> String {
        struct Answer: Decodable { var id: String }
        let answer: Answer = try await post("/api/app/agents/update", json: (servers.isEmpty ? ["all": .flag(true)] : ["servers": .list(servers)]).merging(["at_once": .number(1), "confirmed": .flag(confirmed)]) { $1 })
        return answer.id
    }

    func enrolling() async throws -> Feature.Enrolling { try await get("/api/app/enroll/list") }
    func enroll(_ name: String, address: String, confirmed: Bool) async throws -> Feature.Enrollment { try await post("/api/app/enroll/start", json: ["name": .text(name), "address": .text(address), "confirmed": .flag(confirmed)]) }
    func cancelEnroll(_ name: String) async throws { try await post("/api/app/enroll/cancel", [("name", name)]) }

    func helpers() async throws -> [Feature.Helper] { struct Answer: Decodable { var agents: [Feature.Helper] }; let answer: Answer = try await get("/api/app/helpers/agents"); return answer.agents }
    func teach(_ helper: String, _ on: Bool, confirmed: Bool) async throws { try await post(on ? "/api/app/helpers/install" : "/api/app/helpers/remove", json: ["id": .text(helper), "confirmed": .flag(confirmed)]) }

    /// Starts it like a command; its answers come the same way.
    func runScript(_ name: String, on servers: [String], confirmed: Bool) async throws -> String {
        struct Answer: Decodable { var id: String }
        let answer: Answer = try await post("/api/app/scripts/run", json: ["name": .text(name), "servers": .list(servers), "confirmed": .flag(confirmed)])
        return answer.id
    }

    func template(_ name: String) async throws -> Feature.TemplateText {
        struct Answer: Decodable { var template: Feature.TemplateText }
        let answer: Answer = try await get("/api/app/templates/template", [("name", name)])
        return answer.template
    }
    func saveTemplate(_ text: Feature.TemplateText, before: Feature.TemplateText?) async throws {
        struct Order: Encodable { var name: String; var description: String?; var services: [Feature.TemplateText.Service]; var ports: [Int]; var rules: [String]; var firewall: Bool?; var new: Bool; var previous: Feature.TemplateText? }
        struct Answer: Decodable {}
        let _: Answer = try await post("/api/app/templates/save", encoded: Order(name: text.name, description: text.description, services: text.services, ports: text.ports, rules: text.rules, firewall: text.firewall, new: before == nil, previous: before))
    }
    func removeTemplate(_ name: String) async throws { try await post("/api/app/templates/remove", [("name", name)]) }
    func planTemplate(_ name: String, on server: String) async throws -> Feature.TemplatePlan { try await post("/api/app/templates/plan", json: ["name": .text(name), "server": .text(server)]) }
    func applyTemplate(_ name: String, on server: String, confirmed: Bool) async throws { try await post("/api/app/templates/apply", json: ["name": .text(name), "server": .text(server), "confirmed": .flag(confirmed)]) }
}
