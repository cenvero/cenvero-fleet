// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

/// Sentences about the whole fleet. The Windows app says the same.
public enum Wording {
    /// Resting are servers that nobody has to look at but that do not run either:
    /// never reached yet, or known to be off.
    public static func fleet(_ servers: Int, troubled: Int, resting: Int = 0) -> (title: String, more: String) {
        if servers == 0 { return ("No servers yet", "Add the first one, and it shows up here.") }
        let calm = servers - troubled - resting, few = spelled(calm).lowercased()
        if troubled + resting == 0 {
            return ("All is well", calm == 1 ? "Your server is running normally." : "All \(few) servers are running normally.")
        }
        let title = switch (troubled, resting) {
        case (1, _): "One server needs you"
        case (2..., _): "\(spelled(troubled)) servers need you"
        case (_, 1): "One server is not running"
        default: "\(spelled(resting)) servers are not running"
        }
        return (title, calm == 0 ? "" : calm == 1 ? "The other one is running normally." : "The other \(few) are running normally.")
    }

    public static func spelled(_ n: Int) -> String {
        let words = ["No", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine", "Ten", "Eleven", "Twelve"]
        return words.indices.contains(n) ? words[n] : "\(n)"
    }
}
