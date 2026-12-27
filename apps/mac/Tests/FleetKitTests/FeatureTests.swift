// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation
import Testing
@testable import FleetKit

/// The examples of the contract with the daemon have to be readable here.
@Suite struct FeatureTests {
    private func read<T: Decodable>(_ json: String, as type: T.Type = T.self) throws -> T { try API.decoder().decode(T.self, from: Data(json.utf8)) }

    @Test func glanceWithParts() throws {
        let glance = try read(#"{"tunnels":{"open":3,"first":{"name":"PostgreSQL","server":"db-01","port":5432,"local_port":15432}},"schedules":{"total":6,"servers":4,"as_of":"2026-12-26T10:00:00Z","next":{"name":"backup","server":"db-01","at":"2026-12-27T02:00:00+05:30"}},"files":{"moving":1,"syncs":2},"keys":{"algorithm":"ml-dsa-87","post_quantum":true},"backup":{"last":"2026-12-26T02:10:00.123456789Z","bytes":48000000},"tags":{"env":{"prod":7}},"later":{"unknown":true}}"#, as: Feature.Glance.self)
        #expect(glance.tunnels?.first?.localPort == 15432 && glance.schedules?.next?.server == "db-01" && glance.keys?.postQuantum == true && glance.backup?.bytes == 48_000_000)
        #expect(glance.secrets == nil && glance.drift == nil)
        #expect(try read("{}", as: Feature.Glance.self).tunnels == nil)
    }

    @Test func whatHappensNow() throws {
        struct Answer: Decodable { var items: [Feature.Now] }
        let items = try read(#"{"items":[{"id":"a","kind":"guard","title":"New firewall rules","server":"web-02","state":"waiting","until":"2026-12-26T10:04:32Z"},{"id":"7","kind":"job","title":"Import","servers":["a","b"],"state":"running","started":"2026-12-26T10:00:00Z"}]}"#, as: Answer.self).items
        #expect(items.count == 2 && items[0].until != nil && items[0].progress == nil && items[1].servers?.count == 2)
    }

    @Test func workingThings() throws {
        let tunnel = try read(#"{"id":"t1","name":"PostgreSQL","server":"db-01","host":"127.0.0.1","port":5432,"local_port":15432,"state":"open","since":"2026-12-26T10:00:00Z","keep":true,"connections":2,"sent":120400,"received":8812000}"#, as: Feature.Tunnel.self)
        #expect(tunnel.isOpen && tunnel.localPort == 15432)
        let schedules = try read(#"{"schedules":[{"server":"db-01","name":"backup","schedule":"0 2 * * *","command":"/usr/local/bin/backup","words":"Every day at 02:00","next":["2026-12-27T02:00:00+05:30"],"zone":"Asia/Kolkata","managed":true}],"servers":[{"server":"db-01","as_of":"2026-12-26T10:00:00Z"},{"server":"backup-01","error":"No answer"}],"refreshing":false}"#, as: Feature.Schedules.self)
        #expect(schedules.schedules.first?.id == "db-01/backup" && schedules.servers?.last?.error == "No answer")
        let job = try read(#"{"id":7,"name":"","server":"queue-01","command":"sleep 5","status":"running","exit_code":0,"started":"2026-12-26T10:00:00Z"}"#, as: Feature.BackgroundJob.self)
        #expect(!job.isOver && job.title == "sleep 5")
        #expect(try read(#"{"id":"web-02-1","server":"web-02","state":"waiting"}"#, as: Feature.Guard.self).isWaiting)
    }

    /// What an access is said to do has to be what Fleet lets it do.
    @Test func rightsAreSaidAsTheyAre() {
        // On its list, but whoever may not change anything cannot run a command.
        let useless = Rights(allow: ["exec", "logs"], deny: [], onlyReads: true, changes: false, scoped: true)
        #expect(useless.may == ["Read logs"] && useless.mayNot == ["Run commands", "Change anything"])
        let pipeline = Rights(allow: ["exec", "job", "service"], deny: ["tunnel"], onlyReads: true, changes: true, scoped: true)
        #expect(pipeline.may == ["Run commands", "Start, stop and restart services"] && pipeline.mayNot == ["Open tunnels"])
        #expect(Rights(allow: [], deny: [], onlyReads: true, changes: false, scoped: true).short == "Read only")
        #expect(Rights(allow: [], deny: [], onlyReads: false, changes: false, scoped: false).short == "Everything")
        #expect(Rights(allow: ["exec"], deny: ["exec"], onlyReads: false, changes: true, scoped: true).short == "Nothing")
        // Each tick is said back with the same words.
        for right in Right.allCases {
            let back = Rights(allow: right.commands, deny: [], onlyReads: true, changes: right.changes, scoped: true)
            #expect(back.may.contains(right.title), "\(right): \(back.may)")
            if !right.changes { #expect(back.may == [right.title]) }
        }
        #expect(Right.commands.isFullControl && Right.playbooks.isFullControl && !Right.logs.changes)
    }

    @Test func theLogComesInPages() throws {
        let page = try read(#"{"entries":[{"id":"80412-f01409ac","at":"2026-12-26T09:00:00Z","who":"ada (app)","action":"Restarted nginx","code":"service.restart","kind":"service","server":"web-01","target":"web-01/nginx","detail":"x"}],"more":true,"next":"80412"}"#, as: Feature.LogPage.self)
        #expect(page.entries.first?.kind == "service" && page.next == "80412" && page.more == true)
        #expect(try read(#"{"supported":true,"intact":false,"entries":9,"unchecked":2,"problems":["Entry 4 is missing"],"checked_at":"2026-12-26T09:00:00Z"}"#, as: Feature.LogProof.self).problems == ["Entry 4 is missing"])
        let plan = try read(#"{"algorithm":"ed25519","post_quantum":false,"direct":["a"],"reverse":[],"own":[],"offline":["b"],"on_old_key":[],"interrupted":false,"moving":false,"can_move":true,"blockers":[]}"#, as: Feature.KeyPlan.self)
        #expect(plan.canMove == true && plan.offline == ["b"])
    }

    @Test func whatHasChangedInAFile() throws {
        let lines = DiffLine.read("--- before\n+++ now\n@@ -8,3 +8,4 @@ server\n same\n-old\n+new\n+\n--- a remark\n\\ No newline at end of file\n")
        #expect(lines.map(\.kind) == [.place, .same, .removed, .added, .added, .removed])
        #expect(lines.map(\.text) == ["Line 8", "same", "old", "new", "", "-- a remark"])
        #expect(DiffLine.read("").isEmpty)
        let file = try read(#"{"path":"/etc/a","state":"missing","why":"The agent may not read it"}"#, as: Feature.Drift.File.self)
        #expect(!file.isAsItWas && file.why != nil)
    }

    @Test func foldersAndMachines() throws {
        let diff = try read(#"{"only_a":[{"path":"new","folder":true,"files":12,"bytes":48000}],"only_b":[],"different":[{"path":"index.html","bytes_a":2048,"bytes_b":2050,"folder_a":true}],"same":[],"unsure":[],"counts":{"only_a":1,"only_b":0,"different":1,"same":0,"unsure":0},"more":false,"skipped":0}"#, as: Feature.FolderDiff.self)
        #expect(diff.onlyA.first?.files == 12 && diff.different.first?.bytesB == 2050 && diff.different.first?.folderA == true)
        let machine = try read(#"{"server":"web-01","os":"Debian GNU/Linux","os_version":"13","cpu_count":4,"memory_bytes":16777216000,"public_ips":["198.51.100.7"],"private_ips":["10.0.0.5"]}"#, as: Feature.Machine.self)
        #expect(machine.system == "Debian GNU/Linux 13" && machine.addresses == ["198.51.100.7", "10.0.0.5"] && machine.diskBytes == nil)
        let sync = try read(#"{"id":"k3","server":"web-01","local":"/a","remote":"/b","from":"local","no_delete":false,"keep":true,"state":"held","held":300,"held_why":"That is a lot"}"#, as: Feature.Sync.self)
        #expect(sync.held == 300 && sync.heldWhy == "That is a lot" && sync.noDelete == false)
    }

    @Test func settingsOfEveryKind() throws {
        let settings = try read(#"[{"key":"a","section":"S","title":"A","help":"h","kind":"switch","value":true,"default":false},{"key":"b","section":"S","title":"B","help":"h","kind":"number","value":3,"default":3,"min":0,"max":100},{"key":"c","section":"S","title":"C","help":"h","kind":"choice","value":"1m","default":"1m","choices":[{"value":"1m","title":"Every minute"}],"restart":true}]"#, as: [Feature.Setting].self)
        #expect(settings.map(\.value) == [.flag(true), .number(3), .text("1m")] && settings[1].max == 100 && settings[2].choices?.first?.title == "Every minute")
        // A whole number goes out as one, not as 3.0.
        #expect(String(decoding: try JSONEncoder().encode(settings.map(\.value)), as: UTF8.self) == #"[true,3,"1m"]"#)
    }

    @Test func whatOneArrangesOnce() throws {
        let given = try read(#"{"server":"far","code":"abc","until":"2026-12-28T10:00:00Z","controller":"192.0.2.7:9443","fingerprint":"SHA256:x","line":"f=$(mktemp)","by_hand":"sudo fleet-agent reverse"}"#, as: Feature.Enrollment.self)
        #expect(given.byHand.hasPrefix("sudo") && given.line != nil && given.note == nil)
        let rounds = try read(#"{"enabled":true,"updates":false,"why":"This is a development build","running":false,"last":{"at":"2026-12-26T10:00:00Z","updated":1,"current":2,"failed":1,"left":0,"failed_on":["a"]}}"#, as: Feature.AgentRounds.self)
        #expect(rounds.last?.failedOn == ["a"] && rounds.why != nil)
        let template = try read(#"{"name":"web","services":[{"name":"nginx","critical":true,"log_path":"/var/log/nginx"}],"ports":[80],"rules":[],"firewall":true}"#, as: Feature.TemplateText.self)
        #expect(template.services.first?.logPath == "/var/log/nginx" && template.firewall == true && template.description == nil)
    }

    @Test func portsOfAServer() throws {
        let answer = try read(#"{"server":"db-01","ports":[{"port":2222,"protocol":"tcp","open":true,"listening":true,"program":"fleet-agent","name":"Fleet","from":"anywhere","yours":true},{"port":6000,"to":6010,"protocol":"udp","listening":true}],"firewall":{"enabled":true,"kind":"ufw"},"as_of":"2026-12-26T10:00:00Z","refreshing":false}"#, as: Feature.Ports.self)
        #expect(answer.ports?.first?.yours == true && answer.ports?.first?.shown == "2222" && answer.firewall?.enabled == true)
        // Where nobody can tell whether it is open, nothing is claimed.
        #expect(answer.ports?.last?.open == nil && answer.ports?.last?.shown == "6000–6010 UDP")
    }

    @Test func aJobSaysHowItEnded() throws {
        func job(_ rest: String) throws -> Feature.BackgroundJob { try read(#"{"id":7,"server":"a","command":"x","started":"2026-12-26T10:00:00Z",\#(rest)}"#, as: Feature.BackgroundJob.self) }
        #expect(try job(#""status":"done","exit_code":0"#).words == "Done")
        #expect(try job(#""status":"done","exit_code":3"#).words == "Failed, exit 3")
        let stopped = try job(#""status":"stopped","stopped_by":"ada""#)
        #expect(stopped.words == "Stopped" && !stopped.failed && stopped.isOver)
        #expect(try job(#""status":"lost""#).failed)
    }

    @Test func safety() throws {
        let token = try read(#"{"prefix":"a1b2c3d4","name":"Build assistant","kind":"agent","servers":["build-01"],"groups":[],"allow_commands":["logs"],"deny_commands":[],"allow_secrets":[],"read_only_default":true,"destructive_allowed":false,"created":"2026-12-26T10:00:00Z","expires":"2027-01-02T10:00:00Z","use":{"count":41,"last":"2026-12-26T09:00:00Z"}}"#, as: Feature.Token.self)
        #expect(token.id == "a1b2c3d4" && token.use?.count == 41 && token.readOnlyDefault == true)
        let rules = try read(#"{"never":["rm -rf /"],"ask":["reboot"],"hide":["password=\\S+"],"hide_usual":true}"#, as: Feature.Rules.self)
        #expect(rules.hide == [#"password=\S+"#] && rules.hideUsual)
        #expect(try read(#"{"name":"deploy-token","created":"2026-12-26T10:00:00Z","used_by":[{"kind":"playbook","name":"Release"}]}"#, as: Feature.Secret.self).usedBy?.first?.name == "Release")
        #expect(try read(#"{"keys":[{"algorithm":"ml-dsa-87","post_quantum":true,"fingerprint":"SHA256:x","since":"2026-12-26T10:00:00Z","current":true}],"servers":[{"server":"web-01","state":"current"}]}"#, as: Feature.Keys.self).keys.first?.postQuantum == true)
    }

    @Test func lookingAfterThings() throws {
        let health = try read(#"{"servers":[{"server":"db-01","state":"problem","checks":[{"id":"disk","state":"problem","title":"The disk is nearly full","detail":"91% of 160 GB","fix":{"task":"disk-space"}}],"as_of":"2026-12-26T10:00:00Z"},{"server":"backup-01","state":"unknown","checks":[],"error":"No answer"}],"refreshing":false}"#, as: Feature.HealthReport.self)
        #expect(health.servers.first?.checks.first?.fix?.task == "disk-space" && health.servers.last?.error != nil)
        #expect(try read(#"{"servers":[{"server":"web-01","captured":"2026-12-26T10:00:00Z","files":[{"path":"/etc/a","state":"changed"}]}]}"#, as: Feature.Drift.self).servers.first?.files.first?.state == "changed")
        #expect(try read(#"{"backups":[{"file":"/a.tar.gz","created":"2026-12-26T10:00:00Z","bytes":48000000}],"schedule":{"every":"day","keep":7}}"#, as: Feature.Backups.self).schedule?.keep == 7)
        #expect(try read(#"{"targets":[{"id":"n1","kind":"slack","shown":"hooks.slack.com/…","events":["offline"]}],"events":[{"id":"offline","title":"A server stops answering"}]}"#, as: Feature.Notices.self).targets.first?.events == ["offline"])
    }

    @Test func updatesOneAfterTheOther() throws {
        let run = try read(#"{"id":"1","task":"install-updates","title":"","state":"running","started_at":"2026-12-26T10:00:00Z","total":2,"at_once":1,"results":[{"server":"a","state":"running","summary":"Installing 4 of 10","progress":0.4},{"server":"b","state":"pending"}]}"#, as: Job.Run.self)
        #expect(run.atOnce == 1 && run.results?.first?.progress == 0.4)
        #expect(try read(#"{"count":1,"names":["nginx"],"packages":[{"name":"nginx","version":"1.30.2"}]}"#, as: Job.Value.self).packages?.first?.version == "1.30.2")
    }
}
