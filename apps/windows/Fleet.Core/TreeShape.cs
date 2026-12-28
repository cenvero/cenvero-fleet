// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.Core;

/// <summary>A line that leaves one thing downwards and arrives at another from above.</summary>
public readonly record struct Curve(double X0, double Y0, double X1, double Y1, double X2, double Y2, double X3, double Y3)
{
    public string Shape => FormattableString.Invariant($"M{X0:0.#},{Y0:0.#} C{X1:0.#},{Y1:0.#} {X2:0.#},{Y2:0.#} {X3:0.#},{Y3:0.#}");

    private (double X, double Y) At(double t)
    {
        double u = 1 - t, a = u * u * u, b = 3 * u * u * t, c = 3 * u * t * t, d = t * t * t;
        return (a * X0 + b * X1 + c * X2 + d * X3, a * Y0 + b * Y1 + c * Y2 + d * Y3);
    }

    /// <summary>Points at the same distance from each other, so that what moves along them keeps its speed, and how long the line is.</summary>
    public (List<(double X, double Y)> Points, double Length) Even(int count)
    {
        const int fine = 120;
        List<((double X, double Y) At, double Way)> all = [(At(0), 0)];
        for (var i = 1; i <= fine; i++)
        {
            var next = At((double)i / fine);
            var (last, way) = all[^1];
            all.Add((next, way + Math.Sqrt((next.X - last.X) * (next.X - last.X) + (next.Y - last.Y) * (next.Y - last.Y))));
        }
        var length = all[^1].Way;
        List<(double X, double Y)> points = [];
        for (int i = 0, j = 1; i < count; i++)
        {
            var wanted = length * i / (count - 1);
            while (j < fine && all[j].Way < wanted) j++;
            var ((from, begun), (to, ended)) = (all[j - 1], all[j]);
            var part = ended > begun ? Math.Clamp((wanted - begun) / (ended - begun), 0, 1) : 0;
            points.Add((from.X + (to.X - from.X) * part, from.Y + (to.Y - from.Y) * part));
        }
        return (points, length);
    }
}

public sealed record TreeLeaf(string Server, double X, Curve Line);
public sealed record TreeGroup(string Name, double X, double Width, Curve Line, IReadOnlyList<TreeLeaf> Servers);

/// <summary>
/// Where everything of the fleet stands: this computer on top, its groups, their servers. With
/// many servers a group is one circle; where not even those have room there is no tree.
/// </summary>
public sealed record TreeShape(double Width, double Height, double Top, IReadOnlyList<TreeGroup> Groups, bool IsFolded, bool HasNames, double Step)
{
    /// <summary>Above this number the groups are circles.</summary>
    public const int Most = 40;
    public const double Narrowest = 560, RoomForNames = 700;
    public const double RowTop = 40, RowGroups = 122, RowServers = 212, RowFolded = 146, Radius = 15;
    private const double Edge = 30, Between = 26, LeastGroup = 112, LeastStep = 40, LeastFold = 84;

    public static TreeShape? Of(IReadOnlyList<(string Name, IReadOnlyList<string> Servers)> groups, double width)
    {
        if (groups.Count == 0) return null;
        double middle = width / 2, room = width - 2 * Edge - Between * (groups.Count - 1);
        var count = groups.Sum(g => g.Servers.Count);
        if (width < Narrowest || count > Most || Share([.. groups.Select(g => g.Servers.Count)], room) is not { } widths) return Fold(groups, width);
        var x = Edge;
        List<TreeGroup> all = [];
        foreach (var (i, (name, servers)) in groups.Index())
        {
            double center = x + widths[i] / 2, step = widths[i] / servers.Count, left = x;
            all.Add(new(name, center, widths[i], new(middle, RowTop + 19, middle, RowGroups - 22, center, RowTop + 44, center, RowGroups - 13), [.. servers.Select((server, n) =>
            {
                var at = left + step * (n + 0.5);
                return new TreeLeaf(server, at, new(center, RowGroups + 13, center, RowServers - 38, at, RowGroups + 38, at, RowServers - Radius));
            })]));
            x += widths[i] + Between;
        }
        var narrowest = all.Min(g => g.Width / g.Servers.Count);
        return new(width, RowServers + 60, RowTop, all, false, width >= RoomForNames && narrowest >= 56, narrowest);
    }

    private static TreeShape? Fold(IReadOnlyList<(string Name, IReadOnlyList<string> Servers)> groups, double width)
    {
        var step = (width - 2 * Edge) / groups.Count;
        if (step < LeastFold) return null;
        // A few groups stay together in the middle and are not spread over the whole width.
        step = Math.Min(step, 190);
        double middle = width / 2, x = middle - step * groups.Count / 2;
        return new(width, RowFolded + 66, RowTop, [.. groups.Select((g, i) =>
        {
            var center = x + step * (i + 0.5);
            return new TreeGroup(g.Name, center, step, new(middle, RowTop + 19, middle, RowFolded - 30, center, RowTop + 44, center, RowFolded - Radius), []);
        })], true, true, step);
    }

    /// <summary>Every server gets the same room; a small group a little more, so that its name fits. Null when it is too much.</summary>
    private static double[]? Share(int[] counts, double room)
    {
        var small = new HashSet<int>();
        while (true)
        {
            var others = Enumerable.Range(0, counts.Length).Where(i => !small.Contains(i)).ToList();
            var left = room - small.Count * LeastGroup;
            var step = left / Math.Max(1, others.Sum(i => counts[i]));
            if (left < 0 || (others.Count > 0 && step < LeastStep)) return null;
            var more = others.Where(i => counts[i] * step < LeastGroup).ToList();
            if (more.Count == 0) return [.. counts.Select((c, i) => small.Contains(i) ? LeastGroup : c * step)];
            small.UnionWith(more);
        }
    }
}
