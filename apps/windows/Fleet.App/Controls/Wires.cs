// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Numerics;
using Microsoft.Graphics.Canvas;
using Microsoft.Graphics.Canvas.Geometry;
using Microsoft.UI.Composition;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Hosting;
using Windows.Foundation;

namespace Fleet.App.Controls;

/// <summary>Where a cable ends, and what is said about its server.</summary>
public sealed record WireEnd(string Name, Point At, bool Live);

/// <summary>
/// Cables from the foot of the computer to the first row below it, with a signal that
/// travels along each now and then. The compositor moves them, so they are smooth
/// whatever the app does.
/// </summary>
public sealed partial class Wires : Grid, IDrawn
{
    private const double Travel = 6.5;
    private readonly Compositor compositor;
    private readonly List<AnimationController> signals = [];
    private Point left, right;
    private IReadOnlyList<WireEnd> ends = [];

    public Wires()
    {
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        IsHitTestVisible = false;
        compositor = ElementCompositionPreview.GetElementVisual(this).Compositor;
    }

    public void Redraw() => Draw();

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

    /// <summary>All points are from the upper left corner of this element.</summary>
    public void Show(Point leftFoot, Point rightFoot, IReadOnlyList<WireEnd> cables)
    {
        if (leftFoot == left && rightFoot == right && cables.SequenceEqual(ends)) return;
        (left, right, ends) = (leftFoot, rightFoot, cables);
        Draw();
    }

    private void Draw()
    {
        signals.Clear();
        var root = compositor.CreateContainerVisual();
        var cables = compositor.CreateShapeVisual();
        cables.Size = new Vector2(4000, 2000);
        root.Children.InsertAtTop(cables);
        foreach (var item in ends)
        {
            using var course = Course(item.At);
            var path = new CompositionPath(course);
            var wire = compositor.CreateSpriteShape(compositor.CreatePathGeometry(path));
            wire.StrokeBrush = compositor.CreateColorBrush(Paint.Color(item.Live ? "Cable" : "CableBad"));
            wire.StrokeThickness = 1.2f;
            if (!item.Live) { wire.StrokeDashArray.Add(2.5f); wire.StrokeDashArray.Add(5.5f); }
            cables.Shapes.Add(wire);
            var end = compositor.CreateSpriteShape(Circle(4));
            end.FillBrush = compositor.CreateColorBrush(Paint.Color(item.Live ? "CableEnd" : "CableBad"));
            end.Offset = new Vector2((float)item.At.X, (float)item.At.Y);
            if (Paint.Theme != ElementTheme.Light && !Paint.HighContrast) root.Children.InsertAtTop(Halo(item));
            cables.Shapes.Add(end);
            if (item.Live && Paint.Moves) root.Children.InsertAtTop(Signal(item, course));
        }
        ElementCompositionPreview.SetElementChildVisual(this, root);
        if (!Running) foreach (var signal in signals) signal.Pause();
    }

    private CompositionEllipseGeometry Circle(float radius)
    {
        var circle = compositor.CreateEllipseGeometry();
        circle.Radius = new Vector2(radius);
        return circle;
    }

    /// <summary>To the left: down, along between the sentence and the row, and down again. To the right: in one bend.</summary>
    private CanvasGeometry Course(Point to)
    {
        using var path = new CanvasPathBuilder(CanvasDevice.GetSharedDevice());
        static Vector2 V(double x, double y) => new((float)x, (float)y);
        var middle = (left.X + right.X) / 2;
        if (to.X < left.X && to.X > left.X - 190)
        {
            // Too near for two bends. It drops at once, so that it does not cross those that go further.
            path.BeginFigure(V(left.X, left.Y));
            path.AddCubicBezier(V(left.X - (left.X - to.X) * 0.35, left.Y), V(to.X, to.Y - (to.Y - left.Y) * 0.2), V(to.X, to.Y));
        }
        else if (to.X < middle)
        {
            var from = left;
            var half = from.Y + (to.Y - from.Y) * 0.52;
            var first = Math.Min(from.X - 60, Math.Max(to.X + 60, from.X - 130));
            var second = to.X < from.X - 120 ? to.X + 54 : first;
            path.BeginFigure(V(from.X, from.Y));
            path.AddCubicBezier(V(from.X - 60, from.Y), V(from.X - 50, half), V(first, half));
            path.AddLine(V(second, half));
            path.AddCubicBezier(V(to.X + 14, half), V(to.X, half + 20), V(to.X, to.Y));
        }
        else
        {
            path.BeginFigure(V(right.X, right.Y));
            path.AddCubicBezier(V(right.X + 34, right.Y), V(to.X, right.Y + 20), V(to.X, to.Y));
        }
        path.EndFigure(CanvasFigureLoop.Open);
        return CanvasGeometry.CreatePath(path);
    }

    private SpriteVisual Halo(WireEnd item)
    {
        var halo = Spark(26, item.Live ? "InkAccent" : "CableBad", 0.55);
        halo.Offset = new Vector3((float)item.At.X - 13, (float)item.At.Y - 13, 0);
        return halo;
    }

    private SpriteVisual Spark(float size, string color, double strength)
    {
        var glow = compositor.CreateRadialGradientBrush();
        glow.ColorStops.Add(compositor.CreateColorGradientStop(0, Paint.Color(color).Fade(strength)));
        glow.ColorStops.Add(compositor.CreateColorGradientStop(1, Paint.Color(color).Fade(0)));
        var spark = compositor.CreateSpriteVisual();
        (spark.Size, spark.Brush) = (new Vector2(size), glow);
        return spark;
    }

    /// <summary>A soft light that runs along a cable, rests and runs again. Every server's at another moment.</summary>
    private SpriteVisual Signal(WireEnd item, CanvasGeometry course)
    {
        const float size = 16;
        var spark = Spark(size, "SlatBright", 1);
        var clock = compositor.CreatePropertySet();
        clock.InsertScalar("X", (float)left.X);
        clock.InsertScalar("Y", (float)left.Y);
        clock.InsertScalar("Seen", 0);
        var wait = TimeSpan.FromSeconds(Travel * (item.Name.Aggregate(7, (sum, letter) => (sum * 31 + letter) % 997) / 997.0));
        // The course in small straight pieces, slow at both ends.
        const int pieces = 48;
        ScalarKeyFrameAnimation across = compositor.CreateScalarKeyFrameAnimation(), down = compositor.CreateScalarKeyFrameAnimation();
        var linear = compositor.CreateLinearEasingFunction();
        var length = course.ComputePathLength();
        for (var i = 0; i <= pieces; i++)
        {
            var share = (float)i / pieces;
            var at = course.ComputePointOnPath(length * share * share * (3 - 2 * share));
            across.InsertKeyFrame(share * 0.6f, at.X, linear);
            down.InsertKeyFrame(share * 0.6f, at.Y, linear);
        }
        across.InsertKeyFrame(1, (float)item.At.X, linear);
        down.InsertKeyFrame(1, (float)item.At.Y, linear);
        var seen = compositor.CreateScalarKeyFrameAnimation();
        seen.InsertKeyFrame(0, 0);
        seen.InsertKeyFrame(0.08f, 1);
        seen.InsertKeyFrame(0.55f, 1);
        seen.InsertKeyFrame(0.62f, 0);
        seen.InsertKeyFrame(1, 0);
        foreach (var (name, animation) in new[] { ("X", across), ("Y", down), ("Seen", seen) })
        {
            animation.Duration = TimeSpan.FromSeconds(Travel);
            animation.DelayTime = wait;
            animation.IterationBehavior = AnimationIterationBehavior.Forever;
            clock.StartAnimation(name, animation);
            if (clock.TryGetAnimationController(name) is { } controller) signals.Add(controller);
        }
        var place = compositor.CreateExpressionAnimation(FormattableString.Invariant($"Vector3(clock.X - {size / 2}, clock.Y - {size / 2}, 0)"));
        place.SetReferenceParameter("clock", clock);
        spark.StartAnimation("Offset", place);
        spark.Opacity = 0;
        var shine = compositor.CreateExpressionAnimation("clock.Seen");
        shine.SetReferenceParameter("clock", clock);
        spark.StartAnimation("Opacity", shine);
        return spark;
    }
}
