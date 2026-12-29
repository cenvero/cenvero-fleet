// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation
import Testing
@testable import FleetKit

struct ServerPlaceTests {
    private let before = Feature.Connection(server: "web-01", address: "192.0.2.10", login: .init(user: "ada", key: "/k"), transfer: .init(folder: "/srv", streams: 4))

    private func sent(_ change: Feature.Connection.Change?) throws -> String {
        let encoder = JSONEncoder()
        encoder.keyEncodingStrategy = .convertToSnakeCase
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        return String(decoding: try encoder.encode(change), as: UTF8.self)
    }

    @Test func onlyWhatChangedIsSent() throws {
        #expect(before.change(from: before) == nil)
        var now = before
        now.address = "192.0.2.11"
        #expect(try sent(now.change(from: before)) == #"{"address":"192.0.2.11","previous":{"address":"192.0.2.10","port":2222},"server":"web-01"}"#)
        now = before
        (now.login.sudo, now.login.key, now.transfer.streams) = (true, "", 0)
        #expect(try sent(now.change(from: before)) == #"{"login":{"key":"","sudo":true},"server":"web-01","transfer":{"streams":0}}"#)
    }

    @Test func pastedSpacesDoNotMatter() {
        var now = before
        (now.address, now.login.user) = (" 192.0.2.10\n", "ada ")
        #expect(now.problem != nil && now.tidy == before)
    }

    @Test func whatCannotBeIsSaidAtOnce() {
        func problem(_ change: (inout Feature.Connection) -> Void) -> String? { var one = before; change(&one); return one.problem }
        #expect(before.problem == nil)
        for wrong: (inout Feature.Connection) -> Void in [{ $0.address = "" }, { $0.address = "a b" }, { $0.port = 0 }, { $0.port = 70000 }, { $0.port = 22 }, { $0.login.user = "-l" }, { $0.login.user = "" }, { $0.login.port = 0 }] { #expect(problem(wrong) != nil) }
        // One that connects to Fleet has no address.
        #expect(problem { $0.mode = "reverse"; $0.address = ""; $0.port = 0 } == nil)
    }

    @Test func theAnswerIsRead() throws {
        let answer = #"{"server":"web-01","mode":"direct","address":"192.0.2.10","port":2222,"key":"","identity":"SHA256:x","managed":true,"default_port":2223,"login":{"user":"root","port":22,"key":"","sudo":false},"transfer":{"folder":"","streams":0}}"#
        let one = try API.decoder().decode(Feature.Connection.self, from: Data(answer.utf8))
        #expect(one.defaultPort == 2223 && one.identity == "SHA256:x" && !one.callsHome && one.login == .init())
    }
}
