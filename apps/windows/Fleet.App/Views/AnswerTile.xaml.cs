// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

/// <summary>Servers that gave the same answer, or those that have not answered yet.</summary>
public sealed partial class AnswerTile : UserControl
{
    private const int MostNames = 40;
    private readonly MainWindow main = MainWindow.Current;
    private readonly (string Title, string Servers, string Output) says;

    public AnswerTile(IReadOnlyList<string> waiting)
    {
        InitializeComponent();
        says = ("No answer yet", string.Join(' ', waiting), "");
        TitleText.Text = says.Title;
        (Busy.IsActive, Busy.Visibility, Said.Visibility) = (true, Visibility.Visible, Visibility.Collapsed);
        AddNames(waiting);
    }

    public AnswerTile(Answer answer, bool isOdd)
    {
        InitializeComponent();
        var alarm = isOdd || answer.Status is not ("ok" or "staged" or "cancelled");
        says = (Title(answer, isOdd), string.Join(' ', answer.Servers), answer.Output);
        TitleText.Text = says.Title;
        TitleText.Style = Controls.Paint.Style(alarm ? "AlarmTitle" : "Title");
        if (alarm) Outside.Style = Controls.Paint.Style("AlarmPanel");
        Outside.Padding = new Thickness(22, 18, 22, 20);
        if (answer.Status == "failed" && answer.ExitCode != 0) ExitText.Text = $"exit {answer.ExitCode}";
        ReviewButton.Visibility = answer.Status == "staged" ? Visibility.Visible : Visibility.Collapsed;
        OutputText.Text = answer.Output.Length > 0 ? answer.Output : "No output";
        if (answer.Output.Length == 0) OutputText.Style = Controls.Paint.Style("CodeQuiet");
        AddNames(answer.Servers);
    }

    public bool Same(AnswerTile other) => says == other.says;

    private static string Title(Answer answer, bool isOdd)
    {
        var n = answer.Servers.Count;
        return answer.Status switch
        {
            "staged" => n == 1 ? "Waits for approval" : $"{n} wait for approval",
            "blocked" => "Your rules don’t allow this",
            "error" => n == 1 ? "Could not be asked" : $"{n} could not be asked",
            "timeout" => n == 1 ? "Took too long" : $"{n} took too long",
            "cancelled" => "Stopped",
            _ when isOdd => n == 1 ? "1 is different" : $"{n} are different",
            _ => n == 1 ? answer.Servers[0] : $"{n} gave the same answer",
        };
    }

    private void AddNames(IReadOnlyList<string> servers)
    {
        foreach (var name in servers.Take(MostNames))
        {
            var chip = new Button { Content = name, Style = Controls.Paint.Style("ChipButton") };
            chip.Click += (_, _) => main.Open(name);
            Names.Children.Add(chip);
        }
        if (servers.Count > MostNames) Names.Children.Add(new TextBlock { Text = $"and {servers.Count - MostNames} more", Style = Controls.Paint.Style("Quiet"), Margin = new Thickness(4, 5, 0, 0) });
    }

    private void Review(object sender, RoutedEventArgs args) => main.Go("approvals");
}
