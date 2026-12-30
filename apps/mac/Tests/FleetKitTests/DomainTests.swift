// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation
import Testing
@testable import FleetKit

@Suite struct DomainTests {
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

    @Test func theOverviewCountsOnlyWhatRuns() {
        #expect(Wording.both(["stage-01 is offline", "The CPU of web-01 is busy"]) == "stage-01 is offline, and the CPU of web-01 is busy")
        #expect(Wording.lost(1) == "One server does not answer" && Wording.lost(3) == "Three servers do not answer")
        #expect(Wording.both(["a is offline"]) == "a is offline" && Wording.both([]).isEmpty)
        #expect(Wording.fine(10, of: 12) == "Ten of your twelve servers are fine")
        #expect(Wording.fine(1, of: 2) == "One of your two servers is fine")
        #expect(Wording.fine(12, of: 12) == "All twelve servers are fine")
        #expect(Wording.fine(2, of: 2) == "Both servers are fine")
        #expect(Wording.fine(0, of: 1) == "Your server needs you")
        #expect(Wording.fine(0, of: 2) == "Both servers need you")
        #expect(Wording.fine(0, of: 3) == "All three servers need you")
        #expect(Wording.fine(298, of: 300) == "298 of your 300 servers are fine")
        #expect(Wording.fleet(0, troubled: 0) == ("No servers yet", "Add the first one, and it shows up here."))
        #expect(Wording.fleet(1, troubled: 0) == ("All is well", "Your server is running normally."))
        #expect(Wording.fleet(12, troubled: 2) == ("Two servers need you", "The other ten are running normally."))
        #expect(Wording.fleet(4, troubled: 0, resting: 1) == ("One server is not running", "The other three are running normally."))
        #expect(Wording.fleet(4, troubled: 1, resting: 1) == ("One server needs you", "The other two are running normally."))
        #expect(Wording.fleet(2, troubled: 0, resting: 2) == ("Two servers are not running", ""))
    }

    @Test func aNameIsNeverAPath() throws {
        for name in ["", ".", "..", "a/b", "../a", "/a", "a\\b", "a/\u{338}b", "a\nb", "a\0b"] {
            #expect(FileNames.problem(name, windows: false) != nil, "\(name.debugDescription)")
            #expect(throws: FleetError.self) { try FileNames.child(name, in: "/srv", windows: false) }
        }
        for name in ["notes.txt", ".env", "..config", "two words", "Größe.txt", "a:b", "nul.txt", "end."] { #expect(FileNames.problem(name, windows: false) == nil, "\(name)") }
        for name in ["a:b", "nul.txt", "COM1", "lpt².log", "end.", "end ", "what?"] { #expect(FileNames.problem(name, windows: true) != nil, "\(name)") }
        for name in ["notes.txt", ".env", "com.txt", "null", "COM10"] { #expect(FileNames.problem(name, windows: true) == nil, "\(name)") }
        #expect(try FileNames.child("a.txt", in: "/", windows: false) == "/a.txt")
        #expect(try FileNames.child("a.txt", in: "/srv", windows: false) == "/srv/a.txt")
        #expect(try FileNames.child("a.txt", in: "C:\\", windows: true) == "C:\\a.txt")
    }

    @Test func whatCannotBeSeenInANameIsWrittenOut() {
        #expect(FileNames.shown("Größe 1 👨‍👩‍👧.txt") == "Größe 1 👨‍👩‍👧.txt")
        #expect(FileNames.shown("a\u{202e}txt.exe\n") == "a\\u202etxt.exe\\u000a")
    }

    @Test func readingsAreSaidInWords() {
        let calm = Array(repeating: 0.3, count: 60)
        #expect(Course.processor.words(calm) == "Calm all day")
        #expect(Course.processor.words(calm.enumerated().map { (20..<24).contains($0.offset) ? 0.9 : $0.element }) == "One peak today")
        #expect(Course.processor.words(calm.enumerated().map { [10, 30].contains($0.offset) ? 0.9 : $0.element }) == "Two peaks today")
        #expect(Course.processor.words(Array(repeating: 0.05, count: 60)) == "Hardly anything to do today")
        #expect(Course.processor.words(Array(repeating: 0.93, count: 60)) == "Busy all day")
        #expect(Course.memory.words(calm) == "Steady all day")
        #expect(Course.memory.words((0..<60).map { 0.3 + Double($0) * 0.004 }) == "22 points more than yesterday")
        #expect(Course.disk.words([0.5]) == "The course starts with the next readings")
    }

    @Test func foldersAreNamedForPeople() {
        #expect(FolderKind.name("/var/log/postgresql") == "Logs")
        #expect(FolderKind.name("/var/backups") == "Backups")
        #expect(FolderKind.name("/homeassistant") == "homeassistant")
        #expect(FolderKind.name("C:\\Program Files (x86)") == "Program Files (x86)")
        #expect(FolderKind.name("C:\\Users") == "Home folders")
        let parts = FolderKind.parts([("/var/log/a", 40), ("/var/log/b", 20), ("/home", 30), ("/usr", 5)], used: 100)
        #expect(parts.map(\.name) == ["Logs", "Home folders", "The rest"] && parts.map(\.bytes) == [60, 30, 10])
        #expect(FolderKind.parts([], used: 100).isEmpty)
    }

    @Test func whoAskedIsSaidInWords() {
        #expect(Wording.who("token:deploy") == "the token “deploy”")
        #expect(Wording.who("ada (app)") == "ada in the app")
        #expect(Wording.who("PC\\ada") == "ada")
        #expect(Wording.who(nil) == "someone")
    }

    @Test func insightsHaveTheirTimesAsTheUserReadsThem() throws {
        let json = #"{"id":"memory:a","server":"a","kind":"memory","severity":"warning","title":"t","detail":"Seen 14:19.","pattern":"Seen {0}, then {1}.","times":["2026-12-26T14:19:00Z","2026-12-20T08:05:00Z"],"alert_ids":["x"],"actions":[{"id":"ack-alerts","label":"Acknowledge","alert_ids":["x"]},{"id":"open-terminal","label":"Open terminal"}]}"#
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        decoder.dateDecodingStrategy = .iso8601
        let item = try decoder.decode(API.Insights.Item.self, from: Data(json.utf8))
        let at = try #require(item.times)
        let clock = Date.FormatStyle.dateTime.hour().minute()
        #expect(Insight.text(item, now: at[0]) == "Seen \(at[0].formatted(clock)), then \(at[1].formatted(clock.day().month(.wide))).")
        let insight = Insight(item)
        #expect(insight.actions.map(\.id) == ["open-terminal", "later"] && insight.actions[1].alerts == ["x"])
        var plain = item
        plain.pattern = nil
        #expect(Insight.text(plain) == "Seen 14:19.")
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
        #expect(gone.group == Server.withoutGroup && gone.health == .offline && gone.cpu == nil && gone.doing == "No answer")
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

    /// Whoever meets a problem for the first time reads what it means and what helps.
    @Test func problemsExplainThemselves() {
        for kind in [Insight.Kind.diskFull, .offline, .memory, .serviceFailed, .approval] {
            let advice = Advice(kind)
            #expect(advice?.means.isEmpty == false && advice?.helps.isEmpty == false)
        }
        #expect(Advice(.update) == nil)
        #expect(!Glossary.explain("Agent").isEmpty && Glossary.explain("Something else").isEmpty)
    }

    @Test func aLongPathIsShortInAList() {
        func brief(_ detail: String) -> String { ActivityEvent(id: "1", at: .now, kind: .transfer, server: nil, title: "", detail: detail).brief }
        #expect(brief("/srv/shop/a.conf") == "a.conf")
        #expect(brief("/tmp/from.bin -> /srv/a & b/copy 1.bin (3 MB)") == "copy 1.bin (3 MB)")
        #expect(brief("/srv/nothing: open /srv/nothing: no such file") == "nothing: open /srv/nothing: no such file")
        #expect(brief("/srv/shop/") == "shop")
        #expect(brief("/") == "/")
        #expect(brief("echo a\necho /b") == "echo a echo /b")
    }

    /// The ends of the lines stay what they are when a file is changed.
    @Test func aFileKeepsTheEndsOfItsLines() throws {
        func file(_ content: String) throws -> API.TextFile { try API.decoder().decode(API.TextFile.self, from: JSONSerialization.data(withJSONObject: ["content": content, "sha256": "x"])) }
        let windows = try file("a\r\nb\r\n")
        #expect(windows.lines == "a\nb\n")
        #expect(windows.written("a\nnew\nb\n") == "a\r\nnew\r\nb\r\n")
        for other in ["a\nb\n", "a\r\nb\n", "one line", ""] {
            let file = try file(other)
            #expect(file.lines == other && file.written(other) == other)
        }
    }

    @Test func aCopyGetsANameOfItsOwn() {
        #expect(FileNames.free("a.log", among: ["b.log"]) == "a.log")
        #expect(FileNames.free("a.log", among: ["a.log", "a 2.log"]) == "a 3.log")
        #expect(FileNames.free("shop.tar.gz", among: ["shop.tar.gz"]) == "shop 2.tar.gz")
        #expect(FileNames.free("Makefile", among: ["Makefile"]) == "Makefile 2")
        #expect(FileNames.free(".env", among: [".env"]) == ".env 2")
        #expect(FileNames.free("odd.", among: ["odd."]) == "odd. 2")
    }

    @Test func aPathKnowsWhatIsAboveIt() {
        #expect(FileNames.parent("/srv/shop", windows: false) == "/srv")
        #expect(FileNames.parent("/srv/", windows: false) == "/")
        #expect(FileNames.parent("/", windows: false) == nil)
        #expect(FileNames.parent("C:\\Users\\you", windows: true) == "C:\\Users")
        #expect(FileNames.parent("C:\\Users", windows: true) == "C:\\")
        #expect(FileNames.parent("C:\\", windows: true) == nil)
    }

    @Test func aFileSaysWhatItIs() {
        #expect(FileEntry(name: "css", isFolder: true, size: 0).kind == "Folder")
        #expect(FileEntry(name: "nginx.conf", size: 1).kind == "Configuration")
        #expect(FileEntry(name: "x.tar.gz", size: 1).isArchive && !FileEntry(name: "x.zip", isFolder: true, size: 1).isArchive)
    }
}
