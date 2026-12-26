// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

/// What a problem means for the person who sees it, and what usually helps. For
/// those who meet it the first time; the Windows app says the same.
public struct Advice: Hashable, Sendable {
    public var means, helps: String

    public init?(_ kind: Insight.Kind) {
        switch kind {
        case .diskFull:
            means = "When a disk is full, programs can no longer save anything. Databases stop, and signing in can fail."
            helps = "Find what takes the room. Old logs and old backups are usually what can go."
        case .offline:
            means = "Fleet can neither see nor change this server. It may still be working for the people who use it."
            helps = "Try to reconnect. If it stays silent, see at your provider whether it is switched on."
        case .memory:
            means = "When memory runs out, the system ends programs to save itself, often the largest one."
            helps = "See which service needs so much. Restarting that one frees the memory at once."
        case .serviceFailed:
            means = "What this service does is not available at the moment."
            helps = "The last lines of its log usually say why it stopped. Then restart it."
        case .approval:
            means = "Somebody asked for this. Nothing happens until you decide."
            helps = "Read what exactly runs, and on which servers."
        case .update, .alert:
            return nil
        }
    }
}

/// Words a newcomer may not know, each in one sentence.
public enum Glossary {
    public static func explain(_ word: String) -> String {
        switch word {
        case "CPU": "How busy the processor is. Short peaks are normal"
        case "Memory": "How much of the working memory is taken. Close to full makes a server slow"
        case "Disk": "How full the fullest disk is. A full disk stops programs"
        case "Agent": "The small program Fleet has put on the server. This is its version"
        case "Uptime": "How long the server has been running without a restart"
        case "Open ports": "The doors the firewall leaves open to the outside"
        case "Tags": "Labels of your own, to find servers and to choose them for playbooks"
        case "Updates": "Newer versions of installed software that wait to be installed"
        case "Address": "Where Fleet reaches the server"
        default: ""
        }
    }
}
