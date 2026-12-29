// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>How a server is, in words, with what helps; the last day of its readings; and the services that have failed.</summary>
public sealed partial class SummaryPanel : UserControl, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly string name;
    private readonly Action<string> openLog;
    private readonly Action openServices, openMore;
    private readonly Action<Part> openPart;
    private readonly Func<Part, (bool IsThere, int Bad)> stands;
    private readonly Dictionary<string, Tile> tiles = [];
    private string shown = "", said = "", offered = "";

    public SummaryPanel(string name, Action<string> openLog, Action<Part> openPart, Func<Part, (bool IsThere, int Bad)> stands, Action openMore, bool isHalf = false)
    {
        (this.name, this.openLog, this.openPart, this.stands, this.openMore, this.isHalf) = (name, openLog, openPart, stands, openMore, isHalf);
        openServices = () => openPart(Part.Services);
        InitializeComponent();
        Title.Followed += openServices;
        // In a narrow window the charts stand below each other.
        SizeChanged += (_, args) =>
        {
            var narrow = args.NewSize.Width < 680;
            Tighten(args.NewSize.Width < 460);
            foreach (var (i, box) in new[] { First, Second, Third }.Index())
            {
                Grid.SetColumn(box, narrow ? 0 : i);
                Grid.SetColumnSpan(box, narrow ? 3 : 1);
                Grid.SetRow(box, narrow ? i : 0);
            }
        };
    }

    private readonly bool isHalf;
    private bool isTight;

    /// <summary>Beside another server or in a small window everything is a little smaller, so that two tiles still fit beside each other.</summary>
    private void Tighten(bool now)
    {
        if (now == isTight) return;
        isTight = now;
        How.FontSize = now ? 20 : 28;
        How.LineHeight = now ? 27 : 36;
        (Tiles.Least, Tiles.Gap, Tiles.RowGap) = now ? (132, 8, 8) : (188, 12, 12);
        foreach (var tile in tiles.Values) tile.IsTight = now;
        Tiles.InvalidateMeasure();
    }

    private void ShowServices(object sender, RoutedEventArgs args) => openServices();
    private void ShowMore(object sender, RoutedEventArgs args) => openMore();

    public void Redraw()
    {
        (shown, said) = ("", "");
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

        ShowWords(server, facts?.Telling?.Any(t => t.Failed) == true);
        ShowTiles(server);
        More.Visibility = main.Preferences.ServerMore ? Visibility.Collapsed : Visibility.Visible;

        var all = facts?.Services;
        List<Api.Service> telling = [.. facts?.Telling ?? []], failed = [.. telling.Where(s => s.Failed)];
        var now = $"{all is null} {facts?.Problem} {telling.Count} {string.Join('|', failed.Select(s => s.Name + s.StateWords + s.Description))} {main.Model.Jobs.Offers.Count} {string.Join(',', main.Model.Jobs.Active.Select(r => r.Id))}";
        if (now == shown) return;
        shown = now;
        static Visibility See(bool yes) => yes ? Visibility.Visible : Visibility.Collapsed;
        Failed.Visibility = See(failed.Count > 0);
        Title.Title = failed.Count == 1 ? "One service has failed" : $"{Wording.Spelled(failed.Count)} services have failed";
        All.Content = telling.Count == 1 ? "One service runs" : $"All {telling.Count} services run";
        All.Visibility = See(failed.Count == 0 && telling.Count > 0);
        None.Text = server?.Health != Health.Offline && facts?.Problem is { } problem ? problem : "";
        None.Visibility = See(None.Text.Length > 0);
        Services.Children.Clear();
        foreach (var service in failed) Services.Children.Add(Row(service));
    }

    /// <summary>Everything one can do here, each with what needs a look.</summary>
    private void ShowTiles(Server? server)
    {
        if (server is null) return;
        var model = main.Model;
        (Part Part, string Glyph, string Title)[] parts = [(Part.Services, "\uE9F5", "Services"), (Part.Files, "\uE8B7", "Files"), (Part.Logs, "\uE8E4", "Logs"), (Part.Network, "\uE968", "Network"), (Part.Health, "\uE95E", "Health"), (Part.Changes, "\uE7B3", "Changed files")];
        var partner = isHalf ? null : Pairs.Partner(model.Servers, name, main.Preferences.Pair);
        var now = $"{model.HasTerminal(name)} {model.HasTunnels(name)} {model.Has("connection")} {partner} {string.Join(' ', parts.Select(p => stands(p.Part).IsThere))}";
        if (now != offered)
        {
            offered = now;
            tiles.Clear();
            Tiles.Children.Clear();
            void Add(string id, string glyph, string title, Action go) => Tiles.Children.Add(tiles[id] = new(glyph, title, "", go, isSmall: true) { IsTight = isTight });
            if (model.HasTerminal(name)) Add("terminal", "\uE756", "Terminal", () => main.OpenTerminal(name));
            foreach (var (part, glyph, title) in parts) if (stands(part).IsThere) Add($"{part}", glyph, title, () => openPart(part));
            if (model.HasTunnels(name)) Add("tunnel", "\uE71B", "Tunnel", () => main.Go("tunnel:" + name));
            if (partner is not null) Add("beside", "\uF57C", "Side by side", () => main.OpenBoth(name, partner));
            if (model.Has("connection")) Add("configuration", ServerMenu.Gear, ServerMenu.Configuration, () => main.Configure(name));
            Add("updates", "\uE896", "Updates", () => main.Go("updates"));
        }
        foreach (var (part, _, _) in parts)
            if (tiles.TryGetValue($"{part}", out var tile)) tile.Say(stands(part).Bad is > 0 and var bad ? part switch { Part.Services => $"{bad} failed", Part.Changes => $"{bad} changed", _ => $"{bad} to look at" } : "", true);
        if (partner is not null) tiles["beside"].Say($"with {partner}", false);
        var updates = UpdateRow.Of(server, model.Jobs.Runs).Count;
        tiles["updates"].Say(updates > 0 ? $"{updates} ready" : "", false);
    }

    /// <summary>One sentence for how it is. When something is wrong also why, what helps, and the buttons that do.</summary>
    private void ShowWords(Server? server, bool hasFailed)
    {
        if (server is null) return;
        var insight = main.Model.Insight(name);
        var lost = server.Health == Health.Offline;
        var trouble = main.Model.Trouble(server);
        var how = trouble ?? server.Health switch { Health.Pending => "Waits for its first reading", Health.Attention => "It needs a look", _ => hasFailed ? "It needs a look" : "It is fine" };
        var fine = string.Join(", ", new[] { server.Doing, server.Uptime.Length == 0 || lost ? "" : $"runs for {server.Uptime}" }.Where(t => t.Length > 0));
        var advice = trouble is null ? null : Advice.Of(insight?.Kind ?? InsightKind.Offline);
        var now = $"{how}|{fine}|{insight}|{lost}|{main.Model.HasTerminal(name)}";
        if (now == said) return;
        said = now;
        How.Text = how;
        How.Foreground = Paint.Brush(lost ? "InkRed" : trouble is null ? "InkText" : "InkAmber");
        Pane.Rich(Detail, trouble is null ? Fields.Capital(fine) : insight is { Detail.Length: > 0 } ? insight.Detail : advice?.Means ?? "");
        Helps.Text = advice?.Helps ?? "";
        (Detail.Visibility, Helps.Visibility) = (Detail.Inlines.Count > 0 && (trouble is not null || fine.Length > 0) ? Visibility.Visible : Visibility.Collapsed, Helps.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed);
        // The page is open already.
        List<(string Title, Action Do)> steps = [.. (insight?.Steps ?? []).Where(s => s.Title != $"Open {name}").Take(2).Select(step => (step.Title, (Action)(() => main.Act(insight!, step))))];
        if (lost && insight is null) steps.Add(("Reconnect", () => main.Model.Reconnect(name)));
        if (steps.Count == 0) { Steps.Content = null; return; }
        var acts = Pane.Acts([.. steps.Select((s, i) => Pane.Act(s.Title, null, s.Do, i == 0 ? main.PrimaryStyle == "AccentButton" ? "MainButton" : "SoftButton" : "BareButton"))]);
        acts.Margin = new Thickness(0, 14, 0, 0);
        Steps.Content = acts;
    }

    /// <summary>"146 of 160 GB", the unit once when it is the same.</summary>
    private static string Of(string part, string all) => part.Split(' ') is [var number, var unit] && all.EndsWith(" " + unit, StringComparison.Ordinal) ? $"{number} of {all}" : $"{part} of {all}";

    private static readonly Columns Failing = new(new("name", "", 130, 0.6), new("about", "", 160, 1.4, leaves: 1), new("acts", "", 150, right: true));

    private Cells Row(Api.Service service)
    {
        var jobs = main.Model.Jobs;
        var acts = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 2, VerticalAlignment = VerticalAlignment.Center, HorizontalAlignment = HorizontalAlignment.Right };
        if (jobs.Active.Any(r => r.Task == "service" && r.Params.GetValueOrDefault("unit") == service.Name && r.On(name) is { IsOver: false })) acts.Children.Add(new TextBlock { Text = "Working", Style = Paint.Style("Reading"), VerticalAlignment = VerticalAlignment.Center });
        else if (service.Failed && jobs.Can("service", name)) acts.Children.Add(Named(Pane.Act("Restart", null, () => jobs.Ask("service", [name], ("unit", service.Name), ("action", "restart"))), "Restart", service));
        acts.Children.Add(Named(Pane.Act("Log", null, () => openLog(service.Name), "BareButton"), "Log of", service));
        var called = Cell.Named(new StatusSign { Health = service.Failed ? Health.Offline : service.IsRunning ? Health.Ok : Health.Pending }, service.Title);
        ToolTipService.SetToolTip(called, service.Name);
        return new Cells { Columns = Failing, Height = 48, Children = { called, Cell.Text(service.Description ?? service.StateWords), acts } };
    }

    private static Button Named(Button button, string verb, Api.Service service)
    {
        AutomationProperties.SetName(button, $"{verb} {service.Title}");
        return button;
    }
}

/// <summary>More about a server: what takes the space, what it is, and what happened to it. Beside a shell also how it is.</summary>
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
        Fill(name, $"{server.Health} {server.Uptime} {insight} {facts?.ReadAt} {row.Count} {row.Newest?.StateName} {measured?.StateName} {measured?.Summary} {jobs.Offers.Count} {events.Count} {string.Join(',', server.Tags.Select(t => $"{t.Key}={t.Value}"))}", () =>
        [
            !isBeside ? null : new StackPanel
            {
                Margin = new Thickness(0, 0, 0, 16),
                Children = { Pane.Title(name), new TextBlock { Text = $"{server.Group}, {server.Platform}", Style = Paint.Style("Quiet") }, Pane.Acts(Pane.Act("Files", null, () => Main.Go("files:" + name)), Pane.Act("Logs", null, () => Main.Open(name, Part.Logs)), Pane.Act("Open", null, () => Main.Open(name))) },
            },
            isBeside && model.Trouble(server) is { } trouble ? new TextBlock { Text = trouble, Style = Paint.Style("Section"), Foreground = Paint.Brush(lost ? "InkRed" : "InkAmber"), TextWrapping = TextWrapping.Wrap, Margin = new Thickness(0, 0, 0, 12) } : null,
            .. !isBeside || insight is null && !lost ? [] : Pane.Advised(Main, insight?.Kind ?? InsightKind.Offline, insight),
            lost || measured is null && !jobs.Can("disk-space", name) ? null : Pane.Explained("Largest folders", Glossary.Folders, Folders(measured)),
            Pane.Part("Server", Pane.Pairs(ServerDetails.About(server, facts, row)), Updates(row, lost)),
            Pane.Part("Group and tags", Pane.Pairs([("Group", GroupTag.Of(server.Tags)?.Name ?? "None", false), .. server.Tags.OrderBy(t => t.Key, StringComparer.Ordinal).Select(t => (t.Key, t.Value, true))]),
                model.Has("tags") ? Apart(new StackPanel { Children = { Pane.Act("Change", null, () => Main.EditTags(name)) } }) : null),
            events.Count == 0 ? null : Pane.Part("Recent", events.Select(e => Pane.Event(e.Title, e.Kind == "exec" && e.Task is null ? "" : Wording.Brief(e.Detail), Wording.Moment(e.At, model.Now), e.Kind is "offline" ? new StatusSign { Health = Health.Offline } : null, () => Main.Go("activity"), e.Detail))),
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
