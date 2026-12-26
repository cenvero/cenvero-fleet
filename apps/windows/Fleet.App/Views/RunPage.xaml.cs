// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Microsoft.UI.Xaml.Controls.Primitives;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Navigation;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>One command on many servers. Equal answers are shown once.</summary>
public sealed partial class RunPage : Page
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly ServerPicker picker = new() { Text = "Choose" };
    private readonly Runner runner;

    public RunPage()
    {
        runner = main.Model.Runner;
        InitializeComponent();
        picker.Chosen += runner.Aim;
        Loaded += (_, _) => { Line.Focus(FocusState.Programmatic); Line.SelectionStart = Line.Text.Length; };
    }

    protected override void OnNavigatedTo(NavigationEventArgs args)
    {
        runner.PropertyChanged += Changed;
        main.Model.PropertyChanged += ServersChanged;
        Line.Text = runner.Command;
        ShowChips();
        Show();
    }

    protected override void OnNavigatedFrom(NavigationEventArgs args)
    {
        runner.PropertyChanged -= Changed;
        main.Model.PropertyChanged -= ServersChanged;
    }

    private void ServersChanged(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName == nameof(AppModel.Servers)) ShowChips(); }

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        if (args.PropertyName == nameof(Runner.Targets)) { ShowChips(); Enable(); }
        else if (args.PropertyName != nameof(Runner.Command)) Show();
    }

    /// <summary>Groups as switches, and a list for single servers.</summary>
    private void ShowChips()
    {
        var groups = main.Model.Groups;
        if (!Chips.Children.OfType<ToggleButton>().Select(c => (string)c.Tag).SequenceEqual(groups))
        {
            Chips.Children.Clear();
            foreach (var group in groups)
            {
                var chip = new ToggleButton { Content = group, Tag = group, Style = Controls.Paint.Style("ChipToggle") };
                chip.Click += (_, _) =>
                {
                    var names = main.Model.In(group).Select(s => s.Name);
                    runner.Aim(chip.IsChecked == true ? runner.Targets.Union(names) : runner.Targets.Except(names));
                };
                Chips.Children.Add(chip);
            }
            Chips.Children.Add(picker);
        }
        foreach (var chip in Chips.Children.OfType<ToggleButton>()) chip.IsChecked = main.Model.In((string)chip.Tag).All(s => runner.Targets.Contains(s.Name));
        picker.Now = runner.Targets;
        Count.Text = runner.Targets.Count == 1 ? "1 server" : $"{runner.Targets.Count} servers";
    }

    private void Show()
    {
        Header.Say((runner.Title, runner.Subtitle));
        var running = runner.Phase == Phase.Running;
        (RunButton.Visibility, StopButton.Visibility) = running ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        Enable();

        List<UIElement> tiles = [];
        var common = Wording.Common(runner.Answers);
        foreach (var answer in runner.Answers) tiles.Add(new AnswerTile(answer, common is not null && answer != common));
        if (runner.Pending.Count > 0) tiles.Add(new AnswerTile(runner.Pending));
        // The same tiles stay, so that nothing jumps while more answers come in.
        for (var i = 0; i < tiles.Count; i++)
        {
            if (i >= Answers.Children.Count) Answers.Children.Add(tiles[i]);
            else if (!((AnswerTile)Answers.Children[i]).Same((AnswerTile)tiles[i])) Answers.Children[i] = tiles[i];
        }
        while (Answers.Children.Count > tiles.Count) Answers.Children.RemoveAt(Answers.Children.Count - 1);
    }

    private void Enable() => RunButton.IsEnabled = Line.Text.Trim().Length > 0 && runner.Targets.Count > 0;
    private void Typed(object sender, TextChangedEventArgs args) { runner.Command = Line.Text; Enable(); }
    private void Key(object sender, KeyRoutedEventArgs args) { if (args.Key == VirtualKey.Enter && RunButton.IsEnabled && runner.Phase != Phase.Running) { args.Handled = true; Run(sender, args); } }
    private void Lit(object sender, RoutedEventArgs args) => Well.BorderBrush = Controls.Paint.Brush("GlowAccent");
    private void Unlit(object sender, RoutedEventArgs args) => Well.ClearValue(Border.BorderBrushProperty);
    private void Run(object sender, RoutedEventArgs args) => runner.Run(why => main.Confirm("Run this command?", why, "Run it"));
    private void Stop(object sender, RoutedEventArgs args) => runner.Stop();
}
