// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

/// <summary>Where the app stands with the fleet controller on this computer.</summary>
public enum SetupKind
{
    Looking, Missing, Installing,
    /// <summary>Installed, but never set up.</summary>
    Fresh,
    Untrusted, TooOld, Disabled, Failed, Ready,
}

public sealed record Setup(SetupKind Kind, string Detail = "", int Step = 0)
{
    public static readonly string[] Steps = ["Downloading the Fleet CLI", "Checking both signatures", "Installing", "Starting the controller"];

    public string Title => Kind switch
    {
        SetupKind.Looking => "Looking for Fleet",
        SetupKind.Missing => "Install the Fleet CLI",
        SetupKind.Installing => "Getting Fleet ready",
        SetupKind.Fresh => "Ready for your first server",
        SetupKind.Untrusted => "This copy of Fleet can’t be trusted",
        SetupKind.TooOld => "Fleet needs an update",
        SetupKind.Disabled => "The app is switched off",
        SetupKind.Failed => "Fleet doesn’t answer",
        _ => "Connected",
    };

    public string Text => Kind switch
    {
        SetupKind.Missing => "This app shows your servers. The Fleet CLI does the work, and it isn’t on this PC yet. One click installs it.",
        SetupKind.Installing => "This takes about a minute. Nothing on your servers changes.",
        SetupKind.Fresh => "Fleet is installed. One click creates its keys and settings on this PC, and you can start.",
        SetupKind.Untrusted => $"Other users of this PC can change {Detail}. Repair its permissions or install Fleet again.",
        SetupKind.TooOld when Detail.Length > 0 => "The version on this PC is from before the app. WinGet installed it, so WinGet updates it: run this in a terminal, then look again.",
        SetupKind.TooOld => "The version on this PC is from before the app. Update it once, and everything you have set up stays.",
        SetupKind.Disabled => "Someone turned off app.enabled in Fleet’s settings on this PC.",
        SetupKind.Failed => Detail,
        _ => " ",
    };

    /// <summary>What somebody has to run in a terminal, as only WinGet can update what it has installed.</summary>
    public string? Command => Kind == SetupKind.TooOld && Detail.Length > 0 ? Detail : null;

    /// <summary>What the one button does; null while there is nothing to click.</summary>
    public string? Button => Kind switch
    {
        SetupKind.Looking or SetupKind.Installing or SetupKind.Ready => null,
        SetupKind.Missing or SetupKind.Untrusted => "Install Fleet CLI",
        SetupKind.TooOld => Command is null ? "Update Fleet" : "Look again",
        SetupKind.Fresh => "Set up Fleet",
        _ => "Try again",
    };
}

/// <summary>A short message at the bottom of the window. Progress stays until it is replaced.</summary>
public sealed record Notice(string Text, string? Hint = null, bool IsProblem = false, bool IsProgress = false);

/// <summary>What the whole app knows. Lives on the window's thread.</summary>
public sealed partial class AppModel : Observable
{
    private readonly Preferences preferences;
    private static readonly string[] AllTopics = ["overview", "insights", "history", "alerts", "approvals", "updates", "config"];
    private CancellationTokenSource connecting = new();

    public AppModel(bool demo, Preferences preferences)
    {
        (IsDemo, this.preferences) = (demo, preferences);
        Runner = new Runner(this);
        Jobs = new JobCenter(this);
        Playbooks = new AnsibleModel(this);
        Books = new BookModel(this);
        Books.QuestionsChanged += Speak;
        Facts = new FactBook(this);
        Features = new FeatureModel(this);
        if (!demo) return;
        Limits = Demo.Limits;
        (Looked, ReadingsAt) = (new(DateTime.Today.AddHours(11).AddMinutes(30)), Demo.Now.AddSeconds(7));
        (Setup, Servers, told, Past, Approvals) = (new Setup(SetupKind.Ready), Demo.Servers, Demo.Insights, Demo.Past, Demo.Approvals);
        Speak();
        Playbooks.Show(Demo.Library, Demo.Run);
        Jobs.Show(Demo.Offers, Demo.Jobs);
        Features.Show(withGuards: false);
    }

    public bool IsDemo { get; }
    public Runner Runner { get; }
    public AnsibleModel Playbooks { get; }
    /// <summary>Fleet's own playbooks.</summary>
    public BookModel Books { get; }
    public JobCenter Jobs { get; }
    /// <summary>Tunnels, schedules, access and everything else besides.</summary>
    public FeatureModel Features { get; }
    /// <summary>What was read about each server.</summary>
    public FactBook Facts { get; }
    /// <summary>When the readings that are shown came in.</summary>
    public DateTimeOffset? ReadingsAt { get; private set => Set(ref field, value); }
    /// <summary>When somebody last had the app in front; what happened since is news.</summary>
    public DateTimeOffset Looked { get; set => Set(ref field, value); } = DateTimeOffset.Now.AddDays(-1);
    public LoadRow? Day(string server) => Past.Rows.FirstOrDefault(r => r.Server == server);
    /// <summary>What needs somebody, as the lines of the first page.</summary>
    public List<Problem> Problems => Problem.Of(Insights, Servers, Past, Now);
    /// <summary>When a server was lost, as far as the events tell.</summary>
    public DateTimeOffset? LostAt(string server) => Past.Events.LastOrDefault(e => e.Server == server && e.Kind == ActivityKind.Offline)?.At;
    /// <summary>What is wrong with a server, in the same words everywhere; null when it is fine.</summary>
    public string? Trouble(Server server) =>
        server.Health == Health.Offline ? LostAt(server.Name) is { } at ? $"Stopped answering at {Wording.Clock(at)}" : "Does not answer" : Insight(server.Name) is { } insight ? Problem.Plain(insight, server) : null;
    /// <summary>The step an update of Fleet is at; null when there is none.</summary>
    public Step? Updating { get; private set => Set(ref field, value); }
    /// <summary>Marked on the overview, to do something with all of them.</summary>
    public IReadOnlyCollection<string> Marked { get; private set => Set(ref field, value); } = [];
    public void Mark(IEnumerable<string> servers) => Marked = [.. servers.Distinct()];
    /// <summary>What a menu on a server is about: all marked ones if it is one of them.</summary>
    public IReadOnlyList<string> With(string server) => Marked.Contains(server) ? [.. Marked.Order(StringComparer.OrdinalIgnoreCase)] : [server];
    /// <summary>The daemon; null in the demo and before the first connection.</summary>
    public FleetClient? Client { get; private set; }

    public Setup Setup { get; set => Set(ref field, value); } = new(SetupKind.Looking);
    /// <summary>False while a lost connection is being restored.</summary>
    public bool Online { get; private set => Set(ref field, value); } = true;
    public Notice? Notice { get; set => Set(ref field, value); }

    public IReadOnlyList<Server> Servers { get; private set => Set(ref field, value); } = [];
    public IReadOnlyList<Insight> Insights { get; private set => Set(ref field, value); } = [];
    /// <summary>From where on Fleet warns about a reading.</summary>
    public Limits Limits { get; private set; } = Limits.Usual;
    public Past Past { get; private set => Set(ref field, value); } = Past.Empty;
    public IReadOnlyList<Api.Approval> Approvals { get; private set => Set(ref field, value); } = [];
    public Api.Hello? Hello { get; private set => Set(ref field, value); }
    public int Hours { get; private set; } = 24;

    /// <summary>New problems, for the notifications of the system.</summary>
    public event Action<IReadOnlyList<Insight>>? InsightsRead;

    public bool Has(string feature) => !Missing.Contains(feature) && (IsDemo || Hello?.Features.Contains(feature) == true);
    /// <summary>Nobody can check what is typed into a shell, so a rule for commands keeps all of them closed.</summary>
    public bool IsRuled => !IsDemo && Features.Rules is var rules && rules.Never.Count + rules.Ask.Count > 0;
    /// <summary>Whether a shell can be opened there now.</summary>
    public bool CanOpenShell(string server) => HasTerminal(server) && !IsRuled && Server(server) is { Health: not Health.Offline };
    public bool HasTerminal(string server) => Has("terminal") && Server(server) is not { HasTerminal: false };
    public bool HasTunnels(string server) => Has("tunnels") && Server(server) is not { HasTunnels: false };
    public Server? Server(string name) => Servers.FirstOrDefault(s => s.Name == name);
    public Insight? Insight(string server) => Insights.FirstOrDefault(i => i.Server == server);
    /// <summary>Where servers are, those without a group last.</summary>
    public IReadOnlyList<string> Groups => [.. Servers.Select(s => s.Group).Distinct().OrderBy(g => g == GroupTag.Without)];
    public IReadOnlyList<Server> In(string? group) => group is null ? Servers : [.. Servers.Where(s => s.Group == group)];
    /// <summary>What is about one of the servers, the most urgent one for each.</summary>
    public IReadOnlyList<Insight> About(IReadOnlyList<Server> servers)
    {
        var names = servers.Select(s => s.Name).ToHashSet();
        return [.. Insights.Where(i => names.Contains(i.Server)).DistinctBy(i => i.Server)];
    }
    /// <summary>How things are, in one plain sentence and one more, for all places that say it.</summary>
    public (string Title, string More) Headline => Plainly.Fleet(Servers, Problems);
    /// <summary>Now, or the moment the demo stands still at.</summary>
    public DateTimeOffset Now => IsDemo ? Demo.Now : DateTimeOffset.Now;
    public int Waiting => Approvals.Count(a => a.Status == "pending");

    // Connection

    /// <summary>Finds the controller, connects and stays connected. Only one of these runs.</summary>
    public async void StayConnected()
    {
        if (IsDemo) return;
        await connecting.CancelAsync();
        connecting = new CancellationTokenSource();
        var stop = connecting.Token;
        while (!stop.IsCancellationRequested)
        {
            try
            {
                var controller = await Task.Run(() => Controller.Find(), stop);
                stop.ThrowIfCancellationRequested();
                if (controller is null)
                {
                    // Whoever installs it in a terminal does not have to come back and click.
                    Setup = new(SetupKind.Missing);
                    await Task.Delay(2000, stop);
                    continue;
                }
                var state = await controller.Connect(stop);
                switch (state.Status)
                {
                    case "ready":
                        await Follow(new FleetClient(state.Socket ?? throw new ControllerProblem(ProblemKind.Failed, "Fleet did not say where it listens.")), stop);
                        break;
                    case "not-initialized": Setup = new(SetupKind.Fresh); return;
                    case "disabled": Setup = new(SetupKind.Disabled); return;
                    default: throw new ControllerProblem(ProblemKind.Failed, string.IsNullOrEmpty(state.Message) ? "Fleet could not be started." : state.Message);
                }
            }
            catch (OperationCanceledException) when (stop.IsCancellationRequested) { return; }
            catch (ControllerProblem problem) when (problem.Kind == ProblemKind.Untrusted) { Setup = new(SetupKind.Untrusted, problem.Message); return; }
            catch (ControllerProblem problem) when (problem.Kind == ProblemKind.TooOld) { Setup = new(SetupKind.TooOld, new Controller(problem.Message).UpdatedWith ?? ""); return; }
            catch (Exception problem)
            {
                if (problem is not (FleetError or ControllerProblem)) Log.Write("connection", problem);
                Lost(problem.Message);
            }
            try { await Task.Delay(Online ? 300 : 3000, stop); } catch (OperationCanceledException) { return; }
        }
    }

    /// <summary>The app ends: nothing that still comes in is shown any more.</summary>
    public void Disconnect() => connecting.Cancel();

    /// <summary>What was shown stays; only without anything to show does it fill the window.</summary>
    private void Lost(string message)
    {
        if (Setup.Kind == SetupKind.Ready) Online = false; else Setup = new(SetupKind.Failed, message);
    }

    /// <summary>Shows what the daemon has and what it says has changed, until the connection ends.</summary>
    private async Task Follow(FleetClient client, CancellationToken stop)
    {
        Client = client;
        await foreach (var item in client.Stream("/api/app/events", stop))
        {
            if (item.Event == "ready")
            {
                Hello = await client.Hello(stop);
                await Refresh(AllTopics, stop);
                if (Playbooks.IsThere) await Playbooks.Refresh(stop);
                if (Books.IsThere) await Books.Refresh(stop);
                if (Has("tasks")) await Jobs.Refresh(stop);
                await Features.Refresh(stop);
                (Setup, Online) = (new(SetupKind.Ready), true);
            }
            else if (item.Event == "changed" && Json.Try(item.Data, Json.Default.Change) is { } change)
            {
                await Refresh(change.Topics, stop);
                if (Playbooks.Concerns(change.Topics)) await Playbooks.Refresh(change.Topics, stop);
                if (Books.Concerns(change.Topics)) await Books.Refresh(change.Topics, stop);
                if (change.Topics.Contains("tasks")) await Jobs.Refresh(stop);
                await Features.Refresh(change.Topics, stop);
            }
        }
    }

    private async Task Refresh(IReadOnlyCollection<string> topics, CancellationToken stop = default)
    {
        if (Client is not { } client) return;
        bool Touched(params string[] some) => some.Any(t => topics.Contains(t));
        if (Touched("config") && Has("alerts"))
        {
            // Without them the usual ones still help.
            try { Judge(await client.ReadLimits(stop)); }
            catch (FleetError problem) when (!problem.IsUnreachable) { Log.Write("limits", problem); }
        }
        if (Touched("history"))
        {
            var asked = Hours;
            var answer = await client.History(asked, Buckets(asked), null, stop);
            if (asked == Hours) Past = answer.ToPast(); // else another time was chosen meanwhile
        }
        if (Touched("overview", "alerts", "history"))
        {
            var loads = Past.Rows.ToDictionary(r => r.Server, r => r.Load);
            Servers = [.. (await client.Overview(stop)).Servers.Select(row => row.ToServer(loads.GetValueOrDefault(row.Name)))];
            ReadingsAt = DateTimeOffset.Now;
        }
        if (Touched("insights", "overview", "alerts", "approvals", "updates"))
        {
            told = [.. (await client.Insights(stop)).Items.Select(Mapping.ToInsight).Select(Possible)];
            Speak();
        }
        if (Touched("approvals")) Approvals = await client.Approvals(stop);
        if (Touched("config", "updates")) Hello = await client.Hello(stop);
    }

    /// <summary>Every place that shows the readings of servers judges them anew.</summary>
    internal void Judge(Limits limits)
    {
        if (limits == Limits) return;
        Limits = limits;
        Tell(nameof(Servers));
    }

    /// <summary>For the pictures: another fleet, to see how many servers and long names look.</summary>
    internal void Pretend(IReadOnlyList<Server> servers) => Servers = servers;

    /// <summary>What the daemon has told, without the playbooks that wait.</summary>
    private IReadOnlyList<Insight> told = [];

    /// <summary>What there is to say now: who waits for an answer first, then what the daemon has found.</summary>
    private void Speak()
    {
        Insights = [.. Books.Questions.Select(Mapping.ToInsight), .. Due(told)];
        InsightsRead?.Invoke(Insights);
    }

    private static int Buckets(int hours) => hours switch { <= 1 => 30, <= 24 => 36, <= 168 => 56, _ => 60 };

    public void ShowHours(int hours)
    {
        Hours = hours;
        if (!IsDemo) Attempt(() => Refresh(["history"]));
    }

    /// <summary>What the button on the welcome screen does.</summary>
    public async void Continue()
    {
        var (now, byHand) = (Setup.Kind, Setup.Command is not null);
        try
        {
            switch (now)
            {
                case SetupKind.Fresh:
                    if (Controller.Find() is not { } found) { Setup = new(SetupKind.Missing); return; }
                    Setup = new(SetupKind.Installing, "", 3);
                    if (await found.SetUp() is { Status: "error" } refused) throw new ControllerProblem(ProblemKind.Failed, refused.Message ?? "Fleet could not create its settings.");
                    break;
                case SetupKind.Missing or SetupKind.Untrusted or SetupKind.TooOld when !byHand:
                    await Install(now == SetupKind.TooOld);
                    break;
                default:
                    Setup = new(SetupKind.Looking);
                    break;
            }
            StayConnected();
        }
        catch (ControllerProblem problem) when (problem.Kind == ProblemKind.TooOld) { Setup = new(SetupKind.Failed, $"{problem.Message} is still a version from before the app. Update it the way you installed it, then try again."); }
        catch (ControllerProblem problem) when (problem.Kind == ProblemKind.Untrusted) { Setup = new(SetupKind.Untrusted, problem.Message); }
        catch (Exception problem) { Setup = new(SetupKind.Failed, problem.Message); }
    }

    /// <summary>Connects again, as after an update of fleet.</summary>
    public void Reconnect() => StayConnected();

    /// <summary>Installs fleet, or updates one from before the app, and sets it up.</summary>
    private async Task Install(bool update)
    {
        await connecting.CancelAsync(); // it looks for fleet, too
        Setup = new(SetupKind.Installing);
        InstallerResult? installed = null;
        if (update && Controller.Find() is { } old) await old.Update();
        else
        {
            var installer = Installer.Bundled(AppContext.BaseDirectory) ?? throw new ControllerProblem(ProblemKind.Failed, "This copy of the app has no installer. Download the app again.");
            try { installed = await installer.Install(Updater.Current, stage => Setup = new(SetupKind.Installing, "", Installer.Step(stage))); }
            catch (ControllerProblem problem)
            {
                Log.Write("install", problem);
                throw new ControllerProblem(ProblemKind.Failed, Wording.UpdateProblem(problem.Message));
            }
        }
        Setup = new(SetupKind.Installing, "", 3);
        var controller = Controller.Find() ?? throw new ControllerProblem(ProblemKind.Failed, "Fleet was installed, but this app cannot find it.");
        if (await controller.Connect() is { Status: "not-initialized" } && await controller.SetUp() is { Status: "error" } refused)
            throw new ControllerProblem(ProblemKind.Failed, refused.Message ?? "Fleet could not create its settings.");
        if (installed is not null) Notice = new(installed.TerminalError is null ? "The Fleet CLI is installed. New terminal windows know the command fleet" : $"The Fleet CLI is installed. It is at {installed.Path}");
    }

    // Doing things

    /// <summary>Does work and says so when it fails.</summary>
    public async void Attempt(Func<Task> work, string? done = null)
    {
        try
        {
            await work();
            if (done is not null) Notice = new(done);
        }
        catch (OperationCanceledException) { /* nobody waits for it any more */ }
        catch (Exception problem) { Report(problem); }
    }

    public void Report(Exception problem)
    {
        // What the daemon says is for the user; everything else is a mistake of this app.
        if (problem is not FleetError) Log.Write("unexpected", problem);
        Notice = new(problem.Message, (problem as FleetError)?.Hint, IsProblem: true);
    }

    /// <summary>What a suggestion does when it needs no page; true when it was done.</summary>
    public bool Act(Insight insight, InsightStep step)
    {
        switch (step.Id)
        {
            case "reconnect": Reconnect(insight.Server); return true;
            case "ack-alerts": Attempt(() => Client!.Acknowledge(step.Alerts ?? [])); return true;
            case "restart-service" when step.Unit is { } unit:
                if (Jobs.Can("service", insight.Server)) Jobs.Ask("service", [insight.Server], ("unit", unit), ("action", "restart"));
                else Attempt(() => Client!.Act(insight.Server, unit, "restart", confirm: true), $"{Known.Service(unit)} was restarted on {insight.Server}");
                return true;
            case "apply-update": UpdateFleet(); return true;
            case "later": Later(insight); return true;
            default: return false;
        }
    }

    /// <summary>Without what the server does not have: a terminal on Windows.</summary>
    private Insight Possible(Insight insight) => insight.Server.Length > 0 && !HasTerminal(insight.Server) ? insight with { Steps = [.. insight.Steps.Where(s => s.Id != "open-terminal")] } : insight;

    /// <summary>What is not put off.</summary>
    private List<Insight> Due(IEnumerable<Insight> insights) => [.. insights.Where(i => !preferences.Later.TryGetValue(i.Id, out var until) || until < DateTimeOffset.Now)];

    /// <summary>
    /// Keeps something quiet until tomorrow. Its alerts are, too, so that no other place
    /// speaks of them; without an alert only this app knows of it.
    /// </summary>
    private void Later(Insight insight)
    {
        var day = TimeSpan.FromDays(1);
        foreach (var over in preferences.Later.Where(l => l.Value < DateTimeOffset.Now).Select(l => l.Key).ToList()) preferences.Later.Remove(over);
        preferences.Later[insight.Id] = DateTimeOffset.Now + day;
        preferences.Save();
        Speak();
        if (Client is { } client && insight.Alerts.Count > 0) Attempt(() => client.Snooze(insight.Alerts, day));
        Notice = new("Fleet will remind you tomorrow");
    }

    /// <summary>Updates the controller and the agents. Updating says how far it is.</summary>
    public void UpdateFleet()
    {
        if (Client is not { } client || Updating is not null) return;
        Updating = new Step { Stage = "download", StateName = "running" };
        Attempt(async () =>
        {
            try { await client.Steps("/api/app/updates/apply/stream", await client.ApplyUpdate(), step => Updating = step); }
            catch (FleetError some) when (some.Code == "partial")
            {
                // Fleet itself is new, only some agents are not.
                Reconnect();
                throw;
            }
            finally { Updating = null; }
            // The daemon still runs the old release; connecting again restarts it.
            Reconnect();
        }, "Fleet is up to date");
    }

    public void Reconnect(string server)
    {
        if (Client is not { } client) return;
        Notice = new($"Trying to reach {server}", IsProgress: true);
        Attempt(async () => await Finish(await client.Command(["server", "reconnect"], ["--", server])), $"{server} answers again");
    }

    /// <summary>Waits for a file transfer and shows how far it is.</summary>
    public async Task Transfer(string id, CancellationToken stop = default)
    {
        await foreach (var item in Client!.Stream("/api/progress", stop, ("id", id)))
        {
            if (Json.Try(item.Data, Json.Default.Transfer) is not { } now) continue;
            if (!string.IsNullOrEmpty(now.Error)) throw new FleetError(0, "failed", now.Error);
            if (now.Done) { if (Notice is { IsProgress: true }) Notice = null; return; }
            Notice = new($"{now.Label}, {now.Percent:0}%", IsProgress: true);
        }
    }

    /// <summary>Waits for a fleet command and throws what it printed when it fails.</summary>
    private async Task Finish(Api.Run run, CancellationToken stop = default)
    {
        var said = "";
        await foreach (var item in Client!.Stream("/api/runs/stream", stop, ("id", run.Id)))
        {
            if (item.Event == "chunk" && Json.Try(item.Data, Json.Default.RunChunk) is { } chunk)
            {
                said += chunk.Text;
                if (said.Length > 8000) said = said[^4000..];
            }
            else if (item.Event == "status" && Json.Try(item.Data, Json.Default.FleetRun) is { State: not "running" } now)
            {
                if (now.State == "ok") return;
                var last = said.Split('\n', StringSplitOptions.TrimEntries | StringSplitOptions.RemoveEmptyEntries).LastOrDefault();
                throw new FleetError(0, "failed", last ?? now.Error ?? "The command failed.");
            }
        }
    }
}
