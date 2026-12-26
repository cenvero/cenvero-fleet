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
