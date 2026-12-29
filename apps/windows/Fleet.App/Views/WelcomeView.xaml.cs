// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Drawn = Fleet.App.Controls.Paint;

namespace Fleet.App.Views;

/// <summary>Shown until a fleet controller on this computer answers.</summary>
public sealed partial class WelcomeView : UserControl, Controls.IDrawn
{
    private Setup? shown;

    public WelcomeView()
    {
        InitializeComponent();
        SizeChanged += (_, _) => FitTree();
    }

    /// <summary>What the button does.</summary>
    public event Action? Continued;

    public void Redraw() { if (shown is not null) Show(shown); }

    public void Show(Setup setup)
    {
        shown = setup;
        (TitleText.Text, BodyText.Text) = (setup.Title, setup.Text);
        Tree.Grown = setup.Kind switch { SetupKind.Installing => (setup.Step + 1.0) / (Setup.Steps.Length + 1), SetupKind.Fresh or SetupKind.Ready => 1, _ => 0 };
        var missing = setup.Kind == SetupKind.Missing;
        Middle.Height = missing ? double.NaN : 150;
        FactsPlace.Visibility = missing ? Visibility.Visible : Visibility.Collapsed;
        FactsPlace.Content = missing ? WhatItDoes() : null;
        FitTree();
        MainButton.Content = setup.Button;
        MainButton.Visibility = setup.Button is null ? Visibility.Collapsed : Visibility.Visible;
        CommandPlace.Visibility = setup.Command is null ? Visibility.Collapsed : Visibility.Visible;
        CommandPlace.Content = setup.Command is { } command ? Command(command) : null;
        Busy.IsActive = setup.Kind == SetupKind.Looking;
        Steps.Children.Clear();
        if (setup.Kind != SetupKind.Installing) return;
        for (var i = 0; i < Setup.Steps.Length; i++)
        {
            var sign = new Controls.StatusSign { State = i < setup.Step ? JobState.Done : i == setup.Step ? JobState.Running : JobState.Pending };
            var line = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 9 };
            line.Children.Add(sign);
            line.Children.Add(new TextBlock
            {
                Text = Setup.Steps[i], FontSize = 14, Foreground = Drawn.Brush(i > setup.Step ? "InkText3" : "InkText"),
                FontWeight = i == setup.Step ? Microsoft.UI.Text.FontWeights.Medium : Microsoft.UI.Text.FontWeights.Normal,
            });
            Steps.Children.Add(line);
        }
    }

    /// <summary>A low window has no room for the picture beside what is said there.</summary>
    private void FitTree() => Tree.Visibility = shown?.Kind == SetupKind.Missing && ActualHeight < 720 ? Visibility.Collapsed : Visibility.Visible;

    /// <summary>Before anything is put on the PC: what, from where, to where. And the same by hand.</summary>
    private static Border WhatItDoes()
    {
        var facts = new Grid { ColumnSpacing = 18, RowSpacing = 10, ColumnDefinitions = { new() { Width = GridLength.Auto }, new() } };
        (string Name, string Text)[] rows =
        [
            ("This PC", $"{Installer.Processor}. You get the version for it"),
            ("Checked", "Both signatures, before it is installed"),
            ("Goes to", $"{Installer.Place}. No administrator needed"),
            ("Then", "The command fleet also works in new terminal windows"),
        ];
        foreach (var (name, text) in rows)
        {
            var row = facts.RowDefinitions.Count;
            facts.RowDefinitions.Add(new() { Height = GridLength.Auto });
            var label = new TextBlock { Text = name, Style = Drawn.Style("Reading"), Foreground = Drawn.Brush("InkText3") };
            var value = new TextBlock { Text = text, Style = Drawn.Style("Reading"), Foreground = Drawn.Brush("InkText") };
            Grid.SetRow(label, row);
            Grid.SetRow(value, row);
            Grid.SetColumn(value, 1);
            facts.Children.Add(label);
            facts.Children.Add(value);
        }
        var byHand = new StackPanel { Spacing = 8, Children = { new TextBlock { Text = "Or run this in PowerShell. The app goes on by itself", Style = Drawn.Style("Quiet") }, Command(Installer.Command) } };
        return new Border { Style = Drawn.Style("FieldBox"), Padding = new Thickness(20), Child = new StackPanel { Spacing = 20, Children = { facts, byHand } } };
    }

    /// <summary>A command to take to a terminal.</summary>
    private static Border Command(string text)
    {
        var copy = Inputs.Copy(text, "Copy", "BareButton");
        Microsoft.UI.Xaml.Automation.AutomationProperties.SetName(copy, "Copy the command");
        return new Border
        {
            Style = Drawn.Style("FieldBox"), Padding = new Thickness(12, 4, 4, 4),
            Child = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 10, Children = { new TextBlock { Text = text, Style = Drawn.Style("Code"), IsTextSelectionEnabled = true, VerticalAlignment = VerticalAlignment.Center }, copy } },
        };
    }

    private void Continue(object sender, RoutedEventArgs args) => Continued?.Invoke();
}
