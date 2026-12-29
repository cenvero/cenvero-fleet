// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import Foundation

/// The features of the made-up fleet.
struct DemoFeatures {
    private static func decoded<T: Decodable>(_ json: String) -> T {
        do { return try API.decoder().decode(T.self, from: Data(json.utf8)) } catch { fatalError("demo features: \(error)") }
    }
    private static func at(_ hours: Double) -> String { Demo.now.addingTimeInterval(hours * 3600).formatted(.iso8601) }
    /// The next time the clock shows this hour.
    private static func next(_ hour: Int, _ minute: Int = 0, days: Int = 0) -> String {
        let start = Calendar.current.date(byAdding: .day, value: days, to: Demo.now) ?? Demo.now
        return (Calendar.current.nextDate(after: start, matching: DateComponents(hour: hour, minute: minute), matchingPolicy: .nextTime) ?? Demo.now).formatted(.iso8601)
    }


    let accessHistory: [Feature.LogEntry] = decoded(#"""
    [{"id":"a1","at":"\#(at(-0.066))","who":"Build assistant","action":"logs nginx","server":"build-01"},
     {"id":"a2","at":"\#(at(-0.083))","who":"Build assistant","action":"service list","server":"build-01"},
     {"id":"a3","at":"\#(at(-1.65))","who":"Build assistant","action":"logs runner","server":"build-01"}]
    """#)

    let glance: Feature.Glance = decoded(#"""
    {"tunnels":{"open":3,"first":{"name":"Shop website","server":"web-01","port":80,"local_port":8080}},"schedules":{"total":4,"next":{"name":"sales-report","server":"web-01","at":"\#(next(0))"}},
     "jobs":{"running":1,"failed_today":0},"files":{"moving":1,"syncs":1},"secrets":{"total":4,"oldest":"\#(at(-9000))"},"tokens":{"total":4},"templates":{"total":2},"scripts":{"total":3},
     "rules":{"never":3,"ask":2,"hide":2},"keys":{"algorithm":"ml-dsa-87","post_quantum":true,"since":"\#(at(-96))"},"backup":{"last":"\#(at(-12.5))","bytes":48000000},"notify":{"targets":1},
     "health":{"ok":10,"problems":2,"as_of":"\#(at(-0.1))"},"drift":{"servers":8,"changed":2,"as_of":"\#(at(-0.2))"}}
    """#)

    let now: [Feature.Now] = decoded(#"""
    [{"id":"c1","kind":"transfer","title":"Copying assets","state":"running","server":"web-01","detail":"build-01 to web-01","progress":0.63,"started":"\#(at(-0.01))"},
     {"id":"web-02-1","kind":"guard","title":"New firewall rules","state":"waiting","server":"web-02","until":"\#(at(0.0756))","started":"\#(at(-0.008))"},
     {"id":"7","kind":"job","title":"Import the catalog","state":"running","server":"queue-01","started":"\#(at(-0.3))"}]
    """#)

    let tunnels: [Feature.Tunnel] = decoded(#"""
    [{"id":"t1","name":"Shop website","server":"web-01","host":"127.0.0.1","port":80,"local_port":8080,"state":"open","since":"\#(at(-2))","keep":true,"connections":2,"sent":120400,"received":8812000},
     {"id":"t2","name":"Build reports","server":"build-01","host":"127.0.0.1","port":3000,"local_port":9090,"state":"open","since":"\#(at(-0.6))","keep":false,"connections":0,"sent":4100,"received":92000},
     {"id":"t3","name":"Cache","server":"cache-01","host":"127.0.0.1","port":6379,"local_port":6380,"state":"open","since":"\#(at(-26))","keep":true,"connections":1,"sent":880000,"received":1200000},
     {"id":"t4","name":"Old database","server":"backup-01","host":"127.0.0.1","port":5432,"local_port":15432,"state":"failed","error":"Server unreachable, tries again in 40 s"}]
    """#)
    let ports: Feature.Ports = decoded(#"""
    {"firewall":{"enabled":true,"kind":"ufw"},"as_of":"2026-12-26T10:00:00Z","rules":["ufw allow 22/tcp","ufw allow 2222/tcp","ufw allow from 10.0.0.0/8 to any port 5432 proto tcp"],
     "ports":[{"port":22,"protocol":"tcp","open":true,"listening":true,"program":"sshd","name":"Remote login","from":"anywhere"},{"port":2222,"protocol":"tcp","open":true,"listening":true,"program":"fleet-agent","name":"Fleet agent","from":"anywhere","yours":true},
     {"port":5432,"protocol":"tcp","open":true,"listening":true,"program":"postgres","name":"PostgreSQL","from":"10.0.0.0/8"},{"port":6432,"protocol":"tcp","open":false,"listening":true,"program":"pgbouncer","name":"PgBouncer"},
     {"port":9100,"protocol":"tcp","open":false,"listening":true,"program":"node_exporter","name":"node_exporter","local":true,"address":"127.0.0.1","web":true}]}
    """#)
    /// The same page of a web server.
    let webPorts: Feature.Ports = decoded(#"""
    {"firewall":{"enabled":true,"kind":"ufw"},"as_of":"2026-12-26T10:00:00Z","rules":["ufw allow 22/tcp","ufw allow 443/tcp","ufw allow 2222/tcp"],
     "ports":[{"port":22,"protocol":"tcp","open":true,"listening":true,"program":"sshd","name":"Remote login","from":"anywhere"},{"port":443,"protocol":"tcp","open":true,"listening":true,"program":"nginx","name":"Web server","from":"anywhere"},
     {"port":2222,"protocol":"tcp","open":true,"listening":true,"program":"fleet-agent","name":"Fleet agent","from":"anywhere","yours":true},{"port":8080,"protocol":"tcp","open":false,"listening":true,"program":"shop","name":"The shop","web":true},
     {"port":9100,"protocol":"tcp","open":false,"listening":true,"program":"node_exporter","name":"node_exporter","local":true,"address":"127.0.0.1","web":true}]}
    """#)
    func ports(of server: String) -> Feature.Ports { server.hasPrefix("web") ? webPorts : ports }
    let listeners: [Feature.Listener] = decoded(#"[{"port":5432,"name":"PostgreSQL","program":"postgres"},{"port":6432,"name":"PgBouncer","program":"pgbouncer"},{"port":9100,"name":"node_exporter","program":"node_exporter","web":true}]"#)

    let schedules: Feature.Schedules = decoded(#"""
    {"schedules":[{"server":"web-01","name":"sales-report","schedule":"0 0 * * *","command":"/srv/shop/report.sh","words":"Every day at midnight","next":["\#(next(0))"],"managed":true},
      {"server":"db-01","name":"backup-database","schedule":"0 2 * * *","command":"/usr/local/bin/backup-postgres --all","words":"Every day at 02:00","next":["\#(next(2))","\#(next(2, days: 1))"],"managed":true},
      {"server":"web-01","name":"renew-certificates","schedule":"0 3 * * *","command":"certbot renew -q","words":"Every day at 03:00","next":["\#(next(3))"],"managed":true},
      {"server":"backup-02","name":"clean-up","schedule":"30 4 * * 0","command":"find /backup -mtime +30 -delete","words":"Every Sunday at 04:30","next":["\#(next(4, 30))"],"managed":true}],
     "servers":[{"server":"db-01","as_of":"\#(at(-0.1))"}],"refreshing":false}
    """#)
    let jobs: [Feature.BackgroundJob] = decoded(#"""
    [{"id":7,"name":"Import the catalog","server":"queue-01","command":"/srv/shop/import.sh --all","status":"running","exit_code":0,"started":"\#(at(-0.3))"},
     {"id":6,"name":"Rebuild the search index","server":"db-01","command":"reindexdb shop","status":"done","exit_code":0,"started":"\#(at(-5))","finished":"\#(at(-4.6))"},
     {"id":5,"name":"backup-database","server":"db-01","command":"/usr/local/bin/backup-postgres --all","status":"done","exit_code":0,"started":"\#(at(-12.6833))","finished":"\#(at(-12.3833))"},
     {"id":4,"name":"backup-database","server":"db-01","command":"/usr/local/bin/backup-postgres --all","status":"done","exit_code":0,"started":"\#(at(-36.6833))","finished":"\#(at(-36.4))"},
     {"id":3,"name":"backup-database","server":"db-01","command":"/usr/local/bin/backup-postgres --all","status":"done","exit_code":0,"started":"\#(at(-60.6833))","finished":"\#(at(-60.4))"},
     {"id":2,"name":"sales-report","server":"web-01","command":"/srv/shop/report.sh","status":"done","exit_code":0,"started":"\#(at(-14.6833))","finished":"\#(at(-14.6719))"},
     {"id":1,"name":"renew-certificates","server":"web-01","command":"certbot renew -q","status":"done","exit_code":0,"started":"\#(at(-11.6833))","finished":"\#(at(-11.6821))"},
     {"id":0,"name":"clean-up","server":"backup-02","command":"find /backup -mtime +30 -delete","status":"failed","exit_code":1,"started":"\#(at(-10.1833))","finished":"\#(at(-10.18))"}]
    """#)
    let guards: [Feature.Guard] = decoded(#"[{"id":"web-02-1","title":"New firewall rules","server":"web-02","state":"waiting","command":"ufw allow from 10.0.0.0/8 to any port 22","undo":"ufw delete allow from 10.0.0.0/8 to any port 22","until":"\#(at(0.0756))","created":"\#(at(-0.008))"}]"#)
    let scripts: [Feature.Script] = decoded(#"[{"name":"backup-postgres","title":"Back up PostgreSQL","text":"/usr/local/bin/backup-postgres --all","lines":1,"changed":"\#(at(-200))"},{"name":"renew-certificates","title":"Renew certificates","text":"certbot renew -q","lines":1,"changed":"\#(at(-900))"},{"name":"who-is-here","title":"Who is signed in","text":"who","lines":1,"changed":"\#(at(-40))"}]"#)
    let templates: [Feature.Template] = decoded(#"[{"name":"web","description":"Web server basics","services":2,"ports":[80,443],"used_by":["web-01","web-02","web-03"]},{"name":"database","description":"PostgreSQL with daily backups","services":3,"ports":[5432],"used_by":["db-01"]}]"#)

    let secrets: [Feature.Secret] = decoded(#"""
    [{"name":"shop-password","created":"\#(at(-300))","used_by":[{"kind":"playbook","name":"Release the shop"}]},{"name":"release-key","created":"\#(at(-9000))","used_by":[{"kind":"token","name":"Release pipeline"}]},
     {"name":"mail-account","created":"\#(at(-2000))"},{"name":"db-password","created":"\#(at(-700))","used_by":[{"kind":"playbook","name":"Set up a web server"}]}]
    """#)
    let tokens: [Feature.Token] = decoded(#"""
    [{"prefix":"a1b2c3d4","name":"Build assistant","kind":"agent","servers":["build-01"],"allow_commands":["logs","service"],"read_only_default":true,"created":"\#(at(-400))","expires":"\#(at(170))","use":{"count":41,"last":"\#(at(-0.07))"}},
     {"prefix":"b2c3d4e5","name":"Mira","kind":"person","groups":["env=staging"],"destructive_allowed":true,"created":"\#(at(-900))","expires":"\#(at(1100))","use":{"count":12,"last":"\#(at(-3))"}},
     {"prefix":"c3d4e5f6","name":"Release pipeline","kind":"script","servers":["web-01","web-02","web-03"],"allow_commands":["exec","run","service"],"read_only_default":true,"destructive_allowed":true,"allow_secrets":["release-key"],"created":"\#(at(-2000))","expires":"\#(at(1500))","use":{"count":208,"last":"\#(at(-3.1))"}},
     {"prefix":"d4e5f6a7","name":"Nightly checks","kind":"script","allow_commands":["health"],"read_only_default":true,"created":"\#(at(-3000))","use":{"count":125,"last":"\#(at(-11))"}}]
    """#)
    let rules: Feature.Rules = decoded(#"{"never":["rm -rf /","mkfs","dd if=.* of=/dev/"],"ask":["reboot","systemctl stop"],"hide":["password=\\S+","api[_-]?key\\S*"],"hide_usual":true}"#)
    let keys: Feature.Keys = decoded(#"""
    {"keys":[{"algorithm":"mldsa44-ed25519","fingerprint":"SHA256:Zk3pT1vQx8mWc2LrB7nYd4HsJ0aEuGfKiPo6RtNq9fQ","role":"sign-in","post_quantum":true,"current":true,"since":"\#(at(-96))"}],
     "servers":[{"server":"backup-01","state":"old"},{"server":"backup-02","state":"current"},{"server":"build-01","state":"current"},{"server":"cache-01","state":"current"},{"server":"db-01","state":"current"},{"server":"queue-01","state":"current"},
     {"server":"stage-01","state":"current"},{"server":"stage-02","state":"current"},{"server":"stage-win","state":"own"},{"server":"web-01","state":"current"},{"server":"web-02","state":"current"},{"server":"web-03","state":"current"}]}
    """#)
    let log: [Feature.LogEntry] = decoded(#"""
    [{"id":"9","at":"\#(at(-0.0744))","who":"token:Build assistant","action":"Read a log","kind":"exec","server":"build-01","target":"build-01/runner","detail":"unit=runner lines=200"},
     {"id":"8","at":"\#(at(-0.0833))","who":"token:deploy","action":"Asked to run a command","kind":"exec","server":"web-03","target":"web-03","detail":"command=\"apt-mark unhold nginx && apt-get install -y nginx=1.30.2-1\" waits for a yes"},
     {"id":"7","at":"\#(at(-2.8))","who":"you (app)","action":"Ran a playbook","kind":"playbook","target":"patch-debian.yml","detail":"servers=4 failed=1"},
     {"id":"6","at":"\#(at(-3))","who":"token:Mira","action":"Restarted a service","kind":"service","server":"stage-01","target":"stage-01/nginx"},
     {"id":"5","at":"\#(at(-3.1))","who":"token:Release pipeline","action":"Ran a command","kind":"exec","server":"web-01","target":"web-01","detail":"command=\"systemctl reload nginx\" exit=0"},
     {"id":"4","at":"\#(at(-8.6))","who":"you (app)","action":"Released a version","kind":"deploy","target":"shop 4.12","detail":"web-01, web-02, web-03"},
     {"id":"3","at":"\#(at(-20.5))","who":"you","action":"Changed a rule","kind":"config","target":"cmd-policy","detail":"ask += \"systemctl stop\""},
     {"id":"2","at":"\#(at(-21))","who":"you (app)","action":"Sent a file","kind":"transfer","server":"web-02","target":"web-02:/etc/nginx/conf.d/shop.conf"},
     {"id":"1","at":"\#(at(-96))","who":"you","action":"Made a new key","kind":"access","target":"all servers","detail":"algorithm=mldsa44-ed25519 servers=11 partial=1"}]
    """#)

    let health: Feature.HealthReport = decoded(#"""
    {"servers":[{"server":"db-01","state":"problem","as_of":"\#(at(-0.1))","checks":[{"id":"disk","state":"problem","title":"The disk is nearly full","detail":"91% of 160 GB","fix":{"task":"disk-space"}},{"id":"swap","state":"problem","title":"There is no swap","detail":"If the memory runs out, programs are stopped"},
      {"id":"load","state":"ok","title":"The processor keeps up"},{"id":"clock","state":"ok","title":"The clock is right"},{"id":"restart","state":"ok","title":"No restart is due"},{"id":"agent","state":"ok","title":"The agent is up to date"}]},
     {"server":"backup-01","state":"unknown","checks":[],"error":"No answer"}],"refreshing":false}
    """#)
    let drift: Feature.Drift = decoded(#"""
    {"servers":[{"server":"web-01","captured":"\#(at(-300))","checked":"\#(at(-0.2))","files":[{"path":"/etc/nginx/conf.d/shop.conf","state":"changed","seen":"\#(at(-17.6))","changes":["everybody may write to it now (0666, before 0644)"]},{"path":"/etc/nginx/sites-enabled/shop","state":"unchanged","link":"/etc/nginx/sites-available/shop"},{"path":"/etc/ssh/sshd_config","state":"unchanged"},{"path":"/etc/fstab","state":"unchanged"}]},
     {"server":"web-02","captured":"\#(at(-300))","checked":"\#(at(-0.2))","files":[{"path":"/etc/nginx/nginx.conf","state":"changed","seen":"\#(at(-20))"}]}]}
    """#)
    let difference: Feature.FileDiff = decoded(#"""
    {"path":"/etc/nginx/conf.d/shop.conf","state":"changed","diff":"--- before\n+++ now\n@@ -8,7 +8,8 @@\n server {\n     listen 443 ssl;\n     server_name shop.example.com;\n-    client_max_body_size 8m;\n+    client_max_body_size 64m;\n+    proxy_read_timeout 120s;\n     location / {\n         proxy_pass http://127.0.0.1:3000;\n     }\n"}
    """#)
    let machines: [Feature.Machine] = decoded(#"""
    [{"server":"db-01","os":"Debian GNU/Linux","os_version":"13","arch":"x86_64","cpu_count":16,"memory_bytes":68719476736,"disk_bytes":160000000000,"disk_used_bytes":146000000000,"private_ips":["10.0.4.11"],"agent_version":"v3.0.0"},
     {"server":"web-01","os":"Ubuntu","os_version":"26.04","arch":"x86_64","cpu_count":8,"memory_bytes":17179869184,"disk_bytes":80000000000,"public_ips":["203.0.113.21"],"private_ips":["10.0.4.21"],"agent_version":"v3.0.0"},
     {"server":"web-02","os":"Ubuntu","os_version":"26.04","arch":"x86_64","cpu_count":8,"memory_bytes":17179869184,"disk_bytes":80000000000,"public_ips":["203.0.113.22"],"private_ips":["10.0.4.22"],"agent_version":"v3.0.0"},
     {"server":"web-03","os":"Ubuntu","os_version":"26.04","arch":"x86_64","cpu_count":8,"memory_bytes":17179869184,"disk_bytes":80000000000,"public_ips":["203.0.113.23"],"private_ips":["10.0.4.23"],"agent_version":"v3.0.0"},
     {"server":"queue-01","os":"Debian GNU/Linux","os_version":"13","arch":"aarch64","cpu_count":4,"memory_bytes":8589934592,"disk_bytes":40000000000,"private_ips":["10.0.4.31"],"agent_version":"v3.0.0"},
     {"server":"build-01","os":"Fedora Linux","os_version":"44","arch":"x86_64","cpu_count":32,"memory_bytes":137438953472,"disk_bytes":1000000000000,"private_ips":["10.0.4.41"],"agent_version":"v3.0.0"},
     {"server":"stage-win","os":"Windows Server","os_version":"2025","arch":"x86_64","cpu_count":4,"memory_bytes":17179869184,"disk_bytes":128000000000,"private_ips":["10.0.5.13"],"agent_version":"v3.0.0"}]
    """#)
    let folders: Feature.FolderDiff = decoded(#"""
    {"only_a":[{"path":"img/new","folder":true,"files":12,"bytes":480000}],"only_b":[{"path":"old.html","bytes":812}],"different":[{"path":"index.html","bytes_a":2048,"bytes_b":1990},{"path":"css/site.css","bytes_a":9120,"bytes_b":9120}],
     "same":[{"path":"robots.txt","bytes":64},{"path":"favicon.ico","bytes":4286}],"unsure":[],"counts":{"only_a":1,"only_b":1,"different":2,"same":2,"unsure":0},"more":false,"skipped":0}
    """#)
    let syncs: [Feature.Sync] = decoded(#"""
    [{"id":"s1","name":"site","server":"web-01","local":"/Users/you/site","remote":"/srv/site","from":"local","keep":true,"no_delete":false,"state":"watching","files":212,"last":"\#(at(-0.02))"},
     {"id":"s2","name":"Reports","server":"db-01","local":"/Users/you/Reports","remote":"/var/reports","from":"remote","keep":true,"no_delete":true,"state":"copying","progress":0.4,"files":1840,"last":"\#(at(-0.001))"},
     {"id":"s3","name":"Pictures","server":"web-02","local":"/Users/you/Pictures/shop","remote":"/srv/shop/img","from":"local","keep":false,"no_delete":false,"state":"held","held":318,"held_why":"That is more than half of the folder","files":290,"last":"\#(at(-1.5))"}]
    """#)
    let backups: Feature.Backups = decoded(#"{"backups":[{"file":"/Users/you/Fleet/fleet-2026-12-26.tar.gz","created":"\#(at(-12.5))","bytes":48000000}],"schedule":{"every":"day","keep":7}}"#)
    let notices: Feature.Notices = decoded(#"{"targets":[{"id":"n1","kind":"slack","shown":"\u0023ops on Slack","events":["offline","job-failed"]}],"events":[{"id":"offline","title":"A server stops answering"},{"id":"online","title":"It answers again"},{"id":"job-failed","title":"A job fails"},{"id":"destructive","title":"Something is deleted or restarted"},{"id":"drift","title":"A configuration file changed"},{"id":"alert","title":"A reading is too high"}]}"#)
    let limits: Feature.Limits = decoded(#"{"cpu":{"warning":90,"critical":95},"memory":{"warning":85,"critical":95},"disk":{"warning":85,"critical":95},"repeat_hours":6}"#)
    let agents: Feature.Agents = decoded(#"{"version":"v3.0.0","agents":[{"server":"web-01","state":"current","version":"v3.0.0"},{"server":"backup-02","state":"old","version":"v2.7.0"}]}"#)
    let rounds: Feature.AgentRounds = decoded(#"{"enabled":true,"updates":true,"running":false,"last":{"at":"\#(at(-9))","updated":2,"current":9,"failed":0,"left":0,"failed_on":[]}}"#)
    let enrolling: Feature.Enrolling = decoded(#"{"servers":[],"listening":true,"port":9443,"addresses":["192.168.1.20","fleet.example.com"]}"#)
    func enrollment(_ name: String, _ address: String) -> Feature.Enrollment {
        let known: [String: String] = ["server": name, "code": "K7QF-2M9D-XH4T-8RWC", "controller": "\(address):9443", "fingerprint": "SHA256:uGgBGiGYYd0xg0FSIkaXqG7pZ2n3Wf0cVtRkq4mYb1E", "until": Self.at(24),
                                       "by_hand": "sudo fleet-agent reverse", "line": "f=$(mktemp) && echo H4sIAAAAAAAA | base64 -d | gzip -d >\"$f\" && $(command -v sudo) sh \"$f\"; rm -f \"$f\""]
        return Self.decoded(String(decoding: (try? JSONEncoder().encode(known)) ?? Data(), as: UTF8.self))
    }
    let helpers: [Feature.Helper] = decoded(#"""
    [{"id":"claude","name":"Claude Code","found":true,"state":"current","files":[]},{"id":"codex","name":"Codex","found":true,"state":"none","files":[]},{"id":"agents","name":"Programs that read AGENTS.md","found":false,"state":"none","files":[]}]
    """#)
    let template: Feature.TemplateText = decoded(#"{"name":"web","description":"Web server basics","services":[{"name":"nginx","critical":true},{"name":"php-fpm","critical":false}],"ports":[80,443],"rules":["allow from 10.0.0.0/8 to any port 22"],"firewall":true}"#)
    let settings: [Feature.Setting] = decoded(#"""
    [{"key":"metrics-interval","section":"Servers","title":"Measure servers","help":"How often Fleet asks each one how busy it is","kind":"choice","value":"1m","default":"1m","choices":[{"value":"30s","title":"Every 30 seconds"},{"value":"1m","title":"Every minute"},{"value":"5m","title":"Every 5 minutes"}],"restart":true},
     {"key":"session-grace","section":"Servers","title":"Keep a terminal after the connection breaks","help":"So that what runs in it goes on, and you find it again","kind":"choice","value":"1h","default":"1h","choices":[{"value":"0s","title":"No"},{"value":"1h","title":"For an hour"},{"value":"24h","title":"For a day"}]},
     {"key":"edit-backups","section":"Files","title":"Earlier versions of files you edit","help":"This many stay beside each file on the server","kind":"number","value":3,"default":3,"min":0,"max":100},
     {"key":"edit-require-hash","section":"Files","title":"Programs must say which version they change","help":"So that none overwrites what somebody has changed meanwhile","kind":"switch","value":false,"default":false},
     {"key":"listen-address","section":"This computer","title":"Where servers that call home reach Fleet","help":"An address and a port of this computer","kind":"text","value":"0.0.0.0:9443","default":"127.0.0.1:9443","restart":true},
     {"key":"app.enabled","section":"This computer","title":"Apps may connect","help":"Without it this app cannot be used any more","kind":"switch","value":true,"default":true,"warning":"This app cannot connect any more then"}]
    """#)
}
