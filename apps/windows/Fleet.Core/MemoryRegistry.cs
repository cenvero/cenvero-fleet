// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.Core;

/// <summary>
/// The list of servers of the made-up fleet, only in memory: adding goes through its stages, groups
/// can be set, and where a server is found can be changed. It refuses what the controller refuses.
/// </summary>
public sealed class MemoryRegistry(Func<IReadOnlyList<Server>> read, Action<IReadOnlyList<Server>> show, Func<string, string> address, Func<string, string, Feature.Enrollment> enrollment, TimeSpan stage, TimeSpan arrival) : IRegistry
{
    private static readonly (string Stage, string Done)[] Way = [("connect", "Signed in"), ("install", "Agent copied"), ("start", "Agent started"), ("answer", "The agent answers")];
    private sealed class Run { public List<Step> Steps { get; } = []; public bool IsOver { get; set; } }

    private readonly Dictionary<string, Feature.ServerConnection> places = [];
    /// <summary>Where the agents listen, which only setting them up changes.</summary>
    private readonly Dictionary<string, int> listens = [];
    private readonly Dictionary<string, Run> runs = [];

    /// <summary>A server that connects by itself has done so for the first time.</summary>
    public event Action<string>? Arrived;

    private Server? Find(string name) => read().FirstOrDefault(s => s.Name == name);
    private void Change(string name, Func<Server, Server> change) => show([.. read().Select(s => s.Name == name ? change(s) : s)]);
    private static Server Running(Server server) => server with { Platform = "Debian 13", Doing = "", Health = Health.Ok, Cpu = 0.04, Memory = 0.18, Disk = 0.12, Uptime = "1 day", UpFor = 86400, Os = "linux" };

    private Feature.ServerConnection Place(Server server) => places.TryGetValue(server.Name, out var known) && known.CallsHome == server.CallsHome ? known : places[server.Name] = new(server.Name, server.CallsHome ? "reverse" : "direct")
    {
        Address = server.CallsHome ? "" : address(server.Name), Port = server.CallsHome ? 0 : Feature.ServerConnection.UsualPort, Identity = "SHA256:uGgBGiGYYd0xg0FSIkaXqG7pZ2n3Wf0cVtRkq4mYb1E",
        Login = new("root", 22, "", false), Transfer = new("", 0),
    };

    private Server Known(string name) => Find(name) ?? throw new FleetError(404, "unknown-server", $"There is no server {name}");

    private void Join(string name, bool callsHome)
    {
        if (Find(name) is not null) throw new FleetError(409, "exists", $"There is a server named “{name}” already");
        // A server of this name was here before; nothing of it counts any more.
        places.Remove(name);
        listens.Remove(name);
        show([.. read(), Tagging.Blank(name) with { Platform = "System unknown", Doing = "Waiting for first contact", Uptime = "–", CallsHome = callsHome }]);
    }

    public Task<string> Add(NewServer server)
    {
        Join(server.Name, callsHome: false);
        var port = server.AgentPort ?? Feature.ServerConnection.UsualPort;
        listens[server.Name] = port;
        places[server.Name] = Place(Known(server.Name)) with { Address = server.Address, Port = port, Login = new(server.User, server.Port, server.Key ?? "", server.Sudo) };
        return Task.FromResult(Begin(() => Change(server.Name, Running)));
    }

    public Task<string> SetUp(ServerSetup server)
    {
        var place = Place(Known(server.Name));
        if (place.CallsHome) throw new FleetError(409, "conflict", $"{server.Name} connects to Fleet itself", "Make a new code for it instead.");
        return Task.FromResult(Begin(() =>
        {
            var port = listens[server.Name] = server.AgentPort ?? place.Port;
            places[server.Name] = Place(Known(server.Name)) with { Port = port, Login = new(server.User ?? place.Login.User, server.Port ?? place.Login.Port, server.Key ?? place.Login.Key, server.Sudo ?? place.Login.Sudo) };
        }));
    }

    /// <summary>It goes on whether or not somebody looks.</summary>
    private string Begin(Action done)
    {
        var (id, run) = ($"{runs.Count + 1}", new Run());
        runs[id] = run;
        _ = Go();
        return id;

        async Task Go()
        {
            foreach (var (name, end) in Way)
            {
                run.Steps.Add(new Step { Stage = name, StateName = "running" });
                await Task.Delay(stage);
                run.Steps.Add(new Step { Stage = name, StateName = "done", Summary = end });
            }
            done();
            run.IsOver = true;
        }
    }

    public async Task Stages(string id, Action<Step> each, CancellationToken stop = default)
    {
        var run = runs[id];
        for (var told = 0; ;)
        {
            var isOver = run.IsOver;
            while (told < run.Steps.Count) each(run.Steps[told++]);
            if (isOver) return;
            await Task.Delay(20, stop);
        }
    }

    public Task<Feature.Enrollment> Enroll(string name, string address, bool yes)
    {
        Join(name, callsHome: true);
        _ = Arrive();
        return Task.FromResult(enrollment(name, address));

        async Task Arrive()
        {
            await Task.Delay(arrival);
            Change(name, Running);
            Arrived?.Invoke(name);
        }
    }

    public Task SetTags(IReadOnlyList<string> servers, IReadOnlyDictionary<string, string> tags)
    {
        show([.. read().Select(s => servers.Contains(s.Name) ? s.Retag(tags) : s)]);
        return Task.CompletedTask;
    }

    public Task<Feature.ServerConnection> ConnectionOf(string server, CancellationToken stop = default) => Find(server) is { } known ? Task.FromResult(Place(known)) : Task.FromException<Feature.ServerConnection>(new FleetError(404, "unknown-server", $"There is no server {server}"));

    public Task<Feature.ServerConnection> Save(Feature.ConnectionOrder order)
    {
        var name = order.Server;
        var was = Place(Known(name));
        var now = was with
        {
            Address = order.Address ?? was.Address, Port = order.Port ?? was.Port, Key = order.Key ?? was.Key,
            Login = new(order.Login?.User ?? was.Login.User, order.Login?.Port ?? was.Login.Port, order.Login?.Key ?? was.Login.Key, order.Login?.Sudo ?? was.Login.Sudo),
            Transfer = new(order.Transfer?.Folder ?? was.Transfer.Folder, order.Transfer?.Streams ?? was.Transfer.Streams),
        };
        if ((now.Address, now.Port) != (was.Address, was.Port))
        {
            if (read().Any(s => s.Name != name && Place(s) is { CallsHome: false } other && (other.Address, other.Port) == (now.Address, now.Port)))
                throw new FleetError(409, "another-server", $"Another server than {name} answers at {now.Address}, port {now.Port}", $"Nothing was saved. If {name} was set up anew there, remove it from Fleet and add it again.");
            // The agent does not move by itself.
            if (now.Port != listens.GetValueOrDefault(name, Feature.ServerConnection.UsualPort) && !order.Confirmed)
                throw new FleetError(409, "confirm-required", $"{name} does not answer at {now.Address}, port {now.Port}. Save it anyway?") { Conditions = [new() { Label = "Why", Value = "Connection refused" }] };
        }
        return Task.FromResult(places[name] = now);
    }
}
