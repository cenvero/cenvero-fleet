// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Input;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>Two servers on which somebody wants to type at the same time.</summary>
public sealed record TerminalPair(string First, string Second);

/// <summary>Terminals in tabs, also two rows of them side by side, with what belongs to their server beside them. They go on while another page is shown.</summary>
public sealed partial class TerminalPage : UserControl, IPlace, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    /// <summary>The tabs, and those beside them.</summary>
    private TabView tabs, others;
    /// <summary>Where somebody works now, and where a new tab goes.</summary>
    private TabView active;
    private readonly Grid both = new();
    private readonly Border line = new();
    private readonly Button split, floats;
    /// <summary>What one can do here. Beside the tabs, but with two rows of tabs in a bar above both, so that each has its whole width.</summary>
    private readonly StackPanel tools;
    private readonly Grid top;
    private readonly Sheet places = new() { Called = "Servers" };
    private readonly ContentControl side = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    /// <summary>Instead of the servers, when none of them could have a shell.</summary>
    private readonly ContentControl closed = new() { IsTabStop = false, HorizontalContentAlignment = HorizontalAlignment.Stretch, VerticalAlignment = VerticalAlignment.Top };
    private string why = "";
    private readonly Dictionary<TabViewItem, (string Server, TerminalPanel Panel)> sessions = [];
    private AboutServer? about;

    public TerminalPage()
    {
        (tabs, others) = (Row("Terminals"), Row("Terminals beside them"));
        active = tabs;
        split = Pane.Act("Second terminal", "\uF57C", Split, "BareButton");
        ToolTipService.SetToolTip(split, "Another terminal beside this one");
        tells = Pane.Act("Details", "\uE946", () => Tell(!main.Preferences.TerminalAbout), "BareButton");
        (tells.Margin, tells.VerticalAlignment, tells.HorizontalAlignment) = (new Thickness(0), VerticalAlignment.Center, HorizontalAlignment.Right);
        split.VerticalAlignment = VerticalAlignment.Center;
        // By its name while there is room: a sign alone is not found.
        floats = Pane.Act(TerminalWindow.Called, TerminalWindow.Glyph, () => { if (Server(active) is { } server) main.OpenFloating(server); });
        (floats.VerticalAlignment, floats.Margin) = (VerticalAlignment.Center, new(4, 0, 8, 0));
        tools = new() { Orientation = Orientation.Horizontal, HorizontalAlignment = HorizontalAlignment.Right, VerticalAlignment = VerticalAlignment.Center, Children = { split, tells, floats } };
        tabs.TabStripFooter = tools;
        var title = new TextBlock { Text = "Two terminals", Style = Paint.Style("Section"), VerticalAlignment = VerticalAlignment.Center, TextWrapping = TextWrapping.NoWrap };
        top = new() { Height = 44, Padding = new(16, 0, 0, 0), Visibility = Visibility.Collapsed, ColumnDefinitions = { new(), new() { Width = GridLength.Auto } }, Children = { title } };
        Grid.SetColumn(tools, 1);
        Grid.SetRow(both, 1);
        KeyboardAccelerator add = new() { Key = VirtualKey.T, Modifiers = VirtualKeyModifiers.Control }, close = new() { Key = VirtualKey.W, Modifiers = VirtualKeyModifiers.Control };
        add.Invoked += (_, args) => { args.Handled = true; Ask(); };
        close.Invoked += (_, args) => { args.Handled = true; if (active.SelectedItem is TabViewItem tab) Close(tab); };
        KeyboardAccelerators.Add(add);
        KeyboardAccelerators.Add(close);
        KeyboardAcceleratorPlacementMode = KeyboardAcceleratorPlacementMode.Hidden;
        places.Columns = new(new("server", "Server", 130, 0.5, sorts: false), new("group", "Group", 120, 1, leaves: 1, sorts: false), new("acts", "", 250, right: true, sorts: false));
        places.Above = Bars.Head("Open a shell on", "", Pane.Act("Run on several servers", null, () => main.Go("run"), "BareButton"));
        places.Clicked = name => main.OpenTerminal(name);
        foreach (var part in new FrameworkElement[] { tabs, line, others }) both.Children.Add(part);
        both.SizeChanged += (_, _) => Fit();
        Grid.SetRowSpan(places, 2);
        Grid.SetRowSpan(closed, 2);
        Content = new Grid { RowDefinitions = { new() { Height = GridLength.Auto }, new() }, Children = { top, places, closed, both } };
        Show();
    }

    private TabView Row(string name)
    {
        var row = new TabView { IsAddTabButtonVisible = true, TabWidthMode = TabViewWidthMode.SizeToContent, CloseButtonOverlayMode = TabViewCloseButtonOverlayMode.Auto, VerticalAlignment = VerticalAlignment.Stretch };
        AutomationProperties.SetName(row, name);
        row.TabCloseRequested += (_, args) => Close(args.Tab);
        row.AddTabButtonClick += (_, _) => { active = row; Ask(); };
        row.SelectionChanged += (_, _) => ShowSide();
        row.GotFocus += (_, _) => { if (active == row) return; active = row; ShowSide(); };
        return row;
    }

    private TabView Of(TabViewItem tab) => others.TabItems.Contains(tab) ? others : tabs;

    /// <summary>A second terminal beside the first: of the server that belongs to it, or none any more.</summary>
    private void Split()
    {
        if (others.TabItems.Count > 0) { foreach (var tab in others.TabItems.OfType<TabViewItem>().ToList()) Close(tab); return; }
        if (tabs.SelectedItem is not TabViewItem now || !sessions.TryGetValue(now, out var session)) return;
        List<Server> possible = [.. Possible];
        // The same server again when it is the only one: that is of use, too.
        if ((Pairs.Partner(possible, session.Server, main.Preferences.Pair) ?? session.Server) is { } other) { active = others; Open(other); }
    }

    /// <summary>Beside each other while there is room, otherwise one above the other.</summary>
    private void Fit()
    {
        var isTwo = others.TabItems.Count > 0;
        (others.Visibility, line.Visibility) = isTwo ? (Visibility.Visible, Visibility.Visible) : (Visibility.Collapsed, Visibility.Collapsed);
        top.Visibility = isTwo && both.Visibility == Visibility.Visible ? Visibility.Visible : Visibility.Collapsed;
        if (isTwo != top.Children.Contains(tools))
        {
            (tabs.TabStripFooter, others.TabStripFooter) = (null, null);
            top.Children.Remove(tools);
            // They have to be let go before they can be somewhere else.
            tabs.UpdateLayout();
            others.UpdateLayout();
        }
        // It is in one place at a time, also when the two rows have changed places.
        if (isTwo) { if (!top.Children.Contains(tools)) top.Children.Add(tools); }
        else if (!ReferenceEquals(tabs.TabStripFooter, tools)) { others.TabStripFooter = null; tabs.TabStripFooter = tools; }
        var isWide = both.ActualWidth >= 640;
        both.ColumnDefinitions.Clear();
        both.RowDefinitions.Clear();
        for (var i = 0; isTwo && i < 3; i++)
        {
            var length = i == 1 ? new GridLength(1) : new GridLength(1, GridUnitType.Star);
            if (isWide) both.ColumnDefinitions.Add(new() { Width = length }); else both.RowDefinitions.Add(new() { Height = length });
        }
        foreach (var (at, part) in new FrameworkElement[] { tabs, line, others }.Index()) { Grid.SetColumn(part, isTwo && isWide ? at : 0); Grid.SetRow(part, isTwo && !isWide ? at : 0); }
        line.Background = Paint.Brush("Line");
        ((TextBlock)((StackPanel)split.Content).Children[1]).Text = isTwo ? "Only one" : "Second terminal";
        AutomationProperties.SetName(split, isTwo ? "Only one terminal" : "Second terminal");
        // In a small window the signs of the others are enough, so that the words of this one have room.
        var room = both.ActualWidth;
        ((StackPanel)split.Content).Children[1].Visibility = room >= 720 ? Visibility.Visible : Visibility.Collapsed;
        ((StackPanel)floats.Content).Children[1].Visibility = room >= 420 ? Visibility.Visible : Visibility.Collapsed;
        ((StackPanel)tells.Content).Children[1].Visibility = room >= 720 ? Visibility.Visible : Visibility.Collapsed;
        floats.IsEnabled = !IsRuled;
        ToolTipService.SetToolTip(floats, IsRuled ? TerminalPanel.Ruled : $"A second shell on this server in a window of its own. It stays while you do something else ({TerminalWindow.Keys})");
    }

    /// <summary>A shell on each of two servers. One that is open already is used again.</summary>
    private void Open(TerminalPair two)
    {
        foreach (var (row, server) in new[] { (tabs, two.First), (others, two.Second) })
        {
            if (row.TabItems.OfType<TabViewItem>().FirstOrDefault(t => sessions.TryGetValue(t, out var s) && s.Server == server && s.Panel.EndedBecause is null) is { } known) { row.SelectedItem = known; continue; }
            active = row;
            Open(server);
        }
        active = tabs;
        Show();
    }

    /// <summary>The server on which somebody types now.</summary>
    internal string? Here => Server(active);
    /// <summary>For the test: the rows of tabs that are seen, and what stands beside or above them.</summary>
    internal (IReadOnlyList<TabView> Rows, FrameworkElement Tools) Shown => (others.TabItems.Count > 0 ? [tabs, others] : [tabs], tools);
    internal void WorkIn(TabView row) => active = row;
    /// <summary>For the test: whose shells are seen now.</summary>
    internal (string? First, string? Second) Seen => (Server(tabs), others.TabItems.Count > 0 ? Server(others) : null);
    private string? Server(TabView row) => row.SelectedItem is TabViewItem tab && sessions.TryGetValue(tab, out var session) ? session.Server : null;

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
        if (what is TerminalPair two) Open(two);
        Show();
    }

    public void Leave()
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Features.PropertyChanged -= RulesChanged;
        main.Model.Facts.Read -= Read;
    }

    public void Redraw() { why = ""; Show(); }
    public bool Land() => active.SelectedItem is TabViewItem tab && sessions.TryGetValue(tab, out var session) ? session.Panel.Land() : closed.Visibility == Visibility.Visible ? (FocusManager.FindFirstFocusableElement(closed) as Control)?.Focus(FocusState.Programmatic) == true : places.Enter();
    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) { if (args.PropertyName is nameof(AppModel.Servers) or nameof(AppModel.Insights)) Show(); }
    private void RulesChanged(object? sender, System.ComponentModel.PropertyChangedEventArgs args) { if (args.PropertyName == "rules") Show(); }
    private void Read(string server) => about?.Show();

    private IEnumerable<Server> Possible => main.Model.Servers.Where(s => s.Health != Health.Offline && main.Model.HasTerminal(s.Name));

    /// <summary>Nobody can check what is typed into a shell, so a rule for commands keeps all of them closed.</summary>
    private bool IsRuled => main.Model.IsRuled || PretendsRules;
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
        both.Visibility = none ? Visibility.Collapsed : Visibility.Visible;
        tabs.IsAddTabButtonVisible = others.IsAddTabButtonVisible = !IsRuled;
        // Whoever closes the last one at the left goes on with those that were beside it.
        if (tabs.TabItems.Count == 0 && others.TabItems.Count > 0)
            (tabs, others) = (others, tabs);
        if (others.TabItems.Count == 0) active = tabs;
        Fit();
        ShowClosed(none);
        if (none)
        {
            places.Show([.. Possible.Select(s => new SheetRow(s.Name, $"{s.Health} {s.Group} {s.Platform}", $"{s.Name}, {s.Group}, {s.Platform}", () => [Cell.Named(new StatusSign { Health = s.Health }, s.Name), Cell.Tip(Cell.Text(s.Group), s.Platform), Ways(s.Name)]))]);
            places.Picked = null;
        }
        foreach (var (tab, session) in sessions) Label(tab, session);
        ShowSide();
    }

    /// <summary>Both ways to a shell: in a tab here, or in a window of its own.</summary>
    private StackPanel Ways(string server)
    {
        var open = Pane.Act("Open", null, () => main.OpenTerminal(server));
        var floating = Pane.Act(TerminalWindow.Called, TerminalWindow.Glyph, () => main.OpenFloating(server));
        AutomationProperties.SetName(open, $"Open a shell on {server}");
        AutomationProperties.SetName(floating, $"{TerminalWindow.Called} on {server}");
        ToolTipService.SetToolTip(floating, TerminalWindow.About);
        return new() { Orientation = Orientation.Horizontal, Spacing = 8, HorizontalAlignment = HorizontalAlignment.Right, VerticalAlignment = VerticalAlignment.Center, Children = { open, floating } };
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
        if (menu.Items.Count > 0) menu.ShowAt(active, new Microsoft.UI.Xaml.Controls.Primitives.FlyoutShowOptions { Position = new(Math.Min(active.ActualWidth - 40, 60 + 130 * active.TabItems.Count), 38) });
    }

    private void Open(string server)
    {
        var panel = new TerminalPanel { TakesFocus = true };
        var tab = new TabViewItem { Content = panel, IconSource = null };
        sessions[tab] = (server, panel);
        panel.Floats += main.OpenFloating;
        panel.Changed += () => { if (sessions.TryGetValue(tab, out var session)) Label(tab, session); };
        var started = false;
        panel.Loaded += (_, _) => { if (!started) { started = true; panel.Open(server, main.Model.Client); } };
        active.TabItems.Add(tab);
        active.SelectedItem = tab;
        Show();
        main.ShowTerminals();
    }

    private void Close(TabViewItem tab)
    {
        if (!sessions.Remove(tab, out var session)) return;
        _ = session.Panel.Shut();
        Of(tab).TabItems.Remove(tab);
        Show();
        main.ShowTerminals();
    }

    /// <summary>Ends all shells, before the app ends.</summary>
    public Task Shut() => Task.WhenAll([.. sessions.Values.Select(s => s.Panel.Shut())]);

    /// <summary>For the test and the pictures: the shell on a server.</summary>
    internal TerminalPanel? Panel(string server) => sessions.Values.FirstOrDefault(s => s.Server == server).Panel;
    internal void Close(string server) { if (sessions.LastOrDefault(s => s.Value.Server == server).Key is { } tab) Close(tab); }

    private string? beside;

    private void ShowSide()
    {
        var server = Server(active);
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
