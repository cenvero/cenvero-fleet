// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json.Nodes;
using System.Text.Json.Serialization;

// Fleet's own playbooks. Runs and folders are those of Ansible.cs: both kinds share them.
namespace Fleet.Core.Books;

/// <summary>The two kinds of playbooks, which the daemon offers in the same way at two places.</summary>
public enum Engine { Fleet, Ansible }

/// <summary>What a step can be, and what every step can have besides.</summary>
public sealed class StepCatalog
{
    public List<StepKind> Steps { get; set => field = value ?? []; } = [];
    public List<StepField> Options { get; set => field = value ?? []; } = [];

    public StepKind? Kind(string kind) => Steps.Find(s => s.Kind == kind);
}

public sealed class StepKind
{
    public string Kind { get; set => field = value ?? ""; } = "";
    public string Title { get; set => field = value ?? ""; } = "";
    public string About { get; set => field = value ?? ""; } = "";
    public List<string> Systems { get; set => field = value ?? []; } = [];
    /// <summary>What Fleet does to undo it; empty when it cannot.</summary>
    public string? Undo { get; set; }
    public List<StepField> Fields { get; set => field = value ?? []; } = [];
}

/// <summary>Kind is text, list, long, command, choice, toggle, number, duration, path, file, service, steps, tags or retry.</summary>
public sealed class StepField
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string Title { get; set => field = value ?? ""; } = "";
    public string? About { get; set; }
    public string Kind { get; set => field = value ?? ""; } = "";
    public bool Optional { get; set; }
    public JsonNode? Default { get; set; }
    public List<OfferChoice> Choices { get; set => field = value ?? []; } = [];
    /// <summary>Of the fields with the same word here, exactly one is filled in.</summary>
    public string? OneOf { get; set; }
    /// <summary>Another field without which this one means nothing.</summary>
    public string? Needs { get; set; }
}

/// <summary>A playbook with everything that is in it.</summary>
public sealed class Book
{
    public string Path { get; set => field = value ?? ""; } = "";
    public string Name { get; set => field = value ?? ""; } = "";
    /// <summary>Which version of the file this is.</summary>
    public string Digest { get; set => field = value ?? ""; } = "";
    public string Title { get; set => field = value ?? ""; } = "";
    public string About { get; set => field = value ?? ""; } = "";
    /// <summary>The servers it is meant for, as a tag expression.</summary>
    public string Hosts { get; set => field = value ?? ""; } = "";
    /// <summary>The servers these are now.</summary>
    public List<string>? Servers { get; set; }
    public string OnFail { get; set => field = value ?? ""; } = "";
    public List<BookInput> Inputs { get; set => field = value ?? []; } = [];
    public Rollout? Rollout { get; set; }
    public List<BookStep> Steps { get; set => field = value ?? []; } = [];
    /// <summary>The file itself.</summary>
    public string Text { get; set => field = value ?? ""; } = "";
    /// <summary>The file has comments, which are lost when it is saved from its parts.</summary>
    public bool Comments { get; set; }
    /// <summary>It is in Fleet's own folder.</summary>
    public bool Own { get; set; }
    /// <summary>Why it cannot be run; a file that is not valid has only its text then.</summary>
    public string Error { get; set => field = value ?? ""; } = "";
    /// <summary>The file has to be put right as text.</summary>
    [JsonIgnore]
    public bool IsBroken => Error.Length > 0 && Steps.Count == 0 && Error.StartsWith("Line ", StringComparison.Ordinal);

    [JsonIgnore]
    public string Heading => Title.Length > 0 ? Title : Name;
    public BookContent Content() => new() { Title = Title, About = About, Hosts = Hosts, OnFail = OnFail, Inputs = Inputs, Rollout = Rollout?.Copy() is { IsEmpty: false } order ? order : null, Steps = [.. Steps.Select(s => s.Bare())] };
}

/// <summary>Something that is asked before a run.</summary>
public sealed class BookInput
{
    public string Name { get; set => field = value ?? ""; } = "";
    public string Label { get; set => field = value ?? ""; } = "";
    public string About { get; set => field = value ?? ""; } = "";
    public string Default { get; set => field = value ?? ""; } = "";
    public List<string> Choices { get; set => field = value ?? []; } = [];
    public bool Required { get; set; }
    /// <summary>The name of a secret in Fleet's store, whose value is never shown.</summary>
    public string Secret { get; set => field = value ?? ""; } = "";

    [JsonIgnore]
    public string Heading => Label.Length > 0 ? Label : Name;
    /// <summary>A question without a usual answer has to be answered. The daemon takes one for optional that does not say so.</summary>
    public void Usually(string value) => (Default, Required) = (value, value.Length == 0 && Secret.Length == 0);
    public void From(string secret) => (Secret, Required) = (secret, secret.Length == 0 && Default.Length == 0);
    public BookInput Copy() => new() { Name = Name, Label = Label, About = About, Default = Default, Choices = [.. Choices], Required = Required, Secret = Secret };
}

/// <summary>In which order the servers take their turn.</summary>
public sealed class Rollout
{
    public int? First { get; set; }
    /// <summary>A number, or a share such as "25%".</summary>
    public JsonNode? AtOnce { get; set; }
    public int? StopAfter { get; set; }
    public string? Pause { get; set; }

    [JsonIgnore]
    public bool IsEmpty => First is null && AtOnce is null && StopAfter is null && string.IsNullOrEmpty(Pause);
    /// <summary>The daemon says 0 or "" for what is not set.</summary>
    public Rollout Copy() => new() { First = First is 0 ? null : First, AtOnce = AtOnce.IsEmpty() || AtOnce.Text() == "0" ? null : AtOnce!.DeepClone(), StopAfter = StopAfter is 0 ? null : StopAfter, Pause = string.IsNullOrEmpty(Pause) ? null : Pause };
}

public sealed class BookStep
{
    public string Name { get; set => field = value ?? ""; } = "";
    public string Kind { get; set => field = value ?? ""; } = "";
    /// <summary>What it does, in one line; the daemon's words.</summary>
    public string? Summary { get; set; }
    /// <summary>Whether it can be undone.</summary>
    public bool? Undo { get; set; }
    public JsonObject Fields { get; set => field = value ?? []; } = [];
    public JsonObject Options { get; set => field = value ?? []; } = [];

    /// <summary>Only what is written to the file.</summary>
    public BookStep Bare() => new() { Name = Name, Kind = Kind, Fields = (JsonObject)Fields.DeepClone(), Options = (JsonObject)Options.DeepClone() };
}

/// <summary>What the parts of a playbook are saved as.</summary>
public sealed class BookContent
{
    public string Title { get; init; } = "";
    public string About { get; init; } = "";
    public string Hosts { get; init; } = "";
    public string OnFail { get; init; } = "";
    public List<BookInput> Inputs { get; init; } = [];
    public Rollout? Rollout { get; init; }
    public List<BookStep> Steps { get; init; } = [];
}

/// <summary>Saves a playbook, from its parts or as text.</summary>
public sealed class BookSave
{
    public required string Path { get; init; }
    public required string Digest { get; init; }
    public BookContent? Playbook { get; init; }
    public string? Text { get; init; }
}

public sealed class NewBook
{
    public required string Title { get; init; }
    /// <summary>The starter it begins as, or nothing.</summary>
    public required string From { get; init; }
}

public sealed class StarterList
{
    public List<Starter> Starters { get; set => field = value ?? []; } = [];
}

/// <summary>A playbook to begin with.</summary>
public sealed class Starter
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string Title { get; set => field = value ?? ""; } = "";
    public string About { get; set => field = value ?? ""; } = "";
    public int Steps { get; set; }
}

/// <summary>Brings a file of this computer into the folder of a playbook.</summary>
public sealed class FileRequest
{
    public required string Path { get; init; }
    public required string Source { get; init; }
}

public sealed class FileAnswer
{
    public string From { get; set => field = value ?? ""; } = "";
}

/// <summary>The names of what is in Fleet's secret store.</summary>
public sealed class SecretList
{
    public List<string> Secrets { get; set => field = value ?? []; } = [];
}

/// <summary>What to run, where and with which values.</summary>
public sealed record BookRunRequest
{
    public required string Playbook { get; init; }
    public required IReadOnlyList<string> Servers { get; init; }
    public bool Check { get; init; }
    public required IReadOnlyDictionary<string, string> Inputs { get; init; }
    public bool Confirm { get; init; }
    /// <summary>Holds the run back until somebody approves it.</summary>
    public bool RequireApproval { get; init; }
}

public sealed class RunAnswer
{
    public required string Id { get; init; }
    public required bool Yes { get; init; }
}
