// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation
import UniformTypeIdentifiers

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
    /// To sort by; one without a reading comes last.
    public var cpuOrder: Double { cpu ?? -1 }
    public var memoryOrder: Double { memory ?? -1 }
    public var diskOrder: Double { disk ?? -1 }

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
    public var modified: Date?
    /// The permission bits, such as 0o644; nil where the server says nothing about them.
    public var mode: Int?
    public var path: String
    /// What it is, in the words of the system: "Folder", "PNG image".
    public var kind: String

    public init(name: String, isFolder: Bool = false, isLink: Bool = false, size: Int64, modified: Date? = nil, mode: Int? = nil, path: String = "") {
        (self.name, self.isFolder, self.isLink, self.size, self.modified, self.mode, self.path) = (name, isFolder, isLink, size, modified, mode, path)
        kind = isFolder ? "Folder" : isLink ? "Alias" : FileNames.kind(of: name)
    }
    /// Its name as it is shown.
    public var shown: String { FileNames.shown(name) }
    /// To sort by; without a date it comes last.
    public var moment: Date { modified ?? .distantPast }
    public var isArchive: Bool { !isFolder && [".zip", ".tar", ".tar.gz", ".tgz", ".tar.bz2", ".tbz2", ".tar.xz", ".txz"].contains { name.lowercased().hasSuffix($0) } }
}

/// What can be told and made from the name of a file.
public enum FileNames {
    /// What is wrong with a name in a place, as a sentence; nil when it can be had. A
    /// server says what its files are called, so this is asked before a name is joined
    /// to a folder. It looks at bytes: a slash with an accent is no slash to Swift.
    public static func problem(_ name: String, windows: Bool) -> String? {
        if name.isEmpty || name == "." || name == ".." { return "This name is taken by the system" }
        if name.utf8.contains(where: { $0 == UInt8(ascii: "/") || $0 == UInt8(ascii: "\\") }) { return "A name can’t contain a slash" }
        if name.unicodeScalars.contains(where: { $0.properties.generalCategory == .control }) { return "A name can’t contain characters that can’t be seen" }
        guard windows else { return nil }
        if name.unicodeScalars.contains(where: { "<>:\"|?*".unicodeScalars.contains($0) }) { return "On Windows a name can’t contain any of these characters: < > : \" | ? *" }
        if name.hasSuffix(".") || name.hasSuffix(" ") { return "On Windows a name can’t end with a dot or a space" }
        let stem = name.prefix { $0 != "." }.trimmingCharacters(in: .whitespaces).uppercased()
        let numbered = stem.count == 4 && ["COM", "LPT"].contains(String(stem.prefix(3))) && "123456789¹²³".contains(String(stem.suffix(1)))
        return numbered || ["CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$"].contains(stem) ? "This name is taken by the system" : nil
    }
    /// The full path of a name in a folder. It is never a path to somewhere else.
    public static func child(_ name: String, in folder: String, windows: Bool) throws -> String {
        if let wrong = problem(name, windows: windows) { throw FleetError(code: "name", message: "“\(shown(name))” can’t be put there", hint: wrong) }
        let separator = windows ? "\\" : "/"
        return folder.hasSuffix(separator) ? folder + name : folder + separator + name
    }
    /// A name for the eyes: what can't be seen in it, or turns the order of the letters
    /// around, is written out.
    public static func shown(_ name: String) -> String {
        guard name.unicodeScalars.contains(where: hides) else { return name }
        var all = String.UnicodeScalarView()
        for one in name.unicodeScalars {
            if hides(one) { let code = String(one.value, radix: 16); all.append(contentsOf: ("\\u" + String(repeating: "0", count: max(0, 4 - code.count)) + code).unicodeScalars) } else { all.append(one) }
        }
        return String(all)
    }
    private static func hides(_ one: Unicode.Scalar) -> Bool {
        switch one.value {
        case 0..<0x20, 0x7f..<0xa0, 0x61c, 0x200b, 0x200e, 0x200f, 0x2028...0x202e, 0x2060...0x206f, 0xfeff: true
        default: false
        }
    }

    /// Two endings that belong together stay together: "shop.tar.gz".
    public static func split(_ name: String) -> (stem: String, ending: String) {
        let lower = name.lowercased()
        for double in [".tar.gz", ".tar.bz2", ".tar.xz"] where lower.hasSuffix(double) && lower.count > double.count { return (String(name.dropLast(double.count)), String(name.suffix(double.count))) }
        guard let dot = name.lastIndex(of: "."), dot != name.startIndex, name.index(after: dot) != name.endIndex else { return (name, "") }
        return (String(name[..<dot]), String(name[dot...]))
    }
    /// A name that is not taken yet: "a.log", then "a 2.log".
    public static func free(_ name: String, among taken: Set<String>) -> String {
        guard taken.contains(name) else { return name }
        let (stem, ending) = split(name)
        var n = 2
        while taken.contains("\(stem) \(n)\(ending)") { n += 1 }
        return "\(stem) \(n)\(ending)"
    }
    public static func type(of name: String) -> UTType {
        let ending = (name as NSString).pathExtension
        // The system knows none for these, and they are what one meets on servers.
        if ["conf", "cfg", "ini", "env", "service", "log", "toml", "lock"].contains(ending.lowercased()) || ending.isEmpty { return .plainText }
        return UTType(filenameExtension: ending) ?? .data
    }
    public static func kind(of name: String) -> String {
        let ending = (name as NSString).pathExtension
        if ending.isEmpty { return "Document" }
        let known = ["conf": "Configuration", "cfg": "Configuration", "ini": "Configuration", "env": "Configuration", "service": "Service", "toml": "Configuration", "log": "Log file"]
        if let words = known[ending.lowercased()] { return words }
        return UTType(filenameExtension: ending)?.localizedDescription.map { $0.prefix(1).uppercased() + $0.dropFirst() } ?? "\(ending.uppercased()) file"
    }
    /// The folder a path is in.
    public static func parent(_ path: String, windows: Bool) -> String? {
        let mark: Character = windows ? "\\" : "/", parts = path.split(separator: mark)
        guard let last = parts.last else { return nil }
        if windows { return parts.count == 1 ? nil : parts.count == 2 ? parts[0] + "\\" : String(path.dropLast(last.count + (path.hasSuffix("\\") ? 2 : 1))) }
        return parts.count == 1 ? "/" : "/" + parts.dropLast().joined(separator: "/")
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
