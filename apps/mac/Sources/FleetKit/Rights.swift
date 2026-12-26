// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

/// Something an access can be allowed, in words, and the commands behind it.
public enum Right: String, CaseIterable, Sendable, Identifiable {
    case see, logs, services, ports, tunnels, files, playbooks, commands

    public var id: String { rawValue }

    public var title: String {
        switch self {
        case .see: "See how servers are"
        case .logs: "Read logs"
        case .services: "Start, stop and restart services"
        case .ports: "Open and close ports"
        case .tunnels: "Open tunnels"
        case .files: "Read and change files"
        case .playbooks: "Run playbooks"
        case .commands: "Run commands"
        }
    }

    public var commands: [String] {
        switch self {
        case .see: ["status", "inventory", "health", "top", "alerts", "doctor"]
        case .logs: ["logs", "journal"]
        case .services: ["service", "svc"]
        case .ports: ["port", "firewall", "fw"]
        case .tunnels: ["tunnel"]
        case .files: ["file", "files", "cp", "sync"]
        case .playbooks: ["run", "playbook", "ansible"]
        case .commands: ["exec", "job", "jobs"]
        }
    }

    /// Fleet lets nobody do this who may not change anything.
    public var changes: Bool { self != .see && self != .logs }

    /// Whoever may do this can do anything on those servers in the end.
    public var isFullControl: Bool { self == .files || self == .playbooks || self == .commands }
}

/// What an access may do and what not, as sentences.
public struct Rights: Equatable, Sendable {
    public var may: [String] = [], mayNot: [String] = []
    /// The same in a few words, for a list.
    public var short: String

    public init(allow: [String], deny: [String], onlyReads: Bool, changes: Bool, scoped: Bool) {
        if !scoped {
            may = ["Do everything, also change Fleet itself"]
            short = "Everything"
            return
        }
        func add(_ words: String, to list: inout [String]) { if !list.contains(words) { list.append(words) } }
        if allow.isEmpty {
            may = changes && !onlyReads ? ["See everything", "Change servers"] : ["See everything"]
            short = changes && !onlyReads ? "Read and change" : "Read only"
        } else {
            for command in allow where !deny.contains(command) {
                // On its list, but Fleet refuses it as long as nothing may be changed.
                if let words = Self.words(command, changes: changes) { add(words, to: &may) } else { add(Self.words(command, changes: true) ?? command, to: &mayNot) }
            }
            short = may.isEmpty ? "Nothing" : may.joined(separator: ", ")
        }
        for command in deny { add(Self.words(command, changes: true) ?? command, to: &mayNot) }
        if !changes { add("Change anything", to: &mayNot) }
    }

    /// What a command lets one do. Nil when it only changes things and that is not
    /// allowed; a command without words of its own is named as it is.
    static func words(_ command: String, changes: Bool) -> String? {
        switch command {
        case "status", "inventory", "health", "top", "alerts", "doctor", "errors": "See how servers are"
        case "logs", "journal": "Read logs"
        case "service", "svc": changes ? "Start, stop and restart services" : "See services"
        case "port": changes ? "Open and close ports" : "See open ports"
        case "firewall", "fw": changes ? "Open and close ports" : "See the firewall"
        case "file": changes ? "Read and change files" : "Read files"
        case "files", "cp", "sync", "filemanager": changes ? "Read and change files" : nil
        case "tunnel": changes ? "Open tunnels" : nil
        case "exec", "ssh": changes ? "Run commands" : nil
        case "job": changes ? "Run commands" : "See background jobs"
        case "jobs": "See background jobs"
        case "run": changes ? "Run playbooks" : nil
        case "playbook", "ansible": changes ? "Run playbooks" : "See playbooks"
        case "cron": changes ? "Change schedules" : "See schedules"
        case "server": changes ? "Add and remove servers" : "See servers"
        case "secret": changes ? "Change secrets" : "See the names of secrets"
        case "template": changes ? "Use templates" : "See templates"
        case "update", "agent": changes ? "Update Fleet itself" : "See whether Fleet is up to date"
        case "config", "drift", "tag", "token", "key", "policy", "cmd-policy", "notify": changes ? "Change with “fleet \(command)”" : "See with “fleet \(command)”"
        default: command
        }
    }
}

public extension Feature.Token {
    var rights: Rights { Rights(allow: allowCommands ?? [], deny: denyCommands ?? [], onlyReads: readOnlyDefault == true, changes: destructiveAllowed == true, scoped: scoped != false) }
}
