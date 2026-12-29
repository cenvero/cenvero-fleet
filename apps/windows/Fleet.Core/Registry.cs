// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json.Serialization;

namespace Fleet.Core;

/// <summary>What keeps the list of servers and how each is reached: the controller, or the made-up fleet.</summary>
public interface IRegistry
{
    /// <summary>Puts a server on the list and begins to install its agent. Returns what to follow it with.</summary>
    Task<string> Add(NewServer server);
    /// <summary>Sets up the agent of a server of the list again. Returns what to follow it with.</summary>
    Task<string> SetUp(ServerSetup server);
    /// <summary>Follows either to its end, and throws when it failed.</summary>
    Task Stages(string id, Action<Step> each, CancellationToken stop = default);
    /// <summary>Makes the code for a server that connects by itself, which is on the list from then on.</summary>
    Task<Feature.Enrollment> Enroll(string name, string address, bool yes);
    Task SetTags(IReadOnlyList<string> servers, IReadOnlyDictionary<string, string> tags);
    Task<Feature.ServerConnection> ConnectionOf(string server, CancellationToken stop = default);
    Task<Feature.ServerConnection> Save(Feature.ConnectionOrder order);
}

public sealed partial class FleetClient
{
    public async Task<string> SetUp(ServerSetup server) => (await Post("/api/app/servers/setup", server, Some.ServerSetup, Json.Default.IdAnswer)).Id;
    public Task Stages(string id, Action<Step> each, CancellationToken stop = default) => Steps("/api/app/servers/add/stream", id, each, stop);
    public Task<Feature.ServerConnection> ConnectionOf(string server, CancellationToken stop = default) => Get("/api/app/connection/server", Some.ServerConnection, stop, ("name", server));
    /// <summary>Refused with a question when nothing answers there, and for good when another server does.</summary>
    public Task<Feature.ServerConnection> Save(Feature.ConnectionOrder order) => Post("/api/app/connection/save", order, Some.ConnectionOrder, Some.ServerConnection);
}

/// <summary>New servers go into their group as soon as they are on the list.</summary>
public static class Registering
{
    /// <summary>Adds a server and follows it to the end. When its group cannot be set, apart is told so, and adding goes on.</summary>
    public static async Task AddInto(this IRegistry registry, NewServer server, TagSet tags, Action<Step> each, Action<FleetError> apart, CancellationToken stop = default)
    {
        var id = await registry.Add(server);
        await registry.Put(server.Name, tags, apart);
        await registry.Stages(id, each, stop);
    }

    /// <summary>The same for a server that connects by itself.</summary>
    public static async Task<Feature.Enrollment> EnrollInto(this IRegistry registry, string name, string address, bool yes, TagSet tags, Action<FleetError> apart)
    {
        var enrollment = await registry.Enroll(name, address, yes);
        await registry.Put(name, tags, apart);
        return enrollment;
    }

    private static async Task Put(this IRegistry registry, string name, TagSet tags, Action<FleetError> apart)
    {
        if (tags.Count == 0) return;
        try { await registry.SetTags([name], tags); }
        catch (FleetError problem) { apart(problem); }
    }
}

public static partial class Feature
{
    /// <summary>How Fleet signs in to set the agent up. Without a key it uses its own.</summary>
    public sealed record ServerLogin(string? User = null, int? Port = null, string? Key = null, bool? Sudo = null);
    /// <summary>What a copy uses when nobody has said anything else. Empty and 0 are Fleet's own choice.</summary>
    public sealed record ServerCopies(string? Folder = null, int? Streams = null);
    public sealed record ServerPlace(string Address, int Port);

    /// <summary>How Fleet reaches a server, and what it uses there.</summary>
    public sealed record ServerConnection(string Server, string Mode)
    {
        /// <summary>The usual port of the agent, when the daemon does not say another one.</summary>
        public const int UsualPort = 2222;

        public string Address { get; init => field = value ?? ""; } = "";
        public int Port { get; init; }
        /// <summary>Empty for Fleet's own.</summary>
        public string Key { get; init => field = value ?? ""; } = "";
        /// <summary>That of the agent; empty before its first answer.</summary>
        public string Identity { get; init => field = value ?? ""; } = "";
        public int DefaultPort { get; init; } = UsualPort;
        public ServerLogin Login { get; init => field = value ?? new(); } = new();
        public ServerCopies Transfer { get; init => field = value ?? new(); } = new();
        /// <summary>It connects to Fleet itself, so there is no place to look for it.</summary>
        [JsonIgnore] public bool CallsHome => Mode == "reverse";

        /// <summary>What is wrong with it before anybody is asked; null when nothing is.</summary>
        [JsonIgnore] public string? Problem => CallsHome ? null
            : Address.Trim() is { Length: 0 } or ['-', ..] || Address.Trim().Any(char.IsWhiteSpace) ? "A server needs an address"
            : !IsPort(Port) ? "The port of the agent is a number from 1 to 65535"
            : (Login.User ?? "").Trim() is { Length: 0 } or ['-', ..] || Login.User!.Trim().Any(char.IsWhiteSpace) ? "The user to sign in with is one word"
            : !IsPort(Login.Port) ? "The SSH port is a number from 1 to 65535"
            : Port == Login.Port ? "The agent and SSH cannot use the same port" : null;

        public static bool IsPort(int? port) => port is >= 1 and <= 65535;

        /// <summary>
        /// What has to be sent so that it is like this from now on: only what has changed, with the
        /// place that was known. Null when nothing has. Confirmed: it is saved although nothing answers there.
        /// </summary>
        public ConnectionOrder? To(ServerConnection now, bool confirmed = false)
        {
            static string? Words(string? was, string? wanted) => (wanted ?? "").Trim() is var text && text != (was ?? "") ? text : null;
            static T? Other<T>(T? was, T? wanted) where T : struct => wanted is { } value && !value.Equals(was) ? value : null;
            ServerLogin login = new(Words(Login.User, now.Login.User), Other(Login.Port, now.Login.Port), Words(Login.Key, now.Login.Key), Other(Login.Sudo, now.Login.Sudo));
            ServerCopies copies = new(Words(Transfer.Folder, now.Transfer.Folder), Other(Transfer.Streams, now.Transfer.Streams));
            ConnectionOrder nothing = new(Server);
            var order = nothing with { Login = login == new ServerLogin() ? null : login, Transfer = copies == new ServerCopies() ? null : copies };
            if (!CallsHome) order = order with { Address = Words(Address, now.Address), Port = Other<int>(Port, now.Port), Key = Words(Key, now.Key) };
            return order == nothing ? null : order with { Previous = CallsHome ? null : new(Address, Port), Confirmed = confirmed };
        }
    }

    public sealed record ConnectionOrder(string Server)
    {
        public string? Address { get; init; }
        public int? Port { get; init; }
        public string? Key { get; init; }
        public ServerLogin? Login { get; init; }
        public ServerCopies? Transfer { get; init; }
        public ServerPlace? Previous { get; init; }
        public bool Confirmed { get; init; }
    }
}
