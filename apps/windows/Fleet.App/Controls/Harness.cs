// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Globalization;
using System.Numerics;
using Microsoft.Graphics.Canvas;
using Microsoft.Graphics.Canvas.Geometry;
using Microsoft.UI;
using Microsoft.UI.Composition;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Hosting;

namespace Fleet.App.Controls;

/// <summary>Where a cable ends, and what is said about its server.</summary>
public sealed record CableEnd(string Name, double Y, bool Live, double Load);

/// <summary>
/// This computer with a cable to every server, and signals that travel along
/// them while the servers answer. It stays in view while the rack scrolls by.
/// All of it is moved by the compositor, so it is smooth whatever the app does.
/// </summary>
public sealed partial class Harness : Grid
{
    /// <summary>Half the height of the computer with its label.</summary>
    private const double Room = 84;
    private const double SlowestSignal = 4.6;

    private readonly Grid wires = new();
    private readonly Computer computer = new() { HorizontalAlignment = HorizontalAlignment.Left };
    private readonly StackPanel picture = new() { Spacing = 10, HorizontalAlignment = HorizontalAlignment.Left, VerticalAlignment = VerticalAlignment.Top };
    private readonly Compositor compositor;
    /// <summary>Y is where the cables leave the computer; the other values are what it is computed from.</summary>
    private readonly CompositionPropertySet place;
    private readonly List<AnimationController> signals = [];
    private List<CableEnd> ends = [];
    private ScrollViewer? scroller;
    private double height, drawnWidth;

    public Harness()
    {
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        IsHitTestVisible = false;
        picture.Children.Add(computer);
        picture.Children.Add(new TextBlock { Text = "this PC", Style = Paint.Style("GlowCode"), FontSize = 12, Opacity = 0.85, HorizontalAlignment = HorizontalAlignment.Center });
        Children.Add(wires);
        Children.Add(picture);
        ElementCompositionPreview.SetIsTranslationEnabled(picture, true);
        compositor = ElementCompositionPreview.GetElementVisual(this).Compositor;
        place = compositor.CreatePropertySet();
        foreach (var name in new[] { "Y", "Half", "Top", "Low", "High", "Middle" }) place.InsertScalar(name, 0);
        SizeChanged += (_, _) => { if (Math.Abs(ActualWidth - drawnWidth) > 0.5) Draw(); };
        Loaded += (_, _) => Follow();
        Unloaded += (_, _) =>
        {
            if (IsLoaded) return;
            LayoutUpdated -= Moved;
            scroller = null;
        };
    }

    /// <summary>The computer is smaller where there is little room.</summary>
    private bool Small => ActualWidth < 240;
    private double ComputerWidth => Small ? 92 : 132;

    public void Show(List<CableEnd> cables, double total)
    {
        if (total == height && cables.SequenceEqual(ends)) return;
        // Only the pace of the signals: no reason to draw anything again.
        var same = total == height && cables.Select(c => c with { Load = 0 }).SequenceEqual(ends.Select(c => c with { Load = 0 }));
        (ends, height) = (cables, total);
        if (same) SetPace(); else Draw();
        Measure();
    }

    /// <summary>Signals rest while nobody looks.</summary>
    public bool Running
    {
        get;
        set
        {
            if (field == value) return;
            field = value;
            foreach (var signal in signals) if (value) signal.Resume(); else signal.Pause();
        }
    } = true;

    /// <summary>Keeps the computer in the middle of what is visible.</summary>
    private void Follow()
    {
        if (scroller is not null) return;
        for (var parent = (DependencyObject)this; parent is not null && scroller is null; parent = Microsoft.UI.Xaml.Media.VisualTreeHelper.GetParent(parent)) scroller = parent as ScrollViewer;
        if (scroller is null) return;
        var scroll = ElementCompositionPreview.GetScrollViewerManipulationPropertySet(scroller);
        var y = compositor.CreateExpressionAnimation("Clamp(place.Half - place.Top - scroll.Translation.Y, place.Low, place.High)");
        y.SetReferenceParameter("place", place);
        y.SetReferenceParameter("scroll", scroll);
        place.StartAnimation("Y", y);
        var offset = compositor.CreateExpressionAnimation("Vector3(6, place.Y - place.Middle, 0)");
        offset.SetReferenceParameter("place", place);
        ElementCompositionPreview.GetElementVisual(picture).Properties.InsertVector3("Translation", Vector3.Zero);
        ElementCompositionPreview.GetElementVisual(picture).StartAnimation("Translation", offset);
        LayoutUpdated += Moved;
        Measure();
    }

    private void Moved(object? sender, object args) => Measure();

    private void Measure()
    {
        if (scroller is null || !IsLoaded || scroller.Content is not UIElement content) return;
        var top = TransformToVisual(content).TransformPoint(default).Y;
        place.InsertScalar("Half", (float)(scroller.ViewportHeight / 2));
        place.InsertScalar("Top", (float)top);
        place.InsertScalar("Low", (float)Math.Min(Room, height / 2));
        place.InsertScalar("High", (float)Math.Max(height - Room, height / 2));
    }

    private void Draw()
    {
        drawnWidth = ActualWidth;
        signals.Clear();
        if (drawnWidth < 1 || height < 1) return;
        computer.Width = ComputerWidth;
        // From the top of the drawing to where the cables come out of it.
        place.InsertScalar("Middle", (float)(ComputerWidth * 0.42));
        double start = ComputerWidth + 8, bend = start + (Small ? 10 : 26), end = drawnWidth, middle = (bend + end) / 2;

        var root = compositor.CreateContainerVisual();
        var cables = compositor.CreateShapeVisual();
        cables.Size = new Vector2((float)end, (float)height);
        root.Children.InsertAtTop(cables);

        // A cable goes straight out and then in one soft bend to its server. Seen from where it
        // starts, every bend is the same curve, only higher or lower.
        using var curve = new CanvasPathBuilder(CanvasDevice.GetSharedDevice());
        curve.BeginFigure((float)bend, 0);
        curve.AddCubicBezier(new Vector2((float)middle, 0), new Vector2((float)middle, 1), new Vector2((float)end, 1));
        curve.EndFigure(CanvasFigureLoop.Open);
        var bendPath = new CompositionPath(CanvasGeometry.CreatePath(curve));

        var straight = compositor.CreateLineGeometry();
        (straight.Start, straight.End) = (new Vector2((float)start, 0), new Vector2((float)bend, 0));
        cables.Shapes.Add(Wire(straight, "GlowCable", 1, false));
        cables.Shapes[0].StartAnimation("Offset", Expression("Vector2(0, place.Y)"));

        foreach (var item in ends)
        {
            var wire = Wire(compositor.CreatePathGeometry(bendPath), item.Live ? "GlowCable" : "GlowRed", item.Live ? 1 : 1.4f, !item.Live);
            wire.StartAnimation("Offset", Expression("Vector2(0, place.Y)"));
            // Never exactly level: a curve without any height would not be drawn.
            wire.StartAnimation("Scale", Expression(FormattableString.Invariant($"Vector2(1, {item.Y} - place.Y + 0.017)")));
            cables.Shapes.Add(wire);
            if (item.Live && Paint.Moves) root.Children.InsertAtTop(Signal(item, start, bend, middle, end));
        }
        ElementCompositionPreview.SetElementChildVisual(wires, root);
        SetPace();
        if (!Running) foreach (var signal in signals) signal.Pause();
    }

    private ExpressionAnimation Expression(string text, CompositionPropertySet? clock = null)
    {
        var expression = compositor.CreateExpressionAnimation(text);
        expression.SetReferenceParameter("place", place);
        if (clock is not null) expression.SetReferenceParameter("clock", clock);
        return expression;
    }

    private CompositionSpriteShape Wire(CompositionGeometry geometry, string color, float thickness, bool broken)
    {
        var wire = compositor.CreateSpriteShape(geometry);
        wire.StrokeBrush = compositor.CreateColorBrush(Paint.Color(color));
        wire.StrokeThickness = thickness;
        wire.IsStrokeNonScaling = true;
        if (broken) { wire.StrokeDashArray.Add(3); wire.StrokeDashArray.Add(4); }
        return wire;
    }

    /// <summary>A spark that runs along a cable for ever.</summary>
    private SpriteVisual Signal(CableEnd item, double start, double bend, double middle, double end)
    {
        const float size = 14;
        var glow = compositor.CreateRadialGradientBrush();
        glow.ColorStops.Add(compositor.CreateColorGradientStop(0, Paint.Color("GlowBright")));
        glow.ColorStops.Add(compositor.CreateColorGradientStop(0.2f, Paint.Color("GlowBright")));
        glow.ColorStops.Add(compositor.CreateColorGradientStop(0.32f, Paint.Color("GlowAccent").Fade(0.5)));
        glow.ColorStops.Add(compositor.CreateColorGradientStop(1, Paint.Color("GlowAccent").Fade(0)));
        var spark = compositor.CreateSpriteVisual();
        spark.Size = new Vector2(size);
        spark.Brush = glow;

        // Every server at another point of the way.
        var seed = (float)(0.03 + 0.94 * (item.Name.Aggregate(7, (sum, letter) => (sum * 31 + letter) % 997) / 997.0));
        var clock = compositor.CreatePropertySet();
        clock.InsertScalar("T", seed);
        clock.InsertScalar("U", 0);
        var linear = compositor.CreateLinearEasingFunction();
        var run = compositor.CreateScalarKeyFrameAnimation();
        run.InsertKeyFrame(0, seed, linear);
        run.InsertKeyFrame(1 - seed, 1, linear);
        run.InsertKeyFrame(1 - seed + 0.0001f, 0, linear);
        run.InsertKeyFrame(1, seed, linear);
        run.Duration = TimeSpan.FromSeconds(SlowestSignal);
        run.IterationBehavior = AnimationIterationBehavior.Forever;
        clock.StartAnimation("T", run);
        signals.Add(clock.TryGetAnimationController("T"));
        // The first 18% of the way are straight, U is the share of the bend after them.
        clock.StartAnimation("U", Expression("Max(0, (clock.T - 0.18) / 0.82)", clock));

        spark.StartAnimation("Offset", Expression(string.Create(CultureInfo.InvariantCulture, $"""
            Vector3(
                ({start} - {bend}) * (1 - Min(1, clock.T / 0.18))
                    + {bend} * (1 - clock.U) * (1 - clock.U) * (1 - clock.U) + 3 * {middle} * clock.U * (1 - clock.U) + {end} * clock.U * clock.U * clock.U - {size / 2},
                place.Y + ({item.Y} - place.Y) * clock.U * clock.U * (3 - 2 * clock.U) - {size / 2},
                0)
            """), clock));
        spark.StartAnimation("Opacity", Expression("Clamp(Min(clock.T, 1 - clock.T) * 8, 0, 1)", clock));
        return spark;
    }

    /// <summary>A busy server's signals are faster.</summary>
    private void SetPace()
    {
        var live = ends.Where(e => e.Live).ToList();
        for (var i = 0; i < Math.Min(signals.Count, live.Count); i++) signals[i].PlaybackRate = (float)(SlowestSignal / (SlowestSignal - 2.4 * live[i].Load));
    }
}
