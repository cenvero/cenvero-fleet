// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>Which two servers to show beside each other, and what of them.</summary>
public sealed record PairPlace(string First, string Second, Part Part = Part.Summary);

/// <summary>Two servers side by side, always with the same page of both: one bar with the pages above them, and in the head of each half a menu for another server.</summary>
public sealed partial class PairPage : UserControl, IPlace, IDrawn
{
    /// <summary>With less room than this the second one stands below the first.</summary>
    private const double Beside = 600;
    private readonly MainWindow main = MainWindow.Current;
    private readonly SelectorBar bar = new();
    private readonly Grid halves = new(), all;
    private readonly ContentControl none = new() { IsTabStop = false, HorizontalContentAlignment = HorizontalAlignment.Stretch, VerticalAlignment = VerticalAlignment.Top };
    private readonly Border line = new(), top;
    private readonly StackPanel tools = new() { Orientation = Orientation.Horizontal, Spacing = 8 };
    private readonly Button terminals, folders;
    private Half? first, second;
    private Part part;
    private bool isTurning;

    public PairPage()
    {
        AutomationProperties.SetName(bar, "Pages of both servers");
        bar.SelectionChanged += (_, _) => { if (!isTurning && bar.SelectedItem?.Tag is Part now && now != part) Turn(now); };
        terminals = Pane.Act("Both terminals", "\uE756", () => { if (Now is { } two) main.OpenTerminals(two.First, two.Second); });
        folders = Pane.Act("Both folders", "\uE8B7", () => { if (Now is { } two) main.OpenFolders(two.First, two.Second); });
        tools.Children.Add(terminals);
        tools.Children.Add(folders);
        top = new Border { Padding = new(12, 0, 12, 0), BorderThickness = new(0, 0, 0, 1), Child = Bars.Strip(bar) };
        Grid.SetRow(halves, 1);
        all = new Grid { RowDefinitions = { new() { Height = GridLength.Auto }, new() }, Children = { top, halves } };
        Content = new Grid { Children = { all, none } };
        halves.SizeChanged += (_, _) => Fit();
        Redraw();
    }

    /// <summary>For the test: the halves, and which servers they show.</summary>
    internal (Half First, Half Second)? Halves => first is null || second is null ? null : (first, second);
    internal (string First, string Second)? Now => first is null || second is null ? null : (first.Server, second.Server);
    internal Part Shown => part;

    public FrameworkElement? Details => null;
    public UIElement Tools => tools;
    public bool Land() => bar.SelectedItem?.Focus(FocusState.Programmatic) == true;
    public void Redraw() => line.Background = top.BorderBrush = Paint.Brush("Line");

    public void Come(object? what, bool isNew)
    {
        main.Model.PropertyChanged += Changed;
        main.Model.Features.PropertyChanged += Changed;
        if (what is PairPlace wanted) { part = wanted.Part; Keep(wanted.First, wanted.Second); }
        Show();
    }

    public void Leave()
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Features.PropertyChanged -= Changed;
        Clear();
    }

    private void Changed(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName is nameof(AppModel.Servers) or nameof(AppModel.Hello)) Show(); }

    private void Keep(string one, string two)
    {
        main.Preferences.Pair = [one, two];
        if (!Script.Active) main.Preferences.Save();
    }

    /// <summary>What the halves show belongs to their servers, and goes with them.</summary>
    private void Clear()
    {
        first?.Shut();
        second?.Shut();
        (first, second) = (null, null);
        halves.Children.Clear();
    }

    private void Show()
    {
        var two = Pairs.Of(main.Model.Servers, main.Preferences.Pair);
        (all.Visibility, none.Visibility) = two is null ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        tools.Visibility = all.Visibility;
        if (two is not { } pair)
        {
            Clear();
            none.Content = Bars.Beginning("Two servers side by side", "Fleet needs a second server for this. Then you see the same page of both next to each other", Pane.Act("Add a server", null, main.AddServer, main.PrimaryStyle));
            return;
        }
        Offer();
        // What was put side by side by itself is what was put there.
        if (main.Preferences.Pair is not [var one, var other] || (one, other) != pair) Keep(pair.First, pair.Second);
        if (Now is { } now && now == pair) { first!.Show(); second!.Show(); }
        else
        {
            if (first?.Server != pair.First) first = Exchange(first, pair.First);
            if (second?.Server != pair.Second) second = Exchange(second, pair.Second);
            if (!halves.Children.Contains(line)) halves.Children.Add(line);
            Fit();
        }
        terminals.IsEnabled = new[] { pair.First, pair.Second }.All(s => main.Model.HasTerminal(s) && main.Model.Server(s)?.Health != Health.Offline);
        folders.IsEnabled = new[] { pair.First, pair.Second }.All(s => main.Model.Server(s)?.Health != Health.Offline);
    }

    private Half Exchange(Half? old, string server)
    {
        if (old is not null) { old.Shut(); halves.Children.Remove(old); }
        var half = new Half(main, server, part, Turn, to => Change(server, to));
        halves.Children.Add(half);
        return half;
    }

    /// <summary>Another server in the half of this one. When it is in the other half already, both change places.</summary>
    private void Change(string from, string to)
    {
        if (Now is not { } now) return;
        var isFirst = now.First == from;
        var stays = isFirst ? now.Second : now.First;
        if (to == stays) Keep(now.Second, now.First); else if (isFirst) Keep(to, stays); else Keep(stays, to);
        Show();
    }

    /// <summary>The pages this Fleet knows, in the order they have on the page of a server.</summary>
    private void Offer()
    {
        List<Part> there = [.. Enum.GetValues<Part>().Where(p => ServerPage.IsOffered(main.Model, p))];
        if (!there.Contains(part)) part = Part.Summary;
        isTurning = true;
        if (!bar.Items.Select(i => (Part)i.Tag).SequenceEqual(there))
        {
            bar.Items.Clear();
            foreach (var each in there) bar.Items.Add(new SelectorBarItem { Tag = each, Text = ServerPage.Titles[(int)each] });
        }
        bar.SelectedItem = bar.Items.First(i => (Part)i.Tag == part);
        isTurning = false;
    }

    /// <summary>To another page, with both.</summary>
    internal void Turn(Part now)
    {
        if (isTurning) return;
        isTurning = true;
        part = now;
        bar.SelectedItem = bar.Items.FirstOrDefault(i => (Part)i.Tag == now);
        bar.SelectedItem?.StartBringIntoView();
        first?.Page.Choose(now);
        second?.Page.Choose(now);
        isTurning = false;
    }

    /// <summary>Beside each other while there is room, otherwise one above the other.</summary>
    private void Fit()
    {
        if (first is null || second is null || halves.ActualWidth == 0) return;
        var isWide = halves.ActualWidth >= Beside;
        halves.ColumnDefinitions.Clear();
        halves.RowDefinitions.Clear();
        for (var i = 0; i < 3; i++)
        {
            var length = i == 1 ? new GridLength(1) : new GridLength(1, GridUnitType.Star);
            if (isWide) halves.ColumnDefinitions.Add(new() { Width = length }); else halves.RowDefinitions.Add(new() { Height = length });
        }
        foreach (var (at, item) in new FrameworkElement[] { first, line, second }.Index()) { Grid.SetColumn(item, isWide ? at : 0); Grid.SetRow(item, isWide ? 0 : at); }
    }
}

/// <summary>One of the two: whose half it is, a menu for another one, and its page.</summary>
internal sealed partial class Half : Grid, IDrawn
{
    private readonly MainWindow main;
    private readonly StatusSign sign = new() { Margin = new(0, 2, 0, 0) };
    private readonly TextBlock doing = new() { Style = Paint.Style("Plain"), VerticalAlignment = VerticalAlignment.Center };
    private readonly Border head;

    public Half(MainWindow main, string server, Part part, Action<Part> turn, Action<string> change)
    {
        (this.main, Server) = (main, server);
        AutomationProperties.SetName(this, server);
        Chooser = new DropDownButton { Content = server, FontWeight = Microsoft.UI.Text.FontWeights.SemiBold, VerticalAlignment = VerticalAlignment.Center };
        AutomationProperties.SetName(Chooser, $"{server}, show another server here");
        ToolTipService.SetToolTip(Chooser, "Show another server here");
        Chooser.Click += (_, _) =>
        {
            var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedLeft };
            foreach (var other in main.Model.Servers)
            {
                var item = new RadioMenuFlyoutItem { Text = other.Name, GroupName = "server", IsChecked = other.Name == server };
                item.Click += (_, _) => { if (other.Name != server) change(other.Name); };
                menu.Items.Add(item);
            }
            menu.ShowAt(Chooser);
        };
        var only = new Button { Style = Paint.Style("QuietButton"), Width = 32, Height = 32, Padding = default, Content = new FontIcon { Glyph = "\uE740", FontSize = 14 } };
        AutomationProperties.SetName(only, $"Only {server}");
        ToolTipService.SetToolTip(only, $"Show only {server}");
        only.Click += (_, _) => main.Open(server, Page!.Now);
        SetColumn(Chooser, 1);
        SetColumn(doing, 2);
        SetColumn(only, 3);
        head = new Border
        {
            Padding = new(14, 6, 10, 6), BorderThickness = new(0, 0, 0, 1),
            Child = new Grid { ColumnSpacing = 10, ColumnDefinitions = { new() { Width = GridLength.Auto }, new() { Width = GridLength.Auto }, new(), new() { Width = GridLength.Auto } }, Children = { sign, Chooser, doing, only } },
        };
        Page = new ServerPage(turn);
        SetRow(Page, 1);
        RowDefinitions.Add(new() { Height = GridLength.Auto });
        RowDefinitions.Add(new());
        Children.Add(head);
        Children.Add(Page);
        Page.Come(new ServerPlace(server, part), isNew: true);
        Redraw();
    }

    public string Server { get; }
    public ServerPage Page { get; }
    /// <summary>The menu with the other servers.</summary>
    internal DropDownButton Chooser { get; }
    public void Shut() => Page.Leave();

    public void Redraw()
    {
        (head.Background, head.BorderBrush, doing.Foreground) = (Paint.Brush("Field"), Paint.Brush("Line"), Paint.Brush("InkText2"));
        Show();
    }

    /// <summary>How the server is now.</summary>
    public void Show()
    {
        if (main.Model.Server(Server) is not { } server) return;
        sign.Health = server.Health == Health.Ok && main.Model.Insight(Server) is not null ? Health.Attention : server.Health;
        doing.Text = main.Model.Trouble(server) ?? server.Doing;
    }
}
