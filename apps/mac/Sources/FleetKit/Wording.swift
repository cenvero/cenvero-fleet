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

    /// The one sentence on top of the overview.
    public static func fine(_ fine: Int, of all: Int) -> String {
        if all == 0 { return "No servers yet" }
        if fine == all { return all == 1 ? "Your server is fine" : all == 2 ? "Both servers are fine" : "All \(spelled(all).lowercased()) servers are fine" }
        if fine == 0 { return all == 1 ? "Your server needs you" : "None of your \(spelled(all).lowercased()) servers is fine" }
        return "\(spelled(fine)) of your \(spelled(all).lowercased()) servers \(fine == 1 ? "is" : "are") fine"
    }

    /// Two sentences as one: "a is offline, and the CPU of b is busy".
    public static func both(_ sentences: [String]) -> String {
        guard sentences.count > 1 else { return sentences.first ?? "" }
        let second = sentences[1].hasPrefix("The ") ? "t" + sentences[1].dropFirst() : sentences[1]
        return "\(sentences[0]), and \(second)"
    }

    /// What a command lets one do; nil for one without a word of its own.
    public static func may(_ command: String) -> String? {
        switch command {
        case "exec", "run": "Run commands"
        case "logs": "Read logs"
        case "service": "See and restart services"
        case "job": "Run background jobs"
        case "file", "sync": "Move files"
        case "playbook", "ansible": "Run playbooks"
        case "update": "Install updates"
        case "firewall", "fw", "port": "Change the firewall"
        case "template": "Use templates"
        case "script": "Run scripts"
        case "tunnel": "Open tunnels"
        case "server": "Manage servers"
        case "secret": "Manage secrets"
        case "status", "metrics", "health": "See how servers are"
        default: nil
        }
    }

    /// Who has asked: "token:deploy" is the token of that name, "ada (app)" is ada
    /// in the app.
    public static func who(_ name: String?) -> String {
        guard var name, !name.isEmpty else { return "someone" }
        if name.hasPrefix("token:") { return "the token “\(name.dropFirst(6))”" }
        if let slash = name.firstIndex(of: "\\") { name = String(name[name.index(after: slash)...]) }
        return name.hasSuffix(" (app)") ? name.dropLast(6) + " in the app" : name
    }

    public static func spelled(_ n: Int) -> String {
        let words = ["No", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine", "Ten", "Eleven", "Twelve"]
        return words.indices.contains(n) ? words[n] : "\(n)"
    }
}
