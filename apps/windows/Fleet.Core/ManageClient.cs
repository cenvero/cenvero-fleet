// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json;

namespace Fleet.Core;

/// <summary>Settings, whom to tell, backups, scripts, templates, agents and new servers. Yes says that the user has agreed.</summary>
public sealed partial class FleetClient
{
    private static ManageJson Some => ManageJson.Default;

    // Settings

    public async Task<List<Feature.Setting>> Settings(CancellationToken stop = default) => (await Get("/api/app/settings/list", Some.SettingList, stop)).Settings ?? [];
    /// <summary>True when it counts only once Fleet has started again.</summary>
    public async Task<bool> SaveSetting(Feature.Setting setting, JsonElement value, bool yes) =>
        (await Post("/api/app/settings/save", new Feature.SettingOrder(setting.Key, value, setting.Value, yes), Some.SettingOrder, Some.SettingAnswer)).Restart;

    public Task<Feature.WarnLimits> WarnLimits(CancellationToken stop = default) => Get("/api/app/alerts/limits", Some.WarnLimits, stop);
    public Task SaveWarnLimits(Feature.WarnLimits limits, Feature.WarnLimits before) =>
        Post("/api/app/alerts/limits", new Feature.WarnLimitsOrder(limits.Cpu, limits.Memory, limits.Disk, limits.RepeatHours, before), Some.WarnLimitsOrder);

    // Whom Fleet tells

    public Task<Feature.NoticeList> Notices(CancellationToken stop = default) => Get("/api/app/notify/list", Some.NoticeList, stop);
    public Task SaveNotice(Feature.NoticeOrder order) => Post("/api/app/notify/save", order, Some.NoticeOrder);
    public Task RemoveNotice(string id) => Post("/api/app/notify/remove", ("id", id));
    /// <summary>Sends one message now. Null when it arrived, otherwise why not.</summary>
    public async Task<string?> TryNotice(string id) => Read(await connection.Send(HttpMethod.Post, "/api/app/notify/test", [("id", id)]), Some.NoticeTest) is { Arrived: false } test
        ? string.IsNullOrEmpty(test.Error) ? "It did not arrive" : test.Error : null;

    // Backups

    public Task<Feature.BackupList> Backups(CancellationToken stop = default) => Get("/api/app/backups/list", Some.BackupList, stop);
    /// <summary>A large one is still being made when this returns; the list says so.</summary>
    public Task MakeBackup() => Post("/api/app/backups/make", new Feature.BackupPlace(), Some.BackupPlace);
    public Task<Feature.BackupContents> LookIntoBackup(string file, CancellationToken stop = default) => Get("/api/app/backups/check", Some.BackupContents, stop, ("file", file));
    public Task ScheduleBackups(Feature.BackupOrder order) => Post("/api/app/backups/schedule", order, Some.BackupOrder);
    public Task RemoveBackup(string file) => Post("/api/app/backups/remove", ("file", file));

    // Scripts

    public async Task<List<Feature.Script>> Scripts(CancellationToken stop = default) => (await Get("/api/app/scripts/list", Some.ScriptList, stop)).Scripts ?? [];
    public async Task<Feature.Script> Script(string name, CancellationToken stop = default) => (await Get("/api/app/scripts/script", Some.ScriptAnswer, stop, ("name", name))).Script;
    /// <summary>Before is the text as it was read; null for a new script, which never replaces another.</summary>
    public Task SaveScript(string name, string text, string? before) => Post("/api/app/scripts/save", new Feature.ScriptOrder(name, text, before is null, before), Some.ScriptOrder);
    public Task RemoveScript(string name) => Post("/api/app/scripts/remove", new Feature.NameOnly(name), All.NameOnly);
    /// <summary>Starts it like a command; its answers come the same way.</summary>
    public async Task<string> RunScript(string name, IReadOnlyList<string> servers, bool yes) => (await Post("/api/app/scripts/run", new Feature.ScriptRun(name, servers, yes), Some.ScriptRun, Json.Default.IdAnswer)).Id;

    // Templates

    public async Task<List<Feature.Template>> Templates(CancellationToken stop = default) => (await Get("/api/app/templates/list", Some.TemplateList, stop)).Templates ?? [];
    public async Task<Feature.TemplateText> Template(string name, CancellationToken stop = default) => (await Get("/api/app/templates/template", Some.TemplateAnswer, stop, ("name", name))).Template;
    /// <summary>Before is the template as it was read; null for a new one, which never replaces another.</summary>
    public Task SaveTemplate(Feature.TemplateText text, Feature.TemplateText? before) =>
        Post("/api/app/templates/save", new Feature.TemplateOrder(text.Name, text.Description, text.Services ?? [], text.Ports ?? [], text.Rules ?? [], text.Firewall, before is null, before), Some.TemplateOrder);
    public Task RemoveTemplate(string name) => Post("/api/app/templates/remove", ("name", name));
    public Task<Feature.TemplatePlan> PlanTemplate(string name, string server) => Post("/api/app/templates/plan", new Feature.TemplateUse(name, server), Some.TemplateUse, Some.TemplatePlan);
    public Task ApplyTemplate(string name, string server, bool yes) => Post("/api/app/templates/apply", new Feature.TemplateUse(name, server, yes), Some.TemplateUse);

    // Fleet's own programs on the servers

    public Task<Feature.AgentList> Agents(CancellationToken stop = default) => Get("/api/app/agents/list", Some.AgentList, stop);
    public Task<Feature.AgentRounds> AgentRounds(CancellationToken stop = default) => Get("/api/app/agents/auto", Some.AgentRounds, stop);
    public Task SwitchAgentRounds(bool on) => Post("/api/app/agents/auto", new Feature.AgentSwitch(on), Some.AgentSwitch);
    /// <summary>One server after the other. Returns what to follow it with.</summary>
    public async Task<string> UpdateAgents(IReadOnlyList<string> servers, bool yes) => (await Post("/api/app/agents/update", new Feature.AgentOrder(servers, 1, yes), Some.AgentOrder, Json.Default.IdAnswer)).Id;

    // Servers that connect by themselves

    public Task<Feature.Enrolling> Enrolling(CancellationToken stop = default) => Get("/api/app/enroll/list", Some.Enrolling, stop);
    public Task<Feature.Enrollment> Enroll(string name, string address, bool yes) => Post("/api/app/enroll/start", new Feature.EnrollOrder(name, address.Length > 0 ? address : null, yes), Some.EnrollOrder, Some.Enrollment);
    public Task CancelEnroll(string name) => Post("/api/app/enroll/cancel", ("name", name));

    // Programs that can learn how to use Fleet

    public async Task<List<Feature.Helper>> Helpers(CancellationToken stop = default) => (await Get("/api/app/helpers/agents", Some.HelperList, stop)).Agents ?? [];
    public Task Teach(string helper, bool on, bool yes) => Post($"/api/app/helpers/{(on ? "install" : "remove")}", new Feature.HelperOrder(helper, yes), Some.HelperOrder);
}
