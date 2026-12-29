// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

/// The tag that puts a server into a group, such as group=Shop or env=prod.
public struct GroupTag: Hashable, Sendable {
    public var key, value: String
    /// The first of these that a server has says where it belongs.
    public static let keys = ["group", "env", "environment"]

    public init(key: String = "group", value: String) { (self.key, self.value) = (key, value) }
    public init?(_ tags: [String: String]) {
        guard let key = Self.keys.first(where: { tags[$0]?.isEmpty == false }), let value = tags[key] else { return nil }
        self.init(key: key, value: value)
    }

    /// As commands, playbooks and access take it.
    public var expression: String { "\(key)=\(value)" }
    /// Other things may go by the tag env, so its value is not changed from here.
    public var canBeRenamed: Bool { key == "group" }
    public var name: String {
        let known = ["prod": "Production", "production": "Production", "stage": "Staging", "staging": "Staging", "dev": "Development", "development": "Development", "test": "Test"]
        return known[value.lowercased()] ?? value.prefix(1).uppercased() + value.dropFirst()
    }

    /// What is wrong with a name for a group; `others` are the names that are taken.
    public static func problem(_ name: String, others: [String]) -> String? {
        if name.contains(where: { $0 == "," || $0.isNewline }) { return "A name cannot have a comma" }
        let one = GroupTag(value: name).name
        if [Server.withoutGroup, "All"].contains(where: { $0.lowercased() == one.lowercased() }) { return "This name says something else already" }
        return !name.isEmpty && others.contains(one) ? "There is a group with this name already" : nil
    }

    /// Where a server goes, in words: into the group with this name, which has so many
    /// servers now, or into none without a name. Nil: the group is still to be made.
    public static func place(_ name: String?, has servers: Int?) -> String {
        guard let name else { return "It goes into no group. You find it under All" }
        if name.isEmpty { return "Give the new group a name" }
        guard let servers else { return "It goes into \(GroupTag(value: name).name), a new group" }
        return "It goes into \(name), \(servers == 1 ? "with 1 other server" : "with \(servers) other servers")"
    }

    /// Which tags have to change so that this group has these servers and no
    /// others. A tag without a value is taken away. `was` is the group's name so far.
    public func changes(in servers: [Server], was: String?, members: Set<String>) -> [String: [String: String]] {
        servers.reduce(into: [:]) { all, server in
            let now = GroupTag(server.tags)
            var change: [String: String] = [:]
            if members.contains(server.name) {
                guard now?.name != name else { return }
                for key in Self.keys.prefix(while: { $0 != self.key }) where server.tags[key]?.isEmpty == false { change[key] = "" }
                change[key] = value
            } else if let was {
                var tags = server.tags
                while let tag = GroupTag(tags), tag.name == was { change[tag.key] = ""; tags[tag.key] = nil }
            }
            if !change.isEmpty { all[server.name] = change }
        }
    }
}

public extension Server {
    /// Has other tags from now on, and with them maybe another group.
    mutating func retag(_ change: [String: String]) {
        for (key, value) in change { tags[key] = value.isEmpty ? nil : value }
        group = GroupTag(tags)?.name ?? Self.withoutGroup
    }
    static let withoutGroup = "No group"
}

public extension FleetClient {
    /// The other tags stay; one without a value is taken away.
    func setTags(_ tags: [String: String], on servers: [String]) async throws {
        struct Order: Encodable { var servers: [String]; var tags: [String: String] }
        struct Answer: Decodable {}
        let _: Answer = try await post("/api/app/tags/set", encoded: Order(servers: servers, tags: tags))
    }
}
