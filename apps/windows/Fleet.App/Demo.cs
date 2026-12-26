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

    public static readonly IReadOnlyList<Server> Servers =
    [
        new("db-01", "Production", "Debian 13", "PostgreSQL", Health.Attention, 0.42, 0.78, 0.91, "48 days", Wave(4, 0.44, 0.08, 60, (27, 31, 0.86), (38, 46, 0.7))),
        new("web-01", "Production", "Ubuntu 26.04", "Serving the shop", Health.Ok, 0.38, 0.52, 0.41, "18 days", Wave(1, 0.36, 0.08)),
        new("web-02", "Production", "Ubuntu 26.04", "Serving the shop", Health.Ok, 0.35, 0.49, 0.40, "18 days", Wave(2, 0.34, 0.08)),
        new("web-03", "Production", "Ubuntu 26.04", "Serving the shop", Health.Ok, 0.41, 0.55, 0.43, "12 days", Wave(3, 0.40, 0.09)),
        new("queue-01", "Production", "Debian 13", "6 workers busy", Health.Ok, 0.64, 0.61, 0.28, "31 days", Wave(5, 0.6, 0.1)),
        new("cache-01", "Production", "Debian 13", "Redis", Health.Ok, 0.12, 0.35, 0.23, "47 days", Wave(6, 0.12, 0.04)),
        new("build-01", "Production", "Fedora 44", "Building release 4.12", Health.Ok, 0.88, 0.44, 0.58, "9 days", Wave(7, 0.2, 0.06, 60, (50, 60, 0.88))),
        new("stage-01", "Staging", "Ubuntu 26.04", "Idle", Health.Ok, 0.06, 0.21, 0.33, "18 days", []),
        new("stage-02", "Staging", "Ubuntu 26.04", "Idle", Health.Ok, 0.07, 0.22, 0.35, "18 days", []),
        new("stage-win", "Staging", "Windows Server 2025", "IIS", Health.Ok, 0.18, 0.48, 0.37, "5 days", [], IsWindows: true),
        new("backup-01", "Backups", "Debian 13", "No answer", Health.Offline, null, null, null, "–", []),
        new("backup-02", "Backups", "Debian 13", "Next backup at 02:00", Health.Ok, 0.08, 0.26, 0.64, "31 days", []),
    ];

    private static List<double?> Course(params IEnumerable<double?>[] parts) => [.. parts.SelectMany(p => p)];
    private static IEnumerable<double?> Known(IEnumerable<double> values) => values.Select(v => (double?)v);

    public static readonly IReadOnlyList<Insight> Insights =
    [
        new("disk", "db-01", InsightKind.DiskFull, "db-01 will be full in about 3 days", "Its log folder has grown by 62 GB since Monday.",
            Course(Known(Wave(9, 0.745, 0.002, 33)), Enumerable.Range(1, 7).Select(i => (double?)(0.756 + i * 0.022))),
            [new("open-files", "Look at the logs"), new("later", "Remind me tomorrow")]),
        new("quiet", "backup-01", InsightKind.Offline, "backup-01 stopped answering at 11:52", "The playbook patch-debian had restarted it two minutes before.",
            Course(Known(Wave(11, 0.3, 0.05, 30)), [0.5, 0.66], new double?[10]),
            [new("reconnect", "Try to reconnect"), new("history", "See what happened")]),
    ];

    public static readonly Past Past = MakePast();

    private static Past MakePast()
    {
        const int from = 31, to = 38;
        LoadRow Row(string name, ulong seed, double middle, double swing, params (int, int, double)[] bursts) => new(name, [.. Known(Wave(seed, middle, swing, 48, bursts))]);
        List<double?> silent = [.. Known(Wave(11, 0.09, 0.03, 42, (22, 25, 0.66))), .. new double?[6]];
        return new Past(Now.AddDays(-1), Now,
            [
                Row("web-01", 1, 0.3, 0.08, (from, to, 0.66)), Row("web-02", 2, 0.28, 0.08, (from, to, 0.62)), Row("web-03", 3, 0.32, 0.08, (from, to, 0.68)),
                Row("db-01", 4, 0.44, 0.08, (22, 24, 0.88), (from, to, 0.72)), Row("queue-01", 5, 0.56, 0.1, (32, 39, 0.92)), Row("cache-01", 6, 0.1, 0.03),
                Row("build-01", 7, 0.1, 0.04, (2, 5, 0.9), (28, 30, 0.92), (45, 48, 0.88)), Row("stage-01", 8, 0.07, 0.02), Row("stage-02", 10, 0.08, 0.02, (26, 28, 0.6)),
                Row("stage-win", 12, 0.18, 0.05), new("backup-01", silent), Row("backup-02", 13, 0.09, 0.03, (22, 25, 0.7)),
            ],
            [
                .. new[] { "web-01", "web-02", "web-03" }.Select(s => new Activity(At(6, 5), ActivityKind.Deploy, s, "Deploy", "of the shop")),
                .. new[] { "db-01", "queue-01", "cache-01", "backup-01" }.Select(s => new Activity(At(11, 41), ActivityKind.Playbook, s, "patch-debian", "started")),
                new(At(11, 49), ActivityKind.Exec, null, "3 servers", "finished"),
                new(At(11, 50), ActivityKind.Reboot, "backup-01", "backup-01", "restarted for a new kernel"),
                new(At(11, 52), ActivityKind.Offline, "backup-01", "backup-01", "stopped answering"),
                new(At(11, 57), ActivityKind.Exec, null, "Fleet", "told you about it"),
            ]);
    }

    public static readonly IReadOnlyList<Answer> Answers =
    [
        new(["web-01", "web-02"], "ok", 0, "nginx version: nginx/1.30.2"),
        new(["web-03"], "ok", 0, "nginx version: nginx/1.28.0"),
    ];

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

    public static readonly IReadOnlyList<Api.Approval> Approvals =
    [
        new() { Id = "1", Server = "web-03", Command = "apt-mark unhold nginx && apt-get install -y nginx=1.30.2-1", Status = "pending", Requested = DateTimeOffset.Now.AddMinutes(-5), RequestedBy = "token:deploy" },
        new() { Id = "2", Server = "db-01", Command = "systemctl restart postgresql", Status = "executed", Requested = DateTimeOffset.Now.AddHours(-25), RequestedBy = "you" },
        new() { Id = "3", Server = "queue-01", Command = "rm -rf /var/tmp/spool", Status = "rejected", Requested = DateTimeOffset.Now.AddHours(-47), RequestedBy = "token:deploy" },
    ];

    private static Api.Service Service(string name, string what, string state = "running") => new()
    {
        Name = name + ".service", ActiveState = state switch { "running" => "active", "failed" => "failed", _ => "inactive" }, SubState = state, Description = what, Failed = state == "failed", Tracked = true,
    };

    public static readonly IReadOnlyList<Api.Service> Services =
    [
        Service("postgresql", "PostgreSQL 18"), Service("pgbouncer", "Connection pool"), Service("node-exporter", "Readings for Prometheus", "failed"), Service("ssh", "OpenBSD Secure Shell server"),
        Service("cron", "Regular jobs"), Service("fleet-agent", "Fleet agent"), Service("apt-daily", "Daily package lists", "dead"),
    ];

    public static readonly IReadOnlyList<FileEntry> Files = [.. new (string Name, long Megabytes, string Changed)[]
    {
        ("21.log", 11_800, "Mon 23:59"), ("22.log", 12_100, "Tue 23:59"), ("23.log", 12_400, "Wed 23:59"), ("24.log", 12_200, "Thu 23:59"), ("25.log", 12_600, "Fri 23:59"),
        ("26.log", 1_900, "14:41"), ("20.log.gz", 38, "Sun 00:10"), ("19.log.gz", 41, "Sat 00:10"), ("18.log.gz", 40, "Fri 00:10"), ("17.log.gz", 39, "Thu 00:10"),
    }.Select(f => new FileEntry("postgresql-2026-12-" + f.Name, "/var/log/postgresql/postgresql-2026-12-" + f.Name, false, false, f.Megabytes << 20, f.Changed))];

    public static readonly IReadOnlyList<FileEntry> WindowsFiles =
    [
        new("W3SVC1", @"C:\inetpub\logs\LogFiles\W3SVC1", true, false, 0, "14:41"), new("W3SVC2", @"C:\inetpub\logs\LogFiles\W3SVC2", true, false, 0, "Mon 08:12"),
        new("u_ex261224.log", @"C:\inetpub\logs\LogFiles\u_ex261224.log", false, false, 48_300_000, "Thu 23:59"), new("u_ex261225.log", @"C:\inetpub\logs\LogFiles\u_ex261225.log", false, false, 31_700_000, "Fri 23:59"),
        new("u_ex261226.log", @"C:\inetpub\logs\LogFiles\u_ex261226.log", false, false, 22_100_000, "14:41"),
    ];

    public const string LastLines = "11:51:38  kernel    Linux version 6.18.4-2-amd64\n11:51:44  kernel    EXT4-fs (sdb1): mounted\n11:51:58  networkd  ens18: no such device\n11:52:01  fleet     connection closed";

    public static string Terminal(string server)
    {
        var prompt = $"\e[38;2;255;139;72m{server}\e[0m \e[2m/var/log/postgresql\e[0m $ ";
        return string.Join("\r\n",
            prompt + "tail -n 3 postgresql-2026-12-26.log",
            "LOG:  statement: SELECT id, total FROM orders", "LOG:  statement: SELECT id, total FROM orders", "LOG:  statement: UPDATE carts SET seen = now()", "",
            prompt + "grep -rn log_statement /etc/postgresql", "conf.d/debug.conf:1:\e[1;31mlog_statement\e[0m = 'all'", "",
            prompt + "ls -l /etc/postgresql/18/main/conf.d", "-rw-r--r-- 1 root root 24 Dec 21 09:14 debug.conf", "", prompt);
    }
}
