// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Shapes;
using Windows.Foundation;

namespace Fleet.App.Controls;

/// <summary>The window's ground: a wide warm glow at the top right and a faint cool one at the bottom left.</summary>
public sealed partial class Backdrop : Grid, IDrawn
{
    private readonly Rectangle warm = new(), cool = new();

    public Backdrop()
    {
        IsHitTestVisible = false;
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        Children.Add(warm);
        Children.Add(cool);
        SizeChanged += (_, _) => Draw();
    }

    public void Redraw() => Draw();

    private void Draw()
    {
        if (ActualWidth < 1 || Paint.HighContrast) { warm.Fill = cool.Fill = null; return; }
        var light = Paint.Theme == ElementTheme.Light;
        warm.Fill = Glow(new Point(ActualWidth * 0.86, -ActualHeight * 0.08), 1100, 620, Paint.Rgb(0xFF8B48).Fade(light ? 0.2 : 0.13), 0.62);
        cool.Fill = light ? null : Glow(new Point(ActualWidth * 0.12, ActualHeight * 1.1), 900, 700, Paint.Rgb(0x78826E).Fade(0.07), 0.6);
    }

    private static RadialGradientBrush Glow(Point center, double x, double y, Windows.UI.Color color, double reach) => new()
    {
        MappingMode = BrushMappingMode.Absolute, Center = center, GradientOrigin = center, RadiusX = x, RadiusY = y,
        // Three steps instead of two: a straight course would show where it ends.
        GradientStops = { new GradientStop { Offset = 0, Color = color }, new GradientStop { Offset = reach * 0.5, Color = color.Fade(0.42) }, new GradientStop { Offset = reach, Color = color.Fade(0) } },
    };
}

/// <summary>
/// The content of a page: below each other, at most as wide as one can read
/// comfortably, with wide margins that get smaller in a small window.
/// </summary>
public sealed partial class OpenPage : Panel
{
    public const double Widest = 1240;
    private const double Top = 38, End = 72;

    /// <summary>Left and right of the content.</summary>
    public static double Side(double width) => width < 860 ? 40 : 72;

    protected override Size MeasureOverride(Size available)
    {
        var width = Room(available.Width);
        var height = Top + End;
        foreach (var child in Children)
        {
            child.Measure(new Size(width, double.PositiveInfinity));
            height += child.DesiredSize.Height;
        }
        return new Size(double.IsInfinity(available.Width) ? width + 2 * Side(width) : available.Width, height);
    }

    protected override Size ArrangeOverride(Size size)
    {
        double width = Room(size.Width), y = Top;
        foreach (var child in Children)
        {
            child.Arrange(new Rect(Side(size.Width), y, width, child.DesiredSize.Height));
            y += child.DesiredSize.Height;
        }
        return size;
    }

    private static double Room(double all) => double.IsInfinity(all) ? Widest : Math.Max(0, Math.Min(Widest, all - 2 * Side(all)));
}

/// <summary>
/// The name of a section, a few quiet words beside it, and a way to more at the end.
/// </summary>
public sealed partial class SectionTitle : Grid
{
    private readonly TextBlock title = new() { Style = Paint.Style("Section") }, more = new() { Style = Paint.Style("Quiet"), FontSize = 16, VerticalAlignment = VerticalAlignment.Bottom, Margin = new Thickness(0, 0, 0, 3) };
    private readonly HyperlinkButton link = new() { Style = Paint.Style("LinkButton"), VerticalAlignment = VerticalAlignment.Bottom, Visibility = Visibility.Collapsed };
    private readonly Thickness space;

    public SectionTitle()
    {
        ColumnSpacing = 14;
        space = link.Margin;
        foreach (var width in new[] { GridLength.Auto, new GridLength(1, GridUnitType.Star), GridLength.Auto }) ColumnDefinitions.Add(new ColumnDefinition { Width = width });
        SetColumn(more, 1);
        SetColumn(link, 2);
        Children.Add(title);
        Children.Add(more);
        Children.Add(link);
        link.Click += (_, _) => Followed?.Invoke();
    }

    public event Action? Followed;
    public string Title { get => title.Text; set => title.Text = value; }
    public string More { get => more.Text; set => more.Text = value; }
    /// <summary>Keeps the link clear of a cable that comes down beside it.</summary>
    public double Aside { set => link.Margin = new Thickness(space.Left, space.Top, space.Right + value, space.Bottom); }
    public string Link { get => link.Content as string ?? ""; set { link.Content = value; link.Visibility = value.Length > 0 ? Visibility.Visible : Visibility.Collapsed; } }
}

/// <summary>What kind of step something is, as a sign on a soft ground.</summary>
public sealed partial class KindSign : Grid, IDrawn
{
    private readonly FontIcon icon = new();

    public KindSign()
    {
        AutomationProperties.SetAccessibilityView(this, AccessibilityView.Raw);
        VerticalAlignment = VerticalAlignment.Center;
        BorderThickness = new Thickness(1);
        Children.Add(icon);
        Size = 40;
        Loaded += (_, _) => Draw();
    }

    public void Redraw() => Draw();

    /// <summary>40 on a card, 56 on the path of a playbook.</summary>
    public double Size { get; set { field = value; (Width, Height, CornerRadius, icon.FontSize) = (value, value, new CornerRadius(Math.Round(value / 3)), value * 0.4); } }
    public string Kind { get; set { field = value; icon.Glyph = Glyph(value); } } = "";

    public static string Glyph(string kind) => kind switch
    {
        "package" => "\uE7B8", "service" => "\uE713", "file" => "\uE8A5", "updates" => "\uE896", "restart" => "\uE72C", "wait" => "\uE823", "ask" => "\uE8BD", "command" => "\uE756", _ => "\uE945",
    };

    private void Draw() => (Background, BorderBrush, icon.Foreground) = (Paint.Brush("SignFill"), Paint.Brush("TileEdge"), Paint.Brush("InkSign"));
}

/// <summary>What code adds to tiles: they lift a little under the pointer, and on a light ground they cast a soft shadow.</summary>
public static class Tiles
{
    public static void Settle(UIElement tile)
    {
        if (Paint.Moves) tile.TranslationTransition ??= new Vector3Transition { Duration = TimeSpan.FromMilliseconds(180) };
        var light = Paint.Theme == ElementTheme.Light && !Paint.HighContrast;
        tile.Shadow = light ? (ThemeShadow)Application.Current.Resources["SoftShadow"] : null;
        tile.Translation = new System.Numerics.Vector3(0, 0, light ? 14 : 0);
    }

    public static void Lift(UIElement tile, bool up) => tile.Translation = tile.Translation with { Y = up && Paint.Moves ? -2 : 0 };
}

/// <summary>Dialogs have round buttons that are as large as elsewhere. Windows gives them a style of its own that cannot be replaced.</summary>
public static class Dialogs
{
    public static async Task<ContentDialogResult> Show(ContentDialog dialog)
    {
        dialog.Opened += (_, _) =>
        {
            foreach (var popup in VisualTreeHelper.GetOpenPopupsForXamlRoot(dialog.XamlRoot)) if (popup.Child is { } child) Round(child);
            Round(dialog);
        };
        return await dialog.ShowAsync();
    }

    private static void Round(DependencyObject item)
    {
        if (item is Button { Name: "PrimaryButton" or "SecondaryButton" or "CloseButton" } button) (button.MinHeight, button.CornerRadius, button.FontWeight, button.FontSize) = (44, new CornerRadius(22), Microsoft.UI.Text.FontWeights.SemiBold, 15);
        else for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) Round(VisualTreeHelper.GetChild(item, i));
    }
}
