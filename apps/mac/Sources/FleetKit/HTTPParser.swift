// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

/// Reads one HTTP/1.1 response from bytes as they arrive.
public struct HTTPParser: Sendable {
    public enum Event: Equatable, Sendable {
        case head(status: Int, headers: [String: String])
        case body(Data)
        case end
    }
    public enum Failure: Error, Equatable { case malformed, tooLarge, endedEarly }

    private enum State: Sendable { case head, fixed(Int), untilClose, chunkSize, chunk(Int), chunkEnd, trailer, done }
    private var state = State.head
    private var buffer = Data()
    private static let maxHead = 64 << 10

    public init() {}

    public mutating func feed(_ data: Data) throws -> [Event] {
        buffer.append(data)
        var events: [Event] = []
        while try step(&events) {}
        return events
    }

    /// The connection is closed. Only a body without a length may end like this.
    public mutating func finish() throws -> [Event] {
        switch state {
        case .done: return []
        case .untilClose:
            state = .done
            return [.end]
        default: throw Failure.endedEarly
        }
    }

    private mutating func step(_ events: inout [Event]) throws -> Bool {
        switch state {
        case .head:
            guard let end = buffer.range(of: Data("\r\n\r\n".utf8)) else {
                if buffer.count > Self.maxHead { throw Failure.tooLarge }
                return false
            }
            let lines = String(decoding: buffer[buffer.startIndex..<end.lowerBound], as: UTF8.self).components(separatedBy: "\r\n")
            buffer.removeSubrange(buffer.startIndex..<end.upperBound)
            let status = lines[0].split(separator: " ", maxSplits: 2)
            guard status.count >= 2, status[0].hasPrefix("HTTP/1."), let code = Int(status[1]) else { throw Failure.malformed }
            var headers: [String: String] = [:]
            for line in lines.dropFirst() {
                guard let colon = line.firstIndex(of: ":") else { throw Failure.malformed }
                headers[line[..<colon].lowercased()] = line[line.index(after: colon)...].trimmingCharacters(in: .whitespaces)
            }
            if (100..<200).contains(code) { return true } // "100 Continue": the real answer follows
            events.append(.head(status: code, headers: headers))
            if headers["transfer-encoding"]?.lowercased() == "chunked" {
                state = .chunkSize
            } else if let length = headers["content-length"] {
                guard let n = Int(length), n >= 0 else { throw Failure.malformed }
                state = .fixed(n)
            } else {
                state = code == 204 || code == 304 ? .fixed(0) : .untilClose
            }
            return true
        case .fixed(let left):
            if left == 0 { return end(&events) }
            guard let part = take(upTo: left) else { return false }
            events.append(.body(part))
            state = .fixed(left - part.count)
            return true
        case .untilClose:
            guard let part = take(upTo: .max) else { return false }
            events.append(.body(part))
            return false
        case .chunkSize:
            guard let line = try takeLine() else { return false }
            guard let size = Int(line.split(separator: ";").first?.trimmingCharacters(in: .whitespaces) ?? "", radix: 16), size >= 0 else { throw Failure.malformed }
            state = size == 0 ? .trailer : .chunk(size)
            return true
        case .chunk(let left):
            guard let part = take(upTo: left) else { return false }
            events.append(.body(part))
            state = left == part.count ? .chunkEnd : .chunk(left - part.count)
            return true
        case .chunkEnd:
            guard let line = try takeLine() else { return false }
            guard line.isEmpty else { throw Failure.malformed }
            state = .chunkSize
            return true
        case .trailer:
            guard let line = try takeLine() else { return false }
            return line.isEmpty ? end(&events) : true
        case .done:
            return false
        }
    }

    private mutating func end(_ events: inout [Event]) -> Bool {
        state = .done
        events.append(.end)
        return false
    }

    private mutating func take(upTo count: Int) -> Data? {
        guard !buffer.isEmpty else { return nil }
        let part = Data(buffer.prefix(count))
        buffer.removeFirst(part.count)
        return part
    }

    private mutating func takeLine() throws -> String? {
        guard let end = buffer.range(of: Data("\r\n".utf8)) else {
            if buffer.count > 4096 { throw Failure.malformed }
            return nil
        }
        let line = String(decoding: buffer[buffer.startIndex..<end.lowerBound], as: UTF8.self)
        buffer.removeSubrange(buffer.startIndex..<end.upperBound)
        return line
    }
}

/// One message of an event stream.
public struct ServerEvent: Equatable, Sendable {
    public var event = "message"
    public var id: String?
    public var data = ""
    public init(event: String = "message", id: String? = nil, data: String = "") { self.event = event; self.id = id; self.data = data }
}

/// Reads text/event-stream from bytes as they arrive.
public struct EventParser: Sendable {
    private var buffer = Data()
    private var current = ServerEvent()
    private var lines: [String] = []
    private var hasFields = false

    public init() {}

    public mutating func feed(_ data: Data) -> [ServerEvent] {
        buffer.append(data)
        var out: [ServerEvent] = []
        while let end = buffer.firstIndex(of: 0x0A) {
            var line = buffer[buffer.startIndex..<end]
            buffer.removeSubrange(buffer.startIndex...end)
            if line.last == 0x0D { line = line.dropLast() }
            read(String(decoding: line, as: UTF8.self), into: &out)
        }
        return out
    }

    private mutating func read(_ line: String, into out: inout [ServerEvent]) {
        if line.isEmpty {
            if !lines.isEmpty || hasFields {
                current.data = lines.joined(separator: "\n")
                out.append(current)
            }
            current = ServerEvent(); lines = []; hasFields = false
            return
        }
        if line.hasPrefix(":") { return } // a sign of life
        let colon = line.firstIndex(of: ":")
        let field = colon.map { line[..<$0] } ?? line[...]
        var value = colon.map { line[line.index(after: $0)...] } ?? ""
        if value.hasPrefix(" ") { value.removeFirst() }
        switch field {
        case "event": current.event = String(value); hasFields = true
        case "id": current.id = String(value)
        case "data": lines.append(String(value))
        default: break
        }
    }
}
