// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Media;

namespace Fleet.App.Controls;

/// <summary>How something stands: waiting, going on, done or in trouble. Words next to it say the same.</summary>
public sealed partial class StateSign : Grid
{
    private readonly FontIcon icon = new() { FontSize = 16 };
    private readonly ProgressRing ring = new() { Width = 16, Height = 16, MinWidth = 16, MinHeight = 16, IsActive = false };

    public StateSign()
    {
        (Width, Height, VerticalAlignment) = (20, 20, VerticalAlignment.Center);
        AutomationProperties.SetAccessibilityView(this, Microsoft.UI.Xaml.Automation.Peers.AccessibilityView.Raw);
        Children.Add(icon);
        Children.Add(ring);
        Loaded += (_, _) => State = State;
        ActualThemeChanged += (_, _) => State = State;
    }

    public JobState State
    {
        get;
        set
        {
            field = value;
            ring.IsActive = value == JobState.Running;
            icon.Visibility = value == JobState.Running ? Visibility.Collapsed : Visibility.Visible;
            var (glyph, ink) = value switch
            {
                JobState.Done => ("\uEC61", "Green"),
                JobState.Failed => ("\uEB90", "Red"),
                JobState.Refused => ("\uE946", "Text3"),
                JobState.Approval => ("\uE8D7", "Accent"),
                JobState.Cancelled => ("\uE738", "Text3"),
                _ => ("\uEA3A", "Text3"),
            };
            (icon.Glyph, icon.Foreground) = (glyph, Paint.Brush("Ink" + ink, ActualTheme));
        }
    }
}

/// <summary>A small square with a sign or a number in it, in a soft shade of its color.</summary>
public sealed partial class Badge : Grid
{
    private readonly TextBlock number = new() { FontSize = 17, FontWeight = Microsoft.UI.Text.FontWeights.SemiBold, HorizontalAlignment = HorizontalAlignment.Center, VerticalAlignment = VerticalAlignment.Center };
    private readonly FontIcon icon = new() { FontSize = 20 };

    public Badge()
    {
        (Width, Height, CornerRadius) = (30, 30, new CornerRadius(6));
        AutomationProperties.SetAccessibilityView(this, Microsoft.UI.Xaml.Automation.Peers.AccessibilityView.Raw);
        Loaded += (_, _) => Draw();
        ActualThemeChanged += (_, _) => Draw();
    }

    /// <summary>Red, Green, Accent or Text3.</summary>
    public string Ink { get; set { field = value; Draw(); } } = "Text3";
    public string Glyph { get; set { field = value; Draw(); } } = "";
    public string Text { get; set { field = value; Draw(); } } = "";

    private void Draw()
    {
        var color = Paint.Color("Ink" + Ink, ActualTheme);
        Background = new SolidColorBrush(color.Fade(Paint.HighContrast ? 0 : 0.14));
        (number.Text, number.Foreground) = (Text, new SolidColorBrush(color));
        (icon.Glyph, icon.Foreground) = (Glyph, new SolidColorBrush(color));
        Children.Clear();
        Children.Add(Text.Length > 0 ? number : icon);
    }
}
