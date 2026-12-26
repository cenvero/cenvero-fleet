// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

/// <summary>Something that needs an answer before it starts. Rule is what the rules on this computer want to have confirmed.</summary>
public sealed record JobQuestion(Offer Offer, IReadOnlyList<string> Servers, IReadOnlyDictionary<string, string> Params, string? Rule = null);

/// <summary>Everything the servers were asked to do, and how far it is.</summary>
public sealed partial class JobCenter(AppModel model) : Observable
{
    private const int Most = 60;
    private readonly HashSet<string> followed = [];

    public IReadOnlyList<Offer> Offers { get; private set; } = [];
    /// <summary>Newest first.</summary>
    public IReadOnlyList<JobRun> Runs { get; private set; } = [];
    public IEnumerable<JobRun> Active => Runs.Where(r => !r.IsOver);
    /// <summary>How far all that is going on is, from 0 to 1.</summary>
    public double Progress => Active.Any() ? Active.Average(r => r.Progress) : 1;

    /// <summary>Asks the user; null when they do not want to.</summary>
    public Func<JobQuestion, Task<JobQuestion?>>? Asked { get; set; }
    /// <summary>Something began, so the list of jobs is worth a look.</summary>
    public event Action? Started;

    public Offer? Offer(string id) => Offers.FirstOrDefault(o => o.Id == id);
    /// <summary>Whether all of these servers can do it.</summary>
    public bool Can(string id, params IReadOnlyCollection<string> servers) =>
        Offer(id) is { } offer && servers.Count > 0 && servers.All(s => model.Server(s) is not { } known || offer.Works(known));
    public JobRun? Last(string task) => Runs.FirstOrDefault(r => r.Task == task);
    /// <summary>The newest result of a job on a server.</summary>
    public JobResult? Last(string task, string server) => Runs.Where(r => r.Task == task).Select(r => r.On(server)).FirstOrDefault(r => r is not null);
    /// <summary>How many servers have updates, as far as is known.</summary>
    public int Behind => model.Servers.Count(s => UpdateRow.Of(s, Runs).Count > 0);

    public void Show(IReadOnlyList<Offer> offers, IReadOnlyList<JobRun> runs) => (Offers, Runs) = (offers, runs);

    /// <summary>Reads what there is, and follows what goes on.</summary>
    public async Task Refresh(CancellationToken stop = default)
    {
        if (model.Client is not { } client) return;
        if (Offers.Count == 0)
        {
            Offers = await client.Offers(stop);
            Tell("");
        }
        HashSet<string> tasks = []; // of each job the last run is enough
        foreach (var run in await client.JobRuns(stop))
        {
            if (!tasks.Add(run.Task) && run.IsOver) continue;
            if (followed.Contains(run.Id) || Runs.Any(r => r.Id == run.Id && r.IsOver)) continue;
            Follow(await client.Job(run.Id, stop));
        }
    }

    /// <summary>Starts a job, after a question if it needs more or if it has consequences.</summary>
    public async void Ask(string id, IReadOnlyList<string> servers, params (string Name, string Value)[] parameters)
    {
        if (Offer(id) is not { } offer || servers.Count == 0) return;
        var question = new JobQuestion(offer, [.. servers.Order(StringComparer.OrdinalIgnoreCase)], parameters.ToDictionary(p => p.Name, p => p.Value));
        var agreed = false;
        if (offer.Confirm is not null || offer.Params.Any(p => !p.Optional && !question.Params.ContainsKey(p.Id)))
        {
            if (Asked is null || await Asked(question) is not { } answered) return;
            (question, agreed) = (answered, offer.Confirm is not null);
        }
        if (model.Client is not { } client) return;
        model.Attempt(async () =>
        {
            string started;
            try { started = await client.Start(Order(question, agreed)); }
            catch (FleetError wants) when (wants.WantsConfirmation && Asked is not null)
            {
                if (await Asked(question with { Rule = wants.Message }) is not { } again) return;
                started = await client.Start(Order(again, true));
            }
            Follow(await client.Job(started));
            Started?.Invoke();
        });
    }

    private static JobOrder Order(JobQuestion question, bool agreed) => new()
    {
         Task = question.Offer.Id, Servers = question.Servers, Params = question.Params, Confirm = agreed,
        // Updates go from one server to the next, and no further when one does not come back.
        AtOnce = question.Offer.Id == "install-updates" && question.Servers.Count > 1 ? 1 : null, StopOnFailure = question.Offer.Id == "install-updates" && question.Servers.Count > 1 ? true : null,
    };

    /// <summary>What a question would run, or null when this Fleet cannot say.</summary>
    public async Task<IReadOnlyList<PreviewCommand>?> Preview(JobQuestion question)
    {
        if (model.IsDemo) return [new() { System = "Linux", Servers = [.. question.Servers], Command = question.Offer.Id switch { "restart" => "systemctl reboot", "install-updates" => "apt-get update && apt-get -y upgrade", "service" => $"systemctl {question.Params.GetValueOrDefault("action")} {question.Params.GetValueOrDefault("unit")}", _ => "ufw allow 443/tcp" } }];
        if (model.Client is not { } client) return null;
        try { return await client.Preview(Order(question, false)); }
        catch (FleetError) { return null; }
    }

    public void Stop(JobRun run) => model.Attempt(() => model.Client!.CancelJob(run.Id));

    /// <summary>Shows a run and keeps it current until it is over.</summary>
    private async void Follow(JobRun run)
    {
        Runs = [.. Runs.Where(r => r.Id != run.Id).Append(run).OrderByDescending(r => r.StartedAt).Take(Most)];
        Tell("");
        if (run.IsOver || !followed.Add(run.Id)) return;
        try
        {
            while (!run.IsOver && model.Client is { } client)
            {
                try
                {
                    await foreach (var item in client.Stream("/api/app/tasks/stream", default, ("id", run.Id)))
                    {
                        if (item.Event == "result" && Json.Try(item.Data, Json.Default.JobResult) is { } result) run.Apply(result);
                        else if (item.Event == "done" && Json.Try(item.Data, Json.Default.JobRun) is { } last) run.End(last);
                        else continue;
                        Tell("");
                    }
                }
                catch (FleetError gone) when (gone.Status == 404)
                {
                    // The daemon was restarted and has forgotten it.
                    Runs = [.. Runs.Where(r => r.Id != run.Id)];
                    Tell("");
                    return;
                }
                catch (FleetError) { /* the connection broke; the job goes on */ }
                if (!run.IsOver) await Task.Delay(600);
            }
        }
        finally { followed.Remove(run.Id); }
    }
}
