// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI;
using Microsoft.UI.Xaml.Markup;
using Microsoft.UI.Xaml.Media;
using Windows.UI;
using Windows.UI.ViewManagement;

namespace Fleet.App.Controls;

/// <summary>The colors of Theme.xaml for what is drawn in code.</summary>
public static class Paint
{
    private static readonly AccessibilitySettings Accessibility = new();
    private static readonly UISettings Preferences = new();

    /// <summary>Whether the user wants things to move.</summary>
    public static bool Moves => Preferences.AnimationsEnabled || Script.Active;
    public static bool HighContrast => Accessibility.HighContrast;

    public static Brush Find(string name, ElementTheme theme = ElementTheme.Dark)
    {
        var all = Application.Current.Resources.MergedDictionaries[1].ThemeDictionaries;
        var brushes = (ResourceDictionary)all[HighContrast ? "HighContrast" : theme == ElementTheme.Light ? "Light" : "Default"];
        return (Brush)brushes[name];
    }

    public static Color Color(string name, ElementTheme theme = ElementTheme.Dark) => Find(name, theme) is SolidColorBrush brush ? brush.Color : Colors.Magenta;

    public static Color Fade(this Color color, double opacity) => global::Windows.UI.Color.FromArgb((byte)Math.Round(color.A * Math.Clamp(opacity, 0, 1)), color.R, color.G, color.B);
    public static SolidColorBrush Brush(string name, ElementTheme theme = ElementTheme.Dark) => new(Color(name, theme));
    public static Style Style(string name) => (Style)Application.Current.Resources[name];

    /// <summary>A shape from its short form, such as "M0,0 L10,10".</summary>
    public static Geometry Shape(FormattableString path) => (Geometry)XamlBindingHelper.ConvertValue(typeof(Geometry), FormattableString.Invariant(path));
    public static Geometry Shape(string path) => (Geometry)XamlBindingHelper.ConvertValue(typeof(Geometry), path);

    /// <summary>From idle to flat out.</summary>
    public static Color Heat(double load) => Level(load) switch
    {
        0 => Rgb(0x262723),
        1 => Rgb(0x4A3222),
        2 => Rgb(0x854B28),
        3 => Rgb(0xD8713A),
        _ => Rgb(0xFFB583),
    };
    public static int Level(double load) => Math.Clamp((int)(load * 5), 0, 4);
    public static Color Rgb(uint hex) => global::Windows.UI.Color.FromArgb(255, (byte)(hex >> 16), (byte)(hex >> 8), (byte)hex);
}
