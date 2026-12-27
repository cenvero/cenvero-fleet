// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json;
using System.Text.Json.Serialization;

namespace Fleet.Core;

/// <summary>What one arranges once: settings, whom to tell, backups, scripts, templates and new servers.</summary>
public static partial class Feature
{
    // Settings

    public sealed record SettingOption(string Value, string Title);
    /// <summary>A setting of Fleet with all one has to know to change it. Its value is on or off, a number or a text.</summary>
    public sealed record Setting(string Key, string Section, string Title, string Help, string Kind, JsonElement Value)
    {
        public List<SettingOption>? Choices { get; init; }
        public int? Min { get; init; }
        public int? Max { get; init; }
        /// <summary>It counts only once Fleet has started again.</summary>
        public bool Restart { get; init; }
        public string? Warning { get; init; }
        [JsonIgnore] public bool IsOn => Value.ValueKind == JsonValueKind.True;
        [JsonIgnore] public int Number => Value.ValueKind == JsonValueKind.Number && Value.TryGetDouble(out var number) ? (int)number : 0;
        [JsonIgnore] public string Text => Value.ValueKind == JsonValueKind.String ? Value.GetString() ?? "" : Value.GetRawText();
    }
    public sealed record SettingList(List<Setting>? Settings);
    public sealed record SettingOrder(string Key, JsonElement Value, JsonElement Previous, bool Confirmed);
    public sealed record SettingAnswer(Setting? Setting, bool Restart);

    /// <summary>From how many percent on a reading is worth a warning.</summary>
    public sealed record WarnLimit(double Warning, double Critical);
    /// <summary>The limits of all readings, and after how many hours a message about the same comes again; 0 is only once.</summary>
    public sealed record WarnLimits(WarnLimit Cpu, WarnLimit Memory, WarnLimit Disk, double RepeatHours);
    public sealed record WarnLimitsOrder(WarnLimit Cpu, WarnLimit Memory, WarnLimit Disk, double RepeatHours, WarnLimits Previous);

    // Whom Fleet tells

    /// <summary>A place that gets messages. Its address is never told, only what it looks like.</summary>
    public sealed record NoticeTarget(string Id, string Kind, string Shown, List<string>? Events, bool Internal, bool Signed);
    public sealed record NoticeEvent(string Id, string Title);
    public sealed record NoticeList(List<NoticeTarget>? Targets, List<NoticeEvent>? Events)
    {
        /// <summary>What a place is told about, in words.</summary>
        public string About(NoticeTarget target) => string.Join(", ", (target.Events ?? []).Select(id => Events?.Find(e => e.Id == id)?.Title).OfType<string>());
    }
    /// <summary>A new place, or a change of one. Without an address the one there is stays.</summary>
    public sealed record NoticeOrder(string? Id, string Kind, string? Url, IReadOnlyList<string> Events, bool Internal);
    public sealed record NoticeTest(bool Arrived, string? Error);

    // Backups

    public sealed record Backup(string File, DateTimeOffset Created, long Bytes, bool Scheduled);
    public sealed record BackupPlan(string? Every, int? Keep, string? Folder)
    {
        public DateTimeOffset? Next { get; init; }
        public string? Error { get; init; }
    }
    public sealed record BackupList(List<Backup>? Backups, BackupPlan? Schedule, bool Making);
    public sealed record BackupPlace(string? Folder = null);
    public sealed record BackupOrder(string Every, int Keep, string Folder);
    /// <summary>What a backup holds, without unpacking it.</summary>
    public sealed record BackupContents(DateTimeOffset Created, long Bytes, int Servers, bool Keys, bool Secrets)
    {
        public string? Version { get; init; }
        /// <summary>Why this Fleet cannot restore it.</summary>
        public string? Problem { get; init; }
        [JsonIgnore] public string Words => !string.IsNullOrEmpty(Problem) ? Problem
            : $"Can be restored: {string.Join(", ", new[] { Servers == 1 ? "1 server" : $"{Servers} servers", Keys ? "keys" : "", Secrets ? "secrets" : "" }.Where(p => p.Length > 0))}{(string.IsNullOrEmpty(Version) ? "" : $", made with Fleet {Version}")}";
    }

    // Scripts

    public sealed record Script(string Name)
    {
        public string? Title { get; init; }
        /// <summary>Only when a single one is read.</summary>
        public string? Text { get; init; }
        public int? Lines { get; init; }
        public DateTimeOffset? Changed { get; init; }
        [JsonIgnore] public string Heading => string.IsNullOrEmpty(Title) ? Name : Title;
    }
    public sealed record ScriptList(List<Script>? Scripts);
    public sealed record ScriptAnswer(Script Script);
    /// <summary>Previous is the text as it was read; a new script has none and never replaces another.</summary>
    public sealed record ScriptOrder(string Name, string Text, bool New, string? Previous);
    public sealed record ScriptRun(string Name, IReadOnlyList<string> Servers, bool Confirmed);

    // Templates

    /// <summary>How a kind of server is set up, as the list tells it.</summary>
    public sealed record Template(string Name)
    {
        public string? Description { get; init; }
        public int? Services { get; init; }
        public List<int>? Ports { get; init; }
        public List<string>? UsedBy { get; init; }
        /// <summary>Why it cannot be read.</summary>
        public string? Error { get; init; }
    }
    public sealed record TemplateList(List<Template>? Templates);
    public sealed record TemplateService(string Name, bool Critical = false, string? LogPath = null, string? Action = null);
    /// <summary>A template as a whole.</summary>
    public sealed record TemplateText(string Name)
    {
        public string? Description { get; init; }
        public List<TemplateService>? Services { get; init; }
        public List<int>? Ports { get; init; }
        public List<string>? Rules { get; init; }
        /// <summary>Null leaves the firewall as it is.</summary>
        public bool? Firewall { get; init; }
    }
    public sealed record TemplateAnswer(TemplateText Template);
    public sealed record TemplateOrder(string Name, string? Description, List<TemplateService> Services, List<int> Ports, List<string> Rules, bool? Firewall, bool New, TemplateText? Previous);
    public sealed record TemplateUse(string Name, string Server, bool Confirmed = false);
    public sealed record TemplateStep(string Title, string State)
    {
        [JsonIgnore] public bool IsThere => State == "same";
    }
    /// <summary>What a template would change on a server.</summary>
    public sealed record TemplatePlan(List<TemplateStep>? Steps, int Changes);

    // Fleet's own programs on the servers

    public sealed record Agent(string Server, string State)
    {
        public string? Version { get; init; }
        public bool Offline { get; init; }
        public DateTimeOffset? Seen { get; init; }
    }
    public sealed record AgentList(string Version, List<Agent>? Agents);
    public sealed record AgentRound(DateTimeOffset At, int Updated, int Current, int Failed, int Left)
    {
        public List<string>? FailedOn { get; init; }
        public string? Error { get; init; }
        [JsonIgnore] public string Words => Failed > 0 ? $"{Failed} did not work" : Updated > 0 ? $"{Updated} updated" : "all were up to date";
    }
    /// <summary>What Fleet does about old agents by itself.</summary>
    public sealed record AgentRounds(bool Enabled, bool Updates, bool Running)
    {
        public string? Why { get; init; }
        public DateTimeOffset? Next { get; init; }
        public AgentRound? Last { get; init; }
    }
    public sealed record AgentSwitch(bool Enabled);
    public sealed record AgentOrder(IReadOnlyList<string> Servers, int AtOnce, bool Confirmed);

    // Servers that connect by themselves

    public sealed record Enrolled(string Server, string State, DateTimeOffset? Until, DateTimeOffset? Arrived);
    public sealed record Enrolling(List<Enrolled>? Servers, List<string>? Addresses)
    {
        /// <summary>False when nobody but this computer can reach Fleet.</summary>
        public bool? Listening { get; init; }
        public int? Port { get; init; }
        public bool HasArrived(string server) => Servers?.Exists(s => s.Server == server && s.State == "arrived") == true;
    }
    public sealed record EnrollOrder(string Name, string? Address, bool Confirmed);
    /// <summary>The way in for one server. The code comes only this once.</summary>
    public sealed record Enrollment(string Server, string Code, DateTimeOffset Until, string ByHand)
    {
        public string? Controller { get; init; }
        public string? Fingerprint { get; init; }
        /// <summary>What to paste on the server; without one there is only the way by hand, and Note says why.</summary>
        public string? Line { get; init; }
        public string? Script { get; init; }
        public string? Note { get; init; }
        [JsonIgnore] public string Paste => string.IsNullOrEmpty(Line) ? ByHand : Line;
    }

    // Programs that can learn how to use Fleet

    public sealed record Helper(string Id, string Name, bool Found, string State)
    {
        public List<string>? Files { get; init; }
        public string? Error { get; init; }
        [JsonIgnore] public string Words => !string.IsNullOrEmpty(Error) ? Error : State switch { "current" => "Knows Fleet", "old" => "Knows an older Fleet", "changed" => "Somebody has changed its instructions", _ => "Does not know Fleet" };
    }
    public sealed record HelperList(List<Helper>? Agents);
    public sealed record HelperOrder(string Id, bool Confirmed);
}

/// <summary>Reads and writes the JSON of what one arranges.</summary>
[JsonSourceGenerationOptions(PropertyNamingPolicy = JsonKnownNamingPolicy.SnakeCaseLower, DefaultIgnoreCondition = JsonIgnoreCondition.WhenWritingNull)]
[JsonSerializable(typeof(Feature.SettingList))]
[JsonSerializable(typeof(Feature.SettingOrder))]
[JsonSerializable(typeof(Feature.SettingAnswer))]
[JsonSerializable(typeof(Feature.WarnLimits))]
[JsonSerializable(typeof(Feature.WarnLimitsOrder))]
[JsonSerializable(typeof(Feature.NoticeList))]
[JsonSerializable(typeof(Feature.NoticeOrder))]
[JsonSerializable(typeof(Feature.NoticeTest))]
[JsonSerializable(typeof(Feature.BackupList))]
[JsonSerializable(typeof(Feature.BackupPlace))]
[JsonSerializable(typeof(Feature.BackupOrder))]
[JsonSerializable(typeof(Feature.BackupContents))]
[JsonSerializable(typeof(Feature.ScriptList))]
[JsonSerializable(typeof(Feature.ScriptAnswer))]
[JsonSerializable(typeof(Feature.ScriptOrder))]
[JsonSerializable(typeof(Feature.ScriptRun))]
[JsonSerializable(typeof(Feature.TemplateList))]
[JsonSerializable(typeof(Feature.TemplateAnswer))]
[JsonSerializable(typeof(Feature.TemplateOrder))]
[JsonSerializable(typeof(Feature.TemplateUse))]
[JsonSerializable(typeof(Feature.TemplatePlan))]
[JsonSerializable(typeof(Feature.AgentList))]
[JsonSerializable(typeof(Feature.AgentRounds))]
[JsonSerializable(typeof(Feature.AgentSwitch))]
[JsonSerializable(typeof(Feature.AgentOrder))]
[JsonSerializable(typeof(Feature.Enrolling))]
[JsonSerializable(typeof(Feature.EnrollOrder))]
[JsonSerializable(typeof(Feature.Enrollment))]
[JsonSerializable(typeof(Feature.HelperList))]
[JsonSerializable(typeof(Feature.HelperOrder))]
[JsonSerializable(typeof(bool))]
[JsonSerializable(typeof(int))]
[JsonSerializable(typeof(string))]
public sealed partial class ManageJson : JsonSerializerContext
{
    /// <summary>The value of a setting as the daemon wants it.</summary>
    public static JsonElement Value(bool on) => JsonSerializer.SerializeToElement(on, Default.Boolean);
    public static JsonElement Value(int number) => JsonSerializer.SerializeToElement(number, Default.Int32);
    public static JsonElement Value(string text) => JsonSerializer.SerializeToElement(text, Default.String);
}
