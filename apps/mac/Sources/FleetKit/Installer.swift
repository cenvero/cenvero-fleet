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

    /// Installs the current release and returns where it is.
    public func install(stage: @escaping @Sendable (Stage) async -> Void) async throws -> URL {
        struct Line: Decodable {
            struct Result: Decodable { var path: String }
            var stage: String?
            var result: Result?
            var error: String?
        }
        let process = Process(), output = Pipe()
        process.executableURL = program
        process.arguments = ["install"]
        process.standardInput = FileHandle.nullDevice
        process.standardOutput = output
        process.standardError = FileHandle.nullDevice
        try process.run()
        return try await withTaskCancellationHandler {
            for try await text in output.fileHandleForReading.bytes.lines {
                guard let line = try? JSONDecoder().decode(Line.self, from: Data(text.utf8)) else { continue }
                if let name = line.stage, let now = Stage(rawValue: name) { await stage(now) }
                if let error = line.error { throw Controller.Problem.failed(error) }
                if let result = line.result { return URL(filePath: result.path) }
            }
            throw Controller.Problem.failed("The installation ended without a result.")
        } onCancel: { process.terminate() }
    }
}
