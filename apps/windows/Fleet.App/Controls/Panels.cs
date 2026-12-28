// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Windows.Foundation;

namespace Fleet.App.Controls;

/// <summary>
/// Things of one kind in columns, those beside each other equally high. As many columns as fit, but
/// not more than there may be, and the whole not wider than it may be, in the middle.
/// </summary>
public sealed partial class EvenPanel : Panel
{
    /// <summary>How wide a column has to be, and how wide it may be.</summary>
    public double Least { get; set; } = 200;
    public double Widest { get; set; } = 700;
    public int Most { get; set; } = 5;
    public double Gap { get; set; } = 8;
    public double RowGap { get; set; } = 8;

    protected override Size MeasureOverride(Size available)
    {
        var width = double.IsInfinity(available.Width) ? Least * Most : available.Width;
        return new Size(width, Place(width, (child, spot) => child.Measure(new Size(spot.Width, double.PositiveInfinity)), measures: true));
    }

    protected override Size ArrangeOverride(Size size)
    {
        Place(size.Width, (child, spot) => child.Arrange(spot), measures: false);
        return size;
    }

    private double Place(double width, Action<UIElement, Rect> put, bool measures)
    {
        List<UIElement> all = [.. Children.Where(c => c.Visibility == Visibility.Visible)];
        if (all.Count == 0) return 0;
        var columns = Math.Clamp((int)((width + Gap) / (Least + Gap)), 1, Math.Min(Most, all.Count));
        var each = Math.Min(Widest, Math.Max(0, (width - Gap * (columns - 1)) / columns));
        var from = Math.Floor((width - each * columns - Gap * (columns - 1)) / 2);
        double y = 0;
        foreach (var row in all.Chunk(columns))
        {
            if (measures) foreach (var child in row) put(child, new Rect(0, 0, each, 0));
            var high = row.Max(c => c.DesiredSize.Height);
            if (!measures) foreach (var (at, child) in row.Index()) put(child, new Rect(from + at * (each + Gap), y, each, high));
            y += high + RowGap;
        }
        return y - RowGap;
    }
}

/// <summary>Lays its children out like words: next to each other, then on the next line.</summary>
public sealed partial class FlowPanel : Panel
{
    public double Gap { get; set; } = 6;

    protected override Size MeasureOverride(Size available)
    {
        foreach (var child in Children) child.Measure(new Size(available.Width, double.PositiveInfinity));
        return Place(available.Width, (_, _) => { });
    }

    protected override Size ArrangeOverride(Size size)
    {
        Place(size.Width, (child, spot) => child.Arrange(spot));
        return size;
    }

    /// <summary>What stands beside each other has one middle, however high each of them is.</summary>
    private Size Place(double width, Action<UIElement, Rect> put)
    {
        double y = 0, widest = 0;
        List<UIElement> line = [];
        void End()
        {
            if (line.Count == 0) return;
            double x = 0, high = line.Max(c => c.DesiredSize.Height);
            foreach (var child in line)
            {
                var size = child.DesiredSize;
                put(child, new Rect(x, y + (high - size.Height) / 2, size.Width, size.Height));
                x += size.Width + Gap;
            }
            widest = Math.Max(widest, x - Gap);
            y += high + Gap;
            line.Clear();
        }
        foreach (var child in Children)
        {
            if (child.Visibility == Visibility.Collapsed) continue;
            if (line.Count > 0 && line.Sum(c => c.DesiredSize.Width + Gap) + child.DesiredSize.Width > width) End();
            line.Add(child);
        }
        End();
        return new Size(Math.Max(0, widest), Math.Max(0, y - Gap));
    }
}

/// <summary>What a bar says at its beginning, and what one can do at its end. Without room for both beside each other the end goes to a line of its own.</summary>
public sealed partial class EndsPanel : Panel
{
    /// <summary>So much the beginning needs at least before the end leaves its line.</summary>
    public double Least { get; set; } = 240;
    public double Gap { get; set; } = 12;

    public EndsPanel() { }
    public EndsPanel(FrameworkElement begin, FrameworkElement end) { Children.Add(begin); Children.Add(end); }

    private bool Breaks(double width) => width - Children[1].DesiredSize.Width - Gap < Math.Min(Least, wish) && Children[1].DesiredSize.Width > 0;
    /// <summary>How wide the beginning would like to be.</summary>
    private double wish;

    protected override Size MeasureOverride(Size available)
    {
        if (Children.Count < 2) return default;
        var width = double.IsInfinity(available.Width) ? 900 : available.Width;
        Children[0].Measure(new Size(double.PositiveInfinity, double.PositiveInfinity));
        wish = Children[0].DesiredSize.Width;
        Children[1].Measure(new Size(width, double.PositiveInfinity));
        var (end, breaks) = (Children[1].DesiredSize, Breaks(width));
        Children[0].Measure(new Size(Math.Max(0, breaks || end.Width == 0 ? width : width - end.Width - Gap), double.PositiveInfinity));
        return new Size(width, breaks ? Children[0].DesiredSize.Height + 8 + end.Height : Math.Max(Children[0].DesiredSize.Height, end.Height));
    }

    protected override Size ArrangeOverride(Size size)
    {
        if (Children.Count < 2) return size;
        Size begin = Children[0].DesiredSize, end = Children[1].DesiredSize;
        if (Breaks(size.Width))
        {
            Children[0].Arrange(new Rect(0, 0, size.Width, begin.Height));
            Children[1].Arrange(new Rect(0, begin.Height + 8, Math.Min(end.Width, size.Width), end.Height));
        }
        else
        {
            Children[0].Arrange(new Rect(0, 0, Math.Max(0, end.Width == 0 ? size.Width : size.Width - end.Width - Gap), size.Height));
            Children[1].Arrange(new Rect(Math.Max(0, size.Width - end.Width), 0, Math.Min(end.Width, size.Width), size.Height));
        }
        return size;
    }
}
