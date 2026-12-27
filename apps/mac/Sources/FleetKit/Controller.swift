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

    /// The first program that can be trusted, or nil when there is none at all.
    /// One that others could have changed is passed over: a good one may come
    /// after it. chosen comes before all others; FLEET_PROGRAM can name it.
    public static func find(chosen: URL? = ProcessInfo.processInfo.environment["FLEET_PROGRAM"].map { URL(filePath: $0) }, in places: [URL] = places()) throws -> Controller? {
        var doubtful: URL?
        for place in (chosen.map { [$0] } ?? []) + places where FileManager.default.isExecutableFile(atPath: place.path) {
            if trusted(place) { return Controller(program: place) }
            if place == chosen { throw Problem.untrusted(place.path) }
            doubtful = doubtful ?? place
        }
        if let doubtful { throw Problem.untrusted(doubtful.path) }
        return nil
    }

    /// How to update a program that a package manager put here; it would not
    /// let the program replace itself.
    public static func updateCommand(for program: String) -> String? {
        URL(filePath: program).resolvingSymlinksInPath().path.contains("/Cellar/") ? "brew update && brew upgrade cenvero-fleet" : nil
    }

    /// Whether only the user, root and the administrators of this Mac can have
    /// put the program there: the file, and every folder on the way to it. A
    /// link counts with the place it is in and with the file it leads to.
    static func trusted(_ place: URL) -> Bool {
        let real = place.resolvingSymlinksInPath()
        guard let file = Self.status(real.path), file.st_mode & S_IFMT == S_IFREG, ours(file) else { return false }
        return Set([place.deletingLastPathComponent().resolvingSymlinksInPath().path, real.deletingLastPathComponent().path]).allSatisfy(safe(folder:))
    }

    private static func safe(folder: String) -> Bool {
        var path = URL(filePath: folder)
        while true {
            guard let info = status(path.path), info.st_mode & S_IFMT == S_IFDIR else { return false }
            // In a folder like /tmp everybody may add something, but not replace what is not theirs.
            guard ours(info) || info.st_uid == 0 && info.st_mode & S_ISVTX != 0 else { return false }
            if path.path == "/" { return true }
            path = path.deletingLastPathComponent()
        }
    }

    /// Administrators (group 80) and root's group can become root anyway;
    /// package managers let them write.
    private static func ours(_ info: stat) -> Bool {
        (info.st_uid == getuid() || info.st_uid == 0) && info.st_mode & S_IWOTH == 0 && (info.st_mode & S_IWGRP == 0 || [0, 80].contains(info.st_gid))
    }

    private static func status(_ path: String) -> stat? {
        var info = stat()
        return stat(path, &info) == 0 ? info : nil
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
