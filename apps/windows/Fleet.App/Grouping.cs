// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

// Groups of servers, and the labels behind them.
public sealed partial class AppModel
{
    /// <summary>The groups somebody has made, each with the tag behind it.</summary>
    public IReadOnlyList<ServerGroup> Grouped => ServerGroup.Of(Servers);

    /// <summary>Changes labels, those of each server at once, and shows how it is then.</summary>
    public async Task Retag(IReadOnlyDictionary<string, TagSet> changes)
    {
        if (changes.Count == 0) return;
        if (IsDemo)
        {
            Servers = [.. Servers.Select(s => changes.TryGetValue(s.Name, out var change) ? s.Retag(change) : s)];
            return;
        }
        if (Client is not { } client) throw new FleetError(0, "offline", "Connect to Fleet to do this");
        foreach (var same in changes.GroupBy(c => c.Value)) await client.SetTags([.. same.Select(c => c.Key).Order(StringComparer.Ordinal)], same.Key);
        await Refresh(["overview"]);
    }

    /// <summary>Puts servers into a group that is there, or into none.</summary>
    public void Move(IReadOnlyList<string> names, string? group)
    {
        var who = names.Count == 1 ? names[0] : $"{names.Count} servers";
        if (group is not null && Grouped.FirstOrDefault(g => g.Name == group) is { } known)
        {
            Attempt(() => Retag(known.Tag.Changes(Servers, null, [.. known.Servers.Select(s => s.Name).Union(names)])), $"{who} {(names.Count == 1 ? "is" : "are")} in {group}");
            return;
        }
        Dictionary<string, TagSet> changes = [];
        foreach (var server in Servers.Where(s => names.Contains(s.Name)))
        {
            TagSet change = new(GroupTag.Keys.Where(server.Tags.ContainsKey).Select(k => KeyValuePair.Create(k, "")));
            if (change.Count > 0) changes[server.Name] = change;
        }
        Attempt(() => Retag(changes), $"{who} {(names.Count == 1 ? "is" : "are")} in no group");
    }
}
