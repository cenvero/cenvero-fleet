// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Numerics;
using Microsoft.Graphics.Canvas.UI.Xaml;
using Microsoft.UI;

namespace Fleet.App.Controls;

/// <summary>The dark display everything live is shown on.</summary>
public sealed partial class Stage : ContentControl
{
    public Stage() => RequestedTheme = ElementTheme.Dark;
}

/// <summary>The faint grid of dots on the stage. Only the part in view is drawn.</summary>
public sealed partial class DotGrid : Grid
{
    private const float Step = 16, First = 12;
    private CanvasVirtualControl? canvas;

    public DotGrid()
    {
        IsHitTestVisible = false;
        AutomationProperties.SetAccessibilityView(this, Microsoft.UI.Xaml.Automation.Peers.AccessibilityView.Raw);
        Loaded += (_, _) =>
        {
            if (canvas is not null || Paint.HighContrast) return;
            canvas = new CanvasVirtualControl { ClearColor = Colors.Transparent };
            canvas.RegionsInvalidated += Draw;
            Children.Add(canvas);
        };
        Unloaded += (_, _) =>
        {
            if (canvas is null || IsLoaded) return;
            canvas.RegionsInvalidated -= Draw;
            Children.Clear();
            canvas.RemoveFromVisualTree();
            canvas = null;
        };
    }

    private static void Draw(CanvasVirtualControl sender, CanvasRegionsInvalidatedEventArgs args)
    {
        var color = Colors.White.Fade(0.085);
        foreach (var region in args.InvalidatedRegions)
        {
            using var drawing = sender.CreateDrawingSession(region);
            for (var x = First + Step * MathF.Floor(((float)region.Left - First) / Step); x < region.Right + 1; x += Step)
                for (var y = First + Step * MathF.Floor(((float)region.Top - First) / Step); y < region.Bottom + 1; y += Step)
                    if (x > 0 && y > 0) drawing.FillCircle(new Vector2(x, y), 0.65f, color);
        }
    }
}
