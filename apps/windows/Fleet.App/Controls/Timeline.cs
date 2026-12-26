// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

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
/// One row of steps per server; the darker the calmer. A click or the arrow keys
/// put a frame around a moment, and the table below shows what happened then.
/// </summary>
public sealed partial class Timeline : UserControl, IDrawn
{
    /// <summary>What the names of the servers get.</summary>
    private const double Label = 128;
    /// <summary>Edge is room for a sign that sits exactly at now; Gap is between two rows, Space between two steps.</summary>
    private const double Row = 18, Gap = 4, Space = 5, Axis = 28, Edge = 6;

    private readonly Grid root = new() { Background = new Microsoft.UI.Xaml.Media.SolidColorBrush(Colors.Transparent) };
    private readonly Border window = new()
    {
        HorizontalAlignment = HorizontalAlignment.Left, VerticalAlignment = VerticalAlignment.Top, IsHitTestVisible = false,
        BorderThickness = new Thickness(1), CornerRadius = new CornerRadius(4),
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
        FocusVisualMargin = new Thickness(-10);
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
            if (args.Key == VirtualKey.Escape && Focused is not null) { Move(null); args.Handled = true; return; }
            var from = Focused ?? 1;
            double? to = args.Key switch { VirtualKey.Left => from - step, VirtualKey.Right => from + step, VirtualKey.Home => 0, VirtualKey.End => 1, _ => null };
            if (to is null) return;
            Move(to);
            args.Handled = true;
        };
    }

    public void Redraw() { canvas?.Invalidate(); PlaceWindow(); }

    /// <summary>The moment that is looked at, as a share of the time line; null for all of it.</summary>
    public double? Focused { get; private set; }
    public event Action<double?>? FocusMoved;

    public void Show(Past now, int shownHours, double? focus)
    {
        (past, hours, Focused) = (now, shownHours, focus);
        Height = past.Rows.Count * (Row + Gap) + Axis + 6;
        canvas?.Invalidate();
        PlaceWindow();
        AutomationProperties.SetName(this, $"Load of {past.Rows.Count} servers over the time shown, with {past.Events.Count} events. The arrow keys go through the time, Escape shows all of it.");
    }

    protected override AutomationPeer OnCreateAutomationPeer() => new Peer(this);

    private sealed partial class Peer(Timeline owner) : FrameworkElementAutomationPeer(owner)
    {
        protected override AutomationControlType GetAutomationControlTypeCore() => AutomationControlType.Slider;
        protected override string GetClassNameCore() => nameof(Timeline);
        protected override string GetItemStatusCore() => owner.Focused is { } at ? $"At {Wording.Moment(owner.past.At(at), DateTimeOffset.Now)}" : "All of the time";
    }

    private double Span => Math.Max(1, ActualWidth - Label - Edge);
    private double Step => Span / Math.Max(1, past.Steps);

    private void Look(PointerRoutedEventArgs args) => Move((args.GetCurrentPoint(this).Position.X - Label) / Span);

    private void Move(double? to)
    {
        Focused = to is { } share ? Math.Clamp(share, 0, 1) : null;
        PlaceWindow();
        FocusMoved?.Invoke(Focused);
    }

    private void PlaceWindow()
    {
        window.Visibility = past.Rows.Count > 0 && Focused is not null ? Visibility.Visible : Visibility.Collapsed;
        if (Focused is not { } at) return;
        window.Width = Step * 2 + 6;
        window.Height = past.Rows.Count * (Row + Gap) + 4;
        window.Margin = new Thickness(Math.Clamp(Label + Span * at - Step - 4, Label - 4, Math.Max(Label, ActualWidth - window.Width)), Axis - 4, 0, 0);
        window.BorderBrush = Paint.Brush("InkText2");
    }

    /// <summary>What the step below the pointer says.</summary>
    private void Explain(Point at)
    {
        int row = (int)((at.Y - Axis) / (Row + Gap)), step = (int)((at.X - Label) / Step);
        var known = at.X >= Label && at.Y >= Axis && row < past.Rows.Count && step < past.Rows[row].Load.Count;
        tip.IsEnabled = known;
        if (!known) { tip.IsOpen = false; return; }
        var load = past.Rows[row].Load[step];
        tip.Content = $"{past.Rows[row].Server} at {Time(past.At((double)step / past.Steps))}: {(load is null ? "no reading" : $"CPU {load.Percent()}")}";
    }

    private string Time(DateTimeOffset at) => hours > 24 ? $"{Wording.Day(at)}, {Wording.Clock(at)}" : Wording.Clock(at);

    /// <summary>Round times above the rows, few enough to stay quiet.</summary>
    private IEnumerable<(DateTimeOffset At, string Text)> Marks()
    {
        var every = hours <= 1 ? TimeSpan.FromMinutes(10) : hours <= 24 ? TimeSpan.FromHours(3) : hours <= 168 ? TimeSpan.FromDays(2) : TimeSpan.FromDays(7);
        var from = past.From.ToLocalTime();
        var at = from.Date + TimeSpan.FromTicks((from.TimeOfDay.Ticks / every.Ticks + 1) * every.Ticks);
        // The word "now" needs its place at the end.
        for (var end = past.To.ToLocalTime() - (past.To - past.From) * Math.Clamp(104 / Math.Max(Span, 1), 0, 0.5); at < end; at += every)
            yield return (at, hours > 24 ? Wording.Day(at) : Wording.Clock(at));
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
        using var small = new CanvasTextFormat { FontFamily = "Segoe UI Variable Text", FontSize = 12, WordWrapping = CanvasWordWrapping.NoWrap };
        using var names = new CanvasTextFormat
        {
            FontFamily = "Segoe UI Variable Text", FontSize = 13, WordWrapping = CanvasWordWrapping.NoWrap,
            VerticalAlignment = CanvasVerticalAlignment.Center, TrimmingGranularity = CanvasTextTrimmingGranularity.Character, TrimmingSign = CanvasTrimmingSign.Ellipsis,
        };
        using var dots = new CanvasStrokeStyle { CustomDashStyle = [0.1f, 2.6f], DashCap = CanvasCapStyle.Round };
        Windows.UI.Color text = Paint.Color("InkText"), quiet = Paint.Color("InkText3");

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
            drawing.DrawText(row.Server, new Rect(0, y - 1, Label - 14, Row), silent ? quiet : text, names);
            for (var step = 0; step < row.Load.Count; step++)
            {
                if (row.Load[step] is not { } load) continue;
                var width = Math.Max(1, Side(step + 1) - Side(step) - (Step > 12 ? Space : 2));
                var corner = (float)Math.Min(1.5, width / 2);
                drawing.FillRoundedRectangle(new Rect(Side(step), y, width, Row), corner, corner, Paint.Heat(load));
            }
            if (silent && last >= 0) drawing.DrawLine((float)Side(last + 1) + 3, (float)(y + Row / 2), (float)(Label + Span), (float)(y + Row / 2), quiet, 2f, dots);
        }

        const float over = 2;
        foreach (var (at, words) in Marks()) drawing.DrawText(words, (float)(Label + Span * past.Position(at)), over, quiet, small);
        small.HorizontalAlignment = CanvasHorizontalAlignment.Right;
        if (past.Rows.Count > 0) drawing.DrawText("now", (float)(Label + Span), over, quiet, small);
    }
}
