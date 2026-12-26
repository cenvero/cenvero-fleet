// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>How a server is, at one glance: its readings, what runs there, its storage, what happened and what it is.</summary>
public sealed partial class SummaryPanel : UserControl
{
    private const int MostServices = 3, MostFolders = 6, MostEvents = 3;
    private readonly MainWindow main = MainWindow.Current;
    private readonly string name;
    private readonly Action<string> openFolder;
    private IReadOnlyList<Api.Service>? services;
    private Api.Metrics? metrics;
    private Api.ServerDetail? known;
    private bool looksInside;

    public SummaryPanel(string name, Action<string> openFolder, Action openServices)
    {
        (this.name, this.openFolder) = (name, openFolder);
        InitializeComponent();
        ServicesTitle.Followed += openServices;
        EventsTitle.Followed += () => main.Go("activity");
        StorageTitle.Followed += Look;
        ActualThemeChanged += (_, _) => ShowJobs();
        // In a small window the two halves stand below each other.
        SizeChanged += (_, args) =>
        {
            var narrow = args.NewSize.Width < 820;
            Grid.SetRow(StoragePart, narrow ? 1 : 0);
            Grid.SetColumn(StoragePart, narrow ? 0 : 1);
            Grid.SetColumnSpan(StoragePart, narrow ? 2 : 1);
            Columns.ColumnSpacing = narrow ? 0 : 84;
            Columns.ColumnDefinitions[1].Width = new GridLength(narrow ? 0 : 1, GridUnitType.Star);
        };
        ShowStorage();
        ShowFacts();
    }

    private JobCenter Center => main.Model.Jobs;

    public void ShowServer(Server server)
    {
        (Processor.Value, Memory.Value, Disk.Value) = (server.Cpu, server.Memory, server.Disk);
        // When it will be full says more than the course does.
        Disk.Words = main.Model.Insight(name) is { Kind: InsightKind.DiskFull } full && full.Title.IndexOf("full in ", StringComparison.Ordinal) is > 0 and var at ? "F" + full.Title[(at + 1)..] : null;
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
            known = detail;
            ShowFacts();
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
        ShowFacts();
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
        var line = Row(new Light { Health = service.Failed ? Health.Attention : service.IsRunning ? Health.Ok : Health.Pending }, service.Title, service.IsRunning && !string.IsNullOrEmpty(service.Description) ? service.Description : service.StateWords, "RowHeight");
        if (Center.Active.Any(r => r.Task == "service" && r.Params.GetValueOrDefault("unit") == service.Name && r.On(name) is { IsOver: false })) End(line, new ProgressRing { Width = 24, Height = 24 });
        else if (Center.Can("service", name))
        {
            var action = service.IsRunning ? "restart" : "start";
            var button = new Button { Content = service.IsRunning ? "Restart" : "Start", Style = Paint.Style("SoftButton") };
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
        Measuring.IsActive = going;
        StorageTitle.Link = going ? "" : items.Count > 0 ? looksInside ? "Close" : "Look inside" : Center.Can("disk-space", name) ? "What takes the space?" : "";

        long used = metrics?.DiskUsedBytes ?? 0, total = metrics?.DiskTotalBytes ?? 0;
        var isKnown = used > 0 && total > 0;
        Free.Visibility = FreeOf.Visibility = Bar.Visibility = isKnown ? Visibility.Visible : Visibility.Collapsed;
        (Free.Text, FreeOf.Text) = (Numbers.Bytes(Math.Max(0, total - used)), $"free of {Numbers.Bytes(total)}");
        StorageText.Text = items.Count == 0 && measured is { IsOver: true } ? measured.Words : isKnown ? "" : "No reading yet.";
        StorageText.Visibility = StorageText.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        if (isKnown) ShowBar(items.Count > 0 ? Known.Largest(items, used) : [("Used", used)], used, total);

        Folders.Visibility = looksInside && items.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        Folders.Children.Clear();
        if (looksInside) foreach (var item in items.Take(MostFolders)) Folders.Children.Add(Folder(item));
    }

    /// <summary>The disk as one bar, and below it what its parts are.</summary>
    private void ShowBar(List<(string Words, long Bytes)> parts, long used, long total)
    {
        Bar.Children.Clear();
        Bar.ColumnDefinitions.Clear();
        Bar.Background = Paint.Brush("Soft", ActualTheme);
        Legend.Children.Clear();
        var alarm = (double)used / total > 0.85;
        string[] inks = alarm ? ["LightRed", "AccentFill", "Heat2"] : ["AccentFill", "Heat3", "Heat2"];
        for (var i = 0; i < parts.Count; i++)
        {
            var ink = Paint.Brush(Paint.HighContrast ? i % 2 == 0 ? "AccentFill" : "InkText3" : inks[Math.Min(i, 2)], ActualTheme);
            Bar.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(parts[i].Bytes, GridUnitType.Star) });
            var piece = new Border { Background = ink };
            Grid.SetColumn(piece, i);
            Bar.Children.Add(piece);
            if (parts.Count == 1) continue;
            Legend.Children.Add(new StackPanel
            {
                Orientation = Orientation.Horizontal, Spacing = 9,
                Children = { new Border { Width = 10, Height = 10, CornerRadius = new CornerRadius(4), Background = ink, VerticalAlignment = VerticalAlignment.Center }, new TextBlock { Text = parts[i].Words, Style = Paint.Style("Reading") }, new TextBlock { Text = Numbers.Bytes(parts[i].Bytes), Style = Paint.Style("Plain") } },
            });
        }
        Bar.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(Math.Max(0, total - used), GridUnitType.Star) });
        AutomationProperties.SetName(Bar, string.Join(", ", parts.Select(p => $"{p.Words} {Numbers.Bytes(p.Bytes)}")));
    }

    private void Look()
    {
        if (Center.Last("disk-space", name)?.Value?.Items is { Count: > 0 }) { looksInside = !looksInside; ShowStorage(); }
        else Center.Ask("disk-space", [name]);
    }

    private Button Folder(JobItem item)
    {
        var isFile = item.Folder == false;
        var size = new TextBlock { Text = Numbers.Bytes(item.Bytes), Style = Paint.Style("Figures"), VerticalAlignment = VerticalAlignment.Center };
        var words = new TextBlock { Text = item.Path, Style = Paint.Style("Plain"), VerticalAlignment = VerticalAlignment.Center };
        Grid.SetColumn(words, 1);
        Grid.SetColumn(size, 2);
        var line = new Grid
        {
            ColumnSpacing = 16, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } },
            Children = { new FontIcon { Glyph = isFile ? "\uE8A5" : "\uE8B7", FontSize = 17, Foreground = Paint.Brush("InkSign", ActualTheme) }, words, size },
        };
        var button = new Button { Content = line, Style = Paint.Style("QuietButton"), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Stretch, Padding = new Thickness(14, 12, 14, 13) };
        AutomationProperties.SetName(button, $"{item.Path}, {size.Text}");
        ToolTipService.SetToolTip(button, "Show it under Files");
        var windows = main.Model.Server(name) is { IsWindows: true };
        button.Click += (_, _) => openFolder(isFile ? new PathStyle(windows).Parent(item.Path) : item.Path);
        return button;
    }

    // What happened

    private void ShowEvents(List<Api.Event> events)
    {
        NoEvents.Visibility = events.Count == 0 ? Visibility.Visible : Visibility.Collapsed;
        Events.Children.Clear();
        foreach (var item in events.TakeLast(MostEvents).Reverse())
        {
            // The text of a command is for engineers; Activity has it.
            var more = item.Kind switch { "exec" when item.Task is null => "", "transfer" => Wording.FileNames(item.Detail), _ => item.Detail };
            Events.Children.Add(Happened(Wording.Ago(item.At, main.Model.Now), item.Kind is "alert" or "offline", item.Title, more));
        }
    }

    /// <summary>When, how, and what: one line of what happened.</summary>
    private Grid Happened(string when, bool isBad, string title, string more)
    {
        var words = new TextBlock { Style = Paint.Style("Reading"), FontSize = 17, TextWrapping = TextWrapping.NoWrap, TextTrimming = TextTrimming.CharacterEllipsis, VerticalAlignment = VerticalAlignment.Center };
        words.Inlines.Add(new Microsoft.UI.Xaml.Documents.Run { Text = title, FontWeight = Microsoft.UI.Text.FontWeights.SemiBold, Foreground = Paint.Brush("InkText", ActualTheme) });
        if (more.Length > 0) words.Inlines.Add(new Microsoft.UI.Xaml.Documents.Run { Text = "  " + more });
        var light = new Light { Health = isBad ? Health.Attention : Health.Ok };
        Grid.SetColumn(light, 1);
        Grid.SetColumn(words, 2);
        return new Grid
        {
            Height = (double)Application.Current.Resources["EventHeight"], ColumnSpacing = 24,
            ColumnDefinitions = { new ColumnDefinition { Width = new GridLength(118) }, new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() },
            Children = { new TextBlock { Text = when, Style = Paint.Style("Quiet"), FontSize = 16, VerticalAlignment = VerticalAlignment.Center }, light, words },
        };
    }

    // What it is, in one quiet row

    private void ShowFacts()
    {
        Facts.Children.Clear();
        void Fact(string label, string words, FrameworkElement? action = null)
        {
            var fact = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 9, Children = { new TextBlock { Text = label, Style = Paint.Style("Quiet"), FontSize = 15 }, new TextBlock { Text = words, Style = Paint.Style("Reading"), IsTextSelectionEnabled = true } } };
            if (action is not null) fact.Children.Add(action);
            Facts.Children.Add(fact);
        }
        if (known?.Server.Address is { Length: > 0 } address) Fact("Address", address);
        if (known?.Server.AgentVersion is { Length: > 0 } agent) Fact("Fleet agent", agent.TrimStart('v'));

        var row = main.Model.Server(name) is { } server ? UpdateRow.Of(server, Center.Runs) : null;
        if (row?.Newest is { IsOver: false }) { Fact("Updates", row.Newest.Words, new ProgressRing { Width = 18, Height = 18 }); return; }
        var job = row?.Count > 0 ? "install-updates" : "check-updates";
        HyperlinkButton? link = null;
        if (Center.Can(job, name) && (row?.Newest is null || row.Count > 0))
        {
            link = new HyperlinkButton { Content = row?.Count > 0 ? "Install" : "Look for updates", Style = Paint.Style("LinkButton") };
            link.Click += (_, _) => Center.Ask(job, [name]);
        }
        if (row?.Newest is not null || link is not null) Fact("Updates", row?.Newest is null ? "" : row.Count > 0 ? row.Security > 0 ? $"{row.Count}, {row.Security} for security" : $"{row.Count}" : row.Newest.Words, link);
    }

    // Lines of the same form

    private static Grid Row(FrameworkElement sign, string title, string more, string height)
    {
        var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Spacing = 2, Children = { new TextBlock { Text = title, Style = Paint.Style("RowName") } } };
        if (more.Length > 0) words.Children.Add(new TextBlock { Text = more, Style = Paint.Style("Reading"), TextWrapping = TextWrapping.NoWrap, TextTrimming = TextTrimming.CharacterEllipsis });
        var row = new Grid { Height = (double)Application.Current.Resources[height], ColumnSpacing = 20, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } } };
        Grid.SetColumn(words, 1);
        row.Children.Add(sign);
        row.Children.Add(words);
        return row;
    }

    private static void End(Grid row, FrameworkElement item)
    {
        Grid.SetColumn(item, 2);
        item.VerticalAlignment = VerticalAlignment.Center;
        row.Children.Add(item);
    }
}
