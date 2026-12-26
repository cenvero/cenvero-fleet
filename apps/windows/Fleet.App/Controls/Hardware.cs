// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Numerics;
using System.Text;
using Microsoft.Graphics.Canvas;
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
        Size = 8;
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
            (glow.Width, glow.Height, glow.Margin) = (value * 2.6, value * 2.6, new Thickness(-value * 0.8));
        }
    }

    public Health Health
    {
        get;
        set
        {
            field = value;
            // Light green would hardly show on a light window.
            var kind = ActualTheme == ElementTheme.Light ? "Ink" : "Glow";
            var color = Paint.Color(kind + value switch { Health.Ok => "Green", Health.Attention or Health.Offline => "Red", _ => "Text3" }, ActualTheme);
            glow.Fill = Paint.HighContrast ? null : new RadialGradientBrush
            {
                GradientStops = { new GradientStop { Offset = 0.3, Color = color.Fade(0.38) }, new GradientStop { Offset = 0.62, Color = color.Fade(0.12) }, new GradientStop { Offset = 1, Color = color.Fade(0) } },
            };
            bulb.Fill = Paint.HighContrast ? new SolidColorBrush(color) : new RadialGradientBrush
            {
                Center = new Point(0.35, 0.3), GradientOrigin = new Point(0.35, 0.3), RadiusX = 0.7, RadiusY = 0.7,
                GradientStops = { new GradientStop { Offset = 0, Color = Mix(color, 0.75) }, new GradientStop { Offset = 1, Color = color } },
            };
        }
    } = (Health)(-1);

    private static Windows.UI.Color Mix(Windows.UI.Color color, double white) => Windows.UI.Color.FromArgb(255,
        (byte)(color.R + (255 - color.R) * white), (byte)(color.G + (255 - color.G) * white), (byte)(color.B + (255 - color.B) * white));
}

/// <summary>The vents of a server unit, lit up as far as it is busy.</summary>
public sealed partial class Slats : Grid
{
    // Clipped, not redrawn, when the load changes: the compositor moves the edge.
    private readonly Path lit = new() { StrokeStartLineCap = PenLineCap.Round, StrokeEndLineCap = PenLineCap.Round };
    private readonly Path dark = new() { StrokeStartLineCap = PenLineCap.Round, StrokeEndLineCap = PenLineCap.Round };
    private InsetClip? edge;

    public Slats()
    {
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        Children.Add(dark);
        Children.Add(lit);
        Loaded += (_, _) => Build();
    }

    public int Count { get; set; } = 28;
    /// <summary>From one slat to the next, in whole pixels so that all are equally sharp.</summary>
    public double Pitch { get; set; } = 5;
    public double Thickness { get; set; } = 2;
    public double Load { get; set { field = value; Light(animated: true); } }

    private void Build()
    {
        if (Height is double.NaN || edge is not null) return;
        Width = Count * Pitch;
        var path = new StringBuilder();
        for (var i = 0; i < Count; i++)
        {
            var x = i * Pitch + Thickness / 2;
            path.Append(FormattableString.Invariant($"M{x},{Thickness / 2} V{Height - Thickness / 2} "));
        }
        (dark.Data, lit.Data) = (Paint.Shape(path.ToString()), Paint.Shape(path.ToString()));
        (dark.StrokeThickness, lit.StrokeThickness) = (Thickness, Thickness);
        dark.Stroke = Paint.Brush("GlowSlat");
        lit.Stroke = new LinearGradientBrush
        {
            MappingMode = BrushMappingMode.Absolute, StartPoint = new Point(0, 0), EndPoint = new Point(Width, 0),
            GradientStops =
            {
                new GradientStop { Offset = 0.45, Color = Paint.Color("GlowAccent") },
                new GradientStop { Offset = 1, Color = Paint.Color("GlowBright") },
            },
        };
        var visual = ElementCompositionPreview.GetElementVisual(lit);
        edge = visual.Compositor.CreateInsetClip(0, -2, (float)Width, -2);
        visual.Clip = edge;
        Light(animated: true);
    }

    private void Light(bool animated)
    {
        if (edge is null) return;
        var inset = (float)(Width * (1 - Math.Clamp(Load, 0, 1)));
        if (!animated || !Paint.Moves) { edge.RightInset = inset; return; }
        var compositor = edge.Compositor;
        var move = compositor.CreateScalarKeyFrameAnimation();
        move.InsertKeyFrame(1, inset, compositor.CreateCubicBezierEasingFunction(new Vector2(0.1f, 0.9f), new Vector2(0.2f, 1)));
        move.Duration = TimeSpan.FromMilliseconds(700);
        edge.StartAnimation(nameof(InsetClip.RightInset), move);
    }
}

/// <summary>The controller, drawn in the line style of the website.</summary>
public sealed partial class Computer : Grid
{
    private CanvasControl? canvas;

    public Computer()
    {
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        Loaded += (_, _) =>
        {
            if (canvas is not null) return;
            canvas = new CanvasControl { ClearColor = Colors.Transparent };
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
    }

    public bool Connected { get; set { field = value; canvas?.Invalidate(); } } = true;

    protected override Size MeasureOverride(Size available)
    {
        var width = double.IsNaN(Width) ? 130 : Width;
        var size = new Size(width, width * 119 / 130);
        foreach (var child in Children) child.Measure(size);
        return size;
    }

    private void Draw(CanvasControl sender, CanvasDrawEventArgs args)
    {
        var drawing = args.DrawingSession;
        drawing.Transform = Matrix3x2.CreateScale((float)sender.ActualWidth / 130);
        var ink = Paint.Color("GlowText");
        var light = Paint.Color(Connected ? "GlowAccent" : "GlowText3");
        var body = Paint.HighContrast ? Paint.Color("StageFill") : Paint.Rgb(0x1B1C19);
        using var round = new CanvasStrokeStyle { LineJoin = CanvasLineJoin.Round };

        void Face(params Vector2[] points)
        {
            using var face = CanvasGeometry.CreatePolygon(sender, points);
            drawing.FillGeometry(face, body);
            drawing.DrawGeometry(face, ink, 1.1f, round);
        }

        Vector2[] side = [new(100, 16), new(122, 7), new(122, 78), new(100, 91)];
        Face(side);
        using (var edge = CanvasGeometry.CreatePolygon(sender, side))
        using (drawing.CreateLayer(1, edge))
            for (var y = 0f; y < 150; y += 3.4f) drawing.DrawLine(98, y, 124, y - 22, ink.Fade(0.45), 0.6f);
        Face(new(10, 16), new(30, 7), new(122, 7), new(100, 16));
        drawing.FillRoundedRectangle(8, 16, 92, 75, 5, 5, body);
        drawing.DrawRoundedRectangle(8, 16, 92, 75, 5, 5, ink, 1.1f);

        drawing.FillRoundedRectangle(17, 24, 74, 50, 5, 5, light.Fade(0.13));
        if (Connected) for (var y = 26f; y < 74; y += 3) drawing.DrawLine(17.5f, y, 90.5f, y, light.Fade(0.16), 0.8f);
        drawing.DrawRoundedRectangle(17, 24, 74, 50, 5, 5, light, 1.5f);
        // The pulse of the fleet; flat while there is no connection.
        Vector2[] pulse = Connected ? [new(24, 50), new(38, 50), new(43, 43), new(48, 58), new(54, 34), new(60, 62), new(64, 50), new(84, 50)] : [new(24, 50), new(84, 50)];
        using (var path = new CanvasPathBuilder(sender))
        using (var soft = new CanvasStrokeStyle { LineJoin = CanvasLineJoin.Round, StartCap = CanvasCapStyle.Round, EndCap = CanvasCapStyle.Round })
        {
            path.BeginFigure(pulse[0]);
            foreach (var point in pulse[1..]) path.AddLine(point);
            path.EndFigure(CanvasFigureLoop.Open);
            using var shape = CanvasGeometry.CreatePath(path);
            drawing.DrawGeometry(shape, light, 2.6f, soft);
        }

        drawing.DrawLine(18, 83, 34, 83, ink, 1.2f);
        drawing.DrawLine(66, 83, 78, 83, ink, 1.2f);
        drawing.FillCircle(88, 83, 2, light);
        drawing.DrawLine(44, 91, 44, 96, ink, 1.1f);
        drawing.DrawLine(66, 91, 66, 96, ink, 1.1f);
        Face(new(10, 96), new(98, 96), new(106, 110), new(2, 110));
        using var keys = new CanvasStrokeStyle { CustomDashStyle = [2.5f, 1.25f] };
        for (var i = 0; i < 3; i++) drawing.DrawLine(13 - i * 2, 100 + i * 3.2f, 95 + i * 2, 100 + i * 3.2f, ink.Fade(0.7), 1.3f, keys);
        drawing.DrawLine(0, 117, 128, 117, Paint.Color("GlowCable"), 0.9f);
    }
}
