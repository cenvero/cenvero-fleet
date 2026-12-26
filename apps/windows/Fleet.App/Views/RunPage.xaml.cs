// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Navigation;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>
/// A command of one's own on many servers, for engineers. It is in the menus and
/// the search, not in the navigation: what people do every day has buttons.
/// </summary>
public sealed partial class RunPage : Page
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly Runner runner;

    public RunPage()
    {
        runner = main.Model.Runner;
        InitializeComponent();
        Picker.Chosen += runner.Aim;
        Loaded += (_, _) => { Line.Focus(FocusState.Programmatic); Line.SelectionStart = Line.Text.Length; };
    }

    protected override void OnNavigatedTo(NavigationEventArgs args)
    {
        runner.PropertyChanged += Changed;
        Line.Text = runner.Command;
        if (runner.Targets.Count == 0) runner.Aim(main.Model.Servers.Select(s => s.Name));
        Picker.Now = runner.Targets;
        Show();
    }

    protected override void OnNavigatedFrom(NavigationEventArgs args)
    {
        runner.PropertyChanged -= Changed;
    }

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        if (args.PropertyName == nameof(Runner.Targets)) Enable();
        else if (args.PropertyName != nameof(Runner.Command)) Show();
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
