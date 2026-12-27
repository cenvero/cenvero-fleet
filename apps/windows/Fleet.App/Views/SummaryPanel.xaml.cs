// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>What a server is doing: the last day of its readings on one scale, and its services.</summary>
public sealed partial class SummaryPanel : UserControl, IDrawn
{
    private const int Most = 8;
    private readonly MainWindow main = MainWindow.Current;
    private readonly string name;
    private readonly Action<string> openLog;
    private string shown = "";

    public SummaryPanel(string name, Action<string> openLog, Action openServices)
    {
        (this.name, this.openLog) = (name, openLog);
        InitializeComponent();
        Title.Followed += openServices;
        // In a narrow window the charts stand below each other.
        SizeChanged += (_, args) =>
        {
            var narrow = args.NewSize.Width < 720;
            foreach (var (i, box) in new[] { First, Second, Third }.Index())
            {
                Grid.SetColumn(box, narrow ? 0 : i);
                Grid.SetColumnSpan(box, narrow ? 3 : 1);
                Grid.SetRow(box, narrow ? i : 0);
                box.BorderThickness = new Thickness(0, 0, narrow || i == 2 ? 0 : 1, 1);
            }
        };
    }

    public void Redraw()
    {
        shown = "";
        Show(main.Model.Server(name), main.Model.Facts.Of(name));
    }

    public void Show(Server? server, ServerFacts? facts)
    {
        var day = facts?.Day;
        var metrics = facts?.Detail?.Metrics ?? facts?.Detail?.Server.Metrics;
        var (from, to) = facts is { Day: not null } ? (facts.From, facts.To) : (main.Model.Now.AddDays(-1), main.Model.Now);
        var limits = main.Model.Limits;
        void Draw(Chart chart, double? value, Limit limit, IReadOnlyList<double?>? series, string words)
        {
            var reading = Reading.Of(value, limit, series);
            chart.Show(reading, series, from, to, words);
        }
        Draw(Disk, server?.Disk, limits.Disk, day?.Disk, metrics is { DiskUsedBytes: > 0 and var used, DiskTotalBytes: > 0 and var total } ? Of(Numbers.Bytes(used), Numbers.Bytes(total)) : "");
        Draw(Cpu, server?.Cpu, limits.Cpu, day?.Load, server?.Cpu is null ? "" : Wording.Course(day?.Load, server.Cpu));
        Draw(Memory, server?.Memory, limits.Memory, day?.Memory, server?.Memory is null ? "" : Wording.Course(day?.Memory, server.Memory));

        var all = facts?.Services;
        List<Api.Service> services = [.. (facts?.Telling ?? []).Take(Most)];
        var failed = all?.Count(s => s.Failed) ?? 0;
        var now = $"{all is null} {facts?.Problem} {string.Join('|', services.Select(s => s.Name + s.StateWords + s.Description))} {main.Model.Jobs.Offers.Count} {string.Join(',', main.Model.Jobs.Active.Select(r => r.Id))}";
        if (now == shown) return;
        shown = now;
        Title.More = failed > 0 ? $"{failed} failed" : "";
        None.Text = services.Count > 0 ? "" : facts?.Problem is { } problem ? problem : all is null ? "Asking the server" : "None that Fleet watches. All of them are under Services";
        None.Visibility = None.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        Services.Children.Clear();
        foreach (var service in services) Services.Children.Add(Row(service));
    }

    /// <summary>"146 of 160 GB", the unit once when it is the same.</summary>
    private static string Of(string part, string all) => part.Split(' ') is [var number, var unit] && all.EndsWith(" " + unit, StringComparison.Ordinal) ? $"{number} of {all}" : $"{part} of {all}";

    private Grid Row(Api.Service service)
    {
        var jobs = main.Model.Jobs;
        var acts = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 2, VerticalAlignment = VerticalAlignment.Center, HorizontalAlignment = HorizontalAlignment.Right };
        if (jobs.Active.Any(r => r.Task == "service" && r.Params.GetValueOrDefault("unit") == service.Name && r.On(name) is { IsOver: false })) acts.Children.Add(new TextBlock { Text = "Working", Style = Paint.Style("Reading"), VerticalAlignment = VerticalAlignment.Center });
        else if (service.Failed && jobs.Can("service", name)) acts.Children.Add(Named(Pane.Act("Restart", null, () => jobs.Ask("service", [name], ("unit", service.Name), ("action", "restart"))), "Restart", service));
        acts.Children.Add(Named(Pane.Act("Log", null, () => openLog(service.Name), "BareButton"), "Log of", service));
        var cells = new FrameworkElement[]
        {
            new StatusSign { Health = service.Failed ? Health.Offline : service.IsRunning ? Health.Ok : Health.Pending },
            new TextBlock { Text = service.Title, Style = Paint.Style("RowName"), VerticalAlignment = VerticalAlignment.Center },
            new TextBlock { Text = service.StateWords, Style = Paint.Style("Plain"), Foreground = Paint.Brush(service.Failed ? "InkRed" : "InkText3"), VerticalAlignment = VerticalAlignment.Center },
            new TextBlock { Text = service.Description ?? "", Style = Paint.Style("Plain"), Foreground = Paint.Brush("InkText2"), VerticalAlignment = VerticalAlignment.Center },
            acts,
        };
        var row = new Grid
        {
            Height = 38, Padding = new Thickness(20, 0, 12, 0), ColumnSpacing = 9, BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 0, 0, 1),
            ColumnDefinitions = { new ColumnDefinition { Width = new GridLength(12) }, new ColumnDefinition { Width = new GridLength(190) }, new ColumnDefinition { Width = new GridLength(110) }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } },
        };
        foreach (var (column, cell) in cells.Index())
        {
            Grid.SetColumn(cell, column);
            row.Children.Add(cell);
        }
        ToolTipService.SetToolTip(cells[1], service.Name);
        return row;
    }

    private static Button Named(Button button, string verb, Api.Service service)
    {
        AutomationProperties.SetName(button, $"{verb} {service.Title}");
        return button;
    }
}

/// <summary>Beside a server's page: its problem, what takes the space, what it is, and what happened to it.</summary>
public sealed partial class AboutServer(string name, Action<string> openFolder, bool isBeside = false) : DetailsPane
{
    private const int MostFolders = 6, MostEvents = 5;

    public override void Show()
    {
        var (model, jobs) = (Main.Model, Main.Model.Jobs);
        if (model.Server(name) is not { } server) { Fill(name, "gone", () => [Pane.Words("This server is not part of the fleet any more")]); return; }
        var (facts, insight, row) = (model.Facts.Of(name), model.Insight(name), UpdateRow.Of(server, jobs.Runs));
        var measured = jobs.Last("disk-space", name);
        var lost = server.Health == Health.Offline;
        List<Api.Event> events = [.. (facts?.Detail?.Events ?? []).TakeLast(MostEvents).Reverse()];
        Fill(name, $"{server.Health} {server.Uptime} {insight} {facts?.ReadAt} {row.Count} {row.Newest?.StateName} {measured?.StateName} {measured?.Summary} {jobs.Offers.Count} {events.Count}", () =>
        [
            !isBeside ? null : new StackPanel
            {
                Margin = new Thickness(0, 0, 0, 16),
                Children = { Pane.Title(name), new TextBlock { Text = $"{server.Group}, {server.Platform}", Style = Paint.Style("Quiet") }, Pane.Acts(Pane.Act("Files", null, () => Main.Go("files:" + name)), Pane.Act("Logs", null, () => Main.Open(name, Part.Logs)), Pane.Act("Open", null, () => Main.Open(name))) },
            },
            model.Trouble(server) is { } trouble ? new TextBlock { Text = trouble, Style = Paint.Style("Section"), Foreground = Paint.Brush(lost ? "InkRed" : "InkAmber"), TextWrapping = TextWrapping.Wrap, Margin = new Thickness(0, 0, 0, 12) } : null,
            .. insight is null && !lost ? [] : Pane.Advised(Main, insight?.Kind ?? InsightKind.Offline, insight),
            lost || measured is null && !jobs.Can("disk-space", name) ? null : Pane.Explained("Largest folders", Glossary.Folders, Folders(measured)),
            Pane.Part("Server", Pane.Pairs(ServerDetails.About(server, facts, row)), Updates(row, lost)),
            events.Count == 0 ? null : Pane.Part("Recent", events.Select(e => Pane.Event(e.Title, e.Kind == "transfer" ? Wording.FileNames(e.Detail) : e.Kind == "exec" && e.Task is null ? "" : e.Detail, Wording.Moment(e.At, model.Now), e.Kind is "offline" ? new StatusSign { Health = Health.Offline } : null, () => Main.Go("activity")))),
        ]);
    }

    private static T Apart<T>(T item, double by = 10) where T : FrameworkElement { item.Margin = new Thickness(0, by, 0, 0); return item; }

    private IEnumerable<UIElement?> Folders(JobResult? measured)
    {
        var jobs = Main.Model.Jobs;
        if (measured is { IsOver: false }) return [Pane.Words("Measuring")];
        if (measured?.Value?.Items is { Count: > 0 } items)
        {
            var windows = Main.Model.Server(name) is { IsWindows: true };
            return items.Take(MostFolders).Select(item => Pane.Line(item.Path, "", Numbers.Bytes(item.Bytes), code: true, go: () => openFolder(item.Folder == false ? new PathStyle(windows).Parent(item.Path) : item.Path)));
        }
        return [Pane.Words(measured is { IsOver: true } ? measured.Words : "Not measured yet"), Apart(new StackPanel { Children = { Pane.Act("Measure", null, () => jobs.Ask("disk-space", [name])) } })];
    }

    private StackPanel? Updates(UpdateRow row, bool lost)
    {
        var jobs = Main.Model.Jobs;
        var job = row.Count > 0 ? "install-updates" : "check-updates";
        if (lost || row.IsInstalling || !jobs.Can(job, name) || row is { Newest: not null, Count: 0 }) return null;
        return Apart(new StackPanel { Children = { Pane.Act(row.Count > 0 ? "Install updates" : "Look for updates", null, () => jobs.Ask(job, [name])) } });
    }
}
