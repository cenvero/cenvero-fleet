// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

/// <summary>What one arranges once: settings, whom to tell, backups, scripts, templates, agents and new servers.</summary>
public sealed partial class FeatureModel
{
    public IReadOnlyList<Feature.Script> Scripts { get; private set; } = [];
    public IReadOnlyList<Feature.Template> Templates { get; private set; } = [];
    public IReadOnlyList<Feature.Setting> Settings { get; private set; } = [];
    /// <summary>What is null has not been read yet.</summary>
    public Feature.NoticeList? Notices { get; private set; }
    public Feature.BackupList? Backups { get; private set; }
    public Feature.AgentList? Agents { get; private set; }
    public Feature.AgentRounds? Rounds { get; private set; }
    public Feature.Enrolling? Enrolling { get; private set; }
    public IReadOnlyList<Feature.Helper> Helpers { get; private set; } = [];

    private async Task Arrange(string topic, FleetClient client, CancellationToken stop)
    {
        switch (topic)
        {
            case "scripts": Scripts = await client.Scripts(stop); break;
            case "templates": Templates = await client.Templates(stop); break;
            case "settings": Settings = await client.Settings(stop); break;
            case "notify": Notices = await client.Notices(stop); break;
            case "backups": Backups = await client.Backups(stop); break;
            case "agents": (Agents, Rounds) = (await client.Agents(stop), await client.AgentRounds(stop)); break;
            case "enroll": Enrolling = await client.Enrolling(stop); break;
            case "helpers": Helpers = await client.Helpers(stop); break;
        }
    }

    /// <summary>A server of the made-up fleet has connected by itself.</summary>
    internal void Arrive(string server)
    {
        Enrolling = DemoFeatures.Enrolling with { Servers = [new(server, "arrived", null, Demo.Now)] };
        Tell("enroll");
    }

    private void ShowArranged()
    {
        (Scripts, Templates, Settings, Notices, Backups) = (DemoFeatures.Scripts, DemoFeatures.Templates, DemoFeatures.Settings, DemoFeatures.Notices, DemoFeatures.Backups);
        (Agents, Rounds, Enrolling, Helpers) = (DemoFeatures.Agents, DemoFeatures.Rounds, DemoFeatures.Enrolling, DemoFeatures.Helpers);
    }
}
