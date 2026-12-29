// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Controls.Primitives;
using Microsoft.UI.Xaml.Media;
using Windows.Foundation;

namespace Fleet.App.Controls;

/// <summary>A column of a table: at least so wide, and with a part of what is left over. Those that leave first go when the window gets narrow.</summary>
public sealed class Column(string id, string title, double least, double part = 0, bool right = false, int leaves = 0, bool sorts = true, string? help = null, bool center = false)
{
    public string Id { get; } = id;
    public string Title { get; } = title;
    public double Least { get; } = least;
    public double Part { get; } = part;
    public bool IsRight { get; } = right;
    /// <summary>Only a sign stands in it, in the middle.</summary>
    public bool IsCentered { get; } = center;
    /// <summary>What the word means, for those who have not met it before.</summary>
    public string? Help { get; } = help;
    /// <summary>The highest leaves first; 0 always stays.</summary>
    public int Leaves { get; } = leaves;
    public bool Sorts { get; } = sorts;
    /// <summary>Whether the user wants to see it.</summary>
    public bool IsWanted { get; set; } = true;
}

/// <summary>The columns of a table, for its head and all its rows, so that everything stands exactly below each other.</summary>
public sealed class Columns(params Column[] all)
{
    /// <summary>The room at the sides and between the columns, which is less where there is little.</summary>
    public static (double Edge, double Between) Air(double width) => width < 460 ? (14, 12) : (24, 20);
    private readonly Dictionary<double, double[]> known = [];

    public IReadOnlyList<Column> All { get; } = all;
    public event Action? Changed;

    public void Want(string id, bool wanted)
    {
        if (All.FirstOrDefault(c => c.Id == id) is not { } column || column.IsWanted == wanted) return;
        column.IsWanted = wanted;
        known.Clear();
        Changed?.Invoke();
    }

    /// <summary>How wide each column is; 0 for those that are not shown.</summary>
    public double[] Place(double width)
    {
        if (known.TryGetValue(width, out var place)) return place;
        List<Column> shown = [.. All.Where(c => c.IsWanted)];
        var (edge, between) = Air(width);
        double Least() => shown.Sum(c => c.Least) + between * (shown.Count - 1) + 2 * edge;
        while (Least() > width && shown.Where(c => c.Leaves > 0).MaxBy(c => c.Leaves) is { } first) shown.Remove(first);
        var left = Math.Max(0, width - Least());
        // What stays gets narrower together, so that no line is ever wider than its place.
        var share = Least() <= width ? 1 : Math.Max(0, width - between * (shown.Count - 1) - 2 * edge) / shown.Sum(c => c.Least);
        var parts = shown.Sum(c => c.Part);
        if (known.Count > 40) known.Clear();
        return known[width] = [.. All.Select(c => shown.Contains(c) ? Math.Floor(c.Least * share + (parts > 0 ? left * c.Part / parts : 0)) : 0)];
    }
}

/// <summary>A row of a table: one child for each column, in their order.</summary>
public partial class Cells : Panel
{
    public Cells()
    {
        Loaded += (_, _) => { if (Columns is { } now) { now.Changed -= InvalidateMeasure; now.Changed += InvalidateMeasure; } };
        Unloaded += (_, _) => { if (Columns is { } now) now.Changed -= InvalidateMeasure; };
    }

    public Columns? Columns { get; set { field = value; InvalidateMeasure(); } }

    /// <summary>For the test: where the last column ends, with the room at the side, and how many there are.</summary>
    internal (double End, int Count) Shown
    {
        get
        {
            var spots = Spots(ActualWidth);
            return (spots.Where(s => s.Width > 0).Select(s => s.X + s.Width).DefaultIfEmpty().Max() + Columns.Air(ActualWidth).Edge, spots.Count(s => s.Width > 0));
        }
    }

    /// <summary>The column that goes over those after it.</summary>
    public int First { get; set; } = 1;
    /// <summary>Over how many columns it goes, the second one as a rule. A server that does not answer has no readings, and the words take their room.</summary>
    public int Reach { get; set { if (field == value) return; field = value; InvalidateMeasure(); } } = 1;

    /// <summary>Where each cell is and how wide it is; no width for those that are not shown.</summary>
    private (double X, double Width)[] Spots(double width)
    {
        var place = Columns!.Place(width);
        var spots = new (double X, double Width)[place.Length];
        var (edge, between) = Columns.Air(width);
        var x = edge;
        for (var i = 0; i < place.Length; i++)
        {
            spots[i] = (x, place[i]);
            if (place[i] > 0) x += place[i] + between;
        }
        if (Reach <= 1 || place.Length < First + Reach) return spots;
        var covered = Enumerable.Range(First, Reach).Where(i => spots[i].Width > 0).ToList();
        if (covered.Count == 0) return spots;
        var (from, last) = (spots[covered[0]].X, spots[covered[^1]]);
        foreach (var i in covered) spots[i].Width = 0;
        spots[First] = (from, last.X + last.Width - from);
        return spots;
    }

    protected override Size MeasureOverride(Size available)
    {
        if (Columns is null) return default;
        var width = double.IsInfinity(available.Width) ? 900 : available.Width;
        var spots = Spots(width);
        double high = 0;
        for (var i = 0; i < Children.Count && i < spots.Length; i++)
        {
            Children[i].Measure(new Size(spots[i].Width, available.Height));
            if (spots[i].Width > 0) high = Math.Max(high, Children[i].DesiredSize.Height);
        }
        return new Size(width, double.IsInfinity(available.Height) ? high : Math.Max(high, 0));
    }

    protected override Size ArrangeOverride(Size size)
    {
        if (Columns is null) return size;
        var spots = Spots(size.Width);
        for (var i = 0; i < Children.Count && i < spots.Length; i++) Children[i].Arrange(spots[i].Width > 0 ? new Rect(spots[i].X, 0, spots[i].Width, size.Height) : new Rect(-1000, 0, 0, 0));
        return size;
    }
}

/// <summary>A row is read out as what its content says it is. Without this a screen reader would only know that it is a row.</summary>
internal static class Spoken
{
    /// <summary>The words come right after this, so it is said then. The list itself would only ask again when a frame has time left.</summary>
    public static void Follow(ListViewBase list) => list.ContainerContentChanging += (_, args) =>
    {
        if (args.InRecycleQueue) return;
        var row = args.ItemContainer;
        list.DispatcherQueue.TryEnqueue(() => Say(row));
    };

    /// <summary>The row in which something was pressed.</summary>
    public static SelectorItem? Row(object? source)
    {
        for (var item = source as DependencyObject; item is not null; item = VisualTreeHelper.GetParent(item)) if (item is SelectorItem row) return row;
        return null;
    }

    public static void Say(SelectorItem? row)
    {
        if (row?.ContentTemplateRoot is not FrameworkElement content) return;
        AutomationProperties.SetName(row, content is TextBlock words ? words.Text : AutomationProperties.GetName(content));
    }
}

/// <summary>The names of the columns. A click sorts by one, the next the other way round, the third as it was.</summary>
public sealed partial class TableHead : Grid, IDrawn
{
    private readonly Cells cells = new();
    private readonly List<(Column Column, TextBlock Title, FontIcon Arrow)> heads = [];

    public TableHead()
    {
        Height = 34;
        BorderThickness = new Thickness(0, 0, 0, 1);
        Children.Add(cells);
        Loaded += (_, _) => Redraw();
    }

    public event Action? Sorted;
    /// <summary>The column that sorts, or null for the usual order.</summary>
    public string? By { get; private set; }
    public bool IsDown { get; private set; }

    public void Redraw()
    {
        BorderBrush = Paint.Brush("Line");
        Show();
    }

    public Columns Columns
    {
        set
        {
            cells.Columns = value;
            // Nobody could undo an order by a column that is not there.
            if (By is not null && !value.All.Any(c => c.Id == By && c is { IsWanted: true, Sorts: true })) (By, IsDown) = (null, false);
            cells.Children.Clear();
            heads.Clear();
            foreach (var column in value.All)
            {
                var title = new TextBlock { Text = column.Title };
                var arrow = new FontIcon { FontSize = 9, Visibility = Visibility.Collapsed, VerticalAlignment = VerticalAlignment.Center };
                if (!column.Sorts)
                {
                    (title.Style, title.VerticalAlignment, title.HorizontalAlignment) = (Paint.Style("Label"), VerticalAlignment.Center, column.IsRight ? HorizontalAlignment.Right : column.IsCentered ? HorizontalAlignment.Center : HorizontalAlignment.Left);
                    ToolTipService.SetToolTip(title, column.Help);
                    cells.Children.Add(title);
                    continue;
                }
                var words = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 5 };
                foreach (var part in column.IsRight ? new FrameworkElement[] { arrow, title } : [title, arrow]) words.Children.Add(part);
                // The word stands exactly above the column, the ground under the pointer a little wider.
                var button = new Button { Content = words, Style = Paint.Style("HeadButton"), Margin = new Thickness(-4, 0, -4, 0), HorizontalAlignment = column.IsRight ? HorizontalAlignment.Right : HorizontalAlignment.Left };
                AutomationProperties.SetName(button, $"Sort by {column.Title}");
                ToolTipService.SetToolTip(button, column.Help);
                button.Click += (_, _) => Sort(column);
                cells.Children.Add(button);
                heads.Add((column, title, arrow));
            }
            Show();
        }
    }

    private void Sort(Column column)
    {
        // Numbers are of interest from the largest down, names from A.
        if (By != column.Id) (By, IsDown) = (column.Id, column.IsRight);
        else if (IsDown == column.IsRight) IsDown = !IsDown;
        else (By, IsDown) = (null, false);
        Show();
        Sorted?.Invoke();
    }

    /// <summary>For the pictures: as if somebody had clicked.</summary>
    internal void Sort(string id) { foreach (var (column, _, _) in heads) if (column.Id == id) { Sort(column); return; } }

    private void Show()
    {
        foreach (var (column, title, arrow) in heads)
        {
            var isIt = column.Id == By;
            (arrow.Visibility, arrow.Glyph) = (isIt ? Visibility.Visible : Visibility.Collapsed, IsDown ? "\uE70D" : "\uE70E");
            if (isIt) title.Foreground = Paint.Brush("InkText"); else title.ClearValue(TextBlock.ForegroundProperty);
            if (title.Parent is StackPanel { Parent: Button button }) AutomationProperties.SetItemStatus(button, isIt ? IsDown ? "Largest first" : "Smallest first" : "");
        }
    }
}
