// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Collections.ObjectModel;
using Fleet.App.Controls;
using Microsoft.UI.Xaml.Controls.Primitives;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>A server as a line of the table.</summary>
public sealed partial class ServerLine(string name, Columns columns) : Observable
{
    public string Name { get; } = name;
    public Columns Columns { get; } = columns;
    public Server Server { get; private set; } = null!;
    public Health Health { get; private set; }
    public string Role { get; private set; } = "";
    public Brush RoleInk => Paint.Brush(Health == Health.Offline ? "InkRed" : "InkText2");
    /// <summary>Its role and its readings have no news when it is lost, so that is said over all of them.</summary>
    public int Reach => Health == Health.Offline ? 4 : 1;
    public Reading Cpu { get; private set; }
    public Reading Memory { get; private set; }
    public Reading Disk { get; private set; }
    public IReadOnlyList<double?>? Day { get; private set; }
    /// <summary>How many updates there are; null when nobody has asked.</summary>
    public int? Behind { get; private set; }
    public string Updates => Behind?.ToString(System.Globalization.CultureInfo.CurrentCulture) ?? "–";
    public Brush UpdatesInk => Paint.Brush(Behind > 0 ? "InkText2" : "InkText3");
    public string Spoken => Health == Health.Offline ? $"{Name}, {Role}" : $"{Name}, {Role}, CPU {Cpu.Words}, memory {Memory.Words}, disk {Disk.Words}, {(Behind is { } n ? $"{n} updates" : "updates unknown")}";

    /// <summary>Takes over what is known now.</summary>
    public void Update(AppModel model, Server server)
    {
        var day = model.Day(Name);
        var health = server.Health == Health.Ok && model.Insight(Name) is not null ? Health.Attention : server.Health;
        var row = UpdateRow.Of(server, model.Jobs.Runs);
        int? behind = row.Newest is null || health == Health.Offline ? null : row.Count;
        if (server == Server && health == Health && behind == Behind && ReferenceEquals(day?.Load, Day)) return;
        (Server, Health, Behind, Day) = (server, health, behind, day?.Load);
        Role = health == Health.Offline ? model.Trouble(server) ?? "" : server.Doing;
        (Cpu, Memory, Disk) = (Reading.Of(server.Cpu, Limits.Cpu, day?.Load), Reading.Of(server.Memory, Limits.Memory, day?.Memory), Reading.Of(server.Disk, Limits.Disk, day?.Disk));
        Tell("");
    }

    /// <summary>Its colors are chosen again.</summary>
    public void Repaint() => Tell("");
}

/// <summary>The servers of a group, with their number.</summary>
public sealed partial class LineGroup : ObservableCollection<ServerLine>
{
    public LineGroup(string key)
    {
        Key = key;
        CollectionChanged += (_, _) => OnPropertyChanged(new System.ComponentModel.PropertyChangedEventArgs(nameof(Words)));
    }

    public string Key { get; }
    public string Words => $"{Count}";
}

/// <summary>
/// All servers below each other: their readings on one scale, so that they can be compared at a
/// glance. Arrows move, Return opens, Escape picks none; a click on a column sorts by it.
/// </summary>
public sealed partial class ServerTable : UserControl, IDrawn
{
    private const string Marks = ". The line marks the limit, the pale band where it usually is";
    private readonly MainWindow main = MainWindow.Current;
    private readonly TableHead head = new();
    private readonly Dictionary<string, ServerLine> lines = [];
    private readonly ObservableCollection<LineGroup> groups = [];
    private readonly ObservableCollection<ServerLine> flat = [];
    private readonly StackPanel above = new();
    private IReadOnlyList<Server> servers = [];
    private bool grouped, changing;

    public ServerTable()
    {
        InitializeComponent();
        Columns = new(
            new("name", "Name", 150, 1), new("role", "Role", 100, 1.3, leaves: 1), new("cpu", "CPU", 97, right: true, help: Help.Cpu + Marks), new("memory", "Memory", 97, right: true, help: Help.Memory + Marks), new("disk", "Disk", 97, right: true, help: Help.Disk + Marks),
            new("day", "CPU, 24 h", 118, leaves: 3, sorts: false, help: "How busy the processors were over the last day"), new("updates", "Updates", 58, right: true, leaves: 2, help: Help.Updates), new("system", "System", 130, 0.6, leaves: 5), new("uptime", "Uptime", 70, right: true, leaves: 4, help: Help.Uptime));
        foreach (var column in Columns.All) column.IsWanted = main.Preferences.Columns.GetValueOrDefault(column.Id, column.Id is not ("system" or "uptime"));
        head.Columns = Columns;
        head.Sorted += () => { Loosen(); Fill(); };
        Motion.Follow(List);
        Controls.Spoken.Follow(List);
        Source.Source = groups;
        Loaded += (_, _) =>
        {
            main.Model.PropertyChanged += Changed;
            main.Model.Jobs.PropertyChanged += Refresh;
            // What was picked before the lines were there.
            Pick(main.Model.Marked);
        };
        Unloaded += (_, _) => { main.Model.PropertyChanged -= Changed; main.Model.Jobs.PropertyChanged -= Refresh; };
    }

    public Columns Columns { get; }
    /// <summary>For the pictures.</summary>
    internal TableHead Head => head;

    /// <summary>What stands above the lines and scrolls away with them; without it the names of the columns stay in sight.</summary>
    public UIElement? Above
    {
        set
        {
            above.Children.Clear();
            Fixed.Content = null;
            if (value is null) { (List.Header, Fixed.Content) = (null, head); return; }
            above.Children.Add(value);
            above.Children.Add(head);
            List.Header = above;
        }
    }

    public string Empty { set => Nothing.Text = value; }

    /// <summary>The user wants to see or not to see a column.</summary>
    public void Want(string column, bool wanted)
    {
        Columns.Want(column, wanted);
        main.Preferences.Columns[column] = wanted;
        main.Preferences.Save();
    }

    public void Redraw() { foreach (var line in lines.Values) line.Repaint(); }

    public void Show(IReadOnlyList<Server> now, bool inGroups)
    {
        (servers, grouped) = (now, inGroups);
        Fill();
    }

    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) { if (args.PropertyName is nameof(AppModel.Past)) Fill(); else if (args.PropertyName is nameof(AppModel.Marked) && !changing) Pick(main.Model.Marked); }
    private void Refresh(object? sender, System.ComponentModel.PropertyChangedEventArgs args) => Fill();

    /// <summary>With very many changes it is quicker to show the list anew than to change it line by line.</summary>
    private void Loosen()
    {
        changing = true;
        List.ItemsSource = null;
        groups.Clear();
        flat.Clear();
    }

    private void Fill()
    {
        if (Math.Abs(servers.Count - lines.Count) > 40) Loosen();
        changing = true;
        foreach (var gone in lines.Keys.Except(servers.Select(s => s.Name)).ToList()) lines.Remove(gone);
        foreach (var server in servers)
        {
            if (!lines.TryGetValue(server.Name, out var line)) lines[server.Name] = line = new(server.Name, Columns);
            line.Update(main.Model, server);
            if (List.ContainerFromItem(line) is ListViewItem row) AutomationProperties.SetName(row, line.Spoken);
        }
        List<ServerLine> all = [.. servers.Select(s => lines[s.Name])];
        // In order of a column the groups make no sense any more.
        if (grouped && head.By is null)
        {
            var wanted = all.GroupBy(l => l.Server.Group).ToList();
            groups.Become(wanted, g => g.Key, g => g.Key, g => { var group = new LineGroup(g.Key); foreach (var line in g) group.Add(line); return group; }, (group, g) => group.Become([.. g], l => l.Name, l => l.Name, l => l, (_, _) => { }));
            if (!ReferenceEquals(List.ItemsSource, Source.View)) List.ItemsSource = Source.View;
        }
        else
        {
            flat.Become(Sort(all), l => l.Name, l => l.Name, l => l, (_, _) => { });
            if (!ReferenceEquals(List.ItemsSource, flat)) List.ItemsSource = flat;
        }
        Nothing.Visibility = all.Count == 0 && Nothing.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        changing = false;
        // What was picked stays picked as long as it is there.
        Pick(main.Model.Marked);
    }

    private List<ServerLine> Sort(List<ServerLine> all)
    {
        IOrderedEnumerable<ServerLine> By<T>(Func<ServerLine, T> key) => head.IsDown ? all.OrderByDescending(key) : all.OrderBy(key);
        IEnumerable<ServerLine>? sorted = head.By switch
        {
            // Without a reading there is nothing to compare: those come last either way.
            "cpu" => Known(l => l.Server.Cpu), "memory" => Known(l => l.Server.Memory), "disk" => Known(l => l.Server.Disk), "updates" => Known(l => l.Behind),
            "name" => By(l => l.Name), "role" => By(l => l.Role), "system" => By(l => l.Server.Platform), "uptime" => Known(l => l.Server.UpFor),
            _ => null,
        };
        return sorted is null ? all : [.. sorted];

        IEnumerable<ServerLine> Known(Func<ServerLine, double?> key)
        {
            var known = all.Where(l => key(l) is not null);
            return (head.IsDown ? known.OrderByDescending(key) : known.OrderBy(key)).Concat(all.Where(l => key(l) is null));
        }
    }

    // Picking

    /// <summary>Goes into the list, to what is picked or else to the first line.</summary>
    public void Enter(bool picks = true)
    {
        if (List.Items.Count == 0) return;
        if (List.SelectedItem is null && picks) List.SelectedIndex = 0;
        var line = List.SelectedItem ?? List.Items[0];
        List.ScrollIntoView(line);
        (List.ContainerFromItem(line) as Control ?? List).Focus(FocusState.Keyboard);
    }

    /// <summary>Back to the line that was picked, if there is one.</summary>
    public bool Land()
    {
        if (List.SelectedItem is not { } line) return false;
        List.ScrollIntoView(line);
        List.UpdateLayout();
        return List.ContainerFromItem(line) is Control row && row.Focus(FocusState.Programmatic);
    }

    /// <summary>Picks these and no others.</summary>
    public void Pick(IReadOnlyCollection<string> names)
    {
        if (List.SelectedItems.OfType<ServerLine>().Select(l => l.Name).ToHashSet().SetEquals(names)) return;
        changing = true;
        List.SelectedItems.Clear();
        foreach (var name in names) if (lines.TryGetValue(name, out var line)) List.SelectedItems.Add(line);
        changing = false;
        main.Model.Mark(List.SelectedItems.OfType<ServerLine>().Select(l => l.Name));
    }

    private void Picked(object sender, SelectionChangedEventArgs args)
    {
        if (!changing) main.Model.Mark(List.SelectedItems.OfType<ServerLine>().Select(l => l.Name));
    }

    private static ServerLine? At(object source) => (source as FrameworkElement)?.DataContext as ServerLine ?? (source as ListViewItem)?.Content as ServerLine;

    private void OpenTapped(object sender, DoubleTappedRoutedEventArgs args) { if (At(args.OriginalSource) is { } line) main.Open(line.Name); }

    private void Key(object sender, KeyRoutedEventArgs args)
    {
        switch (args.Key)
        {
            case VirtualKey.Enter when At(args.OriginalSource) is { } line: main.Open(line.Name); break;
            case VirtualKey.Escape when List.SelectedItems.Count > 0: Pick([]); break;
            case VirtualKey.Tab when List.Header is not null && Step(args.OriginalSource): break;
            default: return;
        }
        args.Handled = true;
    }

    // What stands above the lines belongs to the list, and a list is one stop of the Tab key.
    // So the way through it is told here: first what is above, one after the other, then the lines.

    private bool Step(object from)
    {
        var back = Microsoft.UI.Input.InputKeyboardSource.GetKeyStateForCurrentThread(VirtualKey.Shift).HasFlag(global::Windows.UI.Core.CoreVirtualKeyStates.Down);
        var stops = Stops();
        var at = stops.FindIndex(s => Inside(from as DependencyObject, s));
        if (at < 0)
        {
            if (!back || stops.Count == 0) return false;
            return stops[^1].Focus(FocusState.Keyboard);
        }
        if (back) return at > 0 && stops[at - 1].Focus(FocusState.Keyboard);
        if (at + 1 < stops.Count) return stops[at + 1].Focus(FocusState.Keyboard);
        Enter(picks: false);
        return true;
    }

    private void Entered(UIElement sender, GettingFocusEventArgs args)
    {
        if (List.Header is null || args.Direction != FocusNavigationDirection.Next || Inside(args.OldFocusedElement, List)) return;
        if (Stops() is [var first, ..]) args.TrySetNewFocusedElement(first);
    }

    /// <summary>What the Tab key stops at above the lines; the tree is one stop.</summary>
    private List<Control> Stops()
    {
        List<Control> stops = [];
        void Walk(DependencyObject item)
        {
            if (item is UIElement { Visibility: Visibility.Collapsed }) return;
            if (item is FleetTree tree) { if (tree.Stop is { } knob) stops.Add(knob); return; }
            if (item is Control { IsTabStop: true, IsEnabled: true } stop) { stops.Add(stop); return; }
            for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) Walk(VisualTreeHelper.GetChild(item, i));
        }
        Walk(above);
        return stops;
    }

    private static bool Inside(DependencyObject? item, DependencyObject place)
    {
        // All circles of the tree count as the one the Tab key stops at.
        if (place is Button && Outer<FleetTree>(place) is { } tree) place = tree;
        for (; item is not null; item = VisualTreeHelper.GetParent(item)) if (ReferenceEquals(item, place)) return true;
        return false;
    }

    private static T? Outer<T>(DependencyObject? item) where T : class
    {
        for (; item is not null; item = VisualTreeHelper.GetParent(item)) if (item is T found) return found;
        return null;
    }

    private void Menu(UIElement sender, ContextRequestedEventArgs args)
    {
        if (At(args.OriginalSource) is not { } line) return;
        if (!main.Model.Marked.Contains(line.Name)) Pick([line.Name]);
        var menu = ServerMenu.For(main, main.Model.With(line.Name));
        if (args.TryGetPosition(List, out var at)) menu.ShowAt(List, new FlyoutShowOptions { Position = at }); else menu.ShowAt((FrameworkElement)args.OriginalSource);
        args.Handled = true;
    }
}
