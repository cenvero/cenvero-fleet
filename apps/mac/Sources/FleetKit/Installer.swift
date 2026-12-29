// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

/// The small program inside the app that installs fleet. It checks the download
/// with fleet's own update code, both signatures included.
public struct Installer: Sendable {
    public enum Stage: String, Sendable { case download, verify, install }

    public let program: URL
    public init(program: URL) { self.program = program }

    /// The one in the app's bundle.
    public static var bundled: Installer? {
        let program = Bundle.main.bundleURL.appending(path: "Contents/Helpers/fleet-setup")
        return FileManager.default.isExecutableFile(atPath: program.path) ? Installer(program: program) : nil
    }

    public struct AppRelease: Decodable, Sendable, Equatable { public var version: String; public var available: Bool }

    /// Where fleet is now, and what was changed so that new terminals find it.
    public struct Installed: Decodable, Sendable, Equatable {
        public var path: String
        public var terminal, terminalError: String?
        enum CodingKeys: String, CodingKey { case path, terminal, terminalError = "terminal_error" }
    }

    private struct Line: Decodable {
        var stage: String?
        var result: Installed?
        var app: AppRelease?
        var error: String?
    }

    /// Installs the release that fits this version of the app, and has new terminals find it.
    public func install(for app: String, stage: @escaping @Sendable (Stage) async -> Void) async throws -> Installed {
        guard let result = try await run(["install", "--terminal", "--for", app], stage).result else { throw Controller.Problem.failed("The installation ended without a result.") }
        return result
    }

    /// The same by hand. It finds out by itself which system and processor there is.
    public static let command = "curl -fsSL https://fleet.cenvero.org/install | sh"

    /// The place `install` takes: one that every user has only where this one may write there.
    public static func place(shared: Bool = FileManager.default.isWritableFile(atPath: "/usr/local/bin")) -> String {
        shared ? "/usr/local/bin/fleet" : "~/.local/bin/fleet"
    }

    /// Which of the two versions for the Mac is fetched.
    public static var processor: String {
        #if arch(arm64)
        "Apple processor"
        #else
        "Intel processor"
        #endif
    }

    /// Whether there is a newer version of this app. state is a private folder
    /// that remembers the newest list of releases seen.
    public func checkApp(current: String, state: URL) async throws -> AppRelease {
        try await app(["app-check"], current, state) { _ in }
    }

    /// Puts the newest version of this app in the place of the one at bundle. The
    /// running one goes on until it is started again.
    public func updateApp(current: String, state: URL, bundle: URL, stage: @escaping @Sendable (Stage) async -> Void) async throws -> AppRelease {
        try await app(["app-update", "--app", bundle.path(percentEncoded: false).replacing(/\/$/, with: "")], current, state, stage)
    }

    private func app(_ command: [String], _ current: String, _ state: URL, _ stage: @escaping @Sendable (Stage) async -> Void) async throws -> AppRelease {
        try FileManager.default.createDirectory(at: state, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        guard let release = try await run(command + ["--current", current, "--state", state.path(percentEncoded: false)], stage).app else { throw Controller.Problem.failed("The check ended without a result.") }
        return release
    }

    /// Runs the helper and returns its last line.
    private func run(_ arguments: [String], _ stage: @escaping @Sendable (Stage) async -> Void) async throws -> Line {
        let process = Process(), output = Pipe()
        process.executableURL = program
        process.arguments = arguments
        process.standardInput = FileHandle.nullDevice
        process.standardOutput = output
        process.standardError = FileHandle.nullDevice
        try process.run()
        return try await withTaskCancellationHandler {
            var last = Line()
            for try await text in output.fileHandleForReading.bytes.lines {
                guard let line = try? JSONDecoder().decode(Line.self, from: Data(text.utf8)) else { continue }
                if let name = line.stage, let now = Stage(rawValue: name) { await stage(now) }
                if let error = line.error { throw Controller.Problem.failed(error) }
                last = line
            }
            return last
        } onCancel: { process.terminate() }
    }
}
