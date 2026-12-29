// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

/// <summary>The features of the made-up fleet, as the daemon would tell them.</summary>
internal static partial class DemoFeatures
{
    private static T Read<T>(string json, System.Text.Json.Serialization.Metadata.JsonTypeInfo<T> type) => System.Text.Json.JsonSerializer.Deserialize(json, type)!;
    private static string At(double hours) => Demo.Now.AddHours(hours).ToString("o", System.Globalization.CultureInfo.InvariantCulture);
    /// <summary>The next time the clock shows this.</summary>
    private static string Next(int hour, int minute, int days)
    {
        var at = new DateTimeOffset(DateTime.Today.AddDays(days).AddHours(hour).AddMinutes(minute));
        return (at > Demo.Now.AddDays(days) ? at : at.AddDays(1)).ToString("o", System.Globalization.CultureInfo.InvariantCulture);
    }

    public static readonly Feature.Glance Glance = Read($$$"""
        {"tunnels":{"open":3,"first":{"name":"Shop website","server":"web-01","port":80,"local_port":8080}},"schedules":{"total":4,"next":{"name":"sales-report","server":"web-01","at":"{{{Next(0, 0, 0)}}}"}},
        "jobs":{"running":1,"failed_today":0},"files":{"moving":1,"syncs":1},"secrets":{"total":4,"oldest":"{{{At(-9000)}}}"},"tokens":{"total":4},"templates":{"total":2},"scripts":{"total":3},
        "rules":{"never":3,"ask":2,"hide":2},"keys":{"algorithm":"ml-dsa-87","post_quantum":true,"since":"{{{At(-96)}}}"},"backup":{"last":"{{{At(-12.5)}}}","bytes":48000000},"notify":{"targets":1},
        "health":{"ok":10,"problems":2,"as_of":"{{{At(-0.1)}}}"},"drift":{"servers":8,"changed":2,"as_of":"{{{At(-0.2)}}}"}}
        """, FeatureJson.Default.Glance);

    public static readonly IReadOnlyList<Feature.Now> Now = Read($$$"""
        {"items":[{"id":"c1","kind":"transfer","title":"Copying assets","state":"running","server":"web-01","detail":"build-01 to web-01","progress":0.63,"started":"{{{At(-0.01)}}}"},
        {"id":"web-02-1","kind":"guard","title":"New firewall rules","state":"waiting","server":"web-02","until":"{{{At(0.0756)}}}","started":"{{{At(-0.008)}}}"},
        {"id":"7","kind":"job","title":"Import the catalog","state":"running","server":"queue-01","started":"{{{At(-0.3)}}}"}]}
        """, FeatureJson.Default.NowList).Items!;

    public static readonly IReadOnlyList<Feature.Tunnel> Tunnels = Read($$$"""
        {"tunnels":[{"id":"t1","name":"Shop website","server":"web-01","host":"127.0.0.1","port":80,"local_port":8080,"state":"open","since":"{{{At(-2)}}}","keep":true,"connections":2,"sent":120400,"received":8812000},
        {"id":"t2","name":"Build reports","server":"build-01","host":"127.0.0.1","port":3000,"local_port":9090,"state":"open","since":"{{{At(-0.6)}}}","keep":false,"connections":0,"sent":4100,"received":92000},
        {"id":"t3","name":"Cache","server":"cache-01","host":"127.0.0.1","port":6379,"local_port":6380,"state":"open","since":"{{{At(-26)}}}","keep":true,"connections":1,"sent":880000,"received":1200000},
        {"id":"t4","name":"Old database","server":"backup-01","host":"127.0.0.1","port":5432,"local_port":15432,"state":"failed","error":"Server unreachable, tries again in 40 s"}]}
        """, FeatureJson.Default.TunnelList).Tunnels!;

    public static readonly Feature.PortsReport Ports = Read($$$"""
        {"firewall":{"enabled":true,"kind":"ufw"},"as_of":"2026-12-26T10:00:00Z","rules":["ufw allow 22/tcp","ufw allow 2222/tcp","ufw allow from 10.0.0.0/8 to any port 5432 proto tcp"],
        "ports":[{"port":22,"protocol":"tcp","open":true,"listening":true,"program":"sshd","name":"Remote login","from":"anywhere"},{"port":2222,"protocol":"tcp","open":true,"listening":true,"program":"fleet-agent","name":"Fleet agent","from":"anywhere","yours":true},
        {"port":5432,"protocol":"tcp","open":true,"listening":true,"program":"postgres","name":"PostgreSQL","from":"10.0.0.0/8"},{"port":6432,"protocol":"tcp","open":false,"listening":true,"program":"pgbouncer","name":"PgBouncer"},
        {"port":9100,"protocol":"tcp","open":false,"listening":true,"program":"node_exporter","name":"node_exporter","local":true,"address":"127.0.0.1","web":true}]}
        """, FeatureJson.Default.PortsReport);

    /// <summary>The same page of a web server.</summary>
    private static readonly Feature.PortsReport WebPorts = Read($$$"""
        {"firewall":{"enabled":true,"kind":"ufw"},"as_of":"2026-12-26T10:00:00Z","rules":["ufw allow 22/tcp","ufw allow 443/tcp","ufw allow 2222/tcp"],
        "ports":[{"port":22,"protocol":"tcp","open":true,"listening":true,"program":"sshd","name":"Remote login","from":"anywhere"},{"port":443,"protocol":"tcp","open":true,"listening":true,"program":"nginx","name":"Web server","from":"anywhere"},
        {"port":2222,"protocol":"tcp","open":true,"listening":true,"program":"fleet-agent","name":"Fleet agent","from":"anywhere","yours":true},{"port":8080,"protocol":"tcp","open":false,"listening":true,"program":"shop","name":"The shop","web":true},
        {"port":9100,"protocol":"tcp","open":false,"listening":true,"program":"node_exporter","name":"node_exporter","local":true,"address":"127.0.0.1","web":true}]}
        """, FeatureJson.Default.PortsReport);

    public static Feature.PortsReport PortsOf(string server) => server.StartsWith("web", StringComparison.Ordinal) ? WebPorts : Ports;

    public static readonly IReadOnlyList<Feature.Listener> Listeners = Read($$$"""
        {"services":[{"port":5432,"name":"PostgreSQL","program":"postgres"},{"port":6432,"name":"PgBouncer","program":"pgbouncer"},{"port":9100,"name":"node_exporter","program":"node_exporter","web":true}]}
        """, FeatureJson.Default.ListenerList).Services!;

    public static readonly Feature.ScheduleList Schedules = Read($$$"""
        {"schedules":[{"server":"web-01","name":"sales-report","schedule":"0 0 * * *","command":"/srv/shop/report.sh","words":"Every day at midnight","next":["{{{Next(0, 0, 0)}}}"],"managed":true},
        {"server":"db-01","name":"backup-database","schedule":"0 2 * * *","command":"/usr/local/bin/backup-postgres --all","words":"Every day at 02:00","next":["{{{Next(2, 0, 0)}}}","{{{Next(2, 0, 1)}}}"],"managed":true},
        {"server":"web-01","name":"renew-certificates","schedule":"0 3 * * *","command":"certbot renew -q","words":"Every day at 03:00","next":["{{{Next(3, 0, 0)}}}"],"managed":true},
        {"server":"backup-02","name":"clean-up","schedule":"30 4 * * 0","command":"find /backup -mtime +30 -delete","words":"Every Sunday at 04:30","next":["{{{Next(4, 30, 0)}}}"],"managed":true}],
        "servers":[{"server":"db-01","as_of":"{{{At(-0.1)}}}"}],"refreshing":false}
        """, FeatureJson.Default.ScheduleList);

    public static readonly IReadOnlyList<Feature.BackgroundJob> Jobs = Read($$$"""
        {"jobs":[{"id":7,"name":"Import the catalog","server":"queue-01","command":"/srv/shop/import.sh --all","status":"running","exit_code":0,"started":"{{{At(-0.3)}}}"},
        {"id":6,"name":"Rebuild the search index","server":"db-01","command":"reindexdb shop","status":"done","exit_code":0,"started":"{{{At(-5)}}}","finished":"{{{At(-4.6)}}}"},
        {"id":5,"name":"backup-database","server":"db-01","command":"/usr/local/bin/backup-postgres --all","status":"done","exit_code":0,"started":"{{{At(-12.6833)}}}","finished":"{{{At(-12.3833)}}}"},
        {"id":4,"name":"backup-database","server":"db-01","command":"/usr/local/bin/backup-postgres --all","status":"done","exit_code":0,"started":"{{{At(-36.6833)}}}","finished":"{{{At(-36.4)}}}"},
        {"id":3,"name":"backup-database","server":"db-01","command":"/usr/local/bin/backup-postgres --all","status":"done","exit_code":0,"started":"{{{At(-60.6833)}}}","finished":"{{{At(-60.4)}}}"},
        {"id":2,"name":"sales-report","server":"web-01","command":"/srv/shop/report.sh","status":"done","exit_code":0,"started":"{{{At(-14.6833)}}}","finished":"{{{At(-14.6719)}}}"},
        {"id":1,"name":"renew-certificates","server":"web-01","command":"certbot renew -q","status":"done","exit_code":0,"started":"{{{At(-11.6833)}}}","finished":"{{{At(-11.6821)}}}"},
        {"id":0,"name":"clean-up","server":"backup-02","command":"find /backup -mtime +30 -delete","status":"failed","exit_code":1,"started":"{{{At(-10.1833)}}}","finished":"{{{At(-10.18)}}}"}]}
        """, FeatureJson.Default.BackgroundJobList).Jobs!;

    public static readonly IReadOnlyList<Feature.Guard> Guards = Read($$$"""
        {"guards":[{"id":"web-02-1","title":"New firewall rules","server":"web-02","state":"waiting","command":"ufw allow from 10.0.0.0/8 to any port 22","undo":"ufw delete allow from 10.0.0.0/8 to any port 22","until":"{{{At(0.0756)}}}","created":"{{{At(-0.008)}}}"}]}
        """, FeatureJson.Default.GuardList).Guards!;

    public static readonly IReadOnlyList<Feature.Secret> Secrets = Read($$$"""
        {"secrets":[{"name":"shop-password","created":"{{{At(-300)}}}","used_by":[{"kind":"playbook","name":"Release the shop"}]},{"name":"release-key","created":"{{{At(-9000)}}}","used_by":[{"kind":"token","name":"Release pipeline"}]},
        {"name":"mail-account","created":"{{{At(-2000)}}}"},{"name":"db-password","created":"{{{At(-700)}}}","used_by":[{"kind":"playbook","name":"Set up a web server"}]}]}
        """, FeatureJson.Default.SecretsList).Secrets!;

    public static readonly IReadOnlyList<Feature.Token> Tokens = Read($$$"""
        {"tokens":[{"prefix":"a1b2c3d4","name":"Build assistant","kind":"agent","servers":["build-01"],"allow_commands":["logs","service"],"read_only_default":true,"created":"{{{At(-400)}}}","expires":"{{{At(170)}}}","use":{"count":41,"last":"{{{At(-0.07)}}}"}},
        {"prefix":"b2c3d4e5","name":"Mira","kind":"person","groups":["env=staging"],"destructive_allowed":true,"created":"{{{At(-900)}}}","expires":"{{{At(1100)}}}","use":{"count":12,"last":"{{{At(-3)}}}"}},
        {"prefix":"c3d4e5f6","name":"Release pipeline","kind":"script","servers":["web-01","web-02","web-03"],"allow_commands":["exec","run","service"],"read_only_default":true,"destructive_allowed":true,"allow_secrets":["release-key"],"created":"{{{At(-2000)}}}","expires":"{{{At(1500)}}}","use":{"count":208,"last":"{{{At(-3.1)}}}"}},
        {"prefix":"d4e5f6a7","name":"Nightly checks","kind":"script","allow_commands":["health"],"read_only_default":true,"created":"{{{At(-3000)}}}","use":{"count":125,"last":"{{{At(-11)}}}"}}]}
        """, FeatureJson.Default.TokenList).Tokens!;

    public static readonly Feature.Rules Rules = Read($$$"""
        {"never":["rm -rf /","mkfs","dd if=.* of=/dev/"],"ask":["reboot","systemctl stop"],"hide":["password=\\S+","api[_-]?key\\S*"],"hide_usual":true}
        """, FeatureJson.Default.Rules);

    public static readonly Feature.KeyReport Keys = Read($$$"""
        {"keys":[{"algorithm":"mldsa44-ed25519","fingerprint":"SHA256:Zk3pT1vQx8mWc2LrB7nYd4HsJ0aEuGfKiPo6RtNq9fQ","role":"sign-in","post_quantum":true,"current":true,"since":"{{{At(-96)}}}"}],
        "servers":[{"server":"backup-01","state":"old"},{"server":"backup-02","state":"current"},{"server":"build-01","state":"current"},{"server":"cache-01","state":"current"},{"server":"db-01","state":"current"},{"server":"queue-01","state":"current"},
        {"server":"stage-01","state":"current"},{"server":"stage-02","state":"current"},{"server":"stage-win","state":"own"},{"server":"web-01","state":"current"},{"server":"web-02","state":"current"},{"server":"web-03","state":"current"}]}
        """, FeatureJson.Default.KeyReport);

    public static readonly IReadOnlyList<Feature.LogEntry> LogEntries = Read($$$"""
        {"entries":[{"id":"9","at":"{{{At(-0.0744)}}}","who":"token:Build assistant","action":"Read a log","kind":"exec","server":"build-01","target":"build-01/runner","detail":"unit=runner lines=200"},
        {"id":"8","at":"{{{At(-0.0833)}}}","who":"token:deploy","action":"Asked to run a command","kind":"exec","server":"web-03","target":"web-03","detail":"command=\"apt-mark unhold nginx && apt-get install -y nginx=1.30.2-1\" waits for a yes"},
        {"id":"7","at":"{{{At(-2.8)}}}","who":"you (app)","action":"Ran a playbook","kind":"playbook","target":"patch-debian.yml","detail":"servers=4 failed=1"},
        {"id":"6","at":"{{{At(-3)}}}","who":"token:Mira","action":"Restarted a service","kind":"service","server":"stage-01","target":"stage-01/nginx"},
        {"id":"5","at":"{{{At(-3.1)}}}","who":"token:Release pipeline","action":"Ran a command","kind":"exec","server":"web-01","target":"web-01","detail":"command=\"systemctl reload nginx\" exit=0"},
        {"id":"4","at":"{{{At(-8.6)}}}","who":"you (app)","action":"Released a version","kind":"deploy","target":"shop 4.12","detail":"web-01, web-02, web-03"},
        {"id":"3","at":"{{{At(-20.5)}}}","who":"you","action":"Changed a rule","kind":"config","target":"cmd-policy","detail":"ask += \"systemctl stop\""},
        {"id":"2","at":"{{{At(-21)}}}","who":"you (app)","action":"Sent a file","kind":"transfer","server":"web-02","target":"web-02:/etc/nginx/conf.d/shop.conf"},
        {"id":"1","at":"{{{At(-96)}}}","who":"you","action":"Made a new key","kind":"access","target":"all servers","detail":"algorithm=mldsa44-ed25519 servers=11 partial=1"}]}
        """, FeatureJson.Default.LogEntries).Entries!;

    public static readonly IReadOnlyList<Feature.LogEntry> Activity = Read($$$"""
        {"entries":[{"id":"a1","at":"{{{At(-0.066)}}}","who":"Build assistant","action":"logs nginx","server":"build-01"},
        {"id":"a2","at":"{{{At(-0.083)}}}","who":"Build assistant","action":"service list","server":"build-01"},
        {"id":"a3","at":"{{{At(-1.65)}}}","who":"Build assistant","action":"logs runner","server":"build-01"}]}
        """, FeatureJson.Default.LogEntries).Entries!;

    public static readonly Feature.HealthReport Health = Read($$$"""
        {"servers":[{"server":"db-01","state":"problem","as_of":"{{{At(-0.1)}}}","checks":[{"id":"disk","state":"problem","title":"The disk is nearly full","detail":"91% of 160 GB","fix":{"task":"disk-space"}},{"id":"swap","state":"problem","title":"There is no swap","detail":"If the memory runs out, programs are stopped"},
        {"id":"load","state":"ok","title":"The processor keeps up"},{"id":"clock","state":"ok","title":"The clock is right"},{"id":"restart","state":"ok","title":"No restart is due"},{"id":"agent","state":"ok","title":"The agent is up to date"}]},
        {"server":"backup-01","state":"unknown","checks":[],"error":"No answer"}],"refreshing":false}
        """, FeatureJson.Default.HealthReport);

    public static readonly Feature.WatchReport Watched = Read($$$"""
        {"servers":[{"server":"web-01","captured":"{{{At(-300)}}}","checked":"{{{At(-0.2)}}}","files":[{"path":"/etc/nginx/conf.d/shop.conf","state":"changed","seen":"{{{At(-17.6)}}}","changes":["everybody may write to it now (0666, before 0644)"]},{"path":"/etc/nginx/sites-enabled/shop","state":"unchanged","link":"/etc/nginx/sites-available/shop"},{"path":"/etc/ssh/sshd_config","state":"unchanged","content_only":true},{"path":"/etc/fstab","state":"unchanged"}]},
        {"server":"web-02","captured":"{{{At(-300)}}}","checked":"{{{At(-0.2)}}}","files":[{"path":"/etc/nginx/nginx.conf","state":"changed","seen":"{{{At(-20)}}}"}]}]}
        """, FeatureJson.Default.WatchReport);

    public static readonly Feature.FileDiff Difference = Read($$$"""
        {"path":"/etc/nginx/conf.d/shop.conf","state":"changed","diff":"--- before\n+++ now\n@@ -8,7 +8,8 @@\n server {\n     listen 443 ssl;\n     server_name shop.example.com;\n-    client_max_body_size 8m;\n+    client_max_body_size 64m;\n+    proxy_read_timeout 120s;\n     location / {\n         proxy_pass http://127.0.0.1:3000;\n     }\n"}
        """, FeatureJson.Default.FileDiff);

    public static readonly IReadOnlyList<Feature.Machine> Machines = Read($$$"""
        {"servers":[{"server":"db-01","os":"Debian GNU/Linux","os_version":"13","arch":"x86_64","cpu_count":16,"memory_bytes":68719476736,"disk_bytes":160000000000,"disk_used_bytes":146000000000,"private_ips":["10.0.4.11"],"agent_version":"v3.0.0"},
        {"server":"web-01","os":"Ubuntu","os_version":"26.04","arch":"x86_64","cpu_count":8,"memory_bytes":17179869184,"disk_bytes":80000000000,"public_ips":["203.0.113.21"],"private_ips":["10.0.4.21"],"agent_version":"v3.0.0"},
        {"server":"web-02","os":"Ubuntu","os_version":"26.04","arch":"x86_64","cpu_count":8,"memory_bytes":17179869184,"disk_bytes":80000000000,"public_ips":["203.0.113.22"],"private_ips":["10.0.4.22"],"agent_version":"v3.0.0"},
        {"server":"web-03","os":"Ubuntu","os_version":"26.04","arch":"x86_64","cpu_count":8,"memory_bytes":17179869184,"disk_bytes":80000000000,"public_ips":["203.0.113.23"],"private_ips":["10.0.4.23"],"agent_version":"v3.0.0"},
        {"server":"queue-01","os":"Debian GNU/Linux","os_version":"13","arch":"aarch64","cpu_count":4,"memory_bytes":8589934592,"disk_bytes":40000000000,"private_ips":["10.0.4.31"],"agent_version":"v3.0.0"},
        {"server":"build-01","os":"Fedora Linux","os_version":"44","arch":"x86_64","cpu_count":32,"memory_bytes":137438953472,"disk_bytes":1000000000000,"private_ips":["10.0.4.41"],"agent_version":"v3.0.0"},
        {"server":"stage-win","os":"Windows Server","os_version":"2025","arch":"x86_64","cpu_count":4,"memory_bytes":17179869184,"disk_bytes":128000000000,"private_ips":["10.0.5.13"],"agent_version":"v3.0.0"}]}
        """, FeatureJson.Default.MachineList).Servers!;

    public static readonly Feature.FolderDiff Folders = Read($$$"""
        {"only_a":[{"path":"img/new","folder":true,"files":12,"bytes":480000}],"only_b":[{"path":"old.html","bytes":812}],"different":[{"path":"index.html","bytes_a":2048,"bytes_b":1990},{"path":"css/site.css","bytes_a":9120,"bytes_b":9120}],
        "same":[{"path":"robots.txt","bytes":64},{"path":"favicon.ico","bytes":4286}],"unsure":[],"counts":{"only_a":1,"only_b":1,"different":2,"same":2,"unsure":0},"more":false,"skipped":0}
        """, FeatureJson.Default.FolderDiff);

    public static readonly IReadOnlyList<Feature.Sync> Syncs = Read($$$"""
        {"syncs":[{"id":"s1","name":"site","server":"web-01","local":"C:\\Users\\ada\\site","remote":"/srv/site","from":"local","keep":true,"no_delete":false,"state":"watching","files":212,"last":"{{{At(-0.02)}}}"},
        {"id":"s2","name":"Reports","server":"db-01","local":"C:\\Users\\ada\\Reports","remote":"/var/reports","from":"remote","keep":true,"no_delete":true,"state":"copying","progress":0.4,"files":1840,"last":"{{{At(-0.001)}}}"},
        {"id":"s3","name":"Pictures","server":"web-02","local":"C:\\Users\\ada\\Pictures\\shop","remote":"/srv/shop/img","from":"local","keep":false,"no_delete":false,"state":"held","held":318,"held_why":"That is more than half of the folder","files":290,"last":"{{{At(-1.5)}}}"}]}
        """, FeatureJson.Default.SyncList).Syncs!;

}
