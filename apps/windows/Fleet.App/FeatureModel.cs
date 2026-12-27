// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

/// <summary>
/// Everything besides servers, files and playbooks: tunnels, schedules, jobs, changes that go
/// back, access, secrets and what looks after the fleet. What changed is told by its name.
/// </summary>
public sealed partial class FeatureModel(AppModel app) : Observable
{
    /// <summary>The features this looks after, as the daemon names them.</summary>
    public static readonly IReadOnlyList<string> Names = ["glance", "now", "tunnels", "schedules", "jobs", "guards", "secrets", "tokens", "rules", "keys", "health", "drift", "syncs", "inventory", "scripts", "templates", "settings", "notify", "backups", "agents", "enroll", "helpers"];

    public Feature.Glance Glance { get; private set; } = new();
    public IReadOnlyList<Feature.Now> Now { get; private set; } = [];
    public IReadOnlyList<Feature.Tunnel> Tunnels { get; private set; } = [];
    public Feature.ScheduleList Schedules { get; private set; } = new([], [], false);
    public IReadOnlyList<Feature.BackgroundJob> Jobs { get; private set; } = [];
    public IReadOnlyList<Feature.Guard> Guards { get; private set; } = [];
    public IReadOnlyList<Feature.Secret> Secrets { get; private set; } = [];
    public IReadOnlyList<Feature.Token> Tokens { get; private set; } = [];
    public Feature.Rules Rules { get; private set; } = Feature.Rules.None;
    public Feature.KeyReport? Keys { get; private set; }
    public Feature.HealthReport Health { get; private set; } = new([], false);
    public Feature.WatchReport Watched { get; private set; } = new([], false);
    public IReadOnlyList<Feature.Sync> Syncs { get; private set; } = [];
    public IReadOnlyList<Feature.Machine> Machines { get; private set; } = [];

    public int OpenTunnels => Tunnels.Count(t => t.IsOpen);
    /// <summary>What goes on on the servers without anybody waiting for it.</summary>
    public IReadOnlyList<Feature.BackgroundJob> Running => [.. Jobs.Where(j => !j.IsOver)];
    public IReadOnlyList<Feature.Guard> Waiting => [.. Guards.Where(g => g.IsWaiting)];
    /// <summary>The runs of a schedule, the newest first.</summary>
    public IReadOnlyList<Feature.BackgroundJob> Runs(Feature.Schedule item) => [.. Jobs.Where(j => j.Server == item.Server && j.Name == item.Name && j.Command == item.Command).OrderByDescending(j => j.Started)];
    public Feature.HealthRow? HealthOf(string server) => Health.Servers?.Find(s => s.Server == server);
    public Feature.WatchedServer? WatchedOn(string server) => Watched.Servers?.Find(s => s.Server == server);
    public Feature.Machine? Machine(string server) => Machines.FirstOrDefault(m => m.Server == server);

    /// <summary>Reads everything the daemon offers.</summary>
    public Task Refresh(CancellationToken stop = default) => Refresh([.. Names], stop);

    /// <summary>Reads what changed. One feature that fails does not hide the others.</summary>
    public async Task Refresh(IReadOnlyCollection<string> topics, CancellationToken stop = default)
    {
        foreach (var other in topics.Where(t => t is "ports" or "log")) Tell(other);
        if (app.Client is not { } client) return;
        foreach (var topic in Names.Where(n => topics.Contains(n) && app.Has(n)))
        {
            try
            {
                switch (topic)
                {
                    case "glance": Glance = await client.Glance(stop); break;
                    case "now": Now = await client.Now(stop); break;
                    case "tunnels": Tunnels = await client.Tunnels(stop); break;
                    case "schedules": Schedules = await client.Schedules(stop: stop); break;
                    case "jobs": Jobs = await client.BackgroundJobs(stop); break;
                    case "guards": Guards = await client.Guards(stop); break;
                    case "secrets": Secrets = await client.Secrets(stop); break;
                    case "tokens": Tokens = await client.Tokens(stop); break;
                    case "rules": Rules = await client.Rules(stop); break;
                    case "keys": Keys = await client.Keys(stop); break;
                    case "health": Health = await client.Health(stop); break;
                    case "drift": Watched = await client.Watched(stop); break;
                    case "syncs": Syncs = await client.Syncs(stop); break;
                    case "inventory": Machines = (await client.Machines(stop)).Servers ?? []; break;
                    default: await Arrange(topic, client, stop); break;
                }
            }
            // The connection is gone then, not the feature.
            catch (FleetError problem) when (!problem.IsUnreachable) { Log.Write(topic, problem); continue; }
            Tell(topic);
        }
    }

    /// <summary>The features of the made-up fleet.</summary>
    internal void Show(bool withGuards)
    {
        (Glance, Tunnels, Schedules, Jobs) = (DemoFeatures.Glance, DemoFeatures.Tunnels, DemoFeatures.Schedules, DemoFeatures.Jobs);
        Now = [.. DemoFeatures.Now.Where(n => withGuards || n.Kind != "guard")];
        Guards = withGuards ? DemoFeatures.Guards : [];
        (Secrets, Tokens, Rules, Keys) = (DemoFeatures.Secrets, DemoFeatures.Tokens, DemoFeatures.Rules, DemoFeatures.Keys);
        (Health, Watched, Syncs, Machines) = (DemoFeatures.Health, DemoFeatures.Watched, DemoFeatures.Syncs, DemoFeatures.Machines);
        ShowArranged();
        foreach (var name in Names) Tell(name);
    }
}
