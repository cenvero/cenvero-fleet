// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Globalization;

namespace Fleet.Core;

/// <summary>When a schedule runs, as somebody would choose it. What does not fit into that is written down as cron has it.</summary>
public sealed record Timing(string Every, int Hour = 2, int Minute = 0, int Weekday = 1, int Day = 1, string Custom = "")
{
    public static readonly IReadOnlyList<(string Id, string Title)> Kinds = [("daily", "Every day"), ("weekly", "Every week"), ("monthly", "Every month"), ("hourly", "Every hour"), ("custom", "Custom · cron")];
    private static readonly CultureInfo Plain = CultureInfo.InvariantCulture;

    public static Timing Read(string? expression)
    {
        if (expression is null) return new("daily");
        var custom = new Timing("custom", Custom: expression);
        var parts = expression.Split(' ', StringSplitOptions.RemoveEmptyEntries);
        static int? Number(string text, int least, int most) => int.TryParse(text, NumberStyles.None, Plain, out var n) && n >= least && n <= most ? n : null;
        if (parts.Length != 5 || parts[3] != "*" || Number(parts[0], 0, 59) is not { } minute) return custom;
        custom = custom with { Minute = minute };
        if (parts[1] == "*" && parts[2] == "*" && parts[4] == "*") return custom with { Every = "hourly" };
        if (Number(parts[1], 0, 23) is not { } hour) return custom;
        custom = custom with { Hour = hour };
        if (parts[2] == "*" && parts[4] == "*") return custom with { Every = "daily" };
        if (parts[2] == "*" && Number(parts[4], 0, 6) is { } weekday) return custom with { Every = "weekly", Weekday = weekday };
        return parts[4] == "*" && Number(parts[2], 1, 31) is { } day ? custom with { Every = "monthly", Day = day } : custom;
    }

    public string Expression => Every switch
    {
        "daily" => string.Create(Plain, $"{Minute} {Hour} * * *"),
        "weekly" => string.Create(Plain, $"{Minute} {Hour} * * {Weekday}"),
        "monthly" => string.Create(Plain, $"{Minute} {Hour} {Day} * *"),
        "hourly" => string.Create(Plain, $"{Minute} * * * *"),
        _ => Custom.Trim(),
    };

    public string Words => Every switch
    {
        "daily" => $"Every day at {Clock}",
        "weekly" => $"Every {DayName(Weekday)} at {Clock}",
        "monthly" => $"Day {Day} of each month at {Clock}",
        "hourly" => Minute == 0 ? "Every hour" : $"Every hour at minute {Minute}",
        _ => Custom,
    };

    /// <summary>Cron counts from Sunday, as .NET does.</summary>
    public static string DayName(int weekday) => CultureInfo.CurrentCulture.DateTimeFormat.GetDayName((DayOfWeek)weekday);
    private string Clock => string.Create(Plain, $"{Hour:00}:{Minute:00}");

    /// <summary>A time of the server, by its own clock: "Today 02:00", "Tomorrow 02:00", "Dec 29 02:00".</summary>
    public static string When(DateTimeOffset at, DateTimeOffset now)
    {
        var days = (at.Date - now.ToOffset(at.Offset).Date).Days;
        var time = at.ToString("HH:mm", Plain);
        return days switch
        {
            0 => $"Today {time}",
            1 => $"Tomorrow {time}",
            -1 => $"Yesterday {time}",
            _ => $"{at.ToString(CultureInfo.CurrentCulture.DateTimeFormat.MonthDayPattern.Replace("MMMM", "MMM", StringComparison.Ordinal), CultureInfo.CurrentCulture)} {time}",
        };
    }
}

/// <summary>A line of the difference between two versions of a file: ' ' is the same, '+' came, '-' went, '@' says where it is.</summary>
public sealed record DiffLine(char Kind, string Text)
{
    /// <summary>Reads a unified diff. The names of the files are left out; they stand above it.</summary>
    public static List<DiffLine> Read(string diff)
    {
        List<DiffLine> all = [];
        var begun = false;
        foreach (var line in diff.Split('\n'))
        {
            var isPlace = line.StartsWith("@@", StringComparison.Ordinal);
            // Further down "--- " is a line that was taken away and began with "-- ".
            if (!begun && !isPlace || line.StartsWith(@"\ ", StringComparison.Ordinal)) continue;
            begun = true;
            if (isPlace) all.Add(new('@', Place(line)));
            else all.Add(new(line is ['+' or '-', ..] ? line[0] : ' ', line.Length > 0 ? line[1..].TrimEnd('\r') : ""));
        }
        if (all is [.., { Kind: ' ', Text: "" }]) all.RemoveAt(all.Count - 1);
        return all;
    }

    /// <summary>"@@ -12,3 +12,4 @@" is around line 12.</summary>
    private static string Place(string line)
    {
        var at = line.IndexOf('+', StringComparison.Ordinal);
        var number = at < 0 ? "" : new string([.. line.Skip(at + 1).TakeWhile(char.IsAsciiDigit)]);
        return number.Length > 0 ? $"Line {number}" : "";
    }
}
