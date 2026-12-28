// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI;
using Microsoft.UI.Xaml.Markup;
using Microsoft.UI.Xaml.Media;
using Windows.UI;
using Windows.UI.ViewManagement;

namespace Fleet.App.Controls;

/// <summary>Something with colors that were chosen in code, and have to be chosen again when the window turns light or dark.</summary>
public interface IDrawn
{
    void Redraw();
}

/// <summary>The colors of Theme.xaml for what is drawn in code.</summary>
public static class Paint
{
    private static readonly AccessibilitySettings Accessibility = new();
    private static readonly UISettings Preferences = new();

    /// <summary>Whether the user wants things to move.</summary>
    public static bool Moves => Preferences.AnimationsEnabled || Script.Active;
    /// <summary>The color of a reading: only one that is worth a warning has a color of its own.</summary>
    public static string Ink(this Reading reading, string calm) => reading.IsUrgent ? "InkRed" : reading.IsHigh ? "InkAmber" : calm;
    public static bool HighContrast => Accessibility.HighContrast;

    /// <summary>Has everything below an element choose its colors again, without some parts of it.</summary>
    public static void Redraw(DependencyObject item, params ReadOnlySpan<DependencyObject> without)
    {
        foreach (var part in without) if (ReferenceEquals(item, part)) return;
        if (item is IDrawn drawn) drawn.Redraw();
        for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) Redraw(VisualTreeHelper.GetChild(item, i), without);
    }

    /// <summary>What the window shows now. What is not in it yet cannot know, and what is in it learns it late.</summary>
    public static ElementTheme Theme { get; set; } = ElementTheme.Dark;

    public static Brush Find(string name, ElementTheme theme = ElementTheme.Default)
    {
        if (theme == ElementTheme.Default) theme = Theme;
        var all = Application.Current.Resources.MergedDictionaries[1].ThemeDictionaries;
        var brushes = (ResourceDictionary)all[HighContrast ? "HighContrast" : theme == ElementTheme.Light ? "Light" : "Default"];
        return (Brush)brushes[name];
    }

    public static Color Color(string name, ElementTheme theme = ElementTheme.Default) => Find(name, theme) is SolidColorBrush brush ? brush.Color : Colors.Magenta;

    public static Color Fade(this Color color, double opacity) => global::Windows.UI.Color.FromArgb((byte)Math.Round(color.A * Math.Clamp(opacity, 0, 1)), color.R, color.G, color.B);
    /// <summary>One brush for each color, for everything that has it: a table of many lines asks for a few hundred of them.</summary>
    public static SolidColorBrush Brush(string name, ElementTheme theme = ElementTheme.Default)
    {
        if (theme == ElementTheme.Default) theme = Theme;
        return Brushes.TryGetValue((name, theme), out var known) ? known : Brushes[(name, theme)] = new(Color(name, theme));
    }

    /// <summary>The colors themselves are others now, as with high contrast.</summary>
    public static void Forget()
    {
        Brushes.Clear();
        Turn++;
    }

    /// <summary>Another number each time. What is not in the window while its colors change sees by it, once it is back, that they are others.</summary>
    public static int Turn { get; private set; }
    private static readonly Dictionary<(string, ElementTheme), SolidColorBrush> Brushes = [];
    public static SolidColorBrush Solid(Color color) => new(color);
    public static Style Style(string name) => (Style)Application.Current.Resources[name];

    /// <summary>A shape from its short form, such as "M0,0 L10,10".</summary>
    public static Geometry Shape(FormattableString path) => (Geometry)XamlBindingHelper.ConvertValue(typeof(Geometry), FormattableString.Invariant(path));
    public static Geometry Shape(string path) => (Geometry)XamlBindingHelper.ConvertValue(typeof(Geometry), path);

    /// <summary>From idle to flat out. High contrast has no shades: the busier, the more of the text's color.</summary>
    public static Color Heat(double load, ElementTheme theme = ElementTheme.Default) => HighContrast ? Color("InkText").Fade(0.12 + 0.2 * Level(load)) : Color($"Heat{Level(load)}", theme);
    public static int Level(double load) => Math.Clamp((int)(load * 5), 0, 4);
    public static Color Rgb(uint hex) => global::Windows.UI.Color.FromArgb(255, (byte)(hex >> 16), (byte)(hex >> 8), (byte)hex);
}
