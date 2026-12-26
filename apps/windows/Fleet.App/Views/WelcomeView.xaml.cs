// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Drawn = Fleet.App.Controls.Paint;

namespace Fleet.App.Views;

/// <summary>Shown until a fleet controller on this computer answers.</summary>
public sealed partial class WelcomeView : UserControl
{
    public WelcomeView() => InitializeComponent();

    /// <summary>What the button does.</summary>
    public event Action? Continued;

    public void Show(Setup setup)
    {
        // Whether the picture shows a working connection.
        var lit = setup.Kind is SetupKind.Fresh or SetupKind.Ready;
        Computer.Connected = lit;
        (Plug.Visibility, Cable.Visibility) = lit ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        Rack.Opacity = lit ? 1 : 0.55;
        foreach (var light in new[] { Light1, Light2, Light3 }) light.Health = lit ? Health.Ok : Health.Pending;
        foreach (var slats in new[] { Slats1, Slats2, Slats3 }) slats.Load = lit ? 0.35 : 0;

        (TitleText.Text, BodyText.Text) = (setup.Title, setup.Text);
        MainButton.Content = setup.Button;
        MainButton.Visibility = setup.Button is null ? Visibility.Collapsed : Visibility.Visible;
        Busy.IsActive = setup.Kind == SetupKind.Looking;
        Steps.Children.Clear();
        if (setup.Kind != SetupKind.Installing) return;
        for (var i = 0; i < Setup.Steps.Length; i++)
        {
            FrameworkElement sign = i == setup.Step
                ? new ProgressRing { Width = 16, Height = 16, MinWidth = 16, MinHeight = 16 }
                : new FontIcon { FontSize = 16, Glyph = i < setup.Step ? "\uEC61" : "\uEA3A", Foreground = Drawn.Brush(i < setup.Step ? "GlowGreen" : "GlowText3") };
            var line = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 14 };
            line.Children.Add(sign);
            line.Children.Add(new TextBlock
            {
                Text = Setup.Steps[i], FontSize = 14, Foreground = Drawn.Brush(i > setup.Step ? "GlowText3" : "GlowText"),
                FontWeight = i == setup.Step ? Microsoft.UI.Text.FontWeights.SemiBold : Microsoft.UI.Text.FontWeights.Normal,
            });
            Steps.Children.Add(line);
        }
    }

    private void Continue(object sender, RoutedEventArgs args) => Continued?.Invoke();
}
