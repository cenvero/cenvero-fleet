// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Shapes;
using Windows.Foundation;

namespace Fleet.App.Controls;

/// <summary>
/// The content of a page: below each other, at most as wide as one can read
/// comfortably, and from the left edge like everything else.
/// </summary>
public sealed partial class OpenPage : Panel
{
    public const double Widest = 1200;
    private const double Top = 16, End = 28;

    /// <summary>Left and right of the content.</summary>
    public static double Side(double width) => 20;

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
    private readonly TextBlock title = new() { Style = Paint.Style("Section"), VerticalAlignment = VerticalAlignment.Center }, more = new() { Style = Paint.Style("Quiet"), FontSize = 14, VerticalAlignment = VerticalAlignment.Center };
    private readonly HyperlinkButton link = new() { Style = Paint.Style("LinkButton"), VerticalAlignment = VerticalAlignment.Center, Visibility = Visibility.Collapsed };
    private readonly Thickness space;

    public SectionTitle()
    {
        ColumnSpacing = 7;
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
    public double Size { get; set { field = value; (Width, Height, CornerRadius, icon.FontSize) = (value, value, new CornerRadius(7), Math.Min(18, value * 0.42)); } }
    public string Kind { get; set { field = value; icon.Glyph = Glyph(value); } } = "";

    public static string Glyph(string kind) => kind switch
    {
        "package" => "\uE7B8", "service" => "\uE713", "file" => "\uE8A5", "updates" => "\uE896", "restart" => "\uE72C", "wait" => "\uE823", "ask" => "\uE8BD", "command" => "\uE756", _ => "\uE945",
    };

    private void Draw() => (Background, BorderBrush, icon.Foreground) = (Paint.Brush("SignFill"), Paint.Brush("TileEdge"), Paint.Brush("InkSign"));
}

/// <summary>Dialogs have the buttons of the rest of the app. Windows gives them a style of its own that cannot be replaced.</summary>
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
        if (item is Button { Name: "PrimaryButton" or "SecondaryButton" or "CloseButton" } button) (button.MinHeight, button.CornerRadius, button.FontWeight, button.FontSize) = (32, new CornerRadius(6), Microsoft.UI.Text.FontWeights.Medium, 14);
        else for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) Round(VisualTreeHelper.GetChild(item, i));
    }
}
