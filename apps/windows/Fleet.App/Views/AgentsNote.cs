// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>Fleet's own programs on the servers, when some are older than Fleet itself.</summary>
internal sealed partial class AgentsNote : UserControl, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly Note old = new(), waiting = new(above: 6), said = new(), problem = new(ink: "InkRed", above: 8);
    private readonly StackPanel going;
    /// <summary>What became of each server, when it did not work everywhere.</summary>
    private readonly ContentControl details = new() { IsTabStop = false, HorizontalContentAlignment = HorizontalAlignment.Stretch };
    private readonly Border line;
    private readonly Button update;
    private bool isBusy;

    public AgentsNote()
    {
        IsTabStop = false;
        update = Pane.Act("Update them", null, Update);
        update.Margin = new Thickness(0, 10, 0, 0);
        going = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 9, Margin = new Thickness(0, 10, 0, 0), Visibility = Visibility.Collapsed, Children = { new StatusSign { State = JobState.Running }, said } };
        line = new Border
        {
            BorderThickness = new Thickness(0, 1, 0, 0), Padding = new Thickness(24, 14, 24, 16),
            Child = new StackPanel { MaxWidth = 560, HorizontalAlignment = HorizontalAlignment.Left, Children = { new TextBlock { Text = "Fleet’s own agents", Style = Paint.Style("Label"), Margin = new Thickness(0, 0, 0, 5) }, old, waiting, update, going, problem, details } },
        };
        Content = line;
        Loaded += (_, _) => { main.Model.Features.PropertyChanged += Changed; Show(); };
        Unloaded += (_, _) => main.Model.Features.PropertyChanged -= Changed;
        Redraw();
        Show();
    }

    public void Redraw() => line.BorderBrush = Paint.Brush("Line");
    private void Changed(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName == "agents") Show(); }

    private List<Feature.Agent> In(string state) => [.. (main.Model.Features.Agents?.Agents ?? []).Where(a => a.State == state)];

    private void Show()
    {
        var (behind, ready) = (In("old"), In("waiting"));
        old.Text = behind.Count == 0 ? "" : $"{(behind.Count == 1 ? "One server has" : $"{behind.Count} servers have")} an older agent than Fleet {main.Model.Features.Agents!.Version}: {string.Join(", ", behind.Take(5).Select(a => a.Server))}{(behind.Count > 5 ? $" and {behind.Count - 5} more" : "")}";
        waiting.Text = ready.Count == 0 ? "" : $"{string.Join(", ", ready.Select(a => a.Server))}: the new agent is there and begins with the next restart";
        ((TextBlock)update.Content).Text = behind.Count == 1 ? "Update it" : "Update them";
        AutomationProperties.SetName(update, behind.Count == 1 ? $"Update the agent of {behind[0].Server}" : "Update the old agents");
        update.Visibility = behind.Count > 0 && !isBusy ? Visibility.Visible : Visibility.Collapsed;
        update.IsEnabled = behind.Exists(a => !a.Offline);
        going.Visibility = isBusy ? Visibility.Visible : Visibility.Collapsed;
        Visibility = behind.Count + ready.Count > 0 || isBusy || problem.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
    }

    /// <summary>One server after the other; the first that does not work ends it.</summary>
    private async void Update()
    {
        List<string> names = [.. In("old").Where(a => !a.Offline).Select(a => a.Server)];
        if (isBusy || names.Count == 0) return;
        (isBusy, problem.Text, said.Text, details.Content) = (true, "", "Waiting for Fleet", null);
        Show();
        try
        {
            var id = "";
            await main.Carry(async (client, yes) => id = await client.UpdateAgents(names, yes), Wording.Where(names, main.Model.Servers));
            await main.Model.Client!.Steps("/api/app/agents/stream", id, Tell);
            main.Model.Notice = new(names.Count == 1 ? $"{names[0]} has the new agent" : $"{names.Count} servers have the new agent");
        }
        catch (OperationCanceledException) { /* without a yes nothing is done */ }
        catch (FleetError wrong) { (problem.Text, details.Content) = (wrong.Message, wrong.Details is { } each ? ServerMenu.Details(each) : null); }
        isBusy = false;
        await Look();
        Show();
    }

    internal void Tell(Step step) => said.Text = $"{(string.IsNullOrEmpty(step.Summary) ? "Updating the agents" : step.Summary)}{(step is { Done: int done, Total: int total } ? $", {done} of {total}" : "")}";

    private async Task Look()
    {
        try { await main.Model.Features.Refresh(["agents"]); }
        catch (FleetError) { /* the connection is gone, which the window says */ }
    }

    /// <summary>For the pictures: how it looks half way.</summary>
    internal void Pretend(Step step)
    {
        isBusy = true;
        Tell(step);
        Show();
    }
}
