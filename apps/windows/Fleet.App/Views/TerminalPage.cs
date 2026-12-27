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
    /// <summary>Instead of the servers, when none of them could have a shell.</summary>
    private readonly ContentControl closed = new() { IsTabStop = false, HorizontalContentAlignment = HorizontalAlignment.Stretch, VerticalAlignment = VerticalAlignment.Top };
    private string why = "";
    private readonly Dictionary<TabViewItem, (string Server, TerminalPanel Panel)> sessions = [];
    private AboutServer? about;

    public TerminalPage()
    {
        AutomationProperties.SetName(tabs, "Terminals");
        tabs.TabCloseRequested += (_, args) => Close(args.Tab);
        tabs.AddTabButtonClick += (_, _) => Ask();
        tabs.SelectionChanged += (_, _) => ShowSide();
        tells = Pane.Act("Details", null, () => Tell(!main.Preferences.TerminalAbout), "BareButton");
        (tells.Margin, tells.VerticalAlignment, tells.HorizontalAlignment) = (new Thickness(4, 0, 8, 0), VerticalAlignment.Center, HorizontalAlignment.Right);
        tabs.TabStripFooter = tells;
        KeyboardAccelerator add = new() { Key = VirtualKey.T, Modifiers = VirtualKeyModifiers.Control }, close = new() { Key = VirtualKey.W, Modifiers = VirtualKeyModifiers.Control };
        add.Invoked += (_, args) => { args.Handled = true; Ask(); };
        close.Invoked += (_, args) => { args.Handled = true; if (tabs.SelectedItem is TabViewItem tab) Close(tab); };
        KeyboardAccelerators.Add(add);
        KeyboardAccelerators.Add(close);
        KeyboardAcceleratorPlacementMode = KeyboardAcceleratorPlacementMode.Hidden;
        places.Columns = new(new("server", "Server", 160, 0.5, sorts: false), new("group", "Group", 160, 1, sorts: false));
        places.Above = Bars.Head("Open a shell on", "", Pane.Act("Run on several servers", null, () => main.Go("run"), "BareButton"));
        places.Clicked = name => main.OpenTerminal(name);
        Content = new Grid { Children = { places, closed, tabs } };
        Show();
    }

    public FrameworkElement Details => side;
    public bool HasDetails => about is not null && main.Preferences.TerminalAbout;
    public void LetGo() => Tell(false);
    /// <summary>The way to what belongs to the server, for those who want it beside the shell.</summary>
    private readonly Button tells;

    /// <summary>Shows what belongs to the server beside its shell, or gives the shell all the room again.</summary>
    internal void Tell(bool now)
    {
        main.Preferences.TerminalAbout = now;
        if (!Script.Active) main.Preferences.Save();
        ShowSide();
    }
    /// <summary>How many shells are open.</summary>
    public int Count => sessions.Count;

    public void Come(object? what, bool isNew)
    {
        main.Model.PropertyChanged += Changed;
        main.Model.Features.PropertyChanged += RulesChanged;
        main.Model.Facts.Read += Read;
        if (what is string { Length: > 0 } server) Open(server);
        Show();
    }

    public void Leave()
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Features.PropertyChanged -= RulesChanged;
        main.Model.Facts.Read -= Read;
    }

    public void Redraw() { why = ""; Show(); }
    public bool Land() => tabs.SelectedItem is TabViewItem tab && sessions.TryGetValue(tab, out var session) ? session.Panel.Land() : closed.Visibility == Visibility.Visible ? (FocusManager.FindFirstFocusableElement(closed) as Control)?.Focus(FocusState.Programmatic) == true : places.Enter();
    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) { if (args.PropertyName is nameof(AppModel.Servers) or nameof(AppModel.Insights)) Show(); }
    private void RulesChanged(object? sender, System.ComponentModel.PropertyChangedEventArgs args) { if (args.PropertyName == "rules") Show(); }
    private void Read(string server) => about?.Show();

    private IEnumerable<Server> Possible => main.Model.Servers.Where(s => s.Health != Health.Offline && main.Model.HasTerminal(s.Name));

    /// <summary>Nobody can check what is typed into a shell, so a rule for commands keeps all of them closed.</summary>
    private bool IsRuled => (!main.Model.IsDemo || PretendsRules) && main.Model.Features.Rules is var rules && rules.Never.Count + rules.Ask.Count > 0;
    /// <summary>For the pictures: the made-up fleet has rules and shells.</summary>
    internal bool PretendsRules { get; set { field = value; Show(); } }

    /// <summary>Why there is nothing to choose from, and what to do instead.</summary>
    private void ShowClosed(bool none)
    {
        var now = !none ? "" : IsRuled ? "ruled" : !main.Model.Has("terminal") ? "old" : Possible.Any() ? "" : main.Model.Servers.Count == 0 ? "empty" : "none";
        (places.Visibility, closed.Visibility) = (none && now.Length == 0 ? Visibility.Visible : Visibility.Collapsed, now.Length > 0 ? Visibility.Visible : Visibility.Collapsed);
        if (now == why) return;
        why = now;
        const string title = "No server to sign in to", text = "A shell needs a server that answers, that Fleet can connect to and that does not run Windows";
        closed.Content = now switch
        {
            "" => null,
            "ruled" => Bars.Beginning("No shells while there are rules for commands", "What is typed into a shell cannot be checked against them. A command you run from here is checked, and shells open again when there is no rule for commands any more",
                new StackPanel { Orientation = Orientation.Horizontal, Spacing = 6, Children = { Pane.Act("Run a command", null, () => main.Go("run"), main.PrimaryStyle), Pane.Act("See the rules", null, () => main.Go("rules")) } }),
            "old" => Bars.Beginning(title, "Update the Fleet controller in Settings, and terminals show up here"),
            "empty" => Bars.Beginning(title, text, Pane.Act("Add a server", null, main.AddServer, main.PrimaryStyle)),
            _ => Bars.Beginning(title, text),
        };
    }

    private void Show()
    {
        var none = sessions.Count == 0;
        tabs.Visibility = none ? Visibility.Collapsed : Visibility.Visible;
        tabs.IsAddTabButtonVisible = !IsRuled;
        ShowClosed(none);
        if (none)
        {
            places.Show([.. Possible.Select(s => new SheetRow(s.Name, $"{s.Health} {s.Group} {s.Platform}", $"{s.Name}, {s.Group}, {s.Platform}", () => [Cell.Named(new StatusSign { Health = s.Health }, s.Name), Cell.Tip(Cell.Text(s.Group), s.Platform)]))]);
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
        if (IsRuled) return;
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
        AutomationProperties.SetName(tells, $"About {server}");
        ToolTipService.SetToolTip(tells, $"About {server}");
        // Nothing is asked that nobody looks at.
        if (server is not null && main.Preferences.TerminalAbout) { main.Model.Facts.Look(server); about?.Show(); }
        main.FitDetails();
    }
}
