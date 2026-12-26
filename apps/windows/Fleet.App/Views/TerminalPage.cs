// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Input;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>Terminals in tabs, with what belongs to their server beside them. They go on while another page is shown.</summary>
public sealed partial class TerminalPage : UserControl, IPlace, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly TabView tabs = new() { IsAddTabButtonVisible = true, TabWidthMode = TabViewWidthMode.SizeToContent, CloseButtonOverlayMode = TabViewCloseButtonOverlayMode.Auto, VerticalAlignment = VerticalAlignment.Stretch };
    private readonly Sheet places = new() { Called = "Servers" };
    private readonly ContentControl side = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private readonly Dictionary<TabViewItem, (string Server, TerminalPanel Panel)> sessions = [];
    private AboutServer? about;

    public TerminalPage()
    {
        AutomationProperties.SetName(tabs, "Terminals");
        tabs.TabCloseRequested += (_, args) => Close(args.Tab);
        tabs.AddTabButtonClick += (_, _) => Ask();
        tabs.SelectionChanged += (_, _) => ShowSide();
        KeyboardAccelerator add = new() { Key = VirtualKey.T, Modifiers = VirtualKeyModifiers.Control }, close = new() { Key = VirtualKey.W, Modifiers = VirtualKeyModifiers.Control };
        add.Invoked += (_, args) => { args.Handled = true; Ask(); };
        close.Invoked += (_, args) => { args.Handled = true; if (tabs.SelectedItem is TabViewItem tab) Close(tab); };
        KeyboardAccelerators.Add(add);
        KeyboardAccelerators.Add(close);
        KeyboardAcceleratorPlacementMode = KeyboardAcceleratorPlacementMode.Hidden;
        places.Columns = new(new("server", "Server", 160, 0.5, sorts: false), new("group", "Group", 110, 0.3, sorts: false), new("system", "System", 140, 1, leaves: 1, sorts: false));
        places.Above = Bars.Head("Open a shell on", "", Pane.Act("Run on several servers", null, () => main.Go("run"), "BareButton"));
        places.Clicked = name => main.OpenTerminal(name);
        Content = new Grid { Children = { places, tabs } };
        Show();
    }

    public FrameworkElement Details => side;
    /// <summary>How many shells are open.</summary>
    public int Count => sessions.Count;

    public void Come(object? what, bool isNew)
    {
        main.Model.PropertyChanged += Changed;
        main.Model.Facts.Read += Read;
        if (what is string { Length: > 0 } server) Open(server);
        Show();
    }

    public void Leave()
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Facts.Read -= Read;
    }

    public void Redraw() => Show();
    public bool Land() => tabs.SelectedItem is TabViewItem tab && sessions.TryGetValue(tab, out var session) ? session.Panel.Land() : places.Enter();
    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) { if (args.PropertyName is nameof(AppModel.Servers) or nameof(AppModel.Insights)) Show(); }
    private void Read(string server) => about?.Show();

    private IEnumerable<Server> Possible => main.Model.Servers.Where(s => s.Health != Health.Offline && main.Model.HasTerminal(s.Name));

    private void Show()
    {
        var none = sessions.Count == 0;
        (places.Visibility, tabs.Visibility) = none ? (Visibility.Visible, Visibility.Collapsed) : (Visibility.Collapsed, Visibility.Visible);
        if (none)
        {
            places.Empty = Bars.Beginning("No server has a shell to offer", main.Model.Has("terminal") ? "A shell opens on Linux servers that answer" : "Update the Fleet controller in Settings, and terminals show up here");
            places.Show([.. Possible.Select(s => new SheetRow(s.Name, $"{s.Health} {s.Group} {s.Platform}", $"{s.Name}, {s.Group}, {s.Platform}", () => [Cell.Named(new StatusSign { Health = s.Health }, s.Name), Cell.Text(s.Group), Cell.Text(s.Platform, "InkText3")]))]);
            places.Picked = null;
        }
        foreach (var (tab, session) in sessions) Label(tab, session);
        ShowSide();
    }

    /// <summary>Whoever types has to know where: the name and the group.</summary>
    private void Label(TabViewItem tab, (string Server, TerminalPanel Panel) session)
    {
        var group = main.Model.Server(session.Server)?.Group ?? "";
        var words = new TextBlock { Style = Paint.Style("Plain"), VerticalAlignment = VerticalAlignment.Center };
        words.Inlines.Add(new Microsoft.UI.Xaml.Documents.Run { Text = session.Server });
        if (group.Length > 0) words.Inlines.Add(new Microsoft.UI.Xaml.Documents.Run { Text = $"  {group}", Foreground = Paint.Brush("InkText3") });
        var ended = session.Panel.EndedBecause is not null;
        tab.Header = ended ? new StackPanel { Orientation = Orientation.Horizontal, Spacing = 7, Children = { new StatusSign { State = JobState.Pending }, words } } : words;
        AutomationProperties.SetName(tab, $"{session.Server}, {group}{(ended ? ", ended" : "")}");
    }

    private void Ask()
    {
        var menu = new MenuFlyout();
        foreach (var server in Possible)
        {
            var item = new MenuFlyoutItem { Text = server.Name };
            item.Click += (_, _) => Open(server.Name);
            menu.Items.Add(item);
        }
        if (menu.Items.Count > 0) menu.ShowAt(tabs, new Microsoft.UI.Xaml.Controls.Primitives.FlyoutShowOptions { Position = new(Math.Min(tabs.ActualWidth - 40, 60 + 130 * sessions.Count), 38) });
    }

    private void Open(string server)
    {
        var panel = new TerminalPanel { TakesFocus = true };
        var tab = new TabViewItem { Content = panel, IconSource = null };
        sessions[tab] = (server, panel);
        panel.Changed += () => { if (sessions.TryGetValue(tab, out var session)) Label(tab, session); };
        var started = false;
        panel.Loaded += (_, _) => { if (!started) { started = true; panel.Open(server, main.Model.Client); } };
        tabs.TabItems.Add(tab);
        tabs.SelectedItem = tab;
        Show();
        main.ShowTerminals();
    }

    private void Close(TabViewItem tab)
    {
        if (!sessions.Remove(tab, out var session)) return;
        session.Panel.Shut();
        tabs.TabItems.Remove(tab);
        Show();
        main.ShowTerminals();
    }

    /// <summary>Ends all shells, before the app ends.</summary>
    public void Shut() { foreach (var (_, panel) in sessions.Values) panel.Shut(); }

    /// <summary>For the test and the pictures: the shell on a server.</summary>
    internal TerminalPanel? Panel(string server) => sessions.Values.FirstOrDefault(s => s.Server == server).Panel;
    internal void Close(string server) { if (sessions.LastOrDefault(s => s.Value.Server == server).Key is { } tab) Close(tab); }

    private string? beside;

    private void ShowSide()
    {
        var server = tabs.SelectedItem is TabViewItem tab && sessions.TryGetValue(tab, out var session) ? session.Server : null;
        if (server != beside || about is null && server is not null)
        {
            beside = server;
            about = server is null ? null : new AboutServer(server, folder => main.Open(server, Part.Files, folder), isBeside: true);
            side.Content = about;
        }
        if (server is not null) main.Model.Facts.Look(server);
        about?.Show();
    }
}
