// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

/// What a day of readings comes to, in a few words.
public enum Course {
    case processor, memory, disk

    /// series has shares from 0 to 1, oldest first.
    public func words(_ series: [Double]) -> String {
        guard series.count > 11 else { return "The course starts with the next readings" }
        let mean = series.reduce(0, +) / Double(series.count)
        switch self {
        case .processor:
            if mean > 0.75 { return "Busy all day" }
            let edge = max(0.6, mean + 0.22)
            // It is over only once it is clearly below, or one that wavers would count twice.
            var peaks = 0, high = false
            for value in series { if value >= edge { if !high { peaks += 1 }; high = true } else if value < edge - 0.15 { high = false } }
            return switch peaks {
            case 0: mean < 0.15 ? "Hardly anything to do today" : "Calm all day"
            case 1: "One peak today"
            case 2...4: "\(Wording.spelled(peaks)) peaks today"
            default: "Up and down all day"
            }
        case .memory, .disk:
            // The ends are averages, so that one odd reading decides nothing.
            let n = max(1, series.count / 12), change = Int(((series.suffix(n).reduce(0, +) - series.prefix(n).reduce(0, +)) / Double(n) * 100).rounded())
            return abs(change) < 2 ? "Steady all day" : change > 0 ? "\(change) points more than yesterday" : "\(-change) points less than yesterday"
        }
    }
}

/// What lies in a folder, for people who do not know the names of folders.
public enum FolderKind {
    public static func name(_ path: String) -> String {
        let lower = path.lowercased().replacingOccurrences(of: "\\", with: "/")
        let known: [(String, String)] = [
            ("/var/log", "Logs"), ("/var/lib/postgresql", "Databases"), ("/var/lib/mysql", "Databases"), ("/var/lib/mongodb", "Databases"), ("/var/lib/docker", "Containers"), ("/var/lib/containerd", "Containers"),
            ("/var/cache", "Caches"), ("backup", "Backups"), ("/home", "Home folders"), ("/users", "Home folders"), ("/root", "Home folders"), ("/usr", "Programs"), ("/opt", "Programs"), ("/program files", "Programs"),
            ("/srv", "Served files"), ("/var/www", "Served files"), ("/boot", "System"), ("/windows", "System"), ("/system", "System"), ("/etc", "System"), ("/lib", "System"), ("/var", "Data and logs"),
        ]
        let place = lower.dropFirst().first == ":" ? String(lower.dropFirst(2)) : lower
        let found = known.first { $0.0.hasPrefix("/") ? place == $0.0 || place.hasPrefix($0.0 + "/") : place.contains($0.0) }
        if let found { return found.1 }
        return path.split { $0 == "/" || $0 == "\\" }.last.map(String.init) ?? path
    }

    /// The parts of a full disk: the largest kinds by name and the rest.
    public static func parts(_ items: [(path: String, bytes: Int64)], used: Int64, most: Int = 2) -> [(name: String, bytes: Int64)] {
        var sums: [(name: String, bytes: Int64)] = []
        for item in items {
            let kind = name(item.path)
            if let i = sums.firstIndex(where: { $0.name == kind }) { sums[i].bytes += item.bytes } else { sums.append((kind, item.bytes)) }
        }
        guard sums.reduce(0, { $0 + $1.bytes }) * 4 > used else { return [] } // too little is known to speak of parts
        let shown = sums.sorted { $0.bytes > $1.bytes }.prefix(most), rest = max(0, used - shown.reduce(0) { $0 + $1.bytes })
        return shown + (rest > 0 && !shown.isEmpty ? [("The rest", rest)] : [])
    }
}
