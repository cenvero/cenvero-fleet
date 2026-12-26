// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Shapes;
using Windows.Foundation;
using Path = Microsoft.UI.Xaml.Shapes.Path;

namespace Fleet.App.Controls;

/// <summary>
/// Readings as one soft line from side to side, with a shade below it. Where none
/// came in there is a gap, and at the end of a problem's course a dotted line goes on.
/// </summary>
public sealed partial class Trace : Grid
{
    public Trace()
    {
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        IsHitTestVisible = false;
        SizeChanged += (_, _) => Draw();
        ActualThemeChanged += (_, _) => Draw();
    }

    public IReadOnlyList<double?>? Series { get; set { field = value; Draw(); } }
    /// <summary>The name of the line's color in Theme.xaml.</summary>
    public string Ink { get; set { field = value; Draw(); } } = "NeedLine";
    /// <summary>From 0 to 1 whatever the readings are, and nothing after the last one.</summary>
    public bool IsMeter { get; set; }

    private void Draw()
    {
        Children.Clear();
        double width = ActualWidth, height = ActualHeight;
        if (Series is not { Count: > 1 } series || width < 1 || height < 1) return;
        var known = series.OfType<double>().ToList();
        if (known.Count == 0) return;
        // A course tells by its shape: it uses the height that is there, but calm readings stay flat.
        double low = 0, high = 1;
        if (!IsMeter)
        {
            low = Math.Max(0, known.Min() - 0.14);
            high = Math.Max(known.Max() + 0.03, low + 0.4);
        }
        // The highest point stays clear of what stands above.
        var top = IsMeter ? 4 : height * 0.16;
        var step = width / (series.Count - 1);
        Point At(int i, double value) => new(i * step, height - Math.Clamp((value - low) / (high - low), 0.01, 1) * (height - top));

        var color = Paint.Color(Ink, ActualTheme);
        List<Point>? stretch = null;
        var last = default(Point);
        for (var i = 0; i <= series.Count; i++)
        {
            if (i < series.Count && series[i] is { } value) { (stretch ??= []).Add(last = At(i, value)); continue; }
            if (stretch is null) continue;
            Stretch(stretch, color, height);
            stretch = null;
            if (!IsMeter) break;
        }
        if (IsMeter || last.X > width - 2) return;
        Children.Add(new Line { X1 = last.X, Y1 = last.Y, X2 = width, Y2 = last.Y, Stroke = new SolidColorBrush(color), StrokeThickness = 2, StrokeDashArray = [0.1, 3.4], StrokeDashCap = PenLineCap.Round });
    }

    private void Stretch(List<Point> points, Windows.UI.Color color, double height)
    {
        var line = new StringBuilder(FormattableString.Invariant($"M{points[0].X:0.0},{points[0].Y:0.0}"));
        for (var i = 1; i < points.Count; i++)
        {
            Point from = points[i - 1], to = points[i];
            var middle = (from.X + to.X) / 2;
            line.Append(FormattableString.Invariant($" C{middle:0.0},{from.Y:0.0} {middle:0.0},{to.Y:0.0} {to.X:0.0},{to.Y:0.0}"));
        }
        var highest = points.Min(p => p.Y);
        Children.Add(new Path
        {
            Data = Paint.Shape(line + FormattableString.Invariant($" L{points[^1].X:0.0},{height:0.0} L{points[0].X:0.0},{height:0.0} Z")),
            Fill = new LinearGradientBrush
            {
                MappingMode = BrushMappingMode.Absolute, StartPoint = new Point(0, highest), EndPoint = new Point(0, height),
                GradientStops = { new GradientStop { Offset = 0, Color = color.Fade(IsMeter ? 0.28 : 0.34) }, new GradientStop { Offset = 1, Color = color.Fade(0) } },
            },
        });
        Children.Add(new Path { Data = Paint.Shape(line.ToString()), Stroke = new SolidColorBrush(color), StrokeThickness = IsMeter ? 2.2 : 2.6, StrokeLineJoin = PenLineJoin.Round, StrokeStartLineCap = PenLineCap.Round, StrokeEndLineCap = PenLineCap.Round });
    }
}
