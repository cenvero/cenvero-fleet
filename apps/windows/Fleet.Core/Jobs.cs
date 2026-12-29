// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json.Serialization;

namespace Fleet.Core;

/// <summary>One thing the daemon can do on servers. It knows how; the app asks and shows.</summary>
public sealed class Offer
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string Title { get; set => field = value ?? ""; } = "";
    public string? About { get; set; }
    /// <summary>What the user has to know, and agree to, before it starts.</summary>
    public string? Confirm { get; set; }
    /// <summary>The systems it exists on: linux, darwin, windows. None named means all.</summary>
    public List<string> Systems { get; set => field = value ?? []; } = [];
    public List<OfferParam> Params { get; set => field = value ?? []; } = [];

    /// <summary>A server whose system is not known yet may be able to do it.</summary>
    public bool Works(Server server) => server.Os.Length == 0 || Systems.Count == 0 || Systems.Contains(server.Os);
}

/// <summary>Kind is service, text, port, choice or path.</summary>
public sealed class OfferParam
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string Title { get; set => field = value ?? ""; } = "";
    public string Kind { get; set => field = value ?? ""; } = "";
    public bool Optional { get; set; }
    public List<OfferChoice> Choices { get; set => field = value ?? []; } = [];
}

public sealed class OfferChoice
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string Title { get; set => field = value ?? ""; } = "";
}

public sealed class Catalog
{
    public List<Offer> Tasks { get; set => field = value ?? []; } = [];
}

/// <summary>What came out, as data. Each job fills in what it is about.</summary>
public sealed class JobValue
{
    public string? Text { get; set; }
    public int? Count { get; set; }
    /// <summary>Missing when the system does not say.</summary>
    public int? Security { get; set; }
    public bool? RestartNeeded { get; set; }
    public List<string> Names { get; set => field = value ?? []; } = [];
    /// <summary>What would be installed, with versions; missing from an older daemon.</summary>
    public List<Package> Packages { get; set => field = value ?? []; } = [];
    public List<JobItem> Items { get; set => field = value ?? []; } = [];
}

public sealed class Package
{
    public string Name { get; set => field = value ?? ""; } = "";
    public string? Version { get; set; }
}

/// <summary>A folder or a file and what it takes.</summary>
public sealed class JobItem
{
    public string Path { get; set => field = value ?? ""; } = "";
    public long Bytes { get; set; }
    public bool? Folder { get; set; }
}

public enum JobState { Pending, Running, Done, Failed, Refused, Approval, Cancelled }

/// <summary>How a job went on one server.</summary>
public sealed class JobResult
{
    public string Server { get; set => field = value ?? ""; } = "";
    [JsonPropertyName("state")]
    public string StateName { get; set => field = value ?? ""; } = "";
    /// <summary>One short sentence.</summary>
    public string? Summary { get; set; }
    public JobValue? Value { get; set; }
    /// <summary>From 0 to 1 while it runs, when that is really known.</summary>
    public double? Progress { get; set; }
    /// <summary>The technical side of it, for those who want to look.</summary>
    public string? Details { get; set; }

    [JsonIgnore]
    public JobState State { get => Jobs.State(StateName); init => StateName = value.ToString().ToLowerInvariant(); }
    [JsonIgnore]
    public bool IsOver => State is not (JobState.Pending or JobState.Running);
    /// <summary>How far it is, as far as it says so itself or in words.</summary>
    [JsonIgnore]
    public double? Share => State == JobState.Running ? Progress ?? Wording.Share(Summary) : null;
    /// <summary>Refused is not: nothing was done then, and the sentence says why.</summary>
    [JsonIgnore]
    public bool IsBad => State == JobState.Failed;
    [JsonIgnore]
    public string Words => !string.IsNullOrEmpty(Summary) ? Summary : State switch { JobState.Pending => "Waiting for its turn", JobState.Running => "Working", JobState.Approval => "Waits for approval", JobState.Cancelled => "Stopped", _ => "" };
}

/// <summary>Something the servers were asked to do, and how far it is.</summary>
public sealed class JobRun
{
    public string Id { get; set => field = value ?? ""; } = "";
    public string Task { get; set => field = value ?? ""; } = "";
    public string Title { get; set => field = value ?? ""; } = "";
    /// <summary>running, done or cancelled.</summary>
    public string State { get; set => field = value ?? ""; } = "";
    public Dictionary<string, string> Params { get; set => field = value ?? []; } = [];
    public DateTimeOffset StartedAt { get; set; }
    public DateTimeOffset? EndedAt { get; set; }
    public int Total { get; set; }
    /// <summary>How many servers have their turn at a time; 0 is all.</summary>
    public int AtOnce { get; set; }
    public List<JobResult> Results { get; set => field = value ?? []; } = [];

    [JsonIgnore]
    public bool IsOver => State != "running";
    /// <summary>From 0 to 1.</summary>
    [JsonIgnore]
    public double Progress => Total > 0 ? Results.Sum(r => r.IsOver ? 1 : r.Share ?? 0) / Total : 1;
    [JsonIgnore]
    public int Problems => Results.Count(r => r.IsBad);
    /// <summary>On how many servers nothing was done, for a reason.</summary>
    [JsonIgnore]
    public int Refused => Results.Count(r => r.State == JobState.Refused);
    /// <summary>How it stands as a whole.</summary>
    [JsonIgnore]
    public JobState Sign => !IsOver ? JobState.Running : State == "cancelled" ? JobState.Cancelled : Problems > 0 ? JobState.Failed : Refused == Total && Total > 0 ? JobState.Refused : JobState.Done;
    /// <summary>Looking can be stopped at any time; what changes a server only before it has begun there.</summary>
    [JsonIgnore]
    public bool CanStop => !IsOver && (Task is "check-updates" or "compare" or "disk-space" || Results.Any(r => r.State == JobState.Pending));

    public JobResult? On(string server) => Results.Find(r => r.Server == server);

    /// <summary>Takes in one event of the stream.</summary>
    public void Apply(JobResult result)
    {
        var at = Results.FindIndex(r => r.Server == result.Server);
        if (at < 0) Results.Add(result); else Results[at] = result;
    }

    /// <summary>The last event has no results; what is known stays.</summary>
    public void End(JobRun last) => (State, EndedAt) = (last.State, last.EndedAt);

    /// <summary>What is going on, or was done, as a person would say it.</summary>
    [JsonIgnore]
    public string Words
    {
        get
        {
            string unit = Params.TryGetValue("unit", out var name) ? Known.Service(name) : "a service", port = Params.GetValueOrDefault("port", "");
            var (now, then) = Task switch
            {
                "check-updates" => ("Looking for updates", "Looked for updates"),
                "install-updates" => ("Installing updates", "Updates installed"),
                "restart" => ("Restarting", "Restarted"),
                "service" => Params.GetValueOrDefault("action") switch
                {
                    "start" => ($"Starting {unit}", $"Started {unit}"),
                    "stop" => ($"Stopping {unit}", $"Stopped {unit}"),
                    _ => ($"Restarting {unit}", $"Restarted {unit}"),
                },
                "compare" => ("Comparing", "Compared"),
                "disk-space" => ("Measuring the folders", "Measured the folders"),
                "open-port" => ($"Opening port {port}", $"Opened port {port}"),
                "close-port" => ($"Closing port {port}", $"Closed port {port}"),
                _ => (Title, Title),
            };
            if (!IsOver) return now;
            if (State == "cancelled") return $"Stopped: {char.ToLowerInvariant(now[0])}{now[1..]}";
            if (Refused == Total && Total > 0) return $"Not done: {char.ToLowerInvariant(now[0])}{now[1..]}";
            return Problems == Total && Total > 0 ? $"{now} did not work" : then;
        }
    }

    /// <summary>Where, when and with how many problems.</summary>
    public string Where(DateTimeOffset now)
    {
        var place = Total == 1 ? Results.FirstOrDefault()?.Server ?? "One server" : $"{Total} servers";
        return IsOver ? $"{place}, {Wording.Ago(StartedAt, now)}{(Problems > 0 && Total > 1 ? $", {Problems} with a problem" : "")}{(Refused > 0 && Refused < Total ? $", {Refused} left out" : "")}" : place;
    }
}

public sealed class JobList
{
    public List<JobRun> Runs { get; set => field = value ?? []; } = [];
}

public sealed class JobOrder
{
    public required string Task { get; init; }
    public required IReadOnlyList<string> Servers { get; init; }
    public required IReadOnlyDictionary<string, string> Params { get; init; }
    public bool Confirm { get; init; }
    /// <summary>One server after the other, and no further when one has trouble. An older daemon does not know these.</summary>
    public int? AtOnce { get; init; }
    public bool? StopOnFailure { get; init; }
    /// <summary>Lets a person decide first.</summary>
    public bool? RequireApproval { get; init; }
}

/// <summary>What a job would run, for those who want to see it before.</summary>
public sealed class JobPreview
{
    public List<PreviewCommand> Commands { get; set => field = value ?? []; } = [];
}

public sealed class PreviewCommand
{
    public string System { get; set => field = value ?? ""; } = "";
    public List<string> Servers { get; set => field = value ?? []; } = [];
    public string Command { get; set => field = value ?? ""; } = "";
}

/// <summary>What several servers have.</summary>
public sealed record Shared(string Text, IReadOnlyList<string> Servers);

/// <summary>One step of something longer, such as adding a server.</summary>
public sealed class Step
{
    public string Stage { get; set => field = value ?? ""; } = "";
    [JsonPropertyName("state")]
    public string StateName { get; set => field = value ?? ""; } = "";
    public string? Summary { get; set; }
    public int? Done { get; set; }
    public int? Total { get; set; }
    [JsonIgnore]
    public JobState State => Jobs.State(StateName);
}

public sealed class StepsEnd
{
    public bool Ok { get; set; }
    public Api.ErrorDetail? Error { get; set; }
    public string? Details { get; set; }
}

/// <summary>A server to add. The password only ever travels in the body of the request.</summary>
public sealed class NewServer
{
    public required string Name { get; init; }
    public required string Address { get; init; }
    public int Port { get; init; } = 22;
    public required string User { get; init; }
    public string? Key { get; init; }
    public string? Password { get; init; }
    public bool Sudo { get; init; }
    /// <summary>Where the agent will listen; null is the usual port.</summary>
    public int? AgentPort { get; init; }
    /// <summary>Without the password, so that no log can ever have it.</summary>
    public override string ToString() => $"{Name} at {Address}";
}

/// <summary>A server of the list whose agent is set up again. What is null stays as it was the last time.</summary>
public sealed class ServerSetup
{
    public required string Name { get; init; }
    public int? Port { get; init; }
    public string? User { get; init; }
    /// <summary>Empty for Fleet's own.</summary>
    public string? Key { get; init; }
    public string? Password { get; init; }
    public bool? Sudo { get; init; }
    /// <summary>Another port than now moves the agent there.</summary>
    public int? AgentPort { get; init; }
    /// <summary>Without the password, so that no log can ever have it.</summary>
    public override string ToString() => Name;
}

public static class Jobs
{
    /// <summary>A state from a newer daemon counts as going on.</summary>
    public static JobState State(string name) => name switch
    {
        "pending" => JobState.Pending,
        "done" => JobState.Done,
        "failed" => JobState.Failed,
        "refused" => JobState.Refused,
        "approval" => JobState.Approval,
        "cancelled" => JobState.Cancelled,
        _ => JobState.Running,
    };

    /// <summary>The answers of a comparison, the most common first.</summary>
    public static List<Shared> Compared(IEnumerable<JobResult> results) =>
        [.. results.Where(r => r.State == JobState.Done && r.Value?.Text is not null).GroupBy(r => r.Value!.Text!).Select(same => new Shared(same.Key, [.. same.Select(r => r.Server)])).OrderByDescending(a => a.Servers.Count)];

    /// <summary>What a comparison has shown, in one sentence.</summary>
    public static string Difference(IReadOnlyList<Shared> answers)
    {
        if (answers.Count == 0) return "What runs where?";
        if (answers.Count == 1) return answers[0].Servers.Count == 1 ? answers[0].Text : "All the same";
        if (answers[0].Servers.Count == 1) return "Every one is different";
        var rest = answers.Skip(1).Sum(a => a.Servers.Count);
        return rest == 1 ? $"{answers[1].Servers[0]} is different" : $"{Wording.Spelled(rest)} are different";
    }
}

/// <summary>The updates of one server, from what was found and what was installed since.</summary>
public sealed record UpdateRow(Server Server, JobResult? Found, JobResult? Installed)
{
    public static UpdateRow Of(Server server, IReadOnlyList<JobRun> newestFirst)
    {
        JobRun? Last(string task) => newestFirst.FirstOrDefault(r => r.Task == task && r.On(server.Name) is not null);
        JobRun? found = Last("check-updates"), installed = Last("install-updates");
        // An installation counts only until somebody has looked again.
        return new UpdateRow(server, found?.On(server.Name), installed is not null && (found is null || installed.StartedAt > found.StartedAt) ? installed.On(server.Name) : null);
    }

    private bool IsInstalled => Installed?.State == JobState.Done;
    public int Count => IsInstalled ? 0 : Found?.Value?.Count ?? 0;
    public int Security => IsInstalled ? 0 : Found?.Value?.Security ?? 0;
    public bool IsInstalling => Installed is { IsOver: false };
    public bool NeedsRestart => !IsInstalling && (IsInstalled ? Installed : Found)?.Value?.RestartNeeded == true;
    public JobResult? Newest => Installed ?? Found;

    /// <summary>What is known, in one line.</summary>
    public string Words
    {
        get
        {
            if (Newest is not { } newest) return Server.Health == Health.Offline ? "No answer" : "Not asked yet";
            if (Installed is not null || Count == 0 || Found?.Value?.Names is not { Count: > 0 } names) return newest.Words;
            var rest = Count - Math.Min(3, names.Count);
            var security = Security == 0 ? "" : Security == Count ? "All for security: " : $"{Security} for security: ";
            return security + string.Join(", ", names.Take(3)) + (rest > 0 ? $" and {rest} more" : "");
        }
    }
}

/// <summary>The names of the trade for services, ports and folders.</summary>
public static class Known
{
    private static readonly Dictionary<string, string> Services = new(StringComparer.OrdinalIgnoreCase)
    {
        ["postgresql"] = "PostgreSQL", ["mysql"] = "MySQL", ["mariadb"] = "MariaDB", ["mongod"] = "MongoDB", ["redis"] = "Redis", ["redis-server"] = "Redis", ["nginx"] = "nginx",
        ["apache2"] = "Apache", ["httpd"] = "Apache", ["docker"] = "Docker", ["containerd"] = "containerd", ["ssh"] = "SSH", ["sshd"] = "SSH", ["cron"] = "cron",
        ["crond"] = "cron", ["fleet-agent"] = "Fleet agent", ["cenvero-fleet-agent"] = "Fleet agent", ["php-fpm"] = "PHP", ["caddy"] = "Caddy", ["haproxy"] = "HAProxy",
        ["postfix"] = "Postfix", ["chronyd"] = "chrony", ["chrony"] = "chrony", ["systemd-timesyncd"] = "timesyncd",
        ["w3svc"] = "IIS", ["mssqlserver"] = "SQL Server", ["termservice"] = "Remote desktop",
    };

    private static readonly Dictionary<int, string> Ports = new()
    {
        [20] = "FTP", [21] = "FTP", [22] = "SSH", [25] = "SMTP", [53] = "DNS", [80] = "HTTP", [110] = "POP3", [123] = "NTP", [143] = "IMAP",
        [443] = "HTTPS", [465] = "SMTP", [587] = "SMTP", [993] = "IMAP", [995] = "POP3", [1433] = "SQL Server", [2222] = "Fleet agent", [3000] = "HTTP", [3306] = "MySQL",
        [3389] = "Remote desktop", [5432] = "PostgreSQL", [5672] = "RabbitMQ", [6379] = "Redis", [8000] = "HTTP", [8080] = "HTTP", [8443] = "HTTPS", [9090] = "Prometheus",
        [9100] = "Node exporter", [9200] = "Elasticsearch", [27017] = "MongoDB",
    };

    /// <summary>The name without what only systemd needs.</summary>
    private static string Short(string unit) => unit.EndsWith(".service", StringComparison.Ordinal) ? unit[..^8] : unit;
    /// <summary>The name of a service as one types it.</summary>
    public static string Unit(string unit) => Short(unit);
    public static string Service(string unit) => Services.GetValueOrDefault(Short(unit), Short(unit));
    public static string Port(int port) => Ports.GetValueOrDefault(port, $"Port {port}");

    private static readonly (string Path, string Words)[] Folders =
    [
        ("/var/log", "Logs"), ("/var/lib/postgresql", "Databases"), ("/var/lib/mysql", "Databases"), ("/var/lib/mongodb", "Databases"), ("/var/lib/docker", "Containers"), ("/var/lib/containerd", "Containers"),
        ("/var/cache", "Downloaded packages"), ("/var/backups", "Backups"), ("/var/www", "Websites"), ("/var/lib", "Data of programs"), ("/var/tmp", "Temporary files"), ("/tmp", "Temporary files"),
        ("/home", "Home folders"), ("/root", "Home folders"), ("/Users", "Home folders"), ("/usr", "Programs"), ("/opt", "Programs"), ("/Applications", "Programs"), ("/Library", "Data of programs"), ("/srv", "What it serves"), ("/boot", "The system"), ("/swap", "Swap file"),
        (@"C:\Windows", "Windows"), (@"C:\Program Files", "Programs"), (@"C:\ProgramData", "Data of programs"), (@"C:\Users", "Home folders"), (@"C:\inetpub", "Websites"), (@"C:\pagefile.sys", "Swap file"),
    ];

    /// <summary>What is in a folder, as people call it; for others their own name.</summary>
    public static string Folder(string path)
    {
        foreach (var (known, words) in Folders)
            if (path.StartsWith(known, StringComparison.OrdinalIgnoreCase) && (path.Length == known.Length || path[known.Length] is '/' or '\\' or '.' or ' ')) return words;
        var name = path.TrimEnd('/', '\\');
        return name.Length == 0 ? path : name[(name.LastIndexOfAny(['/', '\\']) + 1)..];
    }

    /// <summary>The largest of what was measured in words, each word once, and the rest of what is used as one.</summary>
    public static List<(string Words, long Bytes)> Largest(IEnumerable<JobItem> items, long used, int most = 2)
    {
        List<(string, long)> parts = [.. items.GroupBy(i => Folder(i.Path)).Select(g => (g.Key, g.Sum(i => i.Bytes))).OrderByDescending(p => p.Item2).Take(most)];
        var rest = used - parts.Sum(p => p.Item2);
        if (rest > 0) parts.Add(("The rest", rest));
        return parts;
    }

    private static readonly HashSet<string> OfTheSystem = ["ssh", "sshd", "cron", "crond", "chrony", "chronyd", "systemd-timesyncd", "cenvero-fleet-agent", "fleet-agent", "termservice"];

    /// <summary>What a server is there for comes before what every server has.</summary>
    public static bool IsOfTheSystem(Api.Service service) => OfTheSystem.Contains(Short(service.Name));

    /// <summary>Whether a service is worth showing without being asked.</summary>
    public static bool Matters(Api.Service service) => service.Tracked || service.Failed || (service.IsRunning && Services.ContainsKey(Short(service.Name)));
}
