// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

public extension Feature {
    /// A port of a server: what listens there, and who can reach it.
    struct Port: Decodable, Sendable, Identifiable, Hashable {
        public var port: Int
        /// The last one of several in a row.
        public var to: Int?
        public var `protocol`: String
        /// Nil when nobody can tell, such as without the rights to read the firewall.
        public var open: Bool?
        public var listening: Bool
        public var name, program, from, address: String?
        /// Fleet itself comes in here.
        public var yours: Bool?
        /// Only programs of the server itself reach it.
        public var local: Bool?
        public var web: Bool?

        public var id: String { "\(port)/\(`protocol`)/\(address ?? "")/\(from ?? "")" }
        public var shown: String { (to.map { "\(port)–\($0)" } ?? "\(port)") + (`protocol` == "tcp" ? "" : " " + `protocol`.uppercased()) }
        public var what: String { [name, program].compactMap(\.self).first { !$0.isEmpty } ?? "" }
    }

    struct Ports: Decodable, Sendable {
        public struct Firewall: Decodable, Sendable, Hashable { public var enabled: Bool?; public var kind, error: String? }
        public var ports: [Port]?
        public var rules: [String]?
        public var firewall: Firewall?
        public var error: String?
        public var asOf: Date?
    }

    /// What became of a change to a firewall. It goes back unless it is kept.
    struct PortChange: Decodable, Sendable { public var changed: Bool }
}

public extension FleetClient {
    func ports(of server: String, refresh: Bool = false) async throws -> Feature.Ports { try await get("/api/app/ports/list", [("server", server)] + (refresh ? [("refresh", "1")] : [])) }
    func firewallRules(of server: String) async throws -> [String] {
        let answer: Feature.Ports = try await get("/api/app/ports/firewall", [("server", server)])
        return answer.rules ?? []
    }
    @discardableResult func setPort(_ port: Int, _ name: String, open: Bool, on server: String, confirmed: Bool) async throws -> Bool {
        let answer: Feature.PortChange = try await post("/api/app/ports/set", json: ["server": .text(server), "port": .number(port), "protocol": .text(name), "open": .flag(open), "confirmed": .flag(confirmed)])
        return answer.changed
    }
    @discardableResult func switchFirewall(_ on: Bool, server: String, confirmed: Bool) async throws -> Bool {
        let answer: Feature.PortChange = try await post("/api/app/ports/firewall", json: ["server": .text(server), "enabled": .flag(on), "confirmed": .flag(confirmed)])
        return answer.changed
    }
    @discardableResult func addFirewallRule(_ rule: String, server: String, confirmed: Bool) async throws -> Bool {
        let answer: Feature.PortChange = try await post("/api/app/ports/rule", json: ["server": .text(server), "rule": .text(rule), "confirmed": .flag(confirmed)])
        return answer.changed
    }
}
