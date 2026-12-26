// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

/// Fleet's own playbooks. Their runs have the shape of Ansible's.
public enum Playbook {
    public struct Library: Decodable, Sendable {
        public struct Folder: Decodable, Sendable, Identifiable {
            public var id: String { path }
            public var path, name: String
            /// Fleet's own folder, where new ones are made.
            public var own: Bool?
            public var playbooks: [Entry]
            public var error: String?
        }
        public struct Entry: Decodable, Sendable, Identifiable, Hashable {
            public var id: String { path }
            public var path, name, title: String
            public var about, hosts: String?
            public var steps: Int
            /// The kinds of its steps in order, each once.
            public var kinds: [String]?
            public var lastRun: Ansible.Library.Entry.Last?
            /// Why it cannot be run.
            public var error: String?
        }
        public var folders: [Folder]
        public init(folders: [Folder] = []) { self.folders = folders }
        public var playbooks: [Entry] { folders.flatMap(\.playbooks) }
    }

    /// What a field of a step holds.
    public enum Value: Codable, Sendable, Hashable {
        case text(String), list([String]), flag(Bool), number(Double), retry(times: Int, wait: String)

        private struct Retry: Codable { var times: Int; var wait: String? }

        public init(from decoder: any Decoder) throws {
            let container = try decoder.singleValueContainer()
            if let flag = try? container.decode(Bool.self) { self = .flag(flag) }
            else if let number = try? container.decode(Double.self) { self = .number(number) }
            else if let text = try? container.decode(String.self) { self = .text(text) }
            else if let list = try? container.decode([String].self) { self = .list(list) }
            else { let retry = try container.decode(Retry.self); self = .retry(times: retry.times, wait: retry.wait ?? "") }
        }

        public func encode(to encoder: any Encoder) throws {
            var container = encoder.singleValueContainer()
            switch self {
            case .text(let text): try container.encode(text)
            case .list(let list): try container.encode(list)
            case .flag(let flag): try container.encode(flag)
            case .number(let number): if number == number.rounded(), abs(number) < 1e12 { try container.encode(Int(number)) } else { try container.encode(number) }
            case .retry(let times, let wait): try container.encode(Retry(times: times, wait: wait.isEmpty ? nil : wait))
            }
        }

        /// As it stands in a field to type into.
        public var words: String {
            switch self {
            case .text(let text): text
            case .list(let list): list.joined(separator: ", ")
            case .flag(let flag): flag ? "yes" : "no"
            case .number(let number): number == number.rounded() && abs(number) < 1e12 ? "\(Int(number))" : "\(number)"
            case .retry(let times, let wait): wait.isEmpty ? "\(times) times" : "\(times) times, every \(wait)"
            }
        }
        public var isEmpty: Bool {
            switch self {
            case .text(let text): text.isEmpty
            case .list(let list): list.isEmpty
            case .flag, .number: false
            case .retry(let times, _): times == 0
            }
        }
    }

    public struct Step: Codable, Sendable, Hashable, Identifiable {
        /// Only for the editor; the file knows no such thing.
        public let id: UUID
        public var name, kind: String
        public var summary: String?
        /// Fleet can take it back.
        public var undo: Bool?
        public var fields, options: [String: Value]

        private enum Key: String, CodingKey { case name, kind, summary, undo, fields, options }
        public init(name: String, kind: String, fields: [String: Value] = [:], options: [String: Value] = [:]) {
            id = UUID()
            (self.name, self.kind, self.fields, self.options) = (name, kind, fields, options)
        }
        public init(from decoder: any Decoder) throws {
            let c = try decoder.container(keyedBy: Key.self)
            id = UUID()
            name = try c.decode(String.self, forKey: .name)
            kind = try c.decode(String.self, forKey: .kind)
            summary = try c.decodeIfPresent(String.self, forKey: .summary)
            undo = try c.decodeIfPresent(Bool.self, forKey: .undo)
            fields = try c.decodeIfPresent([String: Value].self, forKey: .fields) ?? [:]
            options = try c.decodeIfPresent([String: Value].self, forKey: .options) ?? [:]
        }
        public func encode(to encoder: any Encoder) throws {
            var c = encoder.container(keyedBy: Key.self)
            try c.encode(name, forKey: .name)
            try c.encode(kind, forKey: .kind)
            try c.encode(fields.filter { !$0.value.isEmpty }, forKey: .fields)
            try c.encode(options.filter { !$0.value.isEmpty }, forKey: .options)
        }
    }

    /// What is asked for before a run.
    public struct Input: Codable, Sendable, Hashable {
        public var name: String
        public var label, about, `default`: String?
        public var choices: [String]?
        public var required: Bool?
        /// The name of a stored secret it is taken from.
        public var secret: String?
        /// One without a usual value has to be filled in.
        public init(name: String, label: String? = nil) { self.name = name; self.label = label; required = true }
        public var title: String { label.flatMap { $0.isEmpty ? nil : $0 } ?? name }
    }

    public struct Rollout: Codable, Sendable, Hashable {
        public var first: Int?
        public var atOnce: Value?
        public var stopAfter: Int?
        public var pause: String?
        public init() {}

        /// "One server first, then 25% at once"
        public var words: String {
            let once = atOnce.map(\.words).flatMap { $0.isEmpty ? nil : $0 } ?? "1"
            let rest = once == "1" ? "one after the other" : once == "100%" ? "all at once" : "\(once) at once"
            guard let first, first > 0 else { return rest.prefix(1).uppercased() + rest.dropFirst() }
            return "\(first == 1 ? "One server" : "\(Wording.spelled(first)) servers") first, then \(once == "1" ? "the others" : rest)"
        }
    }

    public struct Book: Codable, Sendable, Hashable {
        public var path, name, digest: String?
        public var title: String
        public var about, hosts, onFail: String?
        public var inputs: [Input]?
        public var rollout: Rollout?
        public var steps: [Step]
        /// The servers that hosts means now.
        public var servers: [String]?
        public var text: String?
        /// Why it cannot be run.
        public var error: String?
        /// Saving it from the editor loses the comments of the file.
        public var comments, own: Bool?
        public init(title: String, steps: [Step] = []) { self.title = title; self.steps = steps }
    }

    /// What a step can be, for the editor.
    public struct Catalog: Decodable, Sendable {
        public struct Choice: Decodable, Sendable, Hashable, Identifiable { public var id, title: String }
        public struct Field: Decodable, Sendable, Hashable, Identifiable {
            public var id, title, kind: String
            public var about, needs, oneOf: String?
            public var optional: Bool?
            public var `default`: Value?
            public var choices: [Choice]?
        }
        public struct Kind: Decodable, Sendable, Hashable, Identifiable {
            public var id: String { kind }
            public var kind, title: String
            public var about, undo: String?
            public var systems: [String]?
            public var fields: [Field]
        }
        public var steps: [Kind]
        public var options: [Field]?
        public init(steps: [Kind] = []) { self.steps = steps }
    }

    public struct Starter: Decodable, Sendable, Identifiable { public var id, title: String; public var about: String?; public var steps: Int? }

    public struct Request: Encodable, Sendable {
        public var playbook: String
        public var servers: [String]
        public var check = false
        public var inputs: [String: String]
        public var requireApproval = false
        public var confirm = false
        public init(playbook: String, servers: [String], inputs: [String: String] = [:]) { self.playbook = playbook; self.servers = servers; self.inputs = inputs }
    }
}

public extension FleetClient {
    private static var base: String { "/api/app/playbooks/" }

    func books() async throws -> Playbook.Library { try await get(Self.base + "library") }
    func addBooks(_ folder: String) async throws { try await post(Self.base + "library", json: ["path": .text(folder)]) }
    func removeBooks(_ folder: String) async throws { try await post(Self.base + "library/remove", json: ["path": .text(folder)]) }
    func bookCatalog() async throws -> Playbook.Catalog { try await get(Self.base + "catalog") }
    func book(_ path: String) async throws -> Playbook.Book { try await get(Self.base + "playbook", [("path", path)]) }
    func bookStarters() async throws -> [Playbook.Starter] {
        struct Answer: Decodable { var starters: [Playbook.Starter] }
        let answer: Answer = try await get(Self.base + "starters")
        return answer.starters
    }
    func secretNames() async throws -> [String] {
        struct Answer: Decodable { var secrets: [String] }
        let answer: Answer = try await get(Self.base + "secrets")
        return answer.secrets
    }
    func newBook(_ title: String, from starter: String) async throws -> Playbook.Book { try await post(Self.base + "playbook/new", json: ["title": .text(title), "from": .text(starter)]) }
    func removeBook(_ path: String) async throws { try await post(Self.base + "playbook/remove", json: ["path": .text(path)]) }
    /// Puts a file of this computer beside a playbook; returns what the step then names.
    func bring(_ file: String, to playbook: String) async throws -> String {
        struct Answer: Decodable { var from: String }
        let answer: Answer = try await post(Self.base + "playbook/file", json: ["path": .text(playbook), "source": .text(file)])
        return answer.from
    }
    func save(_ book: Playbook.Book) async throws -> Playbook.Book {
        struct Body: Encodable { var path, digest: String; var playbook: Playbook.Book }
        var content = book
        (content.path, content.name, content.digest, content.servers, content.text, content.error, content.comments, content.own) = (nil, nil, nil, nil, nil, nil, nil, nil)
        return try await post(Self.base + "playbook", encoded: Body(path: book.path ?? "", digest: book.digest ?? "", playbook: content))
    }

    /// Saves the text of a playbook, for a file that no editor can read.
    func save(_ text: String, of book: Playbook.Book) async throws -> Playbook.Book {
        try await post(Self.base + "playbook", json: ["path": .text(book.path ?? ""), "digest": .text(book.digest ?? ""), "text": .text(text)])
    }

    func start(_ request: Playbook.Request) async throws -> Ansible.Run { try await post(Self.base + "runs", encoded: request) }
    func bookRun(_ id: String) async throws -> Ansible.Run { try await get(Self.base + "run", [("id", id)]) }
    func bookRuns(of playbook: String?) async throws -> [Ansible.Run] {
        struct Answer: Decodable { var runs: [Ansible.Run] }
        let answer: Answer = try await get(Self.base + "runs", (playbook.map { [("playbook", $0)] } ?? []) + [("limit", "20")])
        return answer.runs
    }
    func cancelBook(_ id: String) async throws { try await post(Self.base + "run/cancel", json: ["id": .text(id)]) }
    func answerBook(_ id: String, _ yes: Bool) async throws { try await post(Self.base + "run/answer", json: ["id": .text(id), "yes": .flag(yes)]) }
    func decideBook(_ id: String, approve: Bool) async throws { try await post(Self.base + "run/" + (approve ? "approve" : "reject"), json: ["id": .text(id)]) }
}
