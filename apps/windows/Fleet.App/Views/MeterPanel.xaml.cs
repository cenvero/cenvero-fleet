// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

/// <summary>One reading: how much, what its day was like in one sentence, and the course.</summary>
public sealed partial class MeterPanel : UserControl
{
    public MeterPanel() => InitializeComponent();

    public string Title { get; set { field = value; TitleText.Text = value; } } = "";
    /// <summary>From here on the reading is a worry.</summary>
    public double AlarmFrom { get; set; } = 2;
    /// <summary>Something better to say than what the course says by itself.</summary>
    public string? Words { get; set { field = value; Show(); } }
    public double? Value { get; set { field = value; Show(); } }
    public IReadOnlyList<double?>? Series { get; set { field = value; Line.Series = value; Show(); } }

    private void Show()
    {
        var alarm = Value > AlarmFrom;
        ValueText.Text = Value is { } share ? $"{Math.Round(share * 100, MidpointRounding.AwayFromZero):0}" : "–";
        ValueText.Foreground = UnitText.Foreground = Controls.Paint.Brush(alarm ? "InkRed" : "InkText", ActualTheme);
        UnitText.Visibility = Value is null ? Visibility.Collapsed : Visibility.Visible;
        Line.Ink = alarm ? "InkRed" : "InkAccent";
        WordsText.Text = Words ?? Wording.Course(Series, Value);
        AutomationProperties.SetName(this, $"{Title}: {(Value is null ? "unknown" : Value.Percent())}. {WordsText.Text}");
    }
}
