// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Dispatching;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Documents;

namespace Fleet.App.Views;

/// <summary>The changes that take themselves back unless somebody keeps them, above every page as long as they wait.</summary>
public sealed partial class GuardBars : StackPanel, IDrawn
{
    private readonly DispatcherQueueTimer clock;
    private readonly List<(Feature.Guard Change, TextBlock Words, Button Keep)> bars = [];
    private MainWindow? main;
    private string shown = "";

    public GuardBars()
    {
        clock = DispatcherQueue.CreateTimer();
        clock.Interval = TimeSpan.FromSeconds(1);
        clock.Tick += (_, _) => Count();
    }

    public void Show(MainWindow window)
    {
        main = window;
        var waiting = window.Model.Features.Waiting;
        var now = string.Join('|', waiting.Select(g => g.Id));
        if (now == shown)
        {
            for (var i = 0; i < bars.Count; i++) bars[i] = bars[i] with { Change = waiting[i] };
            return;
        }
        shown = now;
        Children.Clear();
        bars.Clear();
        foreach (var change in waiting) Children.Add(Bar(change));
        Count();
        if (bars.Count > 0) { clock.Start(); Motion.Enter(this, 0, -12, Motion.Side); } else clock.Stop();
    }

    public void Redraw() { shown = "-"; if (main is not null) Show(main); }

    private Border Bar(Feature.Guard change)
    {
        var words = new TextBlock { Style = Paint.Style("Plain"), TextWrapping = TextWrapping.Wrap, VerticalAlignment = VerticalAlignment.Center };
        AutomationProperties.SetLiveSetting(words, AutomationLiveSetting.Assertive);
        words.Inlines.Add(new Run { Text = $"{change.Server}: {(string.IsNullOrEmpty(change.Title) ? "a change" : change.Title)}", FontWeight = Microsoft.UI.Text.FontWeights.Medium });
        words.Inlines.Add(new Run { Foreground = Paint.Brush("InkText2") });
        var keep = Pane.Act("Keep it", null, () => Settle(change, keeps: true), "AccentButton");
        var acts = new StackPanel
        {
            Orientation = Orientation.Horizontal, Spacing = 6, VerticalAlignment = VerticalAlignment.Center,
            Children = { Pane.Act("Take back now", null, () => Settle(change, keeps: false), "BareButton"), keep },
        };
        if (main!.Model.HasTerminal(change.Server)) acts.Children.Insert(0, Pane.Act("Open a second shell", null, () => main.OpenTerminal(change.Server)));
        Grid.SetColumn(words, 1);
        Grid.SetColumn(acts, 2);
        bars.Add((change, words, keep));
        return new Border
        {
            MinHeight = 44, Padding = new Thickness(32, 7, 24, 8), Background = Paint.Brush("AmberWash"), BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 0, 0, 1),
            Child = new Grid { ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { new StatusSign { Health = Health.Attention }, words, acts } },
        };
    }

    /// <summary>How long there still is to look whether everything works.</summary>
    private void Count()
    {
        if (main is null) return;
        foreach (var (change, words, keep) in bars)
        {
            var left = change.Until is { } end ? Math.Max(0, (int)Math.Round((end - main.Model.Now).TotalSeconds)) : 0;
            ((Run)words.Inlines[1]).Text = left > 0 ? $"  goes back by itself in {left / 60}:{left % 60:00}. Check that you can still sign in, then keep it" : "  is being taken back";
            keep.IsEnabled = left > 0;
        }
    }

    private void Settle(Feature.Guard change, bool keeps) => main!.Model.Attempt(async () =>
    {
        if (main.Model.Client is not { } client) return;
        await (keeps ? client.KeepGuard(change.Id) : client.UndoGuard(change.Id));
        await main.Model.Features.Refresh(["guards", "ports", "drift"]);
    }, keeps ? "It stays" : "It is as it was");
}

/// <summary>A command that is taken back by another one unless somebody keeps what it did.</summary>
internal sealed partial class GuardDialog : FormDialog
{
    private readonly string server;
    private string command = "", undo = "";
    private int minutes = 5;

    public GuardDialog(string server) : base($"Try something risky on {server}", "The server runs your command. Unless you say in time that all is well, it takes it back by itself, even if you can no longer reach it", "Try it")
    {
        this.server = server;
        var first = Fields.Text("", text => { command = text.Trim(); Check(); }, "What you want to try", "ufw --force enable", isCode: true);
        Form.Children.Add(Pane.Field("What you want to try", first, above: 16));
        Form.Children.Add(Pane.Field("What takes it back", Fields.Text("", text => { undo = text.Trim(); Check(); }, "What takes it back", "ufw disable", isCode: true), above: 14));
        Form.Children.Add(Pane.Field("Back by itself after so many minutes", Fields.Number(minutes, now => { minutes = now ?? 5; Check(); }, "Back by itself after so many minutes", 1, 60), above: 14));
        Opened += (_, _) => first.Focus(FocusState.Programmatic);
        Check();
    }

    protected override bool Ready => command.Length > 0 && undo.Length > 0;

    protected override async Task Do(FleetClient client, bool yes)
    {
        await client.StartGuard(new(server, "Guarded change", command, undo, minutes, yes));
        await Main.Model.Features.Refresh(["guards"]);
    }
}
