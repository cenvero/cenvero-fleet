// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Media;

namespace Fleet.App.Views;

/// <summary>The ports that others can reach on a server, and its firewall.</summary>
public sealed partial class NetworkPanel : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly string server;
    private readonly StackPanel list = new();
    private string shown = "-";

    public NetworkPanel(string server)
    {
        this.server = server;
        Content = new ScrollViewer { Style = Paint.Style("PageScroller"), Content = list };
        Show(null);
    }

    public void Show(Api.ServerRecord? record)
    {
        List<int> ports = [.. (record?.OpenPorts ?? []).Distinct().Order()];
        var isOn = record?.Firewall?.Enabled == true;
        var can = main.Model.Jobs.Can("open-port", server);
        var now = $"{record is null} {isOn} {can} {string.Join(',', ports)}";
        if (now == shown) return;
        shown = now;
        list.Children.Clear();
        var title = new SectionTitle { Title = "Reachable ports", More = record is null ? "asking" : $"{ports.Count}, firewall {(isOn ? "on" : "off")}", VerticalAlignment = VerticalAlignment.Center };
        var top = new Grid { Height = 60, Padding = new Thickness(32, 0, 24, 0), ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { title } };
        if (can)
        {
            var open = Pane.Act("Open a port", null, () => main.Model.Jobs.Ask("open-port", [server]));
            open.VerticalAlignment = VerticalAlignment.Center;
            Grid.SetColumn(open, 1);
            top.Children.Add(open);
        }
        list.Children.Add(top);
        list.Children.Add(Row(28, Paint.Style("Label"), "Port", "Service", null, isHead: true));
        foreach (var port in ports)
        {
            var close = Pane.Act("Close", null, () => main.Model.Jobs.Ask("close-port", [server], ("port", $"{port}")), "BareButton");
            AutomationProperties.SetName(close, $"Close port {port}");
            list.Children.Add(Row(38, Paint.Style("Plain"), $"{port}", Known.Port(port) is var name && name.StartsWith("Port ", StringComparison.Ordinal) ? "" : name, can ? close : null));
        }
        if (record is not null && ports.Count == 0) list.Children.Add(new TextBlock { Text = "Fleet has opened no ports here", Style = Paint.Style("Reading"), Margin = new Thickness(32, 12, 32, 0) });
        if (record is not null && !can) list.Children.Add(new TextBlock { Text = "Fleet changes the firewall of Linux servers only", Style = Paint.Style("Quiet"), Margin = new Thickness(32, 12, 32, 0) });
    }

    private static Grid Row(double height, Style look, string port, string service, FrameworkElement? end, bool isHead = false)
    {
        var number = new TextBlock { Text = port, Style = look, VerticalAlignment = VerticalAlignment.Center };
        if (!isHead) (number.FontFamily, number.FontSize, number.FontWeight) = ((FontFamily)Application.Current.Resources["Mono"], 12.5, Microsoft.UI.Text.FontWeights.SemiLight);
        var name = new TextBlock { Text = service, Style = look, VerticalAlignment = VerticalAlignment.Center };
        Grid.SetColumn(name, 1);
        var row = new Grid
        {
            Height = height, Padding = new Thickness(32, 0, 24, 0), ColumnSpacing = 20, BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, isHead ? 1 : 0, 0, 1),
            ColumnDefinitions = { new ColumnDefinition { Width = new GridLength(70) }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { number, name },
        };
        if (end is null) return row;
        Grid.SetColumn(end, 2);
        end.VerticalAlignment = VerticalAlignment.Center;
        row.Children.Add(end);
        return row;
    }
}
