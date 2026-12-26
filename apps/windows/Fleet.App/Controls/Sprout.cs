// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Numerics;
using Microsoft.UI.Composition;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Hosting;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Shapes;
using Path = Microsoft.UI.Xaml.Shapes.Path;

namespace Fleet.App.Controls;

/// <summary>What the tree of the fleet and the small one before it have in common.</summary>
internal static class TreeParts
{
    private const int Steps = 28;
    /// <summary>One run of a signal in seconds; the pace of each line is a part of it.</summary>
    public const double Run = 3.4;

    /// <summary>This computer, with a small screen on which its pulse is seen.</summary>
    public static Button Here()
    {
        const double wide = 116, high = 38;
        var ink = Paint.Brush("OnAccent");
        static Path Part(string way, Brush brush, double thick) => new() { Data = Paint.Shape(way), Stroke = brush, StrokeThickness = thick, StrokeStartLineCap = PenLineCap.Round, StrokeEndLineCap = PenLineCap.Round, StrokeLineJoin = PenLineJoin.Round };
        var screen = new Grid { Width = 23, Height = 15, Children = { Part("M3.5,1 H19.5 V11 H3.5 Z M0.8,14 H22.2", ink, 1.5), Part("M6,6 H8.5 L10,3 L12,9 L13.500,6 H17", Paint.Brush("Signal"), 1.3) } };
        var button = new Button
        {
            Style = Paint.Style("AccentButton"), Width = wide, Height = high, CornerRadius = new CornerRadius(high / 2), Padding = new Thickness(0, 0, 0, 1),
            HorizontalContentAlignment = HorizontalAlignment.Center,
            Content = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 9, Children = { screen, new TextBlock { Text = "This PC", Style = Paint.Style("RowName"), Foreground = ink, FontWeight = Microsoft.UI.Text.FontWeights.SemiBold, VerticalAlignment = VerticalAlignment.Center } } },
        };
        return button;
    }

    /// <summary>A small light that runs along a line again and again, faster or slower.</summary>
    public static SpriteVisual? Signal(ContainerVisual? running, Curve curve, double phase, double pace)
    {
        if (running is null || !Paint.Moves) return null;
        var compositor = running.Compositor;
        var color = Paint.Color("Signal");
        var glow = compositor.CreateRadialGradientBrush();
        glow.ColorStops.Add(compositor.CreateColorGradientStop(0, color));
        glow.ColorStops.Add(compositor.CreateColorGradientStop(0.34f, color));
        glow.ColorStops.Add(compositor.CreateColorGradientStop(0.46f, color.Fade(0.35)));
        glow.ColorStops.Add(compositor.CreateColorGradientStop(1, color.Fade(0)));
        var signal = compositor.CreateSpriteVisual();
        (signal.Size, signal.AnchorPoint, signal.Brush) = (new Vector2(11, 11), new Vector2(0.5f, 0.5f), glow);
        // The same way for all of them, each begins somewhere else on it.
        var (points, _) = curve.Even(Steps + 1);
        Vector3 At(double way)
        {
            var place = way * Steps;
            var i = Math.Min((int)place, Steps - 1);
            var part = (float)(place - i);
            return Vector3.Lerp(new((float)points[i].X, (float)points[i].Y, 0), new((float)points[i + 1].X, (float)points[i + 1].Y, 0), part);
        }
        phase -= Math.Floor(phase);
        var path = compositor.CreateVector3KeyFrameAnimation();
        var even = compositor.CreateLinearEasingFunction();
        for (var i = 0; i <= Steps; i++)
        {
            var time = (double)i / Steps;
            var over = phase + time;
            // At the end of the line it is at the beginning again, at once.
            var turn = 1 - phase;
            if (phase > 0 && i > 0 && turn > (double)(i - 1) / Steps && turn <= time)
            {
                path.InsertKeyFrame((float)Math.Max(0.0001, turn - 0.0002), At(1), even);
                path.InsertKeyFrame((float)Math.Min(0.9999, turn), At(0), even);
                if (time - turn < 0.0005) continue;
            }
            path.InsertKeyFrame((float)time, At(over > 1 ? over - 1 : over), even);
        }
        path.Duration = TimeSpan.FromSeconds(Run);
        path.IterationBehavior = AnimationIterationBehavior.Forever;
        running.Children.InsertAtTop(signal);
        signal.StartAnimation("Offset", path);
        if (signal.TryGetAnimationController("Offset") is { } controller) controller.PlaybackRate = (float)pace;
        return signal;
    }
}

/// <summary>
/// The tree before there is one: this PC and places for the first servers. Its lines grow while
/// Fleet is installed, and once it is there the first signals run down.
/// </summary>
public sealed partial class Sprout : UserControl, IDrawn
{
    private const double Width_ = 330, Low = 138;
    private readonly Canvas stage = new() { Width = Width_, Height = 160 }, signals = new() { IsHitTestVisible = false };
    private readonly List<(Path Line, double Length)> lines = [];
    private readonly Glide glide;
    private ContainerVisual? running;

    public Sprout()
    {
        glide = new(Grow, 600);
        IsTabStop = false;
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        Content = stage;
        (HorizontalAlignment, IsHitTestVisible) = (HorizontalAlignment.Center, false);
        Redraw();
    }

    /// <summary>From 0, nothing yet, to 1, all is there.</summary>
    public double Grown { get; set { if (field == value) return; field = value; glide.To(value, atOnce: !IsLoaded); Light(); } }

    private static IEnumerable<(double X, Curve Line)> Ways() => new[] { 29.0, 165, 301 }.Select(x => (x, new Curve(Width_ / 2, 38, Width_ / 2, 88, x, 72, x, Low - TreeShape.Radius)));

    public void Redraw()
    {
        stage.Children.Clear();
        lines.Clear();
        foreach (var (x, way) in Ways())
        {
            stage.Children.Add(new Path { Data = Paint.Shape(way.Shape), Stroke = Paint.Brush("Line2"), StrokeThickness = 1.3, StrokeDashArray = [2, 3] });
            var line = new Path { Data = Paint.Shape(way.Shape), Stroke = Paint.Brush("InkText3"), StrokeThickness = 1.3 };
            stage.Children.Add(line);
            lines.Add((line, way.Even(2).Length));
            var place = new Ellipse { Width = 2 * TreeShape.Radius, Height = 2 * TreeShape.Radius, Stroke = Paint.Brush("InkText3"), StrokeThickness = 1.2, StrokeDashArray = [2, 2.6], Opacity = 0.8 };
            Canvas.SetLeft(place, x - TreeShape.Radius);
            Canvas.SetTop(place, Low - TreeShape.Radius);
            stage.Children.Add(place);
        }
        stage.Children.Add(signals);
        var here = TreeParts.Here();
        here.IsTabStop = false;
        Canvas.SetLeft(here, (Width_ - here.Width) / 2);
        stage.Children.Add(here);
        Grow(glide.Now);
        Light();
    }

    private void Grow(double share)
    {
        foreach (var (line, length) in lines)
        {
            var all = length / line.StrokeThickness;
            line.Visibility = share <= 0 ? Visibility.Collapsed : Visibility.Visible;
            line.StrokeDashArray = share >= 1 ? null : [all * share, all * 2];
        }
    }

    private void Light()
    {
        ElementCompositionPreview.SetElementChildVisual(signals, running = null);
        if (Grown < 1) return;
        running = ElementCompositionPreview.GetElementVisual(signals).Compositor.CreateContainerVisual();
        ElementCompositionPreview.SetElementChildVisual(signals, running);
        foreach (var (i, (_, way)) in Ways().Index()) TreeParts.Signal(running, way, i * 0.31, 1);
    }
}
