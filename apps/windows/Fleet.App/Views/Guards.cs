// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Dispatching;
using Microsoft.UI.Xaml.Automation.Peers;

namespace Fleet.App.Views;

/// <summary>The changes that take themselves back unless somebody keeps them, above every page as long as they wait.</summary>
public sealed partial class GuardBars : StackPanel, IDrawn
{
    private readonly DispatcherQueueTimer clock;
    private readonly List<(Feature.Guard Change, InfoBar Bar, Button Keep)> bars = [];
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

    private InfoBar Bar(Feature.Guard change)
    {
        var keep = Pane.Act("Keep it", null, () => Settle(change, keeps: true), "AccentButton");
        List<FrameworkElement> acts = [keep, Pane.Act("Take back now", null, () => Settle(change, keeps: false))];
        if (main!.Model.HasTerminal(change.Server)) acts.Add(Pane.Act(TerminalWindow.Called, TerminalWindow.Glyph, () => main.OpenFloating(change.Server), "BareButton"));
        var bar = Bars.Banner($"{change.Server}: {(string.IsNullOrEmpty(change.Title) ? "a change" : change.Title)}", "", acts);
        AutomationProperties.SetLiveSetting(bar, AutomationLiveSetting.Assertive);
        bars.Add((change, bar, keep));
        return bar;
    }

    /// <summary>How long there still is to look whether everything works.</summary>
    private void Count()
    {
        if (main is null) return;
        foreach (var (change, bar, keep) in bars)
        {
            var left = change.Until is { } end ? Math.Max(0, (int)Math.Round((end - main.Model.Now).TotalSeconds)) : 0;
            bar.Message = left > 0 ? $"Goes back by itself in {left / 60}:{left % 60:00}. Check that you can still sign in, then keep it" : "Is being taken back";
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
