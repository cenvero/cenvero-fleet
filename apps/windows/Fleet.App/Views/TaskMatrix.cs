// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Media;
using Drawn = Fleet.App.Controls.Paint;

namespace Fleet.App.Views;

/// <summary>Every task on every server. With many servers the cells shrink to signs.</summary>
public sealed partial class TaskMatrix : UserControl
{
    private const int MostWithWords = 5;
    private readonly Grid grid = new() { ColumnSpacing = 6, RowSpacing = 6, Padding = new Thickness(20, 14, 16, 16) };
    private readonly Dictionary<(int Task, string Server), (Button Cell, FontIcon Sign, TextBlock? Words)> cells = [];
    private string shape = "";

    /// <summary>A task on a server was chosen.</summary>
    public event Action<int, string>? Chosen;

    public TaskMatrix() => Content = new ScrollViewer { Content = grid, HorizontalScrollMode = ScrollMode.Auto, HorizontalScrollBarVisibility = ScrollBarVisibility.Auto, VerticalScrollMode = ScrollMode.Disabled, VerticalScrollBarVisibility = ScrollBarVisibility.Disabled };

    public void Show(Ansible.Run run, List<Ansible.PlayTask> tasks, (int Task, string Server)? looking)
    {
        // Built once; while a run goes on only the cells change.
        var now = $"{run.Id} {string.Join(',', tasks.Select(t => t.Id))}";
        if (now != shape) Build(run, tasks);
        shape = now;
        foreach (var task in tasks)
            foreach (var server in run.Servers)
            {
                var status = task.Results.Find(r => r.Server == server)?.Status ?? (!run.IsOver && task == tasks[^1] ? "running" : "none");
                Fill(cells[(task.Id, server)], status, $"{task.Title} on {server}", looking == (task.Id, server));
            }
    }

    private void Build(Ansible.Run run, List<Ansible.PlayTask> tasks)
    {
        var wide = run.Servers.Count <= MostWithWords;
        cells.Clear();
        grid.Children.Clear();
        grid.RowDefinitions.Clear();
        grid.ColumnDefinitions.Clear();
        grid.ColumnDefinitions.Add(new ColumnDefinition { Width = wide ? new GridLength(1.25, GridUnitType.Star) : new GridLength(280), MinWidth = 170 });
        foreach (var _ in run.Servers) grid.ColumnDefinitions.Add(new ColumnDefinition { Width = wide ? new GridLength(1, GridUnitType.Star) : new GridLength(42), MinWidth = wide ? 104 : 0 });
        grid.RowDefinitions.Add(new RowDefinition { Height = new GridLength(wide ? 34 : 96) });
        Put(new TextBlock { Text = "Task", Style = Drawn.Style("GlowQuiet"), FontSize = 13, VerticalAlignment = VerticalAlignment.Bottom, Margin = new Thickness(0, 0, 0, 8) }, 0, 0);
        for (var i = 0; i < run.Servers.Count; i++)
        {
            var server = run.Servers[i];
            var bad = tasks.Exists(t => t.Results.Exists(r => r.Server == server && r.IsBad && !r.Ignored));
            var name = new TextBlock
            {
                Text = server, Style = Drawn.Style("GlowCode"), FontWeight = Microsoft.UI.Text.FontWeights.SemiBold, Foreground = Drawn.Brush(bad ? "GlowRed" : "GlowText"),
                VerticalAlignment = VerticalAlignment.Bottom, Margin = new Thickness(wide ? 12 : 14, 0, wide ? 0 : -140, 8), TextTrimming = wide ? TextTrimming.CharacterEllipsis : TextTrimming.None,
            };
            if (!wide) (name.RenderTransformOrigin, name.RenderTransform) = (new Windows.Foundation.Point(0, 1), new RotateTransform { Angle = -50 });
            Put(name, 0, i + 1);
        }
        for (var row = 0; row < tasks.Count; row++)
        {
            var task = tasks[row];
            grid.RowDefinitions.Add(new RowDefinition { MinHeight = 42 });
            Put(new TextBlock { Text = task.Title, Style = Drawn.Style("GlowReading"), FontWeight = Microsoft.UI.Text.FontWeights.SemiBold, Foreground = Drawn.Brush("GlowText"), TextWrapping = TextWrapping.Wrap, MaxLines = 2, VerticalAlignment = VerticalAlignment.Center }, row + 1, 0);
            for (var i = 0; i < run.Servers.Count; i++)
            {
                var server = run.Servers[i];
                var sign = new FontIcon { FontSize = 13 };
                var words = wide ? new TextBlock { FontSize = 13, VerticalAlignment = VerticalAlignment.Center } : null;
                var line = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 9, VerticalAlignment = VerticalAlignment.Center, Margin = new Thickness(wide ? 12 : 0, 0, 0, 0), HorizontalAlignment = wide ? HorizontalAlignment.Left : HorizontalAlignment.Center };
                line.Children.Add(sign);
                if (words is not null) line.Children.Add(words);
                var cell = new Button { Content = line, Style = Drawn.Style("PlateButton"), MinHeight = 40 };
                cell.Click += (_, _) => Chosen?.Invoke(task.Id, server);
                cells[(task.Id, server)] = (cell, sign, words);
                Put(cell, row + 1, i + 1);
            }
        }
    }

    private static void Fill((Button Cell, FontIcon Sign, TextBlock? Words) cell, string status, string name, bool chosen)
    {
        var (sign, words, color) = status switch
        {
            "ok" => ("\uE73E", "As it was", "GlowText3"),
            "changed" => ("\uE73E", "Changed", "GlowAccent"),
            "skipped" => ("\uE738", "Skipped", "GlowText3"),
            "failed" => ("\uE711", "Failed", "GlowRed"),
            "unreachable" => ("\uF384", "No answer", "GlowRed"),
            "running" => ("\uE712", "Running", "GlowAccent"),
            _ => ("", "", "GlowText3"),
        };
        var brush = Drawn.Brush(color);
        (cell.Sign.Glyph, cell.Sign.Foreground) = (sign, brush);
        if (cell.Words is { } text) (text.Text, text.Foreground) = (words, brush);
        var bad = status is "failed" or "unreachable";
        cell.Cell.Background = Drawn.Find(bad ? "AlarmFill" : chosen ? "PlateFillLifted" : "PlateFill");
        cell.Cell.BorderBrush = chosen ? Drawn.Brush("GlowText2") : Drawn.Find(bad ? "AlarmEdge" : "PlateEdge");
        AutomationProperties.SetName(cell.Cell, $"{name}: {(words.Length > 0 ? words : "not yet")}");
    }

    private void Put(FrameworkElement item, int row, int column)
    {
        Grid.SetRow(item, row);
        Grid.SetColumn(item, column);
        grid.Children.Add(item);
    }
}
