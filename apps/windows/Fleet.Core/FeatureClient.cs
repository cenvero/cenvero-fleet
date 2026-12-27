// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.Core;

/// <summary>
/// What the daemon offers besides servers, files and playbooks. Where a question can come back as
/// "confirm-required", yes says that the user has agreed.
/// </summary>
public sealed partial class FleetClient
{
    private static FeatureJson All => FeatureJson.Default;

    public Task<Feature.Glance> Glance(CancellationToken stop = default) => Get("/api/app/glance", All.Glance, stop);
    public async Task<List<Feature.Now>> Now(CancellationToken stop = default) => (await Get("/api/app/now", All.NowList, stop)).Items ?? [];

    /// <summary>From where on Fleet warns about a reading.</summary>
    public Task<AlertLimits> AlertLimits(CancellationToken stop = default) => Get("/api/app/alerts/limits", All.AlertLimits, stop);
    public Task SetAlertLimits(AlertLimits limits) => Post("/api/app/alerts/limits", limits, All.AlertLimits);

    // Tunnels

    public async Task<List<Feature.Tunnel>> Tunnels(CancellationToken stop = default) => (await Get("/api/app/tunnels/list", All.TunnelList, stop)).Tunnels ?? [];
    /// <summary>What a tunnel could lead to on a server.</summary>
    public Task<Feature.ListenerList> Listeners(string server, bool again = false, CancellationToken stop = default) => Get("/api/app/tunnels/suggest", All.ListenerList, stop, One(server, again));
    public async Task<Feature.Tunnel> OpenTunnel(Feature.NewTunnel tunnel) => (await Post("/api/app/tunnels/open", tunnel, All.NewTunnel, All.TunnelAnswer)).Tunnel;
    public Task CloseTunnel(string id) => Post("/api/app/tunnels/close", ("id", id));
    public Task ForgetTunnel(string id) => Post("/api/app/tunnels/forget", ("id", id));

    // Schedules, jobs and changes that go back

    public Task<Feature.ScheduleList> Schedules(bool again = false, CancellationToken stop = default) => Get("/api/app/schedules/list", All.ScheduleList, stop, again ? [("refresh", "1")] : []);
    public Task SaveSchedule(Feature.ScheduleOrder order) => Post("/api/app/schedules/save", order, All.ScheduleOrder);
    public Task RemoveSchedule(string server, string name) => Post("/api/app/schedules/remove", new Feature.ScheduleName(server, name), All.ScheduleName);
    public Task RunSchedule(string server, string name, bool yes) => Post("/api/app/schedules/run", new Feature.ScheduleName(server, name, yes), All.ScheduleName);
    public Task<Feature.SchedulePreview> PreviewSchedule(string schedule, CancellationToken stop = default) => Get("/api/app/schedules/preview", All.SchedulePreview, stop, ("schedule", schedule));

    public async Task<List<Feature.BackgroundJob>> BackgroundJobs(CancellationToken stop = default) => (await Get("/api/app/jobs/list", All.BackgroundJobList, stop)).Jobs ?? [];
    public async Task<Feature.BackgroundJob> StartBackgroundJob(Feature.NewBackgroundJob job) => (await Post("/api/app/jobs/start", job, All.NewBackgroundJob, All.BackgroundJobAnswer)).Job;
    public Task StopBackgroundJob(int id) => Post("/api/app/jobs/stop", ("id", $"{id}"));
    public Task ForgetBackgroundJob(int id) => Post("/api/app/jobs/forget", ("id", $"{id}"));

    public async Task<List<Feature.Guard>> Guards(CancellationToken stop = default) => (await Get("/api/app/guards/list", All.GuardList, stop)).Guards ?? [];
    public Task StartGuard(Feature.NewGuard change) => Post("/api/app/guards/start", change, All.NewGuard);
    public Task KeepGuard(string id) => Post("/api/app/guards/keep", ("id", id));
    public Task UndoGuard(string id) => Post("/api/app/guards/undo", ("id", id));

    // Security

    public async Task<List<Feature.Secret>> Secrets(CancellationToken stop = default) => (await Get("/api/app/secrets/list", All.SecretsList, stop)).Secrets ?? [];
    /// <summary>The value travels in the body of the request and never comes back. A new one never replaces another of that name.</summary>
    public Task SetSecret(string name, string value, bool isNew) => Post("/api/app/secrets/set", new Feature.SecretValue(name, value, isNew), All.SecretValue);
    public Task MakeSecret(string name, int length) => Post("/api/app/secrets/make", new Feature.SecretLength(name, length), All.SecretLength);
    /// <summary>Another value for one that is there, thought of by the daemon.</summary>
    public Task RotateSecret(string name, int length) => Post("/api/app/secrets/rotate", new Feature.SecretLength(name, length), All.SecretLength);
    public Task RemoveSecret(string name) => Post("/api/app/secrets/remove", new Feature.NameOnly(name), All.NameOnly);

    public async Task<List<Feature.Token>> Tokens(CancellationToken stop = default) => (await Get("/api/app/tokens/list", All.TokenList, stop)).Tokens ?? [];
    /// <summary>Returns the value, which the daemon never tells again.</summary>
    public async Task<string> CreateToken(Feature.NewToken token) => (await Post("/api/app/tokens/create", token, All.NewToken, All.NewTokenAnswer)).Value;
    public Task RevokeToken(string prefix) => Post("/api/app/tokens/revoke", ("prefix", prefix));
    public async Task<List<Feature.LogEntry>> TokenActivity(string prefix, CancellationToken stop = default) => (await Get("/api/app/tokens/activity", All.LogEntries, stop, ("prefix", prefix))).Entries ?? [];
    public async Task<List<Feature.TagGroup>> TagGroups(CancellationToken stop = default) => (await Get("/api/app/tags/list", All.TagList, stop)).Groups ?? [];

    public Task<Feature.Rules> Rules(CancellationToken stop = default) => Get("/api/app/rules/list", All.Rules, stop);
    public Task SaveRules(Feature.Rules rules, Feature.Rules before) => Post("/api/app/rules/save", new Feature.RulesOrder(rules.Never, rules.Ask, rules.Hide, rules.HideUsual, before), All.RulesOrder);
    public Task<Feature.RuleAnswer> TryCommand(string command) => Post("/api/app/rules/try", new Feature.RuleTest(command), All.RuleTest, All.RuleAnswer);

    public Task<Feature.KeyReport> Keys(CancellationToken stop = default) => Get("/api/app/keys/list", All.KeyReport, stop);
    public Task<Feature.KeyPlan> KeyPlan(CancellationToken stop = default) => Get("/api/app/keys/plan", All.KeyPlan, stop);
    /// <summary>
    /// Gives all servers a new key, or moves them to one that is safe against quantum computers.
    /// The app has asked before. Returns what to follow it with.
    /// </summary>
    public async Task<string> ChangeKey(bool move, bool leaveOut) => (move
        ? await Post("/api/app/keys/move", new Feature.Yes(true), All.Yes, Json.Default.IdAnswer)
        : await Post("/api/app/keys/rotate", new Feature.KeyRotation(leaveOut, true), All.KeyRotation, Json.Default.IdAnswer)).Id;

    /// <summary>A page of the log, the newest first. One can be empty although older entries fit; then it goes on by itself, a few times.</summary>
    public async Task<Feature.LogPage> Log(string words = "", string kind = "", string? before = null, CancellationToken stop = default)
    {
        for (var tries = 0; ; tries++)
        {
            var query = new[] { ("limit", "100"), ("q", words), ("kind", kind), ("before", before ?? "") }.Where(p => p.Item2.Length > 0);
            var page = await Get("/api/app/log/list", All.LogPage, stop, [.. query]);
            if (page.Entries is { Count: > 0 } || !page.More || page.Next is null || tries == 5) return page;
            before = page.Next;
        }
    }
    public Task<Feature.LogProof> ProveLog(CancellationToken stop = default) => Get("/api/app/log/verify", All.LogProof, stop);

    // Ports

    public Task<Feature.PortsReport> Ports(string server, bool again = false, CancellationToken stop = default) => Get("/api/app/ports/list", All.PortsReport, stop, One(server, again));
    public async Task<List<string>> FirewallRules(string server, CancellationToken stop = default) => (await Get("/api/app/ports/firewall", All.PortsReport, stop, ("server", server))).Rules ?? [];
    public async Task<bool> SetPort(string server, int port, string protocol, bool open, bool yes) => (await Post("/api/app/ports/set", new Feature.PortOrder(server, port, protocol, open, yes), All.PortOrder, All.ChangeAnswer)).Changed;
    public async Task<bool> SwitchFirewall(string server, bool on, bool yes) => (await Post("/api/app/ports/firewall", new Feature.FirewallOrder(server, on, yes), All.FirewallOrder, All.ChangeAnswer)).Changed;
    public async Task<bool> AddFirewallRule(string server, string rule, bool yes) => (await Post("/api/app/ports/rule", new Feature.FirewallRule(server, rule, yes), All.FirewallRule, All.ChangeAnswer)).Changed;

    // Looking after things

    public Task<Feature.HealthReport> Health(CancellationToken stop = default) => Get("/api/app/health/list", All.HealthReport, stop);
    /// <summary>One server looked at thoroughly.</summary>
    public async Task<Feature.HealthRow?> Doctor(string server, bool again, CancellationToken stop = default) => (again
        ? Read(await connection.Send(HttpMethod.Post, "/api/app/health/doctor", [("server", server)], stop: stop), All.DoctorAnswer)
        : await Get("/api/app/health/doctor", All.DoctorAnswer, stop, ("server", server))).Row;
    public Task CheckHealth(string server) => Post("/api/app/health/run", ("server", server));

    public Task<Feature.WatchReport> Watched(CancellationToken stop = default) => Get("/api/app/drift/list", All.WatchReport, stop);
    public Task CheckFiles(string server) => Post("/api/app/drift/check", ("server", server));
    public Task<Feature.FileDiff> FileDifference(string server, string path, CancellationToken stop = default) => Get("/api/app/drift/diff", All.FileDiff, stop, ("server", server), ("path", path));
    /// <summary>Sets all files that are watched there; none ends it.</summary>
    public Task WatchFiles(string server, IReadOnlyList<string> paths) => Post("/api/app/drift/capture", new Feature.WatchOrder(server, paths), All.WatchOrder);
    public Task AcceptFile(string server, string path) => Post("/api/app/drift/accept", new Feature.FileOrder(server, path), All.FileOrder);
    /// <summary>Writes the file as it was. That goes back by itself unless it is kept.</summary>
    public async Task<bool> RestoreFile(string server, string path, bool yes) => (await Post("/api/app/drift/restore", new Feature.FileOrder(server, path, yes), All.FileOrder, All.ChangeAnswer)).Changed;

    public Task<Feature.MachineList> Machines(CancellationToken stop = default) => Get("/api/app/inventory/list", All.MachineList, stop);
    public Task RefreshMachines() => Post("/api/app/inventory/refresh");
    /// <summary>A table with what is known, as "csv" or "json".</summary>
    public Task<byte[]> MachinesFile(string format, CancellationToken stop = default) => connection.Send(HttpMethod.Get, "/api/app/inventory/export", [("format", format)], stop: stop);

    // Folders

    public Task<Feature.FolderDiff> CompareFolders(Feature.FolderPlace a, Feature.FolderPlace b) => Post("/api/app/copies/compare", new Feature.FolderPair(a, b), All.FolderPair, All.FolderDiff);
    public async Task<List<Feature.Sync>> Syncs(CancellationToken stop = default) => (await Get("/api/app/syncs/list", All.SyncList, stop)).Syncs ?? [];
    public Task<Feature.SyncPlan> PlanSync(Feature.NewSync sync) => Post("/api/app/syncs/preview", sync, All.NewSync, All.SyncPlan);
    public Task StartSync(Feature.NewSync sync) => Post("/api/app/syncs/start", sync, All.NewSync);
    /// <summary>Does "pause", "resume", "stop" or "allow".</summary>
    public Task ChangeSync(string id, string action) => Post($"/api/app/syncs/{action}", ("id", id));

    private static (string, string)[] One(string server, bool again) => again ? [("server", server), ("refresh", "1")] : [("server", server)];
}
