// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Globalization;

namespace Fleet.Core;

/// <summary>From the daemon's answers to what the app shows.</summary>
public static class Mapping
{
    public static Server ToServer(this Api.ServerRow row, IReadOnlyList<double?>? history = null)
    {
        var health = row.Status switch
        {
            "online" => row.Alerts.Critical + row.Alerts.Warning > 0 ? Health.Attention : Health.Ok,
            "offline" or "install-failed" => Health.Offline,
            _ => Health.Pending,
        };
        double? Share(double? percent) => health == Health.Offline || percent is null ? null : Math.Clamp(percent.Value / 100, 0, 1);
        return new Server(row.Name, Group(row.Tags), Platform(row), Doing(row), health,
            Share(row.Metrics?.CpuPercent), Share(row.Metrics?.MemoryPercent), Share(row.Metrics?.DiskPercent),
            health == Health.Offline ? "–" : Duration(row.Metrics?.UptimeSeconds), [.. (history ?? []).OfType<double>()], row.Os == "windows");
    }

    private static readonly string[] GroupTags = ["env", "environment", "group"];

    /// <summary>The tag env (or environment, group) sorts servers into groups.</summary>
    public static string Group(IReadOnlyDictionary<string, string> tags)
    {
        var name = GroupTags.Select(t => tags.GetValueOrDefault(t)).FirstOrDefault(v => !string.IsNullOrEmpty(v));
        if (name is null) return "Servers";
        return name.ToLowerInvariant() switch
        {
            "prod" or "production" => "Production",
            "stage" or "staging" => "Staging",
            "dev" or "development" => "Development",
            "test" => "Test",
            _ => char.ToUpperInvariant(name[0]) + name[1..],
        };
    }

    private static string Platform(Api.ServerRow row)
    {
        var os = row.Os switch { "linux" => "Linux", "windows" => "Windows", "darwin" => "macOS", "freebsd" => "FreeBSD", null or "" => "System unknown", var other => other };
        return string.IsNullOrEmpty(row.Arch) ? os : $"{os} on {row.Arch}";
    }

    private static string Doing(Api.ServerRow row)
    {
        switch (row.Status)
        {
            case "offline": return "No answer";
            case "install-failed": return "Installation failed";
            case "reconcile-required": return "Setup unfinished";
            case "pending": return "Waiting for first contact";
        }
        if (row.Tags.GetValueOrDefault("role") is { Length: > 0 } role) return role;
        var telling = row.Tags.Where(t => !GroupTags.Contains(t.Key)).OrderBy(t => t.Key, StringComparer.Ordinal).Take(2).Select(t => t.Value).ToList();
        return telling.Count == 0 ? Platform(row) : string.Join(", ", telling);
    }

    public static string Duration(long? seconds) => seconds switch
    {
        null or <= 0 => "–",
        >= 2 * 86400 => $"{seconds / 86400} days",
        >= 86400 => "1 day",
        >= 3600 => $"{seconds / 3600} h",
        _ => $"{Math.Max(1, seconds.Value / 60)} min",
    };

    public static Insight ToInsight(this Api.InsightItem item)
    {
        var kind = item.Kind switch
        {
            "disk-full" => InsightKind.DiskFull,
            "offline" => InsightKind.Offline,
            "memory" => InsightKind.Memory,
            "service-failed" => InsightKind.ServiceFailed,
            "approval" => InsightKind.Approval,
            "update" => InsightKind.Update,
            _ => InsightKind.Alert,
        };
        List<InsightStep> steps = [.. item.Actions.Select(a => new InsightStep(a.Id, a.Label, a.Unit, a.ApprovalId, a.AlertIds))];
        if (kind == InsightKind.Offline) steps.Insert(0, new InsightStep("reconnect", "Try to reconnect"));
        return new Insight(item.Id, item.Server ?? "", kind, item.Title, item.Detail, Even(item.Series), [.. steps.Take(3)]);
    }

    /// <summary>Readings at any times as at most 60 equal steps.</summary>
    private static List<double?> Even(List<Api.InsightPoint> points) => points.Count <= 60
        ? [.. points.Select(p => (double?)p.Value / 100)]
        : [.. Enumerable.Range(0, 60).Select(i => (double?)points[i * (points.Count - 1) / 59].Value / 100)];

    /// <summary>One event per server, so that each server's row on the time line has it.</summary>
    public static IEnumerable<Activity> ToActivities(this Api.Event item)
    {
        var kind = Enum.TryParse<ActivityKind>(item.Kind, ignoreCase: true, out var known) ? known : ActivityKind.Exec;
        string? own = item.Server.Length > 0 ? item.Server : null;
        IEnumerable<string?> servers = item.Servers;
        if (item.Servers.Count == 0) servers = [own];
        return servers.Select(server => new Activity(item.At, kind, server, item.Title, item.Detail));
    }

    public static Past ToPast(this Api.History answer) => new(answer.From, answer.To,
        [.. answer.Servers.Select(s => new LoadRow(s.Name, [.. s.Cpu.Select(v => v is null ? (double?)null : Math.Clamp(v.Value / 100, 0, 1))]))],
        [.. answer.Events.SelectMany(ToActivities)]);

    /// <summary>
    /// The daemon keeps answers apart that differ only in how their lines end, as those
    /// of Windows and Linux do. Nobody can see that difference, so here they are one.
    /// </summary>
    public static List<Answer> ToAnswers(this IEnumerable<Api.ExecGroup> groups) =>
        [.. groups.Select(ToAnswer).GroupBy(a => (a.Status, a.ExitCode, a.Output)).Select(same => same.First() with { Servers = [.. same.SelectMany(a => a.Servers)] })];

    public static Answer ToAnswer(this Api.ExecGroup group) => new(group.Servers, group.Status, group.ExitCode ?? (group.Status == "ok" ? 0 : 1),
        string.Join('\n', new[] { group.Stdout, group.Stderr, group.Error }.Where(t => !string.IsNullOrEmpty(t)).Select(t => t!.ReplaceLineEndings("\n").TrimEnd('\n'))) + (group.Truncated ? "\n(The rest was too long to keep.)" : ""));

    public static FileEntry ToEntry(this Api.FolderEntry entry, DateTimeOffset now) => new(entry.Name, entry.Path, entry.IsDir, entry.Type == "symlink", entry.Size, entry.ModTime is { } time ? Wording.Moment(time, now) : "");
}

/// <summary>The app's sentences about how things are.</summary>
public static class Wording
{
    private static readonly CultureInfo Plain = CultureInfo.InvariantCulture;
    private static readonly string[] Words = ["No", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine", "Ten", "Eleven", "Twelve"];

    public static string Spelled(int n) => n >= 0 && n < Words.Length ? Words[n] : n.ToString(Plain);

    /// <summary>How things are, in one sentence and one more.</summary>
    public static (string Title, string More) Fleet(int servers, int troubled)
    {
        if (servers == 0) return ("No servers yet", "Add the first one, and it shows up here.");
        var calm = servers - troubled;
        return troubled == 0
            ? ("All is well", calm == 1 ? "Your server is running normally." : $"All {Spelled(calm).ToLowerInvariant()} servers are running normally.")
            : (troubled == 1 ? "One server needs you" : $"{Spelled(troubled)} servers need you",
               calm == 0 ? "" : calm == 1 ? "The other one is running normally." : $"The other {Spelled(calm).ToLowerInvariant()} are running normally.");
    }

    public static (string Title, string More) Story(Past past)
    {
        var trouble = past.Events.Where(e => e.IsTrouble).ToList();
        if ((trouble.FindLast(e => e.Kind == ActivityKind.Offline) ?? trouble.LastOrDefault()) is { Server: { } server } last)
        {
            var also = trouble.Select(e => e.Server).OfType<string>().Where(s => s != server).Distinct().Count();
            var calm = Math.Max(0, past.Rows.Count - 1 - also);
            List<string> more = [];
            if (also > 0) more.Add(calm == 0 ? (also == 1 ? "The other server had trouble, too." : "The others had trouble, too.") : also == 1 ? "Another server had trouble, too." : $"{also} others had trouble, too.");
            if (calm > 0) more.Add(also > 0 ? (calm == 1 ? "One carried on." : $"{calm} carried on.") : calm == 1 ? "The other server carried on." : $"The other {calm} servers carried on.");
            return ($"{server} {(last.Kind == ActivityKind.Offline ? "went quiet" : "had trouble")} at {Clock(last.At)}", string.Join(' ', more));
        }
        return ("A calm time", past.Events.Count switch
        {
            0 => "Nothing happened.",
            1 => "One thing happened, and no server had trouble.",
            var n => $"{n} things happened, and no server had trouble.",
        });
    }

    /// <summary>What the answers to a command have in common.</summary>
    public static string Answers(IReadOnlyList<Answer> answers, int asked)
    {
        if (answers.Count == 0) return "No answer";
        if (answers.Count == 1) return answers[0].Status == "ok" ? (asked == 1 ? "Done" : "All agree") : "It did not work";
        if (Common(answers) is not { } common) return asked == 2 ? "The two differ" : "Every server says something else";
        var rest = asked - common.Servers.Count;
        return $"{Spelled(common.Servers.Count)} agree, {Spelled(rest).ToLowerInvariant()} {(rest == 1 ? "is" : "are")} different";
    }

    /// <summary>What most servers answered; null when no answer came twice.</summary>
    public static Answer? Common(IReadOnlyList<Answer> answers) =>
        answers.MaxBy(a => a.Servers.Count) is { } most && (most.Servers.Count > 1 || answers.Count == 1) ? most : null;

    /// <summary>How a playbook's last run went.</summary>
    public static string Run(Ansible.Run? run, DateTimeOffset now)
    {
        if (run is null) return "Not run yet";
        string kind = run.Check ? "Trial run" : "Run", when = Ago(run.CreatedAt, now);
        var bad = run.Recap.Count(r => r.Status is "failed" or "unreachable");
        return run.State switch
        {
            "running" => run.CurrentTask is { Length: > 0 } task ? $"Now: {task}" : $"{kind} in progress",
            "waiting" => "Waits for approval",
            "succeeded" => run.Recap.Any(r => r.Changed > 0) ? $"{kind} {when}. Everything worked." : $"{kind} {when}. Nothing had to change.",
            "failed" => $"{kind} {when}. {run.Servers.Count - bad} of {run.Servers.Count} servers finished.",
            "canceled" => $"{kind} {when}, stopped",
            _ => string.IsNullOrEmpty(run.Error) ? $"{kind} {when} did not work" : run.Error,
        };
    }

    public static string Clock(DateTimeOffset at) => at.ToLocalTime().ToString("HH:mm", Plain);
    public static string Day(DateTimeOffset at) => at.ToLocalTime().ToString("d MMM", Plain);

    /// <summary>The time for today, the date for older ones.</summary>
    public static string Moment(DateTimeOffset at, DateTimeOffset now)
    {
        at = at.ToLocalTime();
        now = now.ToLocalTime();
        return at.Date == now.Date ? Clock(at) : now - at < TimeSpan.FromDays(300) ? $"{Day(at)}, {Clock(at)}" : at.ToString("d MMM yyyy", Plain);
    }

    public static string Ago(DateTimeOffset at, DateTimeOffset now)
    {
        var past = now - at;
        if (past < TimeSpan.FromMinutes(1)) return "just now";
        if (past < TimeSpan.FromHours(1)) return Some((int)past.TotalMinutes, "minute");
        if (past < TimeSpan.FromDays(1)) return Some((int)past.TotalHours, "hour");
        var days = (now.ToLocalTime().Date - at.ToLocalTime().Date).Days;
        return days <= 1 ? "yesterday" : days < 45 ? Some(days, "day") : Some(days / 30, "month");
        static string Some(int n, string unit) => n == 1 ? $"1 {unit} ago" : $"{n} {unit}s ago";
    }

    /// <summary>Text with every control or invisible character as a code, for commands that could hide something.</summary>
    public static string Escaped(string text) => string.Concat(text.EnumerateRunes().Select(rune => Rune(rune)));

    private static string Rune(System.Text.Rune rune) => System.Text.Rune.GetUnicodeCategory(rune) switch
    {
        UnicodeCategory.Control or UnicodeCategory.Format or UnicodeCategory.LineSeparator or UnicodeCategory.ParagraphSeparator
            or UnicodeCategory.PrivateUse or UnicodeCategory.OtherNotAssigned or UnicodeCategory.Surrogate => $"\\u{{{rune.Value:X4}}}",
        UnicodeCategory.SpaceSeparator when rune.Value != ' ' => $"\\u{{{rune.Value:X4}}}",
        _ => rune.ToString(),
    };
}

/// <summary>Paths of a server, which can have another form than this computer's.</summary>
public sealed record PathStyle(bool Windows)
{
    private char Separator => Windows ? '\\' : '/';

    /// <summary>The folders from the top to the path, each with its own path.</summary>
    public List<(string Name, string Path)> Parts(string path)
    {
        List<(string, string)> parts = [];
        var soFar = "";
        foreach (var part in path.Split(Separator, StringSplitOptions.RemoveEmptyEntries))
        {
            soFar += Windows && soFar.Length == 0 ? part : Separator + part;
            parts.Add((part, soFar.Contains(Separator) ? soFar : soFar + Separator));
        }
        return parts;
    }

    public string Child(string folder, string name) => folder.EndsWith(Separator) ? folder + name : folder + Separator + name;
}
