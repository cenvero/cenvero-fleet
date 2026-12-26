// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.Core.Books;

namespace Fleet.App;

/// <summary>Playbooks of one kind: the folders, the chosen one, and the run that is looked at. Both kinds have these in common.</summary>
public abstract partial class PlaybookModel(AppModel app, Engine engine) : Observable
{
    private CancellationTokenSource following = new();
    protected string? chosen;

    protected AppModel App { get; } = app;
    public Engine Engine { get; } = engine;
    private string Topic { get; } = engine == Engine.Fleet ? "playbooks" : "ansible";
    /// <summary>Whether this fleet has playbooks of this kind.</summary>
    public bool IsThere => App.Has(Topic);

    public Ansible.Library Library { get; protected set; } = new();
    public Ansible.Run? Run { get; protected set; }
    public HashSet<string> Targets { get; protected set; } = [];
    public Ansible.Playbook? Playbook => Library.Playbooks.FirstOrDefault(p => p.Path == chosen);

    public void Aim(IEnumerable<string> servers)
    {
        Targets = [.. servers];
        Tell("");
    }

    /// <summary>Reads what changed; topics as in the daemon's events.</summary>
    public virtual async Task Refresh(IReadOnlyCollection<string> topics, CancellationToken stop = default)
    {
        if (App.Client is not { } client) return;
        if (topics.Contains(Topic + ".library") || topics.Contains(Topic + ".runs"))
        {
            Library = await client.Library(Engine, stop);
            if (Playbook is null) (chosen, Run) = (Library.Playbooks.FirstOrDefault()?.Path, null);
        }
        if (Run is null) await ReadLast(stop);
        Tell("");
    }

    /// <summary>The daemon does not tell when somebody changes a file in another program.</summary>
    public void LookAgain()
    {
        if (App is { Client: not null, Online: true } && IsThere) App.Attempt(() => Refresh([Topic + ".library"]));
    }

    /// <summary>Everything there is, as after connecting.</summary>
    public Task Refresh(CancellationToken stop = default) => Refresh([Topic + ".status", Topic + ".library", Topic + ".runs"], stop);
    public bool Concerns(IEnumerable<string> topics) => topics.Any(t => t.StartsWith(Topic + ".", StringComparison.Ordinal));

    public virtual void Choose(string path)
    {
        if (path == chosen) return;
        chosen = path;
        if (App.IsDemo) { Tell(""); return; }
        Run = null;
        Tell("");
        App.Attempt(() => ReadLast());
    }

    /// <summary>The last run of the chosen playbook, and what it was for.</summary>
    protected async Task ReadLast(CancellationToken stop = default)
    {
        if (App.Client is not { } client || chosen is not { } playbook) return;
        if ((await client.PlaybookRuns(Engine, playbook, stop)).FirstOrDefault() is not { } last || chosen != playbook) return;
        var details = await client.PlaybookRun(Engine, last.Id, stop);
        if (chosen != playbook || Run is not null) return; // another one was chosen meanwhile
        Remember(last);
        Follow(details);
    }

    /// <summary>Begins with the servers of the last run.</summary>
    protected virtual void Remember(Ansible.Run last) => Targets = [.. last.Servers];

    /// <summary>Shows one run, and the playbook it is of.</summary>
    public virtual void Open(string id) => App.Attempt(async () =>
    {
        var run = await App.Client!.PlaybookRun(Engine, id);
        if (Library.Playbooks.Any(p => p.Path == run.Playbook)) chosen = run.Playbook;
        Targets = [.. run.Servers];
        Follow(run);
    });

    /// <summary>Shows a run and keeps it current until it is over.</summary>
    protected async void Follow(Ansible.Run first)
    {
        await following.CancelAsync();
        following = new CancellationTokenSource();
        var stop = following.Token;
        Run = first;
        Tell("");
        while (Run is { IsOver: false } now && now.Id == first.Id && App.Client is { } client)
        {
            try
            {
                await foreach (var item in client.Stream(FleetClient.RunStream(Engine), stop, ("id", first.Id), ("after", $"{now.LastSeq}")))
                {
                    if (stop.IsCancellationRequested || Run?.Id != first.Id) return;
                    if (Json.Try(item.Data, Json.Default.RunEvent) is not { } change) continue;
                    Run = Run.Apply(change);
                    Tell("");
                }
            }
            catch (OperationCanceledException) { return; }
            catch (FleetError) { /* the connection broke; the run goes on */ }
            try { await Task.Delay(1000, stop); } catch (OperationCanceledException) { return; }
        }
    }

    /// <summary>Asks the daemon to run a playbook on the targets.</summary>
    protected abstract Task<Ansible.Run> Send(FleetClient client, string playbook, bool trial, bool confirmed);

    /// <summary>Starts the chosen playbook. When the rules ask for a yes, asks for it and tries again.</summary>
    public virtual void Start(bool trial, Func<string, Task<bool>> confirm)
    {
        if (App.Client is not { } client || chosen is not { } playbook || Targets.Count == 0) return;
        App.Attempt(async () =>
        {
            try { Follow(await Send(client, playbook, trial, confirmed: false)); }
            catch (FleetError wants) when (wants.WantsConfirmation)
            {
                if (await confirm(wants.Message)) Follow(await Send(client, playbook, trial, confirmed: true));
            }
        });
    }

    public virtual void Stop()
    {
        if (Run is { } now && App.Client is { } client) App.Attempt(() => client.CancelPlaybook(Engine, now.Id));
    }

    public void Decide(bool approve)
    {
        if (Run is not { } now || App.Client is not { } client) return;
        App.Attempt(async () =>
        {
            await client.DecidePlaybook(Engine, now.Id, approve);
            Follow(await client.PlaybookRun(Engine, now.Id));
        }, approve ? "Approved, it runs now" : "Rejected");
    }

    public void AddFolder(string folder) => App.Attempt(async () =>
    {
        await App.Client!.AddLibrary(Engine, folder);
        await Refresh([Topic + ".library"]);
    });

    public void RemoveFolder(string folder) => App.Attempt(async () =>
    {
        await App.Client!.RemoveLibrary(Engine, folder);
        await Refresh([Topic + ".library"]);
    });
}

/// <summary>Ansible's playbooks. They need Ansible on this computer.</summary>
public sealed partial class AnsibleModel(AppModel app) : PlaybookModel(app, Engine.Ansible)
{
    public Ansible.Status? Status { get; private set; }
    public bool AsRoot { get; set; }

    public void Show(Ansible.Library library, Ansible.Run run)
    {
        (Library, Run, chosen, Targets) = (library, run, run.Playbook, [.. run.Servers]);
        Tell("");
    }

    public override async Task Refresh(IReadOnlyCollection<string> topics, CancellationToken stop = default)
    {
        if (App.Client is not { } client) return;
        if (topics.Contains("ansible.status")) Status = await client.AnsibleStatus(stop);
        if (Status is { Supported: false }) Tell(""); else await base.Refresh(topics, stop);
    }

    protected override Task<Ansible.Run> Send(FleetClient client, string playbook, bool trial, bool confirmed) =>
        client.Start(new Ansible.RunRequest { Playbook = playbook, Servers = [.. Targets.Order(StringComparer.Ordinal)], Check = trial, Become = AsRoot, Confirm = confirmed });

    public void Install() => App.Attempt(async () =>
    {
        await App.Client!.InstallAnsible();
        await Refresh(["ansible.status"]);
    });
}
