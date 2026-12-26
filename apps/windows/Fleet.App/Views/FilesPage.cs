// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>Files of one place, or of two side by side. What is copied across goes straight from one to the other.</summary>
public sealed partial class FilesPage : UserControl, IPlace, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly Grid all = new() { ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition() } };
    private readonly CancellationTokenSource never = new();
    private (string Server, FilesPanel Panel)? left, right;

    public FilesPage() => Content = all;

    public void Come(object? what, bool isNew)
    {
        if (what is string { Length: > 0 } wanted && left?.Server != wanted) Put(wanted, isLeft: true);
        else if (left is null && main.Model.Servers.FirstOrDefault(s => s.Health != Health.Offline) is { } first) Put(first.Name, isLeft: true);
        else Show();
    }

    public void Leave() { }
    public void Redraw() => Show();

    private IEnumerable<Server> Reachable => main.Model.Servers.Where(s => s.Health != Health.Offline);
    private static string Called(string server) => server.Length > 0 ? server : "This PC";

    /// <summary>Opens a place on one of the sides.</summary>
    internal void Put(string server, bool isLeft)
    {
        var now = (server, new FilesPanel(server, never.Token, null));
        if (isLeft) left = now; else right = now;
        Show();
    }

    private void Show()
    {
        foreach (var old in all.Children.OfType<Grid>()) old.Children.Clear();
        all.Children.Clear();
        if (left is not { } one) { all.Children.Add(Bars.Beginning("No server to look at", "The files of your servers are here once one of them answers")); return; }
        one.Panel.Beside = right?.Panel;
        if (right is { } other) other.Panel.Beside = one.Panel;
        all.Children.Add(Side(one, isLeft: true));
        var second = right is { } two ? Side(two, isLeft: false) : Choose();
        Grid.SetColumn(second, 1);
        all.Children.Add(second);
    }

    private static Grid Half(FrameworkElement top, FrameworkElement below, bool isLeft)
    {
        Grid.SetRow(below, 1);
        return new Grid { BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(isLeft ? 0 : 1, 0, 0, 0), RowDefinitions = { new RowDefinition { Height = new GridLength(44) }, new RowDefinition() }, Children = { top, below } };
    }

    /// <summary>One side: which place it is, which one can change, and its files.</summary>
    private Grid Side((string Server, FilesPanel Panel) side, bool isLeft)
    {
        var group = main.Model.Server(side.Server)?.Group ?? "";
        var words = new TextBlock { Style = Paint.Style("RowName"), VerticalAlignment = VerticalAlignment.Center };
        words.Inlines.Add(new Microsoft.UI.Xaml.Documents.Run { Text = Called(side.Server) });
        words.Inlines.Add(new Microsoft.UI.Xaml.Documents.Run { Text = group.Length > 0 ? $"  {group}" : "", Foreground = Paint.Brush("InkText3"), FontWeight = Microsoft.UI.Text.FontWeights.Normal });
        var menu = new MenuFlyout();
        void Add(string server)
        {
            var item = new MenuFlyoutItem { Text = Called(server), Icon = new FontIcon { Glyph = server.Length > 0 ? "\uE977" : "\uE7F8" } };
            item.Click += (_, _) => Put(server, isLeft);
            menu.Items.Add(item);
        }
        Add("");
        menu.Items.Add(new MenuFlyoutSeparator());
        foreach (var server in Reachable) Add(server.Name);
        var where = new Button
        {
            Style = Paint.Style("QuietButton"), Padding = new Thickness(8, 4, 8, 5), Margin = new Thickness(12, 0, 0, 0), Flyout = menu,
            Content = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 8, Children = { words, new FontIcon { Glyph = "\uE70D", FontSize = 9, Foreground = Paint.Brush("InkText3") } } },
        };
        AutomationProperties.SetName(where, $"{Called(side.Server)}, choose another place");
        var top = new Grid { ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { where } };
        if (isLeft) return Half(top, side.Panel, isLeft);
        var close = new Button { Style = Paint.Style("QuietButton"), Padding = default, Width = 28, Height = 28, Margin = new Thickness(0, 0, 12, 0), HorizontalContentAlignment = HorizontalAlignment.Center, Content = new FontIcon { Glyph = "\uE711", FontSize = 11 } };
        AutomationProperties.SetName(close, "Close this side");
        ToolTipService.SetToolTip(close, "Close this side");
        close.Click += (_, _) => { right = null; Show(); };
        Grid.SetColumn(close, 1);
        top.Children.Add(close);
        return Half(top, side.Panel, isLeft);
    }

    /// <summary>The other half, until something is opened there.</summary>
    private Grid Choose()
    {
        var list = new Sheet { Called = "Places", Columns = new(new("place", "Place", 140, 0.6, sorts: false), new("about", "Group", 120, 1, sorts: false)) };
        list.Clicked = id => Put(id == "." ? "" : id, isLeft: false);
        list.Show([new(".", "", "This PC, your own files", () => [Cell.Text("This PC", "InkText", strong: true), Cell.Text("Your own files")]), .. Reachable.Where(s => s.Name != left?.Server).Select(s => new SheetRow(s.Name, s.Group, $"{s.Name}, {s.Group}", () => [Cell.Text(s.Name, "InkText", strong: true), Cell.Text(s.Group)]))]);
        return Half(new SectionTitle { Title = "Open beside it", More = "to copy between two places", Margin = new Thickness(20, 0, 12, 0), VerticalAlignment = VerticalAlignment.Center }, list, isLeft: false);
    }
}
