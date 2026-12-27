// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json.Serialization;

namespace Fleet.Core;

/// <summary>
/// What the daemon says about the features besides servers, files and playbooks. Fields the app
/// does not use are left out; what the daemon does not know is null here.
/// </summary>
public static partial class Feature
{
    // The frame of the app

    /// <summary>What the first page shows about each feature. A part that is missing is not known, which is not the same as nothing.</summary>
    public sealed record Glance
    {
        public GlanceTunnels? Tunnels { get; init; }
        public GlanceSchedules? Schedules { get; init; }
        public GlanceJobs? Jobs { get; init; }
        public GlanceFiles? Files { get; init; }
        public GlanceTotal? Secrets { get; init; }
        public GlanceTotal? Tokens { get; init; }
        public GlanceKeys? Keys { get; init; }
        public GlanceHealth? Health { get; init; }
        public GlanceDrift? Drift { get; init; }
        public GlanceBackup? Backup { get; init; }
    }
    public sealed record GlanceTunnels(int Open, FirstTunnel? First);
    public sealed record FirstTunnel(string Name, string Server, int Port, int LocalPort);
    public sealed record GlanceSchedules(int Total, NextSchedule? Next);
    public sealed record NextSchedule(string Name, string Server, DateTimeOffset At);
    public sealed record GlanceJobs(int Running, int FailedToday);
    public sealed record GlanceFiles(int Moving, int Syncs);
    public sealed record GlanceTotal(int Total, DateTimeOffset? Oldest);
    public sealed record GlanceKeys(string? Algorithm, bool PostQuantum, DateTimeOffset? Since);
    public sealed record GlanceHealth(int Ok, int Problems);
    public sealed record GlanceDrift(int Servers, int Changed);
    public sealed record GlanceBackup(DateTimeOffset? Last);

    /// <summary>Something that goes on or waits.</summary>
    public sealed record Now(string Id, string Kind, string Title, string State)
    {
        public string? Server { get; init; }
        public string? Detail { get; init; }
        public List<string>? Servers { get; init; }
        public double? Progress { get; init; }
        public DateTimeOffset? Started { get; init; }
        public DateTimeOffset? Until { get; init; }
    }
    public sealed record NowList(List<Now>? Items);

    // Work

    public sealed record Tunnel(string Id, string Name, string Server, string Host, int Port, int LocalPort, string State)
    {
        public string? Error { get; init; }
        public DateTimeOffset? Since { get; init; }
        /// <summary>It is opened again after a restart.</summary>
        public bool Keep { get; init; }
        public int? Connections { get; init; }
        public long? Sent { get; init; }
        public long? Received { get; init; }
        [JsonIgnore] public bool IsOpen => State == "open";
        /// <summary>Open, or trying to be.</summary>
        [JsonIgnore] public bool IsActive => State is "open" or "connecting";
        [JsonIgnore] public string Address => $"127.0.0.1:{LocalPort}";
        [JsonIgnore] public long Traffic => (Sent ?? 0) + (Received ?? 0);
    }
    public sealed record TunnelList(List<Tunnel>? Tunnels);
    public sealed record TunnelAnswer(Tunnel Tunnel);
    public sealed record NewTunnel(string Name, string Server, string Host, int Port, int LocalPort, bool Keep);
    /// <summary>Something that listens on a server.</summary>
    public sealed record Listener(int Port, string? Name, string? Program, bool Web, string? Host)
    {
        [JsonIgnore] public string What => !string.IsNullOrEmpty(Name) ? Name : !string.IsNullOrEmpty(Program) ? Program : "Service";
    }
    public sealed record ListenerList(List<Listener>? Services, string? Error, bool Refreshing);

    public sealed record Schedule(string Server, string Name, [property: JsonPropertyName("schedule")] string Times, string Command)
    {
        public string? Words { get; init; }
        public string? Zone { get; init; }
        public string? Error { get; init; }
        public List<DateTimeOffset>? Next { get; init; }
        /// <summary>False for one that somebody made by hand. Fleet does not change it.</summary>
        public bool Managed { get; init; }
        [JsonIgnore] public string Id => $"{Server}/{Name}";
    }
    /// <summary>How a server answered, and when.</summary>
    public sealed record Asked(string Server, DateTimeOffset? AsOf, string? Error);
    public sealed record ScheduleList(List<Schedule>? Schedules, List<Asked>? Servers, bool Refreshing);
    /// <summary>The schedule as the app has read it. A server that has another one by now keeps that.</summary>
    public sealed record ScheduleBefore(string Server, string Name, string Schedule, string Command);
    public sealed record ScheduleOrder(IReadOnlyList<string> Servers, string Name, string Schedule, string Command)
    {
        /// <summary>Null says that it is a new one, so it is always sent.</summary>
        [JsonIgnore(Condition = JsonIgnoreCondition.Never)] public ScheduleBefore? Previous { get; init; }
        public bool Confirmed { get; init; }
    }
    public sealed record ScheduleName(string Server, string Name, bool Confirmed = false);
    public sealed record SchedulePreview(string? Words, List<DateTimeOffset>? Next, string? Zone);

    public sealed record BackgroundJob(int Id, string? Name, string Server, string Command, string Status, DateTimeOffset Started)
    {
        public int? ExitCode { get; init; }
        public DateTimeOffset? Finished { get; init; }
        public string? LostReason { get; init; }
        public string? StoppedBy { get; init; }
        [JsonIgnore] public bool IsOver => Status != "running";
        [JsonIgnore] public string Title => string.IsNullOrEmpty(Name) ? Command : Name;
        /// <summary>"done" only says that it is over; how it ended is in its exit code. One that was stopped has not failed.</summary>
        [JsonIgnore] public bool Failed => Status is "failed" or "lost" || Status == "done" && ExitCode is not (null or 0);
        [JsonIgnore] public string Words => Status switch { "running" => "Running", "stopped" => "Stopped", "lost" => "Lost", _ => Failed ? $"Failed, exit {ExitCode ?? 1}" : "Done" };
        /// <summary>The same with how long it took.</summary>
        [JsonIgnore] public string Outcome => Status == "done" && !Failed && Finished is { } end ? $"OK, {Wording.Span(end - Started)}" : Words;
    }
    public sealed record BackgroundJobList(List<BackgroundJob>? Jobs);
    public sealed record BackgroundJobAnswer(BackgroundJob Job);
    public sealed record NewBackgroundJob(string Server, string Name, string Command, bool Confirmed = false);
    public sealed record JobChunk(string? Text, long After);
    public sealed record JobOffline(string? Message);

    /// <summary>A change that goes back by itself unless somebody keeps it.</summary>
    public sealed record Guard(string Id, string Server, string State)
    {
        public string? Title { get; init; }
        public string? Command { get; init; }
        public string? Undo { get; init; }
        public string? Error { get; init; }
        public DateTimeOffset? Until { get; init; }
        public DateTimeOffset? Created { get; init; }
        [JsonIgnore] public bool IsWaiting => State == "waiting";
    }
    public sealed record GuardList(List<Guard>? Guards);
    public sealed record NewGuard(string Server, string Title, string Command, string Undo, int Minutes, bool Confirmed = false);

    // Security

    public sealed record SecretUse(string Kind, string Name);
    public sealed record Secret(string Name, DateTimeOffset Created, List<SecretUse>? UsedBy);
    public sealed record SecretsList(List<Secret>? Secrets);
    public sealed record SecretValue(string Name, string Value, bool New);
    public sealed record SecretLength(string Name, int Length);
    public sealed record NameOnly(string Name);

    public sealed record TokenUse(int Count, DateTimeOffset? Last);
    public sealed record Token(string Prefix, string Name, DateTimeOffset Created)
    {
        public string? Kind { get; init; }
        public List<string>? Servers { get; init; }
        public List<string>? Groups { get; init; }
        public List<string>? AllowCommands { get; init; }
        public List<string>? DenyCommands { get; init; }
        public List<string>? AllowSecrets { get; init; }
        public bool ReadOnlyDefault { get; init; }
        public bool DestructiveAllowed { get; init; }
        /// <summary>False for one without any limit.</summary>
        public bool? Scoped { get; init; }
        public DateTimeOffset? Expires { get; init; }
        public TokenUse? Use { get; init; }
        [JsonIgnore] public Rights Rights => new(AllowCommands ?? [], DenyCommands ?? [], ReadOnlyDefault, DestructiveAllowed, Scoped != false);
        [JsonIgnore] public string Who => Kind switch { "person" => "Person", "agent" => "AI agent", "script" => "Script", _ => "Access token" };
        /// <summary>The groups and servers it is for, by the names people know; empty for all.</summary>
        public string Where(IEnumerable<ServerGroup> groups) => string.Join(", ", [.. (Groups ?? []).Select(tags => ServerGroup.Named(groups, tags)), .. Servers ?? []]);
        public bool IsOver(DateTimeOffset now) => Expires <= now;
        public string Expiry(DateTimeOffset now)
        {
            if (Expires is not { } end) return "never";
            if (end <= now) return "Expired";
            var days = (int)(end - now).TotalDays;
            return days == 0 ? "in " + Wording.Span(end - now) : days == 1 ? "in 1 day" : days <= 7 ? $"in {days} days" : Wording.Day(end);
        }
    }
    public sealed record TokenList(List<Token>? Tokens);
    public sealed record NewToken(string Name, string Kind, IReadOnlyList<string> Servers, IReadOnlyList<string> Groups, IReadOnlyList<string> AllowCommands, IReadOnlyList<string> AllowSecrets, bool ReadOnlyDefault, bool DestructiveAllowed, DateTimeOffset? Expires)
    {
        public IReadOnlyList<string> DenyCommands { get; init; } = [];
    }
    /// <summary>The value is the token itself, and the daemon never tells it again.</summary>
    public sealed record NewTokenAnswer(string Value);

    public sealed record Rules(List<string> Never, List<string> Ask, List<string> Hide, bool HideUsual)
    {
        public static readonly Rules None = new([], [], [], true);
        [JsonIgnore] public int Count => Never.Count + Ask.Count + Hide.Count;
        /// <summary>One of the three lists as another one.</summary>
        public Rules With(string part, List<string> items) => part switch { "never" => this with { Never = items }, "ask" => this with { Ask = items }, _ => this with { Hide = items } };
        public List<string> Of(string part) => part switch { "never" => Never, "ask" => Ask, _ => Hide };
    }
    public sealed record RulesOrder(List<string> Never, List<string> Ask, List<string> Hide, bool HideUsual, Rules Previous);
    public sealed record RuleTest(string Command);
    public sealed record RuleAnswer(string? Result, string? Rule);

    public sealed record Key(string Algorithm, string Fingerprint, bool PostQuantum, bool Current, string? Role, DateTimeOffset? Since);
    public sealed record KeyHolder(string Server, string State);
    public sealed record KeyReport(List<Key>? Keys, List<KeyHolder>? Servers)
    {
        /// <summary>The one Fleet signs in with now.</summary>
        [JsonIgnore] public Key? SignIn => Keys?.Find(k => k.Current && k.Role != "identity") ?? Keys?.Find(k => k.Current);
    }
    /// <summary>What a new key would mean. The lists name servers.</summary>
    public sealed record KeyPlan
    {
        public List<string>? Own { get; init; }
        public List<string>? Offline { get; init; }
        public List<string>? Blockers { get; init; }
        /// <summary>The last change did not end; the next one finishes it first.</summary>
        public bool Interrupted { get; init; }
        /// <summary>Some servers are getting the new kind of key right now.</summary>
        public bool Moving { get; init; }
        public bool CanMove { get; init; }
    }
    public sealed record KeyRotation(bool SkipUnreachable, bool Confirmed);
    public sealed record Yes(bool Confirmed);

    public sealed record LogEntry(string Id, DateTimeOffset At, string Who, string Action)
    {
        public string? Server { get; init; }
        public string? Target { get; init; }
        public string? Kind { get; init; }
        public string? Detail { get; init; }
    }
    public sealed record LogPage(List<LogEntry>? Entries, bool More, string? Next);
    public sealed record LogEntries(List<LogEntry>? Entries);
    public sealed record LogProof(bool Supported, bool Intact, int? Entries, int? Unchecked, List<string>? Problems);

    /// <summary>Servers that belong together by their tags; also those that join later.</summary>
    /// <summary>The other tags of these servers stay; one without a value is taken away.</summary>
    public sealed record TagOrder(IReadOnlyList<string> Servers, IReadOnlyDictionary<string, string> Tags);

    // Ports

    /// <summary>A port of a server: what listens there, and who can reach it.</summary>
    public sealed record Port([property: JsonPropertyName("port")] int Number, string Protocol, bool Listening)
    {
        /// <summary>The last one of several in a row.</summary>
        public int? To { get; init; }
        /// <summary>Null when nobody can tell, such as without the rights to read the firewall.</summary>
        public bool? Open { get; init; }
        public string? Name { get; init; }
        public string? Program { get; init; }
        public string? From { get; init; }
        public string? Address { get; init; }
        /// <summary>Fleet itself comes in here.</summary>
        public bool Yours { get; init; }
        /// <summary>Only programs of the server itself reach it.</summary>
        public bool Local { get; init; }
        public bool Web { get; init; }
        [JsonIgnore] public string Id => $"{Number}/{Protocol}/{Address}/{From}";
        [JsonIgnore] public string Shown => (To is { } last ? $"{Number}–{last}" : $"{Number}") + (Protocol == "tcp" ? "" : " " + Protocol.ToUpperInvariant());
        [JsonIgnore] public string What => !string.IsNullOrEmpty(Name) ? Name : Program ?? "";
    }
    public sealed record PortsFirewall(bool? Enabled, string? Kind, string? Error);
    public sealed record PortsReport
    {
        public List<Port>? Ports { get; init; }
        public List<string>? Rules { get; init; }
        public PortsFirewall? Firewall { get; init; }
        public string? Error { get; init; }
        public DateTimeOffset? AsOf { get; init; }
        public bool Refreshing { get; init; }
    }
    public sealed record PortOrder(string Server, int Port, string Protocol, bool Open, bool Confirmed);
    public sealed record FirewallOrder(string Server, bool Enabled, bool Confirmed);
    public sealed record FirewallRule(string Server, string Rule, bool Confirmed);
    /// <summary>What became of a change that goes back unless it is kept.</summary>
    public sealed record ChangeAnswer(bool Changed, string? Note = null);

    // Looking after things

    public sealed record HealthFix(string Task);
    public sealed record HealthCheck(string Id, string State, string Title, string? Detail, HealthFix? Fix);
    public sealed record HealthRow(string Server, string State, List<HealthCheck>? Checks, DateTimeOffset? AsOf, string? Error);
    public sealed record HealthReport(List<HealthRow>? Servers, bool Refreshing);
    /// <summary>One server looked at thoroughly, alone or as the only one of a list.</summary>
    public sealed record DoctorAnswer
    {
        public List<HealthRow>? Servers { get; init; }
        public string? Server { get; init; }
        public string? State { get; init; }
        public string? Error { get; init; }
        public List<HealthCheck>? Checks { get; init; }
        public DateTimeOffset? AsOf { get; init; }
        [JsonIgnore] public HealthRow? Row => Servers is [var one, ..] ? one : Server is null ? null : new(Server, State ?? "unknown", Checks, AsOf, Error);
    }

    public sealed record WatchedFile(string Path, string State, DateTimeOffset? Seen, string? Why)
    {
        /// <summary>What is different besides the content, in sentences without the file's name.</summary>
        public List<string>? Changes { get; init; }
        /// <summary>Where it leads, when it is a link. The file there is watched with it.</summary>
        public string? Link { get; init; }
        /// <summary>Captured by an older Fleet, without owner and permissions.</summary>
        public bool ContentOnly { get; init; }
        [JsonIgnore] public bool IsAsItWas => State == "unchanged";
        [JsonIgnore] public bool HasWhy => !string.IsNullOrEmpty(Why);
        /// <summary>Changed or gone. What could not be looked at is no change.</summary>
        [JsonIgnore] public bool HasChanged => State is "changed" or "missing";
        /// <summary>Whether one can say that it is right, or have it put back. Only a person can put a link right that somebody else has made.</summary>
        [JsonIgnore] public bool CanBeDecided => State == "missing" || State == "changed" && !HasWhy;
    }
    public sealed record WatchedServer(string Server, DateTimeOffset? Captured, DateTimeOffset? Checked, List<WatchedFile>? Files, string? Error);
    public sealed record WatchReport(List<WatchedServer>? Servers, bool Refreshing);
    /// <summary>A watched file with what has changed in it.</summary>
    public sealed record FileDiff(string Path, string State, string? Diff, string? Note, string? Why, bool Truncated);
    public sealed record WatchOrder(string Server, IReadOnlyList<string> Paths);
    public sealed record FileOrder(string Server, string Path, bool Confirmed = false);

    /// <summary>What a server is made of. Everything but its name can be unknown.</summary>
    public sealed record Machine(string Server)
    {
        public string? Hostname { get; init; }
        public string? Os { get; init; }
        public string? OsVersion { get; init; }
        public string? Arch { get; init; }
        public string? AgentVersion { get; init; }
        public string? Error { get; init; }
        public int? CpuCount { get; init; }
        public long? MemoryBytes { get; init; }
        public long? DiskBytes { get; init; }
        public long? DiskUsedBytes { get; init; }
        public List<string>? PublicIps { get; init; }
        public List<string>? PrivateIps { get; init; }
        [JsonIgnore] public string System => string.Join(" ", new[] { Os, OsVersion }.Where(p => !string.IsNullOrEmpty(p)));
        [JsonIgnore] public IReadOnlyList<string> Addresses => [.. PublicIps ?? [], .. PrivateIps ?? []];
    }
    public sealed record MachineList(List<Machine>? Servers, bool Refreshing);

    // Folders

    public sealed record FolderPlace(string Server, string Path);
    public sealed record FolderPair(FolderPlace A, FolderPlace B);
    public sealed record FolderEntry(string Path)
    {
        public bool Folder { get; init; }
        public bool FolderA { get; init; }
        public bool FolderB { get; init; }
        public int? Files { get; init; }
        public long? Bytes { get; init; }
        public long? BytesA { get; init; }
        public long? BytesB { get; init; }
    }
    public sealed record FolderCounts(int OnlyA, int OnlyB, int Different, int Same, int Unsure);
    /// <summary>Two folders held against each other.</summary>
    public sealed record FolderDiff(List<FolderEntry>? OnlyA, List<FolderEntry>? OnlyB, List<FolderEntry>? Different, List<FolderEntry>? Same, List<FolderEntry>? Unsure, FolderCounts Counts, bool More);

    public sealed record Sync(string Id, string Server, string Local, string Remote, string State)
    {
        public string? Name { get; init; }
        /// <summary>The side that is copied: "local" or "remote".</summary>
        public string? From { get; init; }
        public string? Error { get; init; }
        /// <summary>How much waits for a yes because it would be deleted.</summary>
        public int? Held { get; init; }
        public string? HeldWhy { get; init; }
        public int? Files { get; init; }
        public int? Skipped { get; init; }
        public bool NoDelete { get; init; }
        public bool Keep { get; init; }
        public double? Progress { get; init; }
        public DateTimeOffset? Last { get; init; }
    }
    public sealed record SyncList(List<Sync>? Syncs);
    public sealed record NewSync(string Server, string Local, string Remote, string From, string Name, bool NoDelete, bool Keep, bool Confirmed = false);
    public sealed record SyncItem(string Path, string Action, long? Bytes);
    /// <summary>What keeping two folders the same would do at first.</summary>
    public sealed record SyncPlan(int Copy, int Delete, long? Bytes, List<SyncItem>? Files, string? Held, bool More);
}

/// <summary>Reads and writes the JSON of the features. Apart from the rest, as some names are the same.</summary>
[JsonSourceGenerationOptions(PropertyNamingPolicy = JsonKnownNamingPolicy.SnakeCaseLower, DefaultIgnoreCondition = JsonIgnoreCondition.WhenWritingNull)]
[JsonSerializable(typeof(Feature.Glance))]
[JsonSerializable(typeof(Feature.NowList))]
[JsonSerializable(typeof(Feature.TunnelList))]
[JsonSerializable(typeof(Feature.TunnelAnswer))]
[JsonSerializable(typeof(Feature.NewTunnel))]
[JsonSerializable(typeof(Feature.ListenerList))]
[JsonSerializable(typeof(Feature.ScheduleList))]
[JsonSerializable(typeof(Feature.ScheduleOrder))]
[JsonSerializable(typeof(Feature.ScheduleName))]
[JsonSerializable(typeof(Feature.SchedulePreview))]
[JsonSerializable(typeof(Feature.BackgroundJobList))]
[JsonSerializable(typeof(Feature.BackgroundJobAnswer))]
[JsonSerializable(typeof(Feature.NewBackgroundJob))]
[JsonSerializable(typeof(Feature.JobChunk))]
[JsonSerializable(typeof(Feature.JobOffline))]
[JsonSerializable(typeof(Feature.GuardList))]
[JsonSerializable(typeof(Feature.NewGuard))]
[JsonSerializable(typeof(Feature.SecretsList))]
[JsonSerializable(typeof(Feature.SecretValue))]
[JsonSerializable(typeof(Feature.SecretLength))]
[JsonSerializable(typeof(Feature.NameOnly))]
[JsonSerializable(typeof(Feature.TokenList))]
[JsonSerializable(typeof(Feature.NewToken))]
[JsonSerializable(typeof(Feature.NewTokenAnswer))]
[JsonSerializable(typeof(Feature.Rules))]
[JsonSerializable(typeof(Feature.RulesOrder))]
[JsonSerializable(typeof(Feature.RuleTest))]
[JsonSerializable(typeof(Feature.RuleAnswer))]
[JsonSerializable(typeof(Feature.KeyReport))]
[JsonSerializable(typeof(Feature.KeyPlan))]
[JsonSerializable(typeof(Feature.KeyRotation))]
[JsonSerializable(typeof(Feature.Yes))]
[JsonSerializable(typeof(Feature.LogPage))]
[JsonSerializable(typeof(Feature.LogEntries))]
[JsonSerializable(typeof(Feature.LogProof))]
[JsonSerializable(typeof(Feature.TagOrder))]
[JsonSerializable(typeof(Feature.PortsReport))]
[JsonSerializable(typeof(Feature.PortOrder))]
[JsonSerializable(typeof(Feature.FirewallOrder))]
[JsonSerializable(typeof(Feature.FirewallRule))]
[JsonSerializable(typeof(Feature.ChangeAnswer))]
[JsonSerializable(typeof(Feature.HealthReport))]
[JsonSerializable(typeof(Feature.DoctorAnswer))]
[JsonSerializable(typeof(Feature.WatchReport))]
[JsonSerializable(typeof(Feature.FileDiff))]
[JsonSerializable(typeof(Feature.WatchOrder))]
[JsonSerializable(typeof(Feature.FileOrder))]
[JsonSerializable(typeof(Feature.MachineList))]
[JsonSerializable(typeof(Feature.FolderPair))]
[JsonSerializable(typeof(Feature.FolderDiff))]
[JsonSerializable(typeof(Feature.SyncList))]
[JsonSerializable(typeof(Feature.NewSync))]
[JsonSerializable(typeof(Feature.SyncPlan))]
public sealed partial class FeatureJson : JsonSerializerContext;
