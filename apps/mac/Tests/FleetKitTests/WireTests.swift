// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation
import Testing
@testable import FleetKit

@Suite struct WireTests {
    /// Feeds the bytes in pieces of every size and expects the same answer.
    private func read(_ text: String, closes: Bool = false) throws -> [(status: Int, body: String, ended: Bool)] {
        let bytes = Data(text.utf8)
        return try [1, 2, 3, 7, bytes.count].map { size in
            var parser = HTTPParser(), events: [HTTPParser.Event] = []
            for start in stride(from: 0, to: bytes.count, by: size) { events += try parser.feed(bytes[start..<min(start + size, bytes.count)]) }
            if closes { events += try parser.finish() }
            var status = 0, body = Data(), ended = false
            for event in events {
                switch event {
                case .head(let code, _): status = code
                case .body(let data): body += data
                case .end: ended = true
                }
            }
            return (status, String(decoding: body, as: UTF8.self), ended)
        }
    }

    @Test func readsABodyWithALength() throws {
        for answer in try read("HTTP/1.1 200 OK\r\nContent-Length: 5\r\nX: y\r\n\r\nhello") {
            #expect(answer == (200, "hello", true))
        }
    }

    @Test func readsAChunkedBody() throws {
        for answer in try read("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n7;x=1\r\n, world\r\n0\r\nT: 1\r\n\r\n") {
            #expect(answer == (200, "hello, world", true))
        }
    }

    @Test func readsUntilTheOtherSideCloses() throws {
        for answer in try read("HTTP/1.1 502 Bad Gateway\r\n\r\nno", closes: true) { #expect(answer == (502, "no", true)) }
    }

    @Test func aCutOffBodyIsAnError() throws {
        var parser = HTTPParser()
        _ = try parser.feed(Data("HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhel".utf8))
        #expect(throws: HTTPParser.Failure.endedEarly) { _ = try parser.finish() }
    }

    @Test(arguments: ["nonsense\r\n\r\n", "HTTP/1.1 200 OK\r\nContent-Length: -1\r\n\r\n", "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nzz\r\n"])
    func nonsenseIsRefused(_ text: String) {
        #expect(throws: HTTPParser.Failure.malformed) { var parser = HTTPParser(); _ = try parser.feed(Data(text.utf8)) }
    }

    @Test func readsEvents() {
        let bytes = Data(": ping\n\nevent: ready\ndata: {\"rev\":1}\n\nid: 7\nevent: data\ndata: a\ndata: b\r\n\r\ndata: x\n\n".utf8)
        for size in [1, 4, bytes.count] {
            var parser = EventParser(), events: [ServerEvent] = []
            for start in stride(from: 0, to: bytes.count, by: size) { events += parser.feed(bytes[start..<min(start + size, bytes.count)]) }
            #expect(events == [.init(event: "ready", data: "{\"rev\":1}"), .init(event: "data", id: "7", data: "a\nb"), .init(data: "x")])
        }
    }

    @Test func queriesAreEscaped() {
        #expect(Connection.target("/api/list", [("path", "/srv/a b&c=d+ü"), ("server", "")]) == "/api/list?path=/srv/a%20b%26c%3Dd%2B%C3%BC&server=")
        #expect(Connection.target("/x", []) == "/x")
    }

    @Test func readsTimesWithAnyFractionAndOffset() throws {
        let base = try #require(API.date("2026-12-26T10:00:00Z"))
        #expect(API.date("2026-12-26T12:00:00+02:00") == base)
        #expect(abs(try #require(API.date("2026-12-26T10:00:00.123456789Z")).timeIntervalSince(base) - 0.123456789) < 1e-6)
        #expect(API.date("yesterday") == nil)
    }

    @Test func tagsKeepTheirNames() throws {
        let row = try API.decoder().decode(API.ServerRow.self, from: Data(#"{"name":"a","status":"online","mode":"direct","agent_version":"v3","tags":{"my_tag":"x"},"alerts":{"critical":0,"warning":0,"info":0}}"#.utf8))
        #expect(row.tags == ["my_tag": "x"] && row.agentVersion == "v3")
    }

    @Test func aProgramOthersCanWriteIsNotStarted() throws {
        let folder = URL.temporaryDirectory.appending(path: UUID().uuidString)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let program = folder.appending(path: "fleet")
        try Data("#!/bin/sh\n".utf8).write(to: program)
        #expect(try Controller.find(in: [program]) == nil) // not executable
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: program.path)
        #expect(try Controller.find(in: [program])?.program == program)
        try FileManager.default.setAttributes([.posixPermissions: 0o757], ofItemAtPath: program.path)
        #expect(throws: Controller.Problem.untrusted(program.path)) { _ = try Controller.find(in: [program]) }

        // A good one further on is taken, unless this very one was asked for.
        let good = folder.appending(path: "good")
        try Data("#!/bin/sh\n".utf8).write(to: good)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: good.path)
        #expect(try Controller.find(in: [program, good])?.program == good)
        #expect(throws: Controller.Problem.untrusted(program.path)) { _ = try Controller.find(chosen: program, in: [good]) }

        // Who can write to the folder can replace the program, also through a link.
        let open = folder.appending(path: "open"), link = open.appending(path: "fleet")
        try FileManager.default.createDirectory(at: open, withIntermediateDirectories: true)
        try FileManager.default.createSymbolicLink(at: link, withDestinationURL: good)
        #expect(try Controller.find(in: [link])?.program == link)
        try FileManager.default.setAttributes([.posixPermissions: 0o777], ofItemAtPath: open.path)
        #expect(throws: Controller.Problem.untrusted(link.path)) { _ = try Controller.find(in: [link]) }
    }

    /// The group of new files is often one that every user of the Mac is in.
    @Test func aProgramItsGroupCanWriteIsNotStarted() throws {
        let folder = URL.temporaryDirectory.appending(path: UUID().uuidString)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let program = folder.appending(path: "fleet")
        try Data("#!/bin/sh\n".utf8).write(to: program)
        try FileManager.default.setAttributes([.posixPermissions: 0o775, .groupOwnerAccountID: 20], ofItemAtPath: program.path)
        #expect(throws: Controller.Problem.untrusted(program.path)) { _ = try Controller.find(in: [program]) }
    }

    /// A stand-in for the helper in the bundle.
    @Test func followsTheHelperThroughItsStages() async throws {
        let folder = URL.temporaryDirectory.appending(path: UUID().uuidString)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let file = folder.appending(path: "fleet-setup")
        let script = #"""
        #!/bin/sh
        case "$1" in
          install) [ "$2 $3 $4" = "--terminal --for 1.0.0" ] || exit 1; echo '{"stage":"download"}'; echo '{"stage":"verify"}'; echo '{"result":{"path":"/x/fleet","terminal_error":"no"}}';;
          app-check) [ "$2 $3 $4" = "--current 1.0.0 --state" ] && echo '{"app":{"version":"v1.1.0","available":true}}';;
          *) echo '{"stage":"download"}'; echo '{"error":"signature is wrong"}'; exit 1;;
        esac
        """#
        try Data(script.utf8).write(to: file)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: file.path)
        let helper = Installer(program: file), seen = Stages()
        #expect(try await helper.install(for: "1.0.0") { await seen.add($0) } == .init(path: "/x/fleet", terminal: nil, terminalError: "no"))
        #expect(await seen.all == [.download, .verify])
        #expect(try await helper.checkApp(current: "1.0.0", state: folder.appending(path: "state")) == .init(version: "v1.1.0", available: true))
        await #expect(throws: Controller.Problem.failed("signature is wrong")) {
            _ = try await helper.updateApp(current: "1.0.0", state: folder, bundle: folder) { _ in }
        }
    }
    private actor Stages { var all: [Installer.Stage] = []; func add(_ stage: Installer.Stage) { all.append(stage) } }

    /// A stand-in for the program: it answers like `fleet app connect --json`.
    @Test func asksTheProgramWhereTheDaemonIs() async throws {
        let folder = URL.temporaryDirectory.appending(path: UUID().uuidString)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        func program(_ name: String, _ script: String) throws -> Controller {
            let file = folder.appending(path: name)
            try Data("#!/bin/sh\n\(script)\n".utf8).write(to: file)
            try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: file.path)
            return Controller(program: file)
        }
        let state = try await program("good", #"[ "$*" = "app connect --json" ] && echo '{"status":"ready","socket":"/tmp/x.sock","api":1}'"#).connect()
        #expect(state.status == "ready" && state.socket == "/tmp/x.sock" && state.api == 1)
        let old = try program("old", #"echo 'Error: unknown command "app" for "fleet"' >&2; exit 1"#)
        await #expect(throws: Controller.Problem.tooOld(old.program.path)) { _ = try await old.connect() }
    }
}
