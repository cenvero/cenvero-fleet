// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

public sealed partial class ServiceRow(Api.Service service, bool canAct, Action<string, string> act)
{
    public bool CanAct => canAct;
    public string Name => service.Name;
    public string Title => service.Title;
    public string About => service.Description ?? "";
    public bool Failed => service.Failed;
    public bool Running => service.IsRunning;
    public Health Health => Failed ? Health.Attention : Running ? Health.Ok : Health.Pending;
    public bool HasAbout => About.Length > 0;
    public bool NotRunning => !Running;
    public string State => service.Failed ? "Failed" : service.StateWords;
    public Style StateLook => Controls.Paint.Style(service.Failed ? "QuietAlarm" : "Quiet");
    public string Sentence => $"{Title}, {State}, {About}";
    public string MenuName => $"Actions for {Title}";
    public void Restart() => act(Name, "restart");
    public void Stop() => act(Name, "stop");
    public void Start() => act(Name, "start");
}

/// <summary>What runs on a server, with the failed ones first.</summary>
public sealed partial class ServicesPanel : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly string server;
    private readonly CancellationToken left;
    private List<Api.Service> services = [];

    public ServicesPanel(string server, CancellationToken left)
    {
        (this.server, this.left) = (server, left);
        InitializeComponent();
        Summary.Text = $"Asking {server}";
        Read();
        Loaded += (_, _) => main.Model.Jobs.PropertyChanged += Changed;
        Unloaded += (_, _) => main.Model.Jobs.PropertyChanged -= Changed;
    }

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
        Summary.Text = problem ?? services.Count(s => s.Failed) switch { 0 => $"{services.Count} services, all of them fine", 1 => $"{services.Count} services, one has failed", var n => $"{services.Count} services, {n} have failed" };
        ToolTipService.SetToolTip(Summary, problem);
        Filter();
    }

    private void Find(AutoSuggestBox sender, AutoSuggestBoxTextChangedEventArgs args) => Filter();

    private void Filter() => List.ItemsSource = services
        .Where(s => (s.Title + " " + s.Name + " " + s.Description).Contains(Search.Text, StringComparison.CurrentCultureIgnoreCase))
        .OrderBy(s => !s.Failed).ThenBy(s => !Known.Matters(s)).ThenBy(s => s.Title, StringComparer.CurrentCultureIgnoreCase)
        .Select(s => new ServiceRow(s, CanAct, Act)).ToList();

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
