// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation
import Testing
@testable import FleetKit

@Suite struct AnsibleTests {
    /// A run built from its events is the same as one that was read whole.
    @Test func aRunGrowsWithItsEvents() throws {
        let head = #"{"id":"r","state":"running","playbook":"/p/site.yml","name":"site.yml","servers":["a","b"],"check":false,"created_at":"2026-12-26T10:15:00Z","recap":[]}"#
        var run = try API.decoder().decode(Ansible.Run.self, from: Data(head.utf8))
        for text in [
            #"{"seq":1,"play":{"id":1,"name":"Web"}}"#,
            #"{"seq":2,"task":{"id":2,"play":1,"name":"Config"}}"#,
            #"{"seq":2,"task":{"id":2,"play":1,"name":"Config"}}"#,
            #"{"seq":3,"result":{"task":2,"server":"a","status":"changed","duration_ms":5}}"#,
            #"{"seq":4,"result":{"task":2,"server":"b","status":"failed","message":"no"}}"#,
            #"{"seq":5,"output":{"stream":"stderr","text":"warning"}}"#,
            #"{"seq":6,"run":{"id":"r","state":"failed","playbook":"/p/site.yml","name":"site.yml","servers":["a","b"],"check":false,"created_at":"2026-12-26T10:15:00Z","recap":[{"server":"b","status":"failed","ok":0,"changed":0,"failed":1,"skipped":0,"unreachable":0}]}}"#,
        ] { run.apply(try API.decoder().decode(Ansible.Event.self, from: Data(text.utf8))) }
        #expect(run.isOver && run.lastSeq == 6 && run.recap.count == 1 && run.output?.count == 1)
        #expect(run.tasks.count == 1)
        #expect(run.tasks[0].results?.map(\.status) == ["changed", "failed"])
    }

    @Test func aRequestUsesTheNamesOfTheDaemon() throws {
        var request = Ansible.Request(playbook: "/p/site.yml", servers: ["a"])
        request.becomePassword = "x"
        let encoder = JSONEncoder()
        encoder.keyEncodingStrategy = .convertToSnakeCase
        let sent = try #require(try JSONSerialization.jsonObject(with: encoder.encode(request)) as? [String: Any])
        #expect(sent["become_password"] as? String == "x" && sent["require_approval"] as? Bool == false && sent["tags"] == nil)
    }

    /// Whoever approves a run sees its text as it is, with what would hide something written out.
    @Test func showsWhatWasRequested() throws {
        let run = try API.decoder().decode(Ansible.Run.self, from: Data(#"""
        {"id":"r","state":"waiting","playbook":"/a/x.yml","name":"x.yml","servers":["web-01"],"check":false,"created_at":"2026-12-30T10:00:00Z","recap":[],
         "requested":{"folder":"/c","playbook":"a:\tb\r\n- c\u202ed\u0007\n","unusual_characters":true,"files":[{"path":"project/l","bytes":0,"link":"roles"}],"more":3,"changed":true}}
        """#.utf8))
        let requested = try #require(run.requested)
        #expect(requested.shownPlaybook == "a:\tb\n- c\\u202ed\\u0007")
        #expect(requested.changed && requested.more == 3 && requested.files?.first?.link == "roles")
    }

}
