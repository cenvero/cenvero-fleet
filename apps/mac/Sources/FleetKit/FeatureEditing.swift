// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

public extension FleetClient {
    func scheduleWords(_ schedule: String) async throws -> String {
        struct Preview: Decodable { var words: String?; var next: [Date]? }
        let preview: Preview = try await get("/api/app/schedules/preview", [("schedule", schedule)])
        // Not every schedule fits into a short sentence.
        if let words = preview.words, !words.isEmpty { return words }
        return preview.next?.first.map { "Next on \($0.formatted(date: .abbreviated, time: .shortened))" } ?? "At times of its own"
    }

    /// Keep the original server's version with an edit, even if a newer list arrives.
    func updateSchedule(_ previous: Feature.Schedule, schedule: String, command: String, confirmed: Bool) async throws {
        struct Original: Encodable { var server, name, schedule, command: String }
        struct Edit: Encodable { var server, name, schedule, command: String; var previous: Original; var confirmed: Bool }
        struct Answer: Decodable {}
        let old = Original(server: previous.server, name: previous.name, schedule: previous.schedule, command: previous.command)
        let _: Answer = try await post("/api/app/schedules/save", encoded: Edit(server: old.server, name: old.name, schedule: schedule, command: command, previous: old, confirmed: confirmed))
    }

    struct RuleTest: Decodable, Sendable { public var result, rule, text: String? }

    func testRules(_ value: String, output: Bool) async throws -> RuleTest {
        try await post("/api/app/rules/try", json: [output ? "text" : "command": .text(value)])
    }

    func searchLog(_ words: String, before: String? = nil, limit: Int = 100) async throws -> [Feature.LogEntry] {
        if words.isEmpty { return try await log(before: before, limit: limit) }
        struct Answer: Decodable { var entries: [Feature.LogEntry] }
        var query = [("q", words), ("limit", String(limit))]
        if let before { query.append(("before", before)) }
        let answer: Answer = try await get("/api/app/log/list", query)
        return answer.entries
    }

    func startGuard(on server: String, command: String, undo: String, minutes: Int, confirmed: Bool) async throws {
        try await post("/api/app/guards/start", json: [
            "server": .text(server), "command": .text(command), "undo": .text(undo),
            "minutes": .number(minutes), "title": .text("Guarded change"), "confirmed": .flag(confirmed)
        ])
    }

    func tokenActivity(_ prefix: String) async throws -> [Feature.LogEntry] {
        struct Answer: Decodable { var entries: [Feature.LogEntry] }
        let answer: Answer = try await get("/api/app/tokens/activity", [("prefix", prefix)])
        return answer.entries
    }
}
