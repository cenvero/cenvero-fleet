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
        Content = list;
        Show(null);
    }

    public void Show(Api.ServerRecord? record)
    {
        List<int> ports = [.. (record?.OpenPorts ?? []).Distinct().Order()];
        var isOn = record?.Firewall?.Enabled == true;
        list.Children.Clear();
        list.Children.Add(Line(new Light { Health = isOn ? Health.Ok : Health.Pending }, record is null ? "Asking" : isOn ? "The firewall is on" : "No firewall that Fleet knows of",
            !CanChange ? "Fleet manages the firewall of Linux servers only." : ports.Count switch { 0 => "Fleet has opened no ports here.", 1 => "One port is open to others.", var n => $"{n} ports are open to others." },
            "Open a port", "Open a port", () => main.Model.Jobs.Ask("open-port", [server])));
        foreach (var port in ports)
            list.Children.Add(Line(new Light { Health = Health.Ok, Opacity = 0 }, Known.Port(port), $"Port {port}", "Close", $"Close port {port}", () => main.Model.Jobs.Ask("close-port", [server], ("port", $"{port}"))));
    }

    private bool CanChange => main.Model.Jobs.Can("open-port", server);

    private Grid Line(FrameworkElement sign, string title, string more, string verb, string spoken, Action action)
    {
        var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Spacing = 2, Children = { new TextBlock { Text = title, Style = Paint.Style("RowName") }, new TextBlock { Text = more, Style = Paint.Style("Reading") } } };
        var button = new Button { Content = verb, Style = Paint.Style("SoftButton"), VerticalAlignment = VerticalAlignment.Center, Visibility = CanChange ? Visibility.Visible : Visibility.Collapsed };
        AutomationProperties.SetName(button, spoken);
        button.Click += (_, _) => action();
        Grid.SetColumn(words, 1);
        Grid.SetColumn(button, 2);
        return new Grid
        {
            Height = (double)Application.Current.Resources["RowHeight"], ColumnSpacing = 20,
            ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } },
            Children = { sign, words, button },
        };
    }
}
