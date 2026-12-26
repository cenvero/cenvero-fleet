// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Media;

namespace Fleet.App.Controls;

/// <summary>A small square with a sign or a number in it, in a soft shade of its color.</summary>
public sealed partial class Badge : Grid, IDrawn
{
    private readonly TextBlock number = new() { FontSize = 17, FontWeight = Microsoft.UI.Text.FontWeights.SemiBold, HorizontalAlignment = HorizontalAlignment.Center, VerticalAlignment = VerticalAlignment.Center };
    private readonly FontIcon icon = new() { FontSize = 20 };

    public Badge()
    {
        (Width, Height, CornerRadius) = (30, 30, new CornerRadius(6));
        AutomationProperties.SetAccessibilityView(this, Microsoft.UI.Xaml.Automation.Peers.AccessibilityView.Raw);
        Loaded += (_, _) => Draw();
    }

    public void Redraw() => Draw();

    /// <summary>Red, Green, Accent or Text3.</summary>
    public string Ink { get; set { field = value; Draw(); } } = "Text3";
    public string Glyph { get; set { field = value; Draw(); } } = "";
    public string Text { get; set { field = value; Draw(); } } = "";

    private void Draw()
    {
        var color = Paint.Color("Ink" + Ink);
        Background = new SolidColorBrush(color.Fade(Paint.HighContrast ? 0 : 0.08));
        (number.Text, number.Foreground) = (Text, new SolidColorBrush(color));
        (icon.Glyph, icon.Foreground) = (Glyph, new SolidColorBrush(color));
        Children.Clear();
        Children.Add(Text.Length > 0 ? number : icon);
    }
}
