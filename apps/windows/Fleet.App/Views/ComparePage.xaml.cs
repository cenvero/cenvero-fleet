// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Navigation;

namespace Fleet.App.Views;

/// <summary>What the servers have in common, and which one is different.</summary>
public sealed partial class ComparePage : Page
{
    private readonly MainWindow main = MainWindow.Current;
    private HashSet<string> chosen;

    public ComparePage()
    {
        InitializeComponent();
        chosen = [.. main.Model.Servers.Select(s => s.Name)];
        Picker.Chosen += now => { chosen = [.. now]; Enable(); };
    }

    private List<OfferChoice> Choices => main.Model.Jobs.Offer("compare")?.Params.Find(p => p.Id == "what")?.Choices ?? [];
    private string Asked => (What.SelectedItem as ComboBoxItem)?.Tag as string ?? "";

    protected override void OnNavigatedTo(NavigationEventArgs args)
    {
        main.Model.Jobs.PropertyChanged += Changed;
        Fill();
        Show();
    }

    protected override void OnNavigatedFrom(NavigationEventArgs args) => main.Model.Jobs.PropertyChanged -= Changed;

    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) => Show();

    /// <summary>Begins with what was compared last.</summary>
    private void Fill()
    {
        var last = main.Model.Jobs.Last("compare");
        What.Items.Clear();
        foreach (var choice in Choices) What.Items.Add(new ComboBoxItem { Content = choice.Title, Tag = choice.Id });
        What.SelectedItem = What.Items.OfType<ComboBoxItem>().FirstOrDefault(i => (string)i.Tag == last?.Params.GetValueOrDefault("what")) ?? What.Items.FirstOrDefault();
        Program.Text = last?.Params.GetValueOrDefault("name") ?? "";
        if (last is not null) chosen = [.. main.Model.Servers.Select(s => s.Name).Where(n => last.On(n) is not null)];
        if (chosen.Count == 0) chosen = [.. main.Model.Servers.Select(s => s.Name)];
        Enable();
    }

    private void Enable()
    {
        Program.Visibility = Asked == "package" ? Visibility.Visible : Visibility.Collapsed;
        Picker.Now = chosen;
        GoButton.IsEnabled = chosen.Count > 0 && (Asked != "package" || Program.Text.Trim().Length > 0) && main.Model.Jobs.Last("compare") is not { IsOver: false };
    }

    private void Show()
    {
        if (What.Items.Count == 0 && Choices.Count > 0) Fill();
        var run = main.Model.Jobs.Last("compare");
        Bar.Visibility = Choices.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        Answers.Children.Clear();
        if (Choices.Count == 0) { Header.Say(("Comparing needs a newer Fleet", "Update the Fleet controller in Settings, and it shows up here.")); return; }
        Enable();
        if (run is null) { Header.Say(("What runs where?", "Compare the system, the kernel or any program across your servers.")); return; }

        var answers = Jobs.Compared(run.Results);
        var what = run.Params.GetValueOrDefault("what") == "package" ? run.Params.GetValueOrDefault("name", "") : Choices.Find(c => c.Id == run.Params.GetValueOrDefault("what"))?.Title ?? "";
        Header.Say((run.IsOver ? Jobs.Difference(answers) : "Comparing", $"{what} on {(run.Total == 1 ? "one server" : $"{run.Total} servers")}, {Wording.Ago(run.StartedAt, main.Model.Now)}"));
        foreach (var answer in answers)
        {
            var isOdd = answers.Count > 1 && answers[0].Servers.Count > 1 && answer != answers[0];
            Answers.Children.Add(Tile(answer.Text, isOdd ? "Different" : null, answer.Servers, isOdd));
        }
        // Why a server has nothing to compare is its own sentence: no answer, a rule, an approval.
        foreach (var reason in run.Results.Where(r => r.IsOver && r.State != JobState.Done).GroupBy(r => r.Words))
            Answers.Children.Add(Tile(reason.Key, null, [.. reason.Select(r => r.Server)], false, size: 18));
        List<string> waiting = [.. run.Results.Where(r => !r.IsOver).Select(r => r.Server)];
        if (waiting.Count > 0) Answers.Children.Add(Tile("Asking", null, waiting, false, isBusy: true));
    }

    private Border Tile(string text, string? note, IReadOnlyList<string> servers, bool isOdd, bool isBusy = false, double size = 26)
    {
        var words = new TextBlock { Text = text, Style = Paint.Style(isOdd ? "AlarmTitle" : "Title"), FontSize = size, TextWrapping = TextWrapping.Wrap, MaxLines = 2, IsTextSelectionEnabled = true };
        FrameworkElement end = isBusy ? new ProgressRing { Width = 20, Height = 20 }
            : new TextBlock { Text = note ?? (servers.Count == 1 ? "1 server" : $"{servers.Count} servers"), Style = Paint.Style(isOdd ? "QuietAlarm" : "Quiet"), Margin = new Thickness(0, 11, 0, 0) };
        end.VerticalAlignment = VerticalAlignment.Top;
        Grid.SetColumn(end, 1);
        var names = new FlowPanel();
        ServerMenu.Chips(names, servers, name => main.Open(name));
        return new Border
        {
            Style = Paint.Style(isOdd ? "AlarmPanel" : "Panel"), Padding = new Thickness(22, 16, 22, 20),
            Child = new StackPanel { Spacing = 14, Children = { new Grid { ColumnSpacing = 12, ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { words, end } }, names } },
        };
    }

    private void ChooseWhat(object sender, SelectionChangedEventArgs args) => Enable();
    private void Typed(object sender, TextChangedEventArgs args) => Enable();
    private void Key(object sender, KeyRoutedEventArgs args) { if (args.Key == Windows.System.VirtualKey.Enter && GoButton.IsEnabled) Go(sender, args); }

    private void Go(object sender, RoutedEventArgs args)
    {
        if (Asked == "package") main.Model.Jobs.Ask("compare", [.. chosen], ("what", Asked), ("name", Program.Text.Trim()));
        else main.Model.Jobs.Ask("compare", [.. chosen], ("what", Asked));
    }
}
