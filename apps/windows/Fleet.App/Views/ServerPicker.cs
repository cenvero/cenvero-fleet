// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Controls.Primitives;

namespace Fleet.App.Views;

/// <summary>A button that opens a list of all servers to choose some of, and below it which ones they are, by name.</summary>
public sealed partial class ServerPicker : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly DropDownButton button = new() { Padding = new Thickness(11, 3, 9, 5), MinHeight = 28, FontSize = 13, FontWeight = Microsoft.UI.Text.FontWeights.Medium };
    private readonly TextBlock names = new() { Style = Paint.Style("Reading"), Margin = new Thickness(0, 7, 0, 0) };
    private StackPanel boxes = new();
    private FlowPanel groups = new();

    public ServerPicker()
    {
        Bars.Opens(button, Places);
        Content = new StackPanel { Children = { button, names } };
        Show();
    }

    private Flyout Places()
    {
        boxes = new();
        groups = new() { Gap = 6, Margin = new Thickness(12, 12, 12, 8) };
        var all = Pane.Act("All", null, () => Choose(main.Model.Servers.Select(s => s.Name)));
        var none = Pane.Act("None", null, () => Choose([]), "BareButton");
        var content = new Grid
        {
            Width = 300, RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition { Height = GridLength.Auto }, new RowDefinition { Height = GridLength.Auto } },
            Children = { groups, new ScrollViewer { MaxHeight = 360, Padding = new Thickness(12, 0, 12, 4), Content = boxes }, new StackPanel { Orientation = Orientation.Horizontal, Spacing = 6, Margin = new Thickness(12, 8, 12, 12), Children = { all, none } } },
        };
        Grid.SetRow((FrameworkElement)content.Children[1], 1);
        Grid.SetRow((FrameworkElement)content.Children[2], 2);
        var look = new Style(typeof(FlyoutPresenter)) { BasedOn = Paint.Style("DefaultFlyoutPresenterStyle") };
        look.Setters.Add(new Setter(PaddingProperty, new Thickness(0)));
        var flyout = new Flyout { Content = content, FlyoutPresenterStyle = look, Placement = FlyoutPlacementMode.BottomEdgeAlignedLeft };
        flyout.Opening += (_, _) => { content.RequestedTheme = ActualTheme; Fill(); };
        return flyout;
    }

    public event Action<IReadOnlyList<string>>? Chosen;
    public IReadOnlyCollection<string> Now { get; set { field = value; Show(); } } = [];
    public bool Land() => button.Focus(FocusState.Programmatic);

    private void Show()
    {
        var servers = main.Model.Servers;
        // All, a whole group, or how many.
        button.Content = Now.Count == 0 ? "Choose servers" : Now.Count == 1 ? Now.First() : Now.Count == servers.Count ? "All servers"
            : main.Model.Groups.FirstOrDefault(g => main.Model.In(g) is var group && group.Count == Now.Count && group.All(s => Now.Contains(s.Name))) ?? $"{Now.Count} servers";
        names.Text = Now.Count > 0 ? Wording.Where(Now, servers) : "";
        names.Visibility = names.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        AutomationProperties.SetName(button, Now.Count == 0 ? "Choose servers" : $"On {button.Content}: {names.Text}");
    }

    private void Fill()
    {
        groups.Children.Clear();
        if (main.Model.Groups.Count > 1) foreach (var group in main.Model.Groups) groups.Children.Add(Pane.Act(group, null, () => Choose(main.Model.In(group).Select(s => s.Name)), "ChipButton"));
        boxes.Children.Clear();
        foreach (var server in main.Model.Servers)
        {
            var place = new TextBlock { Text = server.Group, Style = Paint.Style("Quiet"), VerticalAlignment = VerticalAlignment.Center };
            var box = new CheckBox { Content = server.Name, Tag = server.Name, IsChecked = Now.Contains(server.Name), MinHeight = 30, MinWidth = 0, Padding = new Thickness(8, 4, 0, 0) };
            box.Click += (_, _) => Choose(boxes.Children.OfType<Grid>().Select(g => (CheckBox)g.Children[0]).Where(b => b.IsChecked == true).Select(b => (string)b.Tag));
            Grid.SetColumn(place, 1);
            boxes.Children.Add(new Grid { ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { box, place } });
        }
    }

    private void Choose(IEnumerable<string> servers)
    {
        Now = [.. servers];
        foreach (var box in boxes.Children.OfType<Grid>().Select(g => (CheckBox)g.Children[0])) box.IsChecked = Now.Contains((string)box.Tag);
        Chosen?.Invoke([.. Now]);
    }
}
