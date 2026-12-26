// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

/// <summary>The playbooks the user has, and the run that is looked at.</summary>
public sealed partial class PlaybookModel(AppModel model) : Observable
{
    private CancellationTokenSource following = new();
    private string? chosen;

    public Ansible.Status? Status { get; private set; }
    public Ansible.Library Library { get; private set; } = new();
    public Ansible.Run? Run { get; private set; }
    public HashSet<string> Targets { get; private set; } = [];
    public bool AsRoot { get; set; }
    public Ansible.Playbook? Playbook => Library.Playbooks.FirstOrDefault(p => p.Path == chosen);

    public void Show(Ansible.Library library, Ansible.Run run) => (Library, Run, chosen, Targets) = (library, run, run.Playbook, [.. run.Servers]);

    public void Aim(IEnumerable<string> servers)
    {
        Targets = [.. servers];
        Tell("");
    }

    /// <summary>Reads what changed; topics as in the daemon's events.</summary>
    public async Task Refresh(IReadOnlyCollection<string> topics, CancellationToken stop = default)
    {
        if (model.Client is not { } client) return;
        if (topics.Contains("ansible.status")) Status = await client.AnsibleStatus(stop);
        if (Status is { Supported: false }) { Tell(""); return; }
        if (topics.Contains("ansible.library") || topics.Contains("ansible.runs"))
        {
            Library = await client.Library(stop);
            if (Playbook is null) (chosen, Run) = (Library.Playbooks.FirstOrDefault()?.Path, null);
        }
        if (Run is null) await ReadLast(stop);
        Tell("");
    }

    public void Choose(string path)
    {
        if (path == chosen) return;
        chosen = path;
        if (model.IsDemo) { Tell(""); return; }
        Run = null;
        Tell("");
        model.Attempt(() => ReadLast());
    }

    /// <summary>The last run of the chosen playbook, and what it was for.</summary>
    private async Task ReadLast(CancellationToken stop = default)
    {
        if (model.Client is not { } client || chosen is not { } playbook) return;
        if ((await client.PlaybookRuns(playbook, stop)).FirstOrDefault() is not { } last || chosen != playbook) return;
        var details = await client.PlaybookRun(last.Id, stop);
        if (chosen != playbook || Run is not null) return; // another one was chosen meanwhile
        Targets = [.. last.Servers];
        Follow(details);
    }

    public void Open(string id) => model.Attempt(async () => Follow(await model.Client!.PlaybookRun(id)));

    /// <summary>Shows a run and keeps it current until it is over.</summary>
    private async void Follow(Ansible.Run first)
    {
        await following.CancelAsync();
        following = new CancellationTokenSource();
        var stop = following.Token;
        Run = first;
        Tell("");
        while (Run is { IsOver: false } now && now.Id == first.Id && model.Client is { } client)
        {
            try
            {
                await foreach (var item in client.Stream("/api/app/ansible/run/stream", stop, ("id", first.Id), ("after", $"{now.LastSeq}")))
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

    /// <summary>Starts the chosen playbook. When the rules ask for a yes, asks for it and tries again.</summary>
    public void Start(bool trial, Func<string, Task<bool>> confirm)
    {
        if (model.Client is not { } client || chosen is not { } playbook || Targets.Count == 0) return;
        var request = new Ansible.RunRequest { Playbook = playbook, Servers = [.. Targets.Order(StringComparer.Ordinal)], Check = trial, Become = AsRoot };
        model.Attempt(async () =>
        {
            try { Follow(await client.Start(request)); }
            catch (FleetError wants) when (wants.WantsConfirmation)
            {
                if (await confirm(wants.Message)) Follow(await client.Start(request with { Confirm = true }));
            }
        });
    }

    public void Stop()
    {
        if (Run is { } now) model.Attempt(() => model.Client!.CancelPlaybook(now.Id));
    }

    public void Decide(bool approve)
    {
        if (Run is not { } now) return;
        model.Attempt(async () =>
        {
            await model.Client!.DecidePlaybook(now.Id, approve);
            Follow(await model.Client.PlaybookRun(now.Id));
        }, approve ? "Approved, it runs now" : "Rejected");
    }

    public void AddFolder(string folder) => model.Attempt(async () =>
    {
        await model.Client!.AddLibrary(folder);
        await Refresh(["ansible.library"]);
    });

    public void RemoveFolder(string folder) => model.Attempt(async () =>
    {
        await model.Client!.RemoveLibrary(folder);
        await Refresh(["ansible.library"]);
    });

    public void Install() => model.Attempt(async () =>
    {
        await model.Client!.InstallAnsible();
        await Refresh(["ansible.status"]);
    });
}
