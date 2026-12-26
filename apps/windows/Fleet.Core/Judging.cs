// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.Core;

/// <summary>From which share on a reading is a worry.</summary>
public static class Limits
{
    public const double Cpu = 0.95, Memory = 0.92, Disk = 0.85;
}

/// <summary>A reading with what one needs to judge it: where it usually is, and where the limit is. All from 0 to 1.</summary>
public readonly record struct Reading(double? Value, double Limit, (double Low, double High)? Usual = null)
{
    private const int Enough = 12;

    public bool IsHigh => Value >= Limit;

    /// <summary>Where eight of ten readings lie; null when there are too few to say.</summary>
    public static (double Low, double High)? Range(IEnumerable<double?>? series)
    {
        List<double> known = [.. (series ?? []).OfType<double>().Order()];
        return known.Count < Enough ? null : (known[(int)Math.Round((known.Count - 1) * 0.1)], known[(int)Math.Round((known.Count - 1) * 0.9)]);
    }

    public static Reading Of(double? value, double limit, IEnumerable<double?>? series) => new(value, limit, Range(series));

    /// <summary>For a screen reader and a tooltip.</summary>
    public string Words => Value is null ? "no reading" : $"{Value.Percent()}{(IsHigh ? $", above the limit of {Limit.Percent()}" : "")}{(Usual is { } usual ? $", usually {usual.Low.Percent()} to {usual.High.Percent()}" : "")}";
}

/// <summary>
/// Something that needs a person, as one line: which servers, what it is, why, since when.
/// Several that were lost at the same moment have one cause and are one problem.
/// </summary>
public sealed record Problem(IReadOnlyList<string> Servers, Insight Insight, bool IsLost, string Text, string Why, string Since)
{
    private const int Many = 3, MostNames = 12;
    private static readonly TimeSpan Together = TimeSpan.FromMinutes(2);

    public string Name => Servers.Count == 1 ? Servers[0] : $"{Servers.Count} servers";

    /// <summary>Lost ones first, then in the order they were told.</summary>
    public static List<Problem> Of(IEnumerable<Insight> insights, IReadOnlyList<Server> servers, Past past, DateTimeOffset now)
    {
        var byName = servers.DistinctBy(s => s.Name).ToDictionary(s => s.Name);
        List<(Insight Insight, Server Server, DateTimeOffset? At)> all = [.. insights.Where(i => byName.ContainsKey(i.Server)).DistinctBy(i => i.Server).Select(i => (i, byName[i.Server], Begun(i, past)))];
        List<Problem> lines = [];
        var lost = all.Where(p => p.Insight.Kind == InsightKind.Offline).OrderBy(p => p.At ?? DateTimeOffset.MaxValue).ToList();
        while (lost.Count > 0)
        {
            var (first, _, at) = lost[0];
            var same = lost.TakeWhile(p => at is not null && p.At is not null && p.At - at <= Together).ToList();
            if (same.Count >= Many)
            {
                List<string> names = [.. same.Select(p => p.Server.Name)];
                lines.Add(new(names, first, true, $"{names.Count} servers lost their connection at {Wording.Clock(at!.Value)}", Names(names), Wording.Span(now - at.Value)));
                lost.RemoveRange(0, same.Count);
                continue;
            }
            lines.Add(new([first.Server], first, true, Lost(at), first.Detail, at is null ? "" : Wording.Span(now - at.Value)));
            lost.RemoveAt(0);
        }
        foreach (var (insight, server, at) in all.Where(p => p.Insight.Kind != InsightKind.Offline))
            lines.Add(new([server.Name], insight, false, Title(insight, server), insight.Detail, at is null ? "" : $"since {Wording.Moment(at.Value, now)}"));
        return lines;
    }

    public static string Lost(DateTimeOffset? at) => at is null ? "Unreachable" : $"Unreachable since {Wording.Clock(at.Value)}";

    /// <summary>The names of servers one by one, and how many more there are.</summary>
    public static string Names(IReadOnlyList<string> names) => string.Join(", ", names.Take(MostNames)) + (names.Count > MostNames ? $" and {names.Count - MostNames} more" : "");

    /// <summary>When it began, as far as the events tell.</summary>
    private static DateTimeOffset? Begun(Insight insight, Past past)
    {
        if (insight.Kind == InsightKind.Offline) return past.Events.LastOrDefault(e => e.Server == insight.Server && e.Kind == ActivityKind.Offline)?.At;
        // A server can have several alerts at a time; the one that is about the same thing counts.
        var word = insight.Kind switch { InsightKind.DiskFull => "disk", InsightKind.Memory => "memory", InsightKind.ServiceFailed => "failed", _ => "" };
        return past.Events.LastOrDefault(e => e.Server == insight.Server && e.Kind == ActivityKind.Alert && e.Title.Contains(word, StringComparison.OrdinalIgnoreCase))?.At;
    }

    /// <summary>What it is, without the name that stands beside it, and with the reading if there is one.</summary>
    public static string Title(Insight insight, Server server)
    {
        var text = insight.Title.StartsWith(server.Name + " ", StringComparison.Ordinal) ? insight.Title[(server.Name.Length + 1)..] : insight.Title;
        if (insight.Kind == InsightKind.DiskFull && server.Disk is { } disk)
        {
            var at = text.IndexOf("full in ", StringComparison.Ordinal);
            return $"Disk {disk.Percent()}{(at >= 0 ? ", " + text[at..] : "")}";
        }
        if (insight.Kind == InsightKind.Memory && server.Memory is { } memory) return $"Memory {memory.Percent()}";
        return text.Length > 0 ? char.ToUpperInvariant(text[0]) + text[1..] : text;
    }
}

/// <summary>One thing that happened, in a line: a sign if it was trouble, what, and where.</summary>
public sealed record News(DateTimeOffset At, string Text, string Where, IReadOnlyList<string> Servers, bool IsTrouble)
{
    /// <summary>Lost or failed. Other trouble only needs a look.</summary>
    public bool IsBad => IsTrouble && (Text.EndsWith(" lost", StringComparison.Ordinal) || Text.Contains("failed", StringComparison.OrdinalIgnoreCase));

    /// <summary>What happened since somebody last looked, oldest first, and a little of what was before, newest first.</summary>
    public static (List<News> New, List<News> Before) Since(Past past, DateTimeOffset looked, int most = 8, int before = 3)
    {
        List<News> all = [.. past.Events.GroupBy(e => (e.At, e.Kind, e.Title, e.Detail)).Select(Of).OrderBy(n => n.At)];
        return ([.. all.Where(n => n.At > looked).TakeLast(most)], [.. all.Where(n => n.At <= looked).Reverse().Take(before)]);
    }

    private static News Of(IGrouping<(DateTimeOffset At, ActivityKind Kind, string Title, string Detail), Activity> same)
    {
        List<string> servers = [.. same.Select(e => e.Server).OfType<string>().Distinct()];
        var (at, kind, title, detail) = same.Key;
        var name = servers.Count == 1 ? servers[0] : "";
        var where = servers.Count > 1 ? $"{servers.Count} servers" : name;
        return kind switch
        {
            ActivityKind.Offline => new(at, name.Length > 0 ? $"{name} lost" : $"{where} lost", "", servers, true),
            ActivityKind.Online => new(at, $"{where} answers again", "", servers, false),
            ActivityKind.Reboot => new(at, $"{where} restarted", "", servers, false),
            // For a playbook its name says more than where it ran.
            ActivityKind.Playbook when detail.Length > 0 => new(at, title, detail, servers, same.First().IsTrouble),
            _ => new(at, title, title.Contains(where, StringComparison.Ordinal) ? "" : where, servers, same.First().IsTrouble),
        };
    }
}

/// <summary>How the whole fleet is, in plain sentences, for people who do not read tables.</summary>
public static class Plainly
{
    /// <summary>How many are fine, and what is with the others.</summary>
    public static (string Title, string More) Fleet(IReadOnlyList<Server> servers, IReadOnlyList<Problem> problems)
    {
        if (servers.Count == 0) return ("No servers yet", "Add the first one, and it shows up here");
        var troubled = problems.SelectMany(p => p.Servers).ToHashSet(StringComparer.Ordinal);
        var silent = servers.Count(s => !troubled.Contains(s.Name) && s.Health == Health.Offline);
        var waiting = servers.Count(s => !troubled.Contains(s.Name) && s.Health == Health.Pending);
        var noted = servers.Count(s => !troubled.Contains(s.Name) && s.Health == Health.Attention);
        int all = servers.Count, fine = all - servers.Count(s => troubled.Contains(s.Name)) - silent - waiting - noted;
        var title = (fine, all) switch
        {
            (1, 1) => "Your server is fine",
            var (f, a) when f == a => $"All {Low(a)} of your servers are fine",
            (0, 1) => "Your server needs you",
            (0, _) => "None of your servers is fine",
            (1, _) => $"One of your {Low(all)} servers is fine",
            _ => $"{Wording.Spelled(fine)} of your {Low(all)} servers are fine",
        };
        var lost = problems.Where(p => p.IsLost).Sum(p => p.Servers.Count) + silent;
        var full = problems.Where(p => p.Insight.Kind == InsightKind.DiskFull).ToList();
        int memory = Of(InsightKind.Memory), service = Of(InsightKind.ServiceFailed);
        var other = problems.Count(p => !p.IsLost) - full.Count - memory - service + noted;
        List<string> rest = [];
        if (lost > 0) rest.Add($"{Low(lost)} cannot be reached");
        if (full is [var only]) rest.Add($"one runs out of space{When(only.Text)}");
        if (full.Count > 1) rest.Add($"{Low(full.Count)} run out of space");
        if (memory > 0) rest.Add($"{Low(memory)} {(memory == 1 ? "is" : "are")} short of memory");
        if (service > 0) rest.Add($"on {Low(service)} a service has failed");
        if (other > 0) rest.Add($"{Low(other)} {(other == 1 ? "needs" : "need")} a look");
        if (waiting > 0) rest.Add($"{Low(waiting)} {(waiting == 1 ? "has" : "have")} not answered yet");
        var more = rest.Count switch { 0 => "", 1 => rest[0], _ => string.Join(", ", rest.Take(rest.Count - 1)) + ", and " + rest[^1] };
        return (title, more.Length > 0 ? char.ToUpperInvariant(more[0]) + more[1..] : "");

        int Of(InsightKind kind) => problems.Count(p => !p.IsLost && p.Insight.Kind == kind);
    }

    /// <summary>Why something matters and what helps, for people who have not seen it before.</summary>
    public static string Matters(InsightKind kind) => kind switch
    {
        InsightKind.Offline => "What runs on it may not be reachable for others either. Try to reconnect, or check that it is switched on and has a network",
        InsightKind.DiskFull => "On a full disk databases stop and nothing can be saved. Delete what nobody needs, or give the server a larger disk",
        InsightKind.Memory => "Without free memory the system ends programs by itself. Restart what has grown, or give the server more memory",
        InsightKind.ServiceFailed => "What the service does is not available until it runs again. Its log says why it stopped, a restart often helps",
        _ => "",
    };

    private static string Low(int number) => Wording.Spelled(number).ToLowerInvariant();
    private static string When(string text) => text.IndexOf("full in ", StringComparison.Ordinal) is var at and >= 0 ? text[(at + 4)..] : "";
}
