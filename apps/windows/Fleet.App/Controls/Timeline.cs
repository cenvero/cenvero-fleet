// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Globalization;
using System.Numerics;
using Microsoft.Graphics.Canvas;
using Microsoft.Graphics.Canvas.Geometry;
using Microsoft.Graphics.Canvas.Text;
using Microsoft.Graphics.Canvas.UI.Xaml;
using Microsoft.UI;
using Microsoft.UI.Input;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Controls.Primitives;
using Microsoft.UI.Xaml.Input;
using Windows.Foundation;
using Windows.System;

namespace Fleet.App.Controls;

/// <summary>
/// One row of steps per server; the darker the calmer. The frame marks what
/// the text below is about: it is moved with the mouse or the arrow keys.
/// </summary>
public sealed partial class Timeline : UserControl
{
    public const double Label = 108;
    /// <summary>Edge is room for a sign that sits exactly at now.</summary>
    private const double Row = 30, Gap = 5, Axis = 28, Edge = 9;

    private readonly Grid root = new() { Background = new Microsoft.UI.Xaml.Media.SolidColorBrush(Colors.Transparent) };
    private readonly Border window = new()
    {
        HorizontalAlignment = HorizontalAlignment.Left, VerticalAlignment = VerticalAlignment.Top, IsHitTestVisible = false,
        BorderThickness = new Thickness(1.6), CornerRadius = new CornerRadius(7), BorderBrush = Paint.Brush("GlowText"),
    };
    private readonly ToolTip tip = new() { Placement = PlacementMode.Mouse };
    private CanvasVirtualControl? canvas;
    private Past past = Past.Empty;
    private int hours = 24;
    private bool dragging;

    public Timeline()
    {
        Content = root;
        IsTabStop = true;
        UseSystemFocusVisuals = true;
        FocusVisualMargin = new Thickness(-8);
        ProtectedCursor = InputSystemCursor.Create(InputSystemCursorShape.SizeWestEast);
        ToolTipService.SetToolTip(root, tip);
        Loaded += (_, _) =>
        {
            if (canvas is not null) return;
            canvas = new CanvasVirtualControl { ClearColor = Colors.Transparent };
            canvas.RegionsInvalidated += Draw;
            root.Children.Add(canvas);
            root.Children.Add(window);
        };
        Unloaded += (_, _) =>
        {
            if (canvas is null || IsLoaded) return;
            canvas.RegionsInvalidated -= Draw;
            root.Children.Clear();
            canvas.RemoveFromVisualTree();
            canvas = null;
        };
        SizeChanged += (_, _) => PlaceWindow();
        PointerPressed += (_, args) => { dragging = CapturePointer(args.Pointer); Focus(FocusState.Pointer); Look(args); };
        PointerMoved += (_, args) => { if (dragging) Look(args); else Explain(args.GetCurrentPoint(this).Position); };
        PointerReleased += (_, args) => { dragging = false; ReleasePointerCapture(args.Pointer); };
        PointerCaptureLost += (_, _) => dragging = false;
        KeyDown += (_, args) =>
        {
            var step = 1.0 / Math.Max(1, past.Steps);
            double? to = args.Key switch { VirtualKey.Left => Focused - step, VirtualKey.Right => Focused + step, VirtualKey.Home => 0, VirtualKey.End => 1, _ => null };
            if (to is null) return;
            Move(to.Value);
            args.Handled = true;
        };
    }

    /// <summary>The moment that is looked at, as a share of the time line.</summary>
    public double Focused { get; private set; } = 1;
    public event Action<double>? FocusMoved;

    public void Show(Past now, int shownHours, double focus)
    {
        (past, hours, Focused) = (now, shownHours, focus);
        Height = Axis + past.Rows.Count * (Row + Gap) + 4;
        canvas?.Invalidate();
        PlaceWindow();
        AutomationProperties.SetName(this, $"Load of {past.Rows.Count} servers over the time shown, with {past.Events.Count} events. Use the arrow keys to move through the time.");
    }

    protected override AutomationPeer OnCreateAutomationPeer() => new Peer(this);

    private sealed partial class Peer(Timeline owner) : FrameworkElementAutomationPeer(owner)
    {
        protected override AutomationControlType GetAutomationControlTypeCore() => AutomationControlType.Slider;
        protected override string GetClassNameCore() => nameof(Timeline);
        protected override string GetItemStatusCore() => $"At {Wording.Moment(owner.past.At(owner.Focused), DateTimeOffset.Now)}";
    }

    private double Span => Math.Max(1, ActualWidth - Label - Edge);
    private double Step => Span / Math.Max(1, past.Steps);

    private void Look(PointerRoutedEventArgs args) => Move((args.GetCurrentPoint(this).Position.X - Label) / Span);

    private void Move(double to)
    {
        Focused = Math.Clamp(to, 0, 1);
        PlaceWindow();
        FocusMoved?.Invoke(Focused);
    }

    private void PlaceWindow()
    {
        window.Width = Step * 2 + 6;
        window.Height = past.Rows.Count * (Row + Gap) + 7;
        window.Margin = new Thickness(Math.Clamp(Label + Span * Focused - Step - 4, Label - 4, Math.Max(Label, ActualWidth - window.Width)), Axis - 6, -8, -8);
        window.Visibility = past.Rows.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
    }

    /// <summary>What the step below the pointer says.</summary>
    private void Explain(Point at)
    {
        int row = (int)((at.Y - Axis) / (Row + Gap)), step = (int)((at.X - Label) / Step);
        var known = at.X >= Label && at.Y >= Axis && row < past.Rows.Count && step < past.Rows[row].Load.Count;
        tip.IsEnabled = known;
        if (!known) { tip.IsOpen = false; return; }
        var load = past.Rows[row].Load[step];
        tip.Content = $"{past.Rows[row].Server} at {Time(past.At((double)step / past.Steps))}: {(load is null ? "no reading" : $"processor {load.Percent()}")}";
    }

    private string Time(DateTimeOffset at) => hours > 24 ? $"{Wording.Day(at)}, {Wording.Clock(at)}" : Wording.Clock(at);

    /// <summary>Round times along the top, as many as fit.</summary>
    private IEnumerable<(DateTimeOffset At, string Text)> Marks()
    {
        var every = hours <= 1 ? TimeSpan.FromMinutes(10) : hours <= 24 ? TimeSpan.FromHours(3) : hours <= 168 ? TimeSpan.FromDays(1) : TimeSpan.FromDays(4);
        var from = past.From.ToLocalTime();
        var at = from.Date + TimeSpan.FromTicks((from.TimeOfDay.Ticks / every.Ticks + 1) * every.Ticks);
        // The word "now" needs its place at the end.
        for (var end = past.To.ToLocalTime() - (past.To - past.From) * 0.055; at < end; at += every)
            yield return (at, hours > 24 ? at.ToString("d MMM", CultureInfo.InvariantCulture) : at.ToString("HH:mm", CultureInfo.InvariantCulture));
    }

    private void Draw(CanvasVirtualControl sender, CanvasRegionsInvalidatedEventArgs args)
    {
        foreach (var region in args.InvalidatedRegions)
        {
            using var drawing = sender.CreateDrawingSession(region);
            Draw(drawing, region);
        }
    }

    private void Draw(CanvasDrawingSession drawing, Rect region)
    {
        using var small = new CanvasTextFormat { FontFamily = "Cascadia Mono", FontSize = 12, WordWrapping = CanvasWordWrapping.NoWrap };
        using var names = new CanvasTextFormat
        {
            FontFamily = "Cascadia Mono", FontSize = 13, FontWeight = Microsoft.UI.Text.FontWeights.SemiBold, WordWrapping = CanvasWordWrapping.NoWrap,
            VerticalAlignment = CanvasVerticalAlignment.Center, TrimmingGranularity = CanvasTextTrimmingGranularity.Character, TrimmingSign = CanvasTrimmingSign.Ellipsis,
        };
        using var dashes = new CanvasStrokeStyle { CustomDashStyle = [1.2f, 3], DashCap = CanvasCapStyle.Round };
        Windows.UI.Color text = Paint.Color("GlowText"), quiet = Paint.Color("GlowText3"), red = Paint.Color("GlowRed");

        foreach (var (at, words) in Marks()) drawing.DrawText(words, (float)(Label + Span * past.Position(at)), 2, quiet, small);
        small.HorizontalAlignment = CanvasHorizontalAlignment.Right;
        if (past.Rows.Count > 0) drawing.DrawText("now", (float)(Label + Span), 2, text, small);

        // Steps end on whole pixels, or some gaps would look wider than others.
        double Side(int i) => Math.Round(Label + i * Step);
        for (var i = Math.Max(0, (int)((region.Top - Axis) / (Row + Gap)) - 1); i < past.Rows.Count; i++)
        {
            var y = Axis + i * (Row + Gap);
            if (y > region.Bottom) break;
            var row = past.Rows[i];
            var last = row.Load.Count - 1;
            while (last >= 0 && row.Load[last] is null) last--;
            // The newest step is empty until its first reading comes in.
            var silent = last < row.Load.Count - 2;
            drawing.DrawText(row.Server, new Rect(0, y, Label - 10, Row), silent ? red : text, names);
            for (var step = 0; step < row.Load.Count; step++)
                if (row.Load[step] is { } load)
                    drawing.FillRoundedRectangle(new Rect(Side(step), y, Math.Max(1, Side(step + 1) - Side(step) - 2), Row), 3, 3, Heat(load));
            if (silent && last >= 0) drawing.DrawLine((float)Side(last + 1) + 2, (float)(y + Row / 2), (float)(Label + Span), (float)(y + Row / 2), red, 1.8f, dashes);
        }

        foreach (var item in past.Events)
        {
            var row = 0;
            while (row < past.Rows.Count && past.Rows[row].Server != item.Server) row++;
            if (row == past.Rows.Count) continue;
            Mark(drawing, item.Kind, new Vector2((float)(Label + Span * past.Position(item.At)), (float)(Axis + row * (Row + Gap) + Row / 2)));
        }
    }

    /// <summary>High contrast has no shades: the busier, the more of the text's color.</summary>
    public static Windows.UI.Color Heat(double load) => Paint.HighContrast ? Paint.Color("GlowText").Fade(0.12 + 0.2 * Paint.Level(load)) : Paint.Heat(load);

    private static void Mark(CanvasDrawingSession drawing, ActivityKind kind, Vector2 at)
    {
        Vector2[]? shape = kind switch
        {
            ActivityKind.Deploy => [new(0, -6.5f), new(6.5f, 0), new(0, 6.5f), new(-6.5f, 0)],
            ActivityKind.Playbook => [new(-5, -5), new(5, -5), new(5, 5), new(-5, 5)],
            ActivityKind.Alert or ActivityKind.Offline => [new(0, -6), new(6.5f, 5), new(-6.5f, 5)],
            _ => null,
        };
        if (shape is null) return;
        using var round = new CanvasStrokeStyle { LineJoin = CanvasLineJoin.Round };
        using var geometry = CanvasGeometry.CreatePolygon(drawing, [.. shape.Select(p => p + at)]);
        drawing.DrawGeometry(geometry, Paint.HighContrast ? Paint.Color("StageFill") : Paint.Rgb(0x1A1B18), 5, round);
        drawing.FillGeometry(geometry, Paint.Color(kind is ActivityKind.Alert or ActivityKind.Offline ? "GlowRed" : "GlowText"));
    }
}
