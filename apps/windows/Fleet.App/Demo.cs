// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

/// <summary>A made-up fleet, for screenshots and for trying the app without servers (started with --demo).</summary>
internal static class Demo
{
    /// <summary>A curve that looks like a real reading and is the same every time.</summary>
    public static double[] Wave(ulong seed, double middle, double swing, int count = 60, params (int From, int To, double Load)[] bursts)
    {
        var state = unchecked(seed * 0x9E37_79B9_7F4A_7C15) | 1;
        double Next()
        {
            unchecked { state ^= state << 13; state ^= state >> 7; state ^= state << 17; }
            return state % 10_000 / 5_000.0 - 1;
        }
        var value = middle;
        var wave = new double[count];
        for (var i = 0; i < count; i++)
        {
            value += (middle - value) * 0.35 + Next() * swing;
            var burst = Array.FindIndex(bursts, b => i >= b.From && i < b.To);
            wave[i] = Math.Clamp(burst < 0 ? value : bursts[burst].Load + Next() * 0.04, 0.02, 0.99);
        }
        return wave;
    }

    public static readonly DateTimeOffset Now = new(DateTime.Today.AddHours(14).AddMinutes(41));
    private static DateTimeOffset At(int hour, int minute) => new(DateTime.Today.AddHours(hour).AddMinutes(minute));

    public static readonly IReadOnlyList<Server> Servers = [.. new Server[]
    {
        new("db-01", "Production", "Debian 13", "PostgreSQL", Health.Attention, 0.42, 0.78, 0.91, "48 days", Wave(4, 0.44, 0.08, 60, (27, 31, 0.86), (38, 46, 0.7)), Os: "linux"),
        new("web-01", "Production", "Ubuntu 26.04", "Shop", Health.Ok, 0.38, 0.52, 0.41, "18 days", Wave(1, 0.36, 0.08), Os: "linux"),
        new("web-02", "Production", "Ubuntu 26.04", "Shop", Health.Ok, 0.35, 0.49, 0.40, "18 days", Wave(2, 0.34, 0.08), Os: "linux"),
        new("web-03", "Production", "Ubuntu 26.04", "Shop", Health.Ok, 0.41, 0.55, 0.43, "12 days", Wave(3, 0.40, 0.09), Os: "linux"),
        new("queue-01", "Production", "Debian 13", "6 workers", Health.Ok, 0.64, 0.61, 0.28, "31 days", Wave(5, 0.6, 0.1), Os: "linux"),
        new("cache-01", "Production", "Debian 13", "Redis", Health.Ok, 0.12, 0.35, 0.23, "47 days", Wave(6, 0.12, 0.04), Os: "linux"),
        new("build-01", GroupTag.Without, "Fedora 44", "Release 4.12", Health.Ok, 0.88, 0.44, 0.58, "9 days", Wave(7, 0.2, 0.06, 60, (50, 60, 0.88)), Os: "linux"),
        new("stage-01", "Staging", "Ubuntu 26.04", "", Health.Ok, 0.06, 0.21, 0.33, "18 days", [], Os: "linux"),
        new("stage-02", "Staging", "Ubuntu 26.04", "", Health.Ok, 0.07, 0.22, 0.35, "18 days", [], Os: "linux"),
        new("stage-win", "Staging", "Windows Server 2025", "IIS", Health.Ok, 0.18, 0.48, 0.37, "5 days", [], Os: "windows"),
        new("backup-01", "Storage", "Debian 13", "No answer", Health.Offline, null, null, null, "–", [], Os: "linux"),
        new("backup-02", "Storage", "Debian 13", "", Health.Ok, 0.08, 0.26, 0.64, "31 days", [], Os: "linux"),
    }.Select(s => s with { UpFor = s.Uptime.Split(' ') is [var days, _] ? double.Parse(days, System.Globalization.CultureInfo.InvariantCulture) * 86400 : null, Tags = Labels(s) })];

    private static TagSet Labels(Server server) => server.Group switch { GroupTag.Without => [], "Production" => new() { ["env"] = "prod" }, "Staging" => new() { ["env"] = "staging" }, var name => new() { ["group"] = name } };

    /// <summary>Somebody whose build server may be busy.</summary>
    public static readonly Limits Limits = Limits.Usual with { Cpu = new(90, 95) };

    private static List<double?> Course(params IEnumerable<double?>[] parts) => [.. parts.SelectMany(p => p)];
    private static IEnumerable<double?> Known(IEnumerable<double> values) => values.Select(v => (double?)v);

    public static readonly IReadOnlyList<Insight> Insights =
    [
        new("disk", "db-01", InsightKind.DiskFull, "db-01 will be full in about 3 days", "/var/log/postgresql grew by 62 GB since Monday", [], [new("open-files", "Open folder"), new("later", "Snooze")]),
        new("quiet", "backup-01", InsightKind.Offline, "backup-01 stopped answering", "Restarted by patch-debian.yml two minutes before", [], [new("reconnect", "Reconnect"), new("history", "Timeline")]),
    ];

    public static readonly Past Past = MakePast();

    private static Past MakePast()
    {
        const int steps = 48;
        static List<double?> Line(ulong seed, double middle, double swing, params (int, int, double)[] bursts) => [.. Known(Wave(seed, middle, swing, steps, bursts))];
        static LoadRow Row(string name, ulong seed, double middle, double swing, params (int, int, double)[] bursts)
        {
            var server = Servers.First(s => s.Name == name);
            // The disk of db-01 fills up since this morning.
            var disk = name == "db-01" ? Course(Line(9, 0.60, 0.002)[..30], Enumerable.Range(1, 18).Select(i => (double?)(0.60 + i * 0.0172))) : Line(seed + 20, server.Disk ?? 0.4, 0.002);
            return new(name, Line(seed, middle, swing, bursts)) { Memory = Line(seed + 40, server.Memory ?? 0.4, 0.012), Disk = disk };
        }
        List<double?> silent = Line(11, 0.08, 0.02, (22, 25, 0.62));
        for (var i = 42; i < steps; i++) silent[i] = null;
        return new Past(Now.AddDays(-1), Now,
            [
                Row("db-01", 4, 0.42, 0.05, (24, 28, 0.78), (35, 42, 0.68)), Row("web-01", 1, 0.36, 0.05), Row("web-02", 2, 0.33, 0.05), Row("web-03", 3, 0.39, 0.06), Row("queue-01", 5, 0.58, 0.08), Row("cache-01", 6, 0.11, 0.03),
                Row("build-01", 7, 0.13, 0.04, (41, 48, 0.87)), Row("stage-01", 8, 0.06, 0.02), Row("stage-02", 10, 0.06, 0.02, (26, 28, 0.55)), Row("stage-win", 12, 0.17, 0.04), new("backup-01", silent), Row("backup-02", 13, 0.08, 0.02, (22, 25, 0.68)),
            ],
            [
                .. new[] { "web-01", "web-02", "web-03" }.Select(s => new Activity(At(6, 5), ActivityKind.Deploy, s, "Release 4.12", "")),
                new(At(9, 10), ActivityKind.Alert, "db-01", "The disk is nearly full", "86% in use"),
                .. new[] { "db-01", "queue-01", "cache-01", "backup-01" }.Select(s => new Activity(At(11, 41), ActivityKind.Playbook, s, "Playbook started", "patch-debian.yml")),
                new(At(11, 50), ActivityKind.Reboot, "backup-01", "Restarted for a new kernel", ""),
                new(At(11, 52), ActivityKind.Offline, "backup-01", "Lost the connection", ""),
                new(At(11, 57), ActivityKind.Playbook, "db-01", "Playbook failed", "patch-debian.yml"),
                new(At(13, 58), ActivityKind.Alert, "db-01", "node-exporter failed", ""),
                new(At(14, 17), ActivityKind.Reboot, "cache-01", "Restarted", ""),
            ]);
    }

    private static OfferParam Param(string id, string title, string kind, params (string Id, string Title)[] choices) =>
        new() { Id = id, Title = title, Kind = kind, Optional = id == "name", Choices = [.. choices.Select(c => new OfferChoice { Id = c.Id, Title = c.Title })] };

    public static readonly IReadOnlyList<Offer> Offers =
    [
        new() { Id = "check-updates", Title = "Look for updates" },
        new() { Id = "install-updates", Title = "Install updates", Confirm = "Services may restart while updates are installed. Once it has begun on a server, it cannot be stopped." },
        new() { Id = "restart", Title = "Restart", About = "Restarts the whole computer and waits until it is back.", Confirm = "Everything that runs on the server stops until it is back." },
        new() { Id = "service", Title = "Start or stop a service", About = "Starts, stops or restarts one service.", Systems = ["linux"], Params = [Param("unit", "Service", "service"), Param("action", "Do", "choice", ("start", "Start"), ("stop", "Stop"), ("restart", "Restart"))] },
        new() { Id = "compare", Title = "Compare", Params = [Param("what", "What", "choice", ("system", "System"), ("kernel", "Kernel"), ("timezone", "Time zone"), ("agent", "Fleet agent"), ("package", "Program")), Param("name", "Name", "text")] },
        new() { Id = "disk-space", Title = "Measure the folders" },
        new() { Id = "open-port", Title = "Open a port", About = "Lets others reach a port of the server.", Systems = ["linux"], Params = [Param("port", "Port", "port")] },
        new() { Id = "close-port", Title = "Close a port", Confirm = "What listens on this port can no longer be reached from outside.", Systems = ["linux"], Params = [Param("port", "Port", "port")] },
    ];

    public static readonly IReadOnlyList<JobRun> Jobs = MakeJobs();

    private static IReadOnlyList<JobRun> MakeJobs()
    {
        static JobResult Result(string server, string state, string? summary, JobValue? value = null) => new() { Server = server, StateName = state, Summary = summary, Value = value };
        static JobResult Updates(string server, int count, int security = 0, bool restart = false, params string[] names) =>
            Result(server, "done", count == 0 ? "Up to date" : $"{count} updates", new() { Count = count, Security = security, RestartNeeded = restart, Names = [.. names] });
        static JobResult With(JobResult result, params (string Name, string Version)[] packages) { result.Value!.Packages = [.. packages.Select(p => new Package { Name = p.Name, Version = p.Version })]; return result; }
        // One after the other: the first is done, the second at it, the rest waits.
        static JobRun Installing()
        {
            var run = Run("j4", "install-updates", 0.02, [], Result("web-01", "done", "Installed, answers again after 3 s"), Result("web-02", "running", "Installing 3 of 6"), Result("web-03", "pending", null), Result("db-01", "pending", null), Result("build-01", "pending", null));
            (run.AtOnce, run.Results[1].Progress) = (1, 0.5);
            return run;
        }
        static JobResult Version(string server, string text) => Result(server, "done", text, new() { Text = text });
        static JobRun Run(string id, string task, double hoursAgo, Dictionary<string, string> parameters, params JobResult[] results) =>
            new() { Id = id, Task = task, State = results.All(r => r.IsOver) ? "done" : "running", StartedAt = Now.AddHours(-hoursAgo), Params = parameters, Total = results.Length, Results = [.. results] };
        return
        [
            Installing(),
            Run("j3", "restart", 0.4, [], Result("cache-01", "done", "Back after 41 seconds")),
            Run("j2", "check-updates", 1.1, [],
                Updates("db-01", 23, 4, false, "openssl", "libssl3", "postgresql-18", "curl"), Updates("web-01", 6, 0, false, "nginx", "tzdata", "vim"), With(Updates("web-02", 6, 0, false, "nginx", "openssl", "tzdata"), ("nginx", "1.30.2"), ("openssl", "3.5.4"), ("tzdata", "2026c")),
                Updates("web-03", 31, 9, true, "nginx", "openssl", "linux-image"), Updates("queue-01", 0), Updates("cache-01", 0), Updates("build-01", 2, 0, false, "gcc", "make"),
                Updates("stage-01", 14, 2, false, "openssl", "curl", "git"), Updates("stage-02", 14, 2, false, "openssl", "curl", "git"), Updates("stage-win", 1, 1, true, "2026-12 Cumulative Update"), Updates("backup-02", 0)),
            Run("j1", "compare", 2.3, new() { ["what"] = "package", ["name"] = "nginx" }, Version("web-01", "1.30.2"), Version("web-02", "1.30.2"), Version("web-03", "1.28.0")),
            Run("j0", "disk-space", 3, [], Result("db-01", "done", "Measured", new()
            {
                Items = [.. new (string Path, long Megabytes)[] { ("/var/log/postgresql", 73_700), ("/var/lib/postgresql", 49_100), ("/var/backups", 9_200), ("/usr", 3_900), ("/var/cache/apt", 1_800), ("/home", 670) }
                    .Select(f => new JobItem { Path = f.Path, Bytes = f.Megabytes << 20, Folder = true })],
            })),
        ];
    }

    private static readonly Dictionary<string, ServerFacts> facts = [];

    /// <summary>What was read about a server.</summary>
    public static ServerFacts Facts(string server, Feature.ServerConnection? place)
    {
        if (facts.TryGetValue(server, out var known) && known.Detail?.Server.Address == (place?.Address ?? "")) return known;
        var lost = Servers.FirstOrDefault(s => s.Name == server) is { Health: Health.Offline };
        return facts[server] = new(Detail(server, place), Past.Rows.FirstOrDefault(r => r.Server == server), Past.From, Past.To, lost ? null : Services(server), lost ? "No answer" : null, Now);
    }

    /// <summary>Three hundred servers, some with very long names, to see that nothing breaks.</summary>
    public static IReadOnlyList<Server> Crowd() => [.. Enumerable.Range(0, 300).Select(i =>
    {
        var like = Servers[i % 10];
        return like with { Name = i == 3 ? "customer-portal-frontend-eu-central-1a-blue" : $"{like.Name[..like.Name.IndexOf('-')]}-{i + 1:000}", Group = new[] { "Production", "Staging", "Storage" }[i / 100], Tags = new[] { new TagSet { ["env"] = "prod" }, new TagSet { ["env"] = "staging" }, new TagSet { ["group"] = "Storage" } }[i / 100], Doing = i == 5 ? "Payment gateway with a very long description of its role" : like.Doing, Health = i == 0 ? Health.Attention : i is 77 or 140 ? Health.Offline : Health.Ok };
    })];

    /// <summary>Somebody has added it.</summary>
    private static bool IsNew(string server) => !Servers.Any(s => s.Name == server);

    /// <summary>Where each of them is, as the inventory has it, too.</summary>
    public static string Address(string server) => server switch
    {
        "db-01" => "10.0.4.11", "web-01" => "10.0.4.21", "web-02" => "10.0.4.22", "web-03" => "10.0.4.23", "queue-01" => "10.0.4.31", "cache-01" => "10.0.4.32", "build-01" => "10.0.4.41",
        "stage-01" => "10.0.5.11", "stage-02" => "10.0.5.12", "stage-win" => "10.0.5.13", "backup-01" => "10.0.6.11", "backup-02" => "10.0.6.12", _ => $"{server}.example.com",
    };

    /// <summary>What the page of a server shows about it.</summary>
    private static Api.ServerDetail Detail(string server, Feature.ServerConnection? place)
    {
        var address = place?.Address ?? "";
        if (IsNew(server)) return new() { Server = new() { Name = server, Address = address, AgentVersion = "3.0.0" }, Record = new() { OpenPorts = [22, place is { Port: > 0 and var port } ? port : 2222], Firewall = new() { Enabled = true } }, Metrics = new() { DiskUsedBytes = 5L << 30, DiskTotalBytes = 40L << 30 } };
        var windows = server == "stage-win";
        static Api.Event Event(double hoursAgo, string kind, string title, string detail) => new() { At = Now.AddHours(-hoursAgo), Kind = kind, Title = title, Detail = detail };
        return new Api.ServerDetail
        {
            Server = new() { Name = server, Address = address, AgentVersion = "3.0.0", Tags = new() { ["env"] = windows ? "staging" : "prod", ["role"] = windows ? "web" : "db" } },
            Record = new() { OpenPorts = windows ? [80, 443, 3389] : [22, 2222, 5432], Firewall = new() { Enabled = true } },
            Metrics = windows ? new() { DiskUsedBytes = 47L << 30, DiskTotalBytes = 127L << 30 } : new() { DiskUsedBytes = 146L << 30, DiskTotalBytes = 160L << 30 },
            Events =
            [
                Event(47, "service", "Restarted a service", windows ? "W3SVC" : "postgresql"), Event(3, "playbook", "Playbook started", "patch-debian.yml"), .. windows ? [] : new[] { Event(5.5, "alert", "The disk is nearly full", "86% in use") },
            ],
        };
    }

    public static readonly Ansible.Library Library = new()
    {
        Folders =
        [
            new Ansible.LibraryFolder
            {
                Path = "/a", Name = "ansible",
                Playbooks =
                [
                    Playbook("patch-debian.yml", "all", "failed", 3), Playbook("web.yml", "role_web", "succeeded", 5.4),
                    Playbook("users.yml", "all", "succeeded", 21), Playbook("backups.yml", "role_backup", "succeeded", 51),
                ],
            },
        ],
    };

    private static Ansible.Playbook Playbook(string name, string hosts, string state, double hours) => new()
    {
        Path = "/a/" + name, Name = name, Plays = [new Ansible.PlaybookPlay { Hosts = hosts }],
        LastRun = new Ansible.LastRun { Id = name, State = state, CreatedAt = Now.AddHours(-hours) },
    };

    public static readonly Ansible.Run Run = MakeRun();

    private static Ansible.Run MakeRun()
    {
        List<string> servers = ["db-01", "queue-01", "cache-01", "backup-01"];
        (string Name, string[] States)[] tasks =
        [
            ("Update the package lists", ["changed", "changed", "changed", "changed"]),
            ("Install all upgrades", ["changed", "changed", "changed", "changed"]),
            ("Restart changed services", ["changed", "changed", "ok", "ok"]),
            ("Restart for a new kernel", ["skipped", "skipped", "skipped", "changed"]),
            ("Wait until it answers", ["ok", "ok", "ok", "unreachable"]),
        ];
        return new Ansible.Run
        {
            Id = "demo", State = "failed", Playbook = "/a/patch-debian.yml", Name = "patch-debian.yml", Servers = servers, CreatedAt = Now.AddHours(-3),
            Recap = [.. servers.Select(s => new Ansible.Recap { Server = s, Status = s == "backup-01" ? "unreachable" : "changed", Changed = 3 })],
            Plays =
            [
                new Ansible.Play
                {
                    Id = 1,
                    Tasks = [.. tasks.Select((task, i) => new Ansible.PlayTask
                    {
                        Id = i + 2, Play = 1, Name = task.Name,
                        Results = [.. servers.Select((server, s) => new Ansible.TaskResult
                        {
                            Task = i + 2, Server = server, Status = task.States[s],
                            Message = task.States[s] == "unreachable" ? "No answer for 300 seconds. The server had just been restarted." : null,
                        })],
                    })],
                },
            ],
        };
    }

    /// <summary>The same run on another number of servers.</summary>
    public static Ansible.Run RunOn(int count)
    {
        List<string> servers = [.. Enumerable.Range(1, count).Select(i => $"web-{i:00}")];
        return new Ansible.Run
        {
            Id = $"on{count}", State = count == 1 ? "succeeded" : "failed", Playbook = "/a/patch-debian.yml", Name = "patch-debian.yml", Servers = servers, CreatedAt = Now.AddHours(-1), Check = count == 1,
            Recap = [.. servers.Select((s, i) => new Ansible.Recap { Server = s, Status = i == 4 ? "failed" : "changed", Changed = 2 })],
            Plays = [new Ansible.Play { Id = 1, Tasks = [.. Run.Tasks.Select((t, n) => new Ansible.PlayTask { Id = t.Id, Play = 1, Name = t.Name, Results = [.. servers.Select((s, i) => new Ansible.TaskResult { Task = t.Id, Server = s, Status = i == 4 && n == 2 ? "failed" : i == 4 && n > 2 ? "skipped" : (n + i) % 3 == 0 ? "ok" : "changed", Message = i == 4 && n == 2 ? "Job for nginx.service failed because the control process exited with error code." : null, DurationMs = 340 + n * 2100 + i * 90 })] })] }],
        };
    }

    /// <summary>What the playbook that waits below would run.</summary>
    public static readonly Ansible.Requested Requested = new()
    {
        Folder = @"C:\Users\you\.cenvero-fleet\data\ansible\runs\wait\requested",
        Playbook = "- hosts: web\n  become: true\n  serial: 1\n  tasks:\n    - name: Install all updates\n      ansible.builtin.apt:\n        upgrade: dist\n        update_cache: true\n    - name: Restart if it is needed\n      ansible.builtin.reboot:\n      when: restart_needed\n",
        Files = [new() { Path = "project/ansible.cfg", Bytes = 41 }, new() { Path = "project/roles/base/tasks/main.yml", Bytes = 512 }, new() { Path = "project/group_vars/all.yml", Bytes = 188 }],
    };

    public static readonly IReadOnlyList<Api.Approval> Approvals =
    [
        new() { Id = "1", Server = "web-03", Command = "apt-mark unhold nginx && apt-get install -y nginx=1.30.2-1", Status = "pending", Requested = DateTimeOffset.Now.AddMinutes(-5), RequestedBy = "token:deploy", Conditions = [new() { Label = "If it fails, this runs", Value = "systemctl restart nginx" }, new() { Label = "Stopped after", Value = "5 minutes" }] },
        new() { Id = "4", Server = "queue-01", Command = "systemctl reboot", Task = "restart", Status = "pending", Requested = DateTimeOffset.Now.AddMinutes(-12), RequestedBy = "token:deploy" },
        new()
        {
            Id = "5", Server = "(ansible)", Status = "pending", Requested = DateTimeOffset.Now.AddMinutes(-20), RequestedBy = "token:deploy", Ansible = new() { RunId = "wait", Playbook = "/a/patch-debian.yml" },
            Conditions =
            [
                new() { Label = "Servers", Value = "web-01, web-02, web-03" }, new() { Label = "Variable", Value = "release=4.12.1", Code = true },
                new() { Label = "Variable", Value = "allowed_keys=" + string.Join(',', Enumerable.Range(1, 24).Select(i => $"deploy-{i:00}@build-01:/srv/keys/shop/{i:00}.pub")), Code = true },
                new() { Label = "Option -e", Value = "restart_services=true", Code = true },
            ],
        },
        new() { Id = "2", Server = "db-01", Command = "systemctl restart postgresql", Status = "executed", Requested = DateTimeOffset.Now.AddHours(-25), RequestedBy = "you" },
        new() { Id = "3", Server = "queue-01", Command = "rm -rf /var/tmp/spool", Status = "rejected", Requested = DateTimeOffset.Now.AddHours(-47), RequestedBy = "token:deploy" },
    ];

    private static Api.Service Service(string name, string what, string state = "running", bool tracked = true) => new()
    {
        Name = name, ActiveState = state switch { "running" => "active", "failed" => "failed", _ => "inactive" }, SubState = state, Description = what, Failed = state == "failed", Tracked = tracked,
    };

    public static IReadOnlyList<Api.Service> Services(string server) => server == "stage-win"
        ? [Service("W3SVC", "Two sites"), Service("MSSQLSERVER", "SQL Server 2025"), Service("TermService", "Lets you see the screen"), Service("Spooler", "Printing", "dead", tracked: false), Service("fleet-agent", "Talks to Fleet")]
        : IsNew(server) ? [Service("ssh.service", "OpenSSH server"), Service("cron.service", "Runs commands at set times"), Service("fleet-agent.service", "Fleet agent", tracked: false)]
        : server.StartsWith("web", StringComparison.Ordinal) ?
        [
            Service("nginx.service", "Web server"), Service("shop.service", "The shop, version 4.12"), Service("node-exporter.service", "Prometheus exporter for machine metrics"),
            Service("ssh.service", "OpenSSH server"), Service("cron.service", "Runs commands at set times"), Service("fleet-agent.service", "Fleet agent", tracked: false),
            Service("apt-daily.service", "Daily package lists", "dead", tracked: false), Service("systemd-timesyncd.service", "Network time synchronization", tracked: false),
        ]
        :
        [
            Service("node-exporter.service", "Prometheus exporter for machine metrics", "failed"), Service("postgresql.service", "PostgreSQL 18"), Service("pgbouncer.service", "Connection pool"),
            Service("ssh.service", "OpenSSH server"), Service("cron.service", "Runs commands at set times"), Service("fleet-agent.service", "Fleet agent", tracked: false),
            Service("apt-daily.service", "Daily package lists", "dead", tracked: false), Service("systemd-timesyncd.service", "Network time synchronization", tracked: false),
        ];

    /// <summary>What a log shows in the demo.</summary>
    public const string LastLines = "14:40:51  checkpoint complete: wrote 1204 buffers\n14:41:02  automatic vacuum of table shop.orders\n14:41:07  connection authorized: user=shop database=shop";

    public static string Terminal(string server)
    {
        if (server.StartsWith("web", StringComparison.Ordinal))
        {
            var here = $"\e[38;2;255;139;72m{server}\e[0m \e[2m/var/log/nginx\e[0m $ ";
            var second = server.EndsWith('2');
            return string.Join("\r\n",
                here + "tail -n 3 access.log",
                second ? "203.0.113.61 GET /search?q=lamp 200 31ms" : "203.0.113.24 GET /cart 200 12ms",
                second ? "198.51.100.8 GET /products/118 200 9ms" : "198.51.100.7 POST /orders 201 48ms",
                second ? "203.0.113.90 GET / 200 6ms" : "203.0.113.24 GET /orders/4127 200 14ms", "",
                here + "curl -sI localhost/health | head -1", "HTTP/1.1 \e[1;32m200 OK\e[0m", "",
                here + "uptime -p", "up 2 weeks, 4 days", "", here);
        }
        var prompt = $"\e[38;2;255;139;72m{server}\e[0m \e[2m/var/log/postgresql\e[0m $ ";
        return string.Join("\r\n",
            prompt + "tail -n 3 postgresql-2026-12-26.log",
            "LOG:  statement: SELECT id, total FROM orders", "LOG:  statement: SELECT id, total FROM orders", "LOG:  statement: UPDATE carts SET seen = now()", "",
            prompt + "grep -rn log_statement /etc/postgresql", "conf.d/debug.conf:1:\e[1;31mlog_statement\e[0m = 'all'", "",
            prompt + "ls -l /etc/postgresql/18/main/conf.d", "-rw-r--r-- 1 root root 24 Dec 21 09:14 debug.conf", "", prompt);
    }
}
