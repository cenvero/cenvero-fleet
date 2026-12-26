// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import CoreGraphics
import Foundation
import Testing
@testable import FleetKit

@Suite struct DomainTests {
    @Test func cableStartsAtTheControllerAndEndsAtTheServer() {
        let cable = Cable(start: CGPoint(x: 10, y: 50), bendX: 30, end: CGPoint(x: 100, y: 200))
        #expect(cable.point(at: 0) == cable.start)
        #expect(cable.point(at: 1) == cable.end)
        let mid = cable.point(at: 0.6)
        #expect(mid.x > 30 && mid.x < 100 && mid.y > 50 && mid.y < 200)
    }

    @Test func positionsStayInsideTheHistory() {
        let from = Date(timeIntervalSince1970: 0), to = Date(timeIntervalSince1970: 100)
        let history = History(from: from, to: to, rows: [], events: [])
        #expect(history.position(of: Date(timeIntervalSince1970: 25)) == 0.25)
        #expect(history.position(of: Date(timeIntervalSince1970: -5)) == 0)
        #expect(history.position(of: Date(timeIntervalSince1970: 500)) == 1)
        #expect(History(from: from, to: from, rows: [], events: []).position(of: to) == 0)
    }

    @Test func onlyServersWithoutTroubleCarriedOn() {
        let at = Date(timeIntervalSince1970: 1000)
        func more(_ troubled: [String], of servers: [String]) -> String {
            History(from: at, to: at.addingTimeInterval(60), rows: servers.map { .init(server: $0, load: []) },
                    events: troubled.map { ActivityEvent(id: $0, at: at, kind: .alert, server: $0, title: "", detail: "") }).story.more
        }
        #expect(more(["a"], of: ["a"]) == "")
        #expect(more(["a"], of: ["a", "b", "c"]) == "The other 2 servers carried on.")
        #expect(more(["a", "b"], of: ["a", "b", "c"]) == "Another server had trouble, too. One carried on.")
        #expect(more(["a", "b", "c"], of: ["a", "b", "c"]) == "The others had trouble, too.")
    }

    @Test func sharesAreShownAsWholePercent() {
        #expect(0.416.percent == "42%")
        #expect(1.0.percent == "100%")
    }

    @Test func anEventOnSeveralServersIsOnEachRow() throws {
        let event = try API.decoder().decode(API.Event.self, from: Data(#"{"at":"2026-12-26T10:00:00Z","kind":"exec","server":"","servers":["a","b"],"title":"Ran a command","detail":"uptime","ref":"audit:1"}"#.utf8))
        let events = ActivityEvent.each(event)
        #expect(events.map(\.server) == ["a", "b"] && Set(events.map(\.id)).count == 2)
        let own = try API.decoder().decode(API.Event.self, from: Data(#"{"at":"2026-12-26T10:00:00Z","kind":"config","server":"","title":"x","detail":"","ref":"audit:2"}"#.utf8))
        #expect(ActivityEvent.each(own).map(\.server) == [nil])
    }

    @Test func serversGetGroupsAndPlainWords() throws {
        func server(_ json: String) throws -> Server { Server(try API.decoder().decode(API.ServerRow.self, from: Data(json.utf8))) }
        let alerts = #""alerts":{"critical":0,"warning":0,"info":0}"#
        let web = try server(#"{"name":"w","status":"online","mode":"direct","os":"linux","arch":"arm64","tags":{"env":"prod","role":"web"},"metrics":{"cpu_percent":12.5,"disk_percent":40,"uptime_seconds":180000},\#(alerts)}"#)
        #expect(web.group == "Production" && web.doing == "web" && web.cpu == 0.125 && web.memory == nil && web.uptime == "2 days" && web.health == .ok)
        let gone = try server(#"{"name":"g","status":"offline","mode":"direct","metrics":{"cpu_percent":12.5},\#(alerts)}"#)
        #expect(gone.group == "Servers" && gone.health == .offline && gone.cpu == nil && gone.doing == "No answer")
    }
}

@Suite struct JobTests {
    private func run(_ json: String) throws -> Job.Run { try API.decoder().decode(Job.Run.self, from: Data(json.utf8)) }

    @Test func aRunFollowsItsResults() throws {
        var now = try run(#"{"id":"1","task":"service","title":"Service","params":{"unit":"nginx.service","action":"restart"},"state":"running","started_at":"2026-12-26T10:00:00Z","total":2,"results":[{"server":"a","state":"pending"},{"server":"b","state":"pending"}]}"#)
        #expect(now.words == "Restarting nginx" && now.progress == 0 && !now.isOver)
        now.apply(try API.decoder().decode(Job.Result.self, from: Data(#"{"server":"b","state":"failed","summary":"No answer","value":null}"#.utf8)))
        now.apply(try API.decoder().decode(Job.Result.self, from: Data(#"{"server":"a","state":"done","summary":"Restarted"}"#.utf8)))
        #expect(now.progress == 1 && now.problems == 1 && now.results?.map(\.server) == ["a", "b"])
        now.end(as: try run(#"{"id":"1","task":"service","title":"","state":"done","started_at":"2026-12-26T10:00:00Z","ended_at":"2026-12-26T10:00:03Z","total":2}"#))
        #expect(now.isOver && now.words == "Restarted nginx" && now.results?.count == 2)
    }

    @Test func theCommonAnswerComesFirst() throws {
        let results = try API.decoder().decode([Job.Result].self, from: Data(#"[{"server":"c","state":"done","value":{"text":"1.28"}},{"server":"a","state":"done","value":{"text":"1.30"}},{"server":"x","state":"failed"},{"server":"b","state":"done","value":{"text":"1.30"}}]"#.utf8))
        #expect(Job.answers(results) == [Job.Answer(text: "1.30", servers: ["a", "b"]), Job.Answer(text: "1.28", servers: ["c"])])
    }

    @Test func sizesAreRounded() {
        let texts = [Int64(1), 999, 1500, 12_340_000, 330_430_000_000, 999_960_000].map { $0.size.replacing(",", with: ".") }
        #expect(texts == ["1 byte", "999 bytes", "1.5 KB", "12.3 MB", "330 GB", "1 GB"])
    }

    @Test func aStateFromTheFutureIsNoError() throws {
        let result = try API.decoder().decode(Job.Result.self, from: Data(#"{"server":"a","state":"waiting-for-godot"}"#.utf8))
        #expect(result.state == .running)
    }
}
