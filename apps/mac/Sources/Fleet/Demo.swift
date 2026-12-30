// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import Foundation

/// A made-up fleet, for screenshots and for trying the app without servers
/// (started with --demo).
enum Demo {
    /// A curve that looks like a real reading and is the same every time.
    nonisolated static func wave(seed: UInt64, base: Double, swing: Double, count: Int = 60, bursts: [(Range<Int>, Double)] = []) -> [Double] {
        var state = seed &* 0x9E37_79B9_7F4A_7C15 | 1
        func next() -> Double {
            state ^= state << 13; state ^= state >> 7; state ^= state << 17
            return Double(state % 10_000) / 5_000 - 1
        }
        var value = base
        return (0..<count).map { i in
            value += (base - value) * 0.35 + next() * swing
            let burst = bursts.first { $0.0.contains(i) }.map { $0.1 + next() * 0.04 }
            return min(0.99, max(0.02, burst ?? value))
        }
    }

    /// A large fleet, to see how the app does with it.
    static func many(_ count: Int, turn: Int = 0) -> [Server] {
        let groups = ["Production", "Staging", "Backups", "Build", "Customers"], doing = ["Serving the shop", "PostgreSQL", "Redis", "Idle", "6 workers busy"]
        return (1...count).map { n in
            let cpu = Double((n * 37 + turn * 13) % 90) / 100, lost = n % 97 == 0
            return Server(name: "srv-\(n)", group: groups[n % groups.count], system: "Debian 13", doing: lost ? "No answer" : doing[n % doing.count], health: lost ? .offline : .ok, cpu: lost ? nil : cpu, memory: lost ? nil : Double((n * 53 + turn * 7) % 95) / 100,
                          disk: lost ? nil : Double((n * 29) % 84) / 100, uptime: "\(n % 60 + 1) days", cpuHistory: wave(seed: UInt64(n), base: cpu, swing: 0.06))
        }
    }

    static let servers: [Server] = plain.map { server in
        var server = server
        server.tags = switch server.group { case "Production": ["env": "prod"]; case "Staging": ["env": "staging"]; case Server.withoutGroup: [:]; default: ["group": server.group] }
        return server
    }
    private static let plain: [Server] = [
        Server(name: "db-01", group: "Production", system: "Debian 13", doing: "PostgreSQL", health: .attention, cpu: 0.42, memory: 0.78, disk: 0.91, uptime: "48 days", cpuHistory: wave(seed: 4, base: 0.44, swing: 0.08, bursts: [(27..<31, 0.86), (38..<46, 0.7)])),
        Server(name: "web-01", group: "Production", system: "Ubuntu 26.04", doing: "Serving the shop", cpu: 0.38, memory: 0.52, disk: 0.41, uptime: "18 days", cpuHistory: wave(seed: 1, base: 0.36, swing: 0.08)),
        Server(name: "web-02", group: "Production", system: "Ubuntu 26.04", doing: "Serving the shop", cpu: 0.35, memory: 0.49, disk: 0.40, uptime: "18 days", cpuHistory: wave(seed: 2, base: 0.34, swing: 0.08)),
        Server(name: "web-03", group: "Production", system: "Ubuntu 26.04", doing: "Serving the shop", cpu: 0.41, memory: 0.55, disk: 0.43, uptime: "12 days", cpuHistory: wave(seed: 3, base: 0.40, swing: 0.09)),
        Server(name: "queue-01", group: "Production", system: "Debian 13", doing: "6 workers busy", cpu: 0.64, memory: 0.61, disk: 0.28, uptime: "31 days", cpuHistory: wave(seed: 5, base: 0.6, swing: 0.1)),
        Server(name: "cache-01", group: "Production", system: "Debian 13", doing: "Redis", cpu: 0.12, memory: 0.35, disk: 0.23, uptime: "47 days", cpuHistory: wave(seed: 6, base: 0.12, swing: 0.04)),
        Server(name: "build-01", group: Server.withoutGroup, system: "Fedora 44", doing: "Building release 4.12", cpu: 0.88, memory: 0.44, disk: 0.58, uptime: "9 days", cpuHistory: wave(seed: 7, base: 0.2, swing: 0.06, bursts: [(50..<60, 0.88)])),
        Server(name: "stage-01", group: "Staging", system: "Ubuntu 26.04", doing: "Idle", cpu: 0.06, memory: 0.21, disk: 0.33, uptime: "18 days", cpuHistory: wave(seed: 12, base: 0.06, swing: 0.02)),
        Server(name: "stage-02", group: "Staging", system: "Ubuntu 26.04", doing: "Idle", cpu: 0.07, memory: 0.22, disk: 0.35, uptime: "18 days", cpuHistory: wave(seed: 13, base: 0.07, swing: 0.02)),
        Server(name: "stage-win", group: "Staging", system: "Windows Server 2025", doing: "IIS", cpu: 0.18, memory: 0.48, disk: 0.37, uptime: "5 days", cpuHistory: wave(seed: 14, base: 0.17, swing: 0.05), os: "windows"),
        Server(name: "backup-01", group: "Storage", system: "Debian 13", doing: "No answer", health: .offline, cpu: nil, memory: nil, disk: nil, uptime: "–", cpuHistory: wave(seed: 16, base: 0.1, swing: 0.04, count: 42)),
        Server(name: "backup-02", group: "Storage", system: "Debian 13", doing: "Next backup at 02:00", cpu: 0.08, memory: 0.26, disk: 0.64, uptime: "31 days", cpuHistory: wave(seed: 15, base: 0.08, swing: 0.03)),
    ]

    static let insights: [Insight] = [
        Insight(id: "disk", server: "db-01", kind: .diskFull, title: "db-01 will be full in about 3 days", detail: "Its log folder has grown by 62 GB since Monday.",
                series: wave(seed: 9, base: 0.745, swing: 0.002, count: 33) + (1...7).map { 0.756 + Double($0) * 0.022 },
                actions: [.init(id: "open-files", title: "Look at the logs"), .init(id: "later", title: "Remind me tomorrow")]),
        Insight(id: "quiet", server: "backup-01", kind: .offline, title: "backup-01 stopped answering at 11:52", detail: "The playbook patch-debian had restarted it two minutes before.",
                series: wave(seed: 11, base: 0.3, swing: 0.05, count: 30) + [0.5, 0.66] + Array(repeating: nil, count: 10),
                actions: [.init(id: "reconnect", title: "Try to reconnect"), .init(id: "history", title: "See what happened")]),
    ]

    static let now = Calendar.current.date(bySettingHour: 14, minute: 41, second: 0, of: Date()) ?? Date()
    private static func today(_ hour: Int, _ minute: Int) -> Date { Calendar.current.date(bySettingHour: hour, minute: minute, second: 0, of: now) ?? now }

    static let history: History = {
        let deploy = 31..<38
        func row(_ name: String, _ seed: UInt64, _ base: Double, _ swing: Double, _ bursts: [(Range<Int>, Double)] = []) -> History.Row {
            History.Row(server: name, load: wave(seed: seed, base: base, swing: swing, count: 48, bursts: bursts))
        }
        var silent = wave(seed: 11, base: 0.09, swing: 0.03, count: 48, bursts: [(22..<25, 0.66)]).map(Optional.some)
        for i in 42..<48 { silent[i] = nil }
        let playbook = ["db-01", "queue-01", "cache-01", "backup-01"].map { ActivityEvent(id: "run " + $0, at: today(11, 41), kind: .playbook, server: $0, title: "Ran the playbook patch-debian", detail: "") }
        let deploys = ["web-01", "web-02", "web-03"].map { ActivityEvent(id: "deploy " + $0, at: today(6, 5), kind: .deploy, server: $0, title: "Deploy", detail: "of the shop") }
        return History(from: now.addingTimeInterval(-86400), to: now, rows: [
            row("web-01", 1, 0.3, 0.08, [(deploy, 0.66)]), row("web-02", 2, 0.28, 0.08, [(deploy, 0.62)]), row("web-03", 3, 0.32, 0.08, [(deploy, 0.68)]),
            row("db-01", 4, 0.44, 0.08, [(22..<24, 0.88), (deploy, 0.72)]), row("queue-01", 5, 0.56, 0.1, [(32..<39, 0.92)]), row("cache-01", 6, 0.1, 0.03),
            row("build-01", 7, 0.1, 0.04, [(2..<5, 0.9), (28..<30, 0.92), (45..<48, 0.88)]), row("stage-01", 8, 0.07, 0.02), row("stage-02", 10, 0.08, 0.02, [(26..<28, 0.6)]),
            row("stage-win", 12, 0.18, 0.05), History.Row(server: "backup-01", load: silent), row("backup-02", 13, 0.09, 0.03, [(22..<25, 0.7)]),
        ], events: deploys + playbook + [
            ActivityEvent(id: "done", at: today(11, 49), kind: .playbook, server: nil, title: "Updates installed", detail: "3 servers"),
            ActivityEvent(id: "reboot", at: today(11, 50), kind: .reboot, server: "backup-01", title: "Restarted", detail: "for a new kernel"),
            ActivityEvent(id: "gone", at: today(11, 52), kind: .offline, server: "backup-01", title: "Went offline", detail: ""),
            ActivityEvent(id: "told", at: today(11, 57), kind: .alert, server: nil, title: "Fleet told you about it", detail: ""),
        ])
    }()

    private static func decoded<T: Decodable>(_ json: String) -> T {
        do { return try API.decoder().decode(T.self, from: Data(json.utf8)) } catch { fatalError("demo data: \(error)") }
    }
    private static func ago(_ hours: Double) -> String { now.addingTimeInterval(-hours * 3600).formatted(.iso8601) }

    static let library: Ansible.Library = {
        let list = [("patch-debian.yml", "all", "failed", 3.0), ("web.yml", "role_web", "succeeded", 5.4), ("users.yml", "all", "succeeded", 21), ("backups.yml", "role_backup", "succeeded", 51)].map { name, hosts, state, hours in
            #"{"path":"/a/\#(name)","name":"\#(name)","plays":[{"name":"","hosts":"\#(hosts)"}],"prompts":false,"last_run":{"id":"\#(name)","state":"\#(state)","check":false,"created_at":"\#(ago(hours))"}}"#
        }
        return decoded(#"{"folders":[{"path":"/a","name":"ansible","playbooks":[\#(list.joined(separator: ","))]}]}"#)
    }()

    static let books: Playbook.Library = {
        func last(_ state: String, _ when: String) -> String { #""last_run":{"id":"\#(state)\#(when)","state":"\#(state)","check":false,"created_at":"\#(when)"}"# }
        return decoded(#"""
        {"folders":[{"path":"/f","name":"My playbooks","own":true,"playbooks":[
         {"path":"/f/shop.yaml","name":"shop.yaml","title":"Release the shop","about":"One server first, then the others. Goes back by itself if something fails.","steps":5,"kinds":["package","file","service","wait","ask"],\#(last("succeeded", ago(3)))},
         {"path":"/f/update-all.yaml","name":"update-all.yaml","title":"Update everything","about":"One server after the other, with a restart where it is needed.","steps":3,"kinds":["updates","restart","wait"],\#(last("succeeded", ago(26)))},
         {"path":"/f/web-server.yaml","name":"web-server.yaml","title":"Set up a web server","about":"Installs nginx, with a page of your own.","steps":3,"kinds":["package","file","service"],\#(last("failed", ago(22)))},
         {"path":"/f/free-space.yaml","name":"free-space.yaml","title":"Free some space","about":"Removes old packages and old logs.","steps":2,"kinds":["package","command"]},
         {"path":"/f/add-person.yaml","name":"add-person.yaml","title":"Add a person","about":"An account with an SSH key. Can be undone.","steps":2,"kinds":["command","file"],\#(last("succeeded", ago(50)))}]}]}
        """#)
    }()

    static let book: Playbook.Book = decoded(#"""
    {"path":"/f/shop.yaml","name":"shop.yaml","digest":"1","title":"Release the shop","about":"One server first, then the others. Goes back by itself if something fails.","hosts":"role=web","on_fail":"rollback","own":true,"servers":["web-01","web-02","web-03"],
     "inputs":[{"name":"version","label":"Version","default":"4.12"},{"name":"channel","label":"Channel","default":"stable","choices":["stable","beta"]}],
     "rollout":{"first":1,"at_once":"100%","stop_after":1},
     "steps":[{"name":"Install the web server","kind":"package","summary":"Installs nginx","undo":true,"fields":{"name":["nginx"],"state":"installed"}},
              {"name":"Its configuration","kind":"file","summary":"Puts shop.conf into place","undo":true,"fields":{"to":"/etc/nginx/conf.d/shop.conf","from":"files/shop.conf","values":true}},
              {"name":"Load the configuration","kind":"service","summary":"Reloads nginx, only if the file changed","fields":{"name":"nginx","state":"reloaded"},"options":{"if_changed":["Its configuration"]}},
              {"name":"It answers","kind":"wait","summary":"Waits up to 2 minutes for the shop","fields":{"url":"http://{{server_address}}/health","for":"2m"}},
              {"name":"Look at it","kind":"ask","summary":"Asks you: is the shop fine on the first server?","fields":{"question":"Is the shop fine on the first server?"}}]}
    """#)

    static let catalog: Playbook.Catalog = decoded(#"""
    {"steps":[{"kind":"package","title":"Software","about":"Installs, updates or removes a program.","undo":"Fleet removes it again if this step installed it.","fields":[{"id":"name","title":"Program","kind":"list"},{"id":"state","title":"It should be","kind":"choice","default":"installed","choices":[{"id":"installed","title":"Installed"},{"id":"latest","title":"Up to date"},{"id":"removed","title":"Removed"}]}]},
      {"kind":"file","title":"A file","about":"Puts a file on the server.","undo":"The former file comes back.","fields":[{"id":"to","title":"Where on the server","kind":"path"},{"id":"from","title":"A file","kind":"file","one_of":"source"},{"id":"text","title":"Text","kind":"long","one_of":"source"},{"id":"values","title":"Fill in the answers","kind":"toggle","optional":true}]},
      {"kind":"service","title":"A service","about":"Starts, stops or reloads a service.","undo":"It goes back to the state before.","fields":[{"id":"name","title":"Service","kind":"service"},{"id":"state","title":"It should be","kind":"choice","default":"running","choices":[{"id":"running","title":"Running"},{"id":"stopped","title":"Stopped"},{"id":"restarted","title":"Restarted"},{"id":"reloaded","title":"Reloaded"}]}]},
      {"kind":"updates","title":"Updates","about":"Installs what the system has ready.","fields":[]},
      {"kind":"restart","title":"Restart","about":"Restarts the server and waits until it is back.","fields":[{"id":"how","title":"When","kind":"choice","default":"if_needed","choices":[{"id":"if_needed","title":"If needed"},{"id":"always","title":"Always"}]}]},
      {"kind":"wait","title":"Wait until it answers","about":"Goes on once something answers.","fields":[{"id":"url","title":"A page","kind":"text","one_of":"what"},{"id":"port","title":"A port","kind":"number","one_of":"what"},{"id":"command","title":"A command","kind":"command","one_of":"what"},{"id":"for","title":"At most","kind":"duration","default":"1m"}]},
      {"kind":"ask","title":"Ask me","about":"Stops until you say yes.","fields":[{"id":"question","title":"Question","kind":"text"}]},
      {"kind":"command","title":"A command","about":"Runs a command of your own.","fields":[{"id":"apply","title":"What runs","kind":"command"},{"id":"check","title":"It is done already when this succeeds","kind":"command","optional":true},{"id":"rollback","title":"This takes it back","kind":"command","optional":true}]}],
     "options":[{"id":"if_changed","title":"Only if one of these changed something","kind":"steps","optional":true},{"id":"timeout","title":"Give up after","kind":"duration","optional":true},{"id":"retry","title":"If it fails, try again","kind":"retry","optional":true},{"id":"ignore_failure","title":"Go on even if it fails","kind":"toggle","optional":true}]}
    """#)

    /// A rollout that has done its first server and asks.
    static let asking: Ansible.Run = {
        let servers = ["web-01", "web-02", "web-03"], steps = [("Install the web server", "ok"), ("Its configuration", "changed"), ("Load the configuration", "changed"), ("It answers", "ok"), ("Look at it", "running")]
        let tasks = steps.enumerated().map { i, step in #"{"id":\#(i + 1),"play":1,"name":"\#(step.0)","action":"\#(i == 4 ? "ask" : "step")","results":[{"task":\#(i + 1),"server":"web-01","status":"\#(step.1)"}]}"# }
        return decoded(#"{"id":"ask","state":"asking","playbook":"/f/shop.yaml","name":"shop.yaml","title":"Release the shop","servers":["\#(servers.joined(separator: #"",""#))"],"check":false,"created_at":"\#(ago(0.05))","recap":[],"question":{"text":"Is the shop fine on the first server?","servers":["web-01"]},"plays":[{"id":1,"name":"","tasks":[\#(tasks.joined(separator: ","))]}]}"#)
    }()

    static let run: Ansible.Run = {
        let servers = ["db-01", "queue-01", "cache-01", "backup-01"]
        let tasks: [(String, [String])] = [("Update the package lists", ["changed", "changed", "changed", "changed"]), ("Install all upgrades", ["changed", "changed", "changed", "changed"]), ("Restart changed services", ["changed", "changed", "ok", "ok"]),
                                           ("Restart for a new kernel", ["skipped", "skipped", "skipped", "changed"]), ("Wait until it answers", ["ok", "ok", "ok", "unreachable"])]
        let rows = tasks.enumerated().map { number, task in
            let results = zip(servers, task.1).map { server, status in
                #"{"task":\#(number + 2),"server":"\#(server)","status":"\#(status)"\#(status == "unreachable" ? #","message":"No answer for 300 seconds. The server had just been restarted.""# : "")}"#
            }
            return #"{"id":\#(number + 2),"play":1,"name":"\#(task.0)","results":[\#(results.joined(separator: ","))]}"#
        }
        let recap = servers.map { #"{"server":"\#($0)","status":"\#($0 == "backup-01" ? "unreachable" : "changed")","ok":4,"changed":3,"failed":0,"skipped":1,"unreachable":\#($0 == "backup-01" ? 1 : 0)}"# }
        return decoded(#"{"id":"demo","state":"failed","playbook":"/a/patch-debian.yml","name":"patch-debian.yml","servers":["\#(servers.joined(separator: #"",""#))"],"check":false,"created_at":"\#(ago(3))","recap":[\#(recap.joined(separator: ","))],"plays":[{"id":1,"name":"","tasks":[\#(rows.joined(separator: ","))]}]}"#)
    }()

    static let offers: [Job.Offer] = decoded(#"""
    [{"id":"check-updates","title":"Look for updates"},
     {"id":"install-updates","title":"Install updates","confirm":"Services may restart while updates are installed. Nothing restarts the whole server."},
     {"id":"restart","title":"Restart","confirm":"It is offline for about a minute. Everything that runs there stops and starts again."},
     {"id":"service","title":"Restart a service","about":"Whoever uses it is interrupted for a moment.","params":[{"id":"unit","title":"Service","kind":"service"},{"id":"action","title":"Do","kind":"choice","choices":[{"id":"start","title":"Start"},{"id":"stop","title":"Stop"},{"id":"restart","title":"Restart"}]}]},
     {"id":"compare","title":"Compare","params":[{"id":"what","title":"What","kind":"choice","choices":[{"id":"system","title":"System"},{"id":"kernel","title":"Kernel"},{"id":"timezone","title":"Time zone"},{"id":"agent","title":"Fleet agent"},{"id":"package","title":"Program"}]},{"id":"name","title":"Name","kind":"text","optional":true}]},
     {"id":"disk-space","title":"Measure the folders"},
     {"id":"open-port","title":"Open a port","about":"Others can reach it from then on.","params":[{"id":"port","title":"Port","kind":"port"}]},
     {"id":"close-port","title":"Close a port","confirm":"Whoever uses it is cut off.","params":[{"id":"port","title":"Port","kind":"port"}]}]
    """#)

    static let jobs: [Job.Run] = {
        func run(_ id: String, _ task: String, _ at: String, _ params: String, state: String = "done", _ results: [(String, String, String, String)]) -> String {
            let rows = results.map { #"{"server":"\#($0.0)","state":"\#($0.1)","summary":"\#($0.2)","value":\#($0.3.isEmpty ? "null" : $0.3)\#($0.2 == "Installing 3 of 6" ? #","progress":0.5"# : "")}"# }
            return #"{"id":"\#(id)","at_once":\#(task == "install-updates" ? 1 : 0),"task":"\#(task)","title":"","params":{\#(params)},"state":"\#(state)","started_at":"\#(at)","total":\#(results.count),"results":[\#(rows.joined(separator: ","))]}"#
        }
        func updates(_ server: String, _ count: Int, _ security: Int, _ names: [String], restart: Bool = false) -> (String, String, String, String) {
            (server, "done", count == 0 ? "Up to date" : "\(count) updates", #"{"count":\#(count),"security":\#(security),"restart_needed":\#(restart),"names":["\#(names.joined(separator: #"",""#))"],"packages":[{"name":"nginx","version":"1.30.2"},{"name":"openssl","version":"3.5.4"},{"name":"tzdata","version":"2026c"}]}"#)
        }
        let version = { (server: String, text: String) in (server, "done", text, #"{"text":"\#(text)"}"#) }
        let folders = [("/var/log/postgresql", 71_800), ("/var/lib/postgresql", 48_300), ("/var/backups", 9_400), ("/usr", 4_100), ("/var/cache/apt", 1_900), ("/home", 700)].map { #"{"path":"\#($0.0)","bytes":\#($0.1)000000,"folder":true}"# }
        let all: [String] = [
            run("j4", "install-updates", ago(0.02), "", state: "running", [
                ("web-01", "done", "Installed, answers again after 3 s", ""),
                ("web-02", "running", "Installing 3 of 6", ""),
                ("web-03", "pending", "Waits for web-02", ""),
                ("db-01", "pending", "Waits for web-03", ""),
                ("build-01", "pending", "Waits for db-01", "")
            ]),
            run("j3", "restart", ago(0.4), "", [("cache-01", "done", "Back after 41 seconds", "")]),
            run("j2", "check-updates", ago(1.1), "", [
                updates("db-01", 23, 4, ["openssl", "libssl3", "postgresql-18", "curl"], restart: true), updates("web-01", 6, 0, ["nginx", "tzdata", "vim"]), updates("web-02", 6, 0, ["nginx", "openssl", "tzdata"]), updates("web-03", 31, 9, ["nginx", "openssl", "linux-image"], restart: true),
                updates("queue-01", 0, 0, []), updates("cache-01", 0, 0, []), updates("build-01", 2, 0, ["gcc", "make"]), updates("stage-01", 14, 2, ["openssl", "curl", "git"]), updates("stage-02", 14, 2, ["openssl", "curl", "git"]),
                updates("stage-win", 1, 1, ["2026-12 Cumulative Update"], restart: true), updates("backup-02", 0, 0, []),
            ]),
            run("j1", "compare", ago(2.3), #""what":"package","name":"nginx""#, [version("web-01", "1.30.2"), version("web-02", "1.30.2"), version("web-03", "1.28.0")]),
            run("j0", "disk-space", ago(3), "", [("db-01", "done", "Measured", #"{"path":"/","total":156000000000,"items":[\#(folders.joined(separator: ","))]}"#)]),
        ]
        return decoded("[" + all.joined(separator: ",") + "]")
    }()

    static let detail: API.ServerDetail = decoded(#"""
    {"server":{"name":"db-01","status":"online","mode":"direct","address":"10.0.4.11","os":"linux","agent_version":"3.0.0","alerts":{"critical":1,"warning":0,"info":0}},
     "record":{"open_ports":[22,2222,5432],"firewall":{"enabled":true}},
     "metrics":{"disk_used_bytes":145600000000,"disk_total_bytes":160000000000},
     "services":[{"name":"postgresql.service","active_state":"active","sub_state":"running","description":"Version 18, 214 connections","failed":false,"tracked":true},
                 {"name":"pgbouncer.service","active_state":"active","sub_state":"running","description":"Connection pool","failed":false,"tracked":true},
                 {"name":"node-exporter.service","active_state":"failed","sub_state":"failed","description":"Readings for Prometheus","failed":true,"tracked":true},
                 {"name":"ssh.service","active_state":"active","sub_state":"running","description":"Lets you sign in","failed":false,"tracked":true},
                 {"name":"cron.service","active_state":"active","sub_state":"running","description":"Next one at 02:00","failed":false,"tracked":true}],
     "events":[{"at":"\#(ago(27))","kind":"deploy","server":"db-01","title":"Updated the agent","detail":"3.0.0","ref":""},
               {"at":"\#(ago(21))","kind":"service","server":"db-01","title":"Restarted a service","detail":"PostgreSQL","ref":""},
               {"at":"\#(ago(3))","kind":"playbook","server":"db-01","title":"Ran a playbook","detail":"patch-debian.yml","ref":""},
               {"at":"\#(ago(0.7))","kind":"alert","server":"db-01","title":"Disk is getting full","detail":"91% used","ref":""}]}
    """#)

    /// The same for any server, with what fits it.
    static func detail(of name: String) -> API.ServerDetail {
        guard name != "db-01", let server = servers.first(where: { $0.name == name }) else { return detail }
        var own = detail
        own.services = services(on: name)
        own.metrics?.diskUsedBytes = server.disk.map { Int64($0 * 160_000_000_000) }
        own.events = detail.events.filter { ["deploy", "playbook"].contains($0.kind) }.map { var event = $0; event.server = name; return event }
        return own
    }

    static let approvals = [
        API.Approval(id: "1", server: "web-03", command: "apt-mark unhold nginx && apt-get install -y nginx=1.30.2-1", status: "pending", requested: now.addingTimeInterval(-300), requestedBy: "token:deploy",
                     conditions: [.init("If it fails, this runs", "systemctl restart nginx", code: true), .init("Stopped after", "5 minutes")]),
        API.Approval(id: "4", server: "queue-01", command: "shutdown -r now", status: "pending", requested: now.addingTimeInterval(-720), requestedBy: "token:deploy", task: "restart"),
        playbookRequest,
        API.Approval(id: "2", server: "db-01", command: "systemctl restart postgresql", status: "executed", requested: now.addingTimeInterval(-90_000), requestedBy: "you"),
        API.Approval(id: "3", server: "queue-01", command: "rm -rf /var/tmp/spool", status: "rejected", requested: now.addingTimeInterval(-170_000), requestedBy: "token:deploy"),
    ]

    private static let playbookRequest: API.Approval = {
        var request = API.Approval(id: "5", server: "(ansible)", command: "", status: "pending", requested: now.addingTimeInterval(-1200), requestedBy: "token:deploy",
                                   conditions: [.init("Servers", "web-01, web-02, web-03"), .init("Variable", "release=4.12.1", code: true)])
        request.ansible = .init(runId: "wait", playbook: "/Users/you/ansible/patch-debian.yml")
        return request
    }()
    /// What the playbook request above would run.
    static let requested: Ansible.Requested = decoded(#"""
    {"folder":"/tmp","changed":false,"playbook":"- hosts: web\n  become: true\n  serial: 1\n  tasks:\n    - name: Install all updates\n      ansible.builtin.apt:\n        upgrade: dist\n        update_cache: true\n    - name: Restart if it is needed\n      ansible.builtin.reboot:\n      when: restart_needed\n",
     "files":[{"path":"project/ansible.cfg","bytes":41},{"path":"project/roles/base/tasks/main.yml","bytes":512},{"path":"project/group_vars/all.yml","bytes":188}]}
    """#)

    static func commands(_ question: JobCenter.Question) -> [Job.Command] {
        let command = switch question.offer.id {
        case "service": "systemctl \(question.params["action"] ?? "restart") -- '\(question.params["unit"] ?? "")'"
        case "restart": "systemctl reboot"
        case "install-updates": "apt-get -y upgrade"
        default: ""
        }
        return command.isEmpty ? [] : [Job.Command(system: "Linux", servers: question.servers, command: command)]
    }

    /// What runs on a server fits what it is for. Only one of them has a failed one.
    static func services(on server: String) -> [API.Service] {
        func service(_ name: String, _ what: String, _ sub: String = "running", failed: Bool = false) -> API.Service {
            API.Service(name: name + ".service", activeState: failed ? "failed" : sub == "running" ? "active" : "inactive", subState: failed ? "failed" : sub, description: what, failed: failed, tracked: true)
        }
        let own = switch server.prefix(while: { $0 != "-" }) {
        case "db": [service("postgresql", "PostgreSQL 18"), service("pgbouncer", "Connection pool"), service("node-exporter", "Readings for Prometheus", failed: true)]
        case "web": [service("nginx", "Web server"), service("shop", "The shop, version 4.12"), service("node-exporter", "Readings for Prometheus")]
        case "cache": [service("redis-server", "Redis 8"), service("node-exporter", "Readings for Prometheus")]
        default: [service("node-exporter", "Readings for Prometheus")]
        }
        return own + [service("ssh", "OpenBSD Secure Shell server"), service("cron", "Regular jobs"), service("fleet-agent", "Fleet agent"), service("apt-daily", "Daily package lists", "dead")]
    }

    static let logText = API.Preview(content: "2026-12-26 14:41:07 UTC [812] LOG:  checkpoint starting: time\n2026-12-26 14:41:12 UTC [812] LOG:  checkpoint complete: wrote 184 buffers\n", size: 142, truncated: false, binary: false)
    static let logFiles: [FileEntry] = [
        ("21.log", 11_800, 134.0), ("22.log", 12_100, 110), ("23.log", 12_400, 86), ("24.log", 12_200, 62), ("25.log", 12_600, 38),
        ("26.log", 1_900, 0.1), ("20.log.gz", 38, 158), ("19.log.gz", 41, 182), ("18.log.gz", 40, 206), ("17.log.gz", 39, 230)
    ].map { FileEntry(name: "postgresql-2026-12-" + $0.0, size: Int64($0.1) * 1_000_000, modified: now.addingTimeInterval(-$0.2 * 3600)) }

    /// What a log shows in the demo.
    static let lastLines = "14:40:51  checkpoint complete: wrote 1204 buffers\n14:41:02  automatic vacuum of table shop.orders\n14:41:07  connection authorized: user=shop database=shop"

    static func terminal(_ server: String) -> String {
        if server.hasPrefix("web") {
            let prompt = "\u{1B}[38;2;255;139;72m\(server)\u{1B}[0m \u{1B}[2m/var/log/nginx\u{1B}[0m $ ", second = server.hasSuffix("2")
            return [
                prompt + "tail -n 3 access.log",
                second ? "203.0.113.61 GET /search?q=lamp 200 31ms" : "203.0.113.24 GET /cart 200 12ms",
                second ? "198.51.100.8 GET /products/118 200 9ms" : "198.51.100.7 POST /orders 201 48ms",
                second ? "203.0.113.90 GET / 200 6ms" : "203.0.113.24 GET /orders/4127 200 14ms", "",
                prompt + "curl -sI localhost/health | head -1", "HTTP/1.1 \u{1B}[1;32m200 OK\u{1B}[0m", "",
                prompt + "uptime -p", "up 2 weeks, 4 days", "", prompt,
            ].joined(separator: "\r\n")
        }
        let prompt = "\u{1B}[38;2;255;139;72m\(server)\u{1B}[0m \u{1B}[2m/var/log/postgresql\u{1B}[0m $ "
        return [
            prompt + "tail -n 3 postgresql-2026-12-26.log",
            "LOG:  statement: SELECT id, total FROM orders", "LOG:  statement: SELECT id, total FROM orders", "LOG:  statement: UPDATE carts SET seen = now()", "",
            prompt + "grep -rn log_statement /etc/postgresql", "conf.d/debug.conf:1:\u{1B}[1;31mlog_statement\u{1B}[0m = 'all'", "",
            prompt + "ls -l /etc/postgresql/18/main/conf.d", "-rw-r--r-- 1 root root 24 Dec 21 09:14 debug.conf", "", prompt,
        ].joined(separator: "\r\n")
    }
}
