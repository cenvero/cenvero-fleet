// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

/// The daemon, as the app sees it.
public struct FleetClient: Sendable {
    let connection: Connection

    public init(socket: String) { connection = Connection(socket: socket) }

    // MARK: Reading

    public func hello() async throws -> API.Hello { try await get("/api/app/hello") }
    public func overview() async throws -> API.Overview { try await get("/api/overview") }
    public func insights() async throws -> API.Insights { try await get("/api/app/insights") }
    public func history(hours: Int, buckets: Int, server: String? = nil) async throws -> API.History {
        try await get("/api/app/history", [("hours", "\(hours)"), ("buckets", "\(buckets)")] + (server.map { [("server", $0)] } ?? []))
    }
    public func server(_ name: String) async throws -> API.ServerDetail { try await get("/api/app/server", [("name", name)]) }
    public func services(_ server: String) async throws -> API.Services { try await get("/api/app/services", [("server", server)]) }
    public func updates(check: Bool = false) async throws -> API.Updates { try await get("/api/app/updates", check ? [("check", "1")] : []) }
    public func places() async throws -> API.Places { try await get("/api/servers") }
    public func folder(_ server: String, _ path: String, hidden: Bool = false) async throws -> API.Folder {
        try await get("/api/list", [("server", server), ("path", path)] + (hidden ? [("hidden", "1")] : []))
    }
    public func preview(_ path: String, server: String) async throws -> API.Preview { try await get("/api/preview", [("server", server), ("path", path), ("kind", "text")]) }
    public func approvals() async throws -> [API.Approval] {
        struct Answer: Decodable { var approvals: [API.Approval] }
        let answer: Answer = try await get("/api/app/approvals")
        return answer.approvals
    }

    // MARK: Changing

    public func act(on unit: String, server: String, action: String, confirmed: Bool = false) async throws {
        try await post("/api/app/services", json: ["server": .text(server), "unit": .text(unit), "action": .text(action), "confirm": .flag(confirmed)])
    }

    /// Runs command on servers; returns the id to follow it with.
    public func run(_ command: String, on servers: [String], confirmed: Bool = false, needsApproval: Bool = false) async throws -> String {
        struct Answer: Decodable { var id: String }
        let answer: Answer = try await post("/api/app/exec", json: ["servers": .list(servers), "command": .text(command), "confirm": .flag(confirmed), "require_approval": .flag(needsApproval)])
        return answer.id
    }
    public func exec(_ id: String) async throws -> API.Exec { try await get("/api/app/exec", [("id", id)]) }
    public func cancelExec(_ id: String) async throws { try await post("/api/app/exec/cancel", [("id", id)]) }

    public func decide(_ approval: String, approve: Bool, reason: String = "") async throws {
        try await post("/api/app/approvals", json: ["id": .text(approval), "decision": .text(approve ? "approve" : "reject"), "reason": .text(reason)])
    }
    public func acknowledge(_ alerts: [String]) async throws { try await post("/api/app/alerts", json: ["ids": .list(alerts), "action": .text("ack")]) }
    public func snooze(_ alerts: [String], minutes: Int) async throws {
        try await post("/api/app/alerts", json: ["ids": .list(alerts), "action": .text("suppress"), "minutes": .number(minutes)])
    }
    /// Returns the id to follow it with, as addServer does.
    public func applyUpdate() async throws -> String {
        struct Answer: Decodable { var id: String }
        let answer: Answer = try await post("/api/app/updates/apply")
        return answer.id
    }

    // MARK: Jobs

    public func offers() async throws -> [Job.Offer] {
        struct Answer: Decodable { var tasks: [Job.Offer] }
        let answer: Answer = try await get("/api/app/tasks/catalog")
        return answer.tasks
    }
    /// Careful is one server after the other, and an end as soon as one of them is not well afterwards.
    public func start(_ job: String, on servers: [String], with params: [String: String], confirmed: Bool, careful: Bool = false) async throws -> String {
        struct Order: Encodable { var task: String; var servers: [String]; var params: [String: String]; var confirm: Bool; var atOnce: Int?; var stopOnFailure: Bool? }
        struct Answer: Decodable { var id: String }
        let answer: Answer = try await post("/api/app/tasks/run", encoded: Order(task: job, servers: servers, params: params, confirm: confirmed, atOnce: careful ? 1 : nil, stopOnFailure: careful ? true : nil))
        return answer.id
    }
    /// What a task would run, without running it. An older daemon does not know this.
    public func preview(_ job: String, on servers: [String], with params: [String: String]) async throws -> [Job.Command] {
        struct Order: Encodable { var task: String; var servers: [String]; var params: [String: String] }
        struct Answer: Decodable { var commands: [Job.Command] }
        let answer: Answer = try await post("/api/app/tasks/preview", encoded: Order(task: job, servers: servers, params: params))
        return answer.commands
    }
    public func job(_ id: String) async throws -> Job.Run { try await get("/api/app/tasks/run", [("id", id)]) }
    public func jobs() async throws -> [Job.Run] {
        struct Answer: Decodable { var runs: [Job.Run] }
        let answer: Answer = try await get("/api/app/tasks/runs")
        return answer.runs
    }
    public func cancelJob(_ id: String) async throws { try await post("/api/app/tasks/cancel", [("id", id)]) }

    /// A server to add. The password only ever travels in the body of the request.
    public struct NewServer: Encodable, Sendable {
        public var name, address, user: String
        public var port: Int
        public var key, password: String?
        public var sudo: Bool
        /// Where the agent will listen; nil for the port all others use.
        public var agentPort: Int?
        public init(name: String, address: String, port: Int, user: String, key: String?, password: String?, sudo: Bool, agentPort: Int? = nil) {
            self.name = name; self.address = address; self.port = port; self.user = user; self.key = key; self.password = password; self.sudo = sudo; self.agentPort = agentPort
        }
    }
    public func add(_ server: NewServer) async throws -> String {
        struct Answer: Decodable { var id: String }
        let answer: Answer = try await post("/api/app/servers/add", encoded: server)
        return answer.id
    }

    /// Follows something that goes in stages to its end, and throws when it failed.
    public func stages(_ path: String, _ id: String, each: @MainActor @Sendable (Step) -> Void) async throws {
        struct End: Decodable { struct Problem: Decodable { var code, message: String; var hint: String? }; var ok: Bool; var error: Problem?; var details: String? }
        for try await event in try await stream(path, [("id", id)]) {
            let data = Data(event.data.utf8)
            if event.event == "stage", let stage = try? API.decoder().decode(Step.self, from: data) { await each(stage) }
            if event.event == "done", let end = try? API.decoder().decode(End.self, from: data) {
                if end.ok { return }
                throw FleetError(code: end.error?.code ?? "failed", message: end.error?.message ?? "It did not work.", hint: end.error?.hint ?? end.details)
            }
        }
        throw FleetError(code: "lost", message: "The connection to Fleet was lost. What was begun goes on.")
    }

    /// Starts a fleet command, such as ["server", "reconnect"]. Secrets go in through
    /// input, never into the arguments.
    public func command(_ path: [String], _ arguments: [String] = [], input: String = "") async throws -> API.Run {
        struct Answer: Decodable { var run: API.Run }
        let answer: Answer = try await post("/api/runs", json: ["path": .list(path), "args": .list(arguments), "stdin": .text(input)])
        return answer.run
    }

    // MARK: Files

    public func makeFolder(_ name: String, in folder: String, server: String) async throws { try await post("/api/mkdir", [("server", server), ("dir", folder), ("name", name)]) }
    public func rename(_ path: String, to name: String, server: String) async throws { try await post("/api/mv", [("server", server), ("from", path), ("name", name)]) }
    public func delete(_ path: String, isFolder: Bool, server: String) async throws {
        try await post("/api/rm", [("server", server), ("path", path)] + (isFolder ? [("recursive", "true")] : []))
    }
    /// Within one server, to another folder.
    public func move(_ path: String, to target: String, server: String) async throws { try await post("/api/mv", [("server", server), ("from", path), ("to", target)]) }
    public func makeFile(_ name: String, in folder: String, server: String) async throws { try await post("/api/touch", [("server", server), ("dir", folder), ("name", name)]) }
    public func duplicate(_ path: String, server: String) async throws { try await post("/api/duplicate", [("server", server), ("path", path)]) }
    public func setMode(_ mode: Int, of path: String, server: String) async throws { try await post("/api/chmod", [("server", server), ("path", path), ("mode", String(mode, radix: 8))]) }
    /// Unpacks an archive into the folder it is in.
    public func unpack(_ path: String, server: String) async throws { try await post("/api/extract", [("server", server), ("path", path)]) }
    /// A whole text file, to change it.
    public func text(of path: String, server: String) async throws -> API.TextFile { try await get("/api/read", [("server", server), ("path", path)]) }
    /// Writes it, unless it has changed since it was read.
    public func write(_ content: String, to path: String, server: String, read: String, inPlace: Bool = false) async throws {
        try await send("POST", "/api/write", [("server", server), ("path", path), ("base", read)] + (inPlace ? [("in_place", "1")] : []), body: Data(content.utf8), type: "application/octet-stream")
    }
    public func compress(_ names: [String], in folder: String, archive: String, server: String) async throws {
        try await post("/api/compress", [("server", server), ("dir", folder), ("archive", archive), ("format", "tar.gz")] + names.map { ("name", $0) })
    }
    /// Copies between two places; "" is this Mac.
    public func copy(from: (server: String, path: String), to: (server: String, path: String), isFolder: Bool, moving: Bool = false) async throws -> String {
        struct Answer: Decodable { var id: String }
        let answer: Answer = try await post(moving ? "/api/move" : "/api/copy", [("srcServer", from.server), ("srcPath", from.path), ("dstServer", to.server), ("dstPath", to.path)] + (isFolder ? [("recursive", "1")] : []))
        return answer.id
    }

    public func stopTransfer(_ id: String) async throws { try await post("/api/transfers/cancel", [("id", id)]) }

    // MARK: Terminals

    public func openTerminal(_ server: String, columns: Int, rows: Int) async throws -> API.Terminal {
        struct Answer: Decodable { var session: API.Terminal }
        let answer: Answer = try await post("/api/term/open", [("server", server), ("cols", "\(columns)"), ("rows", "\(rows)")])
        return answer.session
    }
    public func type(_ bytes: Data, into terminal: String) async throws { try await send("POST", "/api/term/input", [("id", terminal)], body: bytes, type: "application/octet-stream") }
    public func resize(_ terminal: String, columns: Int, rows: Int) async throws { try await post("/api/term/resize", [("id", terminal), ("cols", "\(columns)"), ("rows", "\(rows)")]) }
    public func closeTerminal(_ terminal: String) async throws { try await post("/api/term/close", [("id", terminal)]) }

    // MARK: Streams

    public func stream(_ path: String, _ query: [(String, String)] = []) async throws -> AsyncThrowingStream<ServerEvent, any Error> {
        let response = try await connection.open("GET", path, query: query)
        guard response.status == 200 else { throw try await Self.failure(response) }
        return AsyncThrowingStream { continuation in
            let reading = Task {
                var parser = EventParser()
                do {
                    for try await data in response.body { for event in parser.feed(data) { continuation.yield(event) } }
                    continuation.finish()
                } catch { continuation.finish(throwing: error) }
            }
            continuation.onTermination = { _ in reading.cancel() }
        }
    }

    // MARK: Plumbing

    enum JSON: Encodable {
        case text(String), list([String]), flag(Bool), number(Int), none
        func encode(to encoder: any Encoder) throws {
            var container = encoder.singleValueContainer()
            switch self {
            case .text(let value): try container.encode(value)
            case .list(let value): try container.encode(value)
            case .flag(let value): try container.encode(value)
            case .number(let value): try container.encode(value)
            case .none: try container.encodeNil()
            }
        }
    }

    func get<T: Decodable>(_ path: String, _ query: [(String, String)] = []) async throws -> T {
        try API.decoder().decode(T.self, from: try await send("GET", path, query))
    }
    func post<T: Decodable>(_ path: String, json: [String: JSON]? = nil) async throws -> T {
        try API.decoder().decode(T.self, from: try await send("POST", path, body: try json.map { try JSONEncoder().encode($0) }))
    }
    func post<T: Decodable>(_ path: String, encoded value: some Encodable) async throws -> T {
        let encoder = JSONEncoder()
        encoder.keyEncodingStrategy = .convertToSnakeCase
        encoder.dateEncodingStrategy = .iso8601
        return try API.decoder().decode(T.self, from: try await send("POST", path, body: try encoder.encode(value)))
    }
    func post<T: Decodable>(_ path: String, _ query: [(String, String)]) async throws -> T {
        try API.decoder().decode(T.self, from: try await send("POST", path, query))
    }
    func post(_ path: String, json: [String: JSON]) async throws { try await send("POST", path, body: try JSONEncoder().encode(json)) }
    func post(_ path: String, _ query: [(String, String)]) async throws { try await send("POST", path, query) }

    /// A file as it comes.
    func raw(_ path: String, _ query: [(String, String)]) async throws -> Data { try await send("GET", path, query) }

    @discardableResult
    private func send(_ method: String, _ path: String, _ query: [(String, String)] = [], body: Data? = nil, type: String = "application/json") async throws -> Data {
        // On a busy computer a connection can break off. Asking again changes
        // nothing, so a question is asked three times before it counts as failed.
        for pause in method == "GET" ? [250, 1000] : [] {
            do { return try await once(method, path, query, body: body, type: type) } catch let error as FleetError where error.isUnreachable { try await Task.sleep(for: .milliseconds(pause)) }
        }
        return try await once(method, path, query, body: body, type: type)
    }

    private func once(_ method: String, _ path: String, _ query: [(String, String)], body: Data?, type: String) async throws -> Data {
        let response = try await connection.open(method, path, query: query, body: body, type: type)
        guard (200..<300).contains(response.status) else { throw try await Self.failure(response) }
        return try await Self.collect(response)
    }

    private static func collect(_ response: Connection.Response) async throws -> Data {
        var data = Data()
        for try await part in response.body {
            data.append(part)
            if data.count > 64 << 20 { throw FleetError(code: "too-large", message: "The answer is too large.") }
        }
        return data
    }

    private static func failure(_ response: Connection.Response) async throws -> FleetError {
        struct Answer: Decodable { struct Detail: Decodable { var code, message: String; var hint: String?; var step: Int?; var field: String?; var conditions: [API.Approval.Condition]? }; var error: Detail }
        let data = try await collect(response)
        guard let detail = (try? API.decoder().decode(Answer.self, from: data))?.error else {
            return FleetError(status: response.status, code: "internal", message: "The fleet controller answered with status \(response.status).")
        }
        var error = FleetError(status: response.status, code: detail.code, message: detail.message, hint: detail.hint?.isEmpty == false ? detail.hint : nil)
        (error.step, error.field, error.conditions) = (detail.step, detail.field, detail.conditions ?? [])
        return error
    }
}
