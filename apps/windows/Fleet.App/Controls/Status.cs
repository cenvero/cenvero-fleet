// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Shapes;
using Path = Microsoft.UI.Xaml.Shapes.Path;

namespace Fleet.App.Controls;

/// <summary>
/// How something stands: a red square with a cross is lost or failed, an amber triangle needs a
/// look soon, a grey dot is fine. The shape says it without the color, and words beside it do, too.
/// </summary>
public sealed partial class StatusSign : Grid, IDrawn
{
    private enum Kind { Fine, Warning, Bad, Waiting, Running, Done }
    private Kind kind = Kind.Waiting;

    public StatusSign()
    {
        (Width, Height, VerticalAlignment, HorizontalAlignment) = (12, 12, VerticalAlignment.Center, HorizontalAlignment.Left);
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        IsHitTestVisible = false;
        Draw();
        // In a list that opens and closes the lines are used again.
        Loaded += (_, _) => { if (turn != Paint.Turn) Draw(); };
    }

    private int turn;
    public void Redraw() => Draw();

    public Health Health
    {
        get;
        set
        {
            field = value;
            Become(value switch { Health.Ok => Kind.Fine, Health.Attention => Kind.Warning, Health.Offline => Kind.Bad, _ => Kind.Waiting });
        }
    } = Health.Pending;

    public JobState State
    {
        get;
        set
        {
            field = value;
            Become(value switch { JobState.Done => Kind.Done, JobState.Failed => Kind.Bad, JobState.Running => Kind.Running, JobState.Approval => Kind.Warning, JobState.Refused or JobState.Cancelled => Kind.Fine, _ => Kind.Waiting });
        }
    }

    private void Become(Kind now)
    {
        if (now == kind && turn == Paint.Turn) return;
        kind = now;
        Draw();
    }

    private void Draw()
    {
        turn = Paint.Turn;
        Children.Clear();
        var quiet = Paint.Brush("InkText3");
        switch (kind)
        {
            case Kind.Fine:
                Children.Add(new Ellipse { Width = 6, Height = 6, Fill = quiet, Opacity = 0.75 });
                break;
            case Kind.Warning:
                Children.Add(new Path { Data = Paint.Shape("M6,1.3 L11.3,10.7 H0.7 Z"), Fill = Paint.Brush("InkAmber") });
                break;
            case Kind.Bad:
                Children.Add(new Rectangle { Width = 9, Height = 9, RadiusX = 1.2, RadiusY = 1.2, Fill = Paint.Brush("InkRed") });
                Children.Add(new Path { Data = Paint.Shape("M4,4 L8,8 M8,4 L4,8"), Stroke = Paint.Brush("Canvas"), StrokeThickness = 1.4 });
                break;
            case Kind.Waiting:
                Children.Add(new Ellipse { Width = 8.5, Height = 8.5, Stroke = quiet, StrokeThickness = 1.2, StrokeDashArray = [1.6, 1.6] });
                break;
            case Kind.Running:
                Children.Add(new Ellipse { Width = 9.8, Height = 9.8, Stroke = Paint.Brush("Track"), StrokeThickness = 1.8 });
                var arc = new Path { Data = Paint.Shape("M6,2 A4,4 0 0 1 10,6"), Stroke = Paint.Brush("InkText"), StrokeThickness = 1.8, StrokeStartLineCap = PenLineCap.Round, StrokeEndLineCap = PenLineCap.Round };
                var turning = new Grid { Width = 12, Height = 12, Children = { arc } };
                Children.Add(turning);
                Motion.Spin(turning, 6);
                break;
            default:
                Children.Add(new Path { Data = Paint.Shape("M2.5,6.3 L4.9,8.7 L9.7,3.5"), Stroke = Paint.Brush("InkText2"), StrokeThickness = 1.6, StrokeStartLineCap = PenLineCap.Round, StrokeEndLineCap = PenLineCap.Round, StrokeLineJoin = PenLineJoin.Round });
                break;
        }
    }
}

/// <summary>
/// A reading as a small bar with its usual range as a pale band and a mark at the limit, and as
/// a number. Below each other they can be compared at a glance.
/// </summary>
public sealed partial class Gauge : Grid, IDrawn
{
    private const double Long = 52, High = 8;
    private readonly Canvas bar = new() { Width = Long, Height = High, VerticalAlignment = VerticalAlignment.Center };
    private readonly Rectangle track = new() { Width = Long, Height = 4, RadiusX = 2, RadiusY = 2 }, usual = new() { Height = High, RadiusX = 1, RadiusY = 1 }, value = new() { Height = 4, RadiusX = 2, RadiusY = 2 }, limit = new() { Width = 1, Height = High };
    private readonly TextBlock number = new() { Style = Paint.Style("Plain"), HorizontalTextAlignment = TextAlignment.Right, VerticalAlignment = VerticalAlignment.Center };

    private readonly Glide glide;
    private long since;

    public Gauge()
    {
        glide = new(Roll);
        (ColumnSpacing, HorizontalAlignment) = (6, HorizontalAlignment.Right);
        ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(39) });
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        Microsoft.UI.Xaml.Documents.Typography.SetNumeralAlignment(number, FontNumeralAlignment.Tabular);
        bar.Margin = new Thickness(0, 2, 0, 0);
        Canvas.SetTop(track, 2);
        Canvas.SetTop(value, 2);
        foreach (var part in new[] { track, usual, value, limit }) bar.Children.Add(part);
        SetColumn(number, 1);
        Children.Add(bar);
        Children.Add(number);
        Draw();
    }

    /// <summary>Whose reading it is. Rows are used again for others: then nothing glides, it is another value and not a new one.</summary>
    public string Of { get; set { if (field == value) return; field = value; since = Environment.TickCount64; } } = "";
    public Reading Reading { get; set { if (field == value) return; field = value; Draw(); } }
    /// <summary>Only the number: quiet while it is fine, so that its color says that it is not.</summary>
    public bool IsFigure { get; set { if (field == value) return; field = value; Draw(); } }
    public void Redraw() => Draw();

    private void Draw()
    {
        var now = Reading;
        bar.Visibility = IsFigure || now.Value is null ? Visibility.Collapsed : Visibility.Visible;
        var ink = Paint.Brush(now.Ink(IsFigure || now.Value is null ? "InkText3" : "InkText"));
        number.FontWeight = IsFigure && now.IsHigh ? Microsoft.UI.Text.FontWeights.SemiBold : Microsoft.UI.Text.FontWeights.Normal;
        number.Foreground = ink;
        glide.To(now.Value ?? 0, atOnce: !IsLoaded || now.Value is null || Environment.TickCount64 - since < 100);
        if (now.Value is null) return;
        (track.Fill, usual.Fill, limit.Fill) = (Paint.Brush("Track"), Paint.Brush("Track"), Paint.Brush("InkText3"));
        value.Fill = now.IsHigh ? ink : Paint.Brush("InkText2");
        Canvas.SetLeft(limit, Math.Round(Math.Clamp(now.Limit.Mark, 0, 1) * Long));
        usual.Visibility = now.Usual is null ? Visibility.Collapsed : Visibility.Visible;
        if (now.Usual is not { } range) return;
        Canvas.SetLeft(usual, range.Low * Long);
        usual.Width = Math.Max(2, (range.High - range.Low) * Long);
    }

    private void Roll(double share)
    {
        number.Text = Reading.Value is null ? Reading.Value.Percent() : ((double?)share).Percent();
        value.Width = Math.Max(2, Math.Clamp(share, 0, 1) * Long);
    }
}

/// <summary>A day of a reading as a fine line, always on the scale from 0 to 100%. Where nothing came in any more it ends with a dot.</summary>
public sealed partial class FineLine : Grid, IDrawn
{
    private readonly Path line = new() { StrokeThickness = 1.2, StrokeLineJoin = PenLineJoin.Round }, area = new() { Opacity = 0.09 };
    private readonly Ellipse end = new() { Width = 3.4, Height = 3.4, HorizontalAlignment = HorizontalAlignment.Left, VerticalAlignment = VerticalAlignment.Top };

    public FineLine()
    {
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        IsHitTestVisible = false;
        Children.Add(area);
        Children.Add(line);
        Children.Add(end);
        SizeChanged += (_, _) => Draw();
    }

    public IReadOnlyList<double?>? Series { get; set { if (ReferenceEquals(field, value)) return; field = value; Draw(); } }
    public string Ink { get; set { if (field == value) return; field = value; Draw(); } } = "InkText2";
    public bool Filled { get; set; }
    public double Thickness { set => line.StrokeThickness = value; }

    public void Redraw() => Draw();

    private void Draw()
    {
        double width = ActualWidth, height = ActualHeight;
        (line.Data, area.Data, end.Visibility) = (null, null, Visibility.Collapsed);
        // Also when there is no room for it now.
        var brush = Paint.Brush(Ink);
        (line.Stroke, area.Fill, end.Fill) = (brush, brush, brush);
        if (Series is not { Count: > 1 } series || width < 2 || height < 4) return;
        var (shape, last) = Course(series, width, height, 1);
        if (shape.Length == 0) return;
        line.Data = Paint.Shape(shape);
        if (Filled) area.Data = Paint.Shape(Under(series, width, height, 1));
        if (last.X > width - 1.5) return;
        (end.Visibility, end.Margin) = (Visibility.Visible, new Thickness(last.X - 1.7, last.Y - 1.7, 0, 0));
    }

    /// <summary>The line in the path language, with a gap where a reading is missing, and where it ends.</summary>
    internal static (string Shape, (double X, double Y) Last) Course(IReadOnlyList<double?> series, double width, double height, double edge)
    {
        var text = new System.Text.StringBuilder();
        var step = width / (series.Count - 1);
        var (drawing, last) = (false, (0.0, 0.0));
        for (var i = 0; i < series.Count; i++)
        {
            if (series[i] is not { } value) { drawing = false; continue; }
            last = (i * step, height - edge - Math.Clamp(value, 0, 1) * (height - 2 * edge));
            text.Append(FormattableString.Invariant($"{(drawing ? 'L' : 'M')}{last.Item1:0.#},{last.Item2:0.#} "));
            drawing = true;
        }
        return (text.ToString(), last);
    }

    /// <summary>What lies below the line, each stretch for itself.</summary>
    internal static string Under(IReadOnlyList<double?> series, double width, double height, double edge)
    {
        var text = new System.Text.StringBuilder();
        var step = width / (series.Count - 1);
        for (var i = 0; i < series.Count; i++)
        {
            if (series[i] is null) continue;
            var from = i;
            text.Append(FormattableString.Invariant($"M{i * step:0.#},{height:0.#} "));
            for (; i < series.Count && series[i] is { } value; i++) text.Append(FormattableString.Invariant($"L{i * step:0.#},{height - edge - Math.Clamp(value, 0, 1) * (height - 2 * edge):0.#} "));
            text.Append(FormattableString.Invariant($"L{(i - 1) * step:0.#},{height:0.#} Z "));
        }
        return text.ToString();
    }
}

/// <summary>
/// The course of a reading over a time, with its value, a grid at every quarter, the limit and
/// the hours. Under the pointer it says what it was then.
/// </summary>
public sealed partial class Chart : Grid, IDrawn
{
    private const double High = 92;
    private readonly TextBlock name = new() { Style = Paint.Style("RowName") }, value = new() { Style = Paint.Style("Figure") }, more = new() { Style = Paint.Style("Quiet"), VerticalAlignment = VerticalAlignment.Center };
    private readonly Canvas plot = new() { Height = High, Background = new SolidColorBrush(Microsoft.UI.Colors.Transparent) };
    private readonly Grid hours = new();
    private readonly Line spot = new() { Y2 = High, StrokeThickness = 1, Visibility = Visibility.Collapsed };
    private string about = "";

    public Chart()
    {
        Padding = new Thickness(24, 13, 24, 10);
        foreach (var _ in new int[3]) RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        var head = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 9, Height = 24, Children = { name, value, more } };
        (name.VerticalAlignment, value.VerticalAlignment) = (VerticalAlignment.Center, VerticalAlignment.Center);
        plot.Margin = new Thickness(0, 8, 0, 7);
        SetRow(plot, 1);
        SetRow(hours, 2);
        for (var i = 0; i < 5; i++)
        {
            hours.ColumnDefinitions.Add(new ColumnDefinition { Width = i == 4 ? GridLength.Auto : new GridLength(1, GridUnitType.Star) });
            var hour = new TextBlock { Style = Paint.Style("Quiet"), FontSize = 11 };
            SetColumn(hour, i);
            hours.Children.Add(hour);
        }
        Children.Add(head);
        Children.Add(plot);
        Children.Add(hours);
        plot.SizeChanged += (_, _) => Draw();
        plot.PointerMoved += (_, args) => Point(args.GetCurrentPoint(plot).Position.X);
        roll = new(share => value.Text = Reading.Value is null ? Reading.Value.Percent() : ((double?)share).Percent());
        plot.PointerExited += (_, _) => { spot.Visibility = Visibility.Collapsed; Head(); };
    }

    public string Title { get; set { field = value; name.Text = value; } } = "";
    public Reading Reading { get; private set; }
    public IReadOnlyList<double?> Series { get; private set; } = [];
    private readonly Glide roll;
    private DateTimeOffset from, to;

    public void Show(Reading reading, IReadOnlyList<double?>? series, DateTimeOffset begin, DateTimeOffset end, string words)
    {
        (Reading, Series, from, to, about) = (reading, series ?? [], begin, end, words);
        for (var i = 0; i < 5; i++) ((TextBlock)hours.Children[i]).Text = Wording.Clock(from + (to - from) * (i / 4.0));
        Head();
        Draw();
        AutomationProperties.SetName(this, $"{Title}: {reading.Words}. {words}");
        ToolTipService.SetToolTip(name, Glossary.Explain(Title));
        ToolTipService.SetToolTip(value, reading.Usual is { } usual ? $"Usually {usual.Low.Percent()} to {usual.High.Percent()}" : null);
    }

    public void Redraw() { Head(); Draw(); }

    private void Head()
    {
        roll.To(Reading.Value ?? 0, atOnce: !IsLoaded || Reading.Value is null);
        value.Foreground = Paint.Brush(Reading.Ink(Reading.Value is null ? "InkText3" : "InkText"));
        more.Text = about;
    }

    private void Draw()
    {
        plot.Children.Clear();
        var width = plot.ActualWidth;
        if (width < 2) return;
        for (var i = 0; i <= 4; i++)
        {
            var y = Math.Min(High - 0.5, Math.Round(High * i / 4) + 0.5);
            plot.Children.Add(new Line { X2 = width, Y1 = y, Y2 = y, Stroke = Paint.Brush("Line"), StrokeThickness = 1 });
        }
        var ink = Paint.Brush(Reading.Ink("InkText2"));
        if (Reading.IsHigh)
        {
            var y = Math.Round(High * (1 - Reading.Limit.Mark)) + 0.5;
            plot.Children.Add(new Line { X2 = width, Y1 = y, Y2 = y, Stroke = ink, StrokeThickness = 1, StrokeDashArray = [3, 3], Opacity = 0.7 });
        }
        if (Series.Count > 1 && Series.Any(v => v is not null))
        {
            var (line, last) = FineLine.Course(Series, width, High, 0);
            plot.Children.Add(new Path { Data = Paint.Shape(FineLine.Under(Series, width, High, 0)), Fill = ink, Opacity = 0.07 });
            plot.Children.Add(new Path { Data = Paint.Shape(line), Stroke = ink, StrokeThickness = 1.3, StrokeLineJoin = PenLineJoin.Round });
            if (last.X < width - 1.5)
            {
                var end = new Ellipse { Width = 5, Height = 5, Fill = ink };
                Canvas.SetLeft(end, last.X - 2.5);
                Canvas.SetTop(end, last.Y - 2.5);
                plot.Children.Add(end);
            }
        }
        else
        {
            var none = new TextBlock { Text = "No readings from this time", Style = Paint.Style("Quiet") };
            Canvas.SetTop(none, 36);
            plot.Children.Add(none);
        }
        spot.Stroke = Paint.Brush("InkText3");
        plot.Children.Add(spot);
    }

    private void Point(double x)
    {
        if (Series.Count < 2 || plot.ActualWidth < 2) return;
        var at = Math.Clamp((int)Math.Round(x / plot.ActualWidth * (Series.Count - 1)), 0, Series.Count - 1);
        spot.X1 = spot.X2 = Math.Round(at * plot.ActualWidth / (Series.Count - 1)) + 0.5;
        spot.Visibility = Visibility.Visible;
        more.Text = $"{Wording.Clock(from + (to - from) * ((double)at / (Series.Count - 1)))}  {(Series[at] is { } then ? then.Percent() : "no reading")}";
    }
}
