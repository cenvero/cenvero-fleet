// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Text;

namespace Fleet.App.Views;

/// <summary>What goes on and what was done, below the button in the title bar.</summary>
public sealed partial class JobsView : UserControl
{
    private const int Most = 12;
    private readonly MainWindow main;
    private readonly StackPanel list = new();
    private readonly StackPanel nothing = new() { Padding = new Thickness(28, 34, 28, 36), Spacing = 8 };

    public JobsView(MainWindow main)
    {
        this.main = main;
        Width = 420;
        nothing.Children.Add(new FontIcon { Glyph = "\uE9D5", FontSize = 28, Foreground = Paint.Brush("InkText3", ActualTheme) });
        nothing.Children.Add(new TextBlock { Text = "Nothing yet", Style = Paint.Style("Heading"), HorizontalAlignment = HorizontalAlignment.Center });
        nothing.Children.Add(new TextBlock { Text = "Restarts, updates and everything else you ask your servers to do shows up here.", Style = Paint.Style("Reading"), HorizontalTextAlignment = TextAlignment.Center });
        Content = new ScrollViewer { MaxHeight = 560, Content = new Grid { Children = { list, nothing } } };
        Loaded += (_, _) => { main.Model.Jobs.PropertyChanged += Changed; Show(); };
        Unloaded += (_, _) => main.Model.Jobs.PropertyChanged -= Changed;
    }

    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) => Show();

    /// <summary>The cards stay as they are opened; only what they say changes.</summary>
    private void Show()
    {
        List<JobRun> runs = [.. main.Model.Jobs.Runs.Take(Most)];
        nothing.Visibility = runs.Count == 0 ? Visibility.Visible : Visibility.Collapsed;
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
    private readonly Border outside = new() { Padding = new Thickness(18, 14, 14, 14), BorderBrush = Paint.Find("InkLine") };
    private readonly StateSign sign = new();
    private readonly TextBlock title = new() { Style = Paint.Style("Name") }, more = new() { Style = Paint.Style("Quiet"), FontSize = 12 };
    private readonly Button stop = new() { Content = "Stop", FontSize = 13, Padding = new Thickness(10, 3, 10, 4) };
    private readonly FontIcon arrow = new() { FontSize = 12 };
    private readonly Button toggle = new() { Style = Paint.Style("QuietButton") };
    private readonly ProgressBar bar = new() { Maximum = 1, Margin = new Thickness(32, 12, 4, 2) };
    private readonly StackPanel rows = new() { Spacing = 10, Margin = new Thickness(32, 12, 4, 2) };
    private bool isOpen, chosen;

    public JobCard(MainWindow main, JobRun run, bool isOpen)
    {
        (this.main, this.isOpen, Id) = (main, isOpen, run.Id);
        toggle.Content = arrow;
        toggle.Click += (_, _) => { (this.isOpen, chosen) = (!this.isOpen, true); Open(); };
        var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Children = { title, more } };
        var top = new Grid { ColumnSpacing = 12, ColumnDefinitions = { Column(0), Column(1), Column(0), Column(0) } };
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
        outside.BorderThickness = new Thickness(0, isFirst ? 0 : 1, 0, 0);
        outside.BorderBrush = Paint.Brush("InkLine", ActualTheme);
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
        var line = new Grid { ColumnSpacing = 12, ColumnDefinitions = { new ColumnDefinition { Width = new GridLength(92) }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } } };
        line.Children.Add(new TextBlock { Text = result.Server, Style = Paint.Style("Name"), FontSize = 13 });
        var words = new TextBlock { Text = result.Words, Style = Paint.Style(result.IsBad ? "ReadingAlarm" : "Reading"), FontSize = 13, FontWeight = FontWeights.Normal };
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
        details.Margin = new Thickness(104, 0, 0, 0);
        body.Children.Add(details);
    }
}
