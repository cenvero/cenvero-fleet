// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

/// From the daemon's answers to what the app shows.
public extension Server {
    init(_ row: API.ServerRow, history: [Double?] = []) {
        let tags = row.tags ?? [:]
        let health: Health = switch row.status {
        case "online": row.alerts.critical + row.alerts.warning > 0 ? .attention : .ok
        case "offline", "install-failed": .offline
        default: .pending
        }
        func share(_ percent: Double?) -> Double? { health == .offline ? nil : percent.map { min(1, max(0, $0 / 100)) } }
        self.init(name: row.name, group: Self.group(tags), system: Self.system(row), doing: Self.doing(row, tags), health: health,
                  cpu: share(row.metrics?.cpuPercent), memory: share(row.metrics?.memoryPercent), disk: share(row.metrics?.diskPercent),
                  uptime: health == .offline ? "–" : Self.duration(row.metrics?.uptimeSeconds), cpuHistory: history.compactMap { $0.map { $0 / 100 } }, os: row.os ?? "")
        callsHome = row.mode == "reverse"
    }

    /// The tag env (or environment, group) sorts servers into groups.
    static func group(_ tags: [String: String]) -> String {
        guard let name = ["env", "environment", "group"].lazy.compactMap({ tags[$0] }).first(where: { !$0.isEmpty }) else { return "Servers" }
        let known = ["prod": "Production", "production": "Production", "stage": "Staging", "staging": "Staging", "dev": "Development", "development": "Development", "test": "Test"]
        return known[name.lowercased()] ?? name.prefix(1).uppercased() + name.dropFirst()
    }

    private static func system(_ row: API.ServerRow) -> String {
        if let system = row.system, !system.isEmpty { return system }
        let names = ["linux": "Linux", "windows": "Windows", "darwin": "macOS", "freebsd": "FreeBSD"]
        let os = row.os.map { names[$0] ?? $0 } ?? "System unknown"
        return row.arch.map { "\(os) on \($0)" } ?? os
    }

    private static func doing(_ row: API.ServerRow, _ tags: [String: String]) -> String {
        switch row.status {
        case "offline": return "No answer"
        case "install-failed": return "Installation failed"
        case "reconcile-required": return "Setup unfinished"
        case "pending": return "Waiting for first contact"
        default: break
        }
        let telling = tags.filter { !["env", "environment", "group"].contains($0.key) }.sorted { $0.key < $1.key }
        if let role = tags["role"], !role.isEmpty { return role }
        return telling.isEmpty ? system(row) : telling.prefix(2).map(\.value).joined(separator: ", ")
    }

    static func duration(_ seconds: Int64?) -> String {
        guard let seconds, seconds > 0 else { return "–" }
        let (days, hours, minutes) = (seconds / 86400, seconds / 3600, seconds / 60)
        if days > 0 { return days == 1 ? "1 day" : "\(days) days" }
        if hours > 0 { return "\(hours) h" }
        return "\(max(1, minutes)) min"
    }
}

public extension Insight {
    init(_ item: API.Insights.Item) {
        let kind = Kind(rawValue: item.kind) ?? .alert
        var actions = item.actions.map { Action(id: $0.id, title: $0.label, unit: $0.unit, approval: $0.approvalId, alerts: $0.alertIds ?? []) }
        if kind == .offline { actions.insert(Action(id: "reconnect", title: "Try to reconnect"), at: 0) }
        if let server = item.server, !["open-files", "open-terminal", "view-logs", "reconnect"].contains(where: { id in actions.contains { $0.id == id } }) {
            actions.insert(Action(id: "open-files", title: "Open \(server)"), at: 0)
        }
        // What a day will not make worse can wait for one.
        if [.diskFull, .memory, .serviceFailed, .alert].contains(kind), let alerts = item.alertIds, !alerts.isEmpty {
            actions = Array(actions.filter { $0.id != "ack-alerts" }.prefix(2)) + [Action(id: "later", title: "Remind me tomorrow", alerts: alerts)]
        }
        self.init(id: item.id, server: item.server ?? "", kind: kind, title: item.title, detail: Self.text(item), series: Self.even(item.series ?? []), actions: Array(actions.prefix(3)))
    }

    /// The detail with its times as the user's settings have them.
    static func text(_ item: API.Insights.Item, now: Date = .now) -> String {
        guard let pattern = item.pattern, let times = item.times else { return item.detail }
        let clock = Date.FormatStyle.dateTime.hour().minute()
        return times.enumerated().reduce(pattern) { text, time in
            let today = Calendar.current.isDate(time.element, inSameDayAs: now)
            return text.replacingOccurrences(of: "{\(time.offset)}", with: time.element.formatted(today ? clock : clock.day().month(.wide)))
        }
    }

    /// Readings at any times as at most 60 equal steps.
    private static func even(_ points: [API.Insights.Point]) -> [Double?] {
        guard points.count > 60 else { return points.map { $0.value / 100 } }
        return (0..<60).map { points[$0 * (points.count - 1) / 59].value / 100 }
    }
}

public extension ActivityEvent {
    /// One event per server, so that each server's row on the time line has it.
    static func each(_ event: API.Event) -> [ActivityEvent] {
        let servers: [String?] = event.servers.flatMap { $0.isEmpty ? nil : $0 } ?? [event.server.isEmpty ? nil : event.server]
        return servers.map {
            ActivityEvent(id: "\(event.ref) \($0 ?? "") \(event.at.timeIntervalSince1970)", at: event.at, kind: Kind(rawValue: event.kind) ?? .exec, server: $0, title: event.title, detail: event.detail)
        }
    }
}

public extension History {
    init(_ answer: API.History) {
        self.init(from: answer.from, to: answer.to, rows: answer.servers.map { Row(server: $0.name, load: $0.cpu.map { $0.map { min(1, $0 / 100) } }) },
                  events: answer.events.flatMap(ActivityEvent.each))
    }

    /// How the time was, in one sentence and one more.
    var story: (title: String, more: String) {
        let trouble = events.filter { $0.kind == .offline || $0.kind == .alert }
        if let last = trouble.last(where: { $0.kind == .offline }) ?? trouble.last, let server = last.server {
            let time = last.at.formatted(.dateTime.hour().minute())
            let also = Set(trouble.compactMap(\.server)).subtracting([server]).count, calm = max(0, rows.count - 1 - also)
            var more: [String] = []
            if also > 0 { more.append(calm == 0 ? (also == 1 ? "The other server had trouble, too." : "The others had trouble, too.") : also == 1 ? "Another server had trouble, too." : "\(also) others had trouble, too.") }
            if calm > 0 { more.append(also > 0 ? (calm == 1 ? "One carried on." : "\(calm) carried on.") : calm == 1 ? "The other server carried on." : "The other \(calm) servers carried on.") }
            return (last.kind == .offline ? "\(server) went quiet at \(time)" : "\(server) had trouble at \(time)", more.joined(separator: " "))
        }
        let count = events.count
        return ("A calm time", count == 0 ? "Nothing happened." : count == 1 ? "One thing happened, and no server had trouble." : "\(count) things happened, and no server had trouble.")
    }
}

public extension AnswerGroup {
    init(_ group: API.Exec.Group) {
        let parts = [group.stdout, group.stderr, group.error].compactMap(\.self).filter { !$0.isEmpty }
        self.init(servers: group.servers, exitCode: group.exitCode ?? (group.status == "ok" ? 0 : 1), output: parts.joined(separator: "\n").trimmingCharacters(in: .newlines))
        status = group.status
    }
}

public extension FileEntry {
    init(_ entry: API.Folder.Entry, now: Date = .now) {
        self.init(name: entry.name, isFolder: entry.isDir, isLink: entry.type == "symlink", size: entry.size, changed: entry.modTime.map { Self.moment($0, now) } ?? "", path: entry.path)
    }

    /// The time for today, the date for older ones.
    private static func moment(_ time: Date, _ now: Date) -> String {
        let clock = Date.FormatStyle.dateTime.hour().minute(), day = Date.FormatStyle.dateTime.day().month(.abbreviated)
        if Calendar.current.isDate(time, inSameDayAs: now) { return time.formatted(clock) }
        return now.timeIntervalSince(time) < 300 * 86400 ? time.formatted(day) + ", " + time.formatted(clock) : time.formatted(day.year())
    }
}
