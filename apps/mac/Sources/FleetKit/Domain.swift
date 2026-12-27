// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

/// What the app says about a server at first sight.
public enum Health: String, Sendable, Codable {
    case ok, attention, offline, pending
}

public struct Server: Identifiable, Hashable, Sendable {
    public var id: String { name }
    public var name: String
    public var group: String
    public var system: String
    /// What it is busy with, in a few words.
    public var doing: String
    public var health: Health
    /// Shares from 0 to 1; nil when there is no reading.
    public var cpu, memory, disk: Double?
    public var uptime: String
    public var cpuHistory: [Double]
    /// "linux", "darwin" or "windows"; empty while it is not known.
    public var os: String
    /// It connects to Fleet, not Fleet to it.
    public var callsHome = false
    /// Labels of the person's own; one of them says which group it is in.
    public var tags: [String: String] = [:]
    /// The agent has no terminal on Windows, and none for a server that connects by itself.
    public var hasTerminal: Bool { os != "windows" && !callsHome }
    public var hasTunnels: Bool { !callsHome }

    public init(name: String, group: String, system: String, doing: String, health: Health = .ok,
                cpu: Double?, memory: Double?, disk: Double?, uptime: String, cpuHistory: [Double] = [], os: String = "") {
        self.name = name; self.group = group; self.system = system; self.doing = doing; self.health = health
        self.cpu = cpu; self.memory = memory; self.disk = disk; self.uptime = uptime; self.cpuHistory = cpuHistory; self.os = os
    }
}

/// Something that needs the user, with what they can do about it.
public struct Insight: Identifiable, Hashable, Sendable {
    public enum Kind: String, Sendable { case diskFull = "disk-full", offline, memory, serviceFailed = "service-failed", approval, update, alert }
    public struct Action: Hashable, Sendable {
        public var id, title: String
        /// The service, the alerts or the request it is about.
        public var unit, approval: String?
        public var alerts: [String]
        public init(id: String, title: String, unit: String? = nil, approval: String? = nil, alerts: [String] = []) {
            self.id = id; self.title = title; self.unit = unit; self.approval = approval; self.alerts = alerts
        }
    }
    public var id: String
    /// Empty when it is not about one server.
    public var server: String
    public var kind: Kind
    public var title, detail: String
    /// The readings that show it, from 0 to 1, oldest first; nil where none came in.
    public var series: [Double?]
    public var actions: [Action]

    public init(id: String, server: String, kind: Kind, title: String, detail: String, series: [Double?], actions: [Action]) {
        self.id = id; self.server = server; self.kind = kind; self.title = title; self.detail = detail
        self.series = series; self.actions = actions
    }
}

public struct ActivityEvent: Identifiable, Hashable, Sendable {
    public enum Kind: String, Sendable { case exec, playbook, deploy, transfer, service, alert, offline, online, reboot, config }
    public var id: String
    public var at: Date
    public var kind: Kind
    public var server: String?
    public var title, detail: String
    public init(id: String, at: Date, kind: Kind, server: String?, title: String, detail: String) {
        self.id = id; self.at = at; self.kind = kind; self.server = server; self.title = title; self.detail = detail
    }

    /// The detail for one line. Of a long path only the end says something there.
    public var brief: String {
        let line = detail.replacing("\n", with: " ")
        guard line.hasPrefix("/") else { return line }
        // What follows a path that failed is the reason, which can have paths too.
        let path = line.prefix { $0 != ":" }, reason = line.dropFirst(path.count)
        return (path.split(separator: "/").last.map(String.init) ?? String(path)) + reason
    }
}

/// The last hours of every server in equal steps.
public struct History: Sendable {
    public struct Row: Identifiable, Sendable {
        public var id: String { server }
        public var server: String
        public var load: [Double?]
        public init(server: String, load: [Double?]) { self.server = server; self.load = load }
    }
    public var from, to: Date
    public var rows: [Row]
    public var events: [ActivityEvent]
    public init(from: Date, to: Date, rows: [Row], events: [ActivityEvent]) {
        self.from = from; self.to = to; self.rows = rows; self.events = events
    }
    public var steps: Int { rows.first?.load.count ?? 0 }
    /// Where a moment lies between from (0) and to (1).
    public func position(of date: Date) -> Double {
        let span = to.timeIntervalSince(from)
        return span > 0 ? min(1, max(0, date.timeIntervalSince(from) / span)) : 0
    }
}

/// Servers that gave the same answer to a command.
public struct AnswerGroup: Identifiable, Hashable, Sendable {
    public var id: String { servers.joined(separator: ",") }
    public var servers: [String]
    public var exitCode: Int
    public var output: String
    /// ok, failed, timeout, error, blocked, staged or cancelled.
    public var status = "ok"
    public init(servers: [String], exitCode: Int, output: String) {
        self.servers = servers; self.exitCode = exitCode; self.output = output
    }
}

public struct FileEntry: Identifiable, Hashable, Sendable {
    public var id: String { name }
    public var name: String
    public var isFolder: Bool
    /// It points somewhere else, to a file or a folder.
    public var isLink: Bool
    public var size: Int64
    public var changed: String
    public var path: String
    public init(name: String, isFolder: Bool = false, isLink: Bool = false, size: Int64, changed: String, path: String = "") {
        self.name = name; self.isFolder = isFolder; self.isLink = isLink; self.size = size; self.changed = changed; self.path = path
    }
}

public extension Double {
    /// 0.42 as "42%".
    var percent: String { "\(Int((self * 100).rounded()))%" }
}

public extension Int64 {
    /// A size as a person would say it: "330 GB", "12.3 MB", "512 bytes".
    var size: String {
        var value = Double(self), unit = 0
        let units = ["KB", "MB", "GB", "TB", "PB"]
        guard value >= 1000 else { return self == 1 ? "1 byte" : "\(self) bytes" }
        value /= 1000
        while value >= 999.5, unit < units.count - 1 { value /= 1000; unit += 1 }
        return value.formatted(.number.precision(.fractionLength(0...(value < 99.95 ? 1 : 0)))) + " " + units[unit]
    }
}
