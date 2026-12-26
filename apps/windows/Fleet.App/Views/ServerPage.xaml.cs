// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Microsoft.UI.Xaml.Media.Animation;
using Microsoft.UI.Xaml.Navigation;

namespace Fleet.App.Views;

/// <summary>The parts of a server's page, in the order of the bar.</summary>
public enum Part { Summary, Files, Services, Logs, Network }

/// <summary>Which server to show, and what of it.</summary>
public sealed record ServerPlace(string Name, Part Part = Part.Summary, string? Folder = null);

/// <summary>
/// One server. Every server gets a page of its own, and everything on it is
/// made for that server: nothing of another one can stay behind.
/// </summary>
public sealed partial class ServerPage : Page
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly CancellationTokenSource left = new();
    private readonly Dictionary<Part, FrameworkElement> parts = [];
    private ServerPlace place = new("");
    private DateTimeOffset readAt;
    private int going;

    public ServerPage()
    {
        InitializeComponent();
        // Files, services and logs use the height the window has, but never too little.
        Scroller.SizeChanged += (_, _) => Stretch();
    }

    /// <summary>For the test and the pictures.</summary>
    internal string Server => place.Name;
    internal FilesPanel? Files => parts.GetValueOrDefault(Part.Files) as FilesPanel;
    internal void Choose(Part part) => Parts.SelectedItem = Parts.Items[(int)part];

    protected override void OnNavigatedTo(NavigationEventArgs args)
    {
        place = args.Parameter as ServerPlace ?? place;
        main.Model.PropertyChanged += Changed;
        main.Model.Jobs.PropertyChanged += JobsChanged;
        AutomationProperties.SetName(MoreButton, $"More for {place.Name}");
        Show();
        Loaded += (_, _) =>
        {
            ConnectedAnimationService.GetForCurrentView().GetAnimation("unit")?.TryStart(Front);
            if (place.Part == Part.Summary) ShowPart(); else Choose(place.Part);
            Read(services: true);
        };
    }

    protected override void OnNavigatedFrom(NavigationEventArgs args)
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Jobs.PropertyChanged -= JobsChanged;
        left.Cancel();
    }

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        if (args.PropertyName is nameof(AppModel.Servers) or nameof(AppModel.Insights)) Show();
        if (args.PropertyName is nameof(AppModel.Past)) Read(services: false);
    }

    private void JobsChanged(object? sender, PropertyChangedEventArgs args)
    {
        (parts.GetValueOrDefault(Part.Summary) as SummaryPanel)?.ShowJobs();
        // What was done to the server may have changed it.
        var now = main.Model.Jobs.Active.Count(r => r.On(place.Name) is { IsOver: false });
        if (now < going) { readAt = default; Read(services: true); }
        going = now;
    }

    private void Reconnect(object sender, RoutedEventArgs args) => main.Model.Reconnect(place.Name);
    private void OpenTerminal(object sender, RoutedEventArgs args) => main.OpenTerminal(place.Name);
    private void More(object sender, RoutedEventArgs args) => ServerMenu.For(main, [place.Name], isOpen: true).ShowAt(MoreButton);

    private void Show()
    {
        var model = main.Model;
        NameText.Text = place.Name;
        if (model.Server(place.Name) is not { } server)
        {
            (State.Health, Facts.Text) = (Health.Pending, "This server is not part of the fleet any more.");
            Load.Visibility = TerminalButton.Visibility = MoreButton.Visibility = Again.Visibility = Visibility.Collapsed;
            return;
        }
        var offline = server.Health == Health.Offline;
        State.Health = server.Health;
        Facts.Text = offline ? $"{server.Platform}, {server.Doing.ToLowerInvariant()}" : $"{server.Platform}, up {server.Uptime}, {server.Group}";
        (Load.Visibility, Again.Visibility) = offline ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        TerminalButton.Visibility = !offline && model.HasTerminal(server.Name) ? Visibility.Visible : Visibility.Collapsed;
        Load.Load = server.Cpu ?? 0;
        (parts.GetValueOrDefault(Part.Summary) as SummaryPanel)?.ShowServer(server);
        ShowNote(model.IsDemo ? null : model.Insight(place.Name));
    }

    private void ShowNote(Insight? insight)
    {
        if (Equals(Notes.Tag, insight)) return;
        Notes.Tag = insight;
        Notes.Children.Clear();
        if (insight is not null) Notes.Children.Add(new NoteBar(insight, main.Act, insight.Steps));
        Notes.Visibility = insight is null ? Visibility.Collapsed : Visibility.Visible;
    }

    /// <summary>What the page says about the server; answers that come after it was left are dropped.</summary>
    private async void Read(bool services)
    {
        if (main.Model.IsDemo)
        {
            Show(Demo.Detail(place.Name), null, Demo.Services(place.Name));
            return;
        }
        if (main.Model.Client is not { } client || (!services && DateTimeOffset.Now - readAt < TimeSpan.FromSeconds(20))) return;
        readAt = DateTimeOffset.Now;
        try
        {
            var day = client.History(24, 96, place.Name, left.Token);
            Show(await client.Detail(place.Name, left.Token), (await day).Servers.FirstOrDefault(), null);
            // The server itself is asked last: it may take its time or not answer at all.
            if (services) Show(null, null, (await client.Services(place.Name, left.Token)).Items);
        }
        catch (OperationCanceledException) { /* the page was left */ }
        catch (FleetError) { Show(null, null, []); }
    }

    private Api.ServerDetail? detail;
    private Api.HistoryRow? day;
    private IReadOnlyList<Api.Service>? running;

    private void Show(Api.ServerDetail? newDetail, Api.HistoryRow? newDay, IReadOnlyList<Api.Service>? newServices)
    {
        if (left.IsCancellationRequested) return;
        (detail, day, running) = (newDetail ?? detail, newDay ?? day, newServices is { Count: 0 } && running is not null ? running : newServices ?? running);
        (parts.GetValueOrDefault(Part.Summary) as SummaryPanel)?.Show(detail, day, running);
        (parts.GetValueOrDefault(Part.Network) as NetworkPanel)?.Show(detail?.Record);
    }

    private void ChoosePart(SelectorBar sender, SelectorBarSelectionChangedEventArgs args) => ShowPart();

    /// <summary>Shows a folder on the part for files.</summary>
    private void OpenFolder(string folder)
    {
        place = place with { Folder = folder };
        Files?.Open(folder);
        Choose(Part.Files);
    }

    /// <summary>Parts are made when they are first looked at and stay until the page is left.</summary>
    private void ShowPart()
    {
        if (!IsLoaded || Parts.SelectedItem is not { } item) return;
        var part = (Part)Parts.Items.IndexOf(item);
        if (!parts.TryGetValue(part, out var view))
        {
            var name = place.Name;
            parts[part] = view = part switch
            {
                Part.Files => new FilesPanel(name, left.Token, place.Folder),
                Part.Services => new ServicesPanel(name, left.Token),
                Part.Logs => new LogsPanel(name, left.Token),
                Part.Network => new NetworkPanel(name),
                _ => new SummaryPanel(name, OpenFolder, () => Choose(Part.Services)),
            };
            Place.Children.Add(view);
            if (main.Model.Server(name) is { } server) (view as SummaryPanel)?.ShowServer(server);
            Show(null, null, null);
        }
        foreach (var other in parts.Values) other.Visibility = other == view ? Visibility.Visible : Visibility.Collapsed;
        Stretch();
    }

    private void Stretch()
    {
        var fills = Parts.SelectedItem is { } item && (Part)Parts.Items.IndexOf(item) is Part.Files or Part.Services or Part.Logs;
        Place.Height = fills ? Math.Clamp(Scroller.ActualHeight - 262, 420, 1000) : double.NaN;
    }
}
