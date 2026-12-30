// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

/// The daemon's answers, as docs/app-api.md describes them. Fields the app does
/// not use are left out; unknown ones are ignored.
public enum API {
    public struct Hello: Decodable, Sendable {
        public struct Controller: Decodable, Sendable { public var alias: String }
        public struct Update: Decodable, Sendable { public var available: Bool; public var current: String; public var latest: String? }
        public var api: Int
        public var version: String
        public var features: [String]
        public var controller: Controller
        public var update: Update
    }

    public struct Metrics: Decodable, Sendable {
        public var cpuPercent, memoryPercent, diskPercent: Double?
        public var memoryUsedBytes, memoryTotalBytes, diskUsedBytes, diskTotalBytes, uptimeSeconds: Int64?
    }

    public struct AlertCounts: Decodable, Sendable { public var critical, warning, info: Int }

    public struct ServerRow: Decodable, Sendable {
        public var name, status, mode: String
        public var address, os, arch, node, agentVersion, lastError, system: String?
        public var lastSeen: Date?
        public var metrics: Metrics?
        public var tags: [String: String]?
        public var alerts: AlertCounts
    }

    public struct Overview: Decodable, Sendable { public var servers: [ServerRow] }

    public struct Insights: Decodable, Sendable {
        public struct Point: Decodable, Sendable { public var at: Date; public var value: Double }
        public struct Action: Decodable, Sendable {
            public var id, label: String
            public var server, unit, approvalId: String?
            public var alertIds: [String]?
        }
        public struct Item: Decodable, Sendable {
            public var id, kind, severity, title, detail: String
            /// detail with {0}, {1} and so on where the times go.
            public var pattern: String?
            public var times: [Date]?
            public var alertIds: [String]?
            public var server: String?
            public var since, forecastFullAt: Date?
            public var series: [Point]?
            public var actions: [Action]
        }
        public var insights: [Item]
        public var problems: [String]?
    }

    public struct Event: Decodable, Sendable {
        public var at: Date
        public var kind, server, title, detail: String
        /// The servers of one that happened on several; server is empty then.
        public var servers: [String]?
        public var ref: String
    }

    public struct History: Decodable, Sendable {
        public struct Row: Decodable, Sendable { public var name: String; public var cpu, memory, disk: [Double?] }
        public var from, to: Date
        public var bucketSeconds: Int
        public var servers: [Row]
        public var events: [Event]
    }

    public struct Service: Decodable, Sendable, Identifiable {
        public var id: String { name }
        public var name, activeState, subState: String
        public var description: String?
        public var failed: Bool
        public var tracked: Bool?
        public init(name: String, activeState: String, subState: String, description: String?, failed: Bool, tracked: Bool?) {
            self.name = name; self.activeState = activeState; self.subState = subState; self.description = description; self.failed = failed; self.tracked = tracked
        }
    }
    public struct Services: Decodable, Sendable { public var live: Bool; public var error: String?; public var services: [Service] }

    public struct ServerDetail: Decodable, Sendable {
        public struct Record: Decodable, Sendable {
            public struct Firewall: Decodable, Sendable { public var enabled: Bool? }
            public var openPorts: [Int]?
            public var firewall: Firewall?
        }
        public var server: ServerRow
        public var record: Record?
        public var metrics: Metrics?
        public var services: [Service]
        public var events: [Event]
    }

    public struct Exec: Decodable, Sendable {
        public struct Group: Decodable, Sendable {
            public var id: Int
            public var servers: [String]
            public var status: String
            public var exitCode: Int?
            public var stdout, stderr, error: String?
        }
        public struct Result: Decodable, Sendable { public var server: String; public var group: Int; public var status: String; public var approvalId: String? }
        public var id, command, state: String
        public var startedAt: Date
        public var endedAt: Date?
        public var total: Int
        public var groups: [Group]?
        public var results: [Result]?
        public var pending: [String]?
    }

    public struct Approval: Decodable, Sendable, Identifiable {
        public var id, server, command, status: String
        public var requested: Date
        public var expires: Date?
        public var requestedBy: String?
        public var unusualCharacters: Bool?
        /// The job this is, when the command is exactly Fleet's own for it.
        public var task: String?
        /// Everything besides the command that decides what happens.
        public var conditions: [Condition]?
        /// Present when it is a playbook run.
        public var ansible: Run?
        /// Present when it is a run of one of Fleet's own playbooks.
        public var playbook: Run?
        public struct Condition: Decodable, Sendable, Hashable {
            public var label, value: String
            /// Text for a computer.
            public var code: Bool?
            public init(_ label: String, _ value: String, code: Bool? = nil) { self.label = label; self.value = value; self.code = code }
        }
        public struct Run: Decodable, Sendable {
            public var runId: String
            public var playbook, title: String?
            public init(runId: String, playbook: String?, title: String? = nil) { self.runId = runId; self.playbook = playbook; self.title = title }
        }
        public init(id: String, server: String, command: String, status: String, requested: Date, requestedBy: String?, task: String? = nil, conditions: [Condition]? = nil) {
            self.id = id; self.server = server; self.command = command; self.status = status; self.requested = requested; self.requestedBy = requestedBy
            self.task = task; self.conditions = conditions
        }
    }

    public struct Updates: Decodable, Sendable {
        public var current: String
        public var latest: String?
        public var available, canApply: Bool
        public var managedBy, command, error: String?
    }

    public struct Place: Decodable, Sendable {
        public var name: String
        public var pathStyle, initialRoot, browseRoot: String
    }
    public struct Places: Decodable, Sendable { public var local: Place; public var servers: [Place] }

    public struct Folder: Decodable, Sendable {
        public struct Entry: Decodable, Sendable {
            public var name, path: String
            public var size: Int64
            public var isDir: Bool
            public var type: String?
            public var modTime: Date?
            public var mode: UInt32?
        }
        public var path: String
        public var entries: [Entry]
        /// How many more the server has named in a way that a file can't be called.
        public var leftOut: Int?
    }

    /// A text file, and by what to recognise it when it is written back.
    public struct TextFile: Decodable, Sendable {
        public var content, sha256: String
        /// Whether all its lines end as on Windows. Somebody who types makes other ends,
        /// so such a file is changed without them and gets them back.
        private var isFromWindows: Bool { content.contains("\r\n") && !content.replacing("\r\n", with: "").contains { $0 == "\n" || $0 == "\r" } }
        /// What there is to change.
        public var lines: String { isFromWindows ? content.replacing("\r\n", with: "\n") : content }
        /// What is written for it.
        public func written(_ text: String) -> String { isFromWindows ? text.replacing("\r\n", with: "\n").replacing("\n", with: "\r\n") : text }
    }
    /// The beginning of a file as text.
    public struct Preview: Decodable, Sendable {
        public var content: String; public var size: Int64; public var truncated, binary: Bool
        public init(content: String, size: Int64, truncated: Bool, binary: Bool) { (self.content, self.size, self.truncated, self.binary) = (content, size, truncated, binary) }
    }

    public struct Transfer: Decodable, Sendable, Identifiable {
        public var id, kind, label: String
        public var bytesDone, totalBytes: Int64
        public var ratePerSec, percent: Double
        public var done: Bool
        public var error: String?
        public var cancelled, cancellable: Bool?
        /// How much of how much.
        public var words: String? { totalBytes > 0 ? "\(bytesDone.size) of \(totalBytes.size)" : bytesDone > 0 ? bytesDone.size : nil }
    }

    public struct Terminal: Decodable, Sendable { public var id, server, state: String; public var exitCode: Int?; public var error: String? }

    public struct Run: Decodable, Sendable { public var id, state: String; public var exitCode: Int?; public var error: String? }

    /// Reads the daemon's JSON.
    public static func decoder() -> JSONDecoder {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        decoder.dateDecodingStrategy = .custom { decoder in
            let container = try decoder.singleValueContainer()
            let text = try container.decode(String.self)
            guard let date = date(text) else { throw DecodingError.dataCorruptedError(in: container, debugDescription: "not a time: \(text)") }
            return date
        }
        return decoder
    }

    /// RFC 3339 with any number of fractional digits and any offset.
    static func date(_ text: String) -> Date? {
        var text = text[...], fraction = 0.0
        if let dot = text.firstIndex(of: ".") {
            let end = text[text.index(after: dot)...].firstIndex { !$0.isNumber } ?? text.endIndex
            guard let value = Double("0" + text[dot..<end]) else { return nil }
            fraction = value
            text = text[..<dot] + text[end...]
        }
        return (try? Date(String(text), strategy: .iso8601)).map { $0.addingTimeInterval(fraction) }
    }
}
