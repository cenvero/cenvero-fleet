// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Automation.Peers;

namespace Fleet.App.Views;

/// <summary>How a server is, at one glance: its readings, what runs there, its storage, what happened and what it is.</summary>
public sealed partial class SummaryPanel : UserControl
{
    private const int MostServices = 6, MostFolders = 6, MostEvents = 5;
    private readonly MainWindow main = MainWindow.Current;
    private readonly string name;
    private readonly Action<string> openFolder;
    private readonly Action openServices;
    private IReadOnlyList<Api.Service>? services;
    private Api.Metrics? metrics;

    public SummaryPanel(string name, Action<string> openFolder, Action openServices)
    {
        (this.name, this.openFolder, this.openServices) = (name, openFolder, openServices);
        InitializeComponent();
        ShowStorage();
        ShowUpdates();
    }

    private JobCenter Center => main.Model.Jobs;

    public void ShowServer(Server server)
    {
        (Processor.Value, Memory.Value, Disk.Value) = (server.Cpu, server.Memory, server.Disk);
        (PlatformText.Text, UptimeText.Text) = (server.Platform, server.Uptime);
        if (!main.Model.IsDemo) return;
        static List<double?> Course(IEnumerable<double> values) => [.. values.Select(v => (double?)v)];
        Processor.Series = Course(server.CpuHistory.Count > 0 ? server.CpuHistory : Demo.Wave(17, server.Cpu ?? 0, 0.03));
        Memory.Series = Course(Demo.Wave(21, server.Memory ?? 0, 0.02));
        Disk.Series = main.Model.Insight(name)?.Series ?? Course(Demo.Wave(9, server.Disk ?? 0, 0.002));
    }

    public void Show(Api.ServerDetail? detail, Api.HistoryRow? day, IReadOnlyList<Api.Service>? now)
    {
        if (day is not null)
        {
            static List<double?> Shares(List<double?> percents) => [.. percents.Select(v => v / 100)];
            (Processor.Series, Memory.Series, Disk.Series) = (Shares(day.Cpu), Shares(day.Memory), Shares(day.Disk));
        }
        if (detail is not null)
        {
            metrics = detail.Metrics ?? detail.Server.Metrics;
            AddressText.Text = detail.Server.Address ?? "–";
            AgentText.Text = detail.Server.AgentVersion?.TrimStart('v') ?? "–";
            ShowEvents(detail.Events);
            ShowStorage();
        }
        services = now ?? services;
        ShowServices();
    }

    public void ShowJobs()
    {
        ShowServices();
        ShowStorage();
        ShowUpdates();
    }

    // What runs

    private void ShowServices()
    {
        ServicesBusy.IsActive = services is null;
        ServicesBusy.Visibility = services is null ? Visibility.Visible : Visibility.Collapsed;
        List<Api.Service> shown = [.. (services ?? []).Where(Known.Matters).OrderBy(s => !s.Failed).ThenBy(s => s.Title, StringComparer.CurrentCultureIgnoreCase).Take(MostServices)];
        NoServices.Visibility = services is not null && shown.Count == 0 ? Visibility.Visible : Visibility.Collapsed;
        Services.Children.Clear();
        foreach (var service in shown) Services.Children.Add(Line(service));
    }

    private Grid Line(Api.Service service)
    {
        var words = Two(service.Title, service.IsRunning && !string.IsNullOrEmpty(service.Description) ? service.Description : service.StateWords, service.Failed);
        var line = Row(new Badge { Ink = service.Failed ? "Red" : service.IsRunning ? "Green" : "Text3", Glyph = service.Failed ? "\uE783" : service.IsRunning ? "\uE73E" : "\uE769" }, words);
        if (Center.Active.Any(r => r.Task == "service" && r.Params.GetValueOrDefault("unit") == service.Name && r.On(name) is { IsOver: false })) End(line, new ProgressRing { Width = 20, Height = 20 });
        else if (Center.Can("service", name))
        {
            var action = service.IsRunning ? "restart" : "start";
            var button = new Button { Content = service.IsRunning ? "Restart" : "Start", FontSize = 13, Padding = new Thickness(10, 4, 10, 5) };
            AutomationProperties.SetName(button, $"{button.Content} {service.Title}");
            button.Click += (_, _) => Center.Ask("service", [name], ("unit", service.Name), ("action", action));
            End(line, button);
            if (!service.Failed) Whisper(line, button);
        }
        return line;
    }

    /// <summary>The button of a service that is well shows up with the pointer or the keyboard.</summary>
    private static void Whisper(Grid line, Button button)
    {
        button.Opacity = 0;
        line.Background = new Microsoft.UI.Xaml.Media.SolidColorBrush(Microsoft.UI.Colors.Transparent);
        line.PointerEntered += (_, _) => button.Opacity = 1;
        line.PointerExited += (_, _) => button.Opacity = 0;
        button.GotFocus += (_, _) => button.Opacity = 1;
        button.LostFocus += (_, _) => button.Opacity = 0;
    }

    // Storage

    private void ShowStorage()
    {
        var measured = Center.Last("disk-space", name);
        var items = measured?.Value?.Items ?? [];
        var going = measured is { IsOver: false };
        (Measuring.IsActive, MeasureButton.Visibility) = (going, going || !Center.Can("disk-space", name) ? Visibility.Collapsed : Visibility.Visible);
        MeasureButton.Content = items.Count == 0 ? "What takes the space?" : "Measure again";

        long used = metrics?.DiskUsedBytes ?? 0, total = metrics?.DiskTotalBytes ?? 0;
        double? share = used > 0 && total > 0 ? Math.Min(1, (double)used / total) : null;
        Free.Text = $"{Numbers.Bytes(Math.Max(0, total - used))} free of {Numbers.Bytes(total)}";
        Free.Style = Paint.Style(share > 0.85 ? "AlarmTitle" : "Title");
        Free.Visibility = Used.Visibility = share is null ? Visibility.Collapsed : Visibility.Visible;
        (Used.Value, Used.Foreground) = (share ?? 0, Paint.Brush(share > 0.85 ? "InkRed" : "InkAccent", ActualTheme));
        StorageText.Text = items.Count > 0 ? "" : measured is { IsOver: true } ? measured.Words : share is null ? "No reading yet." : "";
        StorageText.Visibility = StorageText.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;

        Folders.Children.Clear();
        var largest = items.Count > 0 ? Math.Max(1, items.Max(i => i.Bytes)) : 1;
        foreach (var item in items.Take(MostFolders)) Folders.Children.Add(Folder(item, (double)item.Bytes / largest));
    }

    private Button Folder(JobItem item, double share)
    {
        var isFile = item.Folder == false;
        var size = new TextBlock { Text = Numbers.Bytes(item.Bytes), Style = Paint.Style("Figures") };
        var top = new Grid { ColumnSpacing = 12, ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } } };
        top.Children.Add(new TextBlock { Text = item.Path, Style = Paint.Style("Plain"), FontSize = 13 });
        Grid.SetColumn(size, 1);
        top.Children.Add(size);
        var bar = new ProgressBar { Value = share, Maximum = 1, Height = 4, MinHeight = 4, CornerRadius = new CornerRadius(2), Foreground = Paint.Brush("InkAccent", ActualTheme), Background = new Microsoft.UI.Xaml.Media.SolidColorBrush(Microsoft.UI.Colors.Transparent), Opacity = 0.7 };
        AutomationProperties.SetAccessibilityView(bar, AccessibilityView.Raw);
        var line = Row(new FontIcon { Glyph = isFile ? "\uE8A5" : "\uE8D5", FontSize = 16, Foreground = Paint.Brush("InkAccent", ActualTheme) }, new StackPanel { Spacing = 5, Children = { top, bar } });
        var button = new Button { Content = line, Style = Paint.Style("QuietButton"), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Stretch, Padding = new Thickness(8, 7, 8, 8) };
        AutomationProperties.SetName(button, $"{item.Path}, {size.Text}");
        ToolTipService.SetToolTip(button, "Show it under Files");
        var windows = main.Model.Server(name) is { IsWindows: true };
        button.Click += (_, _) => openFolder(isFile ? new PathStyle(windows).Parent(item.Path) : item.Path);
        return button;
    }

    private void Measure(object sender, RoutedEventArgs args) => Center.Ask("disk-space", [name]);

    // What happened

    private void ShowEvents(List<Api.Event> events)
    {
        NoEvents.Visibility = events.Count == 0 ? Visibility.Visible : Visibility.Collapsed;
        Events.Children.Clear();
        foreach (var item in events.TakeLast(MostEvents).Reverse())
        {
            var bad = item.Kind is "alert" or "offline";
            // The text of a command is for engineers; Activity has it.
            var line = Row(new FontIcon { Glyph = Glyph(item.Kind), FontSize = 15, Width = 20, VerticalAlignment = VerticalAlignment.Top, Margin = new Thickness(0, 3, 0, 0), Foreground = Paint.Brush(bad ? "InkRed" : "InkText3", ActualTheme) }, Two(item.Title, item.Kind switch { "exec" when item.Task is null => "", "transfer" => Wording.FileNames(item.Detail), _ => item.Detail }, false));
            End(line, new TextBlock { Text = Wording.Ago(item.At, main.Model.Now), Style = Paint.Style("Quiet"), VerticalAlignment = VerticalAlignment.Top, Margin = new Thickness(0, 1, 0, 0) });
            Events.Children.Add(line);
        }
    }

    private static string Glyph(string kind) => kind switch
    {
        "exec" => "\uE945", "playbook" => "\uE82D", "deploy" => "\uE7B8", "transfer" => "\uE8C8", "service" => "\uE9F5", "alert" => "\uE7BA",
        "offline" => "\uF384", "online" => "\uE930", "reboot" => "\uE777", "config" => "\uE713", _ => "\uE823",
    };

    // What it is

    private void ShowUpdates()
    {
        var row = main.Model.Server(name) is { } server ? UpdateRow.Of(server, Center.Runs) : null;
        var busy = row?.Newest is { IsOver: false };
        (UpdatesBusy.IsActive, UpdatesBusy.Visibility) = (busy, busy ? Visibility.Visible : Visibility.Collapsed);
        UpdatesText.Text = row?.Newest is null ? "" : row.Count > 0 && !busy ? (row.Security > 0 ? $"{row.Count}, {row.Security} for security" : $"{row.Count}") : row.Newest.Words;
        UpdatesButton.Content = row?.Count > 0 ? "Install…" : "Look for updates";
        UpdatesButton.Visibility = !busy && Center.Can("check-updates", name) && (row?.Newest is null || row.Count > 0) ? Visibility.Visible : Visibility.Collapsed;
        if (Center.Offer("check-updates") is null && row?.Newest is null) UpdatesText.Text = "–";
    }

    private void Updates(object sender, RoutedEventArgs args) => Center.Ask((string)UpdatesButton.Content == "Install…" ? "install-updates" : "check-updates", [name]);
    private void AllServices(object sender, RoutedEventArgs args) => openServices();
    private void AllActivity(object sender, RoutedEventArgs args) => main.Go("activity");

    // Lines of the same form

    private static StackPanel Two(string title, string more, bool isBad)
    {
        var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center };
        words.Children.Add(new TextBlock { Text = title, Style = Paint.Style("Plain") });
        if (more.Length > 0) words.Children.Add(new TextBlock { Text = more, Style = Paint.Style(isBad ? "QuietAlarm" : "Quiet") });
        return words;
    }

    private static Grid Row(FrameworkElement sign, FrameworkElement words)
    {
        var row = new Grid { ColumnSpacing = 13, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } } };
        Grid.SetColumn(words, 1);
        row.Children.Add(sign);
        row.Children.Add(words);
        return row;
    }

    private static void End(Grid row, FrameworkElement item)
    {
        Grid.SetColumn(item, 2);
        row.Children.Add(item);
    }
}
