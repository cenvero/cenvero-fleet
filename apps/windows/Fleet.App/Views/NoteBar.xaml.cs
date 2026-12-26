// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

/// <summary>One insight in a line of its own, with what can be done about it.</summary>
public sealed partial class NoteBar : UserControl
{
    private readonly Insight insight;

    public NoteBar(Insight insight, Action<Insight, InsightStep> act, IEnumerable<InsightStep> steps)
    {
        this.insight = insight;
        InitializeComponent();
        More.Visibility = insight.Detail.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        Sign.Glyph = insight.Kind switch { InsightKind.Update => "\uE896", InsightKind.Approval => "\uE716", InsightKind.Question => "\uE9CE", _ => "\uE7BA" };
        foreach (var step in steps)
        {
            var button = new Button { Content = step.Title };
            button.Click += (_, _) => act(insight, step);
            Buttons.Children.Add(button);
        }
    }
}
