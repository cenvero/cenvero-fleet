// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Globalization;

namespace Fleet.Core;

/// <summary>What the app says about a server at first sight.</summary>
public enum Health { Ok, Attention, Offline, Pending }

/// <summary>A server as it is shown. Shares are from 0 to 1, null when there is no reading.</summary>
public sealed record Server(string Name, string Group, string Platform, string Doing, Health Health, double? Cpu, double? Memory, double? Disk, string Uptime, IReadOnlyList<double> CpuHistory, string Os = "")
{
    public bool IsWindows => Os == "windows";
    /// <summary>It connects to Fleet, not Fleet to it.</summary>
    public bool CallsHome { get; init; }
    /// <summary>The agent has no terminal on Windows, and none for a server that connects by itself.</summary>
    public bool HasTerminal => !IsWindows && !CallsHome;
    public bool HasTunnels => !CallsHome;
    /// <summary>Labels of the person's own. One of them says which group it is in.</summary>
    public TagSet Tags { get; init; } = [];
    /// <summary>For how many seconds it has been running, to sort by.</summary>
    public double? UpFor { get; init; }

    /// <summary>For a screen reader: the whole row in one sentence.</summary>
    public string Sentence => Health == Health.Offline
        ? $"{Name}, {Doing}"
        : $"{Name}, {Doing}, processor {Cpu.Percent()}, memory {Memory.Percent()}, disk {Disk.Percent()}, up {Uptime}";
}

public enum InsightKind { DiskFull, Offline, Memory, ServiceFailed, Approval, Update, Alert, Question }

public sealed record InsightStep(string Id, string Title, string? Unit = null, string? Approval = null, IReadOnlyList<string>? Alerts = null, string? Run = null);

/// <summary>
/// Something that needs the user, with what they can do about it. Server is
/// empty when it is not about one. Series are the readings that show it, from
/// 0 to 1, oldest first; null where none came in.
/// </summary>
public sealed record Insight(string Id, string Server, InsightKind Kind, string Title, string Detail, IReadOnlyList<double?> Series, IReadOnlyList<InsightStep> Steps)
{
    /// <summary>The open alerts it includes.</summary>
    public IReadOnlyList<string> Alerts { get; init; } = [];
}

public enum ActivityKind { Exec, Playbook, Deploy, Transfer, Service, Alert, Offline, Online, Reboot, Config }

public sealed record Activity(DateTimeOffset At, ActivityKind Kind, string? Server, string Title, string Detail)
{
    /// <summary>The job this was, when it was one of Fleet's own. Its title says what was done then.</summary>
    public string? Task { get; init; }
    /// <summary>A command somebody typed.</summary>
    public bool IsCommand => Kind == ActivityKind.Exec && Task is null && Server is not null;
    /// <summary>The detail for one line. Of a long path only the end says something there.</summary>
    public string Brief => Wording.Brief(Detail);
    public bool IsTrouble => Kind is ActivityKind.Offline or ActivityKind.Alert;
}

public sealed record LoadRow(string Server, IReadOnlyList<double?> Load)
{
    public IReadOnlyList<double?> Memory { get; init; } = [];
    public IReadOnlyList<double?> Disk { get; init; } = [];
}

/// <summary>The last hours of every server in equal steps.</summary>
public sealed record Past(DateTimeOffset From, DateTimeOffset To, IReadOnlyList<LoadRow> Rows, IReadOnlyList<Activity> Events)
{
    public static Past Empty { get; } = new(DateTimeOffset.Now.AddDays(-1), DateTimeOffset.Now, [], []);

    public int Steps => Rows.Count > 0 ? Rows[0].Load.Count : 0;

    /// <summary>Where a moment lies between From (0) and To (1).</summary>
    public double Position(DateTimeOffset at) => To > From ? Math.Clamp((at - From) / (To - From), 0, 1) : 0;
    public DateTimeOffset At(double position) => From + (To - From) * Math.Clamp(position, 0, 1);
}

/// <summary>Servers that gave the same answer to a command. Status is ok, failed, timeout, error, blocked, staged or cancelled.</summary>
public sealed record Answer(IReadOnlyList<string> Servers, string Status, int ExitCode, string Output);

/// <summary>IsLink: it points somewhere else, to a file or a folder.</summary>
public sealed record FileEntry(string Name, string Path, bool IsFolder, bool IsLink, long Size, string Changed)
{
    private static readonly string[] Archives = [".zip", ".tar", ".tar.gz", ".tgz", ".tar.bz2", ".tbz2", ".tar.xz", ".txz"];
    /// <summary>Its name as it is shown.</summary>
    public string Shown => FileNames.Shown(Name);
    /// <summary>Something Fleet can unpack.</summary>
    public bool IsArchive => !IsFolder && Archives.Any(end => Name.EndsWith(end, StringComparison.OrdinalIgnoreCase));
    /// <summary>When it was changed last.</summary>
    public DateTimeOffset? At { get; init; }
    /// <summary>What the daemon says about who may do what with it, see FileRights.</summary>
    public uint Mode { get; init; }
    /// <summary>Servers that are not Windows ones hide what begins with a dot.</summary>
    public bool IsHidden => Name.StartsWith('.');
    private static readonly string[] Pictures = [".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp"];
    /// <summary>A picture that can be shown beside the list. The daemon gives none above 25 MB.</summary>
    public bool IsPicture => !IsFolder && Size <= 25 << 20 && Pictures.Any(end => Name.EndsWith(end, StringComparison.OrdinalIgnoreCase));
    /// <summary>What can be changed as text has at most 2 MB.</summary>
    public const long MostText = 2 << 20;
}

public static class Numbers
{
    /// <summary>0.42 as "42%".</summary>
    public static string Percent(this double share) => $"{Math.Round(share * 100, MidpointRounding.AwayFromZero):0}%";
    public static string Percent(this double? share) => share?.Percent() ?? "–";

    /// <summary>A size in a list of files: whole KB, and one that has begun counts.</summary>
    public static string Kilobytes(long size) => $"{((size + 1023) / 1024).ToString("N0", CultureInfo.CurrentCulture)} KB";

    /// <summary>A size as Windows counts it and a person would say it: "330 GB", "12.3 MB".</summary>
    public static string Bytes(long size)
    {
        string[] units = ["bytes", "KB", "MB", "GB", "TB", "PB"];
        var value = (double)size;
        var unit = 0;
        // 1023.96 KB is shown as 1 MB and not as 1024 KB.
        while (value >= (unit == 0 ? 1024 : 1023.5) && unit < units.Length - 1) { value /= 1024; unit++; }
        return unit == 0 ? $"{size} {(size == 1 ? "byte" : "bytes")}" : $"{value.ToString(value < 99.95 ? "0.#" : "0", CultureInfo.CurrentCulture)} {units[unit]}";
    }
}
