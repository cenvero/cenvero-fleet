// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Controls;

/// <summary>Something that goes in steps, each with a sign of how it stands.</summary>
public sealed partial class StepList : StackPanel
{
    private readonly List<(string Stage, StateSign Sign, TextBlock Title, TextBlock More)> lines = [];

    public StepList() => Spacing = 16;

    /// <summary>The steps there will be, in their order.</summary>
    public void Plan(params (string Stage, string Title)[] steps)
    {
        Children.Clear();
        lines.Clear();
        foreach (var (stage, title) in steps)
        {
            var sign = new StateSign { VerticalAlignment = VerticalAlignment.Top, Margin = new Thickness(0, 1, 0, 0) };
            var words = new TextBlock { Text = title, Style = Paint.Style("Plain"), FontSize = 15, Opacity = 0.65 };
            var more = new TextBlock { Style = Paint.Style("Reading"), FontSize = 13, Visibility = Visibility.Collapsed };
            var text = new StackPanel { Spacing = 1, Children = { words, more } };
            Grid.SetColumn(text, 1);
            Children.Add(new Grid { ColumnSpacing = 14, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { sign, text } });
            lines.Add((stage, sign, words, more));
        }
    }

    /// <summary>One step has got further. All before it are done then, even if nobody said so.</summary>
    public void Show(string stage, JobState state, string? summary = null)
    {
        var at = lines.FindIndex(l => l.Stage == stage);
        if (at < 0) return;
        for (var i = 0; i < at; i++) if (lines[i].Sign.State is JobState.Pending or JobState.Running) lines[i].Sign.State = JobState.Done;
        var (_, sign, title, more) = lines[at];
        (sign.State, title.Opacity) = (state, 1);
        if (summary is not null) more.Text = summary;
        more.Style = Paint.Style(state == JobState.Failed ? "ReadingAlarm" : "Reading");
        more.Visibility = more.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        AutomationProperties.SetItemStatus(title, state.ToString());
    }

    /// <summary>Whatever goes on has failed.</summary>
    public void Fail()
    {
        foreach (var line in lines) if (line.Sign.State == JobState.Running) line.Sign.State = JobState.Failed;
    }
}
