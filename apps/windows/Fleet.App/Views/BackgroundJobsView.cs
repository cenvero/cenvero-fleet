// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Globalization;
using Fleet.App.Controls;
using Microsoft.UI.Xaml.Media;

namespace Fleet.App.Views;

/// <summary>Commands that go on on a server when Fleet or the connection ends.</summary>
public sealed partial class BackgroundJobsView : FeaturePart
{
    /// <summary>What a job has printed is read on while its details are made anew.</summary>
    private JobOutput? output;

    public BackgroundJobsView() : base("Background jobs", new(new("name", "Name", 180, 1, sorts: false), new("server", "Server", 100, 0.3, sorts: false), new("state", "State", 110, 0.2, sorts: false), new("started", "Started", 130, right: true, leaves: 1, sorts: false)), "jobs") =>
        Sheet.Empty = Bars.Beginning("No jobs", "Start work on a server and come back to the results");

    public override string? New => "New job";
    private List<Feature.BackgroundJob> All => [.. Features.Jobs.OrderBy(j => j.IsOver).ThenByDescending(j => j.Started)];
    protected override string? First => All.FirstOrDefault() is { } job ? $"{job.Id}" : null;

    public override void Leave() { base.Leave(); output?.Stop(); output = null; }
    public override void Make() => Fill(new NewJobForm(id => Close(id is { } made ? $"{made}" : null)));

    protected override void Show() => Sheet.Show([.. All.Select(job =>
    {
        var ago = Wording.Ago(job.Started, Model.Now);
        return new SheetRow($"{job.Id}", $"{job.Title} {job.Words} {ago}", $"{job.Title} on {job.Server}, {job.Words}, {ago}", () =>
        [
            Cell.Named(!job.IsOver ? new StatusSign { State = JobState.Running } : job.Failed ? new StatusSign { Health = Health.Offline } : job.Status == "stopped" ? new StatusSign { Health = Health.Ok } : new StatusSign { State = JobState.Done }, job.Title),
            Cell.Text(job.Server), Cell.Text(job.Words, job.Failed ? "InkRed" : "InkText2"), Cell.Text(ago, "InkText3", right: true),
        ]);
    })]);

    protected override (string, string, Func<IEnumerable<UIElement?>>) About(string? picked)
    {
        if (All.Find(j => $"{j.Id}" == picked) is not { } job) { output?.Stop(); output = null; return ("", "none", () => []); }
        if (output?.Job != job.Id) { output?.Stop(); output = new(job); }
        var (shown, ago) = (output, Wording.Ago(job.Started, Model.Now));
        shown.Show(job);
        return ($"{job.Id}", $"{job.Id} {job.Words} {ago} {job.StoppedBy}", () =>
        [
            new StackPanel
            {
                Margin = new Thickness(0, 0, 0, 16),
                Children =
                {
                    Pane.Title(job.Title), Pane.Words(Wording.Where([job.Server], Model.Servers)), Pane.Line(job.Words, "", ago, ink: job.Failed ? "InkRed" : "InkText"),
                    new Note(job.LostReason ?? "", "InkRed"), new Note(string.IsNullOrEmpty(job.StoppedBy) ? "" : $"Stopped by {Wording.Who(job.StoppedBy)}"),
                    job.IsOver ? Pane.Acts(Pane.Act("Remove from the list", null, () => Forget(job))) : Pane.Acts(Pane.Act("Stop", null, () => Stop(job))),
                },
            },
            shown,
        ]);
    }

    private void Stop(Feature.BackgroundJob job) => Model.Attempt(async () => { if (Model.Client is not { } client) return; await client.StopBackgroundJob(job.Id); await Features.Refresh(["jobs"]); });
    private void Forget(Feature.BackgroundJob job) => Model.Attempt(async () => { if (Model.Client is not { } client) return; await client.ForgetBackgroundJob(job.Id); await Features.Refresh(["jobs"]); }, "Its output on the server is deleted, too");
}

/// <summary>The command of a job and what it prints, as it comes.</summary>
internal sealed partial class JobOutput : UserControl
{
    private const int Most = 160_000, Kept = 100_000;
    private readonly MainWindow main = MainWindow.Current;
    private readonly CancellationTokenSource stop = new();
    private readonly TextBlock words = new() { Style = Paint.Style("Code"), TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true, Text = "No output yet" };
    private readonly ScrollViewer scroller;
    private readonly Note trouble = new(ink: "InkAmber", above: 8);
    private long after;
    private bool isOver, read;

    public JobOutput(Feature.BackgroundJob job)
    {
        Job = job.Id;
        scroller = new ScrollViewer { MaxHeight = 260, MinHeight = 90, Padding = new Thickness(12, 9, 12, 10), Content = words };
        Content = new StackPanel
        {
            Children =
            {
                new TextBlock { Text = "Command", Style = Paint.Style("Label"), Margin = new Thickness(0, 0, 0, 5) },
                new TextBlock { Text = job.Command, Style = Paint.Style("Code"), TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true, Margin = new Thickness(0, 0, 0, 14) },
                new TextBlock { Text = "Output", Style = Paint.Style("Label"), Margin = new Thickness(0, 0, 0, 5) },
                new Border { Style = Paint.Style("FieldBox"), Padding = default, Child = scroller }, trouble,
            },
        };
        Follow();
    }

    public int Job { get; }
    public void Stop() => stop.Cancel();
    public void Show(Feature.BackgroundJob now) => isOver = now.IsOver;

    private async void Follow()
    {
        if (main.Model.IsDemo) { words.Text = "Reading 1200 products\nChecking pictures\nWriting 800 of 1200"; return; }
        while (!stop.IsCancellationRequested && !read)
        {
            try
            {
                if (main.Model.Client is not { } client) return;
                await foreach (var item in client.Stream("/api/app/jobs/stream", stop.Token, ("id", Job.ToString(CultureInfo.InvariantCulture)), ("after", after.ToString(CultureInfo.InvariantCulture))))
                {
                    trouble.Text = "";
                    if (item.Event == "chunk" && Json.Try(item.Data, FeatureJson.Default.JobChunk) is { } chunk && chunk.After > after) { after = chunk.After; Add(chunk.Text ?? ""); }
                    else if (item.Event == "offline") trouble.Text = $"{(Json.Try(item.Data, FeatureJson.Default.JobOffline)?.Message is { Length: > 0 } why ? why : "The server does not answer")}. It goes on by itself";
                    else if (item.Event == "done") { read = true; return; }
                }
            }
            catch (OperationCanceledException) { return; }
            catch (FleetError problem)
            {
                trouble.Text = problem.Message;
                if (problem.Status == 404 || isOver) return;
            }
            // A stream ends after a while although the job goes on.
            try { await Task.Delay(1500, stop.Token); } catch (OperationCanceledException) { return; }
        }
    }

    private void Add(string text)
    {
        // Who has scrolled up reads something there.
        var atEnd = scroller.VerticalOffset >= scroller.ScrollableHeight - 4;
        var all = after == 0 || words.Text == "No output yet" ? text : words.Text + text;
        words.Text = all.Length > Most ? all[^Kept..] : all;
        if (!atEnd) return;
        scroller.UpdateLayout();
        scroller.ChangeView(null, scroller.ScrollableHeight, null, true);
    }
}

internal sealed partial class NewJobForm : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly Action<int?> done;
    private readonly Sending status = new();
    private readonly Button start;
    private string server = "", name = "", command = "";

    public NewJobForm(Action<int?> done)
    {
        this.done = done;
        start = Pane.Act("Start job", null, Start, main.PrimaryStyle);
        Content = new StackPanel
        {
            Children =
            {
                Pane.Title("New background job"), Inputs.About("It goes on when this PC is off or the connection ends"),
                Pane.Field("Name", Fields.Text("", text => { name = text.Trim(); Check(); }, "Name", "Optional"), above: 14),
                Pane.Field("Run on", Inputs.Server("", chosen => { server = chosen; Check(); }, "Run on"), above: 14),
                Pane.Field("Command", Fields.Text("", text => { command = text.Trim(); Check(); }, "Command", "/srv/shop/import.sh --all", isCode: true, isLong: true), above: 14),
                Pane.Acts(start, Pane.Act("Cancel", null, () => done(null), "BareButton")), status,
            },
        };
        Check();
    }

    private void Check() { status.Forget(); start.IsEnabled = server.Length > 0 && command.Length > 0; }

    private async void Start()
    {
        int? made = null;
        if (await status.Send(this, async (client, yes) => { made = (await client.StartBackgroundJob(new(server, name, command, yes))).Id; await main.Model.Features.Refresh(["jobs"]); }, $"{Wording.Where([server], main.Model.Servers)}\n{command}")) done(made);
    }
}
