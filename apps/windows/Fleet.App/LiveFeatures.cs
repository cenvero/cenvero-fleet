// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Diagnostics;
using Fleet.App.Views;

namespace Fleet.App;

/// <summary>Every feature once for real: tunnels and jobs, who may do what, and what looks after the fleet.</summary>
internal static partial class LiveTest
{
    private static readonly HttpClient Web = new(new SocketsHttpHandler { PooledConnectionLifetime = TimeSpan.Zero }) { Timeout = TimeSpan.FromSeconds(5) };

    /// <summary>What a page of this PC says; empty when nothing answers.</summary>
    private static async Task<string> Page(int port)
    {
        try { return await Web.GetStringAsync(new Uri($"http://127.0.0.1:{port}/")); }
        catch (Exception problem) when (problem is HttpRequestException or TaskCanceledException) { return ""; }
    }

    private static async Task<string> Refused(Func<Task> work)
    {
        try { await work(); return ""; }
        catch (FleetError refused) { return refused.Code; }
    }

    private static async Task Look(MainWindow window, string picture)
    {
        await Task.Delay(900);
        await Picture(window, picture);
    }

    private static async Task UseFeatures(MainWindow window, FleetClient client)
    {
        // Only a Linux server can do all of it.
        if (window.Model.Servers.FirstOrDefault(s => s.Os == "linux")?.Name is not { } name) { Console.WriteLine("note no Linux server, so the features are not tried"); return; }
        await UseTunnelsAndJobs(window, client, name);
        await UseSchedules(window, client, name);
        await UseGuards(window, client, name);
        await UseSafety(window, client, name);
        await UseUpkeep(window, client, name);
        await UseLimits(window, client);
        await UseOneThatCallsHome(window, client);
        window.Go("home");
        await Look(window, "20-overview");
        Check("the focus is not left at the lower edge", !window.IsAdrift);
    }

    private static async Task UseLimits(MainWindow window, FleetClient client)
    {
        var model = window.Model;
        var before = await client.ReadLimits();
        Check("readings are judged by what Fleet warns about", model.Limits == before, $"{model.Limits}");
        window.Go("servers");
        var others = before with { Memory = new(1, 99), Disk = new(1, 2) };
        await client.SaveLimits(others, before);
        await Until("other limits count at once", () => model.Limits == others, () => $"{model.Limits}");
        await Look(window, "21-limits");
        await client.SaveLimits(before, others);
        await Until("and the old ones again", () => model.Limits == before, () => $"{model.Limits}");
    }

    private static async Task UseOneThatCallsHome(MainWindow window, FleetClient client)
    {
        const string name = "home-01";
        var model = window.Model;
        var (code, said) = await Fleet("", ["server", "add", name, "192.0.2.7", "--mode", "reverse"]);
        Check("a server that connects by itself can be added", code == 0, code == 0 ? "" : said);
        await Until("it is known as one", () => model.Server(name) is { CallsHome: true }, () => $"{model.Server(name)}");
        Check("it is offered no shell and no tunnel", !model.HasTerminal(name) && !model.HasTunnels(name));
        Check("Fleet would refuse a tunnel", await Refused(() => client.OpenTunnel(new("x", name, "localhost", 80, 0, Keep: false))) is { Length: > 0 });
        window.Go("tunnel:" + name);
        await Until("the form says why", () => Texts(window.Content).Any(t => t.StartsWith(name + " connects to Fleet by itself", StringComparison.Ordinal)), () => string.Join(", ", Texts(window.Content).TakeLast(30)));
        Check("and opens none", Find<Button>(window, "Open tunnel") is { IsEnabled: false });
        await Look(window, "22-calls-home");
        (code, said) = await Fleet("", ["server", "remove", name, "--force"]);
        await Until("it can be removed", () => model.Server(name) is null, () => $"{code} {(code == 0 ? "" : said)}");
    }

    private static async Task UseTunnelsAndJobs(MainWindow window, FleetClient client, string name)
    {
        var (model, features) = (window.Model, window.Model.Features);
        foreach (var one in new[] { "glance", "now", "tunnels", "jobs", "guards", "schedules", "ports" }) Check($"the daemon offers {one}", model.Has(one));
        const int port = 18423;
        string Jobs() => string.Join(" | ", features.Jobs.Select(j => $"{j}"));
        string Tunnels() => string.Join(" | ", features.Tunnels.Select(t => $"{t}"));

        window.Go("jobs");
        // A page that is there for one reader after the other.
        await client.StartBackgroundJob(new(name, "Small website", $"echo begun; while true; do printf 'HTTP/1.0 200 OK\\r\\n\\r\\nthrough the tunnel' | nc -l -p {port} -s 127.0.0.1; done"));
        await Until("a background job runs", () => features.Jobs is [{ Status: "running", Name: "Small website" }, ..], Jobs);
        await Until("and is among what goes on", () => features.Now.Any(n => n.Kind == "job"), () => string.Join(" | ", features.Now));
        Check("a job can be picked", Snapshots.Choose(window));
        await Until("the page shows what it prints", () => Texts(window.Content).Any(t => t.Contains("begun", StringComparison.Ordinal)), () => "no output");
        await Look(window, "13-jobs");

        // Like a person: the form beside the list, as this server cannot say what listens on it.
        window.Go("tunnel:" + name);
        await Until("a port can be typed", () => Find<TextBox>(window, "Port on the server") is not null, () => "no field");
        Type(window, "Port on the server", $"{port}");
        await Press(window, "Open tunnel");
        await Until("a tunnel is open", () => features.Tunnels is [{ IsOpen: true }, ..], Tunnels);
        if (features.Tunnels is not [var tunnel, ..]) return;
        var page = "";
        for (var i = 0; i < 20 && page.Length == 0; i++) { page = await Page(tunnel.LocalPort); if (page.Length == 0) await Task.Delay(500); }
        Check("a page can be read through it", page == "through the tunnel", $"{page}, {tunnel}");
        await Until("the overview counts it", () => features.Glance.Tunnels?.Open == 1, () => $"{features.Glance}");
        window.Go("tunnels");
        Snapshots.Choose(window);
        await Look(window, "11-tunnels");
        // The small Linux system here cannot say what listens on it, but the others can.
        var other = model.Servers.First(s => s.Name != name).Name;
        window.Go("tunnel:" + other);
        await Until("the form knows what listens on a server", () => Texts(window.Content).Any(t => t.StartsWith("2232", StringComparison.Ordinal)), () => string.Join(", ", Texts(window.Content).TakeLast(30)), 40);
        await Look(window, "11b-new-tunnel");

        var ports = await client.Ports(other, again: true);
        for (var i = 0; i < 30 && ports.Ports is null or []; i++) { await Task.Delay(500); ports = await client.Ports(other); }
        Check("the ports of a server are known", ports.Ports?.Exists(p => p.Yours && p.Listening) == true, $"{ports.Error} {string.Join(" | ", ports.Ports ?? [])}");
        window.Open(other, Part.Network);
        await Look(window, "12-network");

        if (features.Jobs.FirstOrDefault() is { } job)
        {
            await client.StopBackgroundJob(job.Id);
            await Until("a job can be stopped", () => features.Jobs is [{ Status: "stopped" }, ..], Jobs);
            await client.ForgetBackgroundJob(job.Id);
            await Until("and forgotten", () => features.Jobs.Count == 0, Jobs);
        }
        window.Go("tunnels");
        await Press(window, $"Stop {tunnel.Name}");
        await Until("a tunnel can be closed", () => features.Tunnels is [{ State: "closed" }], Tunnels);
        Check("nothing listens there any more", await Page(tunnel.LocalPort) == "");
        await Press(window, $"Remove {tunnel.Name}");
        await Until("and taken off the list", () => features.Tunnels.Count == 0, Tunnels);
    }

    private static async Task UseSchedules(MainWindow window, FleetClient client, string name)
    {
        var features = window.Model.Features;
        string All() => $"{string.Join(" | ", features.Schedules.Schedules ?? [])} {string.Join(" | ", features.Schedules.Servers ?? [])}";
        Check("a schedule is said in words", (await client.PreviewSchedule("0 2 * * *")).Words == "Every day at 02:00");
        Check("a wrong one is refused", await Refused(() => client.PreviewSchedule("61 * * * *")) == "bad-request");
        // The system has some of its own already.
        Feature.Schedule? Mine() => features.Schedules.Schedules?.Find(s => s.Name == "live-clean");
        var order = new Feature.ScheduleOrder([name], "live-clean", "0 2 * * *", "echo cleaned");
        await client.SaveSchedule(order);
        await client.Schedules(again: true);
        await Until("a schedule is saved", () => Mine() is { Managed: true }, All);
        Check("a new one never replaces another", await Refused(() => client.SaveSchedule(order)) == "exists");
        await client.SaveSchedule(order with { Schedule = "30 3 * * *", Previous = new(name, "live-clean", "0 2 * * *", "echo cleaned") });
        await Until("it can be changed", () => Mine() is { Times: "30 3 * * *" }, All);
        await client.RunSchedule(name, "live-clean", yes: false);
        await Until("it can be run right now", () => Mine() is { } item && features.Runs(item) is [{ IsOver: true, Failed: false }], () => string.Join(" | ", features.Jobs));
        window.Go("schedules");
        Snapshots.Choose(window);
        await Look(window, "13b-schedules");
        await client.RemoveSchedule(name, "live-clean");
        await Until("and removed", () => Mine() is null, All);
        foreach (var job in features.Jobs) await client.ForgetBackgroundJob(job.Id);
    }

    /// <summary>A change that goes back unless it is kept, with the bar on top.</summary>
    private static async Task UseGuards(MainWindow window, FleetClient client, string name)
    {
        var features = window.Model.Features;
        string All() => string.Join(" | ", features.Guards);
        window.Go("home");
        await client.StartGuard(new(name, "A file for the test", "touch /tmp/fleet-guarded", "rm /tmp/fleet-guarded", 2));
        await Until("a change waits to be kept", () => features.Waiting.Count == 1, All);
        await Until("the bar on top asks about it", () => Texts(window.Content).Any(t => t.Contains("Goes back by itself in 1:", StringComparison.Ordinal)), () => string.Join(", ", Texts(window.Content).Take(12)));
        await Look(window, "10-guard");
        await Press(window, "Keep it");
        await Until("it can be kept", () => features.Guards is [{ State: "kept" }, ..], All);
        await client.StartGuard(new(name, "Another one", "rm /tmp/fleet-guarded", "touch /tmp/fleet-guarded", 2));
        await Until("another change waits", () => features.Waiting.Count == 1, All);
        await Press(window, "Take back now");
        await Until("it can be taken back", () => features.Guards is [{ State: "undone" }, ..], All);
        await Task.Delay(300);
        Check("the bar is gone", !Texts(window.Content).Any(t => t.Contains("Goes back by itself in", StringComparison.Ordinal)));
    }

    /// <summary>Who may do what: an access can do what its ticks say, and nothing else.</summary>
    private static async Task UseSafety(MainWindow window, FleetClient client, string name)
    {
        var (model, features) = (window.Model, window.Model.Features);
        foreach (var one in new[] { "secrets", "tokens", "rules", "keys", "log", "tags" }) Check($"the daemon offers {one}", model.Has(one));
        var other = model.Servers.First(s => s.Name != name).Name;

        window.Go("secrets");
        await Press(window, "New secret");
        await Until("a secret can be typed", () => Find<PasswordBox>(window, "New value") is not null, () => "no field");
        Type(window, "Name", "live-password");
        Find<PasswordBox>(window, "New value")!.Password = "correct horse";
        await Press(window, "Save secret");
        await Until("a secret is stored", () => features.Secrets is [{ Name: "live-password" }], () => string.Join(" | ", features.Secrets));
        Check("a new secret never replaces one", await Refused(() => client.SetSecret("live-password", "another", isNew: true)) == "exists");
        await client.RotateSecret("live-password", 24);

        Task<string> Access(string title, string[] ids, string[] servers)
        {
            var rights = Right.All.Where(r => ids.Contains(r.Id)).ToList();
            return client.CreateToken(new(title, "script", servers, [], [.. rights.SelectMany(r => r.Commands)], [], ReadOnlyDefault: true, DestructiveAllowed: rights.Exists(r => r.Changes), Expires: DateTimeOffset.UtcNow.AddHours(1)));
        }
        // One is made like a person would, and its token is shown once.
        window.Go("access");
        await Press(window, "New access");
        await Until("the dialog for a new access opens", () => window.open is NewAccessDialog && Find<TextBox>(window, "Name") is not null, () => $"{window.open}");
        Type(window, "Name", "By hand");
        if (Find<SelectorBarItem>(window, "All servers") is { } everywhere) everywhere.IsSelected = true;
        await Task.Delay(300);
        await Press(window, "Create access");
        await Until("the token is shown", () => Find<Button>(window, "Copy the token") is not null, () => string.Join(", ", Texts(window.open ?? window.Content).Take(30)));
        await Look(window, "14b-token");
        window.open?.Hide();
        await Until("it may look and nothing else", () => features.Tokens is [{ Name: "By hand", Rights.Short: "Read only" } only] && only.Where([]).Length == 0, () => string.Join(" | ", features.Tokens));
        foreach (var made in features.Tokens) await client.RevokeToken(made.Prefix);
        await Until("it can be revoked", () => features.Tokens.Count == 0, () => string.Join(" | ", features.Tokens));

        string looker = await Access("Only looks", ["see", "logs"], []), worker = await Access("Runs commands", ["commands"], [name]);
        await Until("two accesses are on the list", () => features.Tokens.Count == 2, () => string.Join(" | ", features.Tokens.Select(t => t.Name)));
        Check("the list says what they may", features.Tokens.First(t => t.Name == "Runs commands").Rights.May[0] == "Run commands");
        async Task Tries(string what, bool works, string token, params string[] arguments)
        {
            var (code, text) = await Fleet(token, arguments);
            Check(what, works ? code == 0 : code != 0 && text.Contains("denied", StringComparison.Ordinal), $"{code} {text}");
        }
        await Tries("who may look can look", true, looker, "status");
        await Tries("who may look runs nothing", false, looker, "exec", name, "echo no");
        await Tries("who may run commands does", true, worker, "exec", name, "echo yes");
        await Tries("but on no other server", false, worker, "exec", other, "echo no");
        await Tries("and nothing else", false, worker, "logs", name);
        await Until("its use is counted", () => features.Tokens.FirstOrDefault(t => t.Name == "Runs commands")?.Use?.Count > 0, () => string.Join(" | ", features.Tokens.Select(t => t.Use)));
        window.Go("access");
        Snapshots.Choose(window);
        await Look(window, "14-access");
        if (features.Tokens.FirstOrDefault(t => t.Name == "Runs commands") is { } gone) await client.RevokeToken(gone.Prefix);
        await Tries("a revoked access is worth nothing", false, worker, "exec", name, "echo no");

        var before = features.Rules;
        await client.SaveRules(before with { Ask = [.. before.Ask, "live-test-asks"], Never = [.. before.Never, "live-test-never"] }, before);
        await Until("rules are saved", () => features.Rules.Never.Contains("live-test-never"), () => $"{string.Join(',', features.Rules.Never)}");
        List<string?> verdicts = [];
        foreach (var command in new[] { "echo live-test-asks", "x live-test-never", "uptime" }) verdicts.Add((await client.TryCommand(command)).Result);
        Check("a command is held against them", verdicts is ["ask", "never", "allow"], string.Join(' ', verdicts));
        Check("nobody's change is overwritten", await Refused(() => client.SaveRules(before, before)) == "conflict");
        // The question shows what a yes would agree to, and only then it runs.
        var carried = window.Carry(async (c, yes) => await c.StartBackgroundJob(new(name, "Asked first", "echo live-test-asks", yes)), "echo live-test-asks");
        await Until("a command of the rules asks first", () => window.open is not null, () => $"{window.open} {carried.Status} {carried.Exception?.Message}");
        await Look(window, "15b-question");
        window.open?.Hide();
        try { await carried; Check("without a yes nothing runs", false); } catch (OperationCanceledException) { Check("without a yes nothing runs", features.Jobs.Count == 0, string.Join(" | ", features.Jobs)); }
        Check("a rule keeps shells closed", await Refused(() => client.OpenTerminal(name, 80, 24)) == "blocked");
        window.Go("terminal");
        await Until("the terminal page says so", () => Texts(window.Content).Contains("No shells while there are rules for commands"), () => string.Join(", ", Texts(window.Content).Take(40)));
        await Look(window, "15c-no-shells");
        window.OpenTerminal(name);
        await Until("a session says it, too", () => window.Terminals?.Panel(name)?.EndedBecause == TerminalPanel.Ruled, () => $"{window.Terminals?.Panel(name)?.EndedBecause}");
        window.Terminals?.Close(name);
        window.Go("terminal");
        await Press(window, "See the rules");
        await Until("and leads to the rules", () => window.Page is RulesView, () => $"{window.Page}");
        window.Go("rules");
        await Look(window, "15-rules");
        await Press(window, "Remove live-test-asks");
        await Until("a rule can be taken away", () => !features.Rules.Ask.Contains("live-test-asks"), () => string.Join(',', features.Rules.Ask));
        await Press(window, "Add to “Ask first”");
        await Until("a rule can be typed", () => Find<TextBox>(window, "Ask first") is not null, () => "no field");
        Type(window, "Ask first", "live-test-typed");
        await Press(window, "Add it");
        await Until("and is saved", () => features.Rules.Ask.Contains("live-test-typed"), () => string.Join(',', features.Rules.Ask));
        await client.SaveRules(before, features.Rules);

        Check("the key is known", features.Keys?.SignIn is { Fingerprint.Length: > 0 }, $"{features.Keys}");
        var plan = await client.KeyPlan();
        Check("the daemon says what a new key would mean", plan is { Interrupted: false } && (plan.Moving || plan.Blockers is null or []), $"{plan} {string.Join(' ', plan.Blockers ?? [])}");
        Console.WriteLine($"note a new key now: {(plan.Blockers is [var why, ..] ? why : "possible")}");
        window.Go("keys");
        await Look(window, "16-keys");

        var page = await client.Log("live-password");
        Check("the log knows of the secret, not of its value", page.Entries?.Exists(e => e.Target?.Contains("live-password", StringComparison.Ordinal) == true) == true && !string.Join(' ', page.Entries).Contains("correct horse", StringComparison.Ordinal), $"{page.Entries?.Count}");
        var proof = await client.ProveLog();
        Check("nobody has changed the log", !proof.Supported || proof.Intact, $"{proof} {string.Join(' ', proof.Problems ?? [])}");
        window.Go("log");
        await Until("the log is read", () => Snapshots.Choose(window), () => string.Join(" | ", Texts(window.Content).TakeLast(20)));
        await Look(window, "17-log");
        await client.RemoveSecret("live-password");
        await Until("a secret can be removed", () => features.Secrets.Count == 0, () => string.Join(" | ", features.Secrets));
        foreach (var token in features.Tokens) await client.RevokeToken(token.Prefix);
    }

    /// <summary>Checks, watched files, two folders held against each other and kept the same.</summary>
    private static async Task UseUpkeep(MainWindow window, FleetClient client, string name)
    {
        var (model, features) = (window.Model, window.Model.Features);
        foreach (var one in new[] { "health", "inventory", "drift", "copies", "syncs" }) Check($"the daemon offers {one}", model.Has(one));

        var row = await client.Doctor(name, again: true);
        Check("a server is looked at thoroughly", row?.Checks is { Count: >= 3 } && row.Checks.TrueForAll(c => c.Title.Length > 0), $"{row} {string.Join(" | ", row?.Checks ?? [])}");
        window.Open(name, Part.Health);
        await Look(window, "18-health");

        await client.RefreshMachines();
        await Until("the inventory knows the machines", () => features.Machines.Count == 3 && features.Machines.Any(m => m is { CpuCount: > 0, MemoryBytes: > 1 << 30 }), () => string.Join(" | ", features.Machines), 60);
        var table = System.Text.Encoding.UTF8.GetString(await client.MachinesFile("csv"));
        Check("it can be taken along as a table", table.Split('\n', StringSplitOptions.RemoveEmptyEntries).Length == 4 && table.Contains(name, StringComparison.Ordinal), table);
        window.Go("servers");
        (window.Page as ServersPage)?.AsMachines(true);
        await Look(window, "18b-machines");
        (window.Page as ServersPage)?.AsMachines(false);

        // The Linux system sees the disks of this PC, so both sides can be looked at from here.
        var place = Directory.CreateDirectory(Path.Combine(Path.GetTempPath(), $"fleet-care-{Guid.NewGuid().ToString("N")[..6]}")).FullName;
        var there = $"/mnt/{char.ToLowerInvariant(place[0])}{place[2..].Replace('\\', '/')}";
        foreach (var folder in new[] { "pc", "server" }) Directory.CreateDirectory(Path.Combine(place, folder));
        void Write(string path, string text) => File.WriteAllText(Path.Combine(place, path), text);
        string ReadThere(string path) { try { return File.ReadAllText(Path.Combine(place, "server", path)); } catch (IOException) { return ""; } }

        string Watched() => string.Join(" | ", features.Watched.Servers?.SelectMany(s => s.Files ?? []) ?? []);
        Write("watched.conf", "one\ntwo\nthree\n");
        await client.WatchFiles(name, [there + "/watched.conf"]);
        await Until("a file is watched", () => features.WatchedOn(name)?.Files is [{ IsAsItWas: true }], Watched);
        Write("watched.conf", "one\n2\nthree\n");
        await client.CheckFiles(name);
        await Until("its change is noticed", () => features.WatchedOn(name)?.Files is [{ State: "changed" }], Watched);
        var lines = DiffLine.Read((await client.FileDifference(name, there + "/watched.conf")).Diff ?? "");
        Check("one sees what has changed", lines.Contains(new('-', "two")) && lines.Contains(new('+', "2")), string.Join(" | ", lines));
        window.Open(name, Part.Changes);
        await Look(window, "19-changed");
        await client.AcceptFile(name, there + "/watched.conf");
        await Until("a change can be accepted", () => features.WatchedOn(name)?.Files is [{ IsAsItWas: true }], Watched);
        Write("watched.conf", "one\n3\nthree\n");
        await client.CheckFiles(name);
        await Until("another change is noticed", () => features.WatchedOn(name)?.Files is [{ State: "changed" }], Watched);
        Check("the old file can be put back", (await client.RestoreFile(name, there + "/watched.conf", yes: true)).Changed && File.ReadAllText(Path.Combine(place, "watched.conf")) == "one\n2\nthree\n", File.ReadAllText(Path.Combine(place, "watched.conf")));
        await Until("and that waits to be kept, too", () => features.Waiting.Count == 1, () => string.Join(" | ", features.Guards));
        if (features.Waiting is [var change, ..]) await client.KeepGuard(change.Id);
        await client.WatchFiles(name, []);

        // The disks of this PC have no permissions of that kind, so this file is in the Linux system itself.
        const string config = "/etc/fleet-live.conf";
        async Task<string> There(string command) { var (code, said) = await Fleet("", ["exec", name, command]); return $"{code} {said}"; }
        await There($"echo one > {config}; chmod 644 {config}");
        await client.WatchFiles(name, [config]);
        await Until("a file of the system is watched", () => features.WatchedOn(name)?.Files is [{ IsAsItWas: true, ContentOnly: false }], Watched);
        var changed = await There($"chmod 0666 {config}");
        await client.CheckFiles(name);
        await Until("it is noticed that everybody may write to it", () => features.WatchedOn(name)?.Files is [{ CanBeDecided: true, Changes: [var said, ..] }] && said.Contains("everybody may write", StringComparison.Ordinal), () => $"{Watched()} {changed}");
        await Until("the page says it in words", () => Texts(window.Content).Any(t => t.StartsWith("Everybody may write", StringComparison.Ordinal)), () => string.Join(" | ", Texts(window.Content).TakeLast(30)));
        await Look(window, "19c-permissions");
        await client.AcceptFile(name, config);
        await client.WatchFiles(name, []);
        await There($"rm {config}");

        Write("pc/same.txt", "the same"); Write("server/same.txt", "the same");
        Write("pc/index.html", "new"); Write("server/index.html", "older"); Write("pc/more.txt", "only here");
        var result = await client.CompareFolders(new("", Path.Combine(place, "pc")), new(name, there + "/server"));
        Check("two folders are held against each other", result is { Different: [{ Path: "index.html" }], OnlyA: [{ Path: "more.txt" }], OnlyB: null or [], Same: [{ Path: "same.txt" }] }, $"{result.Counts}");

        string Syncs() => string.Join(" | ", features.Syncs);
        var sync = new Feature.NewSync(name, Path.Combine(place, "pc"), there + "/server", "local", "Live", NoDelete: true, Keep: false);
        var plan = await client.PlanSync(sync);
        Check("one sees before what is copied", plan is { Copy: 2, Delete: 0 }, $"{plan}");
        await client.StartSync(sync);
        await Until("both folders are the same", () => ReadThere("index.html") == "new" && ReadThere("more.txt") == "only here", Syncs, 60);
        Write("pc/index.html", "newer");
        await Until("a change is copied by itself", () => ReadThere("index.html") == "newer", Syncs, 60);
        await Until("and it says so", () => features.Syncs is [{ State: "watching", Files: 3 }], Syncs, 60);
        window.Go("files");
        (window.Page as FilesPage)?.Same(true);
        await Until("the page shows it", () => Texts(window.Content).Contains("Live"), () => string.Join(", ", Texts(window.Content).Take(40)));
        Snapshots.Choose(window);
        await Look(window, "19b-same");
        if (features.Syncs is [{ Id: var id }])
        {
            await client.ChangeSync(id, "pause");
            await Until("it can be paused", () => features.Syncs is [{ State: "paused" }], Syncs);
            await client.ChangeSync(id, "stop");
            await Until("and stopped", () => features.Syncs.Count == 0, Syncs);
        }
        Check("the files stay", ReadThere("more.txt") == "only here");
        (window.Page as FilesPage)?.Same(false);
        try { Directory.Delete(place, recursive: true); } catch (IOException) { /* it is a temporary folder */ }
    }

    /// <summary>Two servers make a group, which gets another name and goes again. Their other tags stay.</summary>
    private static async Task UseGroups(MainWindow window)
    {
        var model = window.Model;
        Check("the daemon offers tags", model.Has("tags"));
        List<string> names = [.. model.Servers.Select(s => s.Name).Order(StringComparer.Ordinal).Take(2)];
        var before = model.Servers.ToDictionary(s => s.Name);
        string All() => $"{string.Join(" | ", model.Servers.Select(s => $"{s.Name} {s.Group} {string.Join(',', s.Tags.Select(t => $"{t.Key}={t.Value}"))}"))}, {window.Page} {model.Notice?.Text}";
        List<string>? In(string group) => model.Grouped.FirstOrDefault(g => g.Name == group)?.Servers.Select(s => s.Name).Order(StringComparer.Ordinal).ToList();

        window.NewGroup(names);
        await Until("a new group can be named", () => Find<TextBox>(window, "Name") is not null, () => "no field");
        Type(window, "Name", "Live group");
        await Look(window, "28-new-group");
        await Press(window, "Create group");
        await Until("two servers make a group, and its page opens", () => In("Live group")?.SequenceEqual(names) == true && window.ChosenEntry == "group:Live group", All);
        Check("their other tags stay", before.Values.All(was => was.Tags.All(t => model.Server(was.Name)?.Tags.GetValueOrDefault(t.Key) == t.Value)), All());
        await Look(window, "28b-group");
        window.EditGroup("Live group");
        await Until("it can be changed", () => window.open is GroupDialog { IsLoaded: true }, All);
        Type(window, "Name", "Other group");
        await Press(window, "Save");
        await Until("it has another name", () => In("Other group")?.SequenceEqual(names) == true && In("Live group") is null && window.ChosenEntry == "group:Other group", All);
        model.Move([names[1]], null);
        await Until("a server can leave its groups", () => In("Other group")?.SequenceEqual([names[0]]) == true && model.Server(names[1])?.Group == GroupTag.Without, All);
        await model.Retag(new Dictionary<string, TagSet> { [names[1]] = before[names[1]].Tags });
        window.EditGroup("Other group");
        await Until("it can be deleted", () => window.open is GroupDialog { IsLoaded: true }, All);
        await Press(window, "Delete the group");
        await Until("which asks first", () => window.open is { IsLoaded: true } and not GroupDialog, All);
        await Press(window, "Delete the group");
        await Until("without it all is as it was", () => model.Servers.All(s => s.Group == before[s.Name].Group && s.Tags.Equals(before[s.Name].Tags)) && window.ChosenEntry == "servers", All);

        window.EditTags(names[0]);
        await Press(window, "Add a tag");
        await Until("a tag can be typed", () => window.open is TagDialog { IsLoaded: true }, All);
        window.open?.Hide();
        await Until("the dialog is gone", () => window.open is null, All);

        foreach (var place in Places.All.Where(p => p.IsOffered(model)))
        {
            window.Go(place.Id);
            await Task.Delay(60);
            Check($"the side bar leads to {place.Title}", window.ChosenEntry == place.Id && window.Entries.Contains(place.Id), $"{window.ChosenEntry}, {window.Page}");
        }
        Check("this fleet has all of it", Places.All.All(p => p.IsOffered(model)), string.Join(' ', Places.All.Where(p => !p.IsOffered(model)).Select(p => p.Id)));
        window.Go("health");
        await Until("the health of all servers is on one page", () => (model.Features.Health.Servers?.Count ?? 0) >= before.Count && model.Servers.All(s => Texts(window.Page!).Contains(s.Name)), () => string.Join(", ", Texts(window.Page!)), 60);
        await Look(window, "29-health");
        window.Go("home");
        await Look(window, "29b-everything");
    }

    /// <summary>A text file is changed as a person does it, and what somebody else has written is not lost.</summary>
    private static async Task UseEditing(MainWindow window, FleetClient client, string name)
    {
        var place = Directory.CreateTempSubdirectory("fleet text ü ").FullName;
        var file = Path.Combine(place, "settings.txt");
        string All() => $"{string.Join(" | ", Texts(window.open ?? window.Content).Take(20))} {window.Model.Notice?.Text}";
        await File.WriteAllTextAsync(file, "grüße\r\ntwo\r\n");
        TextBox? Field() => Find<TextBox>(window, "Text of the file");
        var reading = window.Read(name, new FileEntry("settings.txt", file, false, false, 12, ""));
        await Press(window, "Change");
        await Until("a text file can be changed", () => Field() is { IsReadOnly: false }, All);
        Type(window, "Text of the file", "grüße\rtwo\rthree\r");
        await Look(window, "28c-editing");
        await Press(window, "Save");
        await Until("and is saved with its own ends of lines", () => File.ReadAllText(file) == "grüße\r\ntwo\r\nthree\r\n", () => File.ReadAllText(file) + All());
        await Until("then it is only read again", () => Field() is { IsReadOnly: true }, All);
        await Press(window, "Change");
        await Until("it can be changed once more", () => Field() is { IsReadOnly: false }, All);
        await File.WriteAllTextAsync(file, "somebody else\r\n");
        Type(window, "Text of the file", "mine\r");
        await Press(window, "Save");
        await Until("what somebody else has written is not lost", () => Texts(window.open!).Any(t => t.StartsWith("Somebody else has changed this file", StringComparison.Ordinal)), All);
        Check("the file is as they left it", await File.ReadAllTextAsync(file) == "somebody else\r\n" && Field()?.Text == "mine\r", await File.ReadAllTextAsync(file));
        await Press(window, "Cancel");
        await Press(window, "Leave without saving");
        await Until("without saving it is as it is on the server", () => Field() is { IsReadOnly: true, Text: "somebody else\r" or "somebody else\r\n" }, () => $"{Field()?.Text} {All()}");
        await Press(window, "Done");
        Check("the window knows that it was changed", await reading.WaitAsync(TimeSpan.FromSeconds(10)));

        await client.Compress(name, place, ["settings.txt"], $"settings.{FilesPanel.Packs}", FilesPanel.Packs);
        File.Delete(file);
        await client.Unpack(name, Path.Combine(place, $"settings.{FilesPanel.Packs}"));
        Check("an archive is unpacked where it is", File.Exists(file) && await File.ReadAllTextAsync(file) == "somebody else\r\n");
        await window.Model.Transfer(await client.Copy(name, file, "", Path.Combine(place, "moved.txt"), isFolder: false, moves: true));
        Check("a file moves", File.Exists(Path.Combine(place, "moved.txt")) && !File.Exists(file));
        Directory.Delete(place, recursive: true);
    }

    /// <summary>What has this name, in the window or in what is open above it.</summary>
    private static T? Find<T>(MainWindow window, string name) where T : FrameworkElement =>
        Seek<T>(window, it => AutomationProperties.GetName(it) == name || it is ContentControl { Content: string text } && text == name || it is SelectorBarItem bar && bar.Text == name);

    private static T? Seek<T>(MainWindow window, Func<T, bool> fits) where T : FrameworkElement
    {
        foreach (var popup in Microsoft.UI.Xaml.Media.VisualTreeHelper.GetOpenPopupsForXamlRoot(window.Content.XamlRoot)) if (popup.Child is { } child && Seek(child, fits) is { } found) return found;
        return Seek(window.Content, fits);
    }

    private static T? Seek<T>(DependencyObject item, Func<T, bool> fits) where T : FrameworkElement
    {
        if (item is UIElement { Visibility: Visibility.Collapsed }) return null;
        if (item is T it && fits(it)) return it;
        for (var i = 0; i < Microsoft.UI.Xaml.Media.VisualTreeHelper.GetChildrenCount(item); i++) if (Seek(Microsoft.UI.Xaml.Media.VisualTreeHelper.GetChild(item, i), fits) is { } below) return below;
        return null;
    }

    private static void Type(MainWindow window, string field, string text) { if (Find<TextBox>(window, field) is { } box) box.Text = text; else Check($"there is a field “{field}”", false); }

    /// <summary>Presses a button as a screen reader does, once it can be pressed.</summary>
    private static async Task Press(MainWindow window, string name)
    {
        await Until($"“{name}” can be pressed", () => Find<Button>(window, name) is { IsEnabled: true }, () => $"{Find<Button>(window, name)?.IsEnabled}", 15);
        if (Find<Button>(window, name) is { IsEnabled: true } button) ((Microsoft.UI.Xaml.Automation.Provider.IInvokeProvider)new Microsoft.UI.Xaml.Automation.Peers.ButtonAutomationPeer(button).GetPattern(Microsoft.UI.Xaml.Automation.Peers.PatternInterface.Invoke)).Invoke();
    }

    /// <summary>All texts that are in the window now.</summary>
    private static List<string> Texts(DependencyObject root)
    {
        List<string> all = [];
        void Walk(DependencyObject item)
        {
            if (item is UIElement { Visibility: Visibility.Collapsed }) return;
            if (item is TextBlock text) all.Add(text.Text);
            for (var i = 0; i < Microsoft.UI.Xaml.Media.VisualTreeHelper.GetChildrenCount(item); i++) Walk(Microsoft.UI.Xaml.Media.VisualTreeHelper.GetChild(item, i));
        }
        Walk(root);
        return all;
    }

    /// <summary>The command line with an access of its own.</summary>
    private static async Task<(int Code, string Text)> Fleet(string token, string[] arguments)
    {
        if (Environment.GetEnvironmentVariable("FLEET_PROGRAM") is not { } program) return (-1, "no FLEET_PROGRAM");
        var start = new ProcessStartInfo(program, arguments) { RedirectStandardOutput = true, RedirectStandardError = true, RedirectStandardInput = true, UseShellExecute = false, CreateNoWindow = true };
        start.Environment["FLEET_TOKEN"] = token;
        using var run = Process.Start(start)!;
        run.StandardInput.Close();
        Task<string> said = run.StandardOutput.ReadToEndAsync(), wrong = run.StandardError.ReadToEndAsync();
        using var end = new CancellationTokenSource(TimeSpan.FromSeconds(40));
        try { await run.WaitForExitAsync(end.Token); }
        catch (OperationCanceledException) { run.Kill(entireProcessTree: true); return (-1, "it did not end"); }
        return (run.ExitCode, await said + await wrong);
    }
}
