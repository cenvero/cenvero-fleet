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
    /// <summary>Where the servers are that belong to no group, in these words everywhere.</summary>
    public const string Without = "No group";

    public GroupTag(string value) : this("group", value) { }

    /// <summary>The tag of a group by its name. One that is there keeps the tag it goes by, any other gets one of its own.</summary>
    public static GroupTag Named(string name, IReadOnlyList<Server> servers)
    {
        GroupTag tag = new(name.Trim());
        return ServerGroup.Of(servers).Find(g => g.Name == tag.Name)?.Tag ?? tag;
    }

    /// <summary>What is wrong with a name for a new group; null when nothing is. Others are the names that are taken.</summary>
    public static string? Problem(string name, IEnumerable<string> others) =>
        name.Any(c => c is ',' or '\n' or '\r') ? "A name cannot have a comma"
        : new[] { Without, GroupChoice.All }.Contains(name.Trim(), StringComparer.OrdinalIgnoreCase) ? "This name says something else already"
        : name.Trim().Length > 0 && others.Contains(new GroupTag(name.Trim()).Name) ? "There is a group with this name already" : null;

    /// <summary>
    /// Where a server goes, in words: into the group with this name, which has so many servers now,
    /// or into none without a name. Null: the group is still to be made.
    /// </summary>
    public static string Place(string? name, int? servers) => (name, servers) switch
    {
        (null, _) => "It goes into no group. You find it under All",
        ("", _) => "Give the new group a name",
        (_, null) => $"It goes into {new GroupTag(name).Name}, a new group",
        (_, 1) => $"It goes into {name}, with 1 other server",
        _ => $"It goes into {name}, with {servers} other servers",
    };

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

/// <summary>What a list of servers can be narrowed to, with how many there are. Without an id it is all of them.</summary>
public sealed record GroupChoice(string Id, string Title, int Count)
{
    public const string All = "All";
    /// <summary>The id of a group that is still to be made. No name of a group can be like this.</summary>
    public const string New = "\n";

    /// <summary>All first, so that every server is seen, then the groups somebody has made, and last those without one when there are any.</summary>
    public static List<GroupChoice> Of(IReadOnlyList<Server> servers)
    {
        List<GroupChoice> all = [new("", All, servers.Count), .. ServerGroup.Of(servers).Select(g => new GroupChoice(g.Name, g.Name, g.Servers.Count))];
        var alone = servers.Count(s => GroupTag.Of(s.Tags) is null);
        // Without any group these are all of them.
        return alone == 0 || all.Count == 1 ? all : [.. all, new(GroupTag.Without, GroupTag.Without, alone)];
    }

    /// <summary>What a server can be put into: no group, one there is, or a new one.</summary>
    public static List<OfferChoice> For(IReadOnlyList<Server> servers) =>
        [new() { Id = "", Title = GroupTag.Without }, .. ServerGroup.Of(servers).Select(g => new OfferChoice { Id = g.Name, Title = g.Name }), new() { Id = New, Title = "New group…" }];
}

public static class Tagging
{
    /// <summary>A server of which only the name is known, as before it is on the list.</summary>
    public static Server Blank(string name) => new(name, GroupTag.Without, "", "", Health.Pending, null, null, null, "", []);

    /// <summary>Which labels of a server have to change so that it is in this group, or in none. Its other labels stay.</summary>
    public static TagSet Into(this Server server, string? group, IReadOnlyList<Server> servers) => group is null
        ? new(GroupTag.Keys.Where(server.Tags.ContainsKey).Select(k => KeyValuePair.Create(k, "")))
        : GroupTag.Named(group, servers).Changes([server], null, [server.Name]).GetValueOrDefault(server.Name) ?? [];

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
