// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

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
    /// <summary>What the names of the servers get.</summary>
    private const double Label = 128;
    /// <summary>Edge is room for a sign that sits exactly at now; Gap is between two rows, Space between two steps.</summary>
    private const double Row = 34, Gap = 9, Space = 5, Axis = 34, Edge = 6;

    private readonly Grid root = new() { Background = new Microsoft.UI.Xaml.Media.SolidColorBrush(Colors.Transparent) };
    private readonly Border window = new()
    {
        HorizontalAlignment = HorizontalAlignment.Left, VerticalAlignment = VerticalAlignment.Top, IsHitTestVisible = false,
        BorderThickness = new Thickness(1.6), CornerRadius = new CornerRadius(13),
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
        ActualThemeChanged += (_, _) => { canvas?.Invalidate(); PlaceWindow(); };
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
        Height = past.Rows.Count * (Row + Gap) + Axis;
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
        window.Width = Step * 2 + 9;
        window.Height = past.Rows.Count * (Row + Gap) + 5;
        window.Margin = new Thickness(Math.Clamp(Label + Span * Focused - Step - 7, Label - 7, Math.Max(Label, ActualWidth - window.Width)), -7, -8, -8);
        // Hardly more than a breath on the ground; in high contrast a clear frame.
        window.BorderBrush = Paint.Brush(Paint.HighContrast ? "InkText" : "InkText3", ActualTheme);
        window.Opacity = Paint.HighContrast ? 1 : 0.55;
        window.Visibility = past.Rows.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
    }

    /// <summary>What the step below the pointer says.</summary>
    private void Explain(Point at)
    {
        int row = (int)(at.Y / (Row + Gap)), step = (int)((at.X - Label) / Step);
        var known = at.X >= Label && at.Y >= 0 && row < past.Rows.Count && step < past.Rows[row].Load.Count;
        tip.IsEnabled = known;
        if (!known) { tip.IsOpen = false; return; }
        var load = past.Rows[row].Load[step];
        tip.Content = $"{past.Rows[row].Server} at {Time(past.At((double)step / past.Steps))}: {(load is null ? "no reading" : $"processor {load.Percent()}")}";
    }

    private string Time(DateTimeOffset at) => hours > 24 ? $"{Wording.Day(at)}, {Wording.Clock(at)}" : Wording.Clock(at);

    /// <summary>Round times below the rows, few enough to stay quiet.</summary>
    private IEnumerable<(DateTimeOffset At, string Text)> Marks()
    {
        var every = hours <= 1 ? TimeSpan.FromMinutes(15) : hours <= 24 ? TimeSpan.FromHours(6) : hours <= 168 ? TimeSpan.FromDays(2) : TimeSpan.FromDays(7);
        var from = past.From.ToLocalTime();
        var at = from.Date + TimeSpan.FromTicks((from.TimeOfDay.Ticks / every.Ticks + 1) * every.Ticks);
        // The word "now" needs its place at the end.
        for (var end = past.To.ToLocalTime() - (past.To - past.From) * 0.07; at < end; at += every)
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
        using var small = new CanvasTextFormat { FontFamily = "Segoe UI Variable Text", FontSize = 14, WordWrapping = CanvasWordWrapping.NoWrap };
        using var names = new CanvasTextFormat
        {
            FontFamily = "Segoe UI Variable Text", FontSize = 16, FontWeight = Microsoft.UI.Text.FontWeights.SemiBold, WordWrapping = CanvasWordWrapping.NoWrap,
            VerticalAlignment = CanvasVerticalAlignment.Center, TrimmingGranularity = CanvasTextTrimmingGranularity.Character, TrimmingSign = CanvasTrimmingSign.Ellipsis,
        };
        using var dots = new CanvasStrokeStyle { CustomDashStyle = [0.1f, 2.6f], DashCap = CanvasCapStyle.Round };
        Windows.UI.Color text = Paint.Color("InkText", ActualTheme), quiet = Paint.Color("InkText3", ActualTheme), red = Paint.Color("InkRed", ActualTheme);

        // Steps end on whole pixels, or some gaps would look wider than others.
        double Side(int i) => Math.Round(Label + i * Step);
        for (var i = Math.Max(0, (int)(region.Top / (Row + Gap)) - 1); i < past.Rows.Count; i++)
        {
            var y = i * (Row + Gap);
            if (y > region.Bottom) break;
            var row = past.Rows[i];
            var last = row.Load.Count - 1;
            while (last >= 0 && row.Load[last] is null) last--;
            // The newest step is empty until its first reading comes in.
            var silent = last < row.Load.Count - 2;
            drawing.DrawText(row.Server, new Rect(0, y - 1, Label - 14, Row), silent ? red : text, names);
            for (var step = 0; step < row.Load.Count; step++)
            {
                if (row.Load[step] is not { } load) continue;
                var width = Math.Max(1, Side(step + 1) - Side(step) - (Step > 12 ? Space : 2));
                var corner = (float)Math.Min(7, width / 2);
                drawing.FillRoundedRectangle(new Rect(Side(step), y, width, Row), corner, corner, Paint.Heat(load, ActualTheme));
            }
            if (silent && last >= 0) drawing.DrawLine((float)Side(last + 1) + 3, (float)(y + Row / 2), (float)(Label + Span), (float)(y + Row / 2), red, 2.4f, dots);
        }

        var under = (float)(past.Rows.Count * (Row + Gap) + 5);
        foreach (var (at, words) in Marks()) drawing.DrawText(words, (float)(Label + Span * past.Position(at)), under, quiet, small);
        small.HorizontalAlignment = CanvasHorizontalAlignment.Right;
        if (past.Rows.Count > 0) drawing.DrawText("now", (float)(Label + Span), under, quiet, small);

        foreach (var item in past.Events)
        {
            // Only what may explain the load, and trouble.
            if (item.Kind is not (ActivityKind.Deploy or ActivityKind.Playbook or ActivityKind.Alert or ActivityKind.Offline or ActivityKind.Reboot)) continue;
            var row = 0;
            while (row < past.Rows.Count && past.Rows[row].Server != item.Server) row++;
            if (row == past.Rows.Count) continue;
            var at = new Vector2((float)(Label + Span * past.Position(item.At)), (float)(row * (Row + Gap) + Row / 2));
            drawing.FillCircle(at, 9.5f, Paint.HighContrast ? Paint.Color("Canvas", ActualTheme) : Paint.Rgb(ActualTheme == ElementTheme.Light ? 0xFFFFFFu : 0x0F100Eu).Fade(0.78));
            drawing.FillCircle(at, 5.5f, item.IsTrouble ? red : text);
        }
    }
}
