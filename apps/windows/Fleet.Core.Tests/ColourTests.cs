// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Globalization;
using System.Runtime.CompilerServices;
using System.Xml.Linq;

namespace Fleet.Core.Tests;

/// <summary>The colours of the app (Theme.xaml): every text can be read on every ground, by day and at night.</summary>
public sealed class ColourTests
{
    private static readonly XNamespace X = "http://schemas.microsoft.com/winfx/2006/xaml";
    private static readonly string[] Texts = ["InkText", "InkText2", "InkText3", "InkRed", "InkAmber", "InkSign", "LightGreen", "LightRed", "LightOff"];
    private static readonly string[] Grounds = ["Frame", "Canvas", "Soft", "SoftOver", "SoftPressed", "Raise"];
    /// <summary>What lies over the page: the row that is picked, the one the pointer is on, a field, a warning.</summary>
    private static readonly string[] Veils = ["RowOver", "RowChosen", "FileOver", "FileChosen", "FileChosenOver", "Field", "FieldOver", "NeedFill", "AmberWash"];

    [Theory]
    [InlineData("Default")]
    [InlineData("Light")]
    public void EveryTextCanBeReadOnEveryGround(string theme)
    {
        var colours = XDocument.Load(ThemeFile()).Descendants()
            .Where(e => e.Name.LocalName == "ResourceDictionary" && (string?)e.Attribute(X + "Key") == theme).Elements()
            .Where(e => e.Name.LocalName == "SolidColorBrush" && ((string?)e.Attribute("Color") ?? "").StartsWith('#'))
            .ToDictionary(e => (string)e.Attribute(X + "Key")!, e => (string)e.Attribute("Color")!);
        var page = Over(colours["Canvas"], [0, 0, 0]);
        var weak = new List<string>();
        foreach (var ground in Grounds.Concat(Veils))
        {
            foreach (var text in Texts)
            {
                var ratio = Contrast(Over(colours[text], page), Over(colours[ground], page));
                if (ratio < 4.5) weak.Add(string.Create(CultureInfo.InvariantCulture, $"{text} on {ground}: {ratio:0.0}"));
            }
        }
        var button = Contrast(Over(colours["OnAccent"], page), Over(colours["InkAccent"], page));
        if (button < 4.5) weak.Add("the main button");
        Assert.True(weak.Count == 0, string.Join(", ", weak));
    }

    private static string ThemeFile([CallerFilePath] string here = "") => Path.Combine(Path.GetDirectoryName(here)!, "..", "Fleet.App", "Theme.xaml");

    /// <summary>#RRGGBB or #AARRGGBB on what lies below it.</summary>
    private static double[] Over(string colour, double[] below)
    {
        var bytes = Convert.FromHexString(colour[1..]);
        var alpha = bytes.Length == 4 ? bytes[0] / 255.0 : 1;
        return [.. bytes[^3..].Select((value, i) => (value * alpha) + (below[i] * (1 - alpha)))];
    }

    private static double Contrast(double[] a, double[] b)
    {
        var (x, y) = (Light(a), Light(b));
        return (Math.Max(x, y) + 0.05) / (Math.Min(x, y) + 0.05);
    }

    private static double Light(double[] colour)
    {
        static double One(double value) => value / 255 <= 0.03928 ? value / 255 / 12.92 : Math.Pow(((value / 255) + 0.055) / 1.055, 2.4);
        return (0.2126 * One(colour[0])) + (0.7152 * One(colour[1])) + (0.0722 * One(colour[2]));
    }
}
