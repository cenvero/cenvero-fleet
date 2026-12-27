// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.Core;

/// <summary>The labels of a server. Two with the same labels are equal, so that nothing is drawn anew for them.</summary>
public sealed class TagSet : Dictionary<string, string>, IEquatable<TagSet>
{
    public TagSet() : base(StringComparer.Ordinal) { }
    public TagSet(IEnumerable<KeyValuePair<string, string>> tags) : base(tags, StringComparer.Ordinal) { }
    public bool Equals(TagSet? other) => other is not null && other.Count == Count && this.All(t => other.TryGetValue(t.Key, out var value) && value == t.Value);
    public override bool Equals(object? other) => Equals(other as TagSet);
    public override int GetHashCode() => Count;
}

/// <summary>The tag that puts a server into a group, such as group=Shop or env=prod.</summary>
public sealed record GroupTag(string Key, string Value)
{
    /// <summary>The first of these that a server has says where it belongs.</summary>
    public static readonly IReadOnlyList<string> Keys = ["group", "env", "environment"];
    /// <summary>Where the servers are that belong to no group.</summary>
    public const string Without = "Servers";

    public GroupTag(string value) : this("group", value) { }

    public static GroupTag? Of(IReadOnlyDictionary<string, string> tags) =>
        Keys.FirstOrDefault(k => Has(tags, k)) is { } key ? new(key, tags[key]) : null;

    private static bool Has(IReadOnlyDictionary<string, string> tags, string key) => tags.TryGetValue(key, out var value) && !string.IsNullOrEmpty(value);

    /// <summary>As commands, playbooks and access take it.</summary>
    public string Expression => $"{Key}={Value}";
    /// <summary>Other things may go by the tag env, so its value is not changed from here.</summary>
    public bool CanBeRenamed => Key == "group";
    public string Name => Value.ToLowerInvariant() switch
    {
        "" => "",
        "prod" or "production" => "Production",
        "stage" or "staging" => "Staging",
        "dev" or "development" => "Development",
        "test" => "Test",
        _ => char.ToUpperInvariant(Value[0]) + Value[1..],
    };

    /// <summary>
    /// Which tags have to change so that this group has these servers and no others. A tag without a
    /// value is taken away. Was is the group's name so far.
    /// </summary>
    public Dictionary<string, TagSet> Changes(IEnumerable<Server> servers, string? was, IReadOnlyCollection<string> members)
    {
        Dictionary<string, TagSet> all = [];
        foreach (var server in servers)
        {
            TagSet change = [];
            if (members.Contains(server.Name))
            {
                if (Of(server.Tags)?.Name == Name) continue;
                foreach (var key in Keys.TakeWhile(k => k != Key)) if (Has(server.Tags, key)) change[key] = "";
                change[Key] = Value;
            }
            else if (was is not null)
            {
                TagSet tags = new(server.Tags);
                while (Of(tags) is { } tag && tag.Name == was) { change[tag.Key] = ""; tags.Remove(tag.Key); }
            }
            if (change.Count > 0) all[server.Name] = change;
        }
        return all;
    }
}

/// <summary>A group somebody has made: its name, the tag behind it, and who is in it.</summary>
public sealed record ServerGroup(string Name, GroupTag Tag, IReadOnlyList<Server> Servers)
{
    /// <summary>All groups in the order of their servers. Those that belong to none are not one.</summary>
    public static List<ServerGroup> Of(IReadOnlyList<Server> servers) =>
        [.. servers.Where(s => GroupTag.Of(s.Tags) is not null).GroupBy(s => s.Group).Select(g => new ServerGroup(g.Key, GroupTag.Of(g.First().Tags)!, [.. g]))];

    /// <summary>What the tags of an access or of a playbook are called: the name of the group, if there is one with these.</summary>
    public static string Named(IEnumerable<ServerGroup> groups, string expression) => groups.FirstOrDefault(g => g.Tag.Expression == expression)?.Name ?? expression;
}

public static class Tagging
{
    /// <summary>The server with other tags, and with them maybe in another group.</summary>
    public static Server Retag(this Server server, IReadOnlyDictionary<string, string> change)
    {
        TagSet tags = new(server.Tags);
        foreach (var (key, value) in change) if (value.Length == 0) tags.Remove(key); else tags[key] = value;
        return server with { Tags = tags, Group = GroupTag.Of(tags)?.Name ?? GroupTag.Without };
    }

    /// <summary>What is wrong with labels as they are typed; null when nothing is.</summary>
    public static string? Problem(IReadOnlyList<(string Key, string Value)> rows)
    {
        List<string> keys = [.. rows.Select(r => r.Key.Trim()).Where(k => k.Length > 0)];
        if (keys.Distinct().Count() < keys.Count) return "Two tags have the same name";
        if (keys.Exists(k => k.Any(c => char.IsWhiteSpace(c) || c is ',' or '='))) return "The name of a tag is one word";
        return rows.Any(r => r.Value.Any(c => c is ',' or '\n' or '\r')) ? "A value cannot have a comma" : null;
    }

    /// <summary>From the labels there are to those that were typed.</summary>
    public static TagSet Change(IReadOnlyDictionary<string, string> before, IReadOnlyList<(string Key, string Value)> rows)
    {
        TagSet now = [], change = [];
        foreach (var (key, value) in rows) if (key.Trim().Length > 0 && value.Trim().Length > 0) now[key.Trim()] = value.Trim();
        foreach (var (key, value) in now) if (before.GetValueOrDefault(key) != value) change[key] = value;
        foreach (var key in before.Keys) if (!now.ContainsKey(key)) change[key] = "";
        return change;
    }
}
