// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Collections.ObjectModel;
using Fleet.App.Controls;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>A line of the places beside the files: this PC, a server, a folder of one of them, or the folders that are kept the same.</summary>
public sealed partial class PlaceRow(string server, string? path, string title, int level, Func<double, ImageSource?> icon) : Observable
{
    public string Server { get; } = server;
    /// <summary>Null when it is about no folder.</summary>
    public string? Path { get; } = path;
    public string Title { get; } = title;
    public int Level { get; } = level;
    public ImageSource? Icon { get; private set; } = icon(1);
    /// <summary>Instead of a picture.</summary>
    public string Glyph { get; init; } = "";
    public Visibility HasGlyph => Glyph.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
    /// <summary>A server that does not answer has nothing to show.</summary>
    public Health Health { get; init; } = Health.Ok;
    public string About { get; init; } = "";
    public Visibility IsTroubled => Health is Health.Offline or Health.Attention ? Visibility.Visible : Visibility.Collapsed;
    public double Dim => Health == Health.Offline ? 0.55 : 1;
    public bool CanOpen { get; set { field = value; Tell(nameof(Arrow)); } }
    public bool IsOpen { get; set { field = value; Tell(nameof(Turn)); Tell(nameof(ArrowName)); } }
    public double Arrow => CanOpen ? 1 : 0;
    public string Turn => IsOpen ? "\uE70D" : "\uE76C";
    public string ArrowName => $"{(IsOpen ? "Close" : "Open")} {Title}";
    /// <summary>The first of its kind stands a little apart.</summary>
    public bool IsApart { get; init; }
    public Thickness Room => new(4 + 14 * Level, IsApart ? 9 : 0, 4, 0);
    public double High => IsApart ? 39 : 30;
    public string Spoken => About.Length > 0 ? $"{Title}, {About}" : Title;
    /// <summary>All of this PC, which is no folder.</summary>
    public bool IsPc => Server.Length == 0 && Path is { Length: 0 };
    public string Key => $"{Server}\n{Path}\n{Level == 0}";
    public void Scale(double scale) { Icon = icon(scale); Tell(nameof(Icon)); }
}

/// <summary>All places at the side of the files. What is dragged can be dropped on them.</summary>
public sealed partial class PlacesTree : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly ObservableCollection<PlaceRow> rows = [];
    private readonly HashSet<string> open = ["\n\nTrue"];
    private bool filling;
    private string print = "";
    private (string Server, string? Path) now = ("", "");

    public PlacesTree()
    {
        InitializeComponent();
        Spoken.Follow(List);
        List.ItemsSource = rows;
        Loaded += (_, _) => { main.Model.PropertyChanged += Changed; main.Model.Features.PropertyChanged += Changed; Show(); Sharpen(); };
        Unloaded += (_, _) => { main.Model.PropertyChanged -= Changed; main.Model.Features.PropertyChanged -= Changed; };
    }

    /// <summary>A place and its folder, which is null for where the place begins.</summary>
    public event Action<string, string?>? Went;
    public event Action? WentSame;

    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) => Show();
    private double Sharp => XamlRoot?.RasterizationScale ?? 1;
    private void Sharpen() { foreach (var row in rows) row.Scale(Sharp); }

    /// <summary>Servers come and go; what is open stays open.</summary>
    private void Show()
    {
        var model = main.Model;
        var held = model.Features.Syncs.Count(s => s.State == "held");
        var next = $"{string.Join('|', model.Servers.Select(s => $"{s.Name} {s.Health} {model.Trouble(s)}"))} {model.Has("syncs")} {held}";
        if (next == print) return;
        print = next;
        var folders = rows.Where(r => r.Level > 0).ToList();
        filling = true;
        rows.Clear();
        rows.Add(new("", "", "This PC", 0, scale => ShellIcons.Place(ShellIcons.Computer, 16, scale).Icon) { CanOpen = true });
        var isFirst = true;
        foreach (var server in model.Servers)
        {
            rows.Add(new(server.Name, null, server.Name, 0, scale => ShellIcons.Stock(ShellIcons.Server, 16, scale)) { CanOpen = server.Health != Health.Offline, Health = server.Health, About = model.Trouble(server) ?? server.Group, IsApart = isFirst });
            isFirst = false;
        }
        if (model.Has("syncs")) rows.Add(new("", null, "Kept the same", 0, _ => null) { Glyph = "\uE895", IsApart = true, Health = held > 0 ? Health.Attention : Health.Ok, About = held > 0 ? held == 1 ? "One waits for your yes" : $"{held} wait for your yes" : "Folders that Fleet keeps the same" });
        filling = false;
        foreach (var row in rows.Where(r => r.Level == 0 && r.CanOpen && open.Contains(r.Key)).ToList()) Unfold(row, folders);
        Mark();
    }

    private async void Unfold(PlaceRow row, List<PlaceRow>? known = null)
    {
        open.Add(row.Key);
        row.IsOpen = true;
        List<PlaceRow> inside = [];
        if (row is { Server: "", Path: "", Level: 0 }) inside = [.. FileSpot.All(main.Model).Select(s => new PlaceRow("", s.Path, s.Title, 1, scale => s.Icon(16, scale)) { CanOpen = true })];
        else
        {
            // What was there is there at once, and may be out of date for a moment.
            if (known is not null) { var at = known.FindIndex(k => k.Server == row.Server); if (at >= 0) inside = [.. known.Skip(at).TakeWhile(k => k.Server == row.Server)]; }
            if (inside.Count == 0)
            {
                try
                {
                    var files = main.Model.Files ?? throw FleetError.Unreachable();
                    var style = FileWork.Style(await main.Model.Moving.Place(row.Server));
                    var path = row.Path ?? (await main.Model.Moving.Place(row.Server)).BrowseRoot;
                    var folder = await files.Folder(row.Server, path, main.Preferences.FilesHidden);
                    inside = [.. new FileOrder(FileColumn.Name, false).Sort(folder.Entries.Where(e => e.IsDir).Select(e => e.ToEntry(main.Model.Now)), e => e, _ => "").Take(300).Select(e => new PlaceRow(row.Server, e.Path, e.Name, row.Level + 1, scale => ShellIcons.For(e.Name, true, false, 16, scale)) { CanOpen = true })];
                }
                catch (FleetError problem) { main.Model.Report(problem); row.IsOpen = false; open.Remove(row.Key); return; }
            }
        }
        var here = rows.IndexOf(row);
        if (here < 0 || !row.IsOpen || here + 1 < rows.Count && rows[here + 1].Level > row.Level) return;
        if (inside.Count == 0) row.CanOpen = false;
        foreach (var (i, one) in inside.Index()) { one.Scale(Sharp); rows.Insert(here + 1 + i, one); }
        Mark();
    }

    private void Fold(PlaceRow row)
    {
        open.Remove(row.Key);
        row.IsOpen = false;
        var at = rows.IndexOf(row) + 1;
        filling = true;
        while (at < rows.Count && rows[at].Level > row.Level) { open.Remove(rows[at].Key); rows.RemoveAt(at); }
        filling = false;
        Mark();
    }

    private void Turn(object sender, RoutedEventArgs args) { if ((sender as FrameworkElement)?.DataContext is PlaceRow row) Turn(row); }
    private void Turn(PlaceRow row) { if (row.IsOpen) Fold(row); else if (row.CanOpen) Unfold(row); }

    /// <summary>For the test and the pictures.</summary>
    internal void Unfold(string server) { if (rows.FirstOrDefault(r => r.Level == 0 && r.Server == server && r.Path is null) is { IsOpen: false } row) Unfold(row); }
    internal ListView Lines => List;

    /// <summary>Marks the line of what is shown: its folder, or the nearest one above it that is in sight.</summary>
    public void Mark(string server, string? path) { now = (server, path); Mark(); }

    private void Mark()
    {
        var (server, path) = now;
        PlaceRow? best = null;
        if (path is null) best = rows.FirstOrDefault(r => r is { Glyph.Length: > 0 });
        else foreach (var row in rows.Where(r => r.Server == server && r.Glyph.Length == 0))
        {
            if (row.Path is not { Length: > 0 } folder) best ??= row;
            else if (new PathStyle(folder.Contains('\\')).IsWithin(path, folder) && folder.Length >= (best?.Path?.Length ?? 0)) best = row;
        }
        if (ReferenceEquals(List.SelectedItem, best)) return;
        filling = true;
        List.SelectedItem = best;
        filling = false;
    }

    private void Chosen(object sender, SelectionChangedEventArgs args) { if (!filling) Go(); }

    private void Go()
    {
        if (List.SelectedItem is not PlaceRow row) return;
        wentAt = Environment.TickCount64;
        if (row.Glyph.Length > 0) { now = ("", null); WentSame?.Invoke(); } else Went?.Invoke(row.Server, row.Path);
    }

    /// <summary>A click on what is marked already goes there, too: one may be deeper in it.</summary>
    private void Again(object sender, ItemClickEventArgs args) { if (ReferenceEquals(args.ClickedItem, List.SelectedItem) && Environment.TickCount64 - wentAt > 300) Go(); }
    private long wentAt;

    private void OpenTapped(object sender, DoubleTappedRoutedEventArgs args) { if (Spoken.Row(args.OriginalSource) is { Content: PlaceRow { CanOpen: true } row }) Turn(row); }

    private void Key(object sender, KeyRoutedEventArgs args)
    {
        if ((args.OriginalSource as ListViewItem)?.Content is not PlaceRow row) return;
        if (args.Key == VirtualKey.Right && row is { CanOpen: true, IsOpen: false }) Unfold(row);
        else if (args.Key == VirtualKey.Left && row.IsOpen) Fold(row);
        else if (args.Key == VirtualKey.Left && row.Level > 0) { var at = rows.IndexOf(row); while (at > 0 && rows[at].Level >= row.Level) at--; List.SelectedItem = rows[at]; (List.ContainerFromIndex(at) as Control)?.Focus(FocusState.Keyboard); }
        else return;
        args.Handled = true;
    }

    // Dropping

    private void OverDrop(object sender, DragEventArgs args)
    {
        if ((sender as FrameworkElement)?.DataContext is not PlaceRow { Glyph: "", Health: not Health.Offline, IsPc: false } row) { args.AcceptedOperation = global::Windows.ApplicationModel.DataTransfer.DataPackageOperation.None; return; }
        if (main.Model.Moving.Known(row.Server) is not { } there) return;
        if (FileClip.Over(args, row.Server, row.Path ?? there.InitialRoot, FileWork.Style(there), row.Title) && Spoken.Row(sender) is { } line) line.Background = Paint.Brush("FileChosen");
    }

    private void NoDrop(object sender, DragEventArgs args) => Spoken.Row(sender)?.ClearValue(BackgroundProperty);

    private void Dropped(object sender, DragEventArgs args)
    {
        NoDrop(sender, args);
        if ((sender as FrameworkElement)?.DataContext is PlaceRow row && main.Model.Moving.Known(row.Server) is { } there) FileClip.Drop(args, row.Server, row.Path ?? there.InitialRoot, FileWork.Style(there));
    }
}
