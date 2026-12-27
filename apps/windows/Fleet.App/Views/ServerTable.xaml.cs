// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Collections.ObjectModel;
using Fleet.App.Controls;
using Microsoft.UI.Xaml.Controls.Primitives;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>
/// A line of the table and the server that stands there now. In another order the lines stay and
/// the servers change places, so that only what is in sight has work with it.
/// </summary>
public sealed partial class ServerLine(Columns columns) : Observable
{
    public string Name { get; private set; } = "";
    public Columns Columns { get; } = columns;
    public Server? Server { get; private set; }
    public string Platform => Server?.Platform ?? "";
    public string Uptime => Server?.Uptime ?? "";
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

    private Limits limits = Limits.Usual;

    /// <summary>Takes over what is known now; false when it says the same as before.</summary>
    public bool Take(AppModel model, Server server, int? behind)
    {
        var day = model.Day(server.Name);
        var health = server.Health == Health.Ok && model.Insight(server.Name) is not null ? Health.Attention : server.Health;
        if (health == Health.Offline) behind = null;
        if (server == Server && health == Health && behind == Behind && ReferenceEquals(day?.Load, Day) && ReferenceEquals(model.Limits, limits)) return false;
        limits = model.Limits;
        (Name, Server, Health, Behind, Day) = (server.Name, server, health, behind, day?.Load);
        Role = health == Health.Offline ? model.Trouble(server) ?? "" : server.Doing;
        (Cpu, Memory, Disk) = (Reading.Of(server.Cpu, limits.Cpu, day?.Load), Reading.Of(server.Memory, limits.Memory, day?.Memory), Reading.Of(server.Disk, limits.Disk, day?.Disk));
        Tell("");
        return true;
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
    private readonly ListKeys keys;
    private Dictionary<string, ServerLine> lines = [];
    private readonly ObservableCollection<LineGroup> groups = [];
    private readonly ObservableCollection<ServerLine> flat = [];
    private readonly StackPanel above = new();
    private IReadOnlyList<Server> servers = [];
    private bool grouped, changing;

    public ServerTable()
    {
        InitializeComponent();
        Columns = new(
            new("name", "Name", 150, 1), new("role", "Role", 100, 1.3, leaves: 1), new("cpu", "CPU", 97, right: true, help: Glossary.Cpu + Marks), new("memory", "Memory", 97, right: true, help: Glossary.Memory + Marks), new("disk", "Disk", 97, right: true, help: Glossary.Disk + Marks),
            new("day", "CPU, 24 h", 118, leaves: 3, sorts: false, help: "How busy the processors were over the last day"), new("updates", "Updates", 58, right: true, leaves: 2, help: Glossary.Updates), new("system", "System", 130, 0.6, leaves: 5), new("uptime", "Uptime", 70, right: true, leaves: 4, help: Glossary.Uptime));
        foreach (var column in Columns.All) column.IsWanted = main.Preferences.Columns.GetValueOrDefault(column.Id, column.Id is not ("system" or "uptime"));
        head.Columns = Columns;
        head.Sorted += Fill;
        keys = new(List, above);
        Motion.Follow(List);
        Controls.Spoken.Follow(List);
        Source.Source = groups;
        main.Model.PropertyChanged += Changed;
        main.Model.Jobs.PropertyChanged += Refresh;
    }

    /// <summary>While its page is not shown it does not follow what happens. When it is again, the page shows it anew.</summary>
    public bool Rests { get; set; } = true;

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

    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) { if (Rests) return; if (args.PropertyName is nameof(AppModel.Past)) Fill(); else if (args.PropertyName is nameof(AppModel.Marked) && !changing) Pick(main.Model.Marked); }
    private void Refresh(object? sender, System.ComponentModel.PropertyChangedEventArgs args) { if (!Rests) Fill(); }

    private void Fill()
    {
        changing = true;
        var model = main.Model;
        var behind = servers.DistinctBy(s => s.Name).ToDictionary(s => s.Name, s => UpdateRow.Of(s, model.Jobs.Runs) is { Newest: not null } row ? (int?)row.Count : null);
        // In order of a column the groups make no sense any more.
        var isGrouped = grouped && head.By is null;
        // Many new lines at once are quicker while nobody looks at the list.
        if (Math.Abs(servers.Count - lines.Count) > 40) List.ItemsSource = null;
        Dictionary<string, ServerLine> now = [];
        void Seat(ObservableCollection<ServerLine> places, IReadOnlyList<Server> all)
        {
            while (places.Count > all.Count) places.RemoveAt(places.Count - 1);
            for (var i = 0; i < all.Count; i++)
            {
                var line = i < places.Count ? places[i] : new ServerLine(Columns);
                if (line.Take(model, all[i], behind.GetValueOrDefault(all[i].Name)) && List.ContainerFromItem(line) is ListViewItem row) AutomationProperties.SetName(row, line.Spoken);
                if (i >= places.Count) places.Add(line);
                now[line.Name] = line;
            }
        }
        if (isGrouped)
        {
            var wanted = servers.GroupBy(s => s.Group).ToList();
            if (!groups.Select(g => g.Key).SequenceEqual(wanted.Select(g => g.Key)))
            {
                groups.Clear();
                foreach (var group in wanted) groups.Add(new LineGroup(group.Key));
            }
            foreach (var (group, of) in groups.Zip(wanted)) Seat(group, [.. of]);
            if (!ReferenceEquals(List.ItemsSource, Source.View)) List.ItemsSource = Source.View;
        }
        else
        {
            Seat(flat, Sort(behind));
            if (!ReferenceEquals(List.ItemsSource, flat)) List.ItemsSource = flat;
        }
        lines = now;
        Nothing.Visibility = servers.Count == 0 && Nothing.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        changing = false;
        // What was picked stays picked as long as it is there.
        Pick(model.Marked);
    }

    private IReadOnlyList<Server> Sort(Dictionary<string, int?> behind)
    {
        IEnumerable<Server> By<T>(Func<Server, T> key) => head.IsDown ? servers.OrderByDescending(key) : servers.OrderBy(key);
        // Without a reading there is nothing to compare: those come last either way.
        IEnumerable<Server> Known(Func<Server, double?> key) => (head.IsDown ? servers.Where(s => key(s) is not null).OrderByDescending(key) : servers.Where(s => key(s) is not null).OrderBy(key)).Concat(servers.Where(s => key(s) is null));
        return head.By switch
        {
            "cpu" => [.. Known(s => s.Cpu)], "memory" => [.. Known(s => s.Memory)], "disk" => [.. Known(s => s.Disk)], "updates" => [.. Known(s => behind.GetValueOrDefault(s.Name))],
            "name" => [.. By(s => s.Name)], "role" => [.. By(s => s.Doing)], "system" => [.. By(s => s.Platform)], "uptime" => [.. Known(s => s.UpFor)],
            _ => servers,
        };
    }

    // Picking

    /// <summary>Goes into the list, to what is picked or else to the first line, which is picked then.</summary>
    public void Enter()
    {
        if (List.SelectedItem is null && List.Items.Count > 0) List.SelectedIndex = 0;
        keys.Enter(FocusState.Keyboard);
    }

    /// <summary>Back to the line that was picked, if there is one.</summary>
    public bool Land() => List.SelectedItem is not null && keys.Enter(FocusState.Programmatic);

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
            case VirtualKey.Tab when keys.Step(args.OriginalSource): break;
            default: return;
        }
        args.Handled = true;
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
