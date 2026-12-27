// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.Core;

/// <summary>Something an access can be allowed, in words, and the commands behind it.</summary>
public sealed record Right(string Id, string Title, params IReadOnlyList<string> Commands)
{
    public static readonly IReadOnlyList<Right> All =
    [
        new("see", "See how servers are", "status", "inventory", "health", "top", "alerts", "doctor"),
        new("logs", "Read logs", "logs", "journal"),
        new("services", "Start, stop and restart services", "service", "svc"),
        new("ports", "Open and close ports", "port", "firewall", "fw"),
        new("tunnels", "Open tunnels", "tunnel"),
        new("files", "Read and change files", "file", "files", "cp", "sync"),
        new("playbooks", "Run playbooks", "run", "playbook", "ansible"),
        new("commands", "Run commands", "exec", "job", "jobs"),
    ];

    /// <summary>Fleet lets nobody do this who may not change anything.</summary>
    public bool Changes => Id is not ("see" or "logs");
    /// <summary>Whoever may do this can do anything on those servers in the end.</summary>
    public bool IsFullControl => Id is "files" or "playbooks" or "commands";
}

/// <summary>What an access may do and what not, as sentences.</summary>
public sealed class Rights
{
    public Rights(IReadOnlyList<string> allow, IReadOnlyList<string> deny, bool onlyReads, bool changes, bool scoped)
    {
        if (!scoped)
        {
            (May, MayNot, Short) = (["Do everything, also change Fleet itself"], [], "Everything");
            return;
        }
        List<string> may = [], not = [];
        static void Add(List<string> list, string words) { if (!list.Contains(words)) list.Add(words); }
        if (allow.Count == 0)
        {
            var all = changes && !onlyReads;
            may.Add("See everything");
            if (all) may.Add("Change servers");
            Short = all ? "Read and change" : "Read only";
        }
        else
        {
            foreach (var command in allow.Where(c => !deny.Contains(c)))
                // On its list, but Fleet refuses it as long as nothing may be changed.
                if (Words(command, changes) is { } words) Add(may, words); else Add(not, Words(command, true) ?? command);
            Short = may.Count == 0 ? "Nothing" : string.Join(", ", may.Select((words, at) => at == 0 ? words : Wording.Low(words)));
        }
        foreach (var command in deny) Add(not, Words(command, true) ?? command);
        if (!changes) Add(not, "Change anything");
        (May, MayNot) = (may, not);
    }

    public IReadOnlyList<string> May { get; }
    public IReadOnlyList<string> MayNot { get; }
    /// <summary>The same in a few words, for a list.</summary>
    public string Short { get; }

    /// <summary>
    /// What a command lets one do. Null when it only changes things and that is not allowed; a
    /// command without words of its own is named as it is.
    /// </summary>
    private static string? Words(string command, bool changes) => command switch
    {
        "status" or "inventory" or "health" or "top" or "alerts" or "doctor" or "errors" => "See how servers are",
        "logs" or "journal" => "Read logs",
        "service" or "svc" => changes ? "Start, stop and restart services" : "See services",
        "port" => changes ? "Open and close ports" : "See open ports",
        "firewall" or "fw" => changes ? "Open and close ports" : "See the firewall",
        "file" => changes ? "Read and change files" : "Read files",
        "files" or "cp" or "sync" or "filemanager" => changes ? "Read and change files" : null,
        "tunnel" => changes ? "Open tunnels" : null,
        "exec" or "ssh" => changes ? "Run commands" : null,
        "job" => changes ? "Run commands" : "See background jobs",
        "jobs" => "See background jobs",
        "run" => changes ? "Run playbooks" : null,
        "playbook" or "ansible" => changes ? "Run playbooks" : "See playbooks",
        "cron" => changes ? "Change schedules" : "See schedules",
        "server" => changes ? "Add and remove servers" : "See servers",
        "secret" => changes ? "Change secrets" : "See the names of secrets",
        "template" => changes ? "Use templates" : "See templates",
        "update" or "agent" => changes ? "Update Fleet itself" : "See whether Fleet is up to date",
        "config" or "drift" or "tag" or "token" or "key" or "policy" or "cmd-policy" or "notify" => changes ? $"Change with “fleet {command}”" : $"See with “fleet {command}”",
        _ => command,
    };
}
