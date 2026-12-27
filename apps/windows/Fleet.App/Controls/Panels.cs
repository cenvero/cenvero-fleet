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

    private Size Place(double width, Action<UIElement, Rect> put)
    {
        double x = 0, y = 0, line = 0, widest = 0;
        foreach (var child in Children)
        {
            var size = child.DesiredSize;
            if (x > 0 && x + size.Width > width) (x, y, line) = (0, y + line + Gap, 0);
            put(child, new Rect(x, y, size.Width, size.Height));
            x += size.Width + Gap;
            line = Math.Max(line, size.Height);
            widest = Math.Max(widest, x - Gap);
        }
        return new Size(Math.Max(0, widest), y + line);
    }
}
