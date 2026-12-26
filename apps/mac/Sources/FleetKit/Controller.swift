// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

/// The fleet program on this Mac: finding it, and having it start the daemon.
public struct Controller: Sendable {
    public struct State: Decodable, Sendable, Equatable {
        public var status: String
        public var socket: String?
        public var api: Int?
        public var version: String?
        public var daemonVersion: String?
        public var restartPending: Bool?
        public var message: String?
    }

    public enum Problem: Error, Equatable, Sendable {
        /// There is a program, but another user could have changed it.
        case untrusted(String)
        /// It is from before the app: `fleet app` does not exist.
        case tooOld(String)
        case failed(String)
    }

    public let program: URL

    /// Where installers, Homebrew and people put it, best first.
    public static func places(home: URL = .homeDirectory) -> [URL] {
        ["/opt/homebrew/bin/fleet", "/usr/local/bin/fleet"].map { URL(filePath: $0) }
            + [home.appending(path: ".local/bin/fleet"), home.appending(path: "bin/fleet"), URL(filePath: "/usr/bin/fleet")]
    }

    /// The first usable program, or nil when there is none.
    /// chosen comes before all others; FLEET_PROGRAM can name it.
    public static func find(chosen: URL? = ProcessInfo.processInfo.environment["FLEET_PROGRAM"].map { URL(filePath: $0) }, in places: [URL] = places()) throws -> Controller? {
        for place in (chosen.map { [$0] } ?? []) + places where FileManager.default.isExecutableFile(atPath: place.path) {
            guard trusted(place) else { throw Problem.untrusted(place.path) }
            return Controller(program: place)
        }
        return nil
    }

    /// Whether only the user or root can have written the program.
    static func trusted(_ place: URL) -> Bool {
        let real = place.resolvingSymlinksInPath().path
        var info = stat()
        guard stat(real, &info) == 0, info.st_mode & S_IFMT == S_IFREG else { return false }
        return (info.st_uid == getuid() || info.st_uid == 0) && info.st_mode & 0o002 == 0
    }

    /// Makes sure the daemon runs, and says where to reach it.
    public func connect() async throws -> State { try await ask(["app", "connect", "--json"]) }
    /// First-time setup with sensible defaults.
    public func setUp() async throws -> State { try await ask(["app", "setup", "--json"]) }

    /// Has the program update itself.
    public func update() async throws {
        let (_, errors, status) = try await Self.run(program, ["update", "apply"])
        guard status == 0 else {
            let text = String(decoding: errors, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
            throw Problem.failed(text.isEmpty ? "The update ended with status \(status)." : text)
        }
    }

    private func ask(_ arguments: [String]) async throws -> State {
        let (output, errors, status) = try await Self.run(program, arguments)
        if let state = try? API.decoder().decode(State.self, from: output) { return state }
        let text = String(decoding: errors, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
        if text.contains("unknown command") { throw Problem.tooOld(program.path) }
        throw Problem.failed(text.isEmpty ? "fleet ended with status \(status)" : text)
    }

    private static func run(_ program: URL, _ arguments: [String]) async throws -> (Data, Data, Int32) {
        let process = Process(), output = Pipe(), errors = Pipe()
        process.executableURL = program
        process.arguments = arguments
        process.standardInput = FileHandle.nullDevice
        process.standardOutput = output
        process.standardError = errors
        // An app started from the Dock has almost no PATH; fleet looks for ssh and tar.
        var environment = ProcessInfo.processInfo.environment
        environment["PATH"] = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
        environment["FLEET_TOKEN"] = nil
        process.environment = environment
        let (ended, end) = AsyncStream<Int32>.makeStream()
        process.terminationHandler = {
            end.yield($0.terminationStatus)
            end.finish()
        }
        try process.run()
        async let out = everything(output.fileHandleForReading), err = everything(errors.fileHandleForReading)
        let (text, complaints) = await (out, err)
        var status: Int32 = -1
        for await value in ended { status = value }
        return (text, complaints, status)
    }

    private static func everything(_ file: FileHandle) async -> Data {
        await Task.detached { (try? file.readToEnd()) ?? Data() }.value
    }
}
