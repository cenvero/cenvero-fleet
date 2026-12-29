// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

public extension Feature {
    /// How Fleet reaches a server, and what it uses there.
    struct Connection: Codable, Hashable, Sendable {
        public struct Login: Codable, Hashable, Sendable {
            public var user: String
            public var port: Int
            public var key: String
            public var sudo: Bool
            public init(user: String = "root", port: Int = 22, key: String = "", sudo: Bool = false) { (self.user, self.port, self.key, self.sudo) = (user, port, key, sudo) }
        }
        public struct Transfer: Codable, Hashable, Sendable {
            public var folder: String
            public var streams: Int
            public init(folder: String = "", streams: Int = 0) { (self.folder, self.streams) = (folder, streams) }
        }
        public var server, mode, address, key, identity: String
        public var port, defaultPort: Int
        public var managed: Bool
        public var login: Login
        public var transfer: Transfer

        public init(server: String, address: String, port: Int = 2222, identity: String = "", login: Login = Login(), transfer: Transfer = Transfer()) {
            (self.server, mode, self.address, key, self.identity) = (server, "direct", address, "", identity)
            (self.port, defaultPort, managed, self.login, self.transfer) = (port, 2222, true, login, transfer)
        }

        /// It connects to Fleet, not the other way round.
        public var callsHome: Bool { mode == "reverse" }

        /// Without the spaces that come along when something is pasted.
        public var tidy: Connection {
            var one = self
            func trim(_ text: inout String) { text = text.trimmingCharacters(in: .whitespacesAndNewlines) }
            trim(&one.address); trim(&one.key); trim(&one.login.user); trim(&one.login.key); trim(&one.transfer.folder)
            return one
        }

        /// What is wrong with it, before anybody is asked.
        public var problem: String? {
            let ports = 1...65535
            if !callsHome {
                if address.isEmpty || address.contains(where: \.isWhitespace) { return "A server needs an address" }
                if !ports.contains(port) { return "The port of the agent is a number from 1 to 65535" }
                if port == login.port { return "The agent and SSH cannot use the same port" }
            }
            if login.user.isEmpty || login.user.hasPrefix("-") || login.user.contains(where: \.isWhitespace) { return "The user to sign in with is one word" }
            return ports.contains(login.port) ? nil : "The SSH port is a number from 1 to 65535"
        }

        /// What to send so that the server is as it is here; nil when nothing changed.
        public func change(from before: Connection) -> Change? {
            func new<T: Equatable>(_ now: T, _ was: T) -> T? { now == was ? nil : now }
            var change = Change(server: server)
            (change.address, change.port, change.key) = (new(address, before.address), new(port, before.port), new(key, before.key))
            if change.address != nil || change.port != nil || change.key != nil { change.previous = .init(address: before.address, port: before.port) }
            if login != before.login {
                change.login = .init(user: new(login.user, before.login.user), port: new(login.port, before.login.port), key: new(login.key, before.login.key), sudo: new(login.sudo, before.login.sudo))
            }
            if transfer != before.transfer { change.transfer = .init(folder: new(transfer.folder, before.transfer.folder), streams: new(transfer.streams, before.transfer.streams)) }
            return change == Change(server: server) ? nil : change
        }

        /// Only what is different.
        public struct Change: Encodable, Hashable, Sendable {
            public struct Login: Encodable, Hashable, Sendable { public var user: String?, port: Int?, key: String?, sudo: Bool? }
            public struct Transfer: Encodable, Hashable, Sendable { public var folder: String?, streams: Int? }
            public struct Place: Encodable, Hashable, Sendable { public var address: String, port: Int }
            public var server: String
            public var address: String?, port: Int?, key: String?
            public var login: Login?
            public var transfer: Transfer?
            public var previous: Place?
            public var confirmed: Bool?
        }
    }
}

public extension FleetClient {
    func connection(_ server: String) async throws -> Feature.Connection { try await get("/api/app/connection/server", [("name", server)]) }

    /// Fleet connects to another address or port before it saves it.
    func save(_ change: Feature.Connection.Change, confirmed: Bool) async throws -> Feature.Connection {
        var change = change
        if confirmed { change.confirmed = true }
        do { return try await post("/api/app/connection/save", encoded: change) } catch var error as FleetError where error.code == "another-server" {
            // Why it is refused matters as much as that it is.
            error.message += ". " + (error.hint ?? "")
            throw error
        }
    }

    /// Sets the agent up again; its stages come as those of a new server.
    func setUp(_ server: NewServer) async throws -> String {
        struct Order: Encodable { var name, user: String; var port: Int; var key, password: String?; var sudo: Bool; var agentPort: Int? }
        struct Answer: Decodable { var id: String }
        let answer: Answer = try await post("/api/app/servers/setup", encoded: Order(name: server.name, user: server.user, port: server.port, key: server.key, password: server.password, sudo: server.sudo, agentPort: server.agentPort))
        return answer.id
    }
}
