// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

/// <summary>A place in the side bar. Needs is what the daemon has to offer for it, Key the number it has with Ctrl, Also other words for the search.</summary>
internal sealed record Place(string Id, string Title, string Glyph, string Needs = "", int Key = 0, string Also = "");

internal sealed record PlaceSection(string Title, IReadOnlyList<Place> Places);

/// <summary>Everything Fleet can do, in the order of the side bar. The first page and the search show the same.</summary>
internal static class Places
{
    public static readonly IReadOnlyList<Place> Main =
    [
        new("home", "Overview", "\uF0E2", Key: 1), new("servers", "Servers", "\uE977", Key: 2),
        new("activity", "Activity", "\uE9D9", Key: 3, Also: "history events"), new("approvals", "Approvals", "\uE930", Key: 4, Also: "requests allow reject"),
    ];

    public static readonly IReadOnlyList<PlaceSection> Sections =
    [
        new("Tools",
        [
            new("terminal", "Terminal", "\uE756", Key: 5, Also: "shell ssh"), new("files", "Files", "\uE8B7", Key: 6, Also: "sftp upload download edit"), new("tunnels", "Tunnels", "\uE71B", "tunnels", 7, "port forward ssh"),
            new("run", "Run a command", "\uE943", Also: "exec several all"), new("compare", "Compare", "\uF57C", Also: "diff version package"),
        ]),
        new("Maintenance",
        [
            new("health", "Health", "\uE95E", "health", Also: "checks doctor"), new("updates", "Updates", "\uE896", Key: 8, Also: "apt patch upgrade"), new("watched", "Watched files", "\uE7B3", "drift", Also: "drift changed configuration"),
            new("backups", "Backups", "\uEDA2", "backups", Also: "export restore"), new("notices", "Notifications", "\uEA8F", "notify", Also: "slack webhook chat"),
        ]),
        new("Automation",
        [
            new("playbooks", "Playbooks", "\uE82D", Key: 9, Also: "ansible"), new("schedules", "Schedules", "\uE787", "schedules", Also: "cron timer nightly"), new("scripts", "Scripts", "\uE8E4", "scripts", Also: "shell"),
            new("jobs", "Background jobs", "\uE916", "jobs", Also: "nohup long running"), new("templates", "Templates", "\uECA5", "templates", Also: "kind of server"), new("helpers", "AI helpers", "\uE99A", "helpers", Also: "skill agent assistant"),
        ]),
        new("Security",
        [
            new("access", "Access", "\uE77B", "tokens", Also: "token permission agent"), new("secrets", "Secrets", "\uE72E", "secrets", Also: "password credentials"), new("rules", "Rules", "\uEA18", "rules", Also: "policy forbid deny"),
            new("keys", "Keys", "\uE8D7", "keys", Also: "ssh rotate post-quantum"), new("log", "Audit log", "\uE7BC", "log", Also: "who did what history"),
        ]),
    ];

    public static readonly IReadOnlyList<Place> All = [.. Main, .. Sections.SelectMany(s => s.Places)];
    public static Place? Of(string id) => All.FirstOrDefault(p => p.Id == id);
    public static bool IsOffered(this Place place, AppModel model) => place.Needs.Length == 0 || model.Has(place.Needs);
}
