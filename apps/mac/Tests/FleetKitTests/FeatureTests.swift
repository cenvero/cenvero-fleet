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
