// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation
import Network

/// What the daemon answered instead of a result.
public struct FleetError: Error, Equatable, LocalizedError, Sendable {
    public var status: Int
    public var code, message: String
    public var hint: String?
    /// What one is asked to agree to.
    public var conditions: [API.Approval.Condition] = []
    /// Where in a playbook something is wrong: the step, from 0, and its field.
    public var step: Int?
    public var field: String?
    public var errorDescription: String? { message }
    public var recoverySuggestion: String? { hint }

    public init(status: Int = 0, code: String, message: String, hint: String? = nil) {
        self.status = status; self.code = code; self.message = message; self.hint = hint
    }
    /// For those who look for the reason; not shown.
    public var cause: String?
    static func unreachable(_ cause: String) -> FleetError {
        var error = FleetError(code: "unreachable", message: "The fleet controller does not answer.")
        error.cause = cause
        return error
    }
    public var isUnreachable: Bool { code == "unreachable" && status == 0 }
}

/// HTTP over the daemon's private socket, one connection per request.
public struct Connection: Sendable {
    public let socket: String
    /// Longest silence before a connection counts as lost.
    var patience: Duration = .seconds(45)

    public init(socket: String) { self.socket = socket }

    public struct Response: Sendable {
        public var status: Int
        public var headers: [String: String]
        public var body: AsyncThrowingStream<Data, any Error>
    }

    public func open(_ method: String, _ path: String, query: [(String, String)] = [], body: Data? = nil, type: String = "application/json") async throws -> Response {
        // Nothing has been asked yet while there is no connection, so it can be
        // tried again: a busy computer refuses one now and then.
        for pause in [200, 800] {
            do { return try await once(method, path, query, body, type) } catch let error as FleetError where error.cause?.hasPrefix("connect") == true { try await Task.sleep(for: .milliseconds(pause)) }
        }
        return try await once(method, path, query, body, type)
    }

    private func once(_ method: String, _ path: String, _ query: [(String, String)], _ body: Data?, _ type: String) async throws -> Response {
        let wire = Wire(socket: socket)
        return try await withTaskCancellationHandler {
            try await wire.connect()
            var head = "\(method) \(Self.target(path, query)) HTTP/1.1\r\nHost: fleet\r\nConnection: close\r\nUser-Agent: Fleet-Mac\r\n"
            if let body { head += "Content-Type: \(type)\r\nContent-Length: \(body.count)\r\n" } else if method != "GET" { head += "Content-Length: 0\r\n" }
            try await wire.send(Data((head + "\r\n").utf8) + (body ?? Data()))
            var parser = HTTPParser()
            var waiting: [HTTPParser.Event] = []
            while waiting.isEmpty {
                guard let data = try await wire.receive(within: patience) else { throw FleetError.unreachable("closed without an answer") }
                waiting = try parser.feed(data)
            }
            guard case .head(let status, let headers) = waiting.removeFirst() else { throw HTTPParser.Failure.malformed }
            return Response(status: status, headers: headers, body: Self.body(of: wire, parser: parser, waiting: waiting, patience: patience))
        } onCancel: {
            wire.close()
        }
    }

    private static func body(of wire: Wire, parser: HTTPParser, waiting: [HTTPParser.Event], patience: Duration) -> AsyncThrowingStream<Data, any Error> {
        AsyncThrowingStream { continuation in
            let reading = Task {
                var parser = parser, events = waiting
                do {
                    while true {
                        for event in events {
                            switch event {
                            case .body(let data): continuation.yield(data)
                            case .end:
                                wire.close()
                                return continuation.finish()
                            case .head: throw HTTPParser.Failure.malformed
                            }
                        }
                        if let data = try await wire.receive(within: patience) { events = try parser.feed(data) } else { events = try parser.finish() }
                    }
                } catch {
                    wire.close()
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in
                reading.cancel()
                wire.close()
            }
        }
    }

    static func target(_ path: String, _ query: [(String, String)]) -> String {
        guard !query.isEmpty else { return path }
        var free = CharacterSet.alphanumerics
        free.insert(charactersIn: "-._~/")
        func escape(_ s: String) -> String { s.addingPercentEncoding(withAllowedCharacters: free) ?? "" }
        return path + "?" + query.map { escape($0.0) + "=" + escape($0.1) }.joined(separator: "&")
    }
}

/// One connection to the socket.
private final class Wire: Sendable {
    private let connection: NWConnection

    init(socket: String) {
        connection = NWConnection(to: .unix(path: socket), using: .tcp)
    }

    func close() { connection.cancel() }

    func connect() async throws {
        try await withCheckedThrowingContinuation { (done: CheckedContinuation<Void, any Error>) in
            let once = Once()
            connection.stateUpdateHandler = { [connection] state in
                switch state {
                case .ready: once.run { done.resume() }
                // "waiting" would try again for ever; nobody listens there now.
                case .waiting(let error), .failed(let error):
                    once.run { done.resume(throwing: FleetError.unreachable("connect: \(error)")) }
                    connection.cancel()
                case .cancelled: once.run { done.resume(throwing: CancellationError()) }
                default: break
                }
            }
            connection.start(queue: .global(qos: .userInitiated))
        }
    }

    func send(_ data: Data) async throws {
        try await withCheckedThrowingContinuation { (done: CheckedContinuation<Void, any Error>) in
            connection.send(content: data, completion: .contentProcessed { error in
                if let error { done.resume(throwing: FleetError.unreachable("send: \(error)")) } else { done.resume() }
            })
        }
    }

    /// The next bytes, or nil when the other side has closed.
    func receive(within patience: Duration) async throws -> Data? {
        let alarm = Task { [connection] in
            try await Task.sleep(for: patience)
            connection.cancel()
        }
        defer { alarm.cancel() }
        return try await withCheckedThrowingContinuation { done in
            connection.receive(minimumIncompleteLength: 1, maximumLength: 256 << 10) { data, _, complete, error in
                if let data, !data.isEmpty { done.resume(returning: data) }
                else if let error { done.resume(throwing: FleetError.unreachable("receive: \(error)")) }
                else { done.resume(returning: complete ? nil : Data()) }
            }
        }
    }
}

private final class Once: @unchecked Sendable {
    private let lock = NSLock()
    private var ran = false
    func run(_ work: () -> Void) {
        lock.lock()
        let first = !ran
        ran = true
        lock.unlock()
        if first { work() }
    }
}
