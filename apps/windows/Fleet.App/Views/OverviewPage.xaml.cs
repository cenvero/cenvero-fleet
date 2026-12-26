// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>The first page: how things are in one sentence, the fleet as a tree, what needs somebody, and all servers. Beside it what happened since somebody last looked.</summary>
public sealed partial class OverviewPage : UserControl, IPlace, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly OverviewDetails news = new();
    private readonly ServerDetails picked = new();
    private readonly Grid beside = new();
    private readonly TextBlock hello = new() { Style = Paint.Style("Sentence"), FontSize = 22, LineHeight = 28, TextWrapping = TextWrapping.Wrap }, more = new() { Style = Paint.Style("Reading") };
    private readonly FleetTree tree = new() { Margin = new Thickness(0, 2, 0, 0) };
    private readonly StackPanel problems = new() { ChildrenTransitions = [new Microsoft.UI.Xaml.Media.Animation.AddDeleteThemeTransition(), new Microsoft.UI.Xaml.Media.Animation.RepositionThemeTransition()] };
    private readonly Dictionary<string, (string Print, Grid Row)> rows = [];
    private readonly SectionTitle attention = new() { Title = "Needs attention", Margin = new Thickness(20, 12, 20, 12) }, servers = new() { Title = "All servers", Margin = new Thickness(20, 12, 20, 6) };

    public OverviewPage()
    {
        InitializeComponent();
        beside.Children.Add(news);
        beside.Children.Add(picked);
        Table.Above = new StackPanel { Children = { new StackPanel { Padding = new Thickness(20, 17, 20, 0), Children = { hello, more } }, tree, attention, problems, servers } };
        AutomationProperties.SetHeadingLevel(hello, Microsoft.UI.Xaml.Automation.Peers.AutomationHeadingLevel.Level2);
        AutomationProperties.SetLiveSetting(hello, Microsoft.UI.Xaml.Automation.Peers.AutomationLiveSetting.Polite);
    }

    public FrameworkElement Details => beside;
    public bool Land() => Table.Land() || tree.Stop?.Focus(FocusState.Programmatic) == true;

    public void Redraw()
    {
        rows.Clear();
        problems.Children.Clear();
        Show();
    }

    public void Come(object? what, bool isNew)
    {
        main.Model.PropertyChanged += Changed;
        main.Model.Jobs.PropertyChanged += JobsChanged;
        main.Model.Features.PropertyChanged += FeaturesChanged;
        (Table.Rests, tree.Rests) = (false, false);
        Show();
    }

    public void Leave()
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Jobs.PropertyChanged -= JobsChanged;
        main.Model.Features.PropertyChanged -= FeaturesChanged;
        (Table.Rests, tree.Rests) = (true, true);
    }

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        if (args.PropertyName is nameof(AppModel.Servers) or nameof(AppModel.Insights) or nameof(AppModel.Approvals) or nameof(AppModel.Past) or nameof(AppModel.Looked) or nameof(AppModel.Online)) Show();
        if (args.PropertyName is nameof(AppModel.Marked)) { tree.Show(); ShowBeside(); }
    }

    private void FeaturesChanged(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName is "glance" or "now" or "tunnels" or "schedules") ShowBeside(); }
    private void JobsChanged(object? sender, PropertyChangedEventArgs args) => Show();
    private void AddServer(object sender, RoutedEventArgs args) => main.AddServer();

    private void Show()
    {
        var model = main.Model;
        var none = model.Servers.Count == 0;
        (Table.Visibility, First.Visibility) = none ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        if (none) { ShowBeside(); return; }
        (hello.Text, more.Text) = model.Headline;
        more.Visibility = more.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        tree.Show();
        ShowProblems();
        servers.More = $"{model.Servers.Count}";
        Table.Show(model.Servers, inGroups: true);
        ShowBeside();
    }

    private void ShowBeside()
    {
        var isPicked = main.Model.Marked.Count > 0;
        (news.Visibility, picked.Visibility) = isPicked ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        if (isPicked) picked.Show(); else news.Show();
    }

    // What needs somebody

    private void ShowProblems()
    {
        var model = main.Model;
        var all = model.Problems;
        List<Insight> general = [.. model.Insights.Where(i => i.Server.Length == 0)];
        attention.Visibility = all.Count + general.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        attention.More = $"{all.Count + general.Count}";
        servers.Margin = new Thickness(20, all.Count + general.Count > 0 ? 18 : 12, 20, 6);
        // Each line stays as long as it says the same: what is new comes in, what is solved goes, the others move up.
        List<(string Key, string Print, Func<Grid> Make)> wanted =
        [
            .. all.Select(p => (p.Insight.Id + p.Name, $"{p.Text}|{p.Why}|{p.Since}|{string.Join(',', p.Insight.Steps)}", (Func<Grid>)(() => Row(p)))),
            .. general.Select(i => (i.Id, $"{i.Title}|{i.Detail}|{string.Join(',', i.Steps)}", (Func<Grid>)(() => Row("Fleet", new StatusSign { State = JobState.Approval }, i.Title, i.Detail, "", Pane.Steps(main, i), null, "")))),
        ];
        foreach (var gone in rows.Keys.Except(wanted.Select(w => w.Key)).ToList())
        {
            problems.Children.Remove(rows[gone].Row);
            rows.Remove(gone);
        }
        foreach (var (at, (key, print, make)) in wanted.Index())
        {
            if (rows.TryGetValue(key, out var old) && old.Print == print && problems.Children.IndexOf(old.Row) == at) continue;
            if (old.Row is not null) problems.Children.Remove(old.Row);
            var row = old.Print == print ? old.Row! : make();
            rows[key] = (print, row);
            problems.Children.Insert(at, row);
        }
    }

    private Grid Row(Problem problem)
    {
        var steps = problem.Servers.Count == 1 ? Pane.Steps(main, problem.Insight) : new StackPanel { Children = { Pane.Act("Reconnect all", null, () => { foreach (var name in problem.Servers) main.Model.Reconnect(name); }) } };
        return Row(problem.Name, new StatusSign { Health = problem.IsLost ? Health.Offline : Health.Attention }, problem.Text, problem.Why, problem.Since, steps, () => { if (problem.Servers is [var one]) main.Open(one); else main.Go("servers:problems"); }, Advice.Of(problem.Insight.Kind) is { } advice ? $"{advice.Means} {advice.Helps}" : "");
    }

    /// <summary>Which, what and why, since when, and what helps.</summary>
    private static Grid Row(string name, StatusSign sign, string text, string why, string since, StackPanel steps, Action? open, string matters)
    {
        FrameworkElement who = new TextBlock { Text = name, Style = Paint.Style("RowName"), VerticalAlignment = VerticalAlignment.Center };
        if (open is not null)
        {
            var link = new Button { Content = who, Style = Paint.Style("QuietButton"), Padding = new Thickness(6, 2, 6, 3), Margin = new Thickness(-6, 0, -6, 0) };
            AutomationProperties.SetName(link, $"Open {name}");
            link.Click += (_, _) => open();
            who = link;
        }
        var what = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Children = { new TextBlock { Text = text, Style = Paint.Style("Plain") } } };
        if (why.Length > 0) what.Children.Add(Pane.Rich(new TextBlock { Style = Paint.Style("Plain"), Foreground = Paint.Brush("InkText3") }, why));
        // The cause first, then what it means and what helps.
        ToolTipService.SetToolTip(what, string.Join("\n\n", new[] { why, matters }.Where(t => t.Length > 0)) is { Length: > 0 } help ? help : null);
        var when = new TextBlock { Text = since, Style = Paint.Style("Plain"), Foreground = Paint.Brush("InkText3"), VerticalAlignment = VerticalAlignment.Center };
        steps.VerticalAlignment = VerticalAlignment.Center;
        var row = new Grid
        {
            MinHeight = 52, ColumnSpacing = 9, Padding = new Thickness(20, 6, 20, 6), BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 1, 0, 0),
            ColumnDefinitions = { new ColumnDefinition { Width = new GridLength(12) }, new ColumnDefinition { Width = new GridLength(110) }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition { Width = GridLength.Auto } },
        };
        foreach (var (column, item) in new FrameworkElement[] { sign, who, what, when, steps }.Index())
        {
            Grid.SetColumn(item, column);
            row.Children.Add(item);
        }
        (what.Margin, when.Margin, steps.Margin) = (new Thickness(9, 0, 12, 0), new Thickness(0, 0, 24, 0), new Thickness(0, 0, steps.Children.Count > 1 ? -8 : 0, 0));
        // In a narrow window the words need the room more than the time and the second way to help do.
        row.SizeChanged += (_, args) =>
        {
            when.Visibility = args.NewSize.Width < 760 ? Visibility.Collapsed : Visibility.Visible;
            if (steps.Children.Count > 1) steps.Children[1].Visibility = args.NewSize.Width < 600 ? Visibility.Collapsed : Visibility.Visible;
        };
        AutomationProperties.SetName(row, $"{name}: {text}. {why}");
        AutomationProperties.SetHelpText(row, matters);
        return row;
    }
}
