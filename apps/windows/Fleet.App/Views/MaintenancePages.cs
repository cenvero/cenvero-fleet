// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>All servers in one list, each with a sentence about one thing. A click leads to that part of the server.</summary>
public abstract partial class FleetList : UserControl, IPlace, IDrawn
{
    private readonly string topic;
    private readonly ContentControl intro = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private string shown = "";
    private bool asks;

    private protected FleetList(string called, string topic, Columns columns)
    {
        this.topic = topic;
        Sheet = new() { Called = called, Columns = columns, Clicked = Open };
        Grid.SetRow(Sheet, 1);
        Content = new Grid { RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition() }, Children = { intro, Sheet } };
    }

    protected MainWindow Main { get; } = MainWindow.Current;
    protected AppModel Model => Main.Model;
    protected Sheet Sheet { get; }
    public FrameworkElement? Details => null;
    public bool Land() => Sheet.Enter();

    protected abstract string Purpose { get; }
    protected abstract string AskWords { get; }
    /// <summary>Whether the daemon looks at the servers by itself right now.</summary>
    protected abstract bool IsLooking { get; }
    protected abstract bool CanAsk { get; }
    protected abstract Task Ask(FleetClient client);
    protected abstract FrameworkElement? Other { get; }
    protected abstract void Open(string server);
    protected abstract void ShowRows();

    public void Come(object? what, bool isNew)
    {
        Model.Features.PropertyChanged += Changed;
        Model.PropertyChanged += Changed;
        Show();
    }

    public void Leave()
    {
        Model.Features.PropertyChanged -= Changed;
        Model.PropertyChanged -= Changed;
    }

    public void Redraw() { shown = ""; Show(); }
    private void Changed(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName == topic || args.PropertyName is nameof(AppModel.ReadingsAt) or nameof(AppModel.Servers)) Show(); }

    private void Show()
    {
        var now = $"{asks} {IsLooking} {CanAsk} {Model.Servers.Count}";
        if (now != shown)
        {
            shown = now;
            var ask = Pane.Act(AskWords, null, AskAll);
            ask.IsEnabled = !asks;
            List<FrameworkElement> acts = [];
            if (asks || IsLooking) acts.Add(new StatusSign { State = JobState.Running, Margin = new Thickness(0, 0, 6, 0) });
            if (Other is { } other) acts.Add(other);
            if (CanAsk) acts.Add(ask);
            intro.Content = Bars.Intro(Purpose, acts);
        }
        ShowRows();
    }

    private void AskAll()
    {
        if (Model.Client is not { } client) return;
        asks = true;
        Show();
        Model.Attempt(async () =>
        {
            try { await Ask(client); await Model.Features.Refresh([topic]); }
            finally { asks = false; Show(); }
        });
    }

    /// <summary>One line: the server, what there is to say, and when somebody looked.</summary>
    protected SheetRow Row(string server, StatusSign sign, string words, bool isBad, DateTimeOffset? at, string tip = "")
    {
        var ago = at is { } then ? Wording.Ago(then, Model.Now) : "";
        return new(server, $"{words} {isBad} {ago}", $"{server}, {words}{(ago.Length > 0 ? $", looked {ago}" : "")}", () => [Cell.Named(sign, server), Cell.Tip(Cell.Text(words, isBad ? "InkAmber" : "InkText2"), tip.Length > 0 ? tip : words), Cell.Text(ago, "InkText3", right: true)]);
    }

    internal static Columns Three(string what) => new(new("server", "Server", 170, 0.2, sorts: false), new("what", what, 260, 1, sorts: false), new("when", "Looked", 120, right: true, leaves: 1, sorts: false));
}

/// <summary>Every server with the result of its checks; those with something come first.</summary>
public sealed partial class HealthPage() : FleetList("Checks of all servers", "health", Three("What was found"))
{
    protected override string Purpose => "Disk, load, memory, clock, whether a restart is due, and more, on every server";
    protected override string AskWords => "Check all now";
    protected override bool IsLooking => Model.Features.Health.Refreshing;
    protected override bool CanAsk => Model.Servers.Count > 0;
    protected override Task Ask(FleetClient client) => client.CheckHealth();
    protected override FrameworkElement? Other => Model.Has("alerts") ? Pane.Act("When Fleet warns", null, () => Main.Go("settings:warnings"), "BareButton") : null;
    protected override void Open(string server) => Main.Open(server, Part.Health);

    private static List<Feature.HealthCheck> Bad(Feature.HealthRow row) => [.. (row.Checks ?? []).Where(c => c.State == "problem")];

    protected override void ShowRows()
    {
        Sheet.Empty = Bars.Beginning("Nothing checked yet", "Fleet looks at your servers as soon as there are some");
        Sheet.Show([.. (Model.Features.Health.Servers ?? []).OrderBy(r => Bad(r).Count > 0 ? 0 : r.Checks is null or { Count: 0 } ? 1 : 2).ThenBy(r => r.Server, StringComparer.OrdinalIgnoreCase).Select(row =>
        {
            var (bad, none) = (Bad(row), row.Checks is null or { Count: 0 });
            var words = bad.Count > 0 ? string.Join(", ", bad.Select((c, at) => at == 0 ? c.Title : Wording.Low(c.Title))) : none ? row.Error is { Length: > 0 } error ? error : "Not checked yet" : "Everything is fine";
            return Row(row.Server, new StatusSign { Health = bad.Count > 0 ? Health.Attention : none ? Health.Pending : Health.Ok }, words, bad.Count > 0, row.AsOf);
        })]);
    }
}

/// <summary>Every server with files that are watched, and whether they are as they were.</summary>
public sealed partial class WatchedPage() : FleetList("Watched files of all servers", "drift", Three("Its files"))
{
    protected override string Purpose => "Files you choose, such as a configuration. Fleet says when one has changed, and can put the old one back";
    protected override string AskWords => "Look now";
    protected override bool IsLooking => Model.Features.Watched.Refreshing;
    protected override bool CanAsk => Model.Features.Watched.Servers is { Count: > 0 };
    protected override Task Ask(FleetClient client) => client.CheckFiles();
    protected override FrameworkElement? Other => Model.Servers.Any(s => !s.IsWindows) ? Bars.Menu("Watch files", "On which server", Choices) : null;
    protected override void Open(string server) => Main.Open(server, Part.Changes);

    private MenuFlyout Choices()
    {
        var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedRight };
        foreach (var server in Model.Servers.Where(s => !s.IsWindows))
        {
            var item = new MenuFlyoutItem { Text = server.Name };
            item.Click += (_, _) => Open(server.Name);
            menu.Items.Add(item);
        }
        return menu;
    }

    private static List<Feature.WatchedFile> Changed(Feature.WatchedServer row) => [.. (row.Files ?? []).Where(f => f.HasChanged)];

    private static string Words(Feature.WatchedServer row, List<Feature.WatchedFile> changed)
    {
        var all = row.Files?.Count ?? 0;
        if (changed is [var one]) return $"{one.Path[(one.Path.LastIndexOf('/') + 1)..]} {(one.State == "missing" ? "is gone" : "has changed")}";
        if (changed.Count > 1) return $"{changed.Count} of {all} files have changed";
        return row.Error is { Length: > 0 } error ? error : all == 1 ? "One file, as it was" : $"{all} files, all as they were";
    }

    protected override void ShowRows()
    {
        Sheet.Empty = Bars.Beginning("No files are watched", "Choose a server above, and then its files");
        Sheet.Show([.. (Model.Features.Watched.Servers ?? []).Where(r => r.Files is { Count: > 0 } || !string.IsNullOrEmpty(r.Error)).OrderBy(r => Changed(r).Count > 0 ? 0 : 1).ThenBy(r => r.Server, StringComparer.OrdinalIgnoreCase).Select(row =>
        {
            var changed = Changed(row);
            return Row(row.Server, new StatusSign { Health = changed.Count > 0 ? Health.Attention : string.IsNullOrEmpty(row.Error) ? Health.Ok : Health.Pending }, Words(row, changed), changed.Count > 0, row.Checked, string.Join('\n', changed.Select(f => f.Path)));
        })]);
    }
}

/// <summary>A page that is also a part of the settings.</summary>
public abstract partial class SettingsPlace : UserControl, IPlace, IDrawn
{
    private readonly ContentControl intro = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private readonly SettingsPart part;
    private readonly string purpose;

    private protected SettingsPlace(string purpose, SettingsPart part)
    {
        (this.purpose, this.part) = (purpose, part);
        Grid.SetRow(part, 1);
        Content = new Grid { RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition() }, Children = { intro, part } };
        Redraw();
    }

    public FrameworkElement? Details => null;
    public void Come(object? what, bool isNew) => part.Come(what, isNew);
    public void Leave() => part.Leave();
    public bool Land() => ((IPlace)part).Land();
    public void Redraw() => intro.Content = Bars.Intro(purpose);
}

public sealed partial class BackupsPage() : SettingsPlace("What Fleet itself knows: your servers, keys, settings and playbooks. Not what is on the servers", new BackupSettings());
public sealed partial class NoticesPage() : SettingsPlace("Fleet tells a chat or another program when something happens, also while this app is closed", new NoticeSettings());
public sealed partial class HelpersPage() : SettingsPlace("Teaches an AI helper on this PC what Fleet can do, so that you can ask it in your own words", new HelperSettings());
