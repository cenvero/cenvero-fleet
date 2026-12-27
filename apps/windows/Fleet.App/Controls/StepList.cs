// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Controls;

/// <summary>Something that goes in steps, each with a sign of how it stands.</summary>
public sealed partial class StepList : StackPanel
{
    private readonly List<(string Stage, StatusSign Sign, TextBlock Title, TextBlock More)> lines = [];

    public StepList() => Spacing = 10;

    /// <summary>The steps there will be, in their order.</summary>
    public void Plan(params (string Stage, string Title)[] steps)
    {
        Children.Clear();
        lines.Clear();
        foreach (var (stage, title) in steps) Append(stage, title);
    }

    /// <summary>One more step, that nobody had planned.</summary>
    public void Append(string stage, string title)
    {
        var sign = new StatusSign { VerticalAlignment = VerticalAlignment.Top, Margin = new Thickness(0, 4, 0, 0) };
        var words = new TextBlock { Text = title, Style = Paint.Style("Plain"), Opacity = 0.65 };
        var more = new TextBlock { Style = Paint.Style("Reading"), Visibility = Visibility.Collapsed };
        var text = new StackPanel { Spacing = 1, Children = { words, more } };
        Grid.SetColumn(text, 1);
        Children.Add(new Grid { ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { sign, text } });
        lines.Add((stage, sign, words, more));
    }

    /// <summary>One step has got further. All before it are done then, even if nobody said so, unless it stands for itself.</summary>
    public void Show(string stage, JobState state, string? more = null, bool isAlone = false)
    {
        var at = lines.FindIndex(l => l.Stage == stage);
        if (at < 0) return;
        for (var i = 0; i < at && !isAlone; i++) if (lines[i].Sign.State is JobState.Pending or JobState.Running) lines[i].Sign.State = JobState.Done;
        var (_, sign, title, text) = lines[at];
        (sign.State, title.Opacity) = (state, 1);
        text.Text = more ?? "";
        text.Visibility = text.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        AutomationProperties.SetItemStatus(title, state.ToString());
    }

    /// <summary>Whatever goes on has failed.</summary>
    public void Fail()
    {
        foreach (var line in lines) if (line.Sign.State == JobState.Running) line.Sign.State = JobState.Failed;
    }
}
