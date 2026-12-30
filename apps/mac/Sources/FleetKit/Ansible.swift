// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

/// Playbooks, as docs/ansible-api.md describes them.
public enum Ansible {
    public struct Status: Decodable, Sendable {
        public struct Program: Decodable, Sendable { public var version, origin: String }
        public struct Check: Decodable, Sendable, Identifiable {
            public var id: String { name }
            public var name: String
            public var ok: Bool
            public var detail: String
            public var hint: String?
        }
        public struct Install: Decodable, Sendable { public var state: String; public var log: [String]; public var error: String? }
        public var supported, ready, installable: Bool
        public var ansible: Program?
        public var install: Install
        public var checks: [Check]
    }

    public struct Library: Decodable, Sendable {
        public struct Folder: Decodable, Sendable, Identifiable {
            public var id: String { path }
            public var path, name: String
            public var playbooks: [Entry]
            public var error: String?
        }
        public struct Entry: Decodable, Sendable, Identifiable, Hashable {
            public struct Play: Decodable, Sendable, Hashable { public var name, hosts: String }
            public struct Last: Decodable, Sendable, Hashable { public var id, state: String; public var check: Bool; public var createdAt: Date }
            public var id: String { path }
            public var path, name: String
            public var plays: [Play]
            public var prompts: Bool
            public var lastRun: Last?
        }
        public var folders: [Folder]
        public init(folders: [Folder] = []) { self.folders = folders }
        public var playbooks: [Entry] { folders.flatMap(\.playbooks) }
    }

    public struct Recap: Decodable, Sendable, Identifiable {
        public var id: String { server }
        public var server, status: String
        public var ok, changed, failed, skipped, unreachable: Int
    }
    public struct Play: Decodable, Sendable { public var id: Int; public var name: String; public var tasks: [Task]? }
    public struct Task: Decodable, Sendable, Identifiable {
        public var id, play: Int
        public var name: String
        public var action, path: String?
        public var results: [Result]?
        public var startedAt: Date?
    }
    public struct Result: Decodable, Sendable {
        public var task: Int
        public var server, status: String
        public var ignored, hidden: Bool?
        public var message, stdout, stderr, diff: String?
        public var durationMs: Int?
        /// What became of it when it was taken back; Fleet's own playbooks only.
        public var undo: Undo?
        public struct Undo: Decodable, Sendable { public var status: String; public var message: String? }
    }
    public struct Output: Decodable, Sendable { public var stream, text: String }

    public struct Run: Decodable, Sendable, Identifiable {
        public var id, state, playbook, name: String
        public var servers: [String]
        public var check: Bool
        public var createdAt: Date
        public var startedAt, endedAt: Date?
        public var durationMs: Int?
        public var error, digest, requestedBy, currentTask: String?
        public var options: [String]?
        public var recap: [Recap]
        public var plays: [Play]?
        public var output: [Output]?
        public var lastSeq: Int?
        /// These three only for Fleet's own playbooks.
        public var title: String?
        public var inputs: [Filled]?
        /// What a person is asked while the state is "asking".
        public var question: Question?
        /// What will run, while the state is "waiting". Without it the request is from
        /// before Fleet kept a copy, and can't be approved.
        public var requested: Requested?
        public struct Filled: Decodable, Sendable, Hashable { public var label, value: String }
        public struct Question: Decodable, Sendable, Hashable { public var text: String; public var servers: [String]? }

        public var isOver: Bool { !["running", "waiting", "asking"].contains(state) }
        public var tasks: [Task] { (plays ?? []).flatMap { $0.tasks ?? [] } }

        /// Takes in one event of the stream.
        public mutating func apply(_ event: Event) {
            lastSeq = max(lastSeq ?? 0, event.seq)
            if var now = event.run {
                (now.plays, now.output, now.lastSeq) = (plays, output, lastSeq)
                self = now
            }
            if var play = event.play, !(plays ?? []).contains(where: { $0.id == play.id }) {
                play.tasks = play.tasks ?? []
                plays = (plays ?? []) + [play]
            }
            if let task = event.task, let index = (plays ?? []).firstIndex(where: { $0.id == task.play }), plays![index].tasks?.contains(where: { $0.id == task.id }) != true {
                plays![index].tasks = (plays![index].tasks ?? []) + [task]
            }
            if let result = event.result {
                for p in (plays ?? []).indices {
                    guard let t = plays![p].tasks?.firstIndex(where: { $0.id == result.task }) else { continue }
                    var results = plays![p].tasks![t].results ?? []
                    results.removeAll { $0.server == result.server }
                    plays![p].tasks![t].results = results + [result]
                }
            }
            if let text = event.output { output = (output ?? []) + [text] }
        }
    }

    /// The copy that was made when a run was requested. Exactly this runs.
    public struct Requested: Decodable, Sendable {
        public struct File: Decodable, Sendable, Hashable { public var path: String; public var bytes: Int64; public var link: String? }
        /// Where the copy can be read, and the text of the playbook in it.
        public var folder, playbook: String
        public var unusualCharacters: Bool?
        /// All but the playbook, and how many there are besides.
        public var files: [File]?
        public var more: Int?
        /// There is something else in the playbook's own folder now.
        public var changed: Bool
        public var changedNote: String?
        /// The text for the eyes: what can't be seen in it is written out.
        public var shownPlaybook: String {
            // To Swift the two characters that end a line on Windows are a single one.
            let text = playbook.replacing("\r\n", with: "\n")
            return (text.hasSuffix("\n") ? text.dropLast() : text[...]).split(separator: "\n", omittingEmptySubsequences: false).map { line in
                line.split(separator: "\t", omittingEmptySubsequences: false).map { FileNames.shown(String($0)) }.joined(separator: "\t")
            }.joined(separator: "\n")
        }
    }

    public struct Event: Decodable, Sendable {
        public var seq: Int
        public var run: Run?
        public var play: Play?
        public var task: Task?
        public var result: Result?
        public var output: Output?
    }

    public struct Plan: Decodable, Sendable {
        public var servers: [String]
        public var confirmRequired: Bool
        public var confirmReason: String?
        public var warnings: [String]?
    }

    /// What to run, where and how.
    public struct Request: Encodable, Sendable {
        public var playbook: String
        public var servers: [String]
        public var check = false
        public var diff = true
        public var become = false
        public var becomePassword: String?
        public var tags: [String]?
        public var extraVars: [String]?
        public var requireApproval = false
        public var confirm = false
        public init(playbook: String, servers: [String]) { self.playbook = playbook; self.servers = servers }
    }
}

public extension FleetClient {
    func ansible() async throws -> Ansible.Status { try await get("/api/app/ansible/status") }
    func installAnsible() async throws { try await post("/api/app/ansible/install", []) }
    func library() async throws -> Ansible.Library { try await get("/api/app/ansible/library") }
    func addLibrary(_ folder: String) async throws { try await post("/api/app/ansible/library", json: ["path": .text(folder)]) }
    func removeLibrary(_ folder: String) async throws { try await post("/api/app/ansible/library/remove", json: ["path": .text(folder)]) }
    func check(_ request: Ansible.Request) async throws -> Ansible.Plan { try await post("/api/app/ansible/check", encoded: request) }
    func start(_ request: Ansible.Request) async throws -> Ansible.Run { try await post("/api/app/ansible/runs", encoded: request) }
    func playbookRun(_ id: String) async throws -> Ansible.Run { try await get("/api/app/ansible/run", [("id", id)]) }
    func playbookRuns(of playbook: String) async throws -> [Ansible.Run] {
        struct Answer: Decodable { var runs: [Ansible.Run] }
        let answer: Answer = try await get("/api/app/ansible/runs", [("playbook", playbook), ("limit", "20")])
        return answer.runs
    }
    func cancelPlaybook(_ id: String) async throws { try await post("/api/app/ansible/run/cancel", json: ["id": .text(id)]) }
    func decidePlaybook(_ id: String, approve: Bool) async throws { try await post("/api/app/ansible/run/" + (approve ? "approve" : "reject"), json: ["id": .text(id)]) }
}

public extension Ansible.Status.Check {
    /// The controller's words are made for a terminal; these are for a window.
    func words(installable: Bool, computer: String = "this Mac") -> (title: String, more: String?) {
        switch (name, ok) {
        case ("ansible-playbook", false) where detail == "not installed":
            ("Ansible isn’t on \(computer) yet", installable ? "Fleet can install it. Everything it needs is there." : nil)
        case ("python", false): ("Python is missing", hint.map(Self.sentence))
        case ("servers", true): (detail.hasPrefix("all 1 ") ? "Your server can run playbooks" : "All of your servers can run playbooks", nil)
        case ("servers", false) where detail == "there are none yet": ("There are no servers yet", "Add one, and playbooks can run on it.")
        default: (Self.sentence(detail), hint.map(Self.sentence))
        }
    }

    private static func sentence(_ text: String) -> String { text.prefix(1).uppercased() + text.dropFirst() }
}
