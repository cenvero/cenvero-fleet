// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Shapes;
using Windows.Foundation;

namespace Fleet.App.Controls;

/// <summary>
/// Readings as a line with the area below it. It ends where none came in; then
/// a dotted line goes on, or with a limit to where it will be reached.
/// </summary>
public sealed partial class Trace : Grid
{
    public Trace()
    {
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        SizeChanged += (_, _) => Draw();
        ActualThemeChanged += (_, _) => Draw();
    }

    public IReadOnlyList<double?>? Series { get; set { field = value; Draw(); } }
    /// <summary>The name of the line's color in Theme.xaml.</summary>
    public string Ink { get; set { field = value; Draw(); } } = "GlowRed";
    /// <summary>Shows the upper edge and when the line gets there.</summary>
    public bool HasLimit { get; set; }
    /// <summary>From 0 to 1 whatever the readings are, and nothing after the last one.</summary>
    public bool IsMeter { get; set; }

    private void Draw()
    {
        Children.Clear();
        double width = ActualWidth, height = ActualHeight;
        if (Series is not { Count: > 1 } series || width < 1 || height < 1) return;
        var known = series.OfType<double>().ToList();
        if (known.Count == 0) return;
        var low = HasLimit ? Math.Max(0, known.Min() - 0.12) : 0;
        var high = HasLimit || IsMeter ? 1 : Math.Max(0.5, known.Max() * 1.15);
        const double top = 4;
        var step = (HasLimit ? width * 0.86 : width) / (series.Count - 1);
        Point At(int i, double value) => new(i * step, height - (value - low) / (high - low) * (height - top));

        var color = Paint.Color(Ink, ActualTheme);
        var brush = new SolidColorBrush(color);
        if (HasLimit) Children.Add(new Line { X1 = 0, X2 = width, Y1 = top, Y2 = top, Stroke = new SolidColorBrush(color.Fade(0.6)), StrokeThickness = 1, StrokeDashArray = [2, 4] });

        // One line for every stretch without a gap; a problem's course ends at its first gap.
        List<Point>? stretch = null;
        var last = default(Point);
        for (var i = 0; i <= series.Count; i++)
        {
            if (i < series.Count && series[i] is { } value) { (stretch ??= []).Add(last = At(i, value)); continue; }
            if (stretch is null) continue;
            Stretch(stretch, color, brush, height);
            stretch = null;
            if (!IsMeter) break;
        }
        if (IsMeter) return;
        Children.Add(new Line
        {
            X1 = last.X, Y1 = last.Y, X2 = HasLimit ? width * 0.97 : width, Y2 = HasLimit ? top : last.Y,
            Stroke = brush, StrokeThickness = 1.6, StrokeDashArray = [1.2, 2.6], StrokeDashCap = PenLineCap.Round,
        });
        Children.Add(new Ellipse { Width = 8, Height = 8, Fill = brush, HorizontalAlignment = HorizontalAlignment.Left, VerticalAlignment = VerticalAlignment.Top, Margin = new Thickness(last.X - 4, last.Y - 4, -8, -8) });
    }

    private void Stretch(List<Point> points, Windows.UI.Color color, Brush brush, double height)
    {
        var area = new Polygon
        {
            Fill = new LinearGradientBrush
            {
                StartPoint = new Point(0, 0), EndPoint = new Point(0, 1),
                GradientStops = { new GradientStop { Offset = 0, Color = color.Fade(IsMeter ? 0.28 : 0.4) }, new GradientStop { Offset = 1, Color = color.Fade(0.02) } },
            },
        };
        var line = new Polyline { Stroke = brush, StrokeThickness = 1.8, StrokeLineJoin = PenLineJoin.Round, StrokeStartLineCap = PenLineCap.Round, StrokeEndLineCap = PenLineCap.Round };
        foreach (var point in points) { area.Points.Add(point); line.Points.Add(point); }
        area.Points.Add(new Point(points[^1].X, height));
        area.Points.Add(new Point(points[0].X, height));
        Children.Add(area);
        Children.Add(line);
    }
}
