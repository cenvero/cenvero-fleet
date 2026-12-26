// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Windows.Foundation;

namespace Fleet.App.Controls;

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

/// <summary>As many equal columns as fit; every row is as high as its highest child.</summary>
public sealed partial class TilePanel : Panel
{
    public double Gap { get; set; } = 16;
    public double Narrowest { get; set; } = 400;
    /// <summary>No more columns than this, however wide it is.</summary>
    public int Most { get; set; } = 99;

    private int Columns(double width) => Math.Clamp((int)((width + Gap) / (Narrowest + Gap)), 1, Math.Min(Most, Math.Max(1, Children.Count)));

    protected override Size MeasureOverride(Size available)
    {
        var columns = Columns(available.Width);
        var width = (available.Width - Gap * (columns - 1)) / columns;
        foreach (var child in Children) child.Measure(new Size(width, double.PositiveInfinity));
        return new Size(available.Width, Rows(columns).Sum() + Gap * Math.Max(0, (Children.Count + columns - 1) / columns - 1));
    }

    protected override Size ArrangeOverride(Size size)
    {
        var columns = Columns(size.Width);
        var width = (size.Width - Gap * (columns - 1)) / columns;
        var rows = Rows(columns);
        var y = 0.0;
        for (var i = 0; i < Children.Count; i++)
        {
            Children[i].Arrange(new Rect(i % columns * (width + Gap), y, width, rows[i / columns]));
            if (i % columns == columns - 1) y += rows[i / columns] + Gap;
        }
        return size;
    }

    private List<double> Rows(int columns) => [.. Children.Chunk(columns).Select(row => row.Max(child => child.DesiredSize.Height))];
}
