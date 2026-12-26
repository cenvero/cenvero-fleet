// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

/// <summary>One reading with its last day.</summary>
public sealed partial class MeterPanel : UserControl
{
    public MeterPanel() => InitializeComponent();

    public string Title { get; set { field = value; TitleText.Text = value; } } = "";
    /// <summary>From here on the reading is a worry.</summary>
    public double AlarmFrom { get; set; } = 2;

    public double? Value
    {
        get;
        set
        {
            field = value;
            var alarm = value > AlarmFrom;
            ValueText.Text = value.Percent();
            ValueText.Style = Controls.Paint.Style(alarm ? "AlarmTitle" : "Title");
            ValueText.FontSize = 24;
            Line.Ink = alarm ? "InkRed" : "InkAccent";
            AutomationProperties.SetName(this, $"{Title}: {(value is null ? "unknown" : value.Percent())}");
        }
    }

    public IReadOnlyList<double?>? Series 
    {
        get;
        set
        {
            (field, Line.Series) = (value, value);
            Nothing.Visibility = value is null || value.Count(v => v is not null) > 1 ? Visibility.Collapsed : Visibility.Visible;
        }
    }
}
