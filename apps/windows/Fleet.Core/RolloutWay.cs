// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json.Nodes;

namespace Fleet.Core.Books;

/// <summary>How a playbook goes through several servers: the ways that make sense for most, and any other by numbers.</summary>
public enum RolloutWay { Each, FirstThenAll, FirstThenQuarter, All, Own }

public static class RolloutWays
{
    /// <summary>Each with its name, and when it is a good idea. The Mac app says the same.</summary>
    public static readonly IReadOnlyList<(RolloutWay Way, string Words, string About)> Known =
    [
        (RolloutWay.Each, "One after the other", "The slowest and safest way. The others go on working meanwhile"),
        (RolloutWay.FirstThenAll, "One first, then all others", "If something is wrong, it shows on one server and not on all"),
        (RolloutWay.FirstThenQuarter, "One first, then a quarter at a time", "For many servers: three quarters go on working all the time"),
        (RolloutWay.All, "All at once", "Fast, but a mistake is everywhere at once"),
        (RolloutWay.Own, "Another way", "As many as you say"),
    ];

    public static string About(this RolloutWay way) => Known.First(k => k.Way == way).About;

    /// <summary>The way an order is; what none of the words says is a way of its own.</summary>
    public static RolloutWay Way(this Rollout order)
    {
        if (!string.IsNullOrEmpty(order.Pause) || order.StopAfter > 1) return RolloutWay.Own;
        var (at, isShare) = BookWords.AtOnce(order.AtOnce);
        return (order.First ?? 0, at, isShare) switch
        {
            (0, 1, false) => RolloutWay.Each,
            (1, 100, true) => RolloutWay.FirstThenAll,
            (1, 25, true) => RolloutWay.FirstThenQuarter,
            (0, 100, true) => RolloutWay.All,
            _ => RolloutWay.Own,
        };
    }

    /// <summary>Has the servers take their turn in this way. Another way begins with what there is.</summary>
    public static void Go(this Rollout order, RolloutWay way)
    {
        if (way == RolloutWay.Own) return;
        order.First = way is RolloutWay.FirstThenAll or RolloutWay.FirstThenQuarter ? 1 : null;
        order.AtOnce = way switch { RolloutWay.Each => null, RolloutWay.FirstThenQuarter => JsonValue.Create("25%"), _ => JsonValue.Create("100%") };
        order.Pause = null;
        if (order.StopAfter > 1) order.StopAfter = 1;
    }
}
