// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

public sealed partial class ServiceRow(Api.Service service, Action<string, string> act)
{
    public string Name => service.Name;
    public string About => service.Description ?? "";
    public bool Failed => service.Failed;
    public bool Running => !service.Failed && service.ActiveState == "active";
    public bool Resting => !Failed && !Running;
    public bool NotRunning => !Running;
    public string State => service.Failed ? "Failed" : service.SubState.Length > 0 ? char.ToUpperInvariant(service.SubState[0]) + service.SubState[1..] : service.ActiveState;
    public Style StateLook => Controls.Paint.Style(service.Failed ? "QuietAlarm" : "Quiet");
    public string Sentence => $"{Name}, {State}, {About}";
    public string MenuName => $"Actions for {Name}";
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
    }

    private async void Read()
    {
        if (main.Model.Client is not { } client)
        {
            Show([.. Demo.Services], null);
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
        Summary.Text = problem ?? $"{services.Count} services, {services.Count(s => s.Failed)} failed";
        ToolTipService.SetToolTip(Summary, problem);
        Filter();
    }

    private void Find(AutoSuggestBox sender, AutoSuggestBoxTextChangedEventArgs args) => Filter();

    private void Filter() => List.ItemsSource = services
        .Where(s => (s.Name + " " + s.Description).Contains(Search.Text, StringComparison.CurrentCultureIgnoreCase))
        .OrderBy(s => !s.Failed).ThenBy(s => !s.Tracked).ThenBy(s => s.Name, StringComparer.Ordinal)
        .Select(s => new ServiceRow(s, Act)).ToList();

    private async void Act(string unit, string action)
    {
        var word = char.ToUpperInvariant(action[0]) + action[1..];
        if (!await main.Confirm($"{word} {unit}?", $"On {server}, right away.", word) || main.Model.Client is not { } client) return;
        main.Model.Attempt(async () =>
        {
            await client.Act(server, unit, action, confirm: true);
            Read();
        }, $"{unit}: {action} done");
    }
}
