// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Collections.ObjectModel;
using Microsoft.UI.Xaml.Input;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>A command and what it said.</summary>
public sealed partial class Exchange(string command) : Observable
{
    public string Command { get; } = "> " + command;
    public string Output { get; set => Set(ref field, value); } = "…";
}

/// <summary>
/// Single commands on one server, where there can be no terminal: on Windows
/// servers, whose agent has no shell. Everything the daemon offers for commands holds,
/// such as rules, approvals and the audit log.
/// </summary>
public sealed partial class CommandPanel : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly ObservableCollection<Exchange> said = [];
    private readonly List<string> before = [];
    private readonly string server;
    private readonly CancellationToken left;
    private int recalled;

    public CommandPanel(string server, CancellationToken left)
    {
        (this.server, this.left) = (server, left);
        InitializeComponent();
        Said.ItemsSource = said;
        Hint.Text = (main.Model.Server(server) is { IsWindows: true } ? "Windows servers have no terminal in Fleet." : "This controller has no terminals.") + " Commands run one at a time, each in a shell of its own.";
        Line.PlaceholderText = "hostname";
        AutomationProperties.SetName(Line, $"Command on {server}");
    }

    /// <summary>For the test.</summary>
    internal string LastOutput => said.LastOrDefault()?.Output ?? "";
    internal void Enter(string command) { Line.Text = command; Run(this, new RoutedEventArgs()); }

    private void Key(object sender, KeyRoutedEventArgs args)
    {
        switch (args.Key)
        {
            case VirtualKey.Enter: Run(sender, args); break;
            case VirtualKey.Up or VirtualKey.Down when before.Count > 0:
                recalled = Math.Clamp(recalled + (args.Key == VirtualKey.Up ? -1 : 1), 0, before.Count);
                Line.Text = recalled < before.Count ? before[recalled] : "";
                Line.SelectionStart = Line.Text.Length;
                break;
            default: return;
        }
        args.Handled = true;
    }

    private async void Run(object sender, RoutedEventArgs args)
    {
        var command = Line.Text.Trim();
        if (command.Length == 0 || main.Model.Client is not { } client || !RunButton.IsEnabled) return;
        before.Add(command);
        recalled = before.Count;
        Line.Text = "";
        RunButton.IsEnabled = false;
        var exchange = new Exchange(command);
        said.Add(exchange);
        try
        {
            exchange.Output = await Answer(client, command);
        }
        catch (OperationCanceledException) { /* the page was left */ }
        catch (FleetError problem) { exchange.Output = problem.Message; }
        finally { RunButton.IsEnabled = true; }
        UpdateLayout();
        Scroller.ChangeView(null, Scroller.ScrollableHeight, null);
    }

    private async Task<string> Answer(FleetClient client, string command)
    {
        string id;
        try { id = await client.Run(command, [server]); }
        catch (FleetError wants) when (wants.WantsConfirmation)
        {
            if (!await main.Confirm("Run this command?", wants.Message, "Run it")) return "Not run.";
            id = await client.Run(command, [server], confirm: true);
        }
        await foreach (var item in client.Stream("/api/app/exec/stream", left, ("id", id))) if (item.Event == "done") break;
        var answer = (await client.Exec(id, left)).Groups.FirstOrDefault()?.ToAnswer();
        return answer switch
        {
            null => "No answer.",
            { Status: "staged" } => "This waits for approval now.",
            { Output.Length: 0 } => answer.ExitCode == 0 ? "Done, without any output." : $"It ended with exit code {answer.ExitCode}.",
            _ => answer.Output,
        };
    }
}
