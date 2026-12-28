// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.Core;

/// <summary>Two servers that somebody works on at the same time.</summary>
public static class Pairs
{
    /// <summary>
    /// The server that belongs beside another one: the one it was beside last, else one of its group
    /// that answers, with a name as much like its own as there is, else any that answers.
    /// </summary>
    public static string? Partner(IReadOnlyList<Server> servers, string name, IReadOnlyList<string>? kept = null)
    {
        if (kept is [var one, var two] && one != two && (one == name ? two : two == name ? one : null) is { } known && servers.Any(s => s.Name == known)) return known;
        var group = servers.FirstOrDefault(s => s.Name == name)?.Group;
        List<Server> others = [.. servers.Where(s => s.Name != name).OrderBy(s => s.Health == Health.Offline).ThenBy(s => s.Group != group).ThenByDescending(s => Alike(s.Name, name))];
        return others.FirstOrDefault()?.Name;
    }

    /// <summary>The two that were shown last, as far as they are still there, else the first that answers and its partner. Null with fewer than two.</summary>
    public static (string First, string Second)? Of(IReadOnlyList<Server> servers, IReadOnlyList<string>? kept)
    {
        List<string> there = [.. (kept ?? []).Where(k => servers.Any(s => s.Name == k)).Distinct()];
        if (there is [var one, var two]) return (one, two);
        var first = there.FirstOrDefault() ?? (servers.FirstOrDefault(s => s.Health != Health.Offline) ?? servers.FirstOrDefault())?.Name;
        return first is not null && Partner(servers, first) is { } second ? (first, second) : null;
    }

    private static int Alike(string one, string other) => one.Zip(other).TakeWhile(p => p.First == p.Second).Count();
}
