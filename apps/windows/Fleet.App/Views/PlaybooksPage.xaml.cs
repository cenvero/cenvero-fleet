// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Microsoft.UI.Xaml.Navigation;
using Fleet.App.Controls;
using Microsoft.Windows.Storage.Pickers;

namespace Fleet.App.Views;

/// <summary>The user's playbooks, and every task of a run on every server.</summary>
public sealed partial class PlaybooksPage : Page
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly PlaybookModel books;
    private (int Task, string Server)? looking;
    private string? shownRun, server;
    private bool badServer;

    public PlaybooksPage()
    {
        books = main.Model.Playbooks;
        InitializeComponent();
        Picker.Chosen += books.Aim;
        Matrix.Chosen += (task, on) => { looking = (task, on); Show(); };
        // The library goes below where there is little room.
        SizeChanged += (_, args) => Main.ColumnDefinitions[1].Width = new GridLength(args.NewSize.Width < 900 ? 200 : 248);
    }

    protected override void OnNavigatedTo(NavigationEventArgs args)
    {
        books.PropertyChanged += Changed;
        main.Model.PropertyChanged += Changed;
        Root.IsOn = books.AsRoot;
        Show();
        // Installed or changed outside of the app, or servers were added.
        if (main.Model.Client is not null && main.Model.Has("ansible")) main.Model.Attempt(() => books.Refresh(["ansible.status"]));
    }

    protected override void OnNavigatedFrom(NavigationEventArgs args)
    {
        books.PropertyChanged -= Changed;
        main.Model.PropertyChanged -= Changed;
    }

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        if (sender == books || args.PropertyName is nameof(AppModel.Hello)) Show();
    }

    private void Show()
    {
        var known = main.Model.Has("ansible");
        var status = main.Model.IsDemo ? null : books.Status;
        var empty = !books.Library.Playbooks.Any();
        var usable = known && status is null or { Ready: true } && !empty;
        (Main.Visibility, Buttons.Visibility, Before.Visibility) = usable ? (Visibility.Visible, Visibility.Visible, Visibility.Collapsed) : (Visibility.Collapsed, Visibility.Collapsed, Visibility.Visible);
        if (usable) { ShowPlaybook(); return; }

        if (!known) Header.Say(("Playbooks need a newer Fleet", "Update the Fleet controller on this PC, and they show up here."));
        else if (status is { Supported: false }) Header.Say(("Playbooks don’t run on Windows", "Ansible, which does the work, needs Linux or a Mac."));
        else if (status is { Ready: false }) Header.Say(("Playbooks need Ansible", "Fleet brings the servers, the connection and your rules. Ansible does the work."));
        else Header.Say(("Bring your playbooks", "Choose the folder they are in. They stay where they are, and as they are."));
        Before.Visibility = known ? Visibility.Visible : Visibility.Collapsed;
        Instead.Visibility = status is { Supported: false } ? Visibility.Visible : Visibility.Collapsed;
        ShowChecks(status is { Ready: false, Supported: true } ? status : null);
        ChooseFolder.Visibility = known && status is null or { Ready: true } ? Visibility.Visible : Visibility.Collapsed;
    }

    /// <summary>What is missing before a playbook can run.</summary>
    private void ShowChecks(Ansible.Status? status)
    {
        Checks.Children.Clear();
        var installing = status?.Install.State == "running";
        (Installing.Visibility, Checks.Visibility) = installing ? (Visibility.Visible, Visibility.Collapsed) : (Visibility.Collapsed, status is null ? Visibility.Collapsed : Visibility.Visible);
        Offer.Visibility = status is { Supported: true, Installable: true } && !installing ? Visibility.Visible : Visibility.Collapsed;
        if (status is null) return;
        if (installing)
        {
            // About as many lines as the installation prints.
            InstallBar.Value = Math.Min(0.96, status.Install.Log.Count / 34.0);
            InstallDetails.Children.Clear();
            if (status.Install.Log.Count > 0) InstallDetails.Children.Add(ServerMenu.Details(string.Join('\n', status.Install.Log)));
            return;
        }
        foreach (var check in status.Checks)
        {
            var (title, more) = check.Words(status.Installable);
            Checks.Children.Add(Line(check.Ok ? "\uE930" : "\uEA3A", check.Ok ? "GlowGreen" : "GlowText3", title, more));
        }
        if (status.Install.Error is { Length: > 0 } error) Checks.Children.Add(Line("\uEA39", "GlowRed", "The installation did not work", error));
    }

    private static Grid Line(string sign, string color, string text, string? more)
    {
        var words = new StackPanel { Spacing = 2 };
        words.Children.Add(new TextBlock { Text = text, Style = Paint.Style("GlowReading"), Foreground = Paint.Brush("GlowText"), TextWrapping = TextWrapping.Wrap });
        if (!string.IsNullOrEmpty(more)) words.Children.Add(new TextBlock { Text = more, Style = Paint.Style("GlowReading"), FontSize = 13, TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true });
        var line = new Grid { ColumnSpacing = 14, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() } };
        line.Children.Add(new FontIcon { Glyph = sign, FontSize = 16, Foreground = Paint.Brush(color), VerticalAlignment = VerticalAlignment.Top, Margin = new Thickness(0, 2, 0, 0) });
        Grid.SetColumn(words, 1);
        line.Children.Add(words);
        return line;
    }

    private void ShowPlaybook()
    {
        var run = books.Run;
        if (run?.Id != shownRun) (shownRun, looking) = (run?.Id, null);
        Header.Say((books.Playbook?.Name ?? "", Wording.Run(run, main.Model.Now)));

        var running = run?.State == "running";
        StopButton.Visibility = running ? Visibility.Visible : Visibility.Collapsed;
        TryButton.Visibility = RunButton.Visibility = running ? Visibility.Collapsed : Visibility.Visible;
        TryButton.IsEnabled = RunButton.IsEnabled = books.Targets.Count > 0;
        Picker.Now = books.Targets;
        List<string> hosts = [.. (books.Playbook?.Plays ?? []).Select(p => p.Hosts).Where(h => h.Length > 0).Distinct().Order(StringComparer.Ordinal)];
        Hosts.Text = hosts.Count > 0 ? $"It is written for {string.Join(", ", hosts)}" : "";

        Waiting.Visibility = run?.State == "waiting" ? Visibility.Visible : Visibility.Collapsed;
        if (run is not null) WaitingText.Text = $"{(string.IsNullOrEmpty(run.RequestedBy) ? "Someone" : run.RequestedBy)} wants to {(run.Check ? "try" : "run")} it on {string.Join(", ", run.Servers)}{(run.Options.Count > 0 ? $" with {string.Join(' ', run.Options)}" : "")}. If the playbook changes before that, the yes no longer counts.";

        var tasks = run?.Tasks.ToList() ?? [];
        (Matrix.Visibility, Never.Visibility) = tasks.Count > 0 ? (Visibility.Visible, Visibility.Collapsed) : (Visibility.Collapsed, Visibility.Visible);
        (NeverTitle.Text, NeverText.Text) = run switch
        {
            null => ("Not run yet", "Try it without changes first. You see what it would do on every server."),
            { State: "running" } => ("Starting", "The first task shows up here in a moment."),
            { State: "waiting" } => ("Nothing has run yet", "It starts when somebody approves it."),
            _ => ("No task ran", string.IsNullOrEmpty(run.Error) ? "Ansible ended before its first task." : run.Error),
        };
        if (run is not null && tasks.Count > 0) Matrix.Show(run, tasks, looking);
        ShowDetail(tasks);
        ShowLibrary();
    }

    private void ShowDetail(List<Ansible.PlayTask> tasks)
    {
        var spot = looking ?? tasks.SelectMany(t => t.Results.Where(r => r.IsBad && !r.Ignored).Select(r => ((int, string)?)(t.Id, r.Server))).FirstOrDefault();
        var task = tasks.Find(t => t.Id == spot?.Item1);
        var result = task?.Results.Find(r => r.Server == spot?.Item2);
        Detail.Visibility = result is null ? Visibility.Collapsed : Visibility.Visible;
        if (task is null || result is null) return;
        (server, badServer) = (result.Server, result.Status == "unreachable");
        DetailTitle.Text = result.IsBad ? $"{result.Server} failed at “{task.Title}”" : $"“{task.Title}” on {result.Server}";
        DetailTitle.Style = Paint.Style(result.IsBad ? "AlarmTitle" : "Title");
        DetailText.Text = result.Hidden ? "The playbook keeps this result secret." : result.Message ?? "";
        DetailText.Visibility = DetailText.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        ServerButton.Content = badServer ? "Try to reconnect" : $"Open {result.Server}";
        ServerButton.Style = Paint.Style(badServer ? "AccentButtonStyle" : "DefaultButtonStyle");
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
            var kind = line.StartsWith('+') && !line.StartsWith("+++", StringComparison.Ordinal) ? "GlowGreen" : line.StartsWith('-') && !line.StartsWith("---", StringComparison.Ordinal) ? "GlowRed" : null;
            Diff.Children.Add(new Border
            {
                Padding = new Thickness(16, 2, 16, 2),
                Background = kind is null ? null : new Microsoft.UI.Xaml.Media.SolidColorBrush(Paint.Fade(Paint.Color(kind), 0.1)),
                Child = new TextBlock { Text = line, Style = Paint.Style("GlowCode"), Foreground = Paint.Brush(kind ?? "GlowText2"), TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true },
            });
        }
    }

    private void ShowLibrary()
    {
        Books.Children.Clear();
        foreach (var folder in books.Library.Folders)
        {
            var name = new TextBlock { Text = folder.Name, Style = Paint.Style("Heading"), Margin = new Thickness(12, 4, 8, 6) };
            ToolTipService.SetToolTip(name, folder.Path);
            var remove = new MenuFlyoutItem { Text = "Remove from the library", Icon = new FontIcon { Glyph = "\uE74D" } };
            remove.Click += (_, _) => books.RemoveFolder(folder.Path);
            name.ContextFlyout = new MenuFlyout { Items = { remove } };
            Books.Children.Add(name);
            if (!string.IsNullOrEmpty(folder.Error)) Books.Children.Add(new TextBlock { Text = folder.Error, Style = Paint.Style("QuietAlarm"), TextWrapping = TextWrapping.Wrap, Margin = new Thickness(12, 0, 12, 6) });
            foreach (var book in folder.Playbooks) Books.Children.Add(Row(book));
        }
        var add = new HyperlinkButton { Content = "Add a folder", Margin = new Thickness(1, 6, 0, 0) };
        add.Click += AddFolder;
        Books.Children.Add(add);
    }

    private ListViewItem Row(Ansible.Playbook book)
    {
        var failed = book.LastRun?.State is "failed" or "error";
        var now = main.Model.Now;
        var words = new StackPanel { Spacing = 1, Margin = new Thickness(0, 8, 0, 9) };
        words.Children.Add(new TextBlock { Text = book.Name, Style = Paint.Style("Name"), FontSize = 13 });
        words.Children.Add(new TextBlock
        {
            Text = book.LastRun is { } last ? $"{(failed ? "Failed" : last.Check ? "Tried" : "Ran")} {Wording.Ago(last.CreatedAt, now)}" : "Not run yet",
            Style = Paint.Style(failed ? "QuietAlarm" : "Quiet"), FontSize = 12,
        });
        var row = new ListViewItem { Content = words, IsSelected = book.Path == books.Playbook?.Path, HorizontalContentAlignment = HorizontalAlignment.Stretch, Padding = new Thickness(12, 0, 8, 0) };
        AutomationProperties.SetName(row, book.Name);
        row.Tapped += (_, _) => books.Choose(book.Path);
        row.KeyDown += (_, args) => { if (args.Key is Windows.System.VirtualKey.Enter or Windows.System.VirtualKey.Space) { books.Choose(book.Path); args.Handled = true; } };
        return row;
    }

    private Task<bool> Confirm(string why) => main.Confirm("Run this playbook?", why, "Run it");
    private void Try(object sender, RoutedEventArgs args) => books.Start(trial: true, Confirm);
    private void Run(object sender, RoutedEventArgs args) => books.Start(trial: false, Confirm);
    private void Stop(object sender, RoutedEventArgs args) => books.Stop();
    private void Install(object sender, RoutedEventArgs args) => books.Install();
    private void Approve(object sender, RoutedEventArgs args) => books.Decide(true);
    private void Reject(object sender, RoutedEventArgs args) => books.Decide(false);
    private void ToggleRoot(object sender, RoutedEventArgs args) => books.AsRoot = Root.IsOn;
    private async void AboutLinux(object sender, RoutedEventArgs args) => await Windows.System.Launcher.LaunchUriAsync(new Uri("https://learn.microsoft.com/windows/wsl/about"));
    private void SeeActivity(object sender, RoutedEventArgs args) => main.Go("activity");

    private void OpenServer(object sender, RoutedEventArgs args)
    {
        if (server is not { } name) return;
        if (badServer) main.Model.Reconnect(name); else main.Open(name);
    }

    private async void AddFolder(object sender, RoutedEventArgs args)
    {
        if (await new FolderPicker(main.AppWindow.Id) { CommitButtonText = "Choose" }.PickSingleFolderAsync() is { Path: var folder }) books.AddFolder(folder);
    }
}
