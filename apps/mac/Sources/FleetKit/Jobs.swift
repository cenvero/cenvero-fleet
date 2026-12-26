// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

/// What the daemon can do on servers. It knows how; the app asks and shows.
public enum Job {
    /// What it would run on these servers, for those who want to see it before.
    public struct Command: Decodable, Sendable, Hashable {
        public var system: String
        public var servers: [String]
        public var command: String
        public init(system: String, servers: [String], command: String) { self.system = system; self.servers = servers; self.command = command }
    }

    /// One thing it offers to do.
    public struct Offer: Decodable, Sendable, Hashable, Identifiable {
        public struct Choice: Decodable, Sendable, Hashable, Identifiable { public var id, title: String }
        public struct Param: Decodable, Sendable, Hashable, Identifiable {
            public var id, title, kind: String
            public var optional: Bool?
            public var choices: [Choice]?
        }
        public var id, title: String
        public var about: String?
        /// What the user has to know, and agree to, before it starts.
        public var confirm: String?
        /// Where it exists.
        public var systems: [String]?
        public var params: [Param]?

        public func works(on server: Server) -> Bool { server.os.isEmpty || systems?.contains(server.os) != false }
    }

    /// What came out, as data. Each job fills in what it is about.
    public struct Value: Decodable, Sendable, Hashable {
        public struct Item: Decodable, Sendable, Hashable, Identifiable {
            public var id: String { path }
            public var path: String
            public var bytes: Int64
            public var folder: Bool?
        }
        public var text: String?
        public var count, security: Int?
        public var restartNeeded: Bool?
        public var names: [String]?
        /// The versions that would be installed, if the system says.
        public struct Package: Decodable, Sendable, Hashable { public var name: String; public var version: String? }
        public var packages: [Package]?
        public var path: String?
        public var total: Int64?
        public var items: [Item]?
    }

    /// How it went on one server.
    public struct Result: Decodable, Sendable, Hashable, Identifiable {
        public enum State: String, Decodable, Sendable {
            case pending, running, done, failed, refused, approval, cancelled
            public init(from decoder: any Decoder) throws {
                self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .running
            }
            public var isOver: Bool { self != .pending && self != .running }
        }
        public var id: String { server }
        public var server: String
        public var state: State
        public var summary: String?
        /// From 0 to 1, only while it is really known.
        public var progress: Double?
        public var value: Value?
        /// The technical side of it, for those who want to look.
        public var details: String?
        public var approvalId: String?
    }

    public struct Run: Decodable, Sendable, Identifiable {
        public var id, task, title, state: String
        public var params: [String: String]?
        public var startedAt: Date
        public var endedAt: Date?
        public var total: Int
        /// How many servers have their turn at a time; all, when it is not said.
        public var atOnce: Int?
        public var results: [Result]?

        public var isOver: Bool { state != "running" }
        /// From 0 to 1.
        public var progress: Double {
            guard total > 0 else { return 1 }
            return Double((results ?? []).filter(\.state.isOver).count) / Double(total)
        }
        public var problems: Int { (results ?? []).filter { $0.state == .failed || $0.state == .refused }.count }
        /// Looking can be stopped at any time; what changes a server only before it has begun.
        public var canStop: Bool { !isOver && (["check-updates", "compare", "disk-space"].contains(task) || results?.contains { $0.state == .pending } == true) }
        public func result(for server: String) -> Result? { results?.first { $0.server == server } }

        public mutating func apply(_ result: Result) {
            var all = results ?? []
            if let i = all.firstIndex(where: { $0.server == result.server }) { all[i] = result } else { all.append(result) }
            results = all
        }
        public mutating func end(as last: Run) { (state, endedAt) = (last.state, last.endedAt) }

        /// What is going on, or was done, as a person would say it.
        public var words: String {
            let unit = params?["unit"].map(API.Service.plain) ?? "a service", port = params?["port"] ?? ""
            let (now, then): (String, String) = switch task {
            case "check-updates": ("Looking for updates", "Looked for updates")
            case "install-updates": ("Installing updates", "Updates installed")
            case "restart": ("Restarting", "Restarted")
            case "service":
                switch params?["action"] {
                case "start": ("Starting \(unit)", "Started \(unit)")
                case "stop": ("Stopping \(unit)", "Stopped \(unit)")
                default: ("Restarting \(unit)", "Restarted \(unit)")
                }
            case "compare": ("Comparing", "Compared")
            case "disk-space": ("Measuring the folders", "Measured the folders")
            case "open-port": ("Opening port \(port)", "Opened port \(port)")
            case "close-port": ("Closing port \(port)", "Closed port \(port)")
            default: (title, title)
            }
            if !isOver { return now }
            if state == "cancelled" { return "Stopped: \(now.prefix(1).lowercased())\(now.dropFirst())" }
            return problems == total && total > 0 ? "\(now) did not work" : then
        }
    }

    /// What several servers have, the most common first.
    public struct Answer: Identifiable, Sendable, Hashable {
        public var id: String { text }
        public var text: String
        public var servers: [String]
    }
    public static func answers(_ results: [Result]) -> [Answer] {
        var out: [Answer] = []
        for result in results where result.state == .done {
            guard let text = result.value?.text else { continue }
            if let i = out.firstIndex(where: { $0.text == text }) { out[i].servers.append(result.server) } else { out.append(Answer(text: text, servers: [result.server])) }
        }
        return out.enumerated().sorted { ($1.element.servers.count, $0.offset) < ($0.element.servers.count, $1.offset) }.map(\.element)
    }
}

/// One step of something longer, such as adding a server.
public struct Step: Decodable, Sendable, Hashable, Identifiable {
    public var id: String { stage }
    public var stage: String
    public var state: Job.Result.State
    public var summary: String?
    public var done, total: Int?
    public init(stage: String, state: Job.Result.State, summary: String? = nil) { self.stage = stage; self.state = state; self.summary = summary }
}

public extension API.Service {
    /// The name without what only systemd needs.
    static func plain(_ name: String) -> String { name.hasSuffix(".service") ? String(name.dropLast(8)) : name }
    var short: String { Self.plain(name) }
    var isRunning: Bool { activeState == "active" }

    /// What people call it.
    var title: String { Self.known[short] ?? short }
    /// Whether it is worth showing without being asked.
    var matters: Bool { tracked == true || failed || (isRunning && Self.known[short] != nil) }

    private static let known = ["postgresql": "PostgreSQL", "mysql": "MySQL", "mariadb": "MariaDB", "mongod": "MongoDB", "redis": "Redis", "redis-server": "Redis", "nginx": "nginx", "apache2": "Apache", "httpd": "Apache",
                     "docker": "Docker", "containerd": "containerd", "ssh": "Remote login", "sshd": "Remote login", "cron": "Scheduled jobs", "crond": "Scheduled jobs", "fleet-agent": "Fleet agent",
                     "cenvero-fleet-agent": "Fleet agent", "php-fpm": "PHP", "caddy": "Caddy", "haproxy": "HAProxy", "postfix": "Mail (Postfix)", "chronyd": "Clock", "chrony": "Clock", "systemd-timesyncd": "Clock"]
}

/// What a port is for.
public enum KnownPort {
    public static func name(_ port: Int) -> String {
        let known = [20: "File transfer", 21: "File transfer", 22: "Remote login", 25: "Mail", 53: "Names (DNS)", 80: "Websites", 110: "Mail", 123: "Clock", 143: "Mail", 443: "Secure websites", 465: "Mail", 587: "Mail", 993: "Mail", 995: "Mail",
                     1433: "SQL Server", 2222: "Fleet agent", 3000: "Web app", 3306: "MySQL", 3389: "Remote desktop", 5432: "PostgreSQL", 5672: "RabbitMQ", 6379: "Redis", 8000: "Web app", 8080: "Web app", 8443: "Secure web app", 9090: "Prometheus", 9100: "Node exporter", 9200: "Elasticsearch", 27017: "MongoDB"]
        return known[port] ?? "Port \(port)"
    }
}
