// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.Core;

/// <summary>From which share on Fleet warns about a reading, and from which it is urgent.</summary>
public readonly record struct Limit(double Warning, double Critical);

/// <summary>The limits somebody has set, or the ones that count until then.</summary>
public sealed record Limits(Limit Cpu, Limit Memory, Limit Disk)
{
    public static Limits Usual { get; } = new(new(0.80, 0.90), new(0.85, 0.95), new(0.85, 0.95));
}

/// <summary>The limits as the daemon tells them, in percent.</summary>
public sealed class AlertLimits
{
    public sealed class Pair
    {
        public double Warning { get; set; }
        public double Critical { get; set; }
    }

    public Pair? Cpu { get; set; }
    public Pair? Memory { get; set; }
    public Pair? Disk { get; set; }
    /// <summary>After how many hours one is told again; 0 is never.</summary>
    public int RepeatHours { get; set; }

    public Limits ToLimits()
    {
        static Limit One(Pair? told, Limit usual) => told is { Warning: > 0, Critical: > 0 } ? new(told.Warning / 100, told.Critical / 100) : usual;
        return new(One(Cpu, Limits.Usual.Cpu), One(Memory, Limits.Usual.Memory), One(Disk, Limits.Usual.Disk));
    }
}

/// <summary>A reading with what one needs to judge it: where it usually is, and where the limit is. All from 0 to 1.</summary>
public readonly record struct Reading(double? Value, Limit Limit, (double Low, double High)? Usual = null)
{
    private const int Enough = 12;

    public bool IsHigh => Value >= Limit.Warning;
    public bool IsUrgent => Value >= Limit.Critical;

    /// <summary>Where eight of ten readings lie; null when there are too few to say.</summary>
    public static (double Low, double High)? Range(IEnumerable<double?>? series)
    {
        List<double> known = [.. (series ?? []).OfType<double>().Order()];
        return known.Count < Enough ? null : (known[(int)Math.Round((known.Count - 1) * 0.1)], known[(int)Math.Round((known.Count - 1) * 0.9)]);
    }

    public static Reading Of(double? value, Limit limit, IEnumerable<double?>? series) => new(value, limit, Range(series));

    /// <summary>For a screen reader and a tooltip.</summary>
    public string Words => Value is null ? "no reading" : $"{Value.Percent()}{(IsHigh ? $", above the limit of {(IsUrgent ? Limit.Critical : Limit.Warning).Percent()}" : "")}{(Usual is { } usual ? $", usually {usual.Low.Percent()} to {usual.High.Percent()}" : "")}";
}

/// <summary>
/// Something that needs a person, as one line: which servers, what it is, why, since when.
/// Several that were lost at the same moment have one cause and are one problem.
/// </summary>
public sealed record Problem(IReadOnlyList<string> Servers, Insight Insight, bool IsLost, string Text, string Why, string Since)
{
    /// <summary>When it began, if that is known.</summary>
    public DateTimeOffset? At { get; init; }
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
                lines.Add(new(names, first, true, $"{names.Count} servers lost their connection at {Wording.Clock(at!.Value)}", Names(names), Wording.Span(now - at.Value)) { At = at });
                lost.RemoveRange(0, same.Count);
                continue;
            }
            lines.Add(new([first.Server], first, true, Lost(at), first.Detail, at is null ? "" : Wording.Span(now - at.Value)) { At = at });
            lost.RemoveAt(0);
        }
        foreach (var (insight, server, at) in all.Where(p => p.Insight.Kind != InsightKind.Offline))
            lines.Add(new([server.Name], insight, false, Title(insight, server), insight.Detail, at is null ? "" : $"since {Wording.Moment(at.Value, now)}") { At = at });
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

/// <summary>Something that happened, on one server or the same on several within a few minutes.</summary>
public sealed record Told(Activity Event, IReadOnlyList<string> Servers)
{
    public static readonly TimeSpan Together = TimeSpan.FromMinutes(10);
    public DateTimeOffset At => Event.At;

    /// <summary>All events oldest first, the same one on several servers once.</summary>
    public static List<Told> All(IEnumerable<Activity> events)
    {
        List<(Activity Event, List<string> Servers)> all = [];
        foreach (var now in events.OrderBy(e => e.At))
        {
            var at = all.FindLastIndex(t => t.Event.Kind == now.Kind && t.Event.Title == now.Title && t.Event.Detail == now.Detail && now.At - t.Event.At < Together);
            if (at < 0) all.Add((now, now.Server is { } one ? [one] : []));
            else if (now.Server is { } also && !all[at].Servers.Contains(also)) all[at].Servers.Add(also);
        }
        return [.. all.Select(t => new Told(t.Event, t.Servers))];
    }
}

/// <summary>One thing that happened, in a line: a sign if it was trouble, what, and where.</summary>
public sealed record News(DateTimeOffset At, string Text, string Where, IReadOnlyList<string> Servers, bool IsTrouble)
{
    /// <summary>Lost or failed. Other trouble only needs a look.</summary>
    public bool IsBad => IsTrouble && (Text.EndsWith(" stopped answering", StringComparison.Ordinal) || Text.Contains("failed", StringComparison.OrdinalIgnoreCase));

    /// <summary>What happened since somebody last looked, oldest first, and a little of what was before, newest first.</summary>
    public static (List<News> New, List<News> Before) Since(Past past, DateTimeOffset looked, int most = 8, int before = 3)
    {
        // Only of playbooks the detail is told here, so only there it makes two things of one.
        List<News> all = [.. Told.All(past.Events.Select(e => e.Kind == ActivityKind.Playbook ? e : e with { Detail = "" })).Select(Of)];
        return ([.. all.Where(n => n.At > looked).TakeLast(most)], [.. all.Where(n => n.At <= looked).Reverse().Take(before)]);
    }

    private static News Of(Told told)
    {
        var (item, servers) = (told.Event, told.Servers);
        string name = servers.Count == 1 ? servers[0] : "", where = servers.Count > 1 ? $"{servers.Count} servers" : name;
        return item.Kind switch
        {
            ActivityKind.Offline when where.Length > 0 => new(item.At, $"{where} stopped answering", "", servers, true),
            ActivityKind.Online when where.Length > 0 => new(item.At, $"{where} answers again", "", servers, false),
            ActivityKind.Reboot when where.Length > 0 => new(item.At, $"{where} restarted", "", servers, false),
            // For a playbook its name says more than where it ran, unless it was several.
            ActivityKind.Playbook when item.Detail.Length > 0 => new(item.At, item.Title, servers.Count > 1 ? $"{item.Detail}, {where}" : item.Detail, servers, item.IsTrouble),
            _ => new(item.At, item.Title, item.Title.Contains(where, StringComparison.Ordinal) ? "" : where, servers, item.IsTrouble),
        };
    }
}

/// <summary>How the whole fleet is, in plain sentences, for people who do not read tables. The Mac app says the same.</summary>
public static class Plainly
{
    /// <summary>How many are fine, and what is with the first of the others.</summary>
    public static (string Title, string More) Fleet(IReadOnlyList<Server> servers, IReadOnlyList<Problem> problems)
    {
        if (servers.Count == 0) return ("No servers yet", "Add the first one, and it shows up here");
        var troubled = problems.SelectMany(p => p.Servers).ToHashSet(StringComparer.Ordinal);
        List<Server> others = [.. servers.Where(s => !troubled.Contains(s.Name) && s.Health != Health.Ok)];
        var fine = servers.Count(s => s.Health == Health.Ok && !troubled.Contains(s.Name));
        List<string> sentences = [.. problems.Select(Sentence), .. others.Select(s => s.Health switch { Health.Offline => $"{s.Name} does not answer", Health.Attention => $"{s.Name} needs a look", _ => $"{s.Name} has not answered yet" })];
        return (Fine(fine, servers.Count), Both(sentences));
    }

    /// <summary>The one sentence on top of the first page.</summary>
    public static string Fine(int fine, int all) => (fine, all) switch
    {
        (_, 0) => "No servers yet",
        (1, 1) => "Your server is fine",
        (2, 2) => "Both servers are fine",
        (0, 1) => "Your server needs you",
        (0, _) => $"None of your {Low(all)} servers is fine",
        var (f, a) when f == a => $"All {Low(a)} servers are fine",
        _ => $"{Wording.Spelled(fine)} of your {Low(all)} servers {(fine == 1 ? "is" : "are")} fine",
    };

    /// <summary>Two sentences as one: "a is offline, and the CPU of b is busy".</summary>
    public static string Both(IReadOnlyList<string> sentences) => sentences.Count switch
    {
        0 => "",
        1 => sentences[0],
        _ => $"{sentences[0]}, and {(sentences[1].StartsWith("The ", StringComparison.Ordinal) ? "t" + sentences[1][1..] : sentences[1])}",
    };

    private static string Sentence(Problem problem)
    {
        if (problem.IsLost) return problem.Servers.Count > 1 ? problem.Text : $"{problem.Name} stopped answering{(problem.At is { } at ? $" at {Wording.Clock(at)}" : "")}";
        return problem.Insight.Title.Contains(problem.Name, StringComparison.Ordinal) ? problem.Insight.Title : $"{problem.Insight.Title} on {problem.Name}";
    }

    private static string Low(int number) => Wording.Spelled(number).ToLowerInvariant();
}

/// <summary>
/// What a problem means for the person who sees it, and what usually helps. For those who meet it
/// the first time; the Mac app says the same.
/// </summary>
public sealed record Advice(string Means, string Helps)
{
    public static Advice? Of(InsightKind kind) => kind switch
    {
        InsightKind.DiskFull => new("When a disk is full, programs can no longer save anything. Databases stop, and signing in can fail.", "Find what takes the room. Old logs and old backups are usually what can go."),
        InsightKind.Offline => new("Fleet can neither see nor change this server. It may still be working for the people who use it.", "Try to reconnect. If it stays silent, see at your provider whether it is switched on."),
        InsightKind.Memory => new("When memory runs out, the system ends programs to save itself, often the largest one.", "See which service needs so much. Restarting that one frees the memory at once."),
        InsightKind.ServiceFailed => new("What this service does is not available at the moment.", "The last lines of its log usually say why it stopped. Then restart it."),
        InsightKind.Approval => new("Somebody asked for this. Nothing happens until you decide.", "Read what exactly runs, and on which servers."),
        _ => null,
    };
}

/// <summary>Words a newcomer may not know, each in one sentence. The Mac app says the same.</summary>
public static class Glossary
{
    public const string
        Cpu = "How busy the processor is. Short peaks are normal",
        Memory = "How much of the working memory is taken. Close to full makes a server slow",
        Disk = "How full the fullest disk is. A full disk stops programs",
        Agent = "The small program Fleet has put on the server. This is its version",
        Uptime = "How long the server has been running without a restart",
        OpenPorts = "The doors the firewall leaves open to the outside",
        Tags = "Labels of your own, to find servers and to choose them for playbooks",
        Updates = "Newer versions of installed software that wait to be installed",
        Address = "Where Fleet reaches the server",
        Services = "Programs that run in the background, such as a web server or a database",
        Folders = "What takes the most space on the disk";

    public static string? Explain(string word) => word switch
    {
        "CPU" => Cpu, "Memory" => Memory, "Disk" => Disk, "Agent" => Agent, "Uptime" => Uptime, "Open ports" => OpenPorts, "Tags" => Tags, "Updates" => Updates, "Address" => Address, _ => null,
    };
}
