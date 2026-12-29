// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

@testable import FleetKit
import Foundation
import Testing

struct GroupTests {
    @Test func itIsSaidWhereAServerGoes() {
        #expect(GroupTag.place(nil, has: 0) == "It goes into no group. You find it under All")
        #expect(GroupTag.place("Production", has: 6) == "It goes into Production, with 6 other servers")
        #expect(GroupTag.place("Storage", has: 1) == "It goes into Storage, with 1 other server")
        #expect(GroupTag.place("shop", has: nil) == "It goes into Shop, a new group" && GroupTag.place("", has: nil) == "Give the new group a name")
    }

    @Test func aNameSaysOneThing() {
        #expect(GroupTag.problem("Shop", others: ["Mail"]) == nil && GroupTag.problem("", others: []) == nil)
        for taken in ["mail", "Shop, mail", "no group", "All", "prod"] { #expect(GroupTag.problem(taken, others: ["Mail", "Production"]) != nil) }
    }

    private func server(_ name: String, _ tags: [String: String]) -> Server {
        var server = Server(name: name, group: "", system: "", doing: "", cpu: nil, memory: nil, disk: nil, uptime: "")
        server.retag(tags)
        return server
    }
    /// The servers as they are after these changes.
    private func after(_ servers: [Server], _ changes: [String: [String: String]]) -> [String: String] {
        servers.reduce(into: [:]) { all, server in
            var server = server
            server.retag(changes[server.name] ?? [:])
            all[server.name] = server.group
        }
    }

    @Test func aTagSaysWhereAServerBelongs() {
        #expect(server("a", ["env": "prod"]).group == "Production")
        #expect(server("a", ["environment": "qa", "role": "web"]).group == "Qa")
        #expect(server("a", ["env": "prod", "group": "Online shop"]).group == "Online shop")
        #expect(server("a", ["env": "", "role": "web"]).group == Server.withoutGroup)
        #expect(GroupTag(["env": "prod"])?.expression == "env=prod" && GroupTag(["env": "prod"])?.canBeRenamed == false)
        #expect(GroupTag(["role": "web"]) == nil)
    }

    @Test func aNewGroupLeavesOtherTagsAlone() {
        let all = [server("a", ["env": "prod", "role": "web"]), server("b", [:]), server("c", ["env": "prod"])]
        let changes = GroupTag(value: "Shop").changes(in: all, was: nil, members: ["a", "b"])
        #expect(changes == ["a": ["group": "Shop"], "b": ["group": "Shop"]])
        #expect(after(all, changes) == ["a": "Shop", "b": "Shop", "c": "Production"])
    }

    @Test func whoLeavesAGroupIsWhereItWasBefore() {
        let all = [server("a", ["env": "prod", "group": "Shop"]), server("b", ["group": "Shop"]), server("c", ["group": "Shop"])]
        let changes = GroupTag(value: "Shop").changes(in: all, was: "Shop", members: ["c"])
        #expect(changes == ["a": ["group": ""], "b": ["group": ""]])
        #expect(after(all, changes) == ["a": "Production", "b": Server.withoutGroup, "c": "Shop"])
    }

    @Test func aGroupGetsAnotherName() {
        let all = [server("a", ["group": "Shop"]), server("b", ["group": "Shop"]), server("c", ["env": "prod"])]
        #expect(after(all, GroupTag(value: "Store").changes(in: all, was: "Shop", members: ["a", "b"])) == ["a": "Store", "b": "Store", "c": "Production"])
    }

    /// The group of a tag that is there for other things, too, grows by that tag.
    @Test func aServerJoinsTheGroupOfATag() {
        let all = [server("a", ["env": "prod"]), server("b", ["group": "Shop"]), server("c", ["environment": "production"])]
        let changes = GroupTag(key: "env", value: "prod").changes(in: all, was: "Production", members: ["a", "b", "c"])
        #expect(changes == ["b": ["group": "", "env": "prod"]])
        #expect(after(all, changes)["b"] == "Production")
    }

    @Test func aGroupWithTwoTagsIsLeftWithBoth() {
        let all = [server("a", ["env": "prod", "environment": "production"])]
        #expect(after(all, GroupTag(key: "env", value: "prod").changes(in: all, was: "Production", members: [])) == ["a": Server.withoutGroup])
    }
}
