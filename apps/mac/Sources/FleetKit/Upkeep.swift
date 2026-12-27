// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

public extension Feature {
    /// What a server is made of. Everything but its name can be unknown.
    struct Machine: Decodable, Sendable, Identifiable, Hashable {
        public var server: String
        public var hostname, os, osVersion, arch, agentVersion, error: String?
        public var cpuCount: Int?
        public var memoryBytes, diskBytes, diskUsedBytes: Int64?
        public var publicIps, privateIps, services: [String]?
        public var listenPorts: [Int]?
        public var asOf: Date?
        public var id: String { server }
        public var system: String { [os, osVersion].compactMap(\.self).filter { !$0.isEmpty }.joined(separator: " ") }
        public var addresses: [String] { (publicIps ?? []) + (privateIps ?? []) }
    }

    /// A watched file with what has changed in it.
    struct FileDiff: Decodable, Sendable { public var path, state: String; public var diff, note, why: String?; public var truncated: Bool? }

    /// Two folders held against each other.
    struct FolderDiff: Decodable, Sendable {
        public struct Entry: Decodable, Sendable, Hashable, Identifiable {
            public var path: String
            public var folder, folderA, folderB: Bool?
            public var files: Int?
            public var bytes, bytesA, bytesB: Int64?
            public var id: String { path }
        }
        public struct Counts: Decodable, Sendable { public var onlyA, onlyB, different, same: Int; public var unsure: Int? }
        public var onlyA, onlyB, different, same: [Entry]
        public var unsure: [Entry]?
        public var counts: Counts
        public var more: Bool?
    }

    /// What keeping two folders the same would do at first.
    struct SyncPlan: Decodable, Sendable {
        public struct Item: Decodable, Sendable, Hashable, Identifiable { public var path, action: String; public var bytes: Int64?; public var id: String { action + path } }
        public var copy, delete: Int
        public var bytes: Int64?
        public var files: [Item]?
        public var held: String?
    }

    struct NewSync: Encodable, Sendable, Equatable {
        public var server, local, remote, from, name: String
        public var noDelete, keep: Bool
        public var confirmed = false
        public init(server: String, local: String, remote: String, from: String, name: String, noDelete: Bool, keep: Bool) {
            (self.server, self.local, self.remote, self.from, self.name, self.noDelete, self.keep) = (server, local, remote, from, name, noDelete, keep)
        }
    }
}

/// A line of the difference between two versions of a file.
public struct DiffLine: Identifiable, Hashable, Sendable {
    public enum Kind: Sendable { case same, added, removed, place }
    public var id: Int
    public var kind: Kind
    public var text: String

    /// Reads a unified diff. The names of the files are left out; they stand above it.
    public static func read(_ diff: String) -> [DiffLine] {
        var out: [DiffLine] = [], begun = false
        for (i, line) in diff.split(separator: "\n", omittingEmptySubsequences: false).enumerated() {
            // Further down "--- " is a line that was taken away and began with "-- ".
            if !begun && !line.hasPrefix("@@") || line.hasPrefix("\\ ") { continue }
            begun = true
            if line.hasPrefix("@@") { out.append(DiffLine(id: i, kind: .place, text: place(line))); continue }
            let kind: Kind = line.hasPrefix("+") ? .added : line.hasPrefix("-") ? .removed : .same
            out.append(DiffLine(id: i, kind: kind, text: String(line.dropFirst())))
        }
        if out.last?.text.isEmpty == true, out.last?.kind == .same { out.removeLast() }
        return out
    }

    /// "@@ -12,3 +12,4 @@" is around line 12.
    private static func place(_ line: Substring) -> String {
        guard let number = line.firstMatch(of: /\+(\d+)/)?.1 else { return "" }
        return "Line \(number)"
    }
}

public extension FleetClient {
    private struct Machines: Decodable { var servers: [Feature.Machine] }

    func machines(refresh: Bool = false) async throws -> [Feature.Machine] {
        let none: [(String, String)] = [], answer: Machines = try await (refresh ? post("/api/app/inventory/refresh", none) : get("/api/app/inventory/list", none))
        return answer.servers
    }
    func machinesFile(_ format: String) async throws -> Data { try await raw("/api/app/inventory/export", [("format", format)]) }

    /// One server looked at thoroughly.
    func doctor(_ server: String, again: Bool) async throws -> Feature.HealthReport.Row? {
        struct Answer: Decodable { var servers: [Feature.HealthReport.Row]?; var server, state, error: String?; var checks: [Feature.HealthReport.Check]?; var asOf: Date? }
        let one = [("server", server)], answer: Answer = try await (again ? post("/api/app/health/doctor", one) : get("/api/app/health/doctor", one))
        if let row = answer.servers?.first { return row }
        return answer.server.map { Feature.HealthReport.Row(server: $0, state: answer.state ?? "unknown", checks: answer.checks ?? [], asOf: answer.asOf, error: answer.error) }
    }
    @discardableResult func checkHealth(_ server: String? = nil) async throws -> Feature.HealthReport { try await post("/api/app/health/run", server.map { [("server", $0)] } ?? []) }

    func difference(of path: String, on server: String) async throws -> Feature.FileDiff { try await get("/api/app/drift/diff", [("server", server), ("path", path)]) }
    func checkFiles(on server: String? = nil) async throws { try await post("/api/app/drift/check", server.map { [("server", $0)] } ?? []) }
    /// Sets all files that are watched there; none ends it.
    func watchFiles(_ paths: [String], on server: String) async throws { try await post("/api/app/drift/capture", json: ["server": .text(server), "paths": .list(paths)]) }
    func acceptFile(_ path: String, on server: String) async throws { try await post("/api/app/drift/accept", json: ["server": .text(server), "path": .text(path)]) }
    /// Writes the file as it was. That goes back by itself unless it is kept. Returns
    /// what there is to know about it, or nil when nothing had to be written.
    func restoreFile(_ path: String, on server: String, confirmed: Bool) async throws -> String? {
        struct Answer: Decodable { var changed: Bool; var note: String? }
        let answer: Answer = try await post("/api/app/drift/restore", json: ["server": .text(server), "path": .text(path), "confirmed": .flag(confirmed)])
        return answer.changed ? answer.note ?? "" : nil
    }

    func compareFolders(_ a: (server: String, path: String), _ b: (server: String, path: String)) async throws -> Feature.FolderDiff {
        struct Place: Encodable { var server, path: String }
        struct Order: Encodable { var a, b: Place }
        return try await post("/api/app/copies/compare", encoded: Order(a: Place(server: a.server, path: a.path), b: Place(server: b.server, path: b.path)))
    }

    func planSync(_ sync: Feature.NewSync) async throws -> Feature.SyncPlan { try await post("/api/app/syncs/preview", encoded: sync) }
    func startSync(_ sync: Feature.NewSync, confirmed: Bool) async throws {
        struct Answer: Decodable {}
        var order = sync
        order.confirmed = confirmed
        let _: Answer = try await post("/api/app/syncs/start", encoded: order)
    }
    /// "pause", "resume", "stop" or "allow".
    func changeSync(_ id: String, _ action: String) async throws { try await post("/api/app/syncs/\(action)", [("id", id)]) }
}
