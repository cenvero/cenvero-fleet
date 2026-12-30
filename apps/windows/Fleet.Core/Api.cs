// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json;
using System.Text.Json.Serialization;

// The daemon's answers, as docs/app-api.md describes them. Fields the app does
// not use are left out; unknown ones are ignored.
namespace Fleet.Core.Api;

public sealed class Hello
{
    public int Api { get; set; }
    public string Version { get; set => field = value ?? ""; } = "";
    public List<string> Features { get; set => field = value ?? []; } = [];
    public UpdateNote? Update { get; set; }
}

public sealed class UpdateNote
{
    public bool Available { get; set; }
    public string? Latest { get; set; }
}

public sealed class Metrics
{
    public double? CpuPercent { get; set; }
    public double? MemoryPercent { get; set; }
    public double? DiskPercent { get; set; }
    public long? UptimeSeconds { get; set; }
    public long? DiskUsedBytes { get; set; }
    public long? DiskTotalBytes { get; set; }
}

public sealed class AlertCounts
{
    public int Critical { get; set; }
    public int Warning { get; set; }
    public int Info { get; set; }
}

public sealed class ServerRow
{
    public string Name { get; set => field = value ?? ""; } = "";
    public string Status { get; set => field = value ?? ""; } = "";
    public string Mode { get; set => field = value ?? ""; } = "";
    public string? Address { get; set; }
    public string? Os { get; set; }
    /// <summary>For people: "Debian 13".</summary>
    public string? System { get; set; }
    public string? Arch { get; set; }
    public string? LastError { get; set; }
    public string? AgentVersion { get; set; }
    public DateTimeOffset? LastSeen { get; set; }
    public Metrics? Metrics { get; set; }
    public Dictionary<string, string> Tags { get; set => field = value ?? []; } = [];
    public AlertCounts Alerts { get; set => field = value ?? new(); } = new();
}

public sealed class Overview
{
    public List<ServerRow> Servers { get; set => field = value ?? []; } = [];
}

/// <summary>One server in detail.</summary>
public sealed class ServerDetail
{
    public ServerRow Server { get; set => field = value ?? new(); } = new();
    public ServerRecord Record { get; set => field = value ?? new(); } = new();
    public Metrics? Metrics { get; set; }
    public List<Event> Events { get; set => field = value ?? []; } = [];
}

public sealed class ServerRecord
{
    public List<int> OpenPorts { get; set => field = value ?? []; } = [];
    public Firewall? Firewall { get; set; }
}

public sealed class Firewall
{
    public bool Enabled { get; set; }
}

public sealed class Insights
{
    [JsonPropertyName("insights")]
    public List<InsightItem> Items { get; set => field = value ?? []; } = [];
}

public sealed class InsightItem
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string Kind { get; set => field = value ?? ""; } = "";
    public string Title { get; set => field = value ?? ""; } = "";
    public string Detail { get; set => field = value ?? ""; } = "";
    /// <summary>Detail with {0}, {1} and so on where Times go.</summary>
    public string? Pattern { get; set; }
    public List<DateTimeOffset> Times { get; set => field = value ?? []; } = [];
    public string? Server { get; set; }
    public List<string> AlertIds { get; set => field = value ?? []; } = [];
    public List<InsightPoint> Series { get; set => field = value ?? []; } = [];
    public List<InsightAction> Actions { get; set => field = value ?? []; } = [];
}

public sealed class InsightPoint
{
    public DateTimeOffset At { get; set; }
    public double Value { get; set; }
}

public sealed class InsightAction
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string Label { get; set => field = value ?? ""; } = "";
    public string? Unit { get; set; }
    public string? ApprovalId { get; set; }
    public List<string> AlertIds { get; set => field = value ?? []; } = [];
}

public sealed class Event
{
    public DateTimeOffset At { get; set; }
    public string Kind { get; set => field = value ?? ""; } = "";
    public string Server { get; set => field = value ?? ""; } = "";
    /// <summary>The servers of one that happened on several; Server is empty then.</summary>
    public List<string> Servers { get; set => field = value ?? []; } = [];
    public string Title { get; set => field = value ?? ""; } = "";
    public string Detail { get; set => field = value ?? ""; } = "";
    public string Ref { get; set => field = value ?? ""; } = "";
    /// <summary>The job that did it, when it was one of Fleet's own.</summary>
    public string? Task { get; set; }
}

public sealed class History
{
    public DateTimeOffset From { get; set; }
    public DateTimeOffset To { get; set; }
    public List<HistoryRow> Servers { get; set => field = value ?? []; } = [];
    public List<Event> Events { get; set => field = value ?? []; } = [];
}

public sealed class HistoryRow
{
    public string Name { get; set => field = value ?? ""; } = "";
    public List<double?> Cpu { get; set => field = value ?? []; } = [];
    public List<double?> Memory { get; set => field = value ?? []; } = [];
    public List<double?> Disk { get; set => field = value ?? []; } = [];
}

public sealed class Service
{
    public string Name { get; set => field = value ?? ""; } = "";
    public string ActiveState { get; set => field = value ?? ""; } = "";
    public string SubState { get; set => field = value ?? ""; } = "";
    public string? Description { get; set; }
    public bool Failed { get; set; }
    public bool Tracked { get; set; }
    [JsonIgnore]
    public string Title => Known.Unit(Name);
    [JsonIgnore]
    public bool IsRunning => !Failed && ActiveState == "active";
    [JsonIgnore]
    public string StateWords => Failed ? "Failed" : IsRunning ? "Running" : "Not running";
}

public sealed class Services
{
    public bool Live { get; set; }
    public string? Error { get; set; }
    [JsonPropertyName("services")]
    public List<Service> Items { get; set => field = value ?? []; } = [];
}

public sealed class Exec
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string Command { get; set => field = value ?? ""; } = "";
    public string State { get; set => field = value ?? ""; } = "";
    public DateTimeOffset StartedAt { get; set; }
    public DateTimeOffset? EndedAt { get; set; }
    public List<ExecGroup> Groups { get; set => field = value ?? []; } = [];
    public List<string> Pending { get; set => field = value ?? []; } = [];
}

public sealed class ExecGroup
{
    public List<string> Servers { get; set => field = value ?? []; } = [];
    public string Status { get; set => field = value ?? ""; } = "";
    public int? ExitCode { get; set; }
    public string? Stdout { get; set; }
    public string? Stderr { get; set; }
    public string? Error { get; set; }
    public bool Truncated { get; set; }
}

public sealed class ExecRequest
{
    public required IReadOnlyList<string> Servers { get; init; }
    public required string Command { get; init; }
    public bool Confirm { get; init; }
}

public sealed class Approval
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string Server { get; set => field = value ?? ""; } = "";
    public string Command { get; set => field = value ?? ""; } = "";
    public string Status { get; set => field = value ?? ""; } = "";
    public DateTimeOffset Requested { get; set; }
    public DateTimeOffset? Expires { get; set; }
    public string? RequestedBy { get; set; }
    /// <summary>Everything besides the command that decides what happens; shown before anybody does.</summary>
    public List<Condition> Conditions { get; set => field = value ?? []; } = [];
    /// <summary>Present when it is a playbook run, which is decided about elsewhere.</summary>
    public ApprovalRun? Ansible { get; set; }
    /// <summary>The same for a run of one of Fleet's own.</summary>
    public ApprovalRun? Playbook { get; set; }
    public bool UnusualCharacters { get; set; }
    /// <summary>The job this is, when the command is exactly Fleet's own for it.</summary>
    public string? Task { get; set; }
}

public sealed class Condition
{
    public string Label { get; set => field = value ?? ""; } = "";
    public string Value { get; set => field = value ?? ""; } = "";
    /// <summary>It is something one could type.</summary>
    public bool Code { get; set; }
}

public sealed class ApprovalRun
{
    public string RunId { get; set => field = value ?? ""; } = "";
    public string Playbook { get; set => field = value ?? ""; } = "";
    public string Title { get; set => field = value ?? ""; } = "";
}

public sealed class Approvals
{
    [JsonPropertyName("approvals")]
    public List<Approval> Items { get; set => field = value ?? []; } = [];
}

public sealed class Decision
{
    public required string Id { get; init; }
    [JsonPropertyName("decision")]
    public required string Verdict { get; init; }
    public string Reason { get; init; } = "";
}

public sealed class AlertChange
{
    public required IReadOnlyList<string> Ids { get; init; }
    public required string Action { get; init; }
    public int? Minutes { get; init; }
}

public sealed class ServiceAction
{
    public required string Server { get; init; }
    public required string Unit { get; init; }
    public required string Action { get; init; }
    public bool Confirm { get; init; }
}

public sealed class Updates
{
    public string Current { get; set => field = value ?? ""; } = "";
    public string? Latest { get; set; }
    public bool Available { get; set; }
    public bool CanApply { get; set; }
    public string? ManagedBy { get; set; }
    public string? Command { get; set; }
    public string? Error { get; set; }
    public DateTimeOffset? CheckedAt { get; set; }
}

public sealed class Place
{
    public string Name { get; set => field = value ?? ""; } = "";
    public string PathStyle { get; set => field = value ?? ""; } = "";
    public string InitialRoot { get; set => field = value ?? ""; } = "";
    public string BrowseRoot { get; set => field = value ?? ""; } = "";
    public bool Reachable { get; set; }
    /// <summary>Whether "A" and "a" are the same name there.</summary>
    public bool CaseInsensitive { get; set; }
}

public sealed class Places
{
    public Place Local { get; set => field = value ?? new(); } = new();
    public List<Place> Servers { get; set => field = value ?? []; } = [];
}

public sealed class Folder
{
    public string Path { get; set => field = value ?? ""; } = "";
    public List<FolderEntry> Entries { get; set => field = value ?? []; } = [];
    /// <summary>How many more the server has named in a way that a file can't be called.</summary>
    public int LeftOut { get; set; }
}

public sealed class FolderEntry
{
    public string Name { get; set => field = value ?? ""; } = "";
    public string Path { get; set => field = value ?? ""; } = "";
    public long Size { get; set; }
    public bool IsDir { get; set; }
    public uint Mode { get; set; }
    public string? Type { get; set; }
    public DateTimeOffset? ModTime { get; set; }
}

/// <summary>The beginning of a file as text.</summary>
/// <summary>A whole text file, and by what to recognise it when it is written back.</summary>
public sealed class TextFile
{
    public string Content { get; set => field = value ?? ""; } = "";
    public string Sha256 { get; set => field = value ?? ""; } = "";
}

public sealed class Preview
{
    public string Content { get; set => field = value ?? ""; } = "";
    public bool Truncated { get; set; }
    public bool Binary { get; set; }
}

public sealed class Transfer
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string Label { get; set => field = value ?? ""; } = "";
    public double Percent { get; set; }
    public long BytesDone { get; set; }
    public long TotalBytes { get; set; }
    public bool Done { get; set; }
    public bool Cancelled { get; set; }
    public string? Error { get; set; }
}

public sealed class Terminal
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string State { get; set => field = value ?? ""; } = "";
    public string? Error { get; set; }
}

public sealed class TerminalAnswer
{
    public Terminal Session { get; set => field = value ?? new(); } = new();
}

/// <summary>A fleet command the daemon runs.</summary>
public sealed class Run
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string State { get; set => field = value ?? ""; } = "";
    public string? Error { get; set; }
}

public sealed class RunAnswer
{
    public Run Run { get; set => field = value ?? new(); } = new();
}

public sealed class RunRequest
{
    public required IReadOnlyList<string> Path { get; init; }
    public IReadOnlyList<string> Args { get; init; } = [];
    /// <summary>The only way for a secret; never the arguments.</summary>
    public string Stdin { get; init; } = "";
}

public sealed class RunChunk
{
    public string Stream { get; set => field = value ?? ""; } = "";
    public string Text { get; set => field = value ?? ""; } = "";
}

public sealed class IdAnswer
{
    public string Id { get; set => field = value ?? ""; } = "";
}

public sealed class Change
{
    public List<string> Topics { get; set => field = value ?? []; } = [];
}

public sealed class LogLines
{
    public List<string> Lines { get; set => field = value ?? []; } = [];
    public long Dropped { get; set; }
}

public sealed class LogEnd
{
    public ErrorDetail? Error { get; set; }
}

public sealed class ErrorAnswer
{
    public ErrorDetail? Error { get; set; }
}

public sealed class ErrorDetail
{
    public string Code { get; set => field = value ?? ""; } = "";
    public string Message { get; set => field = value ?? ""; } = "";
    public string? Hint { get; set; }
    /// <summary>The step of a playbook it is about, from 0, and the field in it.</summary>
    public int? Step { get; set; }
    public string? Field { get; set; }
    /// <summary>What a yes would agree to.</summary>
    public List<Condition>? Conditions { get; set; }
}
