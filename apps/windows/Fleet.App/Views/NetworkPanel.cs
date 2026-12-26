// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>What others can reach on a server.</summary>
public sealed partial class NetworkPanel : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly string server;
    private readonly StackPanel list = new();

    public NetworkPanel(string server)
    {
        this.server = server;
        Content = new Border { Style = Paint.Style("Panel"), Padding = new Thickness(0), Child = list };
        Show(null);
    }

    public void Show(Api.ServerRecord? record)
    {
        List<int> ports = [.. (record?.OpenPorts ?? []).Distinct().Order()];
        var isOn = record?.Firewall?.Enabled == true;
        list.Children.Clear();
        list.Children.Add(Line(new Badge { Width = 44, Height = 44, Ink = isOn ? "Green" : "Text3", Glyph = "\uEA18" },
            new StackPanel
            {
                VerticalAlignment = VerticalAlignment.Center, Spacing = 1,
                Children =
                {
                    new TextBlock { Text = record is null ? "Asking" : isOn ? "The firewall is on" : "No firewall that Fleet knows of", Style = Paint.Style("Heading") },
                    new TextBlock { Text = !CanChange ? "Fleet manages the firewall of Linux servers only." : ports.Count switch { 0 => "Fleet has opened no ports here.", 1 => "Open to others: one port", var n => $"Open to others: {n} ports" }, Style = Paint.Style("Reading"), FontSize = 13 },
                },
            },
            "Open a port…", "Open a port", () => main.Model.Jobs.Ask("open-port", [server]), isFirst: true));
        foreach (var port in ports)
            list.Children.Add(Line(new TextBlock { Text = $"{port}", Style = Paint.Style("Name"), FontSize = 15, Width = 60, VerticalAlignment = VerticalAlignment.Center }, new TextBlock { Text = Known.Port(port), Style = Paint.Style("Plain"), VerticalAlignment = VerticalAlignment.Center },
                "Close…", $"Close port {port}", () => main.Model.Jobs.Ask("close-port", [server], ("port", $"{port}")), isFirst: false));
    }

    private bool CanChange => main.Model.Jobs.Can("open-port", server);

    private Grid Line(FrameworkElement sign, FrameworkElement words, string verb, string spoken, Action action, bool isFirst)
    {
        var line = new Grid
        {
            ColumnSpacing = 16, Padding = isFirst ? new Thickness(18, 16, 18, 16) : new Thickness(20, 11, 18, 11), BorderThickness = new Thickness(0, isFirst ? 0 : 1, 0, 0), BorderBrush = Paint.Brush("InkLine", ActualTheme),
            ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } },
        };
        var button = new Button { Content = verb, Visibility = CanChange ? Visibility.Visible : Visibility.Collapsed };
        AutomationProperties.SetName(button, spoken);
        button.Click += (_, _) => action();
        Grid.SetColumn(words, 1);
        Grid.SetColumn(button, 2);
        line.Children.Add(sign);
        line.Children.Add(words);
        line.Children.Add(button);
        return line;
    }
}
