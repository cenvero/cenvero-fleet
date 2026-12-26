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
            health == Health.Offline ? "–" : Duration(row.Metrics?.UptimeSeconds), [.. (history ?? []).OfType<double>()], row.Os ?? "");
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
        if (!string.IsNullOrEmpty(row.System)) return row.System;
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

    /// <summary>The detail with its times as the user's settings have them.</summary>
    private static string Words(Api.InsightItem item)
    {
        if (item.Pattern is not { } text) return item.Detail;
        for (var i = 0; i < item.Times.Count; i++) text = text.Replace($"{{{i}}}", Wording.Moment(item.Times[i], DateTimeOffset.Now));
        return text;
    }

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
        // What a day will not make worse can wait for one.
        if (kind is InsightKind.DiskFull or InsightKind.Memory or InsightKind.ServiceFailed or InsightKind.Alert && steps.Count > 0) steps = [.. steps.Where(s => s.Id != "ack-alerts").Take(2), new InsightStep("later", "Remind me tomorrow")];
        return new Insight(item.Id, item.Server ?? "", kind, item.Title, Words(item), Even(item.Series), [.. steps.Take(3)]) { Alerts = item.AlertIds };
    }

    /// <summary>A playbook that waits for an answer is a matter for the user, too.</summary>
    public static Insight ToInsight(this Ansible.Run run) => new($"question:{run.Id}:{run.Question!.Id}:{string.Join(',', run.Question.Servers)}", "", InsightKind.Question, $"“{run.Heading}” waits for your answer",
        run.Question.Text, [], [new InsightStep("answer", "Look at it", Run: run.Id)]);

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
        return servers.Select(server => new Activity(item.At, kind, server, item.Title, item.Detail) { Task = item.Task });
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
    /// <summary>
    /// What happened to files, with their names instead of whole paths:
    /// "/srv/a.txt -> /srv/b.txt" is "a.txt to b.txt". The reason of a failure, after a colon, is left out.
    /// </summary>
    public static string FileNames(string detail)
    {
        var end = detail.IndexOf(": ", StringComparison.Ordinal);
        var paths = end < 0 ? detail : detail[..end];
        static string Name(string path) => path.TrimEnd('/', '\\') is { Length: > 0 } whole ? whole[(whole.LastIndexOfAny(['/', '\\']) + 1)..] : path;
        return string.Join(" to ", paths.Split(" -> ").Select(Name).Distinct());
    }

    /// <summary>Who has asked, in words: "token:deploy" is the token of that name, "PC\ada (app)" is ada in the app.</summary>
    public static string Who(string name)
    {
        if (name.StartsWith("token:", StringComparison.Ordinal)) return $"the token “{name[6..]}”";
        name = name[(name.IndexOf('\\') + 1)..];
        return name.EndsWith(" (app)", StringComparison.Ordinal) ? name[..^6] + " in the app" : name;
    }

    private static readonly CultureInfo Plain = CultureInfo.InvariantCulture;
    private static readonly string[] Words = ["No", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine", "Ten", "Eleven", "Twelve"];

    public static string Spelled(int n) => n >= 0 && n < Words.Length ? Words[n] : n.ToString(Plain);

    /// <summary>
    /// How things are, in one sentence and one more. Resting are servers that nobody has to look
    /// at but that do not run either: not installed yet, or known to be off.
    /// </summary>
    public static (string Title, string More) Fleet(int servers, int troubled, int resting = 0)
    {
        if (servers == 0) return ("No servers yet", "Add the first one, and it shows up here.");
        var calm = servers - troubled - resting;
        return troubled + resting == 0
            ? ("All is well", calm == 1 ? "Your server is running normally." : $"All {Spelled(calm).ToLowerInvariant()} servers are running normally.")
            : (troubled == 1 ? "One server needs you" : troubled > 1 ? $"{Spelled(troubled)} servers need you" : resting == 1 ? "One server is not running" : $"{Spelled(resting)} servers are not running",
               calm == 0 ? "" : calm == 1 ? "The other one is running normally." : $"The other {Spelled(calm).ToLowerInvariant()} are running normally.");
    }

    /// <summary>How far something is that says "Installing 9 of 14"; null when it does not say.</summary>
    public static double? Share(string? words)
    {
        if (words is null) return null;
        var parts = words.Split(' ');
        for (var i = 1; i < parts.Length - 1; i++)
            if (parts[i] == "of" && int.TryParse(parts[i - 1], NumberStyles.None, Plain, out var done) && int.TryParse(parts[i + 1].TrimEnd(',', '.'), NumberStyles.None, Plain, out var all) && all > 0) return Math.Clamp((double)done / all, 0, 1);
        return null;
    }

    /// <summary>What the course of a reading says, for people who do not want to read a curve. From 0 to 1, oldest first.</summary>
    public static string Course(IReadOnlyList<double?>? series, double? now)
    {
        if (now is null) return "No reading yet";
        var known = (series ?? []).OfType<double>().ToList();
        if (known.Count < 6) return "The curve starts with the next readings";
        var middle = known.Order().ElementAt(known.Count / 2);
        // A peak is well above the usual, and over again.
        var peaks = 0;
        var up = false;
        foreach (var value in known)
        {
            var high = value > middle + (up ? 0.08 : 0.14);
            if (high && !up) peaks++;
            up = high;
        }
        if (peaks is > 0 and <= 3) return up ? "Busier than usual" : peaks switch { 1 => "One short peak today", 2 => "Two short peaks today", _ => "Three short peaks today" };
        if (peaks > 3) return "Up and down all day";
        var third = Math.Max(1, known.Count / 3);
        var change = known.TakeLast(third).Average() - known.Take(third).Average();
        return change > 0.04 ? "Slowly rising" : change < -0.04 ? "Slowly falling" : middle > 0.75 ? "High all day" : middle < 0.12 ? "Quiet all day" : "The same all day";
    }

    /// <summary>A long sentence in two lines of about the same length, as it looks best in large type.</summary>
    public static string InTwo(string sentence)
    {
        if (sentence.Length <= 19 || sentence.Contains('\n')) return sentence;
        var best = -1;
        for (var at = sentence.IndexOf(' '); at > 0; at = sentence.IndexOf(' ', at + 1))
            if (best < 0 || Math.Abs(sentence.Length - 1 - 2 * at) < Math.Abs(sentence.Length - 1 - 2 * best)) best = at;
        return best < 0 ? sentence : sentence[..best] + "\n" + sentence[(best + 1)..];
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
        // Those that never had their turn have not finished either.
        var bad = run.Recap.Count(r => r.Status is "failed" or "unreachable" or "skipped" or "");
        return run.State switch
        {
            "running" => run.CurrentTask is { Length: > 0 } task ? $"Now: {task}" : $"{kind} in progress",
            "waiting" => "Waits for approval",
            "asking" => "Waits for your answer",
            "interrupted" => $"{kind} {when} was cut off, because Fleet was stopped",
            "succeeded" => run.Recap.Any(r => r.Changed > 0) ? $"{kind} {when}. Everything worked." : $"{kind} {when}. Nothing had to change.",
            "failed" when run.Servers.Count == 1 => $"{kind} {when}. It did not work.",
            "failed" => $"{kind} {when}. {run.Servers.Count - bad} of {run.Servers.Count} servers finished.",
            // The daemon gives the reason as the rest of a sentence.
            "canceled" when run.Error is { Length: > 0 } why => char.IsLower(why[0]) ? $"{kind} {when}. It stopped, because {why.TrimEnd('.')}." : $"{kind} {when}, stopped. {why}",
            "canceled" => $"{kind} {when}, stopped",
            _ => string.IsNullOrEmpty(run.Error) ? $"{kind} {when} did not work" : run.Error,
        };
    }

    /// <summary>Times and dates are as the user has set them in Windows.</summary>
    public static string Clock(DateTimeOffset at) => at.ToLocalTime().ToString("t", CultureInfo.CurrentCulture);
    public static string Day(DateTimeOffset at) => at.ToLocalTime().ToString(CultureInfo.CurrentCulture.DateTimeFormat.MonthDayPattern.Replace("MMMM", "MMM"), CultureInfo.CurrentCulture);

    /// <summary>The time for today, the date for older ones.</summary>
    public static string Moment(DateTimeOffset at, DateTimeOffset now)
    {
        at = at.ToLocalTime();
        now = now.ToLocalTime();
        return at.Date == now.Date ? Clock(at) : now - at < TimeSpan.FromDays(300) ? $"{Day(at)}, {Clock(at)}" : at.ToString("d", CultureInfo.CurrentCulture);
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

    /// <summary>
    /// What went wrong while updating the app or installing fleet, in words that
    /// help. The helper's own text is for engineers and shown on request.
    /// </summary>
    public static string UpdateProblem(string text)
    {
        bool Says(params string[] some) => some.Any(s => text.Contains(s, StringComparison.OrdinalIgnoreCase));
        if (Says("you may not change", "access is denied", "permission denied")) return "Windows does not let you change the folder it is in.";
        if (Says("no space", "not enough space", "disk is full")) return "There is no room left on this PC.";
        if (Says("no such host", "dial tcp", "timeout", "deadline exceeded", "connection refused", "connection reset", "network is unreachable", "wsarecv", "tls handshake")) return "The update server can’t be reached. Is this PC online?";
        if (Says("404", "is not available for")) return "There is no release for this PC yet. Try again another day.";
        if (Says("status 5", "status 429")) return "The update server has trouble right now. Try again later.";
        if (Says("signature", "sha-256", "checksum", "signed", "rollback", "older than")) return "The download did not pass the check of its signatures. Nothing was changed.";
        if (Says("in use")) return "Something still uses the app’s files. Close the app everywhere and try again.";
        return "That did not work. Nothing was changed.";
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

    /// <summary>The folder something is in; the top is in itself.</summary>
    public string Parent(string path)
    {
        var at = path.TrimEnd(Separator).LastIndexOf(Separator);
        return at < 0 ? path : at == 0 || (Windows && at == 2) ? path[..(at + 1)] : path[..at];
    }

    public string Child(string folder, string name) => folder.EndsWith(Separator) ? folder + name : folder + Separator + name;
}
