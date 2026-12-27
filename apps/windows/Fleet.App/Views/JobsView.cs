// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Text;

namespace Fleet.App.Views;

/// <summary>What goes on and what was done, above the bar at the lower edge.</summary>
public sealed partial class JobsView : UserControl, IDrawn
{
    private const int Most = 12;
    private readonly MainWindow main;
    private readonly StackPanel list = new();
    /// <summary>What goes on on the servers by itself. All about it is on its own page.</summary>
    private readonly StackPanel quiet = new() { Padding = new Thickness(18, 2, 12, 10) };
    private readonly StackPanel nothing = new() { Padding = new Thickness(24, 20, 24, 22), Spacing = 2 };

    public JobsView(MainWindow main)
    {
        this.main = main;
        Width = 460;
        nothing.Children.Add(new TextBlock { Text = "Nothing yet", Style = Paint.Style("RowName"), });
        nothing.Children.Add(new TextBlock { Text = "Restarts, updates and everything else you ask your servers to do shows up here", Style = Paint.Style("Reading")});
        Content = new ScrollViewer { MaxHeight = 560, Content = new StackPanel { Children = { quiet, list, nothing } } };
        Loaded += (_, _) => { main.Model.Jobs.PropertyChanged += Changed; main.Model.Features.PropertyChanged += Changed; Show(); };
        Unloaded += (_, _) => { main.Model.Jobs.PropertyChanged -= Changed; main.Model.Features.PropertyChanged -= Changed; };
    }

    private string shownQuiet = "";

    public void Redraw() { shownQuiet = ""; ShowQuiet(main.Model.Features.Running); }

    private void ShowQuiet(IReadOnlyList<Feature.BackgroundJob> running)
    {
        var now = string.Join('|', running.Select(j => $"{j.Id} {Wording.Span(main.Model.Now - j.Started)}"));
        quiet.Visibility = running.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        if (now == shownQuiet) return;
        shownQuiet = now;
        quiet.Children.Clear();
        quiet.Children.Add(new TextBlock { Text = "In the background", Style = Paint.Style("Label"), Margin = new Thickness(0, 12, 0, 4) });
        foreach (var job in running) quiet.Children.Add(Pane.Line(job.Title, job.Server, Wording.Span(main.Model.Now - job.Started), new StatusSign { State = JobState.Running }, go: () => { main.HideJobs(); main.Go("jobs"); }));
    }

    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) => Show();

    /// <summary>The cards stay as they are opened; only what they say changes.</summary>
    private void Show()
    {
        List<JobRun> runs = [.. main.Model.Jobs.Runs.Take(Most)];
        var running = main.Model.Features.Running;
        nothing.Visibility = runs.Count + running.Count == 0 ? Visibility.Visible : Visibility.Collapsed;
        ShowQuiet(running);
        var known = list.Children.OfType<JobCard>().ToDictionary(c => c.Id);
        if (!list.Children.OfType<JobCard>().Select(c => c.Id).SequenceEqual(runs.Select(r => r.Id)))
        {
            list.Children.Clear();
            // The newest is open; what is done closes when something new comes.
            foreach (var run in runs.Where(r => r.IsOver)) known.GetValueOrDefault(run.Id)?.Rest();
            foreach (var run in runs) list.Children.Add(known.GetValueOrDefault(run.Id) ?? new JobCard(main, run, isOpen: run == runs[0]));
        }
        foreach (var (card, run) in list.Children.OfType<JobCard>().Zip(runs)) card.Show(run, isFirst: run == runs[0]);
    }
}

/// <summary>One job: what it is, how far it is, and on request how it went on each server.</summary>
internal sealed partial class JobCard : UserControl
{
    private readonly MainWindow main;
    private readonly Border outside = new() { Padding = new Thickness(18, 10, 12, 10) };
    private readonly StatusSign sign = new();
    private readonly TextBlock title = new() { Style = Paint.Style("RowName"), FontSize = 14 }, more = new() { Style = Paint.Style("Quiet") };
    private readonly Button stop = new() { Content = "Stop", Style = Paint.Style("ChipButton") };
    private readonly FontIcon arrow = new() { FontSize = 12 };
    private readonly Button toggle = new() { Style = Paint.Style("QuietButton"), Padding = default, Width = 28, Height = 28, HorizontalContentAlignment = HorizontalAlignment.Center };
    private readonly ProgressBar bar = new() { Maximum = 1, Margin = new Thickness(21, 9, 8, 2) };
    private readonly StackPanel rows = new() { Spacing = 6, Margin = new Thickness(21, 9, 8, 4) };
    private bool isOpen, chosen;

    public JobCard(MainWindow main, JobRun run, bool isOpen)
    {
        (this.main, this.isOpen, Id) = (main, isOpen, run.Id);
        toggle.Content = arrow;
        toggle.Click += (_, _) => { (this.isOpen, chosen) = (!this.isOpen, true); Open(); };
        var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Children = { title, more } };
        var top = new Grid { ColumnSpacing = 9, ColumnDefinitions = { Column(0), Column(1), Column(0), Column(0) } };
        foreach (var (item, column) in new (FrameworkElement, int)[] { (sign, 0), (words, 1), (stop, 2), (toggle, 3) })
        {
            Grid.SetColumn(item, column);
            top.Children.Add(item);
        }
        outside.Child = new StackPanel { Children = { top, bar, rows } };
        Content = outside;
        Open();
    }

    public string Id { get; }

    /// <summary>Closes, unless the user has opened or closed it.</summary>
    public void Rest() { if (!chosen) { isOpen = false; Open(); } }

    private static ColumnDefinition Column(double stars) => new() { Width = stars > 0 ? new GridLength(stars, GridUnitType.Star) : GridLength.Auto };

    public void Show(JobRun run, bool isFirst)
    {
        outside.Padding = new Thickness(18, isFirst ? 14 : 9, 12, 9);
        sign.State = run.Sign;
        (title.Text, more.Text) = (run.Words, run.Where(main.Model.Now));
        stop.Visibility = run.CanStop ? Visibility.Visible : Visibility.Collapsed;
        stop.Tag ??= Once(run);
        (bar.Value, bar.Visibility) = (run.Progress, run.IsOver || run.Total == 1 ? Visibility.Collapsed : Visibility.Visible);
        for (var i = 0; i < run.Results.Count; i++)
        {
            if (i >= rows.Children.Count) rows.Children.Add(new ResultRow(main));
            ((ResultRow)rows.Children[i]).Show(run.Results[i]);
        }
    }

    private object Once(JobRun run)
    {
        stop.Click += (_, _) => main.Model.Jobs.Stop(run);
        return run;
    }

    private void Open()
    {
        rows.Visibility = isOpen ? Visibility.Visible : Visibility.Collapsed;
        arrow.Glyph = isOpen ? "\uE70E" : "\uE70D";
        AutomationProperties.SetName(toggle, isOpen ? "Hide the servers" : "Show the servers");
    }
}

/// <summary>How a job went on one server. What only an engineer wants to read is a click away.</summary>
internal sealed partial class ResultRow : UserControl
{
    private readonly MainWindow main;
    private readonly StackPanel body = new() { Spacing = 6 };
    private (string, string?) shown;

    public ResultRow(MainWindow main)
    {
        this.main = main;
        Content = body;
    }

    public void Show(JobResult result)
    {
        if (shown == (result.Words, result.Details) && body.Children.Count > 0) return;
        shown = (result.Words, result.Details);
        body.Children.Clear();
        var line = new Grid { ColumnSpacing = 12, ColumnDefinitions = { new ColumnDefinition { Width = new GridLength(112) }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } } };
        line.Children.Add(new TextBlock { Text = result.Server, Style = Paint.Style("Plain"), FontWeight = FontWeights.SemiBold });
        var words = new TextBlock { Text = result.Words, Style = Paint.Style(result.IsBad ? "ReadingAlarm" : "Reading") };
        Grid.SetColumn(words, 1);
        line.Children.Add(words);
        if (result.State == JobState.Approval)
        {
            var review = new HyperlinkButton { Content = "Review", Style = Paint.Style("LinkButton") };
            review.Click += (_, _) => { main.HideJobs(); main.Go("approvals"); };
            Grid.SetColumn(review, 2);
            line.Children.Add(review);
        }
        body.Children.Add(line);
        if (string.IsNullOrEmpty(result.Details)) return;
        var details = ServerMenu.Details(result.Details);
        details.Margin = new Thickness(112, 0, 0, 0);
        body.Children.Add(details);
    }
}
