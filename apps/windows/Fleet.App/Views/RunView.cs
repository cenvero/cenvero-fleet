// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Fleet.Core.Books;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Shapes;

namespace Fleet.App.Views;

/// <summary>
/// A run of a playbook as a table: its steps from top to bottom, its servers from left to right, so
/// that one sees at once where it stopped. The same for Fleet's own playbooks and those of Ansible.
/// </summary>
public sealed partial class RunView : UserControl, IDrawn
{
    private const double Wide = 88;
    private readonly MainWindow main = MainWindow.Current;
    private readonly PlaybookModel books;
    private readonly StackPanel top = new();
    private readonly Sheet sheet = new() { Called = "Steps" };
    private readonly Border below = new() { BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 1, 0, 0), Visibility = Visibility.Collapsed };
    /// <summary>The step and the server that are looked at.</summary>
    private string? shownRun, step, server;
    private string shownTop = "", shownColumns = "", shownBelow = "";
    private bool isChosen;

    public RunView(PlaybookModel books)
    {
        this.books = books;
        sheet.Picks += () => { (step, isChosen) = (sheet.Picked, true); Show(); };
        Grid.SetRow(sheet, 1);
        Grid.SetRow(below, 2);
        Content = new Grid { RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition(), new RowDefinition { Height = GridLength.Auto } }, Children = { top, sheet, below } };
    }

    /// <summary>Takes the focus into the steps.</summary>
    public bool Land() => sheet.Enter();

    private bool IsAnsible => books.Engine == Engine.Ansible;
    private RunMark Mark(Ansible.Run run, Ansible.PlayTask task, string on) => RunMarks.Of(run, task, task.Results.Find(r => r.Server == on), IsAnsible);

    public void Redraw()
    {
        (shownTop, shownColumns, shownBelow) = ("", "", "");
        below.BorderBrush = Paint.Brush("Line");
        Show();
    }

    public void Show()
    {
        if (books.Run is not { } run) return;
        if (run.Id != shownRun) (shownRun, step, server, isChosen) = (run.Id, null, null, false);
        var tasks = run.Tasks.ToList();
        ShowTop(run, tasks);
        var isWide = run.Servers.Count is > 1 and <= RunMarks.Most;
        var columns = $"{isWide} {string.Join(',', run.Servers)}";
        if (columns != shownColumns)
        {
            shownColumns = columns;
            sheet.Columns = isWide ? new([new("step", "Step", 150, 1, sorts: false), .. run.Servers.Select(s => new Column(s, s, Wide, sorts: false, center: true, help: Wording.Where([s], main.Model.Servers)))])
                : run.Servers.Count == 1 ? new(new("step", "Step", 180, 1, sorts: false), new("state", "State", 170, sorts: false), new("time", "Time", 80, right: true, sorts: false))
                : new(new("step", "Step", 180, 1, sorts: false), new("servers", "Servers", 280, sorts: false));
        }
        // What went wrong is what one wants to see first, as long as nobody has picked something.
        if (!isChosen && RunMarks.First(run, IsAnsible) is { } bad) (step, server) = ($"{bad.Task}", bad.Server);
        sheet.Show([.. tasks.Select(t => Row(run, t, isWide))]);
        sheet.Picked = step;
        ShowBelow();
    }

    // Above the table: what it waits for, how it went, and what the signs mean

    private void ShowTop(Ansible.Run run, List<Ansible.PlayTask> tasks)
    {
        var marks = tasks.SelectMany(t => run.Servers.Select(s => Mark(run, t, s))).Distinct().Order().ToList();
        var story = tasks.Count == 0 && run.IsOver ? string.IsNullOrEmpty(run.Error) ? "It ended before its first step" : run.Error : Wording.Run(run, main.Model.Now);
        if (run is { OnFail: "rollback", State: "failed" } && marks.Contains(RunMark.Back)) story += " What had been done was taken back.";
        var now = $"{run.Id} {run.State} {run.Question?.Id} {story} {string.Join(',', marks)}";
        if (now == shownTop) return;
        shownTop = now;
        top.Children.Clear();
        if (run is { IsAsking: true, Question: { } question } && books is BookModel own)
        {
            var rest = run.Servers.Count - question.Servers.Count;
            top.Children.Add(Bars.Banner(question.Text, $"It is about {Wording.Where(question.Servers, main.Model.Servers)}{(rest > 0 ? rest == 1 ? ". The other server waits for your answer" : $". The other {Wording.Spelled(rest).ToLowerInvariant()} servers wait for your answer" : "")}",
                Pane.Act("Stop here", null, () => own.Answer(run, false)), Pane.Act("Go on", null, () => own.Answer(run, true), "AccentButton")));
        }
        if (run.State == "waiting")
        {
            var with = run.Inputs.Count > 0 ? $" with {string.Join(", ", run.Inputs.Select(i => $"{i.Label} {i.Value}"))}" : run.Options.Count > 0 ? $" with {string.Join(' ', run.Options)}" : "";
            var who = Wording.Who(run.RequestedBy);
            top.Children.Add(Bars.Banner($"{char.ToUpperInvariant(who[0])}{who[1..]} wants to {(run.Check ? "try" : "run")} it on {Wording.Where(run.Servers, main.Model.Servers)}{with}", "If the playbook changes before that, the yes no longer counts",
                Pane.Act("Reject", null, () => books.Decide(false)), Pane.Act("Approve", null, () => books.Decide(true), "AccentButton")));
        }
        top.Children.Add(new TextBlock { Text = story, Style = Paint.Style("Section"), TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true, Margin = new Thickness(32, 13, 32, 8) });
        if (run.Servers.Count == 1 || marks.Count == 0) return;
        var legend = new FlowPanel { Gap = 16, Margin = new Thickness(32, 0, 32, 8) };
        foreach (var mark in marks) legend.Children.Add(Named(mark, mark.Words(run.Check), 13));
        top.Children.Add(legend);
    }

    private static StackPanel Named(RunMark mark, string words, double size = 14) => new() { Orientation = Orientation.Horizontal, Spacing = 7, VerticalAlignment = VerticalAlignment.Center, Children = { Sign(mark), new TextBlock { Text = words, Style = Paint.Style("Plain"), FontSize = size, Foreground = Paint.Brush(mark == RunMark.Failed ? "InkRed" : "InkText2"), VerticalAlignment = VerticalAlignment.Center } } };

    private static FrameworkElement Sign(RunMark mark)
    {
        FrameworkElement sign = mark switch
        {
            RunMark.Failed => new StatusSign { Health = Health.Offline },
            RunMark.Allowed or RunMark.Asking => new StatusSign { Health = Health.Attention },
            RunMark.Running => new StatusSign { State = JobState.Running },
            RunMark.Changed => new StatusSign { State = JobState.Done },
            RunMark.Same => new StatusSign { Health = Health.Ok },
            RunMark.Waiting => new StatusSign { State = JobState.Pending },
            RunMark.Back => new FontIcon { Glyph = "\uE7A7", FontSize = 11, Width = 12, Height = 12, Foreground = Paint.Brush("InkText2") },
            _ => new Grid { Width = 12, Height = 12, Children = { new Rectangle { Width = 8, Height = 1.5, RadiusX = 0.7, RadiusY = 0.7, Fill = Paint.Brush("InkText3"), VerticalAlignment = VerticalAlignment.Center } } },
        };
        (sign.HorizontalAlignment, sign.VerticalAlignment) = (HorizontalAlignment.Center, VerticalAlignment.Center);
        return sign;
    }

    // The table

    private SheetRow Row(Ansible.Run run, Ansible.PlayTask task, bool isWide)
    {
        List<RunMark> marks = [.. run.Servers.Select(s => Mark(run, task, s))];
        var time = run.Servers.Count == 1 ? task.Results.Find(r => r.Server == run.Servers[0])?.DurationMs : null;
        var spoken = string.Join(", ", run.Servers.Zip(marks).GroupBy(p => p.Second).Select(g => $"{g.Key.Words(run.Check).ToLowerInvariant()} on {string.Join(" and ", g.Select(p => p.First))}"));
        return new($"{task.Id}", $"{task.Title} {string.Join(',', marks)} {time} {(isWide && step == $"{task.Id}" ? server : "")}", $"{task.Title}: {spoken}", () =>
        {
            var name = Cell.Text(task.Title, "InkText");
            if (isWide) return [name, .. run.Servers.Zip(marks).Select(p => Spot(run, task, p.First, p.Second))];
            if (run.Servers.Count == 1) return [name, Named(marks[0], marks[0].Words(run.Check)), Cell.Text(time is { } ms ? Wording.Took(ms) : "", "InkText3", right: true)];
            var counts = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 14, VerticalAlignment = VerticalAlignment.Center };
            foreach (var same in marks.GroupBy(m => m).OrderBy(g => g.Key))
            {
                var count = Named(same.Key, $"{same.Count()}");
                ToolTipService.SetToolTip(count, $"{same.Key.Words(run.Check)}: {same.Count()}");
                counts.Children.Add(count);
            }
            return [name, counts];
        });
    }

    private Button Spot(Ansible.Run run, Ansible.PlayTask task, string on, RunMark mark)
    {
        var words = $"{task.Title} on {on}: {mark.Words(run.Check)}";
        var isIt = step == $"{task.Id}" && server == on;
        var spot = new Button { Style = Paint.Style("QuietButton"), Padding = default, Height = 27, HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Center, VerticalContentAlignment = VerticalAlignment.Center, IsTabStop = false, Content = Sign(mark) };
        if (isIt) spot.Background = Paint.Brush("Track");
        ToolTipService.SetToolTip(spot, words);
        AutomationProperties.SetName(spot, words);
        spot.Click += (_, _) => { (step, server, isChosen) = ($"{task.Id}", on, true); Show(); };
        return spot;
    }

    // The step that is picked, on one server

    /// <summary>The list of the servers there, when there are several.</summary>
    private ComboBox? others;

    private void ShowBelow()
    {
        var run = books.Run;
        var task = run?.Tasks.FirstOrDefault(t => $"{t.Id}" == step);
        // Those that need a look come first.
        List<string> there = run is null || task is null ? [] : [.. run.Servers.Where(s => task.Results.Exists(r => r.Server == s)).OrderBy(s => Mark(run, task, s))];
        var on = server is { } wanted && there.Contains(wanted) ? wanted : there.FirstOrDefault();
        var result = task?.Results.Find(r => r.Server == on);
        below.Visibility = result is null ? Visibility.Collapsed : Visibility.Visible;
        if (run is null || task is null || result is null || on is null) { shownBelow = ""; return; }
        var now = $"{run.Id} {task.Id} {on} {result.Status} {result.Message} {result.Undo?.Status} {result.Stdout?.Length} {result.Stderr?.Length} {result.Diff?.Length} {there.Count}";
        // A run that goes on does not take the list away from somebody who is choosing in it.
        if (now == shownBelow || others is { IsLoaded: true, IsDropDownOpen: true }) return;
        (shownBelow, others) = (now, null);
        var all = new StackPanel { Spacing = 8, Padding = new Thickness(32, 13, 32, 16) };
        var title = new TextBlock { Text = $"{task.Title}, {Wording.Where([on], main.Model.Servers)}", Style = Paint.Style("Section"), VerticalAlignment = VerticalAlignment.Center };
        if (there.Count > 1)
        {
            others = Fields.List([.. there.Select(s => new OfferChoice { Id = s, Title = Wording.Where([s], main.Model.Servers) })], on, id => { (server, isChosen) = (id, true); Show(); }, "Server");
            others.DropDownClosed += (_, _) => ShowBelow();
            Grid.SetColumn(others, 1);
            all.Children.Add(new Grid { ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { title, others } });
        }
        else all.Children.Add(title);
        if (result.Hidden) all.Children.Add(Pane.Words("The playbook keeps this result secret"));
        else
        {
            if (!string.IsNullOrEmpty(result.Message)) all.Children.Add(Pane.Words(result.Message, "InkText"));
            if (BookWords.Undone(result.Undo) is { } undone) all.Children.Add(Pane.Words(undone, result.Undo?.Status == "failed" ? "InkRed" : "InkText2"));
            if (!string.IsNullOrEmpty(result.Diff)) all.Children.Add(Diff(result.Diff));
            var said = string.Join('\n', new[] { result.Stdout, result.Stderr }.Where(t => !string.IsNullOrEmpty(t)));
            if (said.Length > 0) all.Children.Add(ServerMenu.Details(said));
        }
        var acts = Pane.Acts(result.Status == "unreachable" ? Pane.Act("Reconnect", null, () => main.Model.Reconnect(on)) : null, Pane.Act($"Open {on}", null, () => main.Open(on)), Pane.Act("Activity", null, () => main.Go("activity"), "BareButton"));
        acts.Margin = new Thickness(0, 4, 0, 0);
        all.Children.Add(acts);
        below.Child = new ScrollViewer { MaxHeight = 250, Style = Paint.Style("PageScroller"), Content = all };
    }

    /// <summary>What a file was and is now: what goes in red, what comes in the color of the text.</summary>
    private static Border Diff(string text)
    {
        var lines = new StackPanel { Padding = new Thickness(0, 6, 0, 6) };
        foreach (var line in text.TrimEnd('\n').Split('\n').Take(300))
        {
            var (comes, goes) = (line.StartsWith('+') && !line.StartsWith("+++", StringComparison.Ordinal), line.StartsWith('-') && !line.StartsWith("---", StringComparison.Ordinal));
            lines.Children.Add(new Border { Padding = new Thickness(12, 1, 12, 1), Background = goes ? new SolidColorBrush(Paint.Color("InkRed").Fade(0.09)) : comes ? Paint.Brush("Field") : null, Child = Pane.Code(line, goes ? "InkRed" : comes ? "InkText" : "InkText3") });
        }
        return new Border { BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(1), CornerRadius = new CornerRadius(8), Child = lines };
    }
}
