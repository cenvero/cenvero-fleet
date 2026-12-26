// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Fleet.Core.Books;
using Microsoft.UI.Xaml.Media;

namespace Fleet.App.Views;

/// <summary>
/// A run of a playbook: what it waits for, every step on every server, and what
/// one of them came to. The same for Fleet's own playbooks and for those of Ansible.
/// </summary>
public sealed partial class RunView : UserControl, IDrawn
{
    /// <summary>What the names of the steps and a cell with words need. Where that is too much, the cells shrink to signs.</summary>
    private const int Title = 165, Word = 122, Tight = 101, Between = 6;
    private readonly MainWindow main = MainWindow.Current;
    private readonly PlaybookModel books;
    private readonly Dictionary<(int Task, string Server), (Button Cell, FontIcon Sign, TextBlock? Words)> cells = [];
    private readonly Dictionary<string, TextBlock> names = [];
    private (int Task, string Server)? looking;
    private string shape = "";
    private string? shownRun, server;
    private bool badServer;

    public RunView(PlaybookModel books)
    {
        this.books = books;
        InitializeComponent();
        SizeChanged += (_, _) =>
        {
            if (books.Run is not { } run) return;
            if (Fits(run) != wide || IsTight(run) != tight) Show(); else if (wide) Table.Width = ActualWidth;
        };
    }

    public void Redraw()
    {
        shape = "";
        Show();
    }

    public void Show()
    {
        if (books.Run is not { } run) { Visibility = Visibility.Collapsed; return; }
        Visibility = Visibility.Visible;
        if (run.Id != shownRun) (shownRun, looking) = (run.Id, null);
        var tasks = run.Tasks.ToList();
        ShowQuestions(run);
        Status.Text = tasks.Count == 0 && run.IsOver ? string.IsNullOrEmpty(run.Error) ? "It ended before its first step." : run.Error : Wording.Run(run, main.Model.Now);
        if (run.OnFail == "rollback" && run.State == "failed" && tasks.Any(t => t.Results.Any(r => r.Undo?.Status == "undone"))) Status.Text += " Fleet has taken back what it did where it failed.";

        // Built once; while a run goes on only the cells change.
        (wide, tight) = (Fits(run), IsTight(run));
        var now = $"{wide} {tight} {run.Id} {string.Join(',', tasks.Select(t => t.Id))}";
        if (now != shape) Build(run, tasks);
        shape = now;
        foreach (var name in run.Servers) if (names.TryGetValue(name, out var text)) text.Foreground = Paint.Brush(tasks.Exists(t => t.Results.Exists(r => r.Server == name && r.IsBad && !r.Ignored)) ? "InkRed" : "InkText");
        foreach (var task in tasks)
            foreach (var on in run.Servers)
            {
                var result = task.Results.Find(r => r.Server == on);
                // Ansible does not say when a task begins on a server, only when it begins at all.
                var status = result?.Undo?.Status == "undone" ? "undone" : result?.Status ?? (books.Engine == Engine.Ansible && !run.IsOver && task == tasks[^1] ? "running" : "none");
                Fill(cells[(task.Id, on)], status, task.Action, result, $"{task.Title} on {on}", looking == (task.Id, on));
            }
        ShowDetail(tasks);
    }

    private void ShowQuestions(Ansible.Run run)
    {
        Asking.Visibility = run.IsAsking ? Visibility.Visible : Visibility.Collapsed;
        if (run.Question is { } question)
        {
            QuestionText.Text = question.Text;
            var rest = run.Servers.Count - question.Servers.Count;
            QuestionMore.Text = $"It is about {string.Join(", ", question.Servers)}. {(rest > 0 ? rest == 1 ? "The other server waits for your answer." : $"The other {Wording.Spelled(rest).ToLowerInvariant()} servers wait for your answer." : "The playbook waits for your answer.")}";
        }
        Waiting.Visibility = run.State == "waiting" ? Visibility.Visible : Visibility.Collapsed;
        if (run.State == "waiting")
        {
            var with = run.Inputs.Count > 0 ? $" with {string.Join(", ", run.Inputs.Select(i => $"{i.Label} {i.Value}"))}" : run.Options.Count > 0 ? $" with {string.Join(' ', run.Options)}" : "";
            WaitingText.Text = $"{(string.IsNullOrEmpty(run.RequestedBy) ? "Someone" : Wording.Who(run.RequestedBy))} wants to {(run.Check ? "try" : "run")} it on {string.Join(", ", run.Servers)}{with}. If the playbook changes before that, the yes no longer counts.";
        }
    }

    // The table

    private bool wide = true, tight;
    private double Room(Ansible.Run run) => ActualWidth < 1 ? Word : (ActualWidth - Title) / Math.Max(1, run.Servers.Count) - Between;
    // What a trial says is longer.
    private bool Fits(Ansible.Run run) => Room(run) >= (run.Check ? Word : Tight);
    private bool IsTight(Ansible.Run run) => Fits(run) && Room(run) < Word;

    private void Build(Ansible.Run run, List<Ansible.PlayTask> tasks)
    {
        cells.Clear();
        names.Clear();
        Table.Children.Clear();
        Table.RowDefinitions.Clear();
        Table.ColumnDefinitions.Clear();
        // In a scroller nothing would hold the words back.
        Table.Width = wide && ActualWidth > 1 ? ActualWidth : double.NaN;
        if (tasks.Count == 0) return;
        Table.ColumnDefinitions.Add(new ColumnDefinition { Width = tight ? new GridLength(Title) : wide ? new GridLength(1.6, GridUnitType.Star) : new GridLength(230), MinWidth = Title });
        foreach (var _ in run.Servers) Table.ColumnDefinitions.Add(new ColumnDefinition { Width = wide ? new GridLength(1, GridUnitType.Star) : new GridLength(44), MinWidth = wide ? Tight : 0 });
        Table.RowDefinitions.Add(new RowDefinition { Height = new GridLength(wide ? 44 : 110) });
        for (var i = 0; i < run.Servers.Count; i++)
        {
            var name = names[run.Servers[i]] = new TextBlock { Text = run.Servers[i], Style = Paint.Style("Plain"), FontWeight = Microsoft.UI.Text.FontWeights.SemiBold, VerticalAlignment = VerticalAlignment.Bottom, Margin = new Thickness(tight ? 10 : wide ? 14 : 16, 0, wide ? 0 : -160, 12), TextTrimming = wide ? TextTrimming.CharacterEllipsis : TextTrimming.None };
            if (!wide) (name.RenderTransformOrigin, name.RenderTransform) = (new Windows.Foundation.Point(0, 1), new RotateTransform { Angle = -50 });
            Put(name, 0, i + 1);
        }
        for (var row = 0; row < tasks.Count; row++)
        {
            var task = tasks[row];
            Table.RowDefinitions.Add(new RowDefinition { MinHeight = 60 });
            var title = new TextBlock { Text = task.Title, Style = Paint.Style("Plain"), FontSize = 16, FontWeight = Microsoft.UI.Text.FontWeights.SemiBold, TextWrapping = TextWrapping.Wrap, MaxLines = 2, VerticalAlignment = VerticalAlignment.Center };
            Put(title, row + 1, 0);
            for (var i = 0; i < run.Servers.Count; i++)
            {
                var on = run.Servers[i];
                var sign = new FontIcon { FontSize = 15 };
                var words = wide ? new TextBlock { FontSize = tight ? 14 : 15, VerticalAlignment = VerticalAlignment.Center, TextTrimming = TextTrimming.CharacterEllipsis } : null;
                var line = new Grid { ColumnSpacing = tight ? 7 : 10, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { sign } };
                if (words is not null) { Grid.SetColumn(words, 1); line.Children.Add(words); }
                var cell = new Button { Content = line, Style = Paint.Style("QuietButton"), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Stretch, MinHeight = 48, Padding = tight ? new Thickness(10, 8, 0, 9) : new Thickness(14, 8, 8, 9) };
                cell.Click += (_, _) => { looking = (task.Id, on); Show(); };
                cells[(task.Id, on)] = (cell, sign, words);
                Put(cell, row + 1, i + 1);
            }
        }
    }

    private void Fill((Button Cell, FontIcon Sign, TextBlock? Words) cell, string status, string? kind, Ansible.TaskResult? result, string name, bool chosen)
    {
        var (sign, words, color) = status switch
        {
            "ok" => ("\uE73E", kind switch { "ask" => "Yes", "wait" => "Answers", _ => "As it was" }, "InkText3"),
            "changed" => ("\uE73E", books.Run?.Check == true ? "Would change" : "Changed", "InkSign"),
            "undone" => ("\uE7A7", "Taken back", "InkText2"),
            "skipped" => ("\uE738", "Skipped", "InkText3"),
            "failed" => ("\uE711", "Failed", "InkRed"),
            "unreachable" => ("\uF384", "No answer", "InkRed"),
            "running" => ("\uE712", books.Run?.IsAsking == true ? "Waits" : "Running", "InkAccent"),
            _ => ("", "", "InkText3"),
        };
        var brush = Paint.Brush(color);
        (cell.Sign.Glyph, cell.Sign.Foreground) = (sign, brush);
        if (cell.Words is { } text) (text.Text, text.Foreground) = (words, brush);
        cell.Cell.Background = Paint.Brush(chosen ? "Chosen" : "Field");
        if (!chosen) cell.Cell.Background.Opacity = 0;
        cell.Cell.IsEnabled = result is not null;
        ToolTipService.SetToolTip(cell.Cell, string.IsNullOrEmpty(result?.Message) ? null : result.Message);
        AutomationProperties.SetName(cell.Cell, $"{name}: {(words.Length > 0 ? words : "not yet")}{(string.IsNullOrEmpty(result?.Message) ? "" : $", {result.Message}")}");
    }

    private void Put(FrameworkElement item, int row, int column)
    {
        Grid.SetRow(item, row);
        Grid.SetColumn(item, column);
        Table.Children.Add(item);
    }

    // One step on one server

    private void ShowDetail(List<Ansible.PlayTask> tasks)
    {
        var spot = looking ?? tasks.SelectMany(t => t.Results.Where(r => r.IsBad && !r.Ignored).Select(r => ((int, string)?)(t.Id, r.Server))).FirstOrDefault();
        var task = tasks.Find(t => t.Id == spot?.Item1);
        var result = task?.Results.Find(r => r.Server == spot?.Item2);
        Detail.Visibility = result is null ? Visibility.Collapsed : Visibility.Visible;
        if (task is null || result is null) return;
        (server, badServer) = (result.Server, result.Status == "unreachable");
        DetailTitle.Text = result.IsBad ? $"{result.Server} failed at “{task.Title}”" : $"“{task.Title}” on {result.Server}";
        DetailText.Text = string.Join(" ", new[] { result.Hidden ? "The playbook keeps this result secret." : Whole(result.Message), Whole(BookWords.Undone(result.Undo)) }.Where(t => t.Length > 0));
        DetailText.Visibility = DetailText.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        ServerButton.Content = badServer ? "Try to reconnect" : $"Open {result.Server}";
        ServerButton.Style = Paint.Style(badServer ? "NeedAction" : "SoftButton");
        var said = string.Join('\n', new[] { result.Stdout, result.Stderr }.Where(t => !string.IsNullOrEmpty(t)));
        if (said != (string?)Said.Tag)
        {
            Said.Tag = said;
            Said.Children.Clear();
            if (said.Length > 0) Said.Children.Add(ServerMenu.Details(said));
            Said.Visibility = said.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        }
        DiffFrame.Visibility = string.IsNullOrEmpty(result.Diff) ? Visibility.Collapsed : Visibility.Visible;
        Diff.Children.Clear();
        foreach (var line in (result.Diff ?? "").TrimEnd('\n').Split('\n').Take(300))
        {
            var kind = line.StartsWith('+') && !line.StartsWith("+++", StringComparison.Ordinal) ? "InkGreen" : line.StartsWith('-') && !line.StartsWith("---", StringComparison.Ordinal) ? "InkRed" : null;
            Diff.Children.Add(new Border
            {
                Padding = new Thickness(22, 2, 22, 3), Background = kind is null ? null : new SolidColorBrush(Paint.Fade(Paint.Color(kind), 0.1)),
                Child = new TextBlock { Text = line, Style = Paint.Style("Code"), Foreground = Paint.Brush(kind ?? "InkText2"), TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true },
            });
        }
    }

    /// <summary>With a full stop, so that two of them can follow each other.</summary>
    private static string Whole(string? sentence) => string.IsNullOrEmpty(sentence) ? "" : sentence[^1] is '.' or '!' or '?' ? sentence : sentence + ".";

    private void GoOn(object sender, RoutedEventArgs args) => Answer(true);
    private void StopHere(object sender, RoutedEventArgs args) => Answer(false);
    private void Answer(bool yes) { if (books is BookModel own && own.Run is { } run) own.Answer(run, yes); }
    private void Approve(object sender, RoutedEventArgs args) => books.Decide(true);
    private void Reject(object sender, RoutedEventArgs args) => books.Decide(false);
    private void SeeActivity(object sender, RoutedEventArgs args) => main.Go("activity");

    private void OpenServer(object sender, RoutedEventArgs args)
    {
        if (server is not { } name) return;
        if (badServer) main.Model.Reconnect(name); else main.Open(name);
    }
}
