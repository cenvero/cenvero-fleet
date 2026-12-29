// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Views;

namespace Fleet.App;

/// <summary>A page. About is what one does there, Needs what the daemon has to offer for it, Also other words for the search.</summary>
internal sealed record Place(string Id, string Title, string Glyph, string About = "", string Needs = "", string Also = "");

/// <summary>
/// One of the seven places of the side bar: what belongs together for a person who wants to get
/// something done. Each says what is inside. Key is the number it has with Ctrl.
/// </summary>
internal sealed record Room(string Id, string Title, string Glyph, string Inside, string About, int Key, IReadOnlyList<Place> Pages, string Also = "");

/// <summary>Everything Fleet can do, in its order. The side bar, the first page and the search show the same.</summary>
internal static class Places
{
    public static readonly Room Home = new("home", "Home", "\uE80F", "How everything is", "", 1, [], "overview start");
    public static readonly Room Servers = new("servers", "Servers", "\uE977", "All servers, and your groups", "", 2, [], "all hosts");
    public static readonly Room Activity = new("activity", "Activity", "\uE9D9", "What happened, and when", "", 7, [], "history events");

    public static readonly IReadOnlyList<Room> Rooms =
    [
        Home, Servers,
        new("connect", "Connect", "\uE703", "Terminal, files, two servers", "Work on your servers as if you sat in front of them", 3,
        [
            new("terminal", "Terminal", "\uE756", "Type commands on a server yourself", Also: "shell ssh"),
            new("files", "Files", "\uE8B7", "Copy files to and from a server, and change them", Also: "sftp upload download edit"),
            new("pair", "Two servers", "\uF57C", "Side by side, always with the same page of both", Also: "beside compare split both double"),
            new("tunnels", "Tunnels", "\uE71B", "Reach a database or a page that only the server can reach", "tunnels", "port forward ssh"),
            new("run", "Run a command", "\uE943", "One command on many servers, and equal answers together", Also: "exec several all"),
            new("compare", "Compare", "\uE8AB", "See in what two servers differ", Also: "diff version package"),
        ]),
        new("automate", "Automate", "\uE945", "Playbooks, schedules, scripts", "Do it once, and let Fleet repeat it", 4,
        [
            new("playbooks", "Playbooks", "\uE82D", "Several steps in a row, on as many servers as you like", Also: "ansible"),
            new("schedules", "Schedules", "\uE787", "Something a server does every night, or every Monday", "schedules", "cron timer nightly"),
            new("scripts", "Scripts", "\uE8E4", "Commands you keep, ready to run again", "scripts", "shell"),
            new("jobs", "Background jobs", "\uE916", "Long work that goes on when you close the app", "jobs", "nohup long running"),
            new("templates", "Templates", "\uECA5", "Set up the next server like the last one", "templates", "kind of server"),
            new("helpers", "AI helpers", "\uE99A", "Let an AI helper on this PC use Fleet for you", "helpers", "skill agent assistant"),
        ]),
        new("maintain", "Maintain", "\uE90F", "Updates, health, backups", "Keep your servers up to date and healthy", 5,
        [
            new("updates", "Updates", "\uE896", "Find new versions and install them, one server after the other", Also: "apt patch upgrade"),
            new("health", "Health", "\uE95E", "Check disk, memory, clock and more on every server", "health", "checks doctor"),
            new("watched", "Watched files", "\uE7B3", "Know when a configuration has changed, and put it back", "drift", "drift changed configuration"),
            new("backups", "Backups", "\uEDA2", "Keep a copy of what Fleet knows", "backups", "export restore"),
            new("notices", "Notifications", "\uEA8F", "Get a message when something happens", "notify", "slack webhook chat"),
        ]),
        new("protect", "Protect", "\uEA18", "Access, secrets, rules", "Decide who may do what, and see who did", 6,
        [
            new("approvals", "Approvals", "\uE930", "Say yes or no to what others want to do", Also: "requests allow reject"),
            new("access", "Access", "\uE77B", "Let a person, a script or an AI agent in, with limits", "tokens", "token permission agent"),
            new("secrets", "Secrets", "\uE72E", "Passwords that playbooks use and nobody can read", "secrets", "password credentials"),
            new("rules", "Rules", "\uE733", "Commands that never run, or ask first", "rules", "policy forbid deny"),
            new("keys", "Keys", "\uE8D7", "How Fleet signs in to your servers", "keys", "ssh rotate post-quantum"),
            new("log", "Audit log", "\uE7BC", "Who did what, and when", "log", "who did what history"),
        ]),
        Activity,
    ];

    /// <summary>Those that have pages, and a page of their own that shows them.</summary>
    public static readonly IReadOnlyList<Room> Open = [.. Rooms.Where(r => r.Pages.Count > 0)];
    public static readonly IReadOnlyList<Place> All = [.. Open.SelectMany(r => r.Pages)];
    public static Place? Of(string id) => All.FirstOrDefault(p => p.Id == id);
    public static Room? RoomOf(string id) => Rooms.FirstOrDefault(r => r.Id == id) ?? Open.FirstOrDefault(r => r.Pages.Any(p => p.Id == id));
    public static bool IsOffered(this Place place, AppModel model) => place.Needs.Length == 0 || model.Has(place.Needs);

    /// <summary>How much in a place waits for somebody.</summary>
    public static int Asking(this Room room, AppModel model) => room.Id switch { "protect" => model.Waiting, "automate" => model.Books.Questions.Count, _ => 0 };

    /// <summary>How it stands on a page, in a word or two; nothing where there is nothing to say. True when it asks for somebody.</summary>
    public static (string Words, bool Asks) Stands(MainWindow main, string id)
    {
        var (model, features) = (main.Model, main.Model.Features);
        var glance = features.Glance;
        static (string, bool) Count(int count, string one, string? many = null) => (count == 0 ? "" : count == 1 ? $"1 {one}" : $"{count} {many ?? one}", false);
        return id switch
        {
            "approvals" => (model.Waiting == 0 ? "" : $"{model.Waiting} waiting for you", model.Waiting > 0),
            "terminal" => Count(main.Terminals?.Count ?? 0, "open"),
            "files" => Count(features.Now.Count(n => n.State == "running" && n.Kind == "transfer"), "being copied"),
            "tunnels" => Count(features.OpenTunnels, "open"),
            "health" when glance.Health is { } health => health.Problems > 0 ? ($"{health.Problems} to look at", true) : (health.Ok > 0 ? "All fine" : "", false),
            "updates" => Count(Updates(model).All, "ready"),
            "watched" when glance.Drift is { } drift => drift.Changed > 0 ? ($"{drift.Changed} changed", true) : (drift.Servers > 0 ? "As they were" : "", false),
            "backups" => (glance.Backup?.Last is { } last ? $"Last one {Wording.Ago(last, model.Now)}" : "None yet", false),
            "notices" => Count(features.Notices?.Targets?.Count ?? 0, "place", "places"),
            "playbooks" => model.Books.Questions.Count > 0 ? ("One asks you something", true) : Count(model.Books.Library.Playbooks.Count() + model.Playbooks.Library.Playbooks.Count(), "playbook", "playbooks"),
            "schedules" => Count(features.Schedules.Schedules?.Count ?? 0, "set up"),
            "scripts" => Count(features.Scripts.Count, "script", "scripts"),
            "jobs" => Count(features.Running.Count, "running"),
            "templates" => Count(features.Templates.Count, "template", "templates"),
            "access" => Count(features.Tokens.Count, "has access", "have access"),
            "secrets" => Count(features.Secrets.Count, "stored"),
            "rules" => Count(features.Rules.Count, "rule", "rules"),
            "keys" => (glance.Keys?.PostQuantum == true ? "Safe" : "", false),
            _ => ("", false),
        };
    }

    /// <summary>How many updates wait on all servers, and how many of them are for security.</summary>
    public static (int All, int Security) Updates(AppModel model)
    {
        List<UpdateRow> rows = [.. model.Servers.Select(s => UpdateRow.Of(s, model.Jobs.Runs)).Where(r => !r.IsInstalling)];
        return (rows.Sum(r => r.Count), rows.Sum(r => r.Security));
    }
}
