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
        return new Server(row.Name, GroupTag.Of(row.Tags)?.Name ?? GroupTag.Without, Platform(row), Doing(row), health,
            Share(row.Metrics?.CpuPercent), Share(row.Metrics?.MemoryPercent), Share(row.Metrics?.DiskPercent),
            health == Health.Offline ? "–" : Duration(row.Metrics?.UptimeSeconds), [.. (history ?? []).OfType<double>()], row.Os ?? "") { UpFor = health == Health.Offline ? null : row.Metrics?.UptimeSeconds, CallsHome = row.Mode == "reverse", Tags = new(row.Tags) };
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
        var telling = row.Tags.Where(t => !GroupTag.Keys.Contains(t.Key)).OrderBy(t => t.Key, StringComparer.Ordinal).Take(2).Select(t => t.Value).ToList();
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
        if (kind == InsightKind.Offline) steps.Insert(0, new InsightStep("reconnect", "Reconnect"));
        // What a day will not make worse can wait for one.
        if (kind is InsightKind.DiskFull or InsightKind.Memory or InsightKind.ServiceFailed or InsightKind.Alert && steps.Count > 0) steps = [.. steps.Where(s => s.Id != "ack-alerts").Take(2), new InsightStep("later", "Snooze")];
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
        [.. answer.Servers.Select(ToRow)],
        [.. answer.Events.SelectMany(ToActivities)]);

    public static LoadRow ToRow(this Api.HistoryRow row)
    {
        static List<double?> Shares(List<double?> percents) => [.. percents.Select(v => v is null ? (double?)null : Math.Clamp(v.Value / 100, 0, 1))];
        return new(row.Name, Shares(row.Cpu)) { Memory = Shares(row.Memory), Disk = Shares(row.Disk) };
    }

    /// <summary>
    /// The daemon keeps answers apart that differ only in how their lines end, as those
    /// of Windows and Linux do. Nobody can see that difference, so here they are one.
    /// </summary>
    public static List<Answer> ToAnswers(this IEnumerable<Api.ExecGroup> groups) =>
        [.. groups.Select(ToAnswer).GroupBy(a => (a.Status, a.ExitCode, a.Output)).Select(same => same.First() with { Servers = [.. same.SelectMany(a => a.Servers)] })];

    public static Answer ToAnswer(this Api.ExecGroup group) => new(group.Servers, group.Status, group.ExitCode ?? (group.Status == "ok" ? 0 : 1),
        string.Join('\n', new[] { group.Stdout, group.Stderr, group.Error }.Where(t => !string.IsNullOrEmpty(t)).Select(t => t!.ReplaceLineEndings("\n").TrimEnd('\n'))) + (group.Truncated ? "\n(The rest was too long to keep.)" : ""));

    public static FileEntry ToEntry(this Api.FolderEntry entry, DateTimeOffset now) => new(entry.Name, entry.Path, entry.IsDir, entry.Type == "symlink", entry.Size, entry.ModTime is { } time ? Wording.Moment(time, now) : "") { At = entry.ModTime, Mode = entry.Mode };
}

/// <summary>The app's sentences about how things are.</summary>
public static class Wording
{
    /// <summary>
    /// A detail for one line. Of a path only the end says something there: "/srv/shop/a.conf" is
    /// "a.conf", and of a copy it is where the file is now. The reason of a failure stays.
    /// </summary>
    public static string Brief(string detail)
    {
        var line = detail.ReplaceLineEndings(" ");
        static bool OnDrive(string text) => text.Length > 2 && char.IsAsciiLetter(text[0]) && text[1] == ':' && (text[2] is '\\' or '/');
        static bool IsPath(string text) => text.StartsWith('/') || OnDrive(text);
        if (!IsPath(line)) return line;
        const string To = " -> ";
        if (line.IndexOf(To, StringComparison.Ordinal) is >= 0 and var at && IsPath(line[(at + To.Length)..])) return Brief(line[(at + To.Length)..]);
        // What follows a path that failed is the reason, which can have paths, too.
        var isDrive = OnDrive(line);
        var end = line.IndexOf(':', isDrive ? 2 : 0);
        var path = end < 0 ? line : line[..end];
        var parts = path.Split(isDrive ? ['/', '\\'] : ['/'], StringSplitOptions.RemoveEmptyEntries);
        return (parts.Length > 0 ? parts[^1] : path) + line[path.Length..];
    }

    /// <summary>Who has asked, in words: "token:deploy" is the token of that name, "PC\ada (app)" is ada in the app.</summary>
    public static string Who(string? name, bool isShort = false)
    {
        if (string.IsNullOrEmpty(name)) return "someone";
        // In a narrow column the token is known by its name alone.
        if (isShort && name.StartsWith("token:", StringComparison.Ordinal)) return name[6..];
        if (name.StartsWith("token:", StringComparison.Ordinal)) return $"the token “{name[6..]}”";
        name = name[(name.IndexOf('\\') + 1)..];
        return name.EndsWith(" (app)", StringComparison.Ordinal) ? name[..^6] + " in the app" : name;
    }

    /// <summary>The servers by name, each with where it belongs: "web-01, web-02 (Production), stage-01 (Staging)".</summary>
    public static string Where(IEnumerable<string> names, IReadOnlyList<Server> servers, int most = 12)
    {
        var groups = servers.DistinctBy(s => s.Name).ToDictionary(s => s.Name, s => s.Group);
        List<string> all = [.. names.Distinct()];
        var shown = all.OrderBy(n => groups.GetValueOrDefault(n, ""), StringComparer.OrdinalIgnoreCase).ThenBy(n => n, StringComparer.OrdinalIgnoreCase).Take(most).GroupBy(n => groups.GetValueOrDefault(n, ""));
        return string.Join(", ", shown.Select(g => string.Join(", ", g) + (g.Key.Length > 0 ? $" ({g.Key})" : ""))) + (all.Count > most ? $" and {all.Count - most} more" : "");
    }

    /// <summary>How long a step took: "340 ms", "2.4 s", "3 min 12 s".</summary>
    public static string Took(long milliseconds) => milliseconds < 1000 ? $"{milliseconds} ms" : milliseconds < 60_000 ? string.Create(CultureInfo.CurrentCulture, $"{milliseconds / 1000.0:0.0} s") : $"{milliseconds / 60_000} min {milliseconds / 1000 % 60} s";

    /// <summary>How long something goes on: "41 s", "18 min", "2 h 49 min", "3 days".</summary>
    public static string Span(TimeSpan time) => time switch
    {
        { TotalSeconds: < 1 } => "0 s",
        { TotalMinutes: < 1 } => $"{(int)time.TotalSeconds} s",
        { TotalHours: < 1 } => $"{(int)time.TotalMinutes} min",
        { TotalDays: < 1 } => time.Minutes == 0 ? $"{(int)time.TotalHours} h" : $"{(int)time.TotalHours} h {time.Minutes} min",
        { TotalDays: < 2 } => "1 day",
        _ => $"{(int)time.TotalDays} days",
    };

    private static readonly CultureInfo Plain = CultureInfo.InvariantCulture;
    private static readonly string[] Words = ["No", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine", "Ten", "Eleven", "Twelve"];

    /// <summary>For the middle of a sentence. A name such as CPU stays as it is.</summary>
    public static string Low(string text) => text.Length > 1 && !char.IsUpper(text[1]) ? char.ToLowerInvariant(text[0]) + text[1..] : text;

    public static string Spelled(int n) => n >= 0 && n < Words.Length ? Words[n] : n.ToString(Plain);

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

    /// <summary>The folders from the top to the path, each with its own path. A share of a network is one of them, not two.</summary>
    public List<(string Name, string Path)> Parts(string path)
    {
        List<(string, string)> parts = [];
        var soFar = "";
        if (Windows && path.StartsWith(@"\\", StringComparison.Ordinal) && path[2..].Split(Separator, 3, StringSplitOptions.RemoveEmptyEntries) is [var pc, var share, .. var rest])
        {
            soFar = $@"\\{pc}\{share}";
            parts.Add((soFar, soFar + Separator));
            path = rest is [var more] ? more : "";
        }
        foreach (var part in path.Split(Separator, StringSplitOptions.RemoveEmptyEntries))
        {
            soFar += Windows && soFar.Length == 0 ? part : Separator + part;
            parts.Add((part, soFar.Contains(Separator) ? soFar : soFar + Separator));
        }
        return parts;
    }

    /// <summary>
    /// What somebody has typed as a place, seen from a folder; "~" is where the place begins. Null
    /// when it cannot be one.
    /// </summary>
    public string? Typed(string text, string folder, string start)
    {
        text = text.Trim().Trim('"').Trim();
        if (text.Length == 0) return null;
        if (Windows) text = text.Replace('/', '\\');
        if (text == "~" || text.StartsWith("~" + Separator, StringComparison.Ordinal)) text = start.TrimEnd(Separator) + text[1..] is { Length: > 0 } home ? home : $"{Separator}";
        string top;
        if (!Windows) top = "/";
        else if (text.StartsWith(@"\\", StringComparison.Ordinal)) return text.TrimEnd(Separator) is { Length: > 2 } share ? share : null;
        else if (text.Length >= 2 && text[1] == ':') { if (!char.IsAsciiLetter(text[0]) || text.Length > 2 && text[2] != Separator) return null; (top, text) = (char.ToUpperInvariant(text[0]) + @":\", text[2..] + (text.Length == 2 ? @"\" : "")); }
        else top = folder.Length >= 2 && folder[1] == ':' ? folder[..2] + Separator : "";
        if (!text.StartsWith(Separator)) text = folder.Length > top.Length ? folder[top.Length..].Trim(Separator) + Separator + text : text;
        if (top.Length == 0) return null;
        List<string> parts = [];
        foreach (var part in text.Split(Separator, StringSplitOptions.RemoveEmptyEntries))
        {
            if (part == ".") continue;
            if (part != "..") parts.Add(part); else if (parts.Count > 0) parts.RemoveAt(parts.Count - 1);
        }
        return top + string.Join(Separator, parts);
    }

    /// <summary>Whether two paths are the same place.</summary>
    public bool IsSame(string a, string b) => string.Equals(Trimmed(a), Trimmed(b), Windows ? StringComparison.OrdinalIgnoreCase : StringComparison.Ordinal);
    /// <summary>Whether something is a folder or in it, at any depth.</summary>
    public bool IsWithin(string path, string folder) => IsSame(path, folder) || path.StartsWith(Trimmed(folder) + Separator, Windows ? StringComparison.OrdinalIgnoreCase : StringComparison.Ordinal);
    private string Trimmed(string path) => path.TrimEnd(Separator);
    /// <summary>The name of a file or folder.</summary>
    public string Name(string path) => Trimmed(path) is var plain && plain.LastIndexOf(Separator) is var at && at >= 0 ? plain[(at + 1)..] : plain;

    /// <summary>The folder something is in; the top is in itself.</summary>
    public string Parent(string path)
    {
        if (Windows && path.StartsWith(@"\\", StringComparison.Ordinal) && Parts(path).Count < 2) return path;
        var at = path.TrimEnd(Separator).LastIndexOf(Separator);
        return at < 0 ? path : at == 0 || (Windows && at == 2) ? path[..(at + 1)] : path[..at];
    }

    /// <summary>
    /// The full path of a name in a folder. A server says what its files are called, so a name that is
    /// none is refused: it would lead somewhere else.
    /// </summary>
    public string Child(string folder, string name) => FileNames.Problem(name, this) is { } wrong ? throw new FleetError(0, "name", $"“{FileNames.Shown(name)}” can’t be put there", wrong)
        : folder.EndsWith(Separator) ? folder + name : folder + Separator + name;
}
