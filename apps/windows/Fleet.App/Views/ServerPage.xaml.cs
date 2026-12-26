// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Microsoft.UI.Xaml.Media.Animation;
using Microsoft.UI.Xaml.Navigation;

namespace Fleet.App.Views;

/// <summary>One server: its readings, its files next to a terminal, its services and logs.</summary>
public sealed partial class ServerPage : Page
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly CancellationTokenSource left = new();
    private readonly Dictionary<SelectorBarItem, FrameworkElement> tools = [];
    private string name = "";
    private DateTimeOffset readAt;

    public ServerPage()
    {
        InitializeComponent();
        // Files and terminal use the height the window has, but never too little.
        Scroller.SizeChanged += (_, args) => Place.Height = Math.Clamp(args.NewSize.Height - 400, 420, 900);
    }

    /// <summary>For the test.</summary>
    internal TerminalPanel? Terminal { get; private set; }
    internal CommandPanel? Command { get; private set; }

    internal void Choose(int tool) => Tools.SelectedItem = Tools.Items[tool];

    protected override void OnNavigatedTo(NavigationEventArgs args)
    {
        name = args.Parameter as string ?? "";
        main.Model.PropertyChanged += Changed;
        if (!main.Model.HasTerminal(name)) WorkItem.Text = "Files and commands";
        Show();
        Loaded += (_, _) =>
        {
            ConnectedAnimationService.GetForCurrentView().GetAnimation("unit")?.TryStart(Front);
            ShowTool();
        };
        ReadDay();
    }

    protected override void OnNavigatedFrom(NavigationEventArgs args)
    {
        main.Model.PropertyChanged -= Changed;
        left.Cancel();
    }

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        if (args.PropertyName is nameof(AppModel.Servers) or nameof(AppModel.Insights)) Show();
        if (args.PropertyName is nameof(AppModel.Past)) ReadDay();
    }

    private void Reconnect(object sender, RoutedEventArgs args) => main.Model.Reconnect(name);

    private void Show()
    {
        var model = main.Model;
        NameText.Text = name;
        if (model.Server(name) is not { } server)
        {
            (State.Health, Facts.Text, Meter.Visibility) = (Health.Pending, "This server is not part of the fleet any more.", Visibility.Collapsed);
            return;
        }
        var offline = server.Health == Health.Offline;
        State.Health = server.Health;
        Facts.Text = offline ? $"{server.Platform}, {server.Doing.ToLowerInvariant()}" : $"{server.Platform}, up {server.Uptime}, {server.Group}";
        (Meter.Visibility, Again.Visibility) = offline ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        Load.Load = server.Cpu ?? 0;
        LoadText.Text = $"Processor {server.Cpu?.Percent() ?? "unknown"}";
        Processor.Value = server.Cpu;
        Memory.Value = server.Memory;
        Disk.Value = server.Disk;
        ShowNote(model.IsDemo ? null : model.Insight(name));
        if (!model.IsDemo) return;
        Processor.Series = [.. (server.CpuHistory.Count > 0 ? server.CpuHistory : Demo.Wave(17, server.Cpu ?? 0, 0.03)).Select(v => (double?)v)];
        Memory.Series = [.. Demo.Wave(21, server.Memory ?? 0, 0.02).Select(v => (double?)v)];
        Disk.Series = model.Insight(name)?.Series ?? [.. Demo.Wave(9, server.Disk ?? 0, 0.002).Select(v => (double?)v)];
    }

    private void ShowNote(Insight? insight)
    {
        if (Equals(Notes.Tag, insight)) return;
        Notes.Tag = insight;
        Notes.Children.Clear();
        // What leads to this page is no help on it.
        if (insight is not null) Notes.Children.Add(new NoteBar(insight, main.Act, insight.Steps.Where(s => s.Id is not ("open-files" or "open-terminal" or "view-logs"))));
        Notes.Visibility = insight is null ? Visibility.Collapsed : Visibility.Visible;
    }

    /// <summary>The last 24 hours of the three readings.</summary>
    private async void ReadDay()
    {
        if (main.Model.Client is not { } client || main.Model.IsDemo || DateTimeOffset.Now - readAt < TimeSpan.FromSeconds(20)) return;
        readAt = DateTimeOffset.Now;
        try
        {
            if ((await client.History(24, 96, name, left.Token)).Servers.FirstOrDefault() is not { } day) return;
            static List<double?> Shares(List<double?> percents) => [.. percents.Select(v => v / 100)];
            (Processor.Series, Memory.Series, Disk.Series) = (Shares(day.Cpu), Shares(day.Memory), Shares(day.Disk));
        }
        catch (Exception problem) when (problem is FleetError or OperationCanceledException) { /* the panels stay as they are */ }
    }

    private void ChooseTool(SelectorBar sender, SelectorBarSelectionChangedEventArgs args) => ShowTool();

    /// <summary>Tools are made when they are first looked at and stay until the page is left.</summary>
    private void ShowTool()
    {
        if (!IsLoaded || Tools.SelectedItem is not { } item) return;
        if (!tools.TryGetValue(item, out var tool))
        {
            tools[item] = tool = item == ServicesItem ? new ServicesPanel(name, left.Token) : item == LogsItem ? new LogsPanel(name, left.Token) : Workbench();
            Place.Children.Add(tool);
        }
        foreach (var other in tools.Values) other.Visibility = other == tool ? Visibility.Visible : Visibility.Collapsed;
    }

    private Grid Workbench()
    {
        var bench = new Grid { ColumnSpacing = 16, ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition() } };
        bench.Children.Add(new FilesPanel(name, left.Token));
        // Fleet's agent has no shell on Windows servers, and an old controller no terminals; single commands work everywhere.
        FrameworkElement side = main.Model.HasTerminal(name) ? Terminal = new TerminalPanel() : Command = new CommandPanel(name, left.Token);
        if (Terminal is not null) Terminal.TakesFocus = main.TerminalFocus;
        main.TerminalFocus = false;
        Grid.SetColumn(side, 1);
        bench.Children.Add(side);
        if (Terminal is { } terminal) terminal.Loaded += (_, _) => { if (terminal.Tag is null) { terminal.Tag = name; terminal.Open(name, main.Model.Client); } };
        return bench;
    }
}
