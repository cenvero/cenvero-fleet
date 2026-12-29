// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

// The list of servers and how each is reached: with the controller, or with the made-up fleet.
public sealed partial class AppModel
{
    private MemoryRegistry? made;

    /// <summary>Null while there is no connection to Fleet.</summary>
    public IRegistry? Registry => IsDemo ? made ??= Make() : Client;

    /// <summary>For the test: what a Fleet of an earlier version does not know yet.</summary>
    internal HashSet<string> Missing { get; } = [];

    /// <summary>The usual port of an agent, as the settings of Fleet have it.</summary>
    public int AgentPort => Features.Settings.FirstOrDefault(s => s.Key == "agent-port") is { Number: > 0 and var port } ? port : Feature.ServerConnection.UsualPort;

    /// <summary>Whether something is a group that can be shown: one somebody has made, or that of the servers without one.</summary>
    public bool HasGroup(string name) => GroupChoice.Of(Servers).Exists(c => c.Id == name);

    private MemoryRegistry Make()
    {
        var registry = new MemoryRegistry(() => Servers, now =>
        {
            foreach (var server in now.Where(s => Server(s.Name) is null)) DemoFiles.Join(server.Name);
            Servers = now;
        }, Demo.Address, (name, address) => DemoFeatures.Enrollment with { Server = name, Controller = $"{address}:9443" }, TimeSpan.FromMilliseconds(500), TimeSpan.FromSeconds(6));
        registry.Arrived += Features.Arrive;
        return registry;
    }
}
