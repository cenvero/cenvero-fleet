// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Numerics;
using System.Text;
using Microsoft.Graphics.Canvas;
using Microsoft.Graphics.Canvas.Brushes;
using Microsoft.Graphics.Canvas.Geometry;
using Microsoft.Graphics.Canvas.UI.Xaml;
using Microsoft.UI;
using Microsoft.UI.Composition;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Hosting;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Shapes;
using Windows.Foundation;
using Path = Microsoft.UI.Xaml.Shapes.Path;

namespace Fleet.App.Controls;

/// <summary>A status light. Its color is always repeated in words next to it.</summary>
public sealed partial class Light : Grid
{
    private readonly Ellipse glow = new(), bulb = new();

    public Light()
    {
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        VerticalAlignment = VerticalAlignment.Center;
        Children.Add(glow);
        Children.Add(bulb);
        Size = 9;
        Health = Health.Pending;
        Loaded += (_, _) => Health = Health;
        ActualThemeChanged += (_, _) => Health = Health;
    }

    public double Size
    {
        get;
        set
        {
            field = value;
            (Width, Height) = (value, value);
            (bulb.Width, bulb.Height) = (value, value);
            (glow.Width, glow.Height, glow.Margin) = (value * 3.2, value * 3.2, new Thickness(-value * 1.1));
        }
    }

    public Health Health
    {
        get;
        set
        {
            field = value;
            var color = Paint.Color("Light" + value switch { Health.Ok => "Green", Health.Attention or Health.Offline => "Red", _ => "Off" }, ActualTheme);
            // On a light ground a light does not glow.
            glow.Fill = Paint.HighContrast || ActualTheme == ElementTheme.Light ? null : new RadialGradientBrush
            {
                GradientStops = { new GradientStop { Offset = 0.3, Color = color.Fade(0.34) }, new GradientStop { Offset = 0.62, Color = color.Fade(0.1) }, new GradientStop { Offset = 1, Color = color.Fade(0) } },
            };
            bulb.Fill = new SolidColorBrush(color);
        }
    } = (Health)(-1);
}

/// <summary>How busy a server is: fine lines, lit up as far as it is. They fill the width they get.</summary>
public sealed partial class Slats : Grid
{
    private const double Thickness = 2;
    // Clipped, not redrawn, when the load changes: the compositor moves the edge.
    private readonly Path lit = new() { StrokeStartLineCap = PenLineCap.Round, StrokeEndLineCap = PenLineCap.Round, StrokeThickness = Thickness };
    private readonly Path dark = new() { StrokeStartLineCap = PenLineCap.Round, StrokeEndLineCap = PenLineCap.Round, StrokeThickness = Thickness };
    private InsetClip? edge;
    private double built;

    public Slats()
    {
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        Height = 14;
        Children.Add(dark);
        Children.Add(lit);
        SizeChanged += (_, _) => Build();
        ActualThemeChanged += (_, _) => { built = 0; Build(); };
    }

    public int Count { get; set; } = 34;
    public double Load { get; set { field = value; Light(); } }

    private void Build()
    {
        if (ActualWidth < 1 || Math.Abs(built - ActualWidth) < 0.5) return;
        built = ActualWidth;
        var path = new StringBuilder();
        var pitch = (built - Thickness) / (Count - 1);
        // On half pixels, so that all lines are equally sharp.
        for (var i = 0; i < Count; i++) path.Append(FormattableString.Invariant($"M{Math.Round(i * pitch) + Thickness / 2},{Thickness / 2} V{ActualHeight - Thickness / 2} "));
        (dark.Data, lit.Data) = (Paint.Shape(path.ToString()), Paint.Shape(path.ToString()));
        dark.Stroke = Paint.Brush("Slat", ActualTheme);
        lit.Stroke = new LinearGradientBrush
        {
            MappingMode = BrushMappingMode.Absolute, StartPoint = new Point(0, 0), EndPoint = new Point(built, 0),
            GradientStops = { new GradientStop { Offset = 0.5, Color = Paint.Color("SlatLit", ActualTheme) }, new GradientStop { Offset = 0.75, Color = Paint.Color("SlatBright", ActualTheme) } },
        };
        var visual = ElementCompositionPreview.GetElementVisual(lit);
        edge = visual.Compositor.CreateInsetClip(0, -2, edge?.RightInset ?? (float)built, -2);
        visual.Clip = edge;
        Light();
    }

    private void Light()
    {
        if (edge is null) return;
        var inset = (float)(built * (1 - Math.Clamp(Load, 0, 1)));
        if (!Paint.Moves) { edge.RightInset = inset; return; }
        var compositor = edge.Compositor;
        var move = compositor.CreateScalarKeyFrameAnimation();
        move.InsertKeyFrame(1, inset, compositor.CreateCubicBezierEasingFunction(new Vector2(0.1f, 0.9f), new Vector2(0.2f, 1)));
        move.Duration = TimeSpan.FromMilliseconds(700);
        edge.StartAnimation(nameof(InsetClip.RightInset), move);
    }
}

/// <summary>
/// The computer with the fleet's heartbeat on its screen, drawn as on the website. It is
/// the same dark thing in a light window, too. The glow behind it is part of it.
/// </summary>
public sealed partial class Computer : Grid
{
    /// <summary>The drawing's own size; its foot is a line at 135.</summary>
    private const float Wide = 176, High = 142;
    private CanvasControl? canvas;

    public Computer()
    {
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        IsHitTestVisible = false;
        Loaded += (_, _) =>
        {
            if (canvas is not null) return;
            canvas = new CanvasControl { ClearColor = Colors.Transparent, Margin = new Thickness(-Room) };
            canvas.Draw += Draw;
            Children.Add(canvas);
        };
        Unloaded += (_, _) =>
        {
            if (canvas is null || IsLoaded) return;
            canvas.Draw -= Draw;
            Children.Clear();
            canvas.RemoveFromVisualTree();
            canvas = null;
        };
        ActualThemeChanged += (_, _) => canvas?.Invalidate();
    }

    /// <summary>What the glow needs around the drawing.</summary>
    private double Room => (double.IsNaN(Width) ? 212 : Width) * 0.42;
    public bool Connected { get; set { field = value; canvas?.Invalidate(); } } = true;

    /// <summary>Where cables begin: the two ends of its foot, from the upper left corner.</summary>
    public (Point Left, Point Right) Feet
    {
        get { var one = Width / Wide; return (new Point(3 * one, 135 * one), new Point(150 * one, 135 * one)); }
    }

    protected override Size MeasureOverride(Size available)
    {
        var width = double.IsNaN(Width) ? 212 : Width;
        base.MeasureOverride(new Size(width, width * High / Wide));
        return new Size(width, width * High / Wide);
    }

    private void Draw(CanvasControl sender, CanvasDrawEventArgs args)
    {
        var drawing = args.DrawingSession;
        var scale = (float)(Width / Wide);
        var contrast = Paint.HighContrast;
        var light = ActualTheme == ElementTheme.Light;
        if (!contrast && Connected)
        {
            // Warm air behind it.
            var center = new Vector2((float)sender.ActualWidth / 2, (float)sender.ActualHeight / 2);
            using var warm = new CanvasRadialGradientBrush(sender,
                [new CanvasGradientStop { Position = 0, Color = Paint.Rgb(light ? 0xE8783Au : 0xFF7832u).Fade(light ? 0.3 : 0.24) }, new CanvasGradientStop { Position = 0.55f, Color = Paint.Rgb(0xFF7832).Fade(0.09) }, new CanvasGradientStop { Position = 1, Color = Paint.Rgb(0xFF7832).Fade(0) }])
                { Center = center, RadiusX = center.X, RadiusY = center.Y };
            drawing.FillRectangle(0, 0, (float)sender.ActualWidth, (float)sender.ActualHeight, warm);
        }
        drawing.Transform = Matrix3x2.CreateScale(scale) * Matrix3x2.CreateTranslation((float)Room, (float)Room);

        var body = contrast ? Paint.Color("Canvas", ActualTheme) : Paint.Rgb(0x191A17);
        var ink = contrast ? Paint.Color("InkText", ActualTheme) : Paint.Rgb(light ? 0xF6F4ECu : 0xE4E3D7u);
        var lit = contrast ? Paint.Color("AccentFill", ActualTheme) : Connected ? Paint.Rgb(0xFF914A) : Paint.Rgb(0x8F9087);
        using var round = new CanvasStrokeStyle { LineJoin = CanvasLineJoin.Round, StartCap = CanvasCapStyle.Round, EndCap = CanvasCapStyle.Round };
        const float line = 1.4f;

        void Face(params ReadOnlySpan<Vector2> points)
        {
            using var face = CanvasGeometry.CreatePolygon(sender, points.ToArray());
            drawing.FillGeometry(face, body);
            drawing.DrawGeometry(face, ink, line, round);
        }
        void Stroke(Windows.UI.Color color, float width, params ReadOnlySpan<Vector2> points)
        {
            using var path = new CanvasPathBuilder(sender);
            path.BeginFigure(points[0]);
            foreach (var point in points[1..]) path.AddLine(point);
            path.EndFigure(CanvasFigureLoop.Open);
            using var shape = CanvasGeometry.CreatePath(path);
            drawing.DrawGeometry(shape, color, width, round);
        }

        Face(new(24, 14), new(45, 4), new(142, 4), new(155, 13), new(155, 88), new(134, 101), new(24, 101));
        Vector2[] side = [new(134, 14), new(151, 10), new(155, 14), new(155, 88), new(134, 101)];
        using (var edge = CanvasGeometry.CreatePolygon(sender, side))
        {
            using (drawing.CreateLayer(1, edge)) for (var x = 100f; x < 260; x += 4) drawing.DrawLine(x, 0, x - 106, 106, Paint.Rgb(0xAAA99C).Fade(contrast ? 1 : 0.85), 0.85f);
            drawing.DrawGeometry(edge, ink, line, round);
        }
        drawing.FillRoundedRectangle(17, 13, 118, 89, 7, 7, body);
        drawing.DrawRoundedRectangle(17, 13, 118, 89, 7, 7, ink, line);
        drawing.DrawRoundedRectangle(24, 19, 103, 69, 7, 7, ink.Fade(0.5), line);
        if (Connected) for (var y = 24.5f; y < 84; y += 4) drawing.DrawLine(30, y, 121, y, lit.Fade(0.4), 0.6f);
        drawing.DrawRoundedRectangle(29, 23, 93, 61, 8, 8, lit, line);
        // The pulse of the fleet; flat while there is no connection.
        if (Connected) Stroke(lit, 3.4f, new(37, 56), new(56, 56), new(62, 44), new(71, 68), new(78, 50), new(82, 56), new(114, 56)); else Stroke(lit, 3.4f, new(37, 56), new(114, 56));
        Stroke(ink, line, new(30, 95), new(51, 95));
        Stroke(ink, line, new(55, 95), new(60, 95));
        Stroke(ink, line, new(102, 95), new(113, 95));
        drawing.FillCircle(120, 95, 2, lit);
        Stroke(ink, line, new(74, 102), new(74, 108));
        Stroke(ink, line, new(97, 102), new(97, 108));
        Face(new(142, 122), new(129, 108), new(143, 103), new(156, 113), new(156, 118), new(142, 128));
        Face(new(25, 108), new(129, 108), new(142, 122), new(11, 122));
        Face(new(11, 122), new(142, 122), new(142, 128), new(11, 128));
        using var keys = new CanvasStrokeStyle { CustomDashStyle = [3.6f, 1.4f] };
        drawing.DrawLine(31, 112, 123, 112, ink.Fade(0.75), line, keys);
        drawing.DrawLine(26, 116, 128, 116, ink.Fade(0.75), line, keys);
        drawing.DrawLine(19, 120, 135, 120, ink.Fade(0.75), line, keys);
        if (!light) drawing.DrawLine(3, 135, 170, 135, Paint.Color("Cable", ActualTheme), 1);
    }
}
