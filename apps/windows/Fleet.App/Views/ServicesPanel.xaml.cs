// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Media;

namespace Fleet.App.Views;

public sealed partial class ServiceRow(Api.Service service, Columns columns, bool canAct, Action<string, string> act, Action<string> openLog) : Observable
{
    public Columns Columns => columns;
    public bool CanAct => canAct;
    public string Name => service.Name;
    public string Title => service.Title;
    public string About => service.Description ?? "";
    public bool Failed => service.Failed;
    public bool Running => service.IsRunning;
    public Health Health => Failed ? Health.Offline : Running ? Health.Ok : Health.Pending;
    /// <summary>What has failed offers its restart openly; all else is in the menu.</summary>
    public bool Offers => canAct && Failed;
    public string State => service.StateWords;
    public Brush StateInk => Paint.Brush(service.Failed ? "InkRed" : "InkText3");
    /// <summary>In the colors that hold now.</summary>
    public void Repaint() => Tell(nameof(StateInk));
    public string Sentence => $"{Title}, {State}, {About}";
    public string MenuName => $"More for {Title}";
    public string RestartName => $"Restart {Title}";
    public string LogName => $"Log of {Title}";
    public void Log() => openLog(Name);
    public void Restart() => act(Name, "restart");
    public void Stop() => act(Name, "stop");
    public void Start() => act(Name, "start");
    public void More(object sender, RoutedEventArgs args)
    {
        var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedRight };
        void Add(string text, Action action) { var item = new MenuFlyoutItem { Text = text }; item.Click += (_, _) => action(); menu.Items.Add(item); }
        if (Running) { Add("Restart", Restart); Add("Stop", Stop); } else Add("Start", Start);
        menu.ShowAt((FrameworkElement)sender);
    }
}

/// <summary>What runs on a server, with the failed ones first.</summary>
public sealed partial class ServicesPanel : UserControl, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly string server;
    private readonly CancellationToken left;
    private readonly Action<string> openLog;
    private readonly Columns columns = new(new("name", "Name", 130, 1), new("state", "State", 90, leaves: 1), new("about", "Description", 160, 1.6, leaves: 2), new("acts", "", 176, right: true, sorts: false));
    private List<Api.Service> services = [];

    public ServicesPanel(string server, CancellationToken left, Action<string> openLog)
    {
        (this.server, this.left, this.openLog) = (server, left, openLog);
        InitializeComponent();
        Head.Columns = columns;
        Head.Sorted += Filter;
        Spoken.Follow(List);
        Summary.Text = $"Asking {server}";
        Read();
        Loaded += (_, _) => main.Model.Jobs.PropertyChanged += Changed;
        Unloaded += (_, _) => main.Model.Jobs.PropertyChanged -= Changed;
    }

    /// <summary>The lines stay, and with them what is chosen and how far one has scrolled.</summary>
    public void Redraw() { foreach (var row in List.ItemsSource as List<ServiceRow> ?? []) row.Repaint(); }

    private int going;

    /// <summary>Asks again when something was done to them.</summary>
    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args)
    {
        var now = main.Model.Jobs.Active.Count(r => r.Task == "service" && r.On(server) is { IsOver: false });
        if (now < going) Read();
        going = now;
    }

    private async void Read()
    {
        if (main.Model.Client is not { } client)
        {
            Show([.. Demo.Services(server)], null);
            return;
        }
        Busy.IsActive = true;
        try
        {
            var answer = await client.Services(server, left);
            Show(answer.Items, answer.Live ? null : answer.Error ?? "These are the services as last seen.");
        }
        catch (OperationCanceledException) { /* the page was left */ }
        catch (FleetError problem) { Show([], problem.Message); }
    }

    private void Show(List<Api.Service> now, string? problem)
    {
        services = now;
        Busy.IsActive = false;
        Summary.Text = problem ?? services.Count(s => s.Failed) switch { 0 => $"{services.Count} services", var n => $"{n} of {services.Count} failed" };
        ToolTipService.SetToolTip(Summary, problem);
        Filter();
    }

    private void Find(object sender, TextChangedEventArgs args) => Filter();

    private void Filter()
    {
        var found = services.Where(s => $"{s.Name} {s.Description}".Contains(Search.Text, StringComparison.CurrentCultureIgnoreCase));
        IOrderedEnumerable<Api.Service> By(Func<Api.Service, string> key) => Head.IsDown ? found.OrderByDescending(key, StringComparer.CurrentCultureIgnoreCase) : found.OrderBy(key, StringComparer.CurrentCultureIgnoreCase);
        var sorted = Head.By switch
        {
            "name" => By(s => s.Title), "state" => By(s => s.StateWords), "about" => By(s => s.Description ?? ""),
            _ => found.OrderBy(s => !s.Failed).ThenBy(s => !Known.Matters(s)).ThenBy(s => s.Title, StringComparer.CurrentCultureIgnoreCase),
        };
        List.ItemsSource = sorted.Select(s => new ServiceRow(s, columns, CanAct, Act, openLog)).ToList();
    }

    /// <summary>An older daemon has no jobs, but its own way to do this.</summary>
    private bool CanAct => main.Model.Jobs.Offer("service") is null || main.Model.Jobs.Can("service", server);

    /// <summary>As a job where the daemon has them; it then shows up with all others.</summary>
    private async void Act(string unit, string action)
    {
        if (main.Model.Jobs.Offer("service") is not null)
        {
            if (action == "stop" && !await main.Confirm($"Stop {Known.Service(unit)}?", $"On {server}, right away. Whoever uses it is cut off.", "Stop")) return;
            main.Model.Jobs.Ask("service", [server], ("unit", unit), ("action", action));
            return;
        }
        var (word, done) = action switch { "start" => ("Start", "started"), "stop" => ("Stop", "stopped"), _ => ("Restart", "restarted") };
        if (!await main.Confirm($"{word} {Known.Service(unit)}?", $"On {server}, right away.", word) || main.Model.Client is not { } client) return;
        main.Model.Attempt(async () =>
        {
            await client.Act(server, unit, action, confirm: true);
            Read();
        }, $"{Known.Service(unit)} was {done} on {server}");
    }
}
