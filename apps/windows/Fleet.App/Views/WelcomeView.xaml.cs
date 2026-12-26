// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Drawn = Fleet.App.Controls.Paint;

namespace Fleet.App.Views;

/// <summary>Shown until a fleet controller on this computer answers.</summary>
public sealed partial class WelcomeView : UserControl, Controls.IDrawn
{
    private Setup? shown;

    public WelcomeView() => InitializeComponent();

    /// <summary>What the button does.</summary>
    public event Action? Continued;

    public void Redraw() { if (shown is not null) Show(shown); }

    public void Show(Setup setup)
    {
        shown = setup;
        (TitleText.Text, BodyText.Text) = (setup.Title, setup.Text);
        Tree.Grown = setup.Kind switch { SetupKind.Installing => (setup.Step + 1.0) / (Setup.Steps.Length + 1), SetupKind.Fresh or SetupKind.Ready => 1, _ => 0 };
        NoteText.Visibility = setup.Kind == SetupKind.Missing ? Visibility.Visible : Visibility.Collapsed;
        MainButton.Content = setup.Button;
        MainButton.Visibility = setup.Button is null ? Visibility.Collapsed : Visibility.Visible;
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

    private void Continue(object sender, RoutedEventArgs args) => Continued?.Invoke();
}
