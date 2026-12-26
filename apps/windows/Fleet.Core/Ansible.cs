// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json.Serialization;

// Playbooks, as docs/ansible-api.md describes them.
namespace Fleet.Core.Ansible;

public sealed class Status
{
    public bool Supported { get; set; }
    public bool Ready { get; set; }
    public bool Installable { get; set; }
    public Installation Install { get; set => field = value ?? new(); } = new();
    public List<Check> Checks { get; set => field = value ?? []; } = [];
}

public sealed class Check
{
    public string Name { get; set => field = value ?? ""; } = "";
    public bool Ok { get; set; }
    public string Detail { get; set => field = value ?? ""; } = "";
    public string? Hint { get; set; }

    /// <summary>The controller's words are made for a terminal; these are for a window.</summary>
    public (string Title, string? More) Words(bool installable) => (Name, Ok) switch
    {
        ("ansible-playbook", false) when Detail == "not installed" => ("Ansible isn’t on this PC yet", installable ? "Fleet can install it. Everything it needs is there." : null),
        ("python", false) => ("Python is missing", Sentence(Hint)),
        ("servers", true) => (Detail.StartsWith("all 1 ", StringComparison.Ordinal) ? "Your server can run playbooks" : "All of your servers can run playbooks", null),
        ("servers", false) when Detail == "there are none yet" => ("There are no servers yet", "Add one, and playbooks can run on it."),
        _ => (Sentence(Detail)!, Sentence(Hint)),
    };

    private static string? Sentence(string? text) => string.IsNullOrEmpty(text) ? text : char.ToUpperInvariant(text[0]) + text[1..];
}

public sealed class Installation
{
    public string State { get; set => field = value ?? ""; } = "";
    public List<string> Log { get; set => field = value ?? []; } = [];
    public string? Error { get; set; }
}

public sealed class Library
{
    public List<LibraryFolder> Folders { get; set => field = value ?? []; } = [];
    [JsonIgnore]
    public IEnumerable<Playbook> Playbooks => Folders.SelectMany(f => f.Playbooks);
}

public sealed class LibraryFolder
{
    public string Path { get; set => field = value ?? ""; } = "";
    public string Name { get; set => field = value ?? ""; } = "";
    public List<Playbook> Playbooks { get; set => field = value ?? []; } = [];
    public string? Error { get; set; }
}

public sealed class Playbook
{
    public string Path { get; set => field = value ?? ""; } = "";
    public string Name { get; set => field = value ?? ""; } = "";
    public List<PlaybookPlay> Plays { get; set => field = value ?? []; } = [];
    public LastRun? LastRun { get; set; }
}

public sealed class PlaybookPlay
{
    public string Name { get; set => field = value ?? ""; } = "";
    public string Hosts { get; set => field = value ?? ""; } = "";
}

public sealed class LastRun
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string State { get; set => field = value ?? ""; } = "";
    public bool Check { get; set; }
    public DateTimeOffset CreatedAt { get; set; }
}

public sealed class Recap
{
    public string Server { get; set => field = value ?? ""; } = "";
    public string Status { get; set => field = value ?? ""; } = "";
    public int Changed { get; set; }
}

public sealed class Play
{
    public int Id { get; set; }
    public string Name { get; set => field = value ?? ""; } = "";
    public List<PlayTask> Tasks { get; set => field = value ?? []; } = [];
}

public sealed class PlayTask
{
    public int Id { get; set; }
    public int Play { get; set; }
    public string Name { get; set => field = value ?? ""; } = "";
    public string? Action { get; set; }
    public List<TaskResult> Results { get; set => field = value ?? []; } = [];
    [JsonIgnore]
    public string Title => Name.Length > 0 ? Name : Action ?? "Task";
}

public sealed class TaskResult
{
    public int Task { get; set; }
    public string Server { get; set => field = value ?? ""; } = "";
    public string Status { get; set => field = value ?? ""; } = "";
    public bool Ignored { get; set; }
    public bool Hidden { get; set; }
    public string? Message { get; set; }
    public string? Stdout { get; set; }
    public string? Stderr { get; set; }
    public string? Diff { get; set; }
    [JsonIgnore]
    public bool IsBad => Status is "failed" or "unreachable";
}

public sealed class Output
{
    public string Stream { get; set => field = value ?? ""; } = "";
    public string Text { get; set => field = value ?? ""; } = "";
}

public sealed class Run
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string State { get; set => field = value ?? ""; } = "";
    public string Playbook { get; set => field = value ?? ""; } = "";
    public string Name { get; set => field = value ?? ""; } = "";
    public List<string> Servers { get; set => field = value ?? []; } = [];
    public bool Check { get; set; }
    public List<string> Options { get; set => field = value ?? []; } = [];
    public string? Digest { get; set; }
    public DateTimeOffset CreatedAt { get; set; }
    public string? Error { get; set; }
    public string? RequestedBy { get; set; }
    public string? CurrentTask { get; set; }
    public List<Recap> Recap { get; set => field = value ?? []; } = [];
    public List<Play> Plays { get; set => field = value ?? []; } = [];
    public List<Output> Output { get; set => field = value ?? []; } = [];
    public int LastSeq { get; set; }

    [JsonIgnore]
    public bool IsOver => State is not ("running" or "waiting");
    [JsonIgnore]
    public IEnumerable<PlayTask> Tasks => Plays.SelectMany(p => p.Tasks);

    /// <summary>The run after one event of its stream.</summary>
    public Run Apply(RunEvent change)
    {
        var now = change.Run ?? this;
        if (change.Run is not null) (now.Plays, now.Output) = (Plays, Output);
        now.LastSeq = Math.Max(LastSeq, change.Seq);
        if (change.Play is { } play && now.Plays.All(p => p.Id != play.Id)) now.Plays.Add(play);
        if (change.Task is { } task && now.Plays.Find(p => p.Id == task.Play) is { } home && home.Tasks.All(t => t.Id != task.Id)) home.Tasks.Add(task);
        if (change.Result is { } result && now.Tasks.FirstOrDefault(t => t.Id == result.Task) is { } done)
        {
            done.Results.RemoveAll(r => r.Server == result.Server);
            done.Results.Add(result);
        }
        if (change.Output is { } text) now.Output.Add(text);
        return now;
    }
}

public sealed class RunEvent
{
    public int Seq { get; set; }
    public Run? Run { get; set; }
    public Play? Play { get; set; }
    public PlayTask? Task { get; set; }
    public TaskResult? Result { get; set; }
    public Output? Output { get; set; }
}

public sealed class RunList
{
    public List<Run> Runs { get; set => field = value ?? []; } = [];
}

/// <summary>What to run, where and how.</summary>
public sealed record RunRequest
{
    public required string Playbook { get; init; }
    public required IReadOnlyList<string> Servers { get; init; }
    public bool Check { get; init; }
    public bool Diff { get; init; } = true;
    public bool Become { get; init; }
    /// <summary>Used once by the daemon and never stored.</summary>
    public string? BecomePassword { get; init; }
    public bool Confirm { get; init; }

    /// <summary>Without the password, so that no log can ever have it.</summary>
    public override string ToString() => $"{Playbook} on {Servers.Count} servers";
}

public sealed class PathRequest
{
    public required string Path { get; init; }
}

public sealed class IdRequest
{
    public required string Id { get; init; }
}
