// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation
import Testing
@testable import FleetKit

@Suite struct PlaybookTests {
    private func read<T: Decodable>(_ json: String) throws -> T { try API.decoder().decode(T.self, from: Data(json.utf8)) }

    @Test func aPlaybookIsReadAndWrittenAsTheControllerHasIt() throws {
        let book: Playbook.Book = try read(#"""
        {"path":"/f/a.yaml","digest":"d","title":"A","on_fail":"rollback","rollout":{"first":1,"at_once":"25%","stop_after":0,"pause":""},
         "steps":[{"name":"S","kind":"package","summary":"Installs nginx","undo":true,"fields":{"name":["nginx"],"state":"latest"},"options":{"if_changed":["B"],"retry":{"times":3,"wait":"5s"},"ignore_failure":true}}]}
        """#)
        let step = try #require(book.steps.first)
        #expect(step.fields["name"] == .list(["nginx"]) && step.options["if_changed"] == .list(["B"]) && step.options["retry"] == .retry(times: 3, wait: "5s") && step.options["ignore_failure"] == .flag(true))
        #expect(book.rollout?.words == "One server first, then 25% at once")

        let encoder = JSONEncoder()
        encoder.keyEncodingStrategy = .convertToSnakeCase
        var changed = book
        changed.steps[0].fields["state"] = .text("")
        let written = try #require(JSONSerialization.jsonObject(with: encoder.encode(changed)) as? [String: Any])
        let saved = try #require((written["steps"] as? [[String: Any]])?.first)
        #expect(written["on_fail"] as? String == "rollback" && (written["rollout"] as? [String: Any])?["at_once"] as? String == "25%")
        #expect((saved["fields"] as? [String: Any])?.keys.sorted() == ["name"]) // what is empty is not written
        #expect(((saved["options"] as? [String: Any])?["retry"] as? [String: Any])?["times"] as? Int == 3)
        #expect(saved["summary"] == nil && saved["id"] == nil)
    }

    @Test func aRolloutIsSaidInWords() throws {
        func words(_ json: String) throws -> String { let rollout: Playbook.Rollout = try read(json); return rollout.words }
        #expect(try words(#"{"first":0,"at_once":""}"#) == "One after the other")
        #expect(try words(#"{"first":1,"at_once":"100%"}"#) == "One server first, then all at once")
        #expect(try words(#"{"first":2,"at_once":"1"}"#) == "Two servers first, then the others")
        #expect(try words(#"{"at_once":5}"#) == "5 at once")
    }

    @Test func aRunThatAsksIsNotOver() throws {
        let run: Ansible.Run = try read(#"{"id":"1","state":"asking","playbook":"/f/a.yaml","name":"a.yaml","title":"A","servers":["a"],"check":false,"created_at":"2026-12-26T10:00:00Z","recap":[],"question":{"text":"Fine?","servers":["a"]}}"#)
        #expect(!run.isOver && run.question?.text == "Fine?" && run.title == "A")
    }
}
